package branvil_test

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// Supersession and required checks: what a pull request needs before it
// merges (Rust tests/ci.rs).

func TestRapidPushesSupersedeOlderCommitsAndTheirLateResultsNeverCount(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "runner1")
	w.land("setup", nil, ".guildbotics-ci.toml", branviltest.RequiredPipeline("build", "test"))
	runner.Drain("success")
	w.SyncMain()
	s1 := w.PushChange("feature", "f.txt", "1\n")
	p := w.OpenPull("feature", []any{})
	n := number(p)
	// build of s1 starts; test of s1 is still queued.
	running := claimed(t, runner)
	if running.S("sha") != s1 {
		t.Fatalf("%v", running)
	}
	s2 := w.PushChange("feature", "f.txt", "2\n")
	s3 := w.PushChange("feature", "f.txt", "3\n")
	// The running attempt of s1 is asked to stop and its result is not used.
	status, beat := runner.Heartbeat(running)
	wantStatus(t, status, 200, beat, "heartbeat")
	if beat.At("cancel").V != true {
		t.Errorf("%v", beat)
	}
	if fin := finishOK(t, runner, running, "success"); fin.S("conclusion") != "cancelled" {
		t.Errorf("%v", fin)
	}
	// s2 never got to run: its attempts were replaced before they started.
	var shas []string
	for c := runner.Claim(); c != nil; c = runner.Claim() {
		shas = append(shas, c.S("sha"))
		finishOK(t, runner, *c, "success")
	}
	if !slices.Equal(shas, []string{s3, s3}) || slices.Contains(shas, s2) {
		t.Errorf("only the newest commit runs: %v", shas)
	}
	v := w.Checks(n)
	if v.S("head_sha") != s3 || branviltest.Check(t, v, "build").S("conclusion") != "success" ||
		branviltest.Check(t, v, "test").S("conclusion") != "success" {
		t.Errorf("%v", v)
	}
	// No check of s1 carries over.
	status, result := w.merge(n, s1, p.S("base_sha"))
	if status != http.StatusConflict || result.S("error", "code") != "head_moved" {
		t.Errorf("%d %v", status, result)
	}
}

// writeWork writes file in the work clone and stages it.
func (w ciWorld) writeWork(file, content string) {
	w.T.Helper()
	if err := os.WriteFile(filepath.Join(w.Work, file), []byte(content), 0o600); err != nil {
		w.T.Fatal(err)
	}
	w.Git("add", file)
}

// blockerCodes are the codes of pull request n's landing blockers.
func (w ciWorld) blockerCodes(n uint64) []string {
	w.T.Helper()
	var out []string
	for _, b := range w.OK(w.PullPath(n), w.Owner).Items("landing", "blockers") {
		out = append(out, b.S("code"))
	}
	return out
}

// refusedFor requires a merge refused with 409 whose message names code.
func refusedFor(t *testing.T, status int, v branviltest.J, code string) {
	t.Helper()
	if status != http.StatusConflict || !strings.Contains(v.S("error", "message"), code) {
		t.Errorf("not refused for %s: %d %v", code, status, v)
	}
}

func TestRequiredCIIsNeverShownAsSuccessOrNoChecks(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "runner1")
	// A base whose pipeline cannot be read: what it requires is unknown, so a
	// valid head needs the owner's approval to replace it.
	broken := w.PushChange("broken", ".guildbotics-ci.toml", "not toml")
	head := w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("test"))
	p := w.openPullOnto("feature", "broken", "Onto a broken base")
	n := number(p)
	unknownBase := func(v branviltest.J) {
		t.Helper()
		c := branviltest.Check(t, v, "pipeline")
		if c.S("status") != "completed" || c.S("conclusion") != "failure" ||
			!strings.Contains(c.S("details"), "required checks of the base are unknown") {
			t.Errorf("%v", v)
		}
	}
	if v := w.Checks(n); v.At("checks_expected").V != true {
		t.Errorf("%v", v)
	}
	removal := w.Blocker(n, "required_removal")
	if removal == nil {
		t.Fatal("no required_removal")
	}
	ciEqual(t, removal.At("jobs"), []string{"pipeline@" + broken[:12]}, "removed jobs")
	status, v := w.merge(n, head, p.S("base_sha"))
	if status != http.StatusConflict || v.S("error", "code") != "not_mergeable" {
		t.Errorf("%d %v", status, v)
	}
	// A base branch that is gone is just as unknown.
	w.pushRef(":refs/heads/broken")
	unknownBase(w.Checks(n))

	// The pipeline lands (nothing is required of the setup PR: main has none).
	w.Post(w.PullPath(n)+"/close", w.Mira, map[string]any{})
	w.land("setup", runner, ".guildbotics-ci.toml", branviltest.RequiredPipeline("test"))
	runner.Drain("success")

	// A pending, failed, or cancelled required check is never success.
	w.SyncMain()
	head = w.PushChange("feature2", "g.txt", "1\n")
	p2 := w.OpenPull("feature2", []any{})
	n2 := number(p2)
	merge2 := func() int {
		t.Helper()
		status, _ := w.merge(n2, head, p2.S("base_sha"))
		return status
	}
	// pending (queued, then in progress)
	if s := branviltest.Check(t, w.Checks(n2), "test").S("status"); s != "queued" {
		t.Errorf("status %s", s)
	}
	if s := merge2(); s != http.StatusConflict {
		t.Errorf("queued: %d", s)
	}
	c := claimed(t, runner)
	if s := merge2(); s != http.StatusConflict {
		t.Errorf("in progress: %d", s)
	}
	// failure
	finishOK(t, runner, c, "failure")
	failed := branviltest.Check(t, w.Checks(n2), "test")
	if failed.S("conclusion") != "failure" {
		t.Errorf("%v", failed)
	}
	if s := merge2(); s != http.StatusConflict {
		t.Errorf("failure: %d", s)
	}
	// retry → queued attempt 2, then cancelled
	id := failed.S("attempt_id")
	status, a2 := w.retry(id, w.Mira, map[string]any{})
	wantStatus(t, status, 200, a2, "retry")
	if a2.N("attempt") != 2 || a2.S("status") != "queued" {
		t.Errorf("%v", a2)
	}
	if status, v := w.retry(id, w.Mira, map[string]any{}); status != http.StatusConflict {
		t.Errorf("only the latest completed attempt can be retried: %d %v", status, v)
	}
	cancel := w.job(a2.S("id")) + "/cancel"
	if status, v := w.Post(cancel, runner.Token, map[string]any{}); status != http.StatusForbidden {
		t.Errorf("a runner cancels: %d %v", status, v)
	}
	if cancelled := w.Want(200, "POST", cancel, w.Mira, map[string]any{}); cancelled.S("conclusion") != "cancelled" {
		t.Errorf("%v", cancelled)
	}
	if c := branviltest.Check(t, w.Checks(n2), "test"); c.N("attempt") != 2 || c.S("conclusion") != "cancelled" {
		t.Errorf("%v", c)
	}
	if s := merge2(); s != http.StatusConflict {
		t.Errorf("cancelled: %d", s)
	}
	noClaim(t, runner, "a cancelled attempt is not handed out")

	// A head that breaks its own pipeline gets a failing pipeline check.
	w.SyncMain()
	w.writeWork(".guildbotics-ci.toml", "[[jobs]]\nname = \"test\"\nprivileged = true\n")
	head3 := w.PushChange("feature3", "h.txt", "1\n")
	n3 := number(w.OpenPull("feature3", []any{}))
	v3 := w.Checks(n3)
	if pl := branviltest.Check(t, v3, "pipeline"); pl.S("status") != "completed" || pl.S("conclusion") != "failure" ||
		!strings.Contains(pl.S("details"), "privileged") {
		t.Errorf("%v", pl)
	}
	// The required job stays required: a placeholder, which no runner holds.
	placeholder := branviltest.Check(t, v3, "test")
	fields := placeholder.V.(map[string]any)
	if r, ok := fields["runner"]; placeholder.S("conclusion") != "failure" || !ok || r != nil {
		t.Errorf("%v", placeholder)
	}
	if _, ok := fields["attempt_id"]; ok {
		t.Errorf("%v", placeholder)
	}
	for _, c := range v3.Items("checks") {
		if c.S("conclusion") == "success" {
			t.Errorf("%v", v3)
		}
	}
	codes := w.blockerCodes(n3)
	if !slices.Contains(codes, "head_checks") || slices.Contains(codes, "required_removal") {
		t.Errorf("%v", codes)
	}
	// The placeholder is the pull request's answer, not part of the commit.
	if slices.Contains(checkNames(w.CommitChecks(head3)), "test") {
		t.Errorf("%v", w.CommitChecks(head3))
	}

	// A head without a pipeline removes nothing either: the check cannot run,
	// says why, and the merge is refused.
	w.SyncMain()
	w.Git("rm", "-q", ".guildbotics-ci.toml")
	headNone := w.PushChange("no-pipeline", "n.txt", "1\n")
	none := w.OpenPull("no-pipeline", []any{})
	vNone := w.Checks(number(none))
	if vNone.At("checks_expected").V != true {
		t.Errorf("%v", vNone)
	}
	if c := branviltest.Check(t, vNone, "test"); c.S("status") != "completed" || c.S("conclusion") != "failure" ||
		!strings.Contains(c.S("details"), ".guildbotics-ci.toml") {
		t.Errorf("%v", c)
	}
	status, v = w.merge(number(none), headNone, none.S("base_sha"))
	refusedFor(t, status, v, "head_checks")

	// A head that drops the required check from its own pipeline runs what is
	// left, and lands only once an owner approves exactly that head.
	w.SyncMain()
	w.writeWork(".guildbotics-ci.toml", branviltest.Pipeline("lint"))
	head4 := w.PushChange("feature4", "i.txt", "1\n")
	p4 := w.OpenPull("feature4", []any{})
	n4 := number(p4)
	c = claimed(t, runner)
	if c.S("sha") != head4 || c.S("job", "name") != "lint" {
		t.Fatalf("%v", c)
	}
	finishOK(t, runner, c, "success")
	v4 := w.Checks(n4)
	if branviltest.Check(t, v4, "lint").S("conclusion") != "success" || slices.Contains(checkNames(v4), "test") {
		t.Errorf("a job the head removed is not one of its checks: %v", v4)
	}
	merge4 := func(head string) (int, branviltest.J) { return w.merge(n4, head, p4.S("base_sha")) }
	removal = w.Blocker(n4, "required_removal")
	if removal == nil {
		t.Fatal("no required_removal")
	}
	ciEqual(t, removal.At("jobs"), []string{"test"}, "removed jobs")
	status, v = merge4(head4)
	if v.S("error", "code") != "not_mergeable" {
		t.Errorf("%v", v)
	}
	refusedFor(t, status, v, "required_removal")
	// Another member's approval does not lift it; the owner's of this head does.
	if s := w.review(n4, w.Rowan, "approve", head4); s != http.StatusCreated {
		t.Errorf("rowan's review: %d", s)
	}
	if !w.hasBlocker(n4, "required_removal") {
		t.Error("another member's approval lifted the removal")
	}
	if s := w.review(n4, w.Owner, "approve", head4); s != http.StatusCreated {
		t.Errorf("the owner's review: %d", s)
	}
	if w.hasBlocker(n4, "required_removal") {
		t.Error("the owner's approval did not lift the removal")
	}
	// A new head needs its own approval.
	moved := w.PushChange("feature4", "j.txt", "2\n")
	if !w.hasBlocker(n4, "required_removal") {
		t.Error("an approval carried over to a new head")
	}
	c = runner.NextClaim()
	if c.S("sha") != moved {
		t.Fatalf("%v", c)
	}
	finishOK(t, runner, c, "success")
	if s := w.review(n4, w.Owner, "approve", moved); s != http.StatusCreated {
		t.Errorf("the owner's review: %d", s)
	}
	status, v = merge4(moved)
	wantStatus(t, status, 200, v, "merge")
}

// An invalid file cannot reach a base, and one that got there (two clean
// merges can define a job twice) is repaired by a valid head the owner
// approves.
func TestAnInvalidBaseIsRepairedOnlyByAValidHeadTheOwnerApproves(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "repair-runner")
	invalid := w.PushChange("invalid", ".guildbotics-ci.toml", "not toml")
	opened := w.OpenPull("invalid", []any{})
	n := number(opened)
	ciEqual(t, w.Checks(n).At("required_names"), []string{"pipeline"}, "required_names")
	status, v := w.merge(n, invalid, opened.S("base_sha"))
	wantStatus(t, status, http.StatusConflict, v, "merge")

	head := w.PushChange("repair", ".guildbotics-ci.toml", branviltest.RequiredPipeline("test"))
	repair := number(w.Want(http.StatusCreated, "POST", w.RepoPath()+"/pulls", w.Mira,
		map[string]any{"head": "repair", "base": "invalid", "title": "Repair", "body": "body"}).At("pull"))
	ciEqual(t, w.Checks(repair).At("required_names"), []string{"test"}, "required_names")
	runner.Drain("success")
	if s := w.review(repair, w.Rowan, "approve", head); s != http.StatusCreated {
		t.Errorf("rowan's review: %d", s)
	}
	removedPipeline := func(sha string) {
		t.Helper()
		removal := w.Blocker(repair, "required_removal")
		if removal == nil {
			t.Fatal("no required_removal")
		}
		ciEqual(t, removal.At("jobs"), []string{"pipeline@" + sha[:12]}, "removed jobs")
	}
	removedPipeline(invalid)
	if s := w.review(repair, w.Owner, "approve", head); s != http.StatusCreated {
		t.Errorf("the owner's review: %d", s)
	}
	if w.hasBlocker(repair, "required_removal") {
		t.Error("the owner's approval did not lift the removal")
	}
	// The approval covers that invalid file, not the next one.
	moved := w.PushChange("invalid", "moved.txt", "1\n")
	removedPipeline(moved)
	if s := w.review(repair, w.Owner, "approve", head); s != http.StatusCreated {
		t.Errorf("the owner's review: %d", s)
	}
	if w.hasBlocker(repair, "required_removal") {
		t.Error("the owner's approval did not lift the removal")
	}
	status, v = w.merge(repair, head, moved)
	wantStatus(t, status, 200, v, "merge")
}

// An approval covers what the head itself removed: a required job the base
// gained afterwards stays required until the head merges the base.
func TestAnApprovedHeadAnswersForARequiredJobTheBaseGainsLater(t *testing.T) {
	t.Parallel()
	w := newCIWorld(t)
	runner := branviltest.NewRunner(w.World, "gained-runner")
	w.land("setup", runner, ".guildbotics-ci.toml", branviltest.RequiredPipeline("test"))
	head := w.PushChange("behind", "behind.txt", "1\n")
	n := number(w.OpenPull("behind", []any{}))
	runner.Drain("success")
	if s := w.review(n, w.Owner, "approve", head); s != http.StatusCreated {
		t.Errorf("the owner's review: %d", s)
	}

	main := w.land("gain", runner, ".guildbotics-ci.toml", branviltest.RequiredPipeline("test", "lint"))
	ciEqual(t, w.Checks(n).At("required_names"), []string{"test", "lint"}, "required_names")
	if lint := branviltest.Check(t, w.Checks(n), "lint"); lint.S("conclusion") != "failure" {
		t.Errorf("%v", lint)
	}
	if w.hasBlocker(n, "required_removal") {
		t.Error("required_removal")
	}
	checks := w.Blocker(n, "head_checks")
	if checks == nil {
		t.Fatal("no head_checks")
	}
	ciEqual(t, checks.At("jobs"), []string{"lint"}, "head_checks jobs")
	status, v := w.merge(n, head, main)
	refusedFor(t, status, v, "head_checks")
}
