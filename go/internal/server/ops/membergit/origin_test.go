package membergit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
)

// fixtureGit runs the fixture's own Git, without the machine's
// configuration, and returns its trimmed stdout.
func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(branviltest.GitPath(t), args...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

// seeded is an upstream repository whose main has a text, a binary and a
// directory.
func seeded(t *testing.T, root string) string {
	t.Helper()
	repository := filepath.Join(root, "upstream")
	if err := os.MkdirAll(filepath.Join(repository, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, repository, "init", "-q", "-b", "main")
	for name, content := range map[string]string{"readme": "first", "binary": "a\x00b", "docs/guide": "guide"} {
		if err := os.WriteFile(filepath.Join(repository, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixtureGit(t, repository, "add", ".")
	fixtureGit(t, repository, "commit", "-qm", "initial")
	return repository
}

func testOrigin(t *testing.T, root, upstream string) *Origin {
	t.Helper()
	o, err := OpenOrigin(t.Context(), branviltest.GitPath(t), filepath.Join(root, "host"), "owner/repo", upstream, time.Now().Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func refusal(t *testing.T, err error) *capability.Error {
	t.Helper()
	failed, ok := errors.AsType[*capability.Error](err)
	if !ok {
		t.Fatalf("not a refusal: %v", err)
	}
	return failed
}

func param(e *capability.Error, name string) string {
	for i := 0; i+1 < len(e.Params); i += 2 {
		if e.Params[i] == name {
			return e.Params[i+1]
		}
	}
	return ""
}

func TestCommitLookupPeelsTagsAndBatchesDistinctNamesInOneGit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	upstream := seeded(t, root)
	fixtureGit(t, upstream, "tag", "-am", "tag message", "annotated")
	commit := fixtureGit(t, upstream, "rev-parse", "HEAD")
	tag := fixtureGit(t, upstream, "rev-parse", "annotated")
	blob := fixtureGit(t, upstream, "rev-parse", "HEAD:readme")
	o := testOrigin(t, root, upstream)
	if err := o.Fetch(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	names := []string{commit, tag, blob}
	for n := range 997 {
		names = append(names, fmt.Sprintf("%040x", n))
	}
	for _, tc := range []struct {
		count int
		want  []string
	}{{0, nil}, {1, []string{commit}}, {1000, []string{commit, tag}}} {
		calls := 0
		present, err := existingCommits(names[:tc.count], func(input []byte) (Output, error) {
			calls++
			if got := strings.Count(string(input), "\n"); got != tc.count {
				t.Errorf("%d names asked as %d lines", tc.count, got)
			}
			return o.Git(t.Context(), input, checkCommits...)
		})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for name := range present {
			got = append(got, name)
		}
		slices.Sort(got)
		want := slices.Clone(tc.want)
		slices.Sort(want)
		if !slices.Equal(got, want) || calls != min(tc.count, 1) {
			t.Errorf("%d names: %v in %d calls, want %v", tc.count, got, calls, want)
		}
	}
}

func TestCommitLookupRejectsGitFailureAndIncompleteOrOversizedBatches(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("1", 40)
	for _, tc := range []struct {
		code   int
		stdout string
	}{{1, "commit\n"}, {0, "commit"}, {0, ""}, {0, "commit\ncommit\n"}, {0, "unmatched^{commit} missing\n"}} {
		if _, err := existingCommits([]string{name}, func([]byte) (Output, error) {
			return Output{Code: tc.code, Stdout: []byte(tc.stdout)}, nil
		}); err == nil {
			t.Errorf("%d %q was accepted", tc.code, tc.stdout)
		}
	}
	var tooMany []string
	for n := range maxOutput/(64+len("^{commit} missing\n")) + 1 {
		tooMany = append(tooMany, fmt.Sprintf("%064x", n))
	}
	for _, names := range [][]string{{"\n"}, tooMany} {
		if _, err := existingCommits(names, func([]byte) (Output, error) {
			t.Fatal("an invalid batch started Git")
			return Output{}, nil
		}); err == nil {
			t.Errorf("%d names were accepted", len(names))
		}
	}
}

func TestCompletedHistoryKeepsStaleClientRefsAndRequiresAvailableBases(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	upstream := seeded(t, root)
	base := fixtureGit(t, upstream, "rev-parse", "HEAD")
	client := filepath.Join(root, "client")
	fixtureGit(t, root, "clone", "-q", upstream, client)
	fixtureGit(t, client, "checkout", "-qb", "topic")
	if err := os.WriteFile(filepath.Join(client, "readme"), []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, client, "commit", "-qam", "local")
	fixtureGit(t, client, "tag", "-a", "local-tag", "-m", "tag")
	topic := fixtureGit(t, client, "rev-parse", "HEAD")
	tag := fixtureGit(t, client, "rev-parse", "local-tag")
	delta := filepath.Join(root, "delta.bundle")
	fixtureGit(t, client, "bundle", "create", delta, "topic", "local-tag", "^refs/remotes/origin/main")
	incoming, err := os.ReadFile(delta)
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]string{"refs/heads/topic": topic, "refs/remotes/origin/main": base, "refs/tags/local-tag": tag}
	// The server's code host advances while the client's tracking ref stays old.
	if err := os.WriteFile(filepath.Join(upstream, "readme"), []byte("server"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, upstream, "commit", "-qam", "server")
	o := testOrigin(t, root, upstream)
	if _, err := o.CompleteHistory(t.Context(), incoming, nil, refs, "refs/heads/topic"); err == nil {
		t.Fatal("history completed without its bases")
	}
	if err := o.Fetch(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		bundle   []byte
		selected map[string]string
		head     string
	}{
		{incoming, refs, "refs/heads/topic"},
		{nil, map[string]string{"refs/remotes/origin/main": base}, base},
	} {
		complete, err := o.CompleteHistory(t.Context(), tc.bundle, nil, tc.selected, tc.head)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(delta, complete, 0o600); err != nil {
			t.Fatal(err)
		}
		restored := t.TempDir()
		fixtureGit(t, restored, "init", "--bare", "-q")
		fixtureGit(t, restored, "bundle", "verify", delta)
		fixtureGit(t, restored, "bundle", "unbundle", delta)
		for name, sha := range tc.selected {
			fixtureGit(t, restored, "update-ref", name, sha)
		}
		if got := fixtureGit(t, restored, "rev-parse", "refs/remotes/origin/main"); got != base {
			t.Errorf("tracking ref %s, want %s", got, base)
		}
		if got, want := fixtureGit(t, restored, "log", "--format=%H", "refs/remotes/origin/main"), fixtureGit(t, client, "log", "--format=%H", "origin/main"); got != want {
			t.Errorf("tracking history %q, want %q", got, want)
		}
		if len(tc.selected) > 1 {
			if got, want := fixtureGit(t, restored, "log", "--format=%H", "refs/heads/topic"), fixtureGit(t, client, "log", "--format=%H", "topic"); got != want {
				t.Errorf("topic history %q, want %q", got, want)
			}
		}
		if strings.Contains(fixtureGit(t, restored, "bundle", "list-heads", delta), fixtureGit(t, upstream, "rev-parse", "HEAD")) {
			t.Error("a fetched ref escaped into the bundle")
		}
	}
}

func TestGitDiagnosticsKeepBothStreamsAndDistinguishLockTimeout(t *testing.T) {
	t.Parallel()
	_, err := Output{Code: 1, Stdout: []byte("branch rejected non-fast-forward"), Stderr: []byte("remote unavailable")}.checkedText(true)
	reason := param(refusal(t, err), "reason")
	if !strings.Contains(reason, "non-fast-forward") || !strings.Contains(reason, "remote unavailable") {
		t.Errorf("reason %q", reason)
	}
	if key := refusal(t, lockError(&base.LockTimeoutError{Path: "git.lock"})).Key; key != "capabilities.member_git.lock_timeout" {
		t.Errorf("lock timeout: %s", key)
	}
	if _, err := remaining(time.Now().Add(-time.Second)); refusal(t, err).Key != "capabilities.member_git.operation_timeout" {
		t.Errorf("deadline: %v", err)
	}
}

func TestRedirectedDestinationsAreRefusedBeforeAuthentication(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	o := testOrigin(t, root, seeded(t, root))
	if _, err := o.Git(t.Context(), nil, "config", "remote.origin.pushurl", "file:///must-not-connect"); err != nil {
		t.Fatal(err)
	}
	if err := o.Fetch(t.Context(), nil); refusal(t, err).Key != "capabilities.member_git.redirect" {
		t.Errorf("redirect: %v", err)
	}
}

func TestDeadlineAndFetchFailuresDoNotBecomeMissingObjects(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	upstream := seeded(t, root)
	o := testOrigin(t, root, upstream)
	o.deadline = time.Now().Add(-time.Second)
	if err := o.Fetch(t.Context(), nil); refusal(t, err).Key != "capabilities.member_git.operation_timeout" {
		t.Errorf("past deadline: %v", err)
	}
	o.deadline = time.Now().Add(10 * time.Second)
	if err := os.RemoveAll(upstream); err != nil {
		t.Fatal(err)
	}
	if err := o.Fetch(t.Context(), nil); err == nil {
		t.Error("a fetch of a missing remote succeeded")
	}
}

func TestObjectNamesAreFullLowercaseHashes(t *testing.T) {
	t.Parallel()
	for _, sha := range []string{"--all", "HEAD", "0000", strings.Repeat("A", 40)} {
		if object(sha) == nil || protocol.GitObject(sha) {
			t.Errorf("%q was accepted", sha)
		}
	}
	for _, sha := range []string{strings.Repeat("a", 40), strings.Repeat("b", 64)} {
		if object(sha) != nil {
			t.Errorf("%q was refused", sha)
		}
	}
}

// The host's Git reads no credential helper, not even one the repository
// configures, and only the askpass program answers; the program holds no
// credential and is gone once the process settles, also after a failure.
// The isolated environment inherits no GIT_CONFIG_COUNT to preserve.
func TestCredentialsResetHelpersAndRemoveAskpassOnFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	o := testOrigin(t, root, seeded(t, root))
	marker := filepath.Join(root, "helper-ran")
	if _, err := o.Git(t.Context(), nil, "config", "credential.helper", "!touch "+marker); err != nil {
		t.Fatal(err)
	}
	credential := base.NewGitCredential("fixture-user", "fixture-password")
	result, err := o.authenticated(t.Context(), &credential, []byte("protocol=https\nhost=fixture.invalid\n\n"), "credential", "fill")
	if err != nil {
		t.Fatal(err)
	}
	if text := result.Text(); !strings.Contains(text, "username=fixture-user") || !strings.Contains(text, "password=fixture-password") {
		t.Errorf("credential fill: %q", text)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the repository's credential helper ran")
	}
	// A copy of the askpass program the credential reaches.
	script := filepath.Join(root, "askpass-copy")
	if _, err := o.authenticated(t.Context(), &credential, nil, "-c", "alias.probe=!cp \"$GIT_ASKPASS\" "+script, "probe"); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(copied), "fixture-user") || strings.Contains(string(copied), "fixture-password") {
		t.Error("the askpass program holds the credential")
	}
	if _, err := o.authenticated(t.Context(), &credential, nil, "not-a-command"); err == nil {
		t.Error("an unknown command succeeded")
	}
	// A failing process still drops its private temporary program.
	if left, _ := os.ReadDir(filepath.Join(root, "host", "tmp")); len(left) != 0 {
		t.Errorf("temporaries left: %v", left)
	}
	// Configuration unrelated to the checked remote leaves credentials scoped.
	if _, err := o.Git(t.Context(), nil, "config", "url.file:///unrelated.insteadOf", "https://unrelated.invalid/"); err != nil {
		t.Fatal(err)
	}
	if err := o.Fetch(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestCheckoutAndWorkIDsAreDistinctBoundedAndStable(t *testing.T) {
	t.Parallel()
	var ids []string
	for _, repository := range []string{"owner/repo", "fork/repo"} {
		for slot := range 3 {
			ids = append(ids, Digest(repository, slot))
		}
	}
	for _, kind := range []string{"ticket", "chat", "manual"} {
		for _, identity := range []string{"a:b", "a/b", "é", "é", strings.Repeat("x", 1000)} {
			ids = append(ids, Digest(kind, identity))
		}
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	if len(slices.Compact(unique)) != len(ids) {
		t.Error("two IDs collide")
	}
	for _, id := range ids {
		if len(id) != 64 || !protocol.GitObject(id) {
			t.Errorf("ID %q", id)
		}
	}
}

func TestBinaryBundleFailuresNeverEnterDiagnosticsAndTextIsBounded(t *testing.T) {
	t.Parallel()
	for _, stderr := range [][]byte{nil, []byte("bundle failed")} {
		_, err := Output{Code: 1, Stdout: bytes.Repeat([]byte{255}, 1<<20), Stderr: stderr}.checkedBundle()
		reason := param(refusal(t, err), "reason")
		if strings.ContainsRune(reason, utf8.RuneError) || len(reason) > 4096 {
			t.Errorf("reason of %d bytes", len(reason))
		}
	}
	output := Output{Code: 1, Stdout: []byte("[rejected] topic"), Stderr: []byte("push failed")}
	if _, err := output.checked(); param(refusal(t, err), "reason") != "push failed" {
		t.Errorf("stderr: %v", err)
	}
	if _, err := output.checkedText(true); param(refusal(t, err), "reason") != "[rejected] topic\npush failed" {
		t.Errorf("both: %v", err)
	}
	if _, err := (Output{Code: 1, Stdout: bytes.Repeat([]byte("x"), 5000)}).checkedText(true); param(refusal(t, err), "reason") != "" {
		t.Errorf("oversized: %v", err)
	}
}
