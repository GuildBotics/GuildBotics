package branvil

import (
	"encoding/json/jsontext"
	"fmt"
	"os/exec"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/branvil/store"
)

// pullFixture is a service with the owner fixture-owner, the repository
// acme/demo, and its pull request !1 from feature to main, not yet written.
func pullFixture(t *testing.T) (*App, *caller, *Repo, *Pull) {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	s := openStore(t)
	member, err := write(s, func(w *store.Writer) (*Member, error) {
		return InsertMember(w, NewMember{Name: "fixture-owner", Kind: MemberOwner})
	})
	if err != nil {
		t.Fatal(err)
	}
	a := NewApp(&Config{ConfigFile: defaultConfigFile(), DataDir: t.TempDir()}, "http://127.0.0.1:7878", s, &MemoryVault{}, program)
	if err := a.Layout.Create(); err != nil {
		t.Fatal(err)
	}
	c := &caller{member}
	if _, err := a.createWorkspace(c, NewWorkspace{Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.createRepo(t.Context(), c, NewRepo{Path: "acme/demo"}); err != nil {
		t.Fatal(err)
	}
	repo, err := a.visible(c, "acme/demo")
	if err != nil {
		t.Fatal(err)
	}
	at := now()
	p := &Pull{Repo: repo.ID, Number: 1, Title: "Serialize closing", State: "open", Author: "fixture-owner",
		Head: "feature", Base: "main", CreatedAt: at, UpdatedAt: at, Revision: 1}
	return a, c, repo, p
}

func putPulls(t *testing.T, a *App, pulls ...*Pull) {
	t.Helper()
	err := a.Store.Write(func(w *store.Writer) error {
		for _, p := range pulls {
			if err := writePull(w, nil, p); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAChangeReadsTheArchivingInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	a, _, repo, _ := pullFixture(t)
	archived := *repo
	archived.Archived = true
	if err := a.Store.Write(func(w *store.Writer) error { return w.Put(store.Repos, idKey(archived.ID), &archived) }); err != nil {
		t.Fatal(err)
	}
	// repo still says not archived, as a copy read before the archiving.
	err := a.Store.Write(func(w *store.Writer) error {
		_, err := changeablePull(w, repo, 1)
		return err
	})
	if appError(err).Code != "repo_archived" {
		t.Errorf("a change of an archived repository: %v", err)
	}
}

// The repository lock is what queue work holds. Reopening registers no CI
// in this build, so only that it ends is checked of it.
func TestClosingWaitsForQueueWorkAndReopeningReleasesTheLockBeforeCi(t *testing.T) {
	t.Parallel()
	a, c, repo, p := pullFixture(t)
	putPulls(t, a, p)
	// Closing ends the pull request's landing.
	landing := itemKey(repo.ID, 1)
	if err := a.Store.Write(func(w *store.Writer) error { return w.PutRaw(store.Landing, landing, []byte("{}")) }); err != nil {
		t.Fatal(err)
	}
	unlock, err := a.repoLocks.lock(t.Context(), repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		view *PullView
		err  error
	}
	closing := make(chan result, 1)
	go func() {
		view, err := a.setPullOpen(t.Context(), c, repo.Path, 1, false)
		closing <- result{view, err}
	}()
	select {
	case <-closing:
		t.Fatal("closing did not wait for the in-flight queue update")
	case <-time.After(soon):
	}
	state, err := read(a.Store, func(r *store.Reader) (string, error) {
		p, err := loadPull(r, repo, 1)
		if err != nil {
			return "", err
		}
		return p.State, nil
	})
	if err != nil || state != "open" {
		t.Fatalf("while closing waits: %s, %v", state, err)
	}
	unlock()
	if closed := <-closing; closed.err != nil || closed.view.State != "closed" {
		t.Fatalf("closed: %+v", closed)
	}
	if found, err := read(a.Store, func(r *store.Reader) (bool, error) { return r.Exists(store.Landing, landing) }); err != nil || found {
		t.Errorf("the landing of a closed pull request: %v, %v", found, err)
	}
	reopened, err := a.setPullOpen(t.Context(), c, repo.Path, 1, true)
	if err != nil || reopened.State != "open" {
		t.Fatalf("reopened: %+v, %v", reopened, err)
	}
}

func TestEqualUpdateTimesPageByDescendingNumberWithoutLosingTies(t *testing.T) {
	t.Parallel()
	a, c, repo, pull := pullFixture(t)
	var pulls []*Pull
	for n := range uint64(35) {
		p := *pull
		p.Number, p.UpdatedAt = n+1, "2026-10-20T00:00:00.000Z"
		p.Head = fmt.Sprintf("feature-%d", p.Number)
		pulls = append(pulls, &p)
	}
	putPulls(t, a, pulls...)
	var want []uint64
	for n := uint64(35); n >= 1; n-- {
		want = append(want, n)
	}
	for _, limit := range []int{1, 30, 100} {
		var seen []uint64
		for cursor := ""; ; {
			page, err := newPageReq([]byte("key"), "pulls", limit, true, cursor)
			if err != nil {
				t.Fatal(err)
			}
			result, err := a.listPulls(t.Context(), c, repo.Path, PullQuery{}, page)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range result.Items {
				seen = append(seen, p.Number)
			}
			if result.NextCursor == nil {
				break
			}
			cursor = *result.NextCursor
		}
		if !slices.Equal(seen, want) {
			t.Errorf("limit %d: %v", limit, seen)
		}
	}
}

func TestTicketAndPullMutationsPublishTheAuthenticatedActor(t *testing.T) {
	t.Parallel()
	a, c, repo, p := pullFixture(t)
	putPulls(t, a, p)
	sub := a.Events.Subscribe()
	defer sub.Cancel()
	expect := func(kind string, actor MemberKind) {
		t.Helper()
		notice, ok := sub.Next(t.Context())
		if !ok || notice.Change.Kind != kind || notice.Change.Actor == nil || *notice.Change.Actor != actor {
			t.Fatalf("expected a %s event by %s: %+v", kind, actor, notice)
		}
	}
	for _, kind := range []MemberKind{MemberOwner, MemberAgent} {
		c.member.Kind = kind
		if _, err := a.addPullComment(c, repo.Path, 1, NewComment{Body: "A comment"}); err != nil {
			t.Fatal(err)
		}
		expect("pull", kind)
		ticket, err := a.createTicket(c, repo.Path, NewTicket{Title: "Wake attribution"})
		if err != nil {
			t.Fatal(err)
		}
		expect("ticket", kind)
		expect("board", kind)
		if _, err := a.addComment(c, repo.Path, ticket.Key, NewComment{Body: "Another comment"}); err != nil {
			t.Fatal(err)
		}
		expect("ticket", kind)
	}
}

func statement(id, author, at string, meta bool, reactors ...string) CommentView {
	c := CommentView{ID: id, Author: author, Body: "b", CreatedAt: at, URL: "u#" + id}
	if meta {
		notice := jsontext.Value(`{"kind":"notice"}`)
		c.Meta = &notice
	}
	for _, r := range reactors {
		c.Reactions = append(c.Reactions, ReactionView{Author: r, Reaction: "ack"})
	}
	return c
}

func reviewStatement(id, author, at, body string, reactors ...string) ReviewView {
	c := statement(id, author, at, false, reactors...)
	return ReviewView{ID: c.ID, Author: c.Author, Verdict: "approve", Body: body, Commit: "c", SubmittedAt: c.CreatedAt,
		Reactions: c.Reactions, URL: c.URL}
}

func threadStatement(id string, resolved bool, comments ...CommentView) ThreadView {
	t := ThreadView{ID: id, Resolved: resolved, Path: "f", Line: 1, Side: "RIGHT", Commit: "c"}
	for _, c := range comments {
		t.Comments = append(t.Comments, ThreadCommentView{ID: c.ID, Author: c.Author, Body: c.Body,
			CreatedAt: c.CreatedAt, Reactions: c.Reactions, URL: c.URL})
	}
	return t
}

func TestStatementsWaitUntilTheAuthorAnswersEachItsOwnWay(t *testing.T) {
	t.Parallel()
	const t1, t2 = "2026-10-01T00:00:01.000Z", "2026-10-01T00:00:02.000Z"
	ids := func(comments []CommentView, reviews []ReviewView, threads ...ThreadView) []string {
		var out []string
		for _, x := range unansweredIn("Mira", &Activity{comments, reviews, threads}) {
			out = append(out, x.ID)
		}
		return out
	}
	want := func(got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("unanswered %v, not %v", got, want)
		}
	}
	// Each kind of statement, unanswered.
	want(ids([]CommentView{statement("c", "toma", t1, false)}, nil), "c")
	// An approval with a body is a statement.
	want(ids(nil, []ReviewView{reviewStatement("r", "toma", t1, "nit")}), "r")
	// A thread names its last comment.
	want(ids(nil, nil, threadStatement("t", false, statement("i", "toma", t1, false))), "i")
	// Not statements: a notice, a review without a body, a resolved thread,
	// and the author's own words (names fold).
	want(ids(
		[]CommentView{statement("c", "toma", t1, true), statement("own", "mira", t1, false)},
		[]ReviewView{reviewStatement("r", "toma", t1, " \n")},
		threadStatement("t", true, statement("i", "toma", t1, false)),
		threadStatement("u", false, statement("j", "MIRA", t1, false)),
	))
	// A reaction answers each kind.
	want(ids(
		[]CommentView{statement("c", "toma", t1, false, "mira")},
		[]ReviewView{reviewStatement("r", "toma", t1, "nit", "Mira")},
		threadStatement("t", false, statement("i", "toma", t1, false, "mira")),
	))
	// A thread is answered by a reply in it, not by a reaction to an earlier
	// comment or by speaking elsewhere.
	want(ids(nil, nil, threadStatement("t", false, statement("i", "toma", t1, false), statement("j", "mira", t2, false))))
	want(ids([]CommentView{statement("later", "mira", t2, false)}, nil, threadStatement("t", false,
		statement("i", "mira", t1, false), statement("j", "toma", t1, false, "mira"), statement("k", "toma", t1, false))), "k")
	// A comment or review is answered by anything the author says after it:
	// a comment, a review, or an inline comment; not by a notice, and not by
	// words before it.
	c := []CommentView{statement("c", "toma", t1, false)}
	r := []ReviewView{reviewStatement("r", "toma", t1, "nit")}
	want(ids(append(slices.Clone(c), statement("a", "mira", t2, false)), r))
	want(ids(c, append(slices.Clone(r), reviewStatement("a", "mira", t2, ""))))
	want(ids(c, r, threadStatement("t", false, statement("a", "mira", t2, false))))
	want(ids(append(slices.Clone(c), statement("n", "mira", t2, true)), r), "c", "r")
	want(ids(append([]CommentView{statement("a", "mira", "2026-10-01T00:00:00.000Z", false)}, c...), r), "c", "r")
}

func TestThePatrolOrdersByWhatIsLeftToWaitFor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		author, approved bool
		checks           HeadChecks
		rank             uint64
	}{
		{false, false, HeadChecksPassed, 1},
		{true, true, HeadChecksPassed, 2},
		{true, true, HeadChecksRunning, 2},
		{false, false, HeadChecksRunning, 3},
		{true, true, HeadChecksFailed, 4},
		{true, false, HeadChecksPassed, 5},
		{true, false, HeadChecksRunning, 5},
		{true, false, HeadChecksFailed, 6},
		{false, false, HeadChecksFailed, 7},
		{false, true, HeadChecksPassed, 8},
		{false, true, HeadChecksRunning, 8},
		{false, true, HeadChecksFailed, 8},
	} {
		if got := patrolOrder(row.author, row.approved, row.checks); got != row.rank {
			t.Errorf("author %v, approved %v, %s: %d, not %d", row.author, row.approved, row.checks, got, row.rank)
		}
	}
}

func TestStagesFollowRemainingWorkAndAuthorRepliesBreakTies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		next   string
		codes  []string
		checks HeadChecks
		stage  uint64
	}{
		{"following", nil, HeadChecksPassed, 0},
		{"owner_merge_host", nil, HeadChecksPassed, 0},
		{"owner_merge", nil, HeadChecksPassed, 0},
		{"auto_merge", nil, HeadChecksPassed, 0},
		{"publishing", nil, HeadChecksPassed, 1},
		{"owner_publish", nil, HeadChecksPassed, 1},
		{"host_checks", nil, HeadChecksPassed, 1},
		{"conditions", []string{"checking"}, HeadChecksPassed, 2},
		{"conditions", nil, HeadChecksPassed, 2},
		{"conditions", []string{"head_checks"}, HeadChecksRunning, 3},
		{"conditions", []string{"approvals"}, HeadChecksPassed, 4},
		{"conditions", []string{"approvals", "head_checks"}, HeadChecksRunning, 4},
		{"conditions", []string{"conflict"}, HeadChecksPassed, 5},
		{"conditions", []string{"host_failed"}, HeadChecksPassed, 5},
		{"conditions", []string{"already_in_base"}, HeadChecksPassed, 5},
		{"conditions", []string{"publish_requirements"}, HeadChecksPassed, 5},
		{"conditions", []string{"head_checks", "approvals"}, HeadChecksFailed, 5},
		{"owner_fix_auto", nil, HeadChecksPassed, 5},
		{"owner_fix_following", nil, HeadChecksPassed, 5},
		{"host_closed", nil, HeadChecksPassed, 5},
		{"conditions", []string{"draft", "conflict"}, HeadChecksFailed, 6},
	} {
		name := fmt.Sprintf("%s %v %s", row.next, row.codes, row.checks)
		if got := readinessOrder(row.next, row.codes, row.checks, 3); got != [3]uint64{row.stage, 0, 3} {
			t.Errorf("%s: %v", name, got)
		}
		waiting := append(slices.Clone(row.codes), "unanswered")
		if got := readinessOrder(row.next, waiting, row.checks, 3); got != [3]uint64{row.stage, 1, 3} {
			t.Errorf("%s, unanswered: %v", name, got)
		}
	}
}
