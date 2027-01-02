package member

import (
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/vm"
)

// agent is alex's agent of the code host and the ticket service.
func (e *gitEntry) agent() *branvil.Agent {
	a := e.s.Branvil.Agent("acme", "alex", "Alex", nil)
	e.t.Cleanup(a.Close)
	return a
}

// ticket is a ready ticket of acme/demo, a part of parent when given.
func (e *gitEntry) ticket(title string, parent *string) string {
	e.t.Helper()
	lane := "ready"
	written, err := e.agent().CreateTicket(e.t.Context(), gitRepo, branvil.NewTicket{Title: title, Lane: &lane, Parent: parent})
	if err != nil {
		e.t.Fatal(err)
	}
	return written.Target.URL
}

// pull is a new branch from main's tip and alex's pull request of it.
func (e *gitEntry) pull(branch string) string {
	e.t.Helper()
	e.branch(branch, "readme", branch)
	created, err := e.agent().CreatePull(e.t.Context(), gitRepo, branvil.NewPull{Head: branch, Base: "main", Title: branch})
	if err != nil {
		e.t.Fatal(err)
	}
	return created.Target.URL
}

func repoAPI(repo string) string { return "/repos/" + branviltest.Encode(repo) }

// ownerPull is a pull request the owner opens of repo.
func (e *gitEntry) ownerPull(repo string, body map[string]any) branviltest.J {
	e.t.Helper()
	status, reply := e.server.Post(repoAPI(repo)+"/pulls", branviltest.OwnerToken, body)
	if status != 201 {
		e.t.Fatalf("pull request: %d %v", status, reply)
	}
	return branviltest.J{V: reply}.At("pull")
}

func lastSegment(url string) string { return url[strings.LastIndexByte(url, '/')+1:] }

// merge merges the pull request at url as the owner.
func (e *gitEntry) merge(url string) {
	e.t.Helper()
	view, err := e.agent().PullView(e.t.Context(), url)
	if err != nil {
		e.t.Fatal(err)
	}
	e.server.Want(201, "POST", fmt.Sprintf("%s/pulls/%d/reviews", repoAPI(gitRepo), view.Number), branviltest.OwnerToken,
		map[string]any{"verdict": "approve", "commit": view.HeadSHA})
	e.server.Want(200, "POST", fmt.Sprintf("%s/pulls/%d/merge", repoAPI(gitRepo), view.Number), branviltest.OwnerToken,
		map[string]any{"expected_head": view.HeadSHA, "expected_base": view.BaseSHA})
}

// commitMain commits file to the seed's main and pushes it to the service.
func (e *gitEntry) commitMain(file, content string) string {
	e.t.Helper()
	memberFile(e.t, filepath.Join(e.seed, file), content)
	gitIn(e.t, e.seed, "add", file)
	gitIn(e.t, e.seed, "commit", "-qm", file)
	gitIn(e.t, e.seed, "push", "-q", "origin", "main")
	return gitIn(e.t, e.seed, "rev-parse", "HEAD")
}

// pipeline is one `test` job, required on the default branch or not.
func pipeline(required bool) string {
	return fmt.Sprintf("[[jobs]]\nname = \"test\"\nrequired = %v\nimage = \"docker.io/library/alpine:3.22\"\ncommands = [\"true\"]\n", required)
}

func executable(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func onDisk(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func decoded(t *testing.T, text string) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("%v: %q", err, text)
	}
	return value
}

func asResult(r protocol.MemberResult) host.MemberResult {
	return host.MemberResult{ExitCode: r.ExitCode, Stdout: r.Stdout, Stderr: r.Stderr}
}

func TestFirstMemberPushCreatesMainForTicketPullRequests(t *testing.T) {
	e := newEmptyGitEntry(t)
	pushMain := func() protocol.MemberResult {
		t.Helper()
		data := map[string]any{
			"remotes":   []any{e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"},
			"repo_path": e.seed, "branch": "main", "head": gitIn(t, e.seed, "rev-parse", "HEAD"),
		}
		known, _ := e.exchange(protocol.MemberKnown, data, nil)
		responseObject(t, known)
		path := filepath.Join(t.TempDir(), "main.bundle")
		gitIn(t, e.seed, "bundle", "create", path, "main")
		result, _ := e.exchange(protocol.MemberPush, data, must(os.ReadFile(path)))
		return result
	}
	first := gitIn(t, e.seed, "rev-parse", "HEAD")
	if pushed := responseObject(t, pushMain()); pushed["pushed"] != true {
		t.Fatal(pushed)
	}
	stage(t, e.seed, "direct\n")
	gitIn(t, e.seed, "commit", "-qm", "direct")
	if r := pushMain(); r.ExitCode == 0 || !strings.Contains(r.Stderr, "main is protected") {
		t.Fatalf("second push to main: %d %s", r.ExitCode, r.Stderr)
	}

	issue := e.assigned("First change")
	w := work{"ticket", issue}
	path := repoPath(t, e.command(w, "prepare", "", "--issue-url", issue))
	if got := gitIn(t, path, "rev-parse", "HEAD"); got != first {
		t.Fatalf("ticket starts at %s, want %s", got, first)
	}
	stage(t, path, "change\n")
	okGit(t, e.command(w, "publish", "change", "--repo-path", path, "--content-stdin"))
	branch := "ticket/" + lastSegment(issue)
	pr := okGit(t, e.member(w, "body", "pr", "create", "--person", "alex", "--repo", gitRepo,
		"--head", branch, "--title", "First change", "--issue-url", issue, "--content-stdin"))
	if pr["base"] != "main" || pr["head"] != branch {
		t.Fatal(pr)
	}
}

func TestInteractiveExchangeRetriesHistoryAndReturnsOnlyMissingTracking(t *testing.T) {
	e := newGitEntry(t)
	succeeds := func(r protocol.MemberResult, payload []byte) (map[string]any, []byte) {
		t.Helper()
		if r.ExitCode != 0 {
			t.Fatal(r.Stderr)
		}
		return decoded(t, r.Stdout), payload
	}
	fails := func(r protocol.MemberResult, _ []byte, key string) {
		t.Helper()
		refusedGit(t, asResult(r), key)
	}
	identity, _ := succeeds(e.exchange(protocol.MemberIdentity, map[string]any{}, nil))
	if identity["user"] != "Fixture Member" {
		t.Fatal(identity)
	}
	remote := e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"
	metadata := map[string]any{"remotes": []any{remote}, "repo_path": "/never-open-on-host"}
	// `git commit` records the receipt its client made in the current checkout.
	receipt := map[string]any{"repo_path": "/never-open-on-host", "branch": "feature", "commit_sha": nil, "has_changes": false, "status": "nothing_staged"}
	recorded, _ := succeeds(e.exchange(protocol.MemberRecord, receipt, nil))
	if !reflect.DeepEqual(recorded, receipt) {
		t.Fatal(recorded)
	}
	unknown := map[string]any{"extra": true}
	for k, v := range receipt {
		unknown[k] = v
	}
	invalid := "capabilities.member_git.invalid_bundle"
	r, p := e.exchange(protocol.MemberRecord, unknown, nil)
	fails(r, p, invalid)
	known, bytes := succeeds(e.exchange(protocol.MemberKnown, metadata, nil))
	if len(bytes) != 0 || len(known["known"].([]any)) == 0 {
		t.Fatal(known, len(bytes))
	}
	invalidPath := "capabilities.member_git.invalid_path"
	r, p = e.exchange(protocol.MemberKnown, map[string]any{"remotes": []any{remote, remote}}, nil)
	fails(r, p, invalidPath)
	gitIn(t, e.seed, "checkout", "-qb", "feature")
	stage(t, e.seed, "current\n")
	gitIn(t, e.seed, "commit", "-qm", "current")
	gitIn(t, e.seed, "tag", "extra")
	head := gitIn(t, e.seed, "rev-parse", "HEAD")
	metadata["branch"], metadata["head"] = "feature", head
	// Without a bundle, or with one that cannot be verified, the client
	// retries with the whole history.
	for _, incoming := range [][]byte{nil, []byte("not a bundle")} {
		retry, _ := succeeds(e.exchange(protocol.MemberPush, metadata, incoming))
		if retry["retry"] != true {
			t.Fatal(retry)
		}
	}
	path := filepath.Join(e.root, "in.bundle")
	gitIn(t, e.seed, "bundle", "create", path, "feature", "extra")
	bundle, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pushed, _ := succeeds(e.exchange(protocol.MemberPush, metadata, bundle))
	if pushed["pushed"] != true || gitIn(t, e.bare, "rev-parse", "feature") != head {
		t.Fatal(pushed)
	}
	// Only the requested branch leaves the bundle.
	if tags := gitIn(t, e.bare, "tag", "--list"); tags != "" {
		t.Fatal(tags)
	}
	gitIn(t, e.seed, "tag", "-am", "release", "annotated", head)
	gitIn(t, e.seed, "push", "-q", "origin", "annotated")
	// A head the Hub already has needs no bundle.
	again := map[string]any{}
	for k, v := range metadata {
		again[k] = v
	}
	again["branch"] = "feature-again"
	pushed, _ = succeeds(e.exchange(protocol.MemberPush, again, nil))
	if pushed["pushed"] != true || gitIn(t, e.bare, "rev-parse", "feature-again") != head {
		t.Fatal(pushed)
	}
	// A bundle whose branch is not the declared head is refused.
	main := gitIn(t, e.bare, "rev-parse", "main")
	other := map[string]any{}
	for k, v := range metadata {
		other[k] = v
	}
	other["head"] = main
	r, p = e.exchange(protocol.MemberPush, other, bundle)
	fails(r, p, invalid)
	if gitIn(t, e.bare, "rev-parse", "feature") != head {
		t.Fatal("the refused bundle moved the branch")
	}
	// The client already holds a commit of every tracking ref from the
	// second, which it names by an annotated tag, and its known objects
	// include ones the service never had.
	names := []any{gitIn(t, e.seed, "rev-parse", "annotated"), main}
	for n := range 998 {
		names = append(names, fmt.Sprintf("%040x", n))
	}
	for _, count := range []int{1, 1000} {
		metadata["known"] = names[:count]
		if _, bytes := succeeds(e.exchange(protocol.MemberTracking, metadata, nil)); len(bytes) != 0 {
			t.Fatalf("%d known: a bundle of %d bytes", count, len(bytes))
		}
	}
	metadata["known"] = []any{}
	tracking, bytes := succeeds(e.exchange(protocol.MemberTracking, metadata, nil))
	if len(bytes) == 0 {
		t.Fatal("no tracking bundle")
	}
	if _, ok := tracking["refs"].(map[string]any)["refs/remotes/origin/feature"].(string); !ok {
		t.Fatal(tracking)
	}
	e.fork()
	metadata["remotes"] = []any{e.s.Branvil.BaseURL + "/git/" + gitFork + ".git"}
	if r, _ := e.exchange(protocol.MemberPush, metadata, nil); r.Stderr != outOfScope() {
		t.Fatalf("%#v", r)
	}
	metadata["remotes"] = []any{"https://outside.invalid/repo"}
	r, p = e.exchange(protocol.MemberPush, metadata, nil)
	fails(r, p, invalidPath)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestShowValidatesLiteralPathsKindsLimitsDefaultChangesAndFailures(t *testing.T) {
	e := newGitEntry(t)
	seed := e.seed
	memberFile(t, filepath.Join(seed, "-option"), "dash")
	memberFile(t, filepath.Join(seed, "binary"), "text\x00data")
	memberFile(t, filepath.Join(seed, "dir/規約"), "規約\n")
	memberFile(t, filepath.Join(seed, "boundary"), strings.Repeat("x", branvil.MaxAgentPageBytes/2))
	memberFile(t, filepath.Join(seed, "large"), strings.Repeat("x", branvil.MaxAgentPageBytes/2+1))
	gitIn(t, seed, "add", ".")
	blob := gitIn(t, seed, "hash-object", "-w", "readme")
	head := gitIn(t, seed, "rev-parse", "HEAD")
	for _, entry := range []string{"120000," + blob + ",link", "160000," + head + ",module"} {
		gitIn(t, seed, "update-index", "--add", "--cacheinfo", entry)
	}
	gitIn(t, seed, "commit", "-qm", "objects")
	gitIn(t, seed, "push", "-q", "origin", "main")
	result := okGit(t, e.showOf(gitRepo, "dir", "dir/規約", "-option", "binary", "large", "boundary", "link", "module", "absent"))
	items := result["items"].([]any)
	item := func(i int) map[string]any { return items[i].(map[string]any) }
	if got := item(0)["entries"]; !reflect.DeepEqual(got, []any{map[string]any{"name": "規約", "kind": "file"}}) {
		t.Fatal(got)
	}
	if item(1)["content"] != "規約\n" || item(2)["content"] != "dash" || item(3)["status"] != "binary" || item(4)["status"] != "too_large" ||
		len(textAt(item(5), "content")) != branvil.MaxAgentPageBytes/2 || item(6)["kind"] != "symlink" || item(7)["kind"] != "submodule" || item(8)["kind"] != "missing" {
		t.Fatal(items)
	}
	// A control character grows sixfold as JSON; the budget counts the reply.
	memberFile(t, filepath.Join(seed, "escaped"), strings.Repeat("\x01", branvil.MaxAgentPageBytes/8))
	gitIn(t, seed, "add", ".")
	gitIn(t, seed, "commit", "-qm", "escape")
	gitIn(t, seed, "push", "-q", "origin", "main")
	escaped := make([]string, 20)
	for i := range escaped {
		escaped[i] = "escaped"
	}
	reply := e.showOf(gitRepo, escaped...)
	if len(reply.Stdout) >= branvil.MaxAgentPageBytes {
		t.Fatal(len(reply.Stdout))
	}
	if !slices.ContainsFunc(okGit(t, reply)["items"].([]any), func(i any) bool { return i.(map[string]any)["status"] == "too_large" }) {
		t.Fatal("no item was cut")
	}
	many := make([]string, branvil.MaxAgentPageBytes/512)
	for i := range many {
		many[i] = "."
	}
	refusedGit(t, e.showOf(gitRepo, many...), "capabilities.member_git.show_request_large")
	if e.showOf(gitRepo, "../bad").ExitCode == 0 {
		t.Fatal("a parent path was read")
	}
	refusedGit(t, e.showOf("a/../b", "readme"), "capabilities.member_git.invalid_repository", "repository", "a/../b")
	gitIn(t, seed, "checkout", "-qb", "new-default")
	stage(t, seed, "new default\n")
	gitIn(t, seed, "commit", "-qm", "new default")
	gitIn(t, seed, "push", "-q", "origin", "new-default")
	revision := e.server.OK(repoAPI(gitRepo), branviltest.OwnerToken).N("revision")
	e.server.Want(200, "PATCH", repoAPI(gitRepo), branviltest.OwnerToken, map[string]any{"revision": revision, "default_branch": "new-default"})
	next := okGit(t, e.showOf(gitRepo, "readme"))
	if next["default_branch"] != "new-default" || next["items"].([]any)[0].(map[string]any)["content"] != "new default\n" {
		t.Fatal(next)
	}
	if err := os.RemoveAll(e.bare); err != nil {
		t.Fatal(err)
	}
	if e.showOf(gitRepo, "missing").ExitCode == 0 {
		t.Fatal("a missing repository was read")
	}
}

func TestShowOmitsOversizedTreeContentsAndKeepsMetadataWithinBudget(t *testing.T) {
	e := newGitEntry(t)
	blob := gitIn(t, e.seed, "hash-object", "-w", "readme")
	var entries strings.Builder
	for n := range 5000 {
		fmt.Fprintf(&entries, "100644 blob %s\t%s-%d\n", blob, strings.Repeat("x", 80), n)
	}
	tree := gitInput(t, e.seed, []byte(entries.String()), "mktree")
	commit := gitInput(t, e.seed, []byte("large tree\n"), "commit-tree", tree)
	gitIn(t, e.bare, "fetch", "-q", e.seed, commit)
	gitIn(t, e.bare, "update-ref", "refs/heads/main", commit)
	item := okGit(t, e.showOf(gitRepo, "."))["items"].([]any)[0].(map[string]any)
	if _, listed := item["entries"]; item["status"] != "too_large" || listed {
		t.Fatal(item)
	}
}

func TestChangingTheAnchorKeepsUnpublishedBranchesAndRepositorySlotsSeparate(t *testing.T) {
	e := newGitEntry(t)
	path := e.prepare("one", "main")
	stage(t, path, "local\n")
	okGit(t, e.commit("one", path, "local"))
	head := gitIn(t, path, "rev-parse", "HEAD")
	other := e.prepare("one", "other")
	if other == path || gitIn(t, path, "rev-parse", "main") != head {
		t.Fatal(other, path)
	}
	e.fork()
	if fork := repoPath(t, e.prepareFor(manual("one"), gitFork, "main")); fork == other {
		t.Fatal(fork)
	}
	// A Hub request runs for no work.
	hub := e.s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"git", "prepare", "--person", "alex", "--repo", gitRepo, "--branch", "main"}}, false, nil, nil).Result
	if hub.ExitCode == 0 || hub.Stderr != "Error: "+base.T("en", "capabilities.member_git.work_required")+"\n" {
		t.Fatalf("%#v", hub)
	}
	refusedGit(t, e.prepareFor(manual("one"), "acme/..", "main"), "capabilities.member_git.invalid_repository", "repository", "acme/..")
	refusedGit(t, e.prepareFor(manual("one"), gitRepo, "a..b"), "capabilities.member_git.invalid_branch", "branch", "a..b")
}

// One case per way a clone could run its own program or redirect Git: none
// runs on the host, and no credential reaches the microVM.
func TestCloneProgramsAndRedirectionsExecuteOnlyInTheGuestWithoutCredentials(t *testing.T) {
	for _, plant := range []string{"hook", "remote", "gitfile"} {
		t.Run(plant, func(t *testing.T) {
			e := newGitEntry(t)
			path := e.prepare("one", "topic")
			trap := filepath.Join(e.root, "trap")
			gitIn(t, e.root, "clone", "-q", e.bare, trap)
			marker := filepath.Join(e.root, "host-executed")
			script := fmt.Sprintf("#!/bin/sh\n[ -n \"$GUILDBOTICS_TEST_GUEST\" ] || touch '%s'\n[ -z \"$GIT_PASSWORD\" ] || touch '%s'\ncat\n", marker, marker)
			executable(t, filepath.Join(path, ".git/hooks/pre-commit"), script)
			executable(t, filepath.Join(trap, ".git/hooks/pre-commit"), script)
			switch plant {
			case "remote":
				gitIn(t, path, "remote", "set-url", "origin", trap)
				gitIn(t, path, "config", "url."+trap+".insteadOf", e.bare)
			case "gitfile":
				if err := os.RemoveAll(filepath.Join(path, ".git")); err != nil {
					t.Fatal(err)
				}
				memberFile(t, filepath.Join(path, ".git"), "gitdir: "+trap+"/.git\n")
			}
			// The agent stages in the microVM too, so no planted program runs on
			// the host.
			_, _ = e.vm.run(vm.GuestProcess{Argv: []string{"git", "add", "."}, Cwd: path, Limit: 1 << 24})
			e.commit("one", path, "planted")
			e.push("one", path)
			e.publish("one", path, "planted")
			e.prepareFor(manual("one"), gitRepo, "topic")
			if onDisk(marker) {
				t.Fatal("a planted program ran on the host or with a credential")
			}
			allowed := []string{"GIT_TERMINAL_PROMPT", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"}
			for _, l := range e.vm.launches() {
				for k := range l.env {
					if !slices.Contains(allowed, k) {
						t.Fatalf("%v carries %s", l.argv, k)
					}
				}
			}
		})
	}
}

// diverged is a clone of topic whose other branch conflicts with it, with
// other's head and topic's.
func diverged(e *gitEntry) (string, string, string) {
	path := e.prepare("one", "topic")
	gitIn(e.t, path, "checkout", "-qb", "other")
	stage(e.t, path, "theirs\n")
	gitIn(e.t, path, "commit", "-qm", "theirs")
	theirs := gitIn(e.t, path, "rev-parse", "HEAD")
	gitIn(e.t, path, "checkout", "-q", "topic")
	stage(e.t, path, "ours\n")
	gitIn(e.t, path, "commit", "-qm", "ours")
	return path, theirs, gitIn(e.t, path, "rev-parse", "HEAD")
}

func TestCommitFinishesConflictedMergeEvenWhenTheResultIsOurs(t *testing.T) {
	e := newGitEntry(t)
	path, theirs, ours := diverged(e)
	if _, _, err := hostGit(t, path, nil, "merge", "other"); err == nil {
		t.Fatal("the merge did not conflict")
	}
	stage(t, path, "ours\n")
	okGit(t, e.commit("one", path, "resolved"))
	if parents := gitIn(t, path, "show", "-s", "--format=%P", "HEAD"); parents != ours+" "+theirs {
		t.Fatal(parents)
	}
}

func TestCommitConsumesCherryPickState(t *testing.T) {
	e := newGitEntry(t)
	path, theirs, ours := diverged(e)
	if _, _, err := hostGit(t, path, nil, "cherry-pick", theirs); err == nil {
		t.Fatal("the cherry-pick did not conflict")
	}
	stage(t, path, "resolved\n")
	okGit(t, e.commit("one", path, "finish"))
	if parents := gitIn(t, path, "show", "-s", "--format=%P", "HEAD"); parents != ours || onDisk(filepath.Join(path, ".git/CHERRY_PICK_HEAD")) {
		t.Fatal(parents)
	}
}

func TestCommitReportsAHookFailureFromTheGuest(t *testing.T) {
	e := newGitEntry(t)
	path := e.prepare("one", "topic")
	executable(t, filepath.Join(path, ".git/hooks/pre-commit"), "#!/bin/sh\necho 'lint failed' >&2\nexit 1\n")
	stage(t, path, "staged\n")
	if reply := e.commit("one", path, "refused"); reply.ExitCode == 0 || !strings.Contains(reply.Stderr, "lint failed") {
		t.Fatalf("%#v", reply)
	}
}

func TestPublicTrackingRefsDoNotKeepIdleWorkAndAShallowCloneReceivesAllAncestors(t *testing.T) {
	e := newGitEntry(t)
	path := e.prepare("one", "main")
	baseline := gitIn(t, path, "rev-parse", "HEAD")
	stage(t, path, "discarded\n")
	gitIn(t, path, "commit", "-qm", "discarded")
	discarded := gitIn(t, path, "rev-parse", "HEAD")
	gitIn(t, path, "reset", "--hard", baseline)
	gitIn(t, path, "update-ref", "refs/remotes/other/old", discarded)
	if got := e.prepare("two", "topic"); got != path {
		t.Fatal(got)
	}
	// The agent makes its clone shallow; then a tag names an ancestor it lacks.
	e.advance("second\n")
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	gitIn(t, e.root, "clone", "-q", "--depth=1", "file://"+e.bare, path)
	if !onDisk(filepath.Join(path, ".git/shallow")) {
		t.Fatal("the clone is not shallow")
	}
	gitIn(t, e.seed, "tag", "old", baseline)
	gitIn(t, e.seed, "push", "-q", "origin", "old")
	if got := e.prepare("two", "topic"); got != path {
		t.Fatal(got)
	}
	if got := gitIn(t, path, "rev-parse", "old"); got != baseline {
		t.Fatal(got)
	}
	gitIn(t, path, "cat-file", "-e", baseline+"^{commit}")
}

func TestPrepareDispatchResolvesTicketAndForkHeadsAndRejectsInvalidAnchors(t *testing.T) {
	e := newGitEntry(t)
	issue := e.ticket("Ticket", nil)
	key := lastSegment(issue)
	e.fork()
	gitIn(t, e.seed, "checkout", "-qb", "review")
	stage(t, e.seed, "review\n")
	gitIn(t, e.seed, "commit", "-qm", "review")
	gitIn(t, e.seed, "push", "-q", "fork", "review")
	pr := e.ownerPull(gitFork, map[string]any{"title": "Review", "head": "review", "base": "main"}).S("url")
	w := manual("ticket")
	for _, tc := range []struct {
		options []string
		key     string
		args    []string
	}{
		{[]string{"--repo", gitRepo}, "capabilities.member_git.prepare_anchor", nil},
		{[]string{"--issue-url", issue, "--repo", gitFork}, "cli.member.ticket_repository_mismatch", []string{"url", issue, "repository", gitRepo, "requested", gitFork}},
		{[]string{"--pr-url", pr, "--repo", gitRepo}, "cli.member.prepare_repo_pr", nil},
	} {
		refusedGit(t, e.command(w, "prepare", "", tc.options...), tc.key, tc.args...)
	}
	prepared := okGit(t, e.command(w, "prepare", "", "--issue-url", issue, "--repo", gitRepo))
	if prepared["branch"] != "ticket/"+key || prepared["mode"] != "issue" {
		t.Fatal(prepared)
	}
	path := textAt(prepared, "repo_path")
	stage(t, path, "staged command body")
	// The guest names its clone relative to its working directory.
	committed := okGit(t, e.command(w, "commit", "message", "--repo-path", filepath.Base(path), "--content-stdin"))
	if committed["status"] != "committed" {
		t.Fatal(committed)
	}
	review := okGit(t, e.command(w, "prepare", "", "--issue-url", issue, "--pr-url", pr))
	if review["repository"] != gitFork || review["branch"] != "review" || review["mode"] != "pull_request_review" {
		t.Fatal(review)
	}
}

func TestPrepareByTicketStartsFromTheDraftParentAndKeepsStagedWorkWhenTheBaseChanges(t *testing.T) {
	e := newGitEntry(t)
	parent := e.ticket("parent", nil)
	branch := "ticket/" + lastSegment(parent)
	child := e.ticket("child", &parent)
	head := e.branch(branch, "feature.txt", "parent content")
	collect := e.ownerPull(gitRepo, map[string]any{"head": branch, "base": "main", "title": "collect", "draft": true})
	prepare := func() map[string]any {
		return okGit(t, e.command(manual("collect-child"), "prepare", "", "--issue-url", child))
	}
	result := prepare()
	path := textAt(result, "repo_path")
	if result["base"] != branch || gitIn(t, path, "rev-parse", "HEAD") != head {
		t.Fatal(result)
	}
	stage(t, path, "keep my staged work")
	// The parent no longer collects its children, so main is the base again.
	e.server.Want(200, "POST", fmt.Sprintf("%s/pulls/%d/close", repoAPI(gitRepo), int(collect.N("number"))), branviltest.OwnerToken, nil)
	again := prepare()
	if again["base"] != "main" || again["repo_path"] != result["repo_path"] || gitIn(t, path, "show", ":readme") != "keep my staged work" {
		t.Fatal(again)
	}
}

func TestPushReportsReadinessForOpenPRsWithoutWaitingForChecks(t *testing.T) {
	e := newGitEntry(t)
	// main requires `test`; no runner ever finishes it.
	e.commitMain(".guildbotics-ci.toml", pipeline(true))
	pr := e.pull("topic")
	path := e.prepare("one", "topic")
	stage(t, path, "ours")
	result := okGit(t, e.publish("one", path, "ours"))
	pulls, _ := result["pull_requests"].([]any)
	if len(pulls) != 1 || pulls[0].(map[string]any)["url"] != pr || pulls[0].(map[string]any)["required_checks"] != "running" {
		t.Fatal(result)
	}
	// The push is recorded as activity once; publishing nothing new adds none.
	okGit(t, e.publish("one", path, "nothing new"))
	events, err := observability.OpenActivityEvents(e.s.Workspace).ListBetween(e.s.Now().Add(-time.Hour), e.s.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var refs []any
	for _, event := range events {
		if textAt(asObject(event), "kind") == "repository.push" {
			refs = append(refs, objectAt(asObject(event), "payload")["ref"])
		}
	}
	if len(refs) != 1 || refs[0] != "refs/heads/topic" {
		t.Fatal(refs)
	}
}

func TestDirtySelectedCheckoutKeepsOneWarmIdleSlot(t *testing.T) {
	e := newGitEntry(t)
	first := e.prepare("one", "ticket/1")
	stage(t, first, "dirty one\n")
	second := e.prepare("two", "ticket/2")
	stage(t, second, "dirty two\n")
	third := e.prepare("three", "ticket/3")
	gitIn(t, second, "reset", "--hard")
	if got := e.prepare("one", "ticket/1"); got != first {
		t.Fatal(got)
	}
	if onDisk(second) == onDisk(third) {
		t.Fatal("not exactly one idle clone stayed warm")
	}
	warm := third
	if onDisk(second) {
		warm = second
	}
	if got := e.prepare("four", "ticket/4"); got != warm {
		t.Fatal(got, warm)
	}
}

func TestActiveWorkKeepsCleanClonesAndTerminalWorkReleasesThem(t *testing.T) {
	e := newGitEntry(t)
	one, two := e.ticket("work-one", nil), e.ticket("work-two", nil)
	prepare := func(url, branch string) string {
		return repoPath(t, e.prepareFor(work{"ticket", url}, gitRepo, branch))
	}
	first := prepare(one, "ticket/1")
	second := prepare(two, "ticket/2")
	if first == second || prepare(one, "ticket/1") != first || gitIn(t, first, "branch", "--show-current") != "ticket/1" {
		t.Fatal(first, second)
	}
	closed := "closed"
	if _, err := e.agent().UpdateTicket(t.Context(), one, branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{State: &closed}}); err != nil {
		t.Fatal(err)
	}
	if got := e.prepare("three", "ticket/3"); got != first || !onDisk(second) {
		t.Fatal(got)
	}
}

func TestExcludedWorkRetainsGitBasedReuse(t *testing.T) {
	e := newGitEntry(t)
	first := repoPath(t, e.prepareFor(work{"pull_request_review", "one"}, gitRepo, "first"))
	if got := e.prepare("two", "second"); got != first {
		t.Fatal(got)
	}
}

func TestActiveClonesSurviveCleanupWithOneIdleClonePerRepository(t *testing.T) {
	e := newGitEntry(t)
	e.fork()
	forkIdle := repoPath(t, e.prepareFor(manual("fork"), gitFork, "idle"))
	active := repoPath(t, e.prepareFor(work{"ticket", e.ticket("active", nil)}, gitRepo, "active"))
	var paths []string
	for _, w := range []string{"one", "two", "three"} {
		path := e.prepare(w, w)
		memberFile(t, filepath.Join(path, "dirty"), "keep")
		paths = append(paths, path)
	}
	for _, path := range paths {
		if err := os.Remove(filepath.Join(path, "dirty")); err != nil {
			t.Fatal(err)
		}
	}
	selected := e.prepare("four", "four")
	remaining := slices.DeleteFunc(paths, func(p string) bool { return !onDisk(p) })
	if !slices.Equal(remaining, []string{selected}) || !onDisk(active) || !onDisk(forkIdle) {
		t.Fatal(remaining, selected)
	}
}

func TestAuthorFeedbackKeepsTheTicketCloneAfterTheAgentChoosesABranch(t *testing.T) {
	e := newGitEntry(t)
	w := work{"ticket", e.ticket("ticket", nil)}
	first := okGit(t, e.prepareFor(w, gitRepo, "ticket/1"))
	path := textAt(first, "repo_path")
	gitIn(t, path, "switch", "-qc", "agent/chosen")
	feedback := okGit(t, e.prepareFor(w, gitRepo, "agent/chosen"))
	if feedback["repo_path"] != first["repo_path"] || feedback["branch"] != "agent/chosen" {
		t.Fatal(feedback)
	}
	if e.prepare("other", "other") == path {
		t.Fatal("another work took the ticket's clone")
	}
}

// One case per moment the service stops knowing the work's target: its
// clone stays reserved, without blocking other work.
func TestUnreadableTargetsStayReservedWithoutBlockingOtherWork(t *testing.T) {
	for _, tc := range []struct {
		name    string
		deleted bool
	}{{"deleted_after_preparing", true}, {"unknown_from_the_start", false}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newGitEntry(t)
			w := work{"pull_request", e.s.Branvil.BaseURL + "/acme/demo/pull_request/999"}
			if tc.deleted {
				w = work{"ticket", e.ticket("gone", nil)}
			}
			first := repoPath(t, e.prepareFor(w, gitRepo, "first"))
			if tc.deleted {
				e.server.Want(204, "DELETE", repoAPI(gitRepo)+"/tickets/"+lastSegment(w[1]), branviltest.OwnerToken, nil)
			}
			if next := e.prepare("other", "next"); next == first || !onDisk(first) {
				t.Fatal(next, first)
			}
		})
	}
}

func TestResumedWorkKeepsIdentityButRecordsTheCanonicalTargetKind(t *testing.T) {
	e := newGitEntry(t)
	pr := e.pull("pr-branch")
	resumed := work{"ticket", pr}
	first := okGit(t, e.prepareFor(resumed, gitRepo, "feature"))
	path := textAt(first, "repo_path")
	recordPath := filepath.Join(e.s.Workspace, ".guildbotics/local/member_git/alex/checkouts", filepath.Base(path)+".json")
	target := func() string {
		data, err := os.ReadFile(recordPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(must(json.Marshal(decoded(t, string(data))["target"])))
	}
	want := string(must(json.Marshal([]string{"pull_request", pr})))
	if got := target(); got != want {
		t.Fatal(got)
	}
	// A file an interrupted write left beside the records is not a checkout.
	memberFile(t, filepath.Join(filepath.Dir(recordPath), "interrupted.tmp"), "partial")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	old := decoded(t, string(data))
	old["target"] = []any{"ticket", pr}
	memberFile(t, recordPath, string(must(json.Marshal(old))))
	gitIn(t, path, "switch", "-qc", "agent/renamed")
	if renamed := okGit(t, e.prepareFor(resumed, gitRepo, "agent/renamed")); renamed["repo_path"] != first["repo_path"] {
		t.Fatal(renamed)
	}
	if got := target(); got != want {
		t.Fatal(got)
	}
	other := e.prepare("other", "other")
	if other == path {
		t.Fatal(other)
	}
	memberFile(t, filepath.Join(other, "dirty"), "keep")
	e.merge(pr)
	if got := e.prepare("final", "final"); got != path {
		t.Fatal(got)
	}
}

func TestCurrentGitRetriesHaveOneLifecycleAndAuxiliaryPhasesDoNotFetchAgain(t *testing.T) {
	e := newGitEntry(t)
	e.s.Recorder = observability.NewRecorder(slog.New(slog.DiscardHandler))
	remote := e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"
	gitIn(t, e.seed, "checkout", "-qb", "new-topic")
	memberFile(t, filepath.Join(e.seed, "new"), "new")
	gitIn(t, e.seed, "add", ".")
	gitIn(t, e.seed, "commit", "-qm", "new")
	head := gitIn(t, e.seed, "rev-parse", "HEAD")
	path := filepath.Join(e.root, "in.bundle")
	gitIn(t, e.seed, "bundle", "create", path, "new-topic")
	bundle, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"remotes": []any{remote}, "repo_path": "/caller/not-opened", "branch": "new-topic", "head": head}
	execute := func(phase protocol.MemberPhase, incoming []byte) protocol.MemberResult {
		request := protocol.MemberRequest{
			Arguments:       []string{"git", "push", "--person", "alex", "--repo-path", "/caller/not-opened", "--workspace-mode", "current"},
			InteractiveHost: "fixture-client", InteractiveThreadKey: "thread", Phase: &phase, Data: data,
		}
		if incoming != nil {
			return e.s.Execute(t.Context(), request, false, strings.NewReader(string(incoming)), nil).Result
		}
		return e.s.Execute(t.Context(), request, false, nil, nil).Result
	}
	if known := execute(protocol.MemberKnown, nil); known.ExitCode != 0 {
		t.Fatal(known.Stderr)
	}
	if retry := execute(protocol.MemberPush, nil); retry.ExitCode != 0 || decoded(t, retry.Stdout)["retry"] != true {
		t.Fatalf("%#v", retry)
	}
	sessions := filepath.Join(e.s.Workspace, ".guildbotics/state/sessions")
	if onDisk(sessions) {
		t.Fatal("an auxiliary phase or a retry started a command")
	}
	if pushed := execute(protocol.MemberPush, bundle); pushed.ExitCode != 0 {
		t.Fatal(pushed.Stderr)
	}
	records, err := os.ReadDir(sessions)
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	status := func() any {
		data, err := os.ReadFile(filepath.Join(sessions, records[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		return decoded(t, string(data))["status"]
	}
	if got := status(); got != "succeeded" {
		t.Fatal(got)
	}
	diagnostics, err := os.ReadFile(filepath.Join(e.s.Workspace, ".guildbotics/local/run/diagnostics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	counts := map[any]int{}
	for line := range strings.Lines(string(diagnostics)) {
		counts[decoded(t, line)["type"]]++
	}
	if counts["member.command.started"] != 1 || counts["member.command.finished"] != 1 {
		t.Fatal(counts)
	}
	memberFile(t, filepath.Join(e.seed, "new"), "remote advance")
	gitIn(t, e.seed, "commit", "-qam", "remote advance")
	gitIn(t, e.bare, "fetch", "-q", e.seed, "new-topic:new-topic")
	if rejected := execute(protocol.MemberPush, nil); rejected.ExitCode == 0 || !strings.HasPrefix(rejected.Stderr, "Error:") {
		t.Fatalf("%#v", rejected)
	}
	if got := status(); got != "failed" {
		t.Fatal(got)
	}
	// Tracking returns the fetched snapshot even if the remote advances again.
	expected := gitIn(t, e.seed, "rev-parse", "HEAD")
	memberFile(t, filepath.Join(e.seed, "new"), "another remote advance")
	gitIn(t, e.seed, "commit", "-qam", "another advance")
	gitIn(t, e.bare, "fetch", "-q", e.seed, "new-topic:new-topic")
	data["known"] = []any{}
	phase := protocol.MemberTracking
	response := e.s.Execute(t.Context(), protocol.MemberRequest{
		Arguments: []string{"git", "push", "--person", "alex", "--repo-path", "/caller/not-opened", "--workspace-mode", "current"},
		Phase:     &phase, Data: data,
	}, false, nil, nil)
	if response.Result.ExitCode != 0 || len(response.Payload) == 0 {
		t.Fatalf("%#v", response.Result)
	}
	if got := decoded(t, response.Result.Stdout)["refs"].(map[string]any)["refs/remotes/origin/new-topic"]; got != expected {
		t.Fatal(got, expected)
	}
	if err := os.Rename(e.bare, filepath.Join(e.root, "offline.git")); err != nil {
		t.Fatal(err)
	}
	if failed := execute(protocol.MemberKnown, nil); failed.ExitCode == 0 || !strings.HasPrefix(failed.Stderr, "Error:") || strings.Contains(failed.Stderr, "panic") {
		t.Fatalf("%#v", failed)
	}
}

func TestMemberGitPreservesTheLocalizedGuestFailure(t *testing.T) {
	e := newGitEntry(t)
	memberFile(t, filepath.Join(e.s.Workspace, ".guildbotics/config/team/project.yml"),
		"language: ja\nservices:\n  chat_service: {name: local}\n  code_hosting_service: {name: branvil}\n  ticket_service: {name: branvil}\n")
	processes := environment.NewGuestProcesses()
	jobs, err := processes.Take()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { jobs.Close(); jobs.Done() }()
	failure := &vm.Failure{Key: "capabilities.member_git.invalid_path"}
	go func() {
		for {
			select {
			case job := <-jobs.Jobs():
				job.Reply <- environment.GuestResult{Err: failure}
			case <-t.Context().Done():
				return
			}
		}
	}()
	inv := host.Invocation{PersonID: "alex", WorkKind: "manual", WorkIdentity: "one", Cwd: e.clones}
	got := e.s.Guest(t.Context(), []string{"git", "commit", "--person", "alex", "--repo-path", "work", "--content-stdin"}, "message", inv, processes)
	want := "Error: " + base.T("ja", "capabilities.member_git.git_failed_reason", "reason", base.T("ja", "capabilities.member_git.invalid_path")) + "\n"
	if got.ExitCode == 0 || got.Stderr != want {
		t.Fatalf("%#v", got)
	}
}

func TestAPublishedCommitCompletesOnlyOnceItsPullRequestIsOpened(t *testing.T) {
	e := newGitEntry(t)
	e.commitMain(".guildbotics-ci.toml", pipeline(false))
	e.branch("published", "readme", "published")
	journal := func(runID string, evidence [][2]any) {
		writes := base.NewSharedWrites(e.s.IdentityRoot, e.s.Workspace)
		if err := writes.Transaction(func(w *base.Writer) error {
			store := observability.OpenRunStore(e.s.Workspace)
			record, err := store.Start(w, observability.RunRecord{
				RunID: runID, WorkKind: "command", MemberID: "alex", DeviceID: "fixture",
				ExecutionMode: observability.Autonomous, Status: observability.Running, StartedAt: base.FormatRFC3339(e.s.Now()),
			}, observability.Redactor{})
			for _, item := range evidence {
				if err != nil {
					return err
				}
				record, err = store.Append(w, record, map[string]any{"kind": "evidence", "evidence_type": item[0], "payload": item[1]},
					base.FormatRFC3339(e.s.Now()), observability.Redactor{})
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	call := func(runID, stdin string, args ...string) protocol.MemberResult {
		inv := host.Invocation{PersonID: "alex", RunID: runID, TraceID: runID, WorkKind: "command", WorkIdentity: "command-identity", Cwd: "/guest"}
		return e.s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: stdin}, false, nil, &inv).Result
	}
	complete := func(runID string) protocol.MemberResult {
		return call(runID, "summary", "task", "complete", "--person", "alex", "--status", "done", "--content-stdin")
	}
	// Committing and pushing are no outcome; a publish of no commit needs no
	// pull request.
	journal("local", [][2]any{{"git_commit", map[string]any{}}, {"git_push", map[string]any{"pushed": true}}})
	refusedGit(t, asResult(complete("local")), "capabilities.task_runs.evidence_required")
	journal("unchanged", [][2]any{{"git_publish", map[string]any{"pushed": false}}})
	if got := responseObject(t, complete("unchanged")); got["status"] != "done" {
		t.Fatal(got)
	}
	journal("publish", [][2]any{{"git_publish", map[string]any{"pushed": true, "commit_sha": "head"}}})
	refusedGit(t, asResult(complete("publish")), "capabilities.task_runs.evidence_required")
	responseObject(t, call("publish", "body", "pr", "create", "--person", "alex", "--repo", gitRepo, "--head", "published", "--base", "main", "--title", "Published", "--content-stdin"))
	if got := responseObject(t, complete("publish")); got["status"] != "done" {
		t.Fatal(got)
	}
}
