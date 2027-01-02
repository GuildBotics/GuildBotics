package scheduler

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/wire"
	"guildbotics/go/internal/workspace"
)

const patrolPerson = "mira"

type patrolFixture struct {
	t      *testing.T
	world  *branviltest.World
	faults *branviltest.Faults
	member *member
	run    *running
	now    time.Time
	guest  func(wire.CommandFactsJson) error
	calls  []string
	cli    string
}

func newPatrolFixture(t *testing.T, w *branviltest.World) *patrolFixture {
	t.Helper()
	dir := t.TempDir()
	identity, ws, data := filepath.Join(dir, "identity"), filepath.Join(dir, "workspace"), filepath.Join(dir, "machine", "data")
	project := filepath.Join(ws, ".guildbotics", "config", "team")
	profile := filepath.Join(identity, ".guildbotics", "config", "team", "members", patrolPerson)
	for path, contents := range map[string]string{
		filepath.Join(project, "project.yml"):                         "name: Fixture\nlanguage: en\n",
		filepath.Join(project, "members", patrolPerson, "member.yml"): "is_active: true\n",
		filepath.Join(profile, "identity.yml"):                        "person_id: mira\nname: Mira\nperson_type: agent\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pkg, err := filepath.Abs("../../../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := environment.LoadRecipe(filepath.Join(pkg, "templates"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(ws), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &patrolFixture{t: t, world: w, now: time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)}
	if _, err := workspace.EnsureWorkspaceIdentity(identity, ws, f.now); err != nil {
		t.Fatal(err)
	}
	agent := w.Service.Agent(branviltest.WS, patrolPerson, "Mira", nil)
	t.Cleanup(agent.Close)
	f.faults = &branviltest.Faults{PatrolSource: agent}
	f.member = &member{person: patrolPerson, language: "en", tickets: f.faults, code: f.faults,
		routines: []string{TicketCommand}, attempted: make(map[string]bool)}
	f.run = &running{
		id:       "fixture",
		settings: Settings{TicketLimit: 10, Routine: true, RoutineInterval: 30},
		opts: Options{
			Setting: commands.Setting{Workspace: ws, IdentityRoot: identity, Data: data, Log: slog.New(slog.DiscardHandler),
				Recorder: observability.NewRecorder(nil), Now: func() time.Time { return f.now }},
			Runner: &commands.Runner{Package: pkg, Home: dir, Guest: func(context.Context) (environment.Guest, error) {
				return envtest.Guest(f.runGuest), nil
			}},
		},
	}
	return f
}

// rateLimited is a guest failure that carries the limit's reset time.
type rateLimited string

func (rateLimited) Error() string { return "synthetic rate limit" }

const (
	futureReset = rateLimited("2099-01-01T00:00:00Z")
)

func (f *patrolFixture) limit(reset rateLimited) {
	f.guest = func(wire.CommandFactsJson) error { return reset }
}

func (f *patrolFixture) runGuest(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
	req, err := envtest.Request(entry)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	if req.Name != TicketCommand {
		// The optional failure notice can use its default wording.
		return wire.CommandReplyJson{}, nil
	}
	facts, err := envtest.Facts(entry)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	if f.cli != "" {
		key := map[string]string{"person_id": facts.PersonID, "work_kind": facts.WorkKind, "work_identity": facts.WorkIdentity, "adapter": f.cli}
		if code, _, err := envtest.HostCall(ctx, entry, "resolve", map[string]any{"key": key, "model": "", "policy": "auto"}); code != 200 || err != nil {
			return wire.CommandReplyJson{}, fmt.Errorf("resolve CLI: %d %v", code, err)
		}
	}
	f.calls = append(f.calls, facts.WorkIdentity)
	if f.guest != nil {
		if err := f.guest(facts); err != nil {
			if reset, ok := errors.AsType[rateLimited](err); ok {
				return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{
					Type: "CliAgentExecutionError", Message: err.Error(),
					CliAgentResult: &wire.CommandReplyJsonFailureCliAgentResult{
						"error_category": jsontext.Value(`"rate_limited"`),
						"error_details":  jsontext.Value(`{"retry_after_at":"` + string(reset) + `"}`),
					},
				}}, nil
			}
			return wire.CommandReplyJson{}, err
		}
	}
	s := f.run.opts.Setting
	err = base.NewSharedWrites(s.IdentityRoot, s.Workspace).Transaction(func(writer *base.Writer) error {
		_, err := observability.OpenRunStore(s.Workspace).RecordCompletion(writer, facts.RunID, observability.RunCompletion{
			MemberID: facts.PersonID, Now: base.FormatRFC3339(f.now),
			Result: observability.RunResult{SubjectType: "ticket", SubjectID: facts.WorkIdentity, SubjectURL: facts.WorkIdentity, Status: observability.Done},
		}, observability.Redactor{})
		return err
	})
	return wire.CommandReplyJson{}, err
}

func (f *patrolFixture) ticket(title string) branviltest.J {
	f.t.Helper()
	return f.readyTicket(title, patrolPerson)
}

func (f *patrolFixture) readyTicket(title, person string) branviltest.J {
	f.t.Helper()
	ticket := f.world.Want(201, "POST", f.world.RepoPath()+"/tickets", f.world.Owner,
		map[string]any{"title": title, "assignee": person, "lane": "ready"})
	f.advanceTo(ticket.S("assignee", "assigned_at"))
	return ticket
}

func (f *patrolFixture) commentPull(url string) {
	f.t.Helper()
	reviewer := f.world.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	defer reviewer.Close()
	comment, err := reviewer.CommentPull(f.t.Context(), url, "Please check.", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.advanceTo(comment.View.CreatedAt)
}

// Runs must not predate their assignment or the feedback they handle.
func (f *patrolFixture) advanceTo(timestamp string) {
	f.t.Helper()
	at, ok := base.ParseTimestamp(timestamp)
	if !ok {
		f.t.Fatalf("invalid Branvil timestamp %q", timestamp)
	}
	if at.After(f.now) {
		f.now = at
	}
}

func (f *patrolFixture) cycle(ctx context.Context, want outcome, exhausted bool, selected string) {
	f.t.Helper()
	before := len(f.calls)
	got, done := f.member.patrolCycle(ctx, f.run, "routine", f.now, nil)
	f.now = f.now.Add(time.Minute)
	var calls []string
	if selected != "" {
		calls = []string{selected}
	}
	if got != want || done != exhausted || !slices.Equal(f.calls[before:], calls) {
		f.t.Fatalf("patrol = (%v, %t, %v), want (%v, %t, %v)", got, done, f.calls[before:], want, exhausted, calls)
	}
}

func (f *patrolFixture) records() []observability.RunRecord {
	f.t.Helper()
	records, err := observability.OpenRunStore(f.run.opts.Setting.Workspace).MemberRecords(patrolPerson)
	if err != nil {
		f.t.Fatal(err)
	}
	return records
}

func TestPatrolRunsTicketAtNextPollAfterPullRefreshFails(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	ticket := f.ticket("Ticket after pull").S("url")
	w.PushChange("feature", "feature.txt", "feature")
	pull := w.OpenPull("feature", nil)
	f.commentPull(pull.S("url"))
	f.faults.Fail("refresh_pull_request", base.ErrServiceUnsupported)
	if got := f.member.cycle(t.Context(), f.run, false, f.now); got != failed || len(f.records()) != 0 {
		t.Fatalf("failed pull refresh = %v, runs = %v", got, f.records())
	}
	f.now = f.now.Add(time.Minute)
	if got := f.member.cycle(t.Context(), f.run, false, f.now); got != succeeded || !slices.Equal(f.calls, []string{ticket}) {
		t.Fatalf("next poll = %v, guest calls = %v, faults = %v", got, f.calls, f.faults.Calls())
	}
	f.now = f.now.Add(time.Minute)
	if got := f.member.cycle(t.Context(), f.run, false, f.now); got != deferred || len(f.calls) != 1 {
		t.Fatalf("exhausted batch ran before the routine interval: %v %v", got, f.calls)
	}
}

func TestPatrolConsumesFailedRefreshesAndRetriesUnavailableOnes(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	second := f.ticket("Second ticket").S("url")
	firstTicket := f.ticket("First ticket")
	first := firstTicket.S("url")
	f.faults.Fail("refresh", base.ErrServiceUnavailable)
	for range 2 {
		f.cycle(t.Context(), deferred, false, "")
	}
	f.faults.Fail("refresh", base.ErrServiceFailed)
	f.cycle(t.Context(), failed, false, "")
	var refreshed []string
	for _, call := range f.faults.Calls() {
		if call.Operation == "refresh" {
			refreshed = append(refreshed, call.Subject)
		}
	}
	if !slices.Equal(refreshed, []string{first, first, first}) || len(f.records()) != 0 {
		t.Fatalf("refreshes = %v, runs = %v", refreshed, f.records())
	}
	f.faults.Clear()
	f.cycle(t.Context(), succeeded, true, second)
	f.faults.Fail("refresh", base.ErrServiceFailed)
	f.cycle(t.Context(), failed, true, "")
	f.faults.Clear()
	f.cycle(t.Context(), succeeded, true, first)
}

func TestPatrolCandidateFetchErrorsEndTheBatchAndKeepTheirClass(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want outcome
	}{
		{"failure", base.ErrServiceFailed, failed},
		{"unavailable", base.ErrServiceUnavailable, deferred},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
			f.ticket("Second ticket")
			first := f.ticket("First ticket").S("url")
			f.faults.Fail("refresh", base.ErrServiceFailed)
			f.cycle(t.Context(), failed, false, "")
			f.faults.Clear()
			f.faults.Fail("candidates", test.err)
			f.cycle(t.Context(), test.want, true, "")
			setting := f.run.opts.Setting
			diagnostics := setting.Recorder.Diagnostics(setting.Workspace)
			message := base.T("en", test.err.Error())
			result, err := diagnostics.SearchTraces(observability.TraceSearch{Query: &message, SearchTranscript: true, Limit: 2}, nil)
			if err != nil || len(result.(map[string]any)["traces"].([]any)) == 0 {
				t.Fatalf("missing selection failure %q: %v", message, err)
			}
			if len(f.records()) != 0 {
				t.Fatalf("selection errors admitted a run: %v", f.records())
			}
			f.faults.Clear()
			f.cycle(t.Context(), succeeded, false, first)
		})
	}
}

type patrolCandidateRead struct {
	branvil.PatrolSource
	afterList func()
}

func (p patrolCandidateRead) TicketCandidates(ctx context.Context, history branvil.RunHistory) ([]branvil.Task, error) {
	tasks, err := p.PatrolSource.TicketCandidates(ctx, history)
	p.afterList()
	return tasks, err
}

func TestPatrolRunHistoryFailureDuringRefreshOnlyConsumesThatCandidate(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	completed := f.ticket("Previous work").S("url")
	f.cycle(t.Context(), succeeded, true, completed)
	last := f.ticket("Remaining candidate").S("url")
	f.ticket("First candidate")
	records := f.records()
	if len(records) != 1 {
		t.Fatalf("previous work records = %v", records)
	}
	path := filepath.Join(f.run.opts.Setting.Workspace, ".guildbotics/state/task-runs", records[0].RunID, "result.json")
	record, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f.member.tickets = patrolCandidateRead{PatrolSource: f.faults, afterList: func() {
		if err := os.WriteFile(path, []byte("invalid record"), 0o600); err != nil {
			t.Fatal(err)
		}
	}}
	f.cycle(t.Context(), failed, false, "")
	if err := os.WriteFile(path, record, 0o600); err != nil {
		t.Fatal(err)
	}
	f.member.tickets = f.faults
	f.cycle(t.Context(), succeeded, true, last)
}

func TestEmptyScheduledPatrolEndsSelectionFailureStreak(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	f.run.opts.Host = w.Service.App
	calls := make(chan struct{}, 3)
	hook := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls <- struct{}{} }))
	defer hook.Close()
	w.Want(200, "PUT", "/admin/webhook", w.Owner, map[string]any{"url": hook.URL})
	f.run.settings.Scheduled, f.run.settings.Routine = true, false
	root := filepath.Join(f.run.opts.Setting.Workspace, ".guildbotics/config")
	if err := os.WriteFile(filepath.Join(root, "team/members", patrolPerson, "member.yml"),
		[]byte("task_schedules: [{command: "+TicketCommand+", schedules: ['* * * * *']}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.member.cycle(t.Context(), f.run, false, f.now)
	for i, want := range []int{1, 1, 1, 2} {
		if i == 2 {
			f.faults.Clear()
		} else {
			f.faults.Fail("candidates", base.ErrServiceFailed)
		}
		f.now = f.now.Add(time.Minute)
		f.member.cycle(t.Context(), f.run, false, f.now)
		if len(calls) != want {
			t.Fatalf("cycle %d: got %d notifications, want %d", i, len(calls), want)
		}
	}
}

func TestScheduledPatrolRetriesAfterCandidateReadOutage(t *testing.T) {
	for _, phase := range []string{"ticket_view", "linked_tickets"} {
		t.Run(phase, func(t *testing.T) {
			w := branviltest.NewWorld(t, nil)
			f := newPatrolFixture(t, w)
			f.run.settings.Scheduled, f.run.settings.Routine = true, false
			var target string
			if phase == "ticket_view" {
				f.run.settings.TicketLimit = 1
				target = f.ticket("Prerequisite").S("url")
				path := w.RepoPath() + "/tickets"
				waiting := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Waiting", "lane": "in_progress", "assignee": "rowan"})
				w.Want(200, "PATCH", path+"/"+waiting.S("key"), w.Owner, map[string]any{"add_blocked_by": []string{target}})
			} else {
				w.PushChange("feature", "file", "change")
				target = w.OpenPull("feature", nil).S("url")
				f.commentPull(target)
			}
			f.now = time.Date(f.now.Year()+1, time.January, 2, 0, 0, 0, 0, time.Local)
			root := filepath.Join(f.run.opts.Setting.Workspace, ".guildbotics/config")
			if err := os.WriteFile(filepath.Join(root, "team/members", patrolPerson, "member.yml"),
				[]byte("task_schedules: [{command: "+TicketCommand+", schedules: ['0 0 * * *']}]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.member.readSchedules(root, wallTime(f.now.Add(-time.Minute)), true); err != nil {
				t.Fatal(err)
			}
			f.faults.Fail(phase, base.ErrServiceUnavailable)
			f.member.cycle(t.Context(), f.run, false, f.now)
			if len(f.records()) != 0 {
				t.Fatal("admitted work during the outage")
			}
			f.faults.Clear()
			f.now = f.now.Add(time.Minute)
			f.member.cycle(t.Context(), f.run, false, f.now)
			if !slices.Equal(f.calls, []string{target}) {
				t.Fatalf("scheduled work after recovery = %v, want %s, reads %v", f.calls, target, f.faults.Calls())
			}
		})
	}
}

func TestMembersSelectingTogetherShareOneTicketLimit(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	f.run.settings.TicketLimit = 1
	s := f.run.opts.Setting
	rowan := f.rowan()
	first := f.ticket("First")
	second := f.readyTicket("Second", "rowan")
	path := func(ticket branviltest.J) string { return w.RepoPath() + "/tickets/" + ticket.S("key") }

	// Both members choose a ticket before either run starts.
	var runs []func(context.Context) outcome
	for _, m := range []*member{f.member, rowan} {
		m.dispatch = func(_ string, run func(context.Context) outcome, _ func(outcome)) outcome {
			runs = append(runs, run)
			return launched
		}
		if got, _ := m.patrolCycle(t.Context(), f.run, "routine", f.now, nil); got != launched {
			t.Fatalf("%s selected nothing: %v", m.person, got)
		}
		m.dispatch = nil
	}
	if got := runs[0](t.Context()); got != succeeded {
		t.Fatal(got)
	}
	if got := runs[1](t.Context()); got != deferred {
		t.Fatalf("run past the limit: %v", got)
	}
	if !slices.Equal(f.calls, []string{first.S("url")}) || w.Want(200, "GET", path(second), w.Owner, nil).S("lane") != "ready" {
		t.Fatalf("started %v", f.calls)
	}
	records, err := observability.OpenRunStore(s.Workspace).MemberRecords("rowan")
	if err != nil || slices.ContainsFunc(records, func(r observability.RunRecord) bool { return r.Status != observability.Deferred }) {
		t.Fatalf("runs %+v %v", records, err)
	}

	// The other member's ticket holds the place until it is closed.
	patrol := func() {
		f.now = f.now.Add(time.Minute)
		clear(rowan.attempted)
		if got, _ := rowan.patrolCycle(t.Context(), f.run, "routine", f.now, nil); got != succeeded {
			t.Fatal(got)
		}
	}
	patrol()
	if len(f.calls) != 1 {
		t.Fatalf("started past the limit: %v", f.calls)
	}
	w.Want(200, "PATCH", path(first), w.Owner, map[string]any{"state": "closed"})
	patrol()
	if !slices.Equal(f.calls, []string{first.S("url"), second.S("url")}) {
		t.Fatalf("started %v", f.calls)
	}
}

func TestReviewLimitHoldUntilHumanActivity(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	_, repo := w.Get(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.(map[string]any)["revision"], "review_rounds": 1})
	head := w.PushChange("topic", "file", "one")
	author := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	defer author.Close()
	pull, err := author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: "topic", Title: "Change"})
	if err != nil {
		t.Fatal(err)
	}
	reviewer := w.Service.Agent(branviltest.WS, patrolPerson, "Mira", nil)
	defer reviewer.Close()
	url := pull.View.URL
	if _, err := reviewer.Review(t.Context(), url, branvil.NewReview{Verdict: "request_changes", Commit: head, Body: "Please fix"}); err != nil {
		t.Fatal(err)
	}
	w.PushChange("topic", "file", "two")
	f.run.opts.Host = w.Service.App
	f.faults.Fail("convert_pull_request_to_draft", base.ErrServiceUnavailable)
	f.cycle(t.Context(), deferred, true, "")
	if len(f.records()) != 0 {
		t.Fatal("an unavailable draft conversion held the review")
	}
	f.faults.Fail("convert_pull_request_to_draft", base.ErrServiceUnsupported)
	f.now = time.Now()
	for range 2 {
		f.cycle(t.Context(), succeeded, true, "")
	}
	comments, err := author.Read(t.Context(), branvil.PullRequestComments, url, nil, "")
	if err != nil || len(comments.Items) != 1 || len(f.records()) != 1 {
		t.Fatalf("comments %d records %d: %v", len(comments.Items), len(f.records()), err)
	}
	setting := f.run.opts.Setting
	fact, err := setting.Recorder.Diagnostics(setting.Workspace).Event(f.records()[0].RunID, "work_stop.notified")
	payload, _ := fact["payload"].(map[string]any)
	if err != nil || payload["reason"] != "failed" {
		t.Fatalf("wrong notification: %v %v", payload, err)
	}
	if _, err := author.CommentPull(t.Context(), url, "Please retry", nil); err != nil {
		t.Fatal(err)
	}
	f.faults.Clear()
	f.cycle(t.Context(), succeeded, true, "")
	view, err := author.PullView(t.Context(), url)
	if err != nil || !view.Draft {
		t.Fatalf("did not resume: %+v %v", view, err)
	}
}

func (f *patrolFixture) rowan() *member {
	t, w := f.t, f.world
	s := f.run.opts.Setting
	for path, body := range map[string]string{
		filepath.Join(s.IdentityRoot, ".guildbotics/config/team/members/rowan/identity.yml"): "person_id: rowan\nname: Rowan\nperson_type: agent\n",
		filepath.Join(s.Workspace, ".guildbotics/config/team/members/rowan/member.yml"):      "is_active: true\n",
	} {
		if err := base.AtomicWrite(path, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	agent := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	t.Cleanup(agent.Close)
	rowan := &member{person: "rowan", language: "en", tickets: agent, code: agent,
		routines: []string{TicketCommand}, attempted: make(map[string]bool)}
	return rowan
}

func TestPatrolKeepsLimitWhenEarlierWorkSucceeds(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	rowan := f.rowan()
	f.cli = "codex"
	started := f.ticket("Already running").S("url")
	f.readyTicket("Stops first", "rowan")
	f.guest = func(wire.CommandFactsJson) error {
		f.now = f.now.Add(time.Minute)
		f.limit(futureReset)
		if got, _ := rowan.patrolCycle(t.Context(), f.run, "routine", f.now, nil); got != succeeded || len(f.calls) != 2 {
			t.Fatal(got, f.calls)
		}
		f.now = f.now.Add(time.Minute)
		return nil
	}
	if got, _ := f.member.patrolCycle(t.Context(), f.run, "routine", f.now, nil); got != succeeded || f.calls[0] != started {
		t.Fatal(got, f.calls)
	}
	f.guest = nil
	f.ticket("Must wait")
	f.cycle(t.Context(), succeeded, true, "")
}
