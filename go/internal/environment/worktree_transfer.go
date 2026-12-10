package environment

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// WorktreeUploadLimit is the most a client sends of a worktree: its file
// contents and its Git history and index data, decoded.
const WorktreeUploadLimit = 16 << 20

// WorktreeUpload is a client's working directory as data, which the guest
// rebuilds without the receiving host opening any client path: its
// directories, files, the directories of nested repositories, and its
// repository, if any.
type WorktreeUpload struct {
	Directories []string            `json:"directories"`
	Files       []WorktreeFile      `json:"files"`
	Nested      []string            `json:"nested"`
	Git         *WorktreeRepository `json:"git"`
}

// WorktreeFile is a file of an upload.
type WorktreeFile struct {
	Path       string             `json:"path"`
	Source     WorktreeFileSource `json:"source"`
	Executable bool               `json:"executable"`
}

// WorktreeFileSource is where the receiver gets a file's bytes: Content, sent
// (base64), or the index Blob it equals, which the received history holds.
// Only sent bytes count against WorktreeUploadLimit.
type WorktreeFileSource struct {
	Content string
	Blob    *WorktreeBlob
}

// WorktreeBlob names a blob by its object ID and the SHA-256 of its bytes.
type WorktreeBlob struct {
	OID    string `json:"oid"`
	SHA256 string `json:"sha256"`
}

// WorktreeRepository is the client's repository as data: a bundle of the
// history the server does not hold (Bases are the refs it does), the
// refs, index and exclude file, remotes without credentials, the index
// blobs the history lacks, and shared index files. Bytes are base64.
type WorktreeRepository struct {
	Bundle        string            `json:"bundle"`
	Bases         []string          `json:"bases,omitzero"`
	ObjectFormat  string            `json:"object_format"`
	Head          string            `json:"head"`
	Refs          map[string]string `json:"refs"`
	Index         *string           `json:"index"`
	Exclude       *string           `json:"exclude"`
	Remotes       map[string]string `json:"remotes"`
	Objects       map[string]string `json:"objects"`
	SharedIndexes map[string]string `json:"shared_indexes"`
}

// UnmarshalJSONFrom reads an upload, refusing a member it does not know.
func (u *WorktreeUpload) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	value, err := dec.ReadValue()
	if err != nil {
		return err
	}
	type plain WorktreeUpload
	var read plain
	if err := base.DecodeJSON(value, &read, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	*u = WorktreeUpload(read)
	return nil
}

// MarshalJSONTo writes {"content": ...} or {"blob": {...}}.
func (s WorktreeFileSource) MarshalJSONTo(enc *jsontext.Encoder) error {
	if s.Blob != nil {
		return json.MarshalEncode(enc, map[string]*WorktreeBlob{"blob": s.Blob})
	}
	return json.MarshalEncode(enc, map[string]string{"content": s.Content})
}

// UnmarshalJSONFrom reads exactly one of {"content": ...} and {"blob": {...}}.
func (s *WorktreeFileSource) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	value, err := dec.ReadValue()
	if err != nil {
		return err
	}
	var read struct {
		Content *string       `json:"content"`
		Blob    *WorktreeBlob `json:"blob"`
	}
	if err := base.DecodeJSON(value, &read, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	if (read.Content == nil) == (read.Blob == nil) {
		return errors.New("a worktree file's source is its content or its blob")
	}
	*s = WorktreeFileSource{Blob: read.Blob}
	if read.Content != nil {
		s.Content = *read.Content
	}
	return nil
}

// WorktreeCaptureError is why a client's worktree is not uploaded: its
// Files and History bytes are over WorktreeUploadLimit, or, when Reason is
// set, that.
type WorktreeCaptureError struct {
	Files, History int
	Reason         string
}

// Failure is the error a person reads.
func (e *WorktreeCaptureError) Failure() *vm.Failure {
	if e.Reason != "" {
		return &vm.Failure{Key: "cli.run.worktree_refused", Params: []string{"reason", e.Reason}}
	}
	return &vm.Failure{Key: "cli.run.worktree_limit", Params: []string{"files", strconv.Itoa(e.Files),
		"history", strconv.Itoa(e.History), "limit", strconv.Itoa(WorktreeUploadLimit)}}
}

func (e *WorktreeCaptureError) Error() string { return e.Failure().Error() }

func captureRefused(err error) *WorktreeCaptureError {
	if refused, ok := errors.AsType[*WorktreeCaptureError](err); ok {
		return refused
	}
	return &WorktreeCaptureError{Reason: err.Error()}
}

func overLimit(files, history int) *WorktreeCaptureError {
	return &WorktreeCaptureError{Files: files, History: history}
}

var errExport = errors.New("worktree Git export failed")

// export runs Git for the client export; its failure is errExport.
func export(git base.IsolatedGit, root string, input []byte, args ...string) ([]byte, error) {
	out, err := git.Run(root, input, args...)
	if err != nil {
		return nil, errExport
	}
	return out, nil
}

// WorktreeRemotes are root's Git remotes, by name, their URLs without the
// credentials they hold; none when root is no repository.
func WorktreeRemotes(git base.IsolatedGit, root string) (map[string]string, error) {
	remotes := map[string]string{}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return remotes, nil
	}
	names, err := export(git, root, nil, "remote")
	if err != nil {
		return nil, err
	}
	for name := range strings.Lines(base.UTF8Lossy(names)) {
		name = strings.TrimRight(name, "\r\n")
		raw, err := export(git, root, nil, "remote", "get-url", name)
		if err != nil {
			return nil, err
		}
		remotes[name] = withoutCredentials(strings.TrimSpace(base.UTF8Lossy(raw)))
	}
	return remotes, nil
}

// withoutCredentials is a remote's URL without its user and password, or
// an scp-like address without its user.
func withoutCredentials(raw string) string {
	if url, err := base.ParseURL(raw); err == nil {
		url.ClearCredentials()
		return url.String()
	}
	if host, _, scp := strings.Cut(raw, ":"); scp && !filepath.IsAbs(raw) && strings.Contains(host, "@") {
		_, rest, _ := strings.Cut(raw, "@")
		return rest
	}
	return raw
}

// gitMetadata is the Git metadata file root's Git keeps at name
// (--git-path), which a linked worktree keeps outside root, read without
// following a link at it or any directory above it; nil when there is none.
func gitMetadata(git base.IsolatedGit, root, name string) (*string, error) {
	out, err := export(git, root, nil, "rev-parse", "--git-path", name)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(out) {
		return nil, errors.New("invalid UTF-8 in Git path")
	}
	path := strings.TrimRight(string(out), "\n")
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case info.Size() > WorktreeUploadLimit:
		return nil, overLimit(0, int(info.Size()))
	case !info.Mode().IsRegular():
		return nil, errors.New("unsafe Git metadata file")
	}
	dir, err := base.OpenHostDirectory(filepath.Dir(path), false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	file, err := dir.OpenRead(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, WorktreeUploadLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > WorktreeUploadLimit {
		return nil, overLimit(0, len(data))
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	return &encoded, nil
}

// indexBlobs are the blobs the index's stage-0 regular files name, by the
// NFC form of their paths: macOS Git composes the names it indexes.
func indexBlobs(staged []byte) (map[string]string, error) {
	blobs := map[string]string{}
	for entry := range bytes.SplitSeq(staged, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		header, path, found := bytes.Cut(entry, []byte("\t"))
		if !found {
			return nil, errors.New("invalid index record")
		}
		fields := strings.Split(base.UTF8Lossy(header), " ")
		if len(fields) == 3 && fields[2] == "0" && strings.HasPrefix(fields[0], "100") && utf8.Valid(path) {
			blobs[norm.NFC.String(string(path))] = fields[1]
		}
	}
	return blobs, nil
}

// readSource reads a file of size bytes once. When its bytes are blob (in
// format), the blob names it; otherwise its bytes are sent if they fit in
// room. The bytes it sends come with it; nil when they do not fit.
func readSource(file io.Reader, format string, size int64, blob string, room int, chunk []byte) (*WorktreeFileSource, int, error) {
	if blob == "" && size > int64(room) {
		return nil, 0, nil
	}
	var oid, content hash.Hash
	if blob != "" {
		content = sha256.New()
		switch format {
		case "sha1":
			oid = sha1.New()
		case "sha256":
			oid = sha256.New()
		}
		if oid != nil {
			fmt.Fprintf(oid, "blob %d\x00", size)
		}
	}
	kept, fits := []byte{}, true
	var read int64
	for {
		n, err := file.Read(chunk)
		part := chunk[:n]
		read += int64(n)
		for _, h := range []hash.Hash{oid, content} {
			if h != nil {
				h.Write(part)
			}
		}
		if fits && len(kept)+n > room {
			kept, fits = nil, false
		} else if fits {
			kept = append(kept, part...)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, err
		}
	}
	if read != size {
		return nil, 0, errors.New("worktree file changed while it was read")
	}
	if oid != nil && hex.EncodeToString(oid.Sum(nil)) == blob {
		return &WorktreeFileSource{Blob: &WorktreeBlob{OID: blob, SHA256: hex.EncodeToString(content.Sum(nil))}}, 0, nil
	}
	if !fits {
		return nil, 0, nil
	}
	return &WorktreeFileSource{Content: base64.StdEncoding.EncodeToString(kept)}, len(kept), nil
}

// CaptureWorktreeUpload is the client's copy c as an upload, its whole
// history included; its failures are *WorktreeCaptureError. The history is
// bundled in a directory made under temp, and removed.
func CaptureWorktreeUpload(git base.IsolatedGit, temp string, c *WorktreeCopy) (*WorktreeUpload, error) {
	return CaptureWorktreeUploadIncremental(git, temp, c, nil)
}

// CaptureWorktreeUploadIncremental is CaptureWorktreeUpload leaving out
// the history the refs of acceptedRemotes hold, which the server has.
func CaptureWorktreeUploadIncremental(git base.IsolatedGit, temp string, c *WorktreeCopy, acceptedRemotes []string) (*WorktreeUpload, error) {
	upload, err := capture(git, temp, c, acceptedRemotes)
	if err != nil {
		return nil, captureRefused(err)
	}
	return upload, nil
}

func capture(git base.IsolatedGit, temp string, c *WorktreeCopy, acceptedRemotes []string) (*WorktreeUpload, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	manifest, err := base.ListWorktree(git, c.Host, c.Excluded)
	if err != nil {
		return nil, err
	}
	root, err := base.OpenHostDirectory(c.Host, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var format string
	var staged []byte
	if manifest.Repository {
		out, err := export(git, c.Host, nil, "rev-parse", "--show-object-format")
		if err != nil {
			return nil, err
		}
		format = strings.TrimSpace(base.UTF8Lossy(out))
		if staged, err = export(git, c.Host, nil, "ls-files", "--stage", "-z"); err != nil {
			return nil, err
		}
	}
	blobs, err := indexBlobs(staged)
	if err != nil {
		return nil, err
	}
	upload := &WorktreeUpload{Directories: manifest.Directories, Nested: []string{}, Files: []WorktreeFile{}}
	total, chunk := 0, make([]byte, 1<<20)
	for _, path := range manifest.Files {
		file, err := captureFile(root, path, format, blobs[norm.NFC.String(path)], WorktreeUploadLimit-total, chunk)
		if err != nil {
			return nil, err
		}
		upload.Files = append(upload.Files, file.WorktreeFile)
		total += file.sent
	}
	for _, dir := range manifest.Directories {
		if _, err := os.Lstat(filepath.Join(c.Host, dir, ".git")); err == nil {
			upload.Nested = append(upload.Nested, dir)
		}
	}
	if manifest.Repository {
		if upload.Git, err = captureRepository(git, c.Host, temp, format, staged, total, acceptedRemotes); err != nil {
			return nil, err
		}
	}
	files, history, err := upload.Sizes()
	if err != nil {
		return nil, err
	}
	if files+history > WorktreeUploadLimit {
		return nil, overLimit(files, history)
	}
	return upload, upload.Validate()
}

type capturedFile struct {
	WorktreeFile
	sent int
}

// captureFile reads the regular file at path under root, reached without
// following a link.
func captureFile(root *base.Dir, path, format, blob string, room int, chunk []byte) (capturedFile, error) {
	dir, err := parentOf(root, path, false)
	if err == nil && dir == nil {
		err = fs.ErrNotExist
	}
	if err != nil {
		return capturedFile{}, err
	}
	defer closeUnlessRoot(root, dir)
	file, err := dir.OpenRead(filepath.Base(path))
	if err != nil {
		return capturedFile{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return capturedFile{}, err
	}
	if !info.Mode().IsRegular() {
		return capturedFile{}, errors.New("worktree file changed type")
	}
	source, sent, err := readSource(file, format, info.Size(), blob, room, chunk)
	if err != nil {
		return capturedFile{}, err
	}
	if source == nil {
		return capturedFile{}, overLimit(WorktreeUploadLimit-room+int(info.Size()), 0)
	}
	executable := runtime.GOOS != "windows" && info.Mode()&0o111 != 0
	return capturedFile{WorktreeFile{Path: path, Source: *source, Executable: executable}, sent}, nil
}

// historyBundle bundles the revisions of input, in a file under temp while
// Git verifies it; over room bytes, it is refused.
func historyBundle(git base.IsolatedGit, root, temp string, input []byte, total int) ([]byte, error) {
	dir, err := os.MkdirTemp(temp, "worktree-history-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "history.bundle")
	if _, err := export(git, root, input, "bundle", "create", path, "--stdin"); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > int64(WorktreeUploadLimit-total) {
		return nil, overLimit(total, int(info.Size()))
	}
	if _, err := export(git, root, nil, "bundle", "verify", path); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// captureRepository is the repository at root as data; total bytes of file
// contents are sent with it.
func captureRepository(git base.IsolatedGit, root, temp, format string, staged []byte, total int, acceptedRemotes []string) (*WorktreeRepository, error) {
	repository := &WorktreeRepository{ObjectFormat: format, Refs: map[string]string{},
		Objects: map[string]string{}, SharedIndexes: map[string]string{}}
	out, err := export(git, root, nil, "for-each-ref", "--format=%(refname) %(objectname)",
		"refs/heads", "refs/remotes", "refs/tags")
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(out) {
		return nil, errors.New("invalid UTF-8 in Git refs")
	}
	for line := range strings.Lines(string(out)) {
		if name, oid, found := strings.Cut(strings.TrimRight(line, "\n"), " "); found {
			repository.Refs[name] = oid
		}
	}
	headOID := ""
	if out, err := export(git, root, nil, "rev-parse", "--verify", "HEAD"); err == nil {
		headOID = strings.TrimSpace(base.UTF8Lossy(out))
	}
	repository.Head = headOID
	if out, err := export(git, root, nil, "symbolic-ref", "-q", "HEAD"); err == nil {
		repository.Head = strings.TrimSpace(base.UTF8Lossy(out))
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range repository.Refs {
			if !yield(name) {
				return
			}
		}
	})
	revisions := slices.Clone(names)
	if headOID != "" {
		revisions = append(revisions, "HEAD", headOID)
	}
	for _, name := range names {
		revisions = append(revisions, repository.Refs[name])
	}
	for _, name := range names {
		if slices.ContainsFunc(acceptedRemotes, func(remote string) bool {
			return strings.HasPrefix(name, "refs/remotes/"+remote+"/")
		}) {
			repository.Bases = append(repository.Bases, name)
			revisions = append(revisions, "^"+name)
		}
	}
	input := []byte(strings.Join(revisions, "\n") + "\n")
	pending := len(revisions) > 0
	if pending && len(repository.Bases) > 0 {
		out, err := export(git, root, input, "rev-list", "--objects", "--max-count=1", "--stdin")
		if err != nil {
			return nil, err
		}
		pending = len(out) > 0
	}
	var bundle []byte
	if pending {
		if bundle, err = historyBundle(git, root, temp, input, total); err != nil {
			return nil, err
		}
	}
	repository.Bundle = base64.StdEncoding.EncodeToString(bundle)
	if repository.Remotes, err = WorktreeRemotes(git, root); err != nil {
		return nil, err
	}
	if err := neededObjects(git, root, headOID, staged, total, len(bundle), repository.Objects); err != nil {
		return nil, err
	}
	out, err = export(git, root, nil, "rev-parse", "--shared-index-path")
	if err != nil {
		return nil, err
	}
	if shared := strings.TrimSpace(base.UTF8Lossy(out)); shared != "" {
		name := filepath.Base(shared)
		if !strings.HasPrefix(name, "sharedindex.") {
			return nil, errors.New("invalid shared index")
		}
		data, err := gitMetadata(git, root, name)
		if err != nil {
			return nil, err
		}
		if data == nil {
			return nil, errors.New("missing shared index")
		}
		repository.SharedIndexes[name] = *data
	}
	if repository.Index, err = gitMetadata(git, root, "index"); err != nil {
		return nil, err
	}
	if repository.Exclude, err = gitMetadata(git, root, "info/exclude"); err != nil {
		return nil, err
	}
	return repository, nil
}

// neededObjects puts into objects the index's blobs that the history of
// head lacks, gitlinks aside.
func neededObjects(git base.IsolatedGit, root, head string, staged []byte, total, bundle int, objects map[string]string) error {
	present := map[string]bool{}
	if head != "" {
		out, err := export(git, root, nil, "ls-tree", "-r", "-z", "--format=%(objectname)", head)
		if err != nil {
			return err
		}
		for oid := range bytes.SplitSeq(out, []byte{0}) {
			present[base.UTF8Lossy(oid)] = true
		}
	}
	needed := map[string]bool{}
	for entry := range bytes.SplitSeq(staged, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		header, _, _ := bytes.Cut(entry, []byte("\t"))
		fields := strings.Split(base.UTF8Lossy(header), " ")
		if fields[0] == "160000" {
			continue
		}
		if len(fields) < 2 {
			return errors.New("invalid index object")
		}
		if !present[fields[1]] {
			needed[fields[1]] = true
		}
	}
	if len(needed) == 0 {
		return nil
	}
	sorted := slices.Sorted(func(yield func(string) bool) {
		for oid := range needed {
			if !yield(oid) {
				return
			}
		}
	})
	input := []byte(strings.Join(sorted, "\n") + "\n")
	sizes, err := export(git, root, input, "cat-file", "--batch-check=%(objectsize)")
	if err != nil {
		return err
	}
	extra := 0
	for line := range strings.Lines(base.UTF8Lossy(sizes)) {
		size, err := strconv.Atoi(strings.TrimRight(line, "\n"))
		if err != nil {
			return err
		}
		if extra += size; extra < 0 {
			return errors.New("worktree size overflow")
		}
	}
	if total+bundle+extra > WorktreeUploadLimit {
		return overLimit(total, bundle+extra)
	}
	rest, err := export(git, root, input, "cat-file", "--batch")
	if err != nil {
		return err
	}
	for _, oid := range sorted {
		header, body, found := bytes.Cut(rest, []byte("\n"))
		if !found {
			return errors.New("invalid batch header")
		}
		if !utf8.Valid(header) {
			return errors.New("invalid batch header")
		}
		fields := strings.Split(string(header), " ")
		if len(fields) != 3 || fields[0] != oid || fields[1] != "blob" {
			return errors.New("invalid batch object")
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return err
		}
		if size < 0 || len(body) <= size || body[size] != '\n' {
			return errors.New("invalid batch body")
		}
		objects[oid] = base64.StdEncoding.EncodeToString(body[:size])
		rest = body[size+1:]
	}
	if len(rest) > 0 {
		return errors.New("unexpected batch data")
	}
	return nil
}

// Sizes are the decoded bytes of the sent file contents, and of the sent
// history and index data.
func (u *WorktreeUpload) Sizes() (files, history int, err error) {
	decoded := func(data string) int {
		n, decodeErr := base64.StdEncoding.Strict().DecodeString(data)
		if decodeErr != nil && err == nil {
			err = decodeErr
		}
		return len(n)
	}
	for _, f := range u.Files {
		if f.Source.Blob == nil {
			files += decoded(f.Source.Content)
		}
	}
	if g := u.Git; g != nil {
		history += decoded(g.Bundle)
		for _, data := range []*string{g.Index, g.Exclude} {
			if data != nil {
				history += decoded(*data)
			}
		}
		for _, data := range g.Objects {
			history += decoded(data)
		}
		for _, data := range g.SharedIndexes {
			history += decoded(data)
		}
	}
	if err != nil {
		return 0, 0, err
	}
	return files, history, nil
}

// Validate checks the upload's shape: safe, distinct names, decodable
// data, and blobs named in the repository's object format.
func (u *WorktreeUpload) Validate() error {
	seen := map[string]bool{}
	paths := slices.Clone(u.Directories)
	for _, f := range u.Files {
		paths = append(paths, f.Path)
	}
	for _, path := range paths {
		if err := worktreeName(path, []string{".guildbotics"}, true); err != nil {
			return err
		}
		if seen[path] {
			return errors.New("repeated worktree path")
		}
		seen[path] = true
	}
	isHex := func(value string, n int) bool {
		return len(value) == n && strings.Trim(value, "0123456789abcdef") == ""
	}
	for _, f := range u.Files {
		if f.Source.Blob == nil {
			continue
		}
		n := 0
		if u.Git != nil {
			n = map[string]int{"sha1": 40, "sha256": 64}[u.Git.ObjectFormat]
		}
		if n == 0 {
			return errors.New("worktree blob without a repository")
		}
		if !isHex(f.Source.Blob.OID, n) || !isHex(f.Source.Blob.SHA256, 64) {
			return errors.New("invalid worktree blob")
		}
	}
	_, _, err := u.Sizes()
	return err
}

// ValidateSent is Validate within WorktreeUploadLimit: what a client may
// send. History a server completes from the code host is not the client's
// to count.
func (u *WorktreeUpload) ValidateSent() error {
	if err := u.Validate(); err != nil {
		return err
	}
	files, history, err := u.Sizes()
	if err != nil {
		return err
	}
	if files+history > WorktreeUploadLimit {
		return errors.New("worktree upload exceeds 16 MiB")
	}
	return nil
}

// Copied are the uploaded files' records (JSONL) a write-back compares the
// client's files with: path, SHA-256 and executable bit. The upload must
// be valid.
func (u *WorktreeUpload) Copied() []byte {
	var out []byte
	for _, f := range u.Files {
		sum := ""
		if f.Source.Blob != nil {
			sum = f.Source.Blob.SHA256
		} else {
			data, err := base64.StdEncoding.Strict().DecodeString(f.Source.Content)
			if err != nil {
				panic("a worktree upload that was not validated")
			}
			hash := sha256.Sum256(data)
			sum = hex.EncodeToString(hash[:])
		}
		line, err := json.Marshal(worktreeRecord{Executable: f.Executable, Path: f.Path, SHA256: sum})
		if err != nil {
			panic(err)
		}
		out = append(append(out, line...), '\n')
	}
	return out
}
