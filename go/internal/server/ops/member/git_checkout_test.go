package member

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
)

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestGitReportsTheUnreadableCheckoutRecord(t *testing.T) {
	e := newGitEntry(t)
	clone := e.prepare("one", "ticket/1")
	path := filepath.Join(e.s.Workspace, ".guildbotics/local/member_git/alex/checkouts", filepath.Base(clone)+".json")
	version := strconv.FormatUint(base.LocalRecordSchemaVersion, 10)
	memberFile(t, path, `{"schema_version":`+version+`,"repository":"acme/demo","owner":"fixture","branch":"ticket/1","removed":false}`)
	for _, reply := range []host.MemberResult{
		e.prepareFor(manual("one"), gitRepo, "ticket/1"),
		e.commit("one", clone, "fixture"),
	} {
		if reply.ExitCode == 0 || !strings.Contains(reply.Stderr, path) || !strings.Contains(reply.Stderr, "missing field `discarded`") {
			t.Errorf("checkout record failure: %+v", reply)
		}
	}
}

func TestGitLaunchesForPrepareReuseAndPushDoNotScaleWithRefs(t *testing.T) {
	var measured [][3]int
	for _, count := range []int{1, 1000} {
		e := newGitEntry(t)
		// Each branch has a commit of its own, so the clone is asked for as many.
		var branches strings.Builder
		for n := range count {
			name := strconv.Itoa(n)
			branches.WriteString("commit refs/heads/other/" + name + "\ncommitter Fixture <fixture@example.invalid> 1700000000 +0000\ndata " +
				strconv.Itoa(len(name)) + "\n" + name + "\nfrom refs/heads/main^0\n\n")
		}
		gitInput(t, e.bare, []byte(branches.String()), "fast-import", "--quiet")
		first := e.prepare("one", "ticket/1")
		fresh := gitCount(e.vm.launches())
		reused := e.prepare("two", "ticket/2")
		reuse := gitCount(e.vm.launches())
		if first != reused {
			t.Fatalf("%s != %s", first, reused)
		}
		stage(t, reused, "local change\n")
		okGit(t, e.commit("two", reused, "local change"))
		e.vm.launches()
		okGit(t, e.push("two", reused))
		measured = append(measured, [3]int{fresh, reuse, gitCount(e.vm.launches())})
	}
	if measured[0] != measured[1] {
		t.Fatalf("fresh prepare, reuse, push: %v", measured)
	}
}

func TestGitPrepareRetriesAnUnbundleMissingPrerequisitesOnceWithTheWholeHistory(t *testing.T) {
	// The guest's unbundle script exits 3 when the bundle's prerequisites
	// are missing; any other failure is not retried.
	const script = "git bundle unbundle"
	for _, tc := range []struct{ code, unbundles int }{{3, 2}, {1, 1}} {
		e := newGitEntry(t)
		e.vm.fail(&vmFault{exit: script, code: tc.code, times: 1})
		reply := e.prepareFor(manual("one"), gitRepo, "ticket/1")
		scripts := 0
		for _, l := range e.vm.launches() {
			if slices.ContainsFunc(l.argv, func(a string) bool { return strings.Contains(a, script) }) {
				scripts++
			}
		}
		if scripts != tc.unbundles {
			t.Fatalf("exit %d: %d unbundles", tc.code, scripts)
		}
		if tc.code == 3 {
			path := repoPath(t, reply)
			if gitIn(t, path, "rev-parse", "HEAD") != gitIn(t, e.bare, "rev-parse", "main") {
				t.Fatal("the retried history is not checked out")
			}
		} else {
			refusedGit(t, reply, "capabilities.member_git.invalid_bundle")
		}
	}
}

func TestGitPrepareReusesCleanCacheRefreshesRemoteAndRefusesPreviousOwner(t *testing.T) {
	e := newGitEntry(t)
	first := e.prepare("one", "ticket/1")
	memberFile(t, filepath.Join(first, "target/cache"), "keep")
	memberFile(t, filepath.Join(first, ".git/info/exclude"), "target/\n")
	next := e.advance("new remote\n")
	same := e.prepare("two", "ticket/2")
	if first != same || gitIn(t, same, "rev-parse", "HEAD") != next || string(readBytes(t, filepath.Join(same, "target/cache"))) != "keep" {
		t.Fatalf("%s %s", first, same)
	}
	refusedGit(t, e.commit("one", same, "stale"), "capabilities.member_git.checkout_reassigned")
}

// One case per check that keeps a clone from being reused.
func TestGitUnfinishedPopulationKeepsOwnerIndexBytesAndChosenBranch(t *testing.T) {
	for _, state := range []string{"unstaged", "detached", "skip_worktree", "merge", "worktree", "stash", "tag"} {
		t.Run(state, func(t *testing.T) {
			e := newGitEntry(t)
			first := e.prepare("one", "ticket/1")
			head := gitIn(t, first, "rev-parse", "HEAD")
			switch state {
			case "unstaged":
				gitIn(t, first, "checkout", "-qb", "agent/chosen")
				if err := os.WriteFile(filepath.Join(first, "readme"), []byte("raw\x00\xff"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "detached":
				gitIn(t, first, "checkout", "-q", "--detach")
			case "skip_worktree":
				gitIn(t, first, "update-index", "--skip-worktree", "readme")
			case "merge":
				memberFile(t, filepath.Join(first, ".git/MERGE_HEAD"), head)
			case "worktree":
				gitIn(t, first, "worktree", "add", "-qb", "other", filepath.Join(e.root, "wt"))
			case "stash":
				stage(t, first, "stash\n")
				gitIn(t, first, "stash", "push", "-q")
			default:
				stage(t, first, "local\n")
				gitIn(t, first, "commit", "-qm", "local")
				gitIn(t, first, "tag", "private")
				gitIn(t, first, "reset", "--hard", head)
			}
			index := readBytes(t, filepath.Join(first, ".git/index"))
			before := gitIn(t, first, "rev-parse", "HEAD")
			if second := e.prepare("two", "ticket/2"); second == first {
				t.Fatal("an unfinished clone was reused")
			}
			if again := e.prepare("one", "ticket/1"); again != first {
				t.Fatalf("the owner got %s, not %s", again, first)
			}
			if gitIn(t, first, "rev-parse", "HEAD") != before || !bytes.Equal(readBytes(t, filepath.Join(first, ".git/index")), index) {
				t.Fatal("the owner's clone changed")
			}
			if state == "unstaged" {
				if gitIn(t, first, "branch", "--show-current") != "agent/chosen" || string(readBytes(t, filepath.Join(first, "readme"))) != "raw\x00\xff" {
					t.Fatal("the chosen branch or the unstaged bytes changed")
				}
			}
		})
	}
}

func TestGitPublishIsBranchOnlyAndKeepsUnstagedWork(t *testing.T) {
	e := newGitEntry(t)
	// The requester works in the microVM: it is told the clone's path there,
	// and names the clone by it.
	guest := e.prepare("one", "ticket/1")
	if clones, err := environment.GuestPath(e.clones); err != nil || !strings.HasPrefix(guest, clones+"/") {
		t.Fatalf("clone at %s: %v", guest, err)
	}
	path := onHost(guest)
	stage(t, path, "ours\n")
	memberFile(t, filepath.Join(path, "untracked"), "keep")
	gitIn(t, path, "tag", "private")
	gitIn(t, path, "branch", "private")
	result := okGit(t, e.publish("one", guest, "message\n"))
	if result["status"] != "published" || gitIn(t, e.bare, "rev-parse", "refs/heads/ticket/1") != result["commit_sha"] {
		t.Fatal(result)
	}
	if tags := gitIn(t, e.bare, "for-each-ref", "--format=%(refname)", "refs/tags/"); tags != "" {
		t.Fatalf("tags left the clone: %s", tags)
	}
	if strings.Contains(gitIn(t, e.bare, "branch", "--format=%(refname)"), "private") {
		t.Fatal("another branch left the clone")
	}
	if !exists(filepath.Join(path, "untracked")) || gitIn(t, path, "config", "user.name") != "Fixture Member" {
		t.Fatal("unstaged work or the member identity was lost")
	}
	if status := okGit(t, e.push("one", guest))["status"]; status != "up_to_date" {
		t.Fatal(status)
	}
}

func TestGitFailedPushKeepsHistoryAndRemoteRejectionIsReported(t *testing.T) {
	e := newGitEntry(t)
	path := e.prepare("one", "main")
	stage(t, path, "local\n")
	okGit(t, e.commit("one", path, "local"))
	expected := gitIn(t, path, "rev-parse", "HEAD")
	e.advance("diverged\n")
	rejected := e.push("one", path)
	failed := base.T("en", "capabilities.member_git.push_failed", "branch", "main", "reason", "")
	if rejected.ExitCode == 0 || !strings.HasPrefix(rejected.Stderr, "Error: "+failed) || !strings.Contains(rejected.Stderr, "non-fast-forward") {
		t.Fatalf("%#v", rejected)
	}
	if other := e.prepare("two", "other"); other == path {
		t.Fatal("the clone with unpushed history was reused")
	}
	if gitIn(t, path, "rev-parse", "HEAD") != expected {
		t.Fatal("the failed push lost history")
	}
	if err := os.RemoveAll(e.bare); err != nil {
		t.Fatal(err)
	}
	if e.push("one", path).ExitCode == 0 {
		t.Fatal("a push to a missing remote succeeded")
	}
}

func TestGitInitializationAndReassignmentFailuresPreserveTheirRegistration(t *testing.T) {
	e := newGitEntry(t)
	e.vm.fail(&vmFault{fail: "init"})
	refusedGit(t, e.prepareFor(manual("one"), gitRepo, "ticket/1"), "capabilities.member_git.git_failed_reason", "reason", "injected failure")
	e.vm.fail(nil)
	path := e.prepare("one", "ticket/1")
	e.vm.fail(&vmFault{fail: "checkout"})
	if e.prepareFor(manual("two"), gitRepo, "ticket/2").ExitCode == 0 {
		t.Fatal("a failed checkout prepared the clone")
	}
	e.vm.fail(nil)
	if e.commit("two", path, "stale").ExitCode == 0 {
		t.Fatal("a failed reassignment took the clone")
	}
	okGit(t, e.commit("one", path, "noop"))
}

func TestGitPreparePrunesStaleTrackingRefsBeforeWritingTheirReplacements(t *testing.T) {
	e := newGitEntry(t)
	head := gitIn(t, e.bare, "rev-parse", "refs/heads/main")
	gitIn(t, e.bare, "update-ref", "refs/heads/Feature", head)
	path := e.prepare("one", "ticket/1")
	tracking := func() string {
		return gitIn(t, path, "for-each-ref", "--format=%(refname) %(objectname)", "refs/remotes/origin/")
	}
	rename := func(old, name string) {
		gitIn(t, e.bare, "update-ref", "-d", "refs/heads/"+old)
		gitIn(t, e.bare, "update-ref", "refs/heads/"+name, head)
	}
	// A case-only rename aliases the stale name on the Hub volume.
	rename("Feature", "feature")
	e.vm.launches()
	if e.prepare("one", "ticket/1") != path {
		t.Fatal("another clone")
	}
	if got := tracking(); got != "refs/remotes/origin/feature "+head+"\nrefs/remotes/origin/main "+head {
		t.Fatal(got)
	}
	// Linux can handle a case-only rename in one batch. Count the batches as
	// well so CI guards the behavior the Hub volume needs.
	batches := 0
	for _, l := range e.vm.launches() {
		if l.cwd == path && slices.Equal(l.argv, []string{"git", "update-ref", "--no-deref", "--stdin"}) {
			batches++
		}
	}
	if batches != 2 {
		t.Fatalf("%d batches", batches)
	}
	rename("feature", "recovered")
	lock := filepath.Join(path, ".git/refs/remotes/origin/recovered.lock")
	memberFile(t, lock, "")
	if e.prepareFor(manual("one"), gitRepo, "ticket/1").ExitCode == 0 {
		t.Fatal("a locked replacement was written")
	}
	if got := tracking(); got != "refs/remotes/origin/main "+head {
		t.Fatal(got)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if e.prepare("one", "ticket/1") != path {
		t.Fatal("another clone")
	}
	if got := tracking(); got != "refs/remotes/origin/main "+head+"\nrefs/remotes/origin/recovered "+head {
		t.Fatal(got)
	}
}

func TestGitPublishedAndTagHistoryRemainsReusableAfterRemoteDeletion(t *testing.T) {
	e := newGitEntry(t)
	first := e.prepare("one", "ticket/1")
	stage(t, first, "published\n")
	okGit(t, e.publish("one", first, "published"))
	gitIn(t, e.bare, "update-ref", "-d", "refs/heads/ticket/1")
	same := e.prepare("two", "ticket/1")
	if same != first || gitIn(t, same, "rev-parse", "HEAD") != gitIn(t, e.bare, "rev-parse", "main") {
		t.Fatal("published history kept the clone from reuse")
	}
	gitIn(t, e.seed, "checkout", "-qb", "tag-history")
	stage(t, e.seed, "tag\n")
	gitIn(t, e.seed, "commit", "-qm", "tag")
	gitIn(t, e.seed, "tag", "public")
	gitIn(t, e.seed, "push", "-q", "origin", "public")
	e.prepare("two", "ticket/1")
	tag := gitIn(t, first, "rev-parse", "public")
	gitIn(t, e.bare, "update-ref", "-d", "refs/tags/public")
	gitIn(t, first, "checkout", "-qB", "from-tag", "public")
	if e.prepare("three", "third") != first || gitIn(t, first, "rev-parse", "public") != tag {
		t.Fatal("a deleted tag's history kept the clone from reuse")
	}
}

func TestGitIdleCleanupRetriesWithoutGitMetadataAndDiscardedPathsCannotPublish(t *testing.T) {
	e := newGitEntry(t)
	first := e.prepare("one", "ticket/1")
	stage(t, first, "dirty\n")
	second := e.prepare("two", "ticket/2")
	gitIn(t, first, "reset", "--hard")
	// The removal fails after deleting the clone's Git metadata.
	e.vm.fail(&vmFault{partialRM: true})
	if e.prepare("two", "ticket/2") != second || !exists(first) || exists(filepath.Join(first, ".git")) {
		t.Fatal("the partial removal")
	}
	e.vm.fail(nil)
	if e.prepare("two", "ticket/2") != second || exists(first) {
		t.Fatal("the retried removal")
	}
	gitIn(t, e.root, "clone", "-q", e.bare, first)
	e.vm.launches()
	e.prepare("two", "ticket/2")
	if info, err := os.Stat(filepath.Join(first, ".git")); err != nil || !info.IsDir() {
		t.Fatal("a removed slot was removed again")
	}
	if slices.ContainsFunc(e.vm.launches(), func(l launch) bool { return l.argv[0] == "rm" }) {
		t.Fatal("rm ran for a removed slot")
	}
	refusedGit(t, e.commit("one", first, "stale"), "capabilities.member_git.checkout_reassigned")
}

func TestGitUnregisteredCommitWorktreePushAndScopeBoundaries(t *testing.T) {
	e := newGitEntry(t)
	manualClone := filepath.Join(e.clones, "manual")
	gitIn(t, e.root, "clone", "-q", e.bare, manualClone)
	stage(t, manualClone, "manual\n")
	if committed := okGit(t, e.commit("one", manualClone, "manual")); committed["has_changes"] != true {
		t.Fatal(committed)
	}
	refusedGit(t, e.push("one", manualClone), "capabilities.member_git.checkout_required")
	path := e.prepare("one", "ticket/1")
	worktree := filepath.Join(e.clones, "wt")
	gitIn(t, path, "worktree", "add", "-qb", "feature", worktree)
	stage(t, worktree, "worktree\n")
	receipt := okGit(t, e.publish("one", worktree, "feature"))
	if gitIn(t, e.bare, "rev-parse", "feature") != receipt["commit_sha"] {
		t.Fatal(receipt)
	}
	e.fork()
	fork := repoPath(t, e.prepareFor(manual("one"), gitFork, "feature"))
	e.vm.launches()
	if outside := e.push("one", fork); outside.Stderr != outOfScope() {
		t.Fatalf("%#v", outside)
	}
	// The scope is checked before any credential reaches a push.
	if slices.ContainsFunc(e.vm.launches(), func(l launch) bool { return slices.Contains(l.argv, "push") }) {
		t.Fatal("a push ran outside the scope")
	}
}

func TestGitUnverifiableUnbornDetachedAndUnpreparedPushesHaveActionableDiagnostics(t *testing.T) {
	e := newGitEntry(t)
	refusedGit(t, e.push("one", e.seed), "capabilities.member_git.invalid_path")
	path := e.prepare("one", "ticket/1")
	stage(t, path, "local\n")
	okGit(t, e.commit("one", path, "local"))
	// The guest answers with a bundle the host cannot verify.
	e.vm.fail(&vmFault{exit: "bundle", code: 0, times: 1})
	refusedGit(t, e.push("one", path), "capabilities.member_git.invalid_bundle")
	gitIn(t, path, "checkout", "-q", "--orphan", "unborn")
	refusedGit(t, e.push("one", path), "capabilities.member_git.branch_empty", "branch", "unborn")
	gitIn(t, path, "checkout", "-q", "--detach", "ticket/1")
	refusedGit(t, e.push("one", path), "capabilities.member_git.detached")
	stage(t, path, "detached\n")
	refusedGit(t, e.commit("one", path, "detached"), "capabilities.member_git.detached")
}

func TestGitCommitUsesTheMemberIdentityUnsignedAndOnlyStagedChanges(t *testing.T) {
	e := newGitEntry(t)
	path := e.prepare("one", "topic")
	for _, key := range []string{"author.name", "committer.name"} {
		gitIn(t, path, "config", key, "Override")
	}
	for _, key := range []string{"author.email", "committer.email"} {
		gitIn(t, path, "config", key, "override@example.invalid")
	}
	gitIn(t, path, "config", "commit.gpgsign", "true")
	if status := okGit(t, e.commit("one", path, "noop"))["status"]; status != "nothing_staged" {
		t.Fatal(status)
	}
	stage(t, path, "staged")
	memberFile(t, filepath.Join(path, "unstaged"), "keep")
	okGit(t, e.commit("one", path, "  message  "))
	if who := gitIn(t, path, "show", "-s", "--format=%an <%ae> %cn <%ce>", "HEAD"); who != "Fixture Member <fixture@example.invalid> Fixture Member <fixture@example.invalid>" {
		t.Fatal(who)
	}
	raw, _, err := hostGit(t, path, nil, "cat-file", "commit", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	// The object is the trimmed message and one newline: hostGit trims it.
	if _, message, _ := strings.Cut(raw, "\n\n"); message != "message" || gitIn(t, path, "cat-file", "-s", "HEAD") != strconv.Itoa(len(raw)+1) {
		t.Fatalf("%q", message)
	}
	if gitIn(t, path, "config", "author.name") != "Override" || !strings.Contains(gitIn(t, path, "status", "--porcelain"), "unstaged") {
		t.Fatal("the clone's configuration or unstaged work changed")
	}
	if e.commit("one", path, " ").ExitCode == 0 {
		t.Fatal("a blank message committed")
	}
}
