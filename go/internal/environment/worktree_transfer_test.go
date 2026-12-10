package environment

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

// clientGit is Git as the client's entry gives it.
func clientGit(t *testing.T) base.IsolatedGit {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	return base.IsolatedGit{Program: program, Env: []string{"PATH=" + os.Getenv("PATH")}}
}

// fixtureGit runs Git in dir for a fixture, apart from the machine's
// configuration, with input on its stdin.
func fixtureGit(t *testing.T, dir string, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(input)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("git %v: %v: %s", args, err, stderr)
	}
	return string(out)
}

func captured(t *testing.T, c *WorktreeCopy, remotes ...string) *WorktreeUpload {
	t.Helper()
	upload, err := CaptureWorktreeUploadIncremental(clientGit(t), t.TempDir(), c, remotes)
	if err != nil {
		t.Fatal(err)
	}
	return upload
}

func sourceOf(upload *WorktreeUpload, path string) WorktreeFileSource {
	for _, f := range upload.Files {
		if f.Path == path {
			return f.Source
		}
	}
	return WorktreeFileSource{}
}

func content(data string) WorktreeFileSource {
	return WorktreeFileSource{Content: base64.StdEncoding.EncodeToString([]byte(data))}
}

func TestAnIncrementalCaptureLeavesOutTheServersHistory(t *testing.T) {
	t.Parallel()
	path := t.TempDir()
	fixtureGit(t, path, "", "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(path, "file"), "base")
	fixtureGit(t, path, "", "add", ".")
	fixtureGit(t, path, "", "commit", "-qm", "base")
	baseCommit := strings.TrimSpace(fixtureGit(t, path, "", "rev-parse", "HEAD"))
	fixtureGit(t, path, "", "update-ref", "refs/remotes/origin/main", baseCommit)
	fixtureGit(t, path, "", "remote", "add", "origin", "https://example.invalid/repo.git")
	c := newCopy(t, path, nil, filepath.Join(path, "write.lock"))
	empty := captured(t, c, "origin")
	if empty.Git.Bundle != "" || !slices.Equal(empty.Git.Bases, []string{"refs/remotes/origin/main"}) {
		t.Fatalf("nothing new sent %q with bases %q", empty.Git.Bundle, empty.Git.Bases)
	}
	fixtureGit(t, path, "", "tag", "-a", "tag-only", "-m", "tag")
	if captured(t, c, "origin").Git.Bundle == "" {
		t.Fatal("a new tag was not sent")
	}
	writeFile(t, filepath.Join(path, "file"), "local")
	fixtureGit(t, path, "", "add", ".")
	fixtureGit(t, path, "", "commit", "-qm", "local")
	full, delta := captured(t, c), captured(t, c, "origin")
	if !reflect.DeepEqual(delta.Files, full.Files) || !maps.Equal(delta.Git.Refs, full.Git.Refs) || len(full.Git.Bases) > 0 {
		t.Fatalf("the delta %+v differs from the full upload %+v", delta.Git, full.Git)
	}
	bundle, err := base64.StdEncoding.DecodeString(delta.Git.Bundle)
	if err != nil || !bytes.Contains(bundle, []byte("-"+baseCommit+" ")) {
		t.Errorf("the delta's bundle does not need %s: %v", baseCommit, err)
	}
}

func TestExportedFingerprintsKeepAClientWriteBackAtomicOnConflict(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a"), "before")
	writeFile(t, filepath.Join(root, "b"), "before")
	c := newCopy(t, root, []string{".guildbotics"}, filepath.Join(root, "write.lock"))
	sent := captured(t, c)
	writeFile(t, filepath.Join(root, "b"), "local edit")
	changes := `{"path":"a","content":"` + base64.StdEncoding.EncodeToString([]byte("result")) + `"}` + "\n" +
		`{"path":"b","deleted":true}` + "\n"
	if writeBackNow(c, string(sent.Copied()), changes) == nil {
		t.Error("a conflicting write-back succeeded")
	}
	if readFile(t, filepath.Join(root, "a")) != "before" || readFile(t, filepath.Join(root, "b")) != "local edit" {
		t.Error("a conflicting write-back wrote")
	}
}

func TestTransferNamesAndLimitsAreCheckedBeforeTheGuestStarts(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"../escape", "/absolute", ".git/config", ".guildbotics/private", "a/../b"} {
		upload := &WorktreeUpload{Files: []WorktreeFile{{Path: path}}}
		if upload.Validate() == nil {
			t.Errorf("%s was accepted", path)
		}
	}
	upload := &WorktreeUpload{Files: []WorktreeFile{{Path: "file", Source: content(strings.Repeat("\x00", WorktreeUploadLimit+1))}}}
	if upload.Validate() != nil || upload.ValidateSent() == nil {
		t.Error("an upload over the limit is not refused only as sent")
	}
}

func TestFilesEqualToTheirIndexBlobAreNamedAndOnlySentBytesCount(t *testing.T) {
	t.Parallel()
	path := t.TempDir()
	fixtureGit(t, path, "", "init", "-q", "-b", "main")
	large := bytes.Repeat([]byte{7}, WorktreeUploadLimit+1)
	// Larger than the limit, yet unchanged: only its name crosses.
	writeFile(t, filepath.Join(path, "large"), string(large))
	writeFile(t, filepath.Join(path, "edited"), "committed")
	writeFile(t, filepath.Join(path, "staged"), "committed")
	fixtureGit(t, path, "", "add", ".")
	fixtureGit(t, path, "", "commit", "-qm", "base")
	writeFile(t, filepath.Join(path, "edited"), "edited")
	writeFile(t, filepath.Join(path, "staged"), "staged")
	fixtureGit(t, path, "", "add", "staged")
	writeFile(t, filepath.Join(path, "new"), "new")
	c := newCopy(t, path, nil, filepath.Join(path, "write.lock"))
	upload := captured(t, c)
	index := func(name string) string { return strings.TrimSpace(fixtureGit(t, path, "", "rev-parse", ":"+name)) }
	if got := sourceOf(upload, "large"); got.Blob == nil || *got.Blob != (WorktreeBlob{index("large"), sha256Hex(large)}) {
		t.Errorf("large is sent as %+v", got)
	}
	if got := sourceOf(upload, "staged"); got.Blob == nil || got.Blob.OID != index("staged") || upload.Git.Objects[index("staged")] == "" {
		t.Errorf("staged is sent as %+v", got)
	}
	if sourceOf(upload, "edited") != content("edited") || sourceOf(upload, "new") != content("new") {
		t.Error("changed files are not sent as content")
	}
	if files, _, err := upload.Sizes(); err != nil || files != len("edited")+len("new") {
		t.Errorf("the sent files are %d bytes, %v", files, err)
	}
	receipts := string(upload.Copied())
	if !strings.Contains(receipts, sha256Hex(large)) || !strings.Contains(receipts, sha256Hex([]byte("edited"))) {
		t.Errorf("the receipts lack fingerprints: %s", receipts)
	}
	// A tracked file edited beyond the limit is sent, and refused.
	writeFile(t, filepath.Join(path, "large"), strings.Repeat("\x08", WorktreeUploadLimit+1))
	_, err := CaptureWorktreeUpload(clientGit(t), t.TempDir(), c)
	if refused, ok := errors.AsType[*WorktreeCaptureError](err); !ok || refused.Reason != "" {
		t.Errorf("an edited large file answered %v", err)
	}
}

func TestIndexNamesMatchComposedConflictsSendBytesAndSHA256NamesBlobs(t *testing.T) {
	t.Parallel()
	repository := func(format string) string {
		root := t.TempDir()
		fixtureGit(t, root, "", "init", "-q", "--object-format="+format)
		return root
	}
	blob := func(root, data string) string {
		return strings.TrimSpace(fixtureGit(t, root, data, "hash-object", "-w", "--stdin"))
	}
	capture := func(root string) *WorktreeUpload {
		return captured(t, newCopy(t, root, nil, filepath.Join(root, "lock")))
	}
	// macOS Git indexes the composed name of a file the disk spells decomposed.
	root := repository("sha1")
	writeFile(t, filepath.Join(root, "が.txt"), "kana")
	oid := blob(root, "kana")
	fixtureGit(t, root, "100644 "+oid+" 0\tが.txt\n", "update-index", "--index-info")
	if got := capture(root).Files[0].Source; got.Blob == nil || got.Blob.OID != oid {
		t.Errorf("the decomposed name is sent as %+v", got)
	}
	// A conflicted entry names no single blob: its bytes are sent.
	zero := strings.Repeat("0", 40)
	fixtureGit(t, root, "0 "+zero+"\tが.txt\n100644 "+oid+" 2\tが.txt\n100644 "+oid+" 3\tが.txt\n",
		"update-index", "--index-info")
	if got := capture(root).Files[0].Source; got != content("kana") {
		t.Errorf("the conflicted file is sent as %+v", got)
	}
	root = repository("sha256")
	writeFile(t, filepath.Join(root, "file"), "content")
	fixtureGit(t, root, "", "add", "file")
	upload := capture(root)
	if got := upload.Files[0].Source; got.Blob == nil || len(got.Blob.OID) != 64 || got.Blob.OID != blob(root, "content") {
		t.Errorf("the SHA-256 repository's file is sent as %+v", got)
	}
	if err := upload.Validate(); err != nil {
		t.Error(err)
	}
}

func TestUntrackedBytesBeyondTheLimitAreRefused(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixtureGit(t, root, "", "init", "-q")
	writeFile(t, filepath.Join(root, "small"), "small")
	writeFile(t, filepath.Join(root, "large"), strings.Repeat("\x00", WorktreeUploadLimit))
	_, err := CaptureWorktreeUpload(clientGit(t), t.TempDir(), newCopy(t, root, nil, filepath.Join(root, "lock")))
	want := &WorktreeCaptureError{Files: WorktreeUploadLimit + len("small")}
	if refused, ok := errors.AsType[*WorktreeCaptureError](err); !ok || *refused != *want {
		t.Fatalf("got %v, want %v", err, want)
	}
	for language, alternative := range map[string]string{"en": "smaller working directory", "ja": "小さい作業ディレクトリ"} {
		if text := want.Failure().Text(language); !strings.Contains(text, "16777221") ||
			!strings.Contains(text, "16777216") || !strings.Contains(text, alternative) {
			t.Errorf("%s: %s", language, text)
		}
	}
}

func TestBlobsNeedARepositoryAndCompletedHistoryIsNotTheSenders(t *testing.T) {
	t.Parallel()
	upload := &WorktreeUpload{Files: []WorktreeFile{{Path: "file", Source: WorktreeFileSource{
		Blob: &WorktreeBlob{OID: strings.Repeat("a", 40), SHA256: strings.Repeat("b", 64)},
	}}}}
	if upload.Validate() == nil {
		t.Error("a blob without a repository was accepted")
	}
	upload.Git = &WorktreeRepository{ObjectFormat: "sha256", Head: "refs/heads/main"}
	if upload.Validate() == nil {
		t.Error("a SHA-1 name in a SHA-256 repository was accepted")
	}
	upload.Git = &WorktreeRepository{ObjectFormat: "sha1", Head: "refs/heads/main",
		Bundle: base64.StdEncoding.EncodeToString(make([]byte, WorktreeUploadLimit+1))}
	if upload.Validate() != nil || upload.ValidateSent() == nil {
		t.Error("history over the limit is not refused only as sent")
	}
}

func TestRemotesAreSentWithoutCredentials(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://fixture:credential@example.test/repo.git": "https://example.test/repo.git",
		"ssh://fixture@example.test:2222/repo.git":         "ssh://example.test:2222/repo.git",
		"fixture@example.test:org/repo.git":                "example.test:org/repo.git",
		"example.test:org/repo.git":                        "example.test:org/repo.git",
		"/fixture/path@work":                               "/fixture/path@work",
		"../relative@work":                                 "../relative@work",
	} {
		if got := withoutCredentials(raw); got != want {
			t.Errorf("%s is sent as %s, want %s", raw, got, want)
		}
	}
}

func TestAnUploadIsTheGuestsJSONAndRefusesUnknownMembers(t *testing.T) {
	t.Parallel()
	upload := &WorktreeUpload{
		Files: []WorktreeFile{{Path: "a", Source: content("x")},
			{Path: "b", Source: WorktreeFileSource{Blob: &WorktreeBlob{OID: "o", SHA256: "s"}}, Executable: true}},
		Git: &WorktreeRepository{ObjectFormat: "sha1"},
	}
	data, err := json.Marshal(upload)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"directories":[],"files":[{"path":"a","source":{"content":"eA=="},"executable":false},` +
		`{"path":"b","source":{"blob":{"oid":"o","sha256":"s"}},"executable":true}],"nested":[],` +
		`"git":{"bundle":"","object_format":"sha1","head":"","refs":{},"index":null,"exclude":null,` +
		`"remotes":{},"objects":{},"shared_indexes":{}}}`
	if string(data) != want {
		t.Fatalf("wrote %s", data)
	}
	var read WorktreeUpload
	if err := json.Unmarshal(data, &read); err != nil || !reflect.DeepEqual(read.Files, upload.Files) {
		t.Fatalf("read %+v, %v", read, err)
	}
	for _, bad := range []string{
		strings.Replace(want, `"nested":[]`, `"nested":[],"extra":1`, 1),
		strings.Replace(want, `{"content":"eA=="}`, `{"content":"eA==","blob":{"oid":"o","sha256":"s"}}`, 1),
		strings.Replace(want, `"oid":"o",`, ``, 1),
		strings.Replace(want, `"head":"",`, ``, 1),
	} {
		if json.Unmarshal([]byte(bad), &read) == nil {
			t.Errorf("read %s", bad)
		}
	}
}
