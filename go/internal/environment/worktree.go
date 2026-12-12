package environment

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// WorktreeSource is where the guest finds the host directory it copies.
const WorktreeSource = "/run/guildbotics/worktree"

// The most a command's copy may report: the copied files' records and its
// changes.
const (
	maxCopiedRecords = 64 << 20
	maxChanges       = 1 << 30
)

// writeBackLockWait is how long a write-back waits for another one.
const writeBackLockWait = 600 * time.Second

// WorktreeCopy is the copy of a working directory a command works in, and
// where its changes go back: the host's directory, held by its identity, or
// for a client's directory the Upload it sent, the changes then Returned to
// it. Guest is the directory in the microVM, Excluded the relative paths
// left out, and Lock the file that serializes write-backs.
type WorktreeCopy struct {
	Host     string
	Guest    string
	Excluded []string
	Lock     string
	identity os.FileInfo
	Upload   *WorktreeUpload
	Returned *WorktreeReturned
	// Log is where a write-back that runs on after its command was
	// cancelled logs its outcome; nil is slog.Default().
	Log *slog.Logger
}

// RootInfo is the identity of the host directory captured by the copy.
func (c *WorktreeCopy) RootInfo() os.FileInfo { return c.identity }

// NewWorktreeCopy is the copy of the host directory host, which must be
// one reached without a link.
func NewWorktreeCopy(host, guest string, excluded []string, lock string) (*WorktreeCopy, error) {
	identity, err := worktreeRoot(host)
	if err != nil {
		return nil, err
	}
	return &WorktreeCopy{Host: host, Guest: guest, Excluded: excluded, Lock: lock, identity: identity,
		Returned: &WorktreeReturned{}}, nil
}

// ReceivedWorktreeCopy is the copy of a client's directory, made from what
// it uploaded; its changes are returned to it.
func ReceivedWorktreeCopy(guest string, upload *WorktreeUpload, returned *WorktreeReturned) *WorktreeCopy {
	return &WorktreeCopy{Guest: guest, Excluded: []string{".guildbotics"}, Upload: upload, Returned: returned}
}

// Validate checks that the host directory is still the one the copy was
// made of; a received copy has none.
func (c *WorktreeCopy) Validate() error {
	if c.Upload != nil {
		return nil
	}
	identity, err := worktreeRoot(c.Host)
	if err != nil {
		return err
	}
	if c.identity == nil || !os.SameFile(identity, c.identity) {
		return errors.New("working directory was replaced")
	}
	return nil
}

// worktreeRoot is the identity of the host directory path.
func worktreeRoot(path string) (os.FileInfo, error) {
	if _, err := base.HostDirectory(path, false); err != nil {
		return nil, err
	}
	root, err := openWorktreeRoot(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.File().Stat()
}

func openWorktreeRoot(path string) (*base.Dir, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("working directory must be absolute")
	}
	return base.OpenHostDirectory(path, false)
}

// WorktreeReturned are the changes a command made to a client's copy, for
// the client to write back. The zero value holds none.
type WorktreeReturned struct {
	mu      sync.Mutex
	changes []byte
	set     bool
}

// Set records the changes.
func (r *WorktreeReturned) Set(changes []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changes, r.set = changes, true
}

// Get is the recorded changes; false before Set.
func (r *WorktreeReturned) Get() ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changes, r.set
}

// worktreeRecord is a copied file as the guest reports it.
type worktreeRecord struct {
	Executable bool   `json:"executable"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
}

// worktreeChange is a change the guest reports: new content (base64) or a
// deletion, and the executable bit it asks for, if any.
type worktreeChange struct {
	Path       string  `json:"path"`
	Content    *string `json:"content"`
	Deleted    *bool   `json:"deleted"`
	Executable *bool   `json:"executable"`
}

// folded is value as a case-insensitive file system compares it.
func folded(value string) string {
	return cases.Fold().String(norm.NFD.String(value))
}

// ValidateReceivedName refuses a relative path a client's copy may not
// hold: one that climbs, is absolute, names .git, or is under excluded.
func ValidateReceivedName(value string, excluded []string) error {
	return worktreeName(value, excluded, true)
}

// worktreeName refuses an unsafe relative path, comparing it with the
// excluded ones as a case-sensitive file system does, or not.
func worktreeName(value string, excluded []string, sensitive bool) error {
	unsafe := value == "" || strings.ContainsAny(value, "\\\x00") ||
		runtime.GOOS == "windows" && strings.Contains(value, ":")
	for part := range strings.SplitSeq(value, "/") {
		unsafe = unsafe || part == "" || part == "." || part == ".." || asciiEqualFold(part, ".git")
	}
	target := value
	if !sensitive {
		target = folded(value)
	}
	for _, e := range excluded {
		if !sensitive {
			e = folded(e)
		}
		unsafe = unsafe || target == e || strings.HasPrefix(target, e+"/")
	}
	if unsafe {
		return errors.New("unsafe worktree path '" + value + "'")
	}
	return nil
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// reservedOnWindows is a name Windows does not give a file of its own: a
// device name, with or without an extension, or one ending in a dot or a
// space.
func reservedOnWindows(name string) bool {
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return true
	}
	stem, _, _ := strings.Cut(name, ".")
	stem = cases.Upper(language.Und).String(strings.TrimRight(stem, " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, prefix := range []string{"COM", "LPT"} {
		if n, ok := strings.CutPrefix(stem, prefix); ok && len(n) > 0 && strings.Contains("123456789¹²³", n) &&
			(len(n) == 1 || n == "¹" || n == "²" || n == "³") {
			return true
		}
	}
	return false
}

func checkWorktreeSizes(copied, changes int) error {
	if copied > maxCopiedRecords || changes > maxChanges {
		return errors.New("worktree response exceeds its limit")
	}
	return nil
}

type decodedChange struct {
	worktreeChange
	data []byte
}

// worktreeRecords reads the copied files and the changes, checking them all
// before anything is written.
func worktreeRecords(c *WorktreeCopy, copied, changes []byte, sensitive bool) (map[string]worktreeRecord, []decodedChange, error) {
	if err := checkWorktreeSizes(len(copied), len(changes)); err != nil {
		return nil, nil, err
	}
	originals := map[string]worktreeRecord{}
	for line := range bytes.SplitSeq(copied, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record worktreeRecord
		if err := base.DecodeJSON(line, &record, json.RejectUnknownMembers(true)); err != nil {
			return nil, nil, err
		}
		if _, repeated := originals[record.Path]; repeated {
			return nil, nil, errors.New("copied file repeated")
		}
		originals[record.Path] = record
	}
	seen := map[string]bool{}
	var decoded []decodedChange
	for line := range bytes.SplitSeq(changes, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var change decodedChange
		if err := base.DecodeJSON(line, &change.worktreeChange, json.RejectUnknownMembers(true)); err != nil {
			return nil, nil, err
		}
		if err := worktreeName(change.Path, c.Excluded, sensitive); err != nil {
			return nil, nil, err
		}
		key := change.Path
		if !sensitive {
			key = folded(key)
		}
		if seen[key] || change.deleted() == (change.Content != nil) {
			return nil, nil, errors.New("ambiguous or repeated worktree change")
		}
		seen[key] = true
		if change.Content != nil {
			data, err := base64.StdEncoding.Strict().DecodeString(*change.Content)
			if err != nil {
				return nil, nil, err
			}
			change.data = data
		}
		decoded = append(decoded, change)
	}
	return originals, decoded, nil
}

func (c worktreeChange) deleted() bool { return c.Deleted != nil && *c.Deleted }

func worktreeFailure(c *WorktreeCopy, name string, params ...string) *vm.Failure {
	return &vm.Failure{Key: runtimeKeys + name, Params: append([]string{"path", c.Host}, params...)}
}

func writeBackRefused(c *WorktreeCopy, err error) *vm.Failure {
	return worktreeFailure(c, "worktree_refused", "reason", err.Error())
}

// writebacks tracks the write-backs that run on after their command was
// cancelled, for the host to finish them before it stops.
var writebacks tracker

type tracker struct {
	mu      sync.Mutex
	running int
	idle    chan struct{} // closed once running is back to 0
}

func (t *tracker) add() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running == 0 {
		t.idle = make(chan struct{})
	}
	t.running++
}

func (t *tracker) done() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running--; t.running == 0 {
		close(t.idle)
	}
}

func (t *tracker) wait(ctx context.Context) error {
	t.mu.Lock()
	idle := t.idle
	running := t.running
	t.mu.Unlock()
	if running == 0 {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// DrainWriteBacks waits, until ctx ends, for the write-backs still running
// after their command was cancelled.
func DrainWriteBacks(ctx context.Context) { _ = writebacks.wait(ctx) }

// cancellation is a write-back's cancellation: requested by its caller,
// and the outcome it ended with, which decide what is logged.
type cancellation struct {
	requested atomic.Bool
	stopped   atomic.Bool // the write-back stopped because it was requested
	mu        sync.Mutex
	ended     bool
	outcome   error
}

func (c *cancellation) check() error {
	if c.requested.Load() {
		c.stopped.Store(true)
		return errors.New("worktree write-back cancelled")
	}
	return nil
}

// report logs the outcome of a write-back whose command was cancelled.
func (c *cancellation) report(log *slog.Logger, wc *WorktreeCopy, outcome error) {
	switch failure, _ := errors.AsType[*vm.Failure](outcome); {
	case outcome == nil:
		log.Warn("The cancelled command's changes were written back to " + wc.Host + ".")
	case !c.stopped.Load() && failure != nil:
		log.Error("The cancelled command's write-back failed: " + failure.Text("en"))
	case !c.stopped.Load():
		log.Error("The cancelled command's write-back failed: " + outcome.Error())
	}
}

// writeBackHooks let a test act between the steps of a write-back.
type writeBackHooks struct {
	beforeStage, beforeCommit func()
	beforePut                 func(written int)
}

// WriteBack applies the changes a command made in its copy (JSONL changes)
// to the host directory, once no other write-back runs, and only if every
// file it changes is still as copied (JSONL copied). A cancelled ctx stops
// it before it writes; once it writes it finishes, logging its outcome to
// c.Log, and DrainWriteBacks waits for it. Its failures are *vm.Failure that
// name the conflicting or written paths.
func WriteBack(ctx context.Context, c *WorktreeCopy, copied, changes []byte) error {
	return writeBack(ctx, c, copied, changes, writeBackHooks{})
}

func writeBack(ctx context.Context, c *WorktreeCopy, copied, changes []byte, hooks writeBackHooks) error {
	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	held, err := holdWriteBackLock(ctx, c)
	if err != nil {
		return err
	}
	state := &cancellation{}
	result := make(chan error, 1)
	writebacks.add()
	go func() {
		defer writebacks.done()
		defer held.Release()
		err := transaction(c, copied, changes, state, hooks)
		state.mu.Lock()
		if state.requested.Load() {
			state.report(log, c, err)
		}
		state.ended, state.outcome = true, err
		state.mu.Unlock()
		result <- err
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		state.mu.Lock()
		state.requested.Store(true)
		if state.ended {
			state.report(log, c, state.outcome)
		}
		state.mu.Unlock()
		return context.Cause(ctx)
	}
}

func holdWriteBackLock(ctx context.Context, c *WorktreeCopy) (*base.FileLock, error) {
	deadline := time.Now().Add(writeBackLockWait)
	for {
		held, err := base.TryLock(c.Lock)
		if err != nil {
			return nil, writeBackRefused(c, err)
		}
		if held != nil {
			return held, nil
		}
		if !time.Now().Before(deadline) {
			return nil, writeBackRefused(c, errors.New("worktree write-back lock timed out"))
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// plannedChange is a change that passed every check, and the mode of the
// file it replaces, if any.
type plannedChange struct {
	decodedChange
	mode *fs.FileMode
}

// staged is a change ready to commit: in dir, the temporary file to rename
// to name, or name to remove.
type staged struct {
	dir             *base.Dir
	name, temporary string
	path            string
}

func transaction(c *WorktreeCopy, copied, changes []byte, cancelled *cancellation, hooks writeBackHooks) error {
	root, planned, conflicts, err := planWriteBack(c, copied, changes, cancelled)
	if err != nil {
		return writeBackRefused(c, err)
	}
	defer root.Close()
	if len(conflicts) > 0 {
		return worktreeFailure(c, "worktree_conflict", "paths", strings.Join(conflicts, ", "))
	}
	if hooks.beforeStage != nil {
		hooks.beforeStage()
	}
	var ready []staged
	defer func() {
		for _, s := range ready {
			if s.temporary != "" {
				_ = s.dir.Remove(s.temporary)
			}
			if s.dir != root {
				s.dir.Close()
			}
		}
	}()
	stage := func() error {
		for _, p := range planned {
			if err := cancelled.check(); err != nil {
				return err
			}
			if err := stageChange(root, p, cancelled, &ready); err != nil {
				return err
			}
		}
		if hooks.beforeCommit != nil {
			hooks.beforeCommit()
		}
		return cancelled.check()
	}
	if err := stage(); err != nil {
		return writeBackRefused(c, err)
	}
	var written []string
	for i := range ready {
		s := &ready[i]
		if hooks.beforePut != nil {
			hooks.beforePut(len(written))
		}
		var err error
		if s.temporary != "" {
			err = s.dir.Rename(s.temporary, s.name)
		} else {
			err = s.dir.Remove(s.name)
		}
		if err != nil {
			return worktreeFailure(c, "worktree_partial", "reason", err.Error(), "paths", strings.Join(written, ", "))
		}
		s.temporary = ""
		written = append(written, s.path)
	}
	return nil
}

// planWriteBack opens the host directory, checks that it is the copied
// one and that every change is safe, and finds the changed paths that
// changed on the host too.
func planWriteBack(c *WorktreeCopy, copied, changes []byte, cancelled *cancellation) (*base.Dir, []plannedChange, []string, error) {
	if err := cancelled.check(); err != nil {
		return nil, nil, nil, err
	}
	root, err := openWorktreeRoot(c.Host)
	if err != nil {
		return nil, nil, nil, err
	}
	planned, conflicts, err := func() ([]plannedChange, []string, error) {
		identity, err := root.File().Stat()
		if err != nil {
			return nil, nil, err
		}
		if c.identity == nil || !os.SameFile(identity, c.identity) {
			return nil, nil, errors.New("working directory was replaced")
		}
		sensitive, err := caseSensitive(root)
		if err != nil {
			return nil, nil, err
		}
		originals, decoded, err := worktreeRecords(c, copied, changes, sensitive)
		if err != nil {
			return nil, nil, err
		}
		var planned []plannedChange
		var conflicts []string
		for _, change := range decoded {
			if err := cancelled.check(); err != nil {
				return nil, nil, err
			}
			if runtime.GOOS == "windows" && slices.ContainsFunc(strings.Split(change.Path, "/"), reservedOnWindows) {
				return nil, nil, errors.New("reserved Windows worktree name")
			}
			current, err := currentFile(root, change.Path, cancelled)
			if err != nil {
				return nil, nil, err
			}
			before, copied := originals[change.Path]
			switch {
			case !copied && current == nil:
			case copied && current != nil && before.SHA256 == current.sha256 &&
				(runtime.GOOS == "windows" || change.Executable == nil || before.Executable == current.executable):
			default:
				conflicts = append(conflicts, change.Path)
				continue
			}
			if change.deleted() && current == nil {
				continue
			}
			p := plannedChange{decodedChange: change}
			if current != nil {
				p.mode = &current.mode
			}
			planned = append(planned, p)
		}
		return planned, conflicts, nil
	}()
	if err != nil {
		root.Close()
		return nil, nil, nil, err
	}
	return root, planned, conflicts, nil
}

// caseSensitive is whether the file system of root tells names apart by
// case, which a probe file there shows.
func caseSensitive(root *base.Dir) (bool, error) {
	name := ".guildbotics-case-" + simpleUUID()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return false, err
	}
	original, err := file.Stat()
	file.Close()
	if err != nil {
		_ = root.Remove(name)
		return false, err
	}
	sensitive := true
	other, err := root.OpenRead(cases.Upper(language.Und).String(name))
	if err == nil {
		info, statErr := other.Stat()
		other.Close()
		sensitive, err = statErr != nil || !os.SameFile(original, info), statErr
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if removeErr := root.Remove(name); removeErr != nil {
		return false, removeErr
	}
	return sensitive, err
}

func simpleUUID() string {
	id := uuid.New()
	return hex.EncodeToString(id[:])
}

// parentOf is the directory holding path's last name, reached from root
// without following a link, made with create; nil when, without create, a
// directory on the way does not exist. Close it unless it is root.
func parentOf(root *base.Dir, path string, create bool) (*base.Dir, error) {
	names := strings.Split(path, "/")
	dir := root
	for _, name := range names[:len(names)-1] {
		if create {
			if err := dir.Mkdir(name, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
				closeUnlessRoot(root, dir)
				return nil, err
			}
		}
		next, err := dir.OpenDir(name)
		closeUnlessRoot(root, dir)
		if err != nil {
			if !create && errors.Is(err, fs.ErrNotExist) {
				return nil, nil
			}
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

func closeUnlessRoot(root, dir *base.Dir) {
	if dir != root {
		dir.Close()
	}
}

// hostFile is a regular host file as a write-back compares it.
type hostFile struct {
	sha256     string
	executable bool
	mode       fs.FileMode
}

// currentFile is the regular file at path under root; nil when there is
// none.
func currentFile(root *base.Dir, path string, cancelled *cancellation) (*hostFile, error) {
	dir, err := parentOf(root, path, false)
	if dir == nil || err != nil {
		return nil, err
	}
	defer closeUnlessRoot(root, dir)
	file, err := dir.OpenRead(filepath.Base(path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for {
		if err := cancelled.check(); err != nil {
			return nil, err
		}
		n, err := file.Read(buffer)
		hash.Write(buffer[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	mode := info.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	return &hostFile{hex.EncodeToString(hash.Sum(nil)), runtime.GOOS != "windows" && mode&0o111 != 0, mode}, nil
}

// stageChange writes a change's content to a synced temporary file beside
// its path, or readies the removal of its path.
func stageChange(root *base.Dir, p plannedChange, cancelled *cancellation, ready *[]staged) error {
	dir, err := parentOf(root, p.Path, p.Content != nil)
	if err != nil {
		return err
	}
	if dir == nil {
		return errors.New("deleted parent disappeared")
	}
	name := filepath.Base(p.Path)
	if p.Content == nil {
		*ready = append(*ready, staged{dir: dir, name: name, path: p.Path})
		return nil
	}
	temporary := ".guildbotics-" + simpleUUID()
	file, err := dir.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		closeUnlessRoot(root, dir)
		return err
	}
	defer file.Close()
	*ready = append(*ready, staged{dir: dir, name: name, temporary: temporary, path: p.Path})
	for data := p.data; len(data) > 0; {
		if err := cancelled.check(); err != nil {
			return err
		}
		chunk := data[:min(len(data), 64<<10)]
		if _, err := file.Write(chunk); err != nil {
			return err
		}
		data = data[len(chunk):]
	}
	if runtime.GOOS != "windows" {
		mode := fs.FileMode(0)
		if p.mode != nil {
			mode = *p.mode
		} else if info, err := file.Stat(); err != nil {
			return err
		} else {
			mode = info.Mode() & fs.ModePerm
		}
		if p.Executable != nil && *p.Executable {
			mode |= (mode & 0o444) >> 2
		} else if p.Executable != nil {
			mode &^= 0o111
		}
		if err := file.Chmod(mode); err != nil {
			return err
		}
	}
	if err := file.Sync(); err != nil {
		return err
	}
	return file.Close()
}
