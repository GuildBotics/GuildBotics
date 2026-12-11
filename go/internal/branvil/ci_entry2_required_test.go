package branvil_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	bt "guildbotics/go/internal/branvil/branviltest"
)

// Required checks and the merge gate through the service, its Git and a
// scripted runner (Rust tests/ci.rs).

const ciPipelineFile = ".guildbotics-ci.toml"

// numberOf is the pull request number of p.
func numberOf(p bt.J) uint64 { return uint64(p.N("number")) }

// requiredNames are the names pull request n requires.
func requiredNames(w *bt.World, n uint64) []string {
	return prStrings(w.Checks(n).At("required_names"))
}

// removedJobs are the jobs of pull request n's required_removal blocker,
// none without one.
func removedJobs(w *bt.World, n uint64) []string {
	w.T.Helper()
	if b := w.Blocker(n, "required_removal"); b != nil {
		return prStrings(b.At("jobs"))
	}
	return nil
}

// wantRemoved requires pull request n's required_removal blocker to name
// exactly jobs, and no such blocker without jobs.
func wantRemoved(t *testing.T, w *bt.World, n uint64, jobs ...string) {
	t.Helper()
	b := w.Blocker(n, "required_removal")
	if len(jobs) == 0 && b != nil || len(jobs) > 0 && (b == nil || !slices.Equal(prStrings(b.At("jobs")), jobs)) {
		t.Errorf("!%d: required_removal %v, not %v", n, b, jobs)
	}
}

// wantRequired requires pull request n to require exactly names.
func wantRequired(t *testing.T, w *bt.World, n uint64, names ...string) {
	t.Helper()
	if got := requiredNames(w, n); !slices.Equal(got, names) {
		t.Errorf("!%d requires %v, not %v", n, got, names)
	}
}

// mergeAt asks the owner to merge pull request path at head onto base.
func mergeAt(w *bt.World, path string, head, base any) (int, bt.J) {
	w.T.Helper()
	status, v := w.Post(path+"/merge", w.Owner, map[string]any{"expected_head": head, "expected_base": base})
	return status, bt.J{V: v}
}

// wantRefusedFor requires a 409 merge refusal that names what.
func wantRefusedFor(t *testing.T, status int, v bt.J, what string) {
	t.Helper()
	if status != 409 || !strings.Contains(v.S("error", "message"), what) {
		t.Errorf("merge: %d %v, not a 409 for %s", status, v, what)
	}
}

// approveAt submits the owner's approval of head on the pull request's
// current base.
func approveAt(t *testing.T, w *bt.World, path, head string) {
	t.Helper()
	if status := submitReview(w, path, w.Owner, "approve", head); status != 201 {
		t.Fatalf("approve: %d", status)
	}
}

func TestAnApprovalDoesNotCarryAHeadOverABaseThatBrokeLater(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "broken-runner")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test")}}, runner)
	w.PushChange("target", "target.txt", "1\n")
	head := w.PushChange("behind", "behind.txt", "1\n")
	n := numberOf(w.PullWith(map[string]any{"head": "behind", "base": "target", "title": "Behind"}))
	at := w.PullPath(n)
	runner.Drain("success")
	approveAt(t, w, at, head)
	broken := w.PushChange("target", ciPipelineFile, "not toml")

	wantRequired(t, w, n, "pipeline")
	wantRemoved(t, w, n)
	if status, v := mergeAt(w, at, head, broken); status != 409 {
		t.Errorf("merge: %d %v", status, v)
	}
}

// An approval accepts what the head was removing when it was given: a base
// that later makes the same head remove a required job needs a new one.
func TestAnApprovalDoesNotCoverARemovalTheBaseCreatesLater(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "removal-runner")
	original := bt.MarkRequired(bt.Pipeline("test", "lint"), "test")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: original}}, runner)
	// The head renames a job nothing requires yet, so nothing needs accepting.
	head := w.PushChange("rename", ciPipelineFile, strings.ReplaceAll(original, `name = "lint"`, `name = "quality"`))
	opened := w.OpenPull("rename", []any{})
	n := numberOf(opened)
	runner.Drain("success")
	at := w.PullPath(n)
	approveAt(t, w, at, head)
	wantRemoved(t, w, n)

	// The base starts requiring the old name; the merge would still drop it.
	tip := w.Land("require-lint", []bt.File{{Path: ciPipelineFile, Content: strings.ReplaceAll(original,
		"commands = [\"echo lint\"]\n", "commands = [\"echo lint\"]\nrequired = true\n")}}, runner)
	wantRemoved(t, w, n, "lint")
	status, v := mergeAt(w, at, head, tip)
	wantRefusedFor(t, status, v, "required_removal")

	// A base that is not a commit is refused.
	for _, base := range []string{"not-a-sha", "0123456789012345678901234567890123456789"} {
		w.Want(400, "POST", at+"/reviews", w.Owner, map[string]any{"verdict": "approve", "commit": head, "base": base})
	}
	// An approval sent from a screen that showed the old base, or that says
	// nothing about its base, does not accept it.
	for _, base := range []any{opened.S("base_sha"), nil, ""} {
		w.Want(201, "POST", at+"/reviews", w.Owner, map[string]any{"verdict": "approve", "commit": head, "base": base})
		wantRemoved(t, w, n, "lint")
	}
	// The owner sees it and approves the same head again.
	approveAt(t, w, at, head)
	wantRemoved(t, w, n)
}

// Landing part of a stacked head's history can turn its rename into the
// removal of a required job: the approval given before that does not cover
// it.
func TestAnApprovalDoesNotCoverARemovalCreatedByLandingPartOfTheHead(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "stacked-runner")
	original := bt.MarkRequired(bt.Pipeline("test", "lint"), "test")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: original}}, runner)
	marked := strings.ReplaceAll(original, "commands = [\"echo lint\"]\n", "commands = [\"echo lint\"]\nrequired = true\n")
	lower := w.PushChange("mark", ciPipelineFile, marked)
	head := w.PushChange("stacked", ciPipelineFile, strings.ReplaceAll(marked, `name = "lint"`, `name = "quality"`))
	n := numberOf(w.OpenPull("stacked", []any{}))
	lowerPull := w.OpenPull("mark", []any{})
	runner.Drain("success")
	at := w.PullPath(n)
	approveAt(t, w, at, head)
	wantRemoved(t, w, n)

	status, v := mergeAt(w, w.PullPath(numberOf(lowerPull)), lower, lowerPull.S("base_sha"))
	if status != 200 {
		t.Fatalf("merge the lower pull: %d %v", status, v)
	}
	wantRemoved(t, w, n, "lint")
	status, v = mergeAt(w, at, head, v.S("merge_sha"))
	wantRefusedFor(t, status, v, "required_removal")
	approveAt(t, w, at, head)
	wantRemoved(t, w, n)
}

// A removal stays the head's own after the base moves on, and what the
// merge would leave decides: a clean merge into an invalid file does not
// land.
func TestTheMergeResultDecidesWhatAHeadRemoves(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "merge-runner")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test", "web")}}, runner)

	// The head drops `web`, then main moves on without touching the pipeline.
	dropped := w.PushChange("drop-web", ciPipelineFile, bt.RequiredPipeline("test"))
	n := numberOf(w.OpenPull("drop-web", []any{}))
	runner.Drain("success")
	wantRequired(t, w, n, "test")
	wantRemoved(t, w, n, "web")
	at := w.PullPath(n)
	approveAt(t, w, at, dropped)
	wantRemoved(t, w, n)
	// An unrelated change to the base keeps the approval.
	tip := w.Land("later", []bt.File{{Path: "later.txt", Content: "1\n"}}, runner)
	runner.Drain("success")
	wantRequired(t, w, n, "test")
	wantRemoved(t, w, n)
	if status, v := mergeAt(w, at, dropped, tip); status != 200 {
		t.Fatalf("merge: %d %v", status, v)
	}

	// Two heads each add job `dup` at opposite ends of the file: each is
	// valid and they merge cleanly, into a file that defines it twice.
	w.SyncMain()
	job := bt.RequiredPipeline("dup")
	current, err := os.ReadFile(filepath.Join(w.Work, ciPipelineFile))
	if err != nil {
		t.Fatal(err)
	}
	w.Git("checkout", "-q", "-b", "prepends")
	prepends := w.PushChange("prepends", ciPipelineFile, job+string(current))
	first := w.OpenPull("prepends", []any{})
	w.SyncMain()
	w.Land("appends", []bt.File{{Path: ciPipelineFile, Content: string(current) + job}}, runner)
	n = numberOf(first)
	pipeline := bt.Check(t, w.Checks(n), "pipeline")
	if pipeline.S("conclusion") != "failure" || !strings.Contains(pipeline.S("details"), "Merging this head would leave an invalid") {
		t.Errorf("pipeline check: %v", pipeline)
	}
	mainTip := w.OK(w.RepoPath()+"/branches/main", w.Mira).S("sha")
	if status, v := mergeAt(w, w.PullPath(n), prepends, mainTip); status != 409 {
		t.Errorf("merge: %d %v", status, v)
	}
}

// A head without a pipeline can still produce an invalid one by merging:
// here the base renamed the file the head edits.
func TestAHeadWithoutAPipelineCannotLandAnInvalidMerge(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	draft := bt.RequiredPipeline("test")
	w.Land("draft", []bt.File{{Path: "ci-draft.toml", Content: draft}}, nil)
	head := w.PushChange("edit-draft", "ci-draft.toml", draft+"not toml\n")
	w.SyncMain()
	w.Git("checkout", "-q", "-b", "renamed")
	w.Git("mv", "ci-draft.toml", ciPipelineFile)
	base := w.PushChange("renamed", "after.txt", "1\n")
	n := numberOf(w.PullWith(map[string]any{"head": "edit-draft", "base": "renamed", "title": "Edit the draft"}))
	v := w.Checks(n)
	if got := prStrings(v.At("required_names")); !slices.Equal(got, []string{"test", "pipeline"}) {
		t.Errorf("required %v: %v", got, v)
	}
	if details := bt.Check(t, v, "pipeline").S("details"); !strings.Contains(details, "Merging this head would leave an invalid") {
		t.Errorf("pipeline check: %v", v)
	}
	if status, v := mergeAt(w, w.PullPath(n), head, base); status != 409 {
		t.Errorf("merge: %d %v", status, v)
	}
}

// Each base decides: a collecting branch that drops a job leaves what main
// requires alone, and no head changes the list by editing its own file.
func TestEachBaseDecidesWhatItsPullRequestsRequire(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	openInto := func(head, base string) uint64 {
		return numberOf(w.PullWith(map[string]any{"head": head, "base": base, "title": head, "body": "body", "tickets": []any{}}))
	}
	required := func(n uint64, names []string, removed ...string) {
		t.Helper()
		wantRequired(t, w, n, names...)
		if got := removedJobs(w, n); !slices.Equal(got, removed) {
			t.Errorf("!%d removes %v, not %v", n, got, removed)
		}
	}
	runner := bt.NewRunner(w, "base-runner")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test", "web")}}, runner)

	// A collecting branch drops `web`: its children no longer need it.
	w.PushChange("collect", ciPipelineFile, bt.RequiredPipeline("test"))
	w.PushChange("child", "child.txt", "child\n")
	required(openInto("child", "collect"), []string{"test"})
	// Its own pull request into main still answers to main.
	required(openInto("collect", "main"), []string{"test"}, "web")

	// A pull request into main is unaffected by the collecting branch.
	w.SyncMain()
	w.PushChange("plain", "plain.txt", "plain\n")
	required(openInto("plain", "main"), []string{"test", "web"})

	// Unmarking a job drops it just as deleting it does.
	w.SyncMain()
	w.PushChange("unmarked", ciPipelineFile, bt.MarkRequired(bt.Pipeline("test", "web"), "test"))
	required(openInto("unmarked", "main"), []string{"test"}, "web")

	// What a head marks for itself adds nothing until it is in the base.
	w.SyncMain()
	w.PushChange("added", ciPipelineFile, bt.RequiredPipeline("test", "web", "more"))
	required(openInto("added", "main"), []string{"test", "web"})
}

func TestAMergeNeedsSuccessOnTheExactHeadAndRefusesAMovedBase(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "runner1")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test")}}, nil)
	runner.Drain("success")
	w.SyncMain()
	s1 := w.PushChange("feature", "f.txt", "1\n")
	p := w.OpenPull("feature", []any{})
	at := w.PullPath(numberOf(p))
	runner.Drain("success")
	// A new head: the old success does not carry over.
	s2 := w.PushChange("feature", "f.txt", "2\n")
	status, v := mergeAt(w, at, s2, p.S("base_sha"))
	if status != 409 || v.S("error", "code") != "not_mergeable" || !strings.Contains(v.S("error", "message"), "head_checks") {
		t.Errorf("merge a new head: %d %v", status, v)
	}
	if s1 == s2 {
		t.Fatal("the head did not move")
	}
	w.Want(200, "PATCH", at, w.Owner, map[string]any{"draft": true})
	runner.Drain("success")
	// While this pull is a draft, another pull can take the queue's front
	// and move the base after the caller read it.
	oldBase := p.S("base_sha")
	w.Land("other", []bt.File{{Path: "o.txt", Content: "o\n"}}, runner)
	w.Want(200, "PATCH", at, w.Owner, map[string]any{"draft": false})
	runner.Drain("success")
	status, v = mergeAt(w, at, s2, oldBase)
	if status != 409 || v.S("error", "code") != "base_moved" {
		t.Errorf("merge onto a moved base: %d %v", status, v)
	}
	if w.OK(at, w.Mira).B("merged") {
		t.Error("merged")
	}
}

func TestTheOwnerAloneMayOpenTheNetworkOfJobs(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	repo := w.OK(w.RepoPath(), w.Mira)
	body := map[string]any{"revision": repo.At("revision").V, "ci_network": true}
	w.Want(403, "PATCH", w.RepoPath(), w.Mira, body)
	if v := w.Want(200, "PATCH", w.RepoPath(), w.Owner, body); !v.B("ci_network") {
		t.Errorf("ci_network: %v", v)
	}
}
