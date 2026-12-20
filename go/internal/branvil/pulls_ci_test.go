package branvil_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

// Pull requests whose order, patrol and conflicts read their checks.

// repoSettings changes fields of the world's repository settings as the
// owner.
func repoSettings(w *branviltest.World, fields map[string]any) {
	w.T.Helper()
	fields["revision"] = w.OK(w.RepoPath(), w.Owner).At("revision").V
	w.Want(http.StatusOK, "PATCH", w.RepoPath(), w.Owner, fields)
}

// requireApprovals sets the approvals a merge into the world's repository
// needs.
func requireApprovals(w *branviltest.World, n int) {
	w.T.Helper()
	repoSettings(w, map[string]any{"required_approvals": n})
}

// approve approves pull request at's head as token.
func approve(w *branviltest.World, at, token, head string) {
	w.T.Helper()
	w.Want(http.StatusCreated, "POST", at+"/reviews", token, map[string]any{"verdict": "approve", "commit": head})
}

func TestReadinessOrderIsAppliedBeforePaginationAndBoundToTheCursor(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	pulls := w.RepoPath() + "/pulls"
	requireApprovals(w, 1)
	// Two full pages and a partial page. The oldest pull ranks above all the
	// drafts.
	const count = 5
	for i := range count {
		head := fmt.Sprintf("feature-%d", i)
		w.PushChange(head, "f.txt", fmt.Sprint(i))
		w.Want(http.StatusCreated, "POST", pulls, w.Mira, map[string]any{"head": head, "title": "PR " + head, "draft": i > 0})
	}

	url := pulls + "?sort=readiness&limit=2"
	page := w.OK(url, w.Mira)
	found := page.Items("items")
	if len(found) != 2 || found[0].N("number") != 1 || found[0].N("merge_order", 0) != 4 {
		t.Fatalf("first page %v", page)
	}
	if status, _ := w.Get(pulls+"?sort=updated&limit=2&cursor="+page.S("next_cursor"), w.Mira); status != http.StatusBadRequest {
		t.Errorf("a readiness cursor in another order: %d", status)
	}
	for _, size := range []int{2, 1} {
		page = w.OK(url+"&cursor="+page.S("next_cursor"), w.Mira)
		items := page.Items("items")
		if len(items) != size {
			t.Fatalf("page %v", page)
		}
		found = append(found, items...)
	}
	if !page.Null("next_cursor") {
		t.Errorf("a cursor after the last page: %v", page)
	}
	var numbers []int
	for i, p := range found {
		if i > 0 && p.N("merge_order", 0) != 6 {
			t.Errorf("draft %v", p)
		}
		numbers = append(numbers, int(p.N("number")))
	}
	slices.Sort(numbers)
	if !slices.Equal(numbers, []int{1, 2, 3, 4, 5}) {
		t.Errorf("numbers %v", numbers)
	}
	if status, _ := w.Get(pulls+"?sort=unknown", w.Mira); status != http.StatusBadRequest {
		t.Errorf("an unknown order: %d", status)
	}
}

// byUpdate are the labels of pull requests ns, least recently updated
// first.
func byUpdate(w *branviltest.World, ns ...uint64) []string {
	w.T.Helper()
	type entry struct{ updated, label string }
	var found []entry
	for _, n := range ns {
		found = append(found, entry{w.OK(pullAt(w, n), w.Owner).S("updated_at"), fmt.Sprintf("!%d", n)})
	}
	slices.SortFunc(found, func(a, b entry) int {
		if a.updated != b.updated {
			return map[bool]int{true: -1, false: 1}[a.updated < b.updated]
		}
		return map[bool]int{true: -1, false: 1}[a.label < b.label]
	})
	labels := make([]string, len(found))
	for i, e := range found {
		labels[i] = e.label
	}
	return labels
}

// patrolWalk are the labels of the patrol's items for token, page by page
// limit at a time.
func patrolWalk(w *branviltest.World, token string, limit int) []string {
	w.T.Helper()
	walked := []string{}
	cursor := ""
	for {
		page := w.OK(fmt.Sprintf("/pulls?involves=me&state=open&draft=false&limit=%d%s", limit, cursor), token)
		for _, p := range page.Items("items") {
			walked = append(walked, p.S("label"))
		}
		if page.Null("next_cursor") {
			return walked
		}
		cursor = "&cursor=" + page.S("next_cursor")
	}
}

func TestThePatrolPutsFirstWhatWaitsForLeastOnceTheWorkIsDone(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewParallelRunner(w, "patrol-runner")
	land := func(n uint64) {
		t.Helper()
		at := pullAt(w, n)
		branviltest.Eventually(t, fmt.Sprintf("!%d passed", n), func() bool {
			return len(w.OK(at, w.Owner).Items("landing", "blockers")) == 0
		})
		p := w.OK(at, w.Owner)
		w.Want(http.StatusOK, "POST", at+"/merge", w.Owner, map[string]any{"expected_head": p.S("head_sha"), "expected_base": p.S("base_sha")})
	}
	w.PushChange("pipeline", ".guildbotics-ci.toml", branviltest.RequiredPipeline("test"))
	w.OpenPull("pipeline", []any{})
	runner.Drain("success")
	land(1)
	// !3 changes the README the base changes after it (!2).
	w.SyncMain()
	w.PushChange("conflict", "README.md", "mine\n")
	w.SyncMain()
	w.PushChange("advance", "README.md", "theirs\n")
	w.OpenPull("advance", []any{})
	runner.Drain("success")
	land(2)
	requireApprovals(w, 1)
	w.OpenPull("conflict", []any{})
	w.SyncMain()
	heads := map[string]string{}
	for _, c := range []struct {
		n      uint64
		branch string
	}{{4, "approved"}, {5, "ready"}, {6, "running"}, {7, "failed"}} {
		w.Git("checkout", "-q", "main")
		heads[w.PushChange(c.branch, c.branch+".txt", "x\n")] = c.branch
		if n := uint64(w.OpenPull(c.branch, []any{}).N("number")); n != c.n {
			t.Fatalf("%s is !%d", c.branch, n)
		}
	}
	// Each open head's job is claimed once: !3's and the four above.
	var running []branviltest.J
	claimed := 0
	for claimed < 5 {
		c := runner.NextClaim()
		claimed++
		conclusion := "success"
		switch heads[c.S("sha")] {
		case "running":
			running = append(running, c)
			continue
		case "failed":
			conclusion = "failure"
		}
		if status, v := runner.Finish(c, conclusion); status != http.StatusOK {
			t.Fatalf("finish: %d %v", status, v)
		}
	}
	if len(running) != 1 {
		t.Fatalf("running %v", running)
	}
	for n := uint64(3); n <= 7; n++ {
		w.Want(http.StatusOK, "PUT", pullAt(w, n)+"/reviewers/rowan", w.Owner, map[string]any{})
	}
	// rowan approves !3, which leaves the queue in conflict, then !4, which
	// passes its gate.
	for _, c := range []struct {
		n    uint64
		next string
	}{{3, "conditions"}, {4, "owner_merge"}} {
		at := pullAt(w, c.n)
		approve(w, at, w.Rowan, w.OK(at, w.Owner).S("head_sha"))
		branviltest.Eventually(t, fmt.Sprintf("!%d %s", c.n, c.next), func() bool {
			return w.OK(at, w.Owner).S("landing", "next") == c.next
		})
	}
	if code := w.OK(pullAt(w, 3), w.Owner).S("landing", "blockers", 0, "code"); code != "conflict" {
		t.Errorf("!3's blocker %s", code)
	}
	fives := byUpdate(w, 5, 6)
	eights := byUpdate(w, 3, 4)
	// mira wrote them all: approved and passed (2), approved but in
	// conflict (4), unapproved with checks passed or running (5), failed (6).
	author := []string{"!4", "!3", fives[0], fives[1], "!7"}
	// rowan reviews them: passed (1), running (3), failed (7), approved (8).
	reviewer := []string{"!5", "!6", "!7", eights[0], eights[1]}
	for _, c := range []struct {
		name, token string
		want        []string
	}{{"mira", w.Mira, author}, {"rowan", w.Rowan, reviewer}} {
		for _, limit := range []int{100, 1} {
			if got := patrolWalk(w, c.token, limit); !slices.Equal(got, c.want) {
				t.Errorf("%s's patrol by %d: %v, not %v", c.name, limit, got, c.want)
			}
		}
	}
}

func TestChecksConflictsAreEmptyOrUnknownForClosedOrMissingBranches(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "extra.txt", "feature\n")
	w.OpenPull("feature", []any{})
	at := pullAt(w, 1)
	conflicts := func() branviltest.J { return w.OK(at+"/checks", w.Owner).At("conflicts") }
	if got := conflicts(); !branviltest.Same(got, `[]`) {
		t.Errorf("open: %v", got)
	}
	w.Want(http.StatusOK, "POST", at+"/close", w.Owner, map[string]any{})
	if got := conflicts(); got.V != nil {
		t.Errorf("closed: %v", got)
	}
	w.Want(http.StatusOK, "POST", at+"/reopen", w.Owner, map[string]any{})
	bare := filepath.Join(w.Data, "repos", "acme", "demo.git")
	git := func(args ...string) string {
		t.Helper()
		out, err := branviltest.Git(t, bare, args...)
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return out
	}
	feature := git("rev-parse", "refs/heads/feature")
	git("update-ref", "-d", "refs/heads/feature")
	if got := conflicts(); got.V != nil {
		t.Errorf("without its head: %v", got)
	}
	git("update-ref", "refs/heads/feature", feature)
	git("update-ref", "-d", "refs/heads/main")
	if got := conflicts(); got.V != nil {
		t.Errorf("without its base: %v", got)
	}
}

func TestChecksReportConflictsForUnrelatedHistoriesWithoutLosingCI(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "extra.txt", "feature\n")
	w.OpenPull("feature", []any{})
	write := func(file, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(w.Work, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.Git("checkout", "-q", "--orphan", "orphan")
	w.Git("rm", "-rfq", ".")
	write("unrelated.txt", "independent\n")
	w.Git("add", ".")
	w.Git("commit", "-qm", "unrelated")
	w.PushTo(branviltest.Repo, "orphan:refs/heads/orphan")
	pulls := w.RepoPath() + "/pulls"
	w.Want(422, "POST", pulls, w.Mira, map[string]any{"head": "orphan", "title": "No base"})
	if checks := w.OK(w.RepoPath()+"/commits/"+w.Git("rev-parse", "HEAD")+"/checks", w.Owner); checks.At("run_registered").V != false {
		t.Fatalf("unexpected run: %v", checks)
	}
	if got := w.OK(pulls, w.Owner).Items("items"); len(got) != 1 {
		t.Fatalf("pulls after rejection: %v", got)
	}
	for _, conflict := range []bool{false, true} {
		if conflict {
			write("README.md", "different root\n")
			w.Git("add", ".")
			w.Git("commit", "-qm", "add conflict")
		}
		w.PushTo(branviltest.Repo, "+orphan:refs/heads/feature")
		head := w.Git("rev-parse", "HEAD")
		path := pulls + "/1"
		pull := w.OK(path, w.Owner)
		for _, item := range []branviltest.J{pull, w.OK(pulls, w.Owner).At("items", 0)} {
			if item.S("diff_error") != "no_merge_base" {
				t.Fatalf("missing diff error: %v", item)
			}
		}
		w.Want(422, "GET", path+"/files", w.Owner, nil)
		w.Want(422, "POST", path+"/inline-comments", w.Rowan, map[string]any{"body": "here", "commit": head, "path": "unrelated.txt", "line": 1, "side": "RIGHT"})
		rejection := w.Want(409, "POST", path+"/merge", w.Owner, mergeInputFor(pull))
		if !strings.Contains(rejection.S("error", "message"), "no common ancestor") {
			t.Fatalf("merge rejection: %v", rejection)
		}
		checks := w.OK(path+"/checks", w.Owner)
		want := map[bool]string{false: `[]`, true: `["README.md"]`}[conflict]
		if _, ok := checks.At("checks").V.([]any); checks.S("head_sha") != head || !ok || !branviltest.Same(checks.At("conflicts"), want) {
			t.Errorf("conflict %v: %v", conflict, checks)
		}
	}
}

func TestReadinessPlacesAnswerOnlyWorkBeforeMissingApprovals(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	requireApprovals(w, 1)
	for n := uint64(1); n <= 4; n++ {
		w.Git("checkout", "-q", "main")
		head := w.PushChange(fmt.Sprintf("sort%d", n), fmt.Sprintf("%d.txt", n), "change")
		w.OpenPull(fmt.Sprintf("sort%d", n), []any{})
		if n < 4 {
			w.Want(http.StatusCreated, "POST", pullAt(w, n)+"/reviews", w.Rowan, map[string]any{"verdict": "approve", "commit": head})
		}
	}
	w.Want(http.StatusCreated, "POST", pullAt(w, 3)+"/comments", w.Owner, map[string]any{"body": "Please explain."})
	branviltest.Eventually(t, "ready pairs", func() bool {
		var stages []float64
		for _, p := range w.OK(w.RepoPath()+"/pulls?sort=readiness", w.Owner).Items("items") {
			stages = append(stages, p.N("merge_order", 0))
		}
		return slices.Equal(stages, []float64{0, 0, 2, 4})
	})
}

func TestQueuedChecksDoNotReadUnrelatedClosedPulls(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	requireApprovals(w, 1)
	w.PushChange("past", "notes", "past")
	past := number(w.OpenPull("past", []any{}))
	w.Want(200, "POST", w.PullPath(past)+"/close", w.Mira, nil)
	w.PushChange("feature", ".guildbotics-ci.toml", branviltest.Pipeline("z", "a")+"paths=['notes']\n")
	n := number(w.OpenPull("feature", []any{}))

	// An unreadable historical record exposes a full scan without a timing threshold.
	w.Stop()
	branviltest.EditRecords(t, branvil.Layout(w.Data).DB(), store.Pulls, func(p map[string]any) {
		if p["state"] == "closed" {
			delete(p, "title")
		}
	})
	w.Restart()
	if status, _ := w.Get(w.PullPath(past), w.Owner); status != http.StatusInternalServerError {
		t.Fatalf("reading the damaged pull returned %d", status)
	}
	runner := branviltest.NewRunner(w, "builder")
	report := branviltest.RunnerReport()
	report.Images[0].Reference = "other"
	if runner.ClaimWith(report) != nil {
		t.Fatal("runner claimed a job without its image")
	}
	if got := checkNames(w.Checks(n)); !slices.Equal(got, []string{"z", "a"}) {
		t.Fatalf("queued checks: %v", got)
	}
	if rows := w.OK(w.RepoPath()+"/pulls?state=open&sort=readiness&post_merge=active", w.Owner).Items("items"); len(rows) != 1 || number(rows[0]) != n {
		t.Fatalf("open pulls: %v", rows)
	}
	w.OK(w.RepoPath(), w.Owner)
	if got := runner.NextClaim().At("job").S("name"); got != "z" {
		t.Fatalf("first claimed job: %s", got)
	}
}

// BenchmarkPullList isolates runner polling, the initial page and per-row checks.
func BenchmarkPullList(b *testing.B) {
	for _, closed := range []int{0, 100} {
		for _, jobs := range []int{1, 6} {
			b.Run(fmt.Sprintf("closed=%d/jobs=%d", closed, jobs), func(b *testing.B) {
				w := branviltest.NewWorld(b, nil)
				requireApprovals(w, 1)
				w.PushChange("past", "past", "past")
				for range closed {
					n := number(w.OpenPull("past", []any{}))
					w.Want(200, "POST", w.PullPath(n)+"/close", w.Mira, nil)
				}
				// Drop the backlog of landing events from building the history.
				w.Restart()
				var pulls []uint64
				pipeline := branviltest.Pipeline([]string{"a", "b", "c", "d", "e", "f"}[:jobs]...)
				for _, branch := range []string{"one", "two"} {
					w.Git("checkout", "-q", "main")
					w.PushChange(branch, ".guildbotics-ci.toml", pipeline+"paths=['.guildbotics-ci.toml']\n# "+branch)
					pulls = append(pulls, number(w.OpenPull(branch, []any{})))
				}
				url := w.RepoPath() + "/pulls?state=open&sort=readiness&post_merge=active&limit=30"
				if len(w.OK(url, w.Owner).Items("items")) != len(pulls) {
					b.Fatal("unexpected open pull count")
				}
				for _, n := range pulls {
					checks := w.Checks(n).Items("checks")
					if len(checks) != jobs || slices.ContainsFunc(checks, func(c branviltest.J) bool { return c.S("status") != "queued" }) {
						b.Fatalf("unexpected checks: %v", checks)
					}
				}
				runner := branviltest.NewRunner(w, "builder")
				report := branviltest.RunnerReport()
				report.Images[0].Reference = "other"
				b.Run("claim", func(b *testing.B) {
					for b.Loop() {
						if runner.ClaimWith(report) != nil {
							b.Fatal("unexpected claim")
						}
					}
				})
				b.Run("page", func(b *testing.B) {
					for b.Loop() {
						w.OK(url, w.Owner)
					}
				})
				b.Run("checks", func(b *testing.B) {
					for b.Loop() {
						for _, n := range pulls {
							w.Checks(n)
						}
					}
				})
			})
		}
	}
}
