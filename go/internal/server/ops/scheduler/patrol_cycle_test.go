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
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/wire"
	"guildbotics/go/internal/workspace"
)

const patrolPerson = "mira"

type patrolFixture struct {
	t          *testing.T
	world      *branviltest.World
	faults     *branviltest.Faults
	member     *member
	run        *running
	now        time.Time
	guest      func(wire.CommandFactsJson) error
	calls      []string
	status     observability.Completion
	cli, model string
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
	f := &patrolFixture{t: t, world: w, status: observability.Done, now: time.Now().UTC().Truncate(time.Minute).Add(time.Minute)}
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
	passedReset = rateLimited("2020-01-01T00:00:00Z")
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
		if code, _, err := envtest.HostCall(ctx, entry, "resolve", map[string]any{"key": key, "model": f.model, "policy": "auto"}); code != 200 || err != nil {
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
			Result: observability.RunResult{SubjectType: "ticket", SubjectID: facts.WorkIdentity, SubjectURL: facts.WorkIdentity, Status: f.status},
		}, observability.Redactor{})
		return err
	})
	return wire.CommandReplyJson{}, err
}

func (f *patrolFixture) ticket(title string) branviltest.J {
	f.t.Helper()
	return f.world.Want(201, "POST", f.world.RepoPath()+"/tickets", f.world.Owner,
		map[string]any{"title": title, "assignee": patrolPerson, "lane": "ready"})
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
	reviewer := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	t.Cleanup(reviewer.Close)
	if _, err := reviewer.CommentPull(t.Context(), pull.S("url"), "Please check.", nil); err != nil {
		t.Fatal(err)
	}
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

func TestPatrolResumesRateLimitedTicketsOnceAfterTheirReset(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	f.run.settings.TicketLimit = 2
	f.ticket("Stays ready")
	second := f.ticket("Second ticket").S("url")
	first := f.ticket("First ticket").S("url")
	f.limit(passedReset)
	f.cycle(t.Context(), succeeded, false, first)
	f.cycle(t.Context(), succeeded, false, second)
	f.cycle(t.Context(), succeeded, true, "")

	// The stopped tickets fill the limit. Each continues; one stops again.
	f.cycle(t.Context(), succeeded, false, second)
	f.guest = nil
	f.cycle(t.Context(), succeeded, false, first)
	f.cycle(t.Context(), succeeded, true, "")
	f.limit(futureReset)
	f.cycle(t.Context(), succeeded, false, second)
	f.cycle(t.Context(), succeeded, true, "")
	f.cycle(t.Context(), succeeded, true, "")
}

func TestPatrolKeepsRateLimitedTicketStopped(t *testing.T) {
	for _, test := range []struct {
		name  string
		reset rateLimited
	}{
		{"before the reset", futureReset},
		{"without a reset", ""},
		{"with an open dependency", passedReset},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := branviltest.NewWorld(t, nil)
			f := newPatrolFixture(t, w)
			ticket := f.ticket("Stopped")
			f.limit(test.reset)
			f.cycle(t.Context(), succeeded, true, ticket.S("url"))
			if test.reset == passedReset {
				path := w.RepoPath() + "/tickets/" + ticket.S("key")
				w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": w.OK(path, w.Owner).N("revision"),
					"add_blocked_by": []string{w.Ticket("Dependency").S("url")}})
			}
			f.cycle(t.Context(), succeeded, true, "")
		})
	}
}

func TestPatrolResumesRateLimitedTicketAfterItOpenedAPull(t *testing.T) {
	for _, merged := range []bool{false, true} {
		t.Run(fmt.Sprintf("merged=%t", merged), func(t *testing.T) {
			w := branviltest.NewWorld(t, nil)
			f := newPatrolFixture(t, w)
			ticket := f.ticket("Stopped").S("url")
			w.PushChange("feature", "file", "change")
			var pull branviltest.J
			f.guest = func(wire.CommandFactsJson) error {
				pull = w.OpenPull("feature", []any{map[string]any{"url": ticket, "closes": false}})
				return passedReset
			}
			f.cycle(t.Context(), succeeded, true, ticket)
			if merged {
				w.Want(200, "POST", w.PullPath(1)+"/merge", w.Owner,
					map[string]any{"expected_head": pull.S("head_sha"), "expected_base": pull.S("base_sha")})
			}
			f.guest = nil
			f.cycle(t.Context(), succeeded, true, ticket)
			f.cycle(t.Context(), succeeded, true, "")
		})
	}
}

// Work on a pull with several open tickets belongs to the pull, so its run
// does not name the stopped ticket.
func TestPatrolTakesTurnsBetweenResumedTicketAndItsPull(t *testing.T) {
	for _, name := range []string{"pull reports", "pull merges before it reports", "pull fails", "ticket first", "dependency closed", "pull paused until closed"} {
		t.Run(name, func(t *testing.T) {
			w := branviltest.NewWorld(t, nil)
			f := newPatrolFixture(t, w)
			f.run.opts.Runner.Boundary = new(execution.Boundary)
			other := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner,
				map[string]any{"title": "Other", "assignee": patrolPerson, "lane": "new"}).S("url")
			stopped := f.ticket("Stopped")
			ticket := stopped.S("url")
			if name == "dependency closed" {
				f.now, _ = base.ParseTimestamp(stopped.S("assignee", "assigned_at"))
				f.status = observability.Blocked
				f.cycle(t.Context(), succeeded, true, ticket)
				f.status = observability.Done
				dep := w.Ticket("Dependency")
				path := w.RepoPath() + "/tickets/"
				w.Want(200, "PATCH", path+stopped.S("key"), w.Owner, map[string]any{"add_blocked_by": []string{dep.S("url")}})
				w.Want(200, "PATCH", path+dep.S("key"), w.Owner, map[string]any{"state": "closed"})
			} else {
				f.limit(passedReset)
				f.cycle(t.Context(), succeeded, true, ticket)
			}
			w.PushChange("feature", "file", "change")
			opened := w.OpenPull("feature", []any{
				map[string]any{"url": ticket, "closes": false}, map[string]any{"url": other, "closes": false},
			})
			pull := opened.S("url")
			comment := func() {
				w.Want(201, "POST", w.PullPath(1)+"/comments", w.Rowan, map[string]any{"body": "Please check."})
			}
			// Patrol again while the selected work is still running.
			during := func(result error) {
				f.guest = func(wire.CommandFactsJson) error {
					f.guest = nil
					switch name {
					case "ticket first", "dependency closed":
						comment()
					case "pull merges before it reports":
						w.Want(201, "POST", w.PullPath(1)+"/comments", w.Mira, map[string]any{"body": "Checked."})
						w.Want(200, "POST", w.PullPath(1)+"/merge", w.Owner,
							map[string]any{"expected_head": opened.S("head_sha"), "expected_base": opened.S("base_sha")})
					}
					f.cycle(t.Context(), succeeded, true, "")
					return result
				}
			}
			switch name {
			case "pull reports", "pull merges before it reports":
				comment()
				during(nil)
				f.cycle(t.Context(), succeeded, false, pull)
				f.cycle(t.Context(), succeeded, true, "")
			case "pull fails":
				comment()
				during(errors.New("guest failure"))
				f.cycle(t.Context(), failed, false, pull)
				f.cycle(t.Context(), succeeded, true, ticket)
			case "ticket first", "dependency closed":
				during(nil)
				f.cycle(t.Context(), succeeded, true, ticket)
				f.cycle(t.Context(), succeeded, true, pull)
			case "pull paused until closed":
				pause := execution.Instruction{Action: "pause", Owner: patrolPerson, Kind: "pull_request", URL: pull, Event: "pause", Position: "2020-01-01T00:00:00.000000Z 1"}
				store := observability.OpenRunStore(f.run.opts.Setting.Workspace)
				if err := f.run.appendEvidence(store, f.records()[0].RunID, "work_instruction", []execution.Instruction{pause}); err != nil {
					t.Fatal(err)
				}
				f.run.opts.Runner.Boundary = new(execution.Boundary)
				f.guest = nil
				f.cycle(t.Context(), succeeded, true, "")
				w.Want(200, "POST", w.PullPath(1)+"/close", w.Owner, nil)
				f.cycle(t.Context(), succeeded, true, ticket)
			}
		})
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

func TestPatrolCancellationLeavesTheCandidateAvailable(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	second := f.ticket("Second ticket")
	firstTicket := f.ticket("First ticket")
	first := firstTicket.S("url")
	// Make a new comment eligible after the failed run without advancing a wall clock.
	assigned, ok := base.ParseTimestamp(firstTicket.S("assignee", "assigned_at"))
	if !ok {
		t.Fatal("first ticket has no assignment timestamp")
	}
	clock := f.run.opts.Setting.Now
	f.run.opts.Setting.Now = func() time.Time { return assigned }
	f.guest = func(wire.CommandFactsJson) error { return errors.New("guest failure") }
	f.cycle(t.Context(), failed, false, first)
	f.run.opts.Setting.Now = clock
	reviewer := f.world.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	t.Cleanup(reviewer.Close)
	if _, err := reviewer.CommentTicket(t.Context(), first, "New details for the next attempt.", nil); err != nil {
		t.Fatal(err)
	}
	// Update the remaining candidate between scans as an owner would.
	f.world.Want(200, "PATCH", f.world.RepoPath()+"/tickets/"+second.S("key"), f.world.Owner,
		map[string]any{"title": "Updated second ticket", "revision": second.N("revision")})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.guest = func(wire.CommandFactsJson) error {
		cancel()
		return context.Canceled
	}
	f.cycle(ctx, deferred, false, second.S("url"))
	f.guest = nil
	f.cycle(t.Context(), succeeded, true, second.S("url"))
	want := map[observability.RunState]string{
		observability.Failed: first, observability.Cancelled: second.S("url"), observability.Succeeded: second.S("url"),
	}
	records := f.records()
	if len(records) != len(want) {
		t.Fatalf("run records %v", records)
	}
	for _, record := range records {
		if record.FinishedAt == nil || record.Source != "routine" || record.WorkIdentity["ticket_url"] != want[record.Status] ||
			record.Status != observability.Failed && record.Attributes["target.title"] != "Updated second ticket" {
			t.Fatalf("run record %+v", record)
		}
		delete(want, record.Status)
	}
	f.cycle(t.Context(), succeeded, true, first)

	const command = "functions/talk_as"
	for _, source := range []string{"scheduled", "routine"} {
		t.Run(source, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var invoked string
			f.run.opts.Runner.Guest = func(context.Context) (environment.Guest, error) {
				return envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
					facts, err := envtest.Facts(entry)
					invoked = facts.RunID
					cancel()
					return wire.CommandReplyJson{}, err
				}), nil
			}
			if result := f.member.runLine(ctx, f.run, command, source, f.now, nil); result != deferred {
				t.Fatalf("%s command returned %v", source, result)
			}
			record, err := observability.OpenRunStore(f.run.opts.Setting.Workspace).Read(invoked)
			if err != nil || record == nil || record.Status != observability.Cancelled || record.Source != source || record.FinishedAt == nil {
				t.Fatalf("%s cancellation record = %+v, %v", source, record, err)
			}
		})
	}
}

func repairFixture(t *testing.T) (*patrolFixture, branviltest.J) {
	t.Helper()
	w := branviltest.NewWorld(t, nil)
	repair := w.SeedRepair(patrolPerson)
	return newPatrolFixture(t, w), repair
}

func TestRepairPullPatrolPrioritizesAndResumesFeedback(t *testing.T) {
	f, ticket := repairFixture(t)
	w := f.world
	reviewer := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	defer reviewer.Close()
	open := func(head string, links any) string {
		w.PushChange(head, head+".txt", head)
		url := w.OpenPull(head, links).S("url")
		if _, err := reviewer.CommentPull(t.Context(), url, "Please check.", nil); err != nil {
			t.Fatal(err)
		}
		return url
	}
	ordinary := open("ordinary", nil)
	open("fix", []any{map[string]any{"url": ticket.S("url"), "closes": false}})
	f.guest = func(wire.CommandFactsJson) error { return errors.New("repair guest failure") }
	f.cycle(t.Context(), failedRepair, false, ticket.S("url"))
	f.guest = nil
	f.cycle(t.Context(), succeeded, true, ordinary)
	f.cycle(t.Context(), succeeded, false, ticket.S("url"))
}

func TestRepairPullPatrolReviewsNewHeadPastLimit(t *testing.T) {
	f, ticket := repairFixture(t)
	w := f.world
	repo := w.OK(w.RepoPath(), w.Owner)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.N("revision"), "review_rounds": 1})
	head := w.PushChange("fix", "fix.txt", "one")
	pull := w.Want(201, "POST", w.RepoPath()+"/pulls", w.Rowan, map[string]any{
		"head": "fix", "title": "Fix", "tickets": []any{map[string]any{"url": ticket.S("url"), "closes": false}},
	}).At("pull")
	path := w.PullPath(1)
	w.Want(201, "POST", path+"/reviews", w.Mira, map[string]any{"verdict": "approve", "commit": head})
	w.PushChange("fix", "fix.txt", "two")
	f.cycle(t.Context(), succeeded, true, pull.S("url"))
	if w.OK(path, w.Owner).At("draft").V != false {
		t.Fatal("repair converted to draft")
	}
}

func TestIdleRepairWaitsForOwnerResume(t *testing.T) {
	f, repair := repairFixture(t)
	w := f.world
	f.cycle(t.Context(), succeeded, true, f.ticket("seed").S("url"))
	path := w.RepoPath() + "/tickets/" + repair.S("key")
	url := w.Want(200, "PUT", path+"/board", w.Owner, map[string]any{"lane": "ready"}).S("url")
	i := execution.Instruction{Action: "pause", Owner: patrolPerson, Kind: "ticket", URL: url, Event: "pause", Position: "2020-01-01T00:00:00.000000Z 1"}
	if err := f.run.appendEvidence(observability.OpenRunStore(f.run.opts.Setting.Workspace), f.records()[0].RunID, "work_instruction", []execution.Instruction{i}); err != nil {
		t.Fatal(err)
	}
	f.run.opts.Runner.Boundary = new(execution.Boundary)
	for _, comment := range []struct{ author, body string }{{w.Rowan, "/resume"}, {w.Owner, "still planning"}, {w.Owner, "/resume"}} {
		w.Want(201, "POST", path+"/comments", comment.author, map[string]any{"body": comment.body})
		f.member.cycle(t.Context(), f.run, false, f.now)
		f.now = f.now.Add(time.Minute)
		if comment.author == w.Owner && comment.body == "/resume" {
			break
		}
		if len(f.records()) != 1 {
			t.Fatal("started a paused repair", f.calls)
		}
	}
	if len(f.calls) != 2 || f.calls[1] != url {
		t.Fatal(f.calls)
	}
}

func TestPatrolFailedRepairDoesNotStarveLaterWork(t *testing.T) {
	f, repair := repairFixture(t)
	w := f.world
	first := f.ticket("First ordinary ticket")
	ticket := f.ticket("Remaining ordinary ticket")
	for _, item := range []branviltest.J{first, ticket} {
		w.Want(200, "PUT", w.RepoPath()+"/tickets/"+item.S("key")+"/board", w.Owner, map[string]any{"lane": "in_progress"})
	}
	f.cycle(t.Context(), succeeded, false, first.S("url"))
	repairURL := w.Want(200, "PUT", w.RepoPath()+"/tickets/"+repair.S("key")+"/board", w.Owner, map[string]any{"lane": "ready"}).S("url")
	f.guest = func(wire.CommandFactsJson) error { return errors.New("repair guest failure") }
	f.cycle(t.Context(), failedRepair, false, repairURL)
	f.guest = nil
	f.cycle(t.Context(), succeeded, true, ticket.S("url"))
	f.faults.Fail("refresh", base.ErrServiceFailed)
	f.cycle(t.Context(), failed, true, "")
	f.faults.Clear()
	f.cycle(t.Context(), succeeded, true, repairURL)
}

func TestScheduledFailureDiagnostics(t *testing.T) {
	for _, kind := range []string{"declaration", "broken index", "service", "runtime", "guest"} {
		t.Run(kind, func(t *testing.T) {
			f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
			setting := f.run.opts.Setting
			root := filepath.Join(setting.Workspace, ".guildbotics/config")
			line, event, want := "functions/talk_as topic=private-input", "command.failed", observability.Failed
			var message string
			switch kind {
			case "declaration", "broken index":
				line = "broken limit=3 a commands"
				if kind == "broken index" {
					if err := os.WriteFile(filepath.Join(root, "secrets.yml"), []byte("["), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				path := filepath.Join(root, "commands", "broken.md")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("---\ndescription: invalid: yaml\n---\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				message = "The declaration of " + path + " cannot be read."
			case "service":
				f.ticket("Scheduled work")
				f.faults.Fail("move_ticket", base.ErrServiceUnavailable)
				line, event, want = TicketCommand, "command.deferred", observability.Deferred
				message = base.T("en", base.ErrServiceUnavailable.Key())
			case "runtime", "guest":
				line += " limit=3 a"
				f.run.opts.Runner.Inherited = func(name string) (string, bool) { return "fixture-value", name == "OPENAI_API_KEY" }
				f.run.opts.Runner.Guest = func(context.Context) (environment.Guest, error) {
					return envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
						if kind == "guest" {
							return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Type: "ValueError", Message: "limit must not be 3. 3が不正です private-input with fixture-value"}}, nil
						}
						return wire.CommandReplyJson{}, errors.New("boot failed at 13 for private-input with fixture-value (3, a)")
					}), nil
				}
				message = "boot failed at 13 for *** with *** (***, ***)"
				if kind == "guest" {
					message = "limit must not be ***. ***が不正です *** with ***"
				}
			}
			f.run.opts.Setting.Announce = func(record map[string]any) {
				if record["type"] == event {
					if _, ok := record["payload"].(map[string]any)["message"]; ok {
						t.Error("local diagnostic was announced")
					}
				}
			}
			f.run.settings.Scheduled, f.run.settings.Routine = true, false
			if err := os.WriteFile(filepath.Join(root, "team/members", patrolPerson, "member.yml"), []byte("task_schedules: [{command: "+line+", schedules: ['* * * * *']}]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.member.readSchedules(root, f.now.Add(-time.Minute), true); err != nil {
				t.Fatal(err)
			}
			f.member.cycle(t.Context(), f.run, false, f.now)
			records := f.records()
			if len(records) != 1 || records[0].Source != "scheduled" || records[0].Status != want {
				t.Fatal(records)
			}
			fact, err := setting.Recorder.Diagnostics(setting.Workspace).Event(records[0].RunID, event)
			payload, _ := fact["payload"].(map[string]any)
			if err != nil || payload["message"] != message {
				t.Fatalf("%s payload = %v, %v, want %q", event, payload, err, message)
			}
		})
	}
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
			f.now = time.Date(2026, time.January, 2, 0, 0, 0, 0, time.Local)
			root := filepath.Join(f.run.opts.Setting.Workspace, ".guildbotics/config")
			if err := os.WriteFile(filepath.Join(root, "team/members", patrolPerson, "member.yml"),
				[]byte("task_schedules: [{command: "+TicketCommand+", schedules: ['0 0 * * *']}]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.member.readSchedules(root, wallTime(f.now.Add(-time.Minute)), true); err != nil {
				t.Fatal(err)
			}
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
				reviewer := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
				defer reviewer.Close()
				if _, err := reviewer.CommentPull(t.Context(), target, "Please check.", nil); err != nil {
					t.Fatal(err)
				}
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

func TestScheduledCompletionRetriesItsOwnOccurrence(t *testing.T) {
	for _, result := range []outcome{deferred, failedRepair} {
		w := branviltest.NewWorld(t, nil)
		f := newPatrolFixture(t, w)
		f.now = time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
		f.run.settings.Scheduled, f.run.settings.Routine = true, false
		root := filepath.Join(f.run.opts.Setting.Workspace, ".guildbotics/config")
		save := func(contents string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(root, "team/members", patrolPerson, "member.yml"), []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		const patrol = "  - {command: " + TicketCommand + ", schedules: ['0 0 * * *']}\n"
		const keep = "  - {command: keep, schedules: ['0 0 * * *']}\n"
		save("task_schedules:\n" + patrol + "  - {command: remove, schedules: ['0 0 * * *']}\n" + keep)
		if err := f.member.readSchedules(root, f.now.Add(-time.Minute), true); err != nil {
			t.Fatal(err)
		}
		f.ticket("Scheduled work")
		var complete func(outcome)
		f.member.dispatch = func(_ string, _ func(context.Context) outcome, finish func(outcome)) outcome {
			complete = finish
			return launched
		}

		now := f.now
		if got := f.member.cycle(t.Context(), f.run, false, f.now); got != launched {
			t.Fatalf("schedule did not launch: %v", got)
		}
		finishPatrol := complete
		save("task_schedules:\n" + keep + patrol)
		f.now = now.Add(time.Minute)
		if got := f.member.cycle(t.Context(), f.run, false, f.now); got != launched || len(f.member.pending) != 0 {
			t.Fatalf("expected only the retained pending command, got %v with queue %v", got, f.member.pending)
		}
		if !f.member.scheduled[1].due.After(f.now) {
			t.Fatal("schedule did not advance while the occurrence ran")
		}
		finishPatrol(result)
		if len(f.member.pending) != 1 || !f.member.pending[0].at.Equal(now) || f.member.pending[0].line != TicketCommand {
			t.Fatalf("the original schedule slot was lost after result %v: %v", result, f.member.pending)
		}
		// Remove both the queued retry and the command still in flight.
		save("task_schedules: []")
		f.now = f.now.Add(time.Minute)
		if got := f.member.cycle(t.Context(), f.run, false, f.now); got != deferred {
			t.Fatal("removed retry launched")
		}
		complete(result)
		if len(f.member.pending) != 0 {
			t.Fatal("removed schedule requeued on completion")
		}
	}
}

func TestDeferredRoutineCompletionWakesAnExhaustedPatrol(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	f.ticket("Retry when the service is back")
	var complete func(outcome)
	f.member.dispatch = func(_ string, _ func(context.Context) outcome, finish func(outcome)) outcome {
		complete = finish
		return launched
	}
	now := f.now
	if got := f.member.cycle(t.Context(), f.run, false, now.Local()); got != launched || f.member.patrol {
		t.Fatalf("first scan did not launch its final candidate: %v", got)
	}
	complete(deferred)
	f.now = now.Add(time.Minute)
	if got := f.member.cycle(t.Context(), f.run, false, f.now.Local()); got != launched {
		t.Fatalf("deferred candidate stayed out of the next patrol: %v", got)
	}
}

func TestMembersSelectingTogetherShareOneTicketLimit(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	f.run.settings.TicketLimit = 1
	s := f.run.opts.Setting
	rowan := f.rowan()
	first := f.ticket("First")
	second := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner,
		map[string]any{"title": "Second", "assignee": "rowan", "lane": "ready"})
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

func TestPatrolWaitsForPullWithMultipleAssignedTickets(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	b := new(execution.Boundary)
	f.run.opts.Runner.Boundary = b
	var links []any
	for _, title := range []string{"one", "two"} {
		ticket := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": title, "assignee": patrolPerson, "lane": "new"})
		links = append(links, map[string]any{"url": ticket.S("url"), "closes": false})
	}
	w.PushChange("feature", "file", "change")
	url := w.OpenPull("feature", links).S("url")
	reviewer := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	defer reviewer.Close()
	if _, err := reviewer.CommentPull(t.Context(), url, "Please check.", nil); err != nil {
		t.Fatal(err)
	}
	b.Claim("chat", execution.Item(f.run.opts.Setting.Workspace, patrolPerson, "pull_request", url))
	f.member.cycle(t.Context(), f.run, false, f.now)
	if len(f.records()) != 0 {
		t.Fatal(f.records())
	}
	b.Release("chat")
	f.member.cycle(t.Context(), f.run, false, f.now.Add(time.Hour))
	if !slices.Equal(f.calls, []string{url}) {
		t.Fatal(f.calls)
	}
}

func TestPatrolKeepsInactiveAuthors(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	opts := f.run.opts
	opts.Host = w.Service.App
	s := opts.Setting
	if err := opts.Host.RegisterExecutionRoot(s.Workspace, branviltest.WS); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		filepath.Join(s.Workspace, ".guildbotics/config/team/project.yml"):                   "language: en\nservices: {ticket_service: {name: branvil}}\n",
		filepath.Join(s.IdentityRoot, ".guildbotics/config/team/members/rowan/identity.yml"): "person_id: rowan\nname: Rowan Release\nperson_type: agent\n",
		filepath.Join(s.Workspace, ".guildbotics/config/team/members/rowan/member.yml"):      "is_active: false\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ticket := f.ticket("Review")
	w.Want(201, "POST", w.RepoPath()+"/tickets/"+ticket.S("key")+"/comments", w.Rowan, map[string]any{"body": "Earlier review"})
	members, err := makeMembers(opts, f.now, "")
	if err != nil || len(members) != 1 || members[0].person != patrolPerson {
		t.Fatalf("patrol: %v %v", members, err)
	}
	tasks, err := members[0].tickets.TicketCandidates(t.Context(), branvil.NewRunHistory(nil))
	if err != nil || len(tasks) != 1 || len(tasks[0].Comments) != 1 || tasks[0].Comments[0].Author != "Rowan Release" {
		t.Fatalf("tasks: %+v %v", tasks, err)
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

func TestPatrolStartsTransitiveDependencyAtTicketLimit(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	f.run.settings.TicketLimit = 1
	path := w.RepoPath() + "/tickets"
	full := f.ticket("Counts toward the limit")
	f.cycle(t.Context(), succeeded, true, full.S("url"))
	needed := f.ticket("Needed")
	f.ticket("Unrelated")
	middle := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Intermediate", "lane": "new", "blocked_by": []string{needed.S("url")}})
	root := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Interactive", "lane": "in_progress", "interactive": true, "assignee": "rowan"})
	w.Want(200, "PATCH", path+"/"+root.S("key"), w.Owner, map[string]any{"add_blocked_by": []string{middle.S("url")}})
	f.cycle(t.Context(), succeeded, true, needed.S("url"))
	f.cycle(t.Context(), succeeded, true, "")
	if count, err := f.member.tickets.InProgressTicketCount(t.Context()); err != nil || count != 2 {
		t.Fatalf("count %d: %v", count, err)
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

func TestPatrolSharesLimitsOnlyWithMatchingTicketModels(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	rowan := f.rowan()
	s := f.run.opts.Setting
	configure := func(person, tool, model string) {
		dir := filepath.Join(s.Workspace, ".guildbotics/config/team/members", person, "intelligences")
		for name, value := range map[string]string{
			"cli_agent_mapping.yml":              "default: cli_agents/" + tool + "/custom.yml",
			"cli_agents/" + tool + "/custom.yml": "parameters: {model: base}\neffort: {high: {model: " + model + "}}",
		} {
			if err := base.AtomicWrite(filepath.Join(dir, name), []byte(value)); err != nil {
				t.Fatal(err)
			}
		}
		f.cli, f.model = tool, model
	}
	configure(patrolPerson, "codex", "one")
	f.limit(futureReset)
	f.cycle(t.Context(), succeeded, true, f.ticket("Stopped").S("url"))
	f.guest = nil
	f.member = rowan
	f.run.opts.Runner.Boundary = new(execution.Boundary)
	f.run.opts.Setting.Recorder = observability.NewRecorder(nil)
	f.now = f.now.Add(25 * time.Hour)
	for _, other := range [][2]string{{"codex", "two"}, {"claude", "one"}} {
		next := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": "Next", "assignee": "rowan", "lane": "ready"})
		configure("rowan", "codex", "one")
		f.cycle(t.Context(), succeeded, true, "")
		if got := w.OK(w.RepoPath()+"/tickets/"+next.S("key"), w.Owner).S("lane"); got != "ready" {
			t.Fatal(got)
		}
		configure("rowan", other[0], other[1])
		f.cycle(t.Context(), succeeded, true, next.S("url"))
	}
}

func TestPatrolWaitsForLatestResetAndManualSuccess(t *testing.T) {
	f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
	f.cli = "codex"
	now := f.now
	f.limit(rateLimited(now.Add(3 * time.Hour).Format(time.RFC3339)))
	f.cycle(t.Context(), succeeded, true, f.ticket("Stopped").S("url"))
	manual := func() {
		t.Helper()
		url := f.ticket("Manual").S("url")
		if got, _ := f.member.patrolCycle(t.Context(), f.run, "manual", f.now, nil); got != succeeded || f.calls[len(f.calls)-1] != url {
			t.Fatal(got, f.calls)
		}
		f.now = f.now.Add(time.Minute)
	}
	f.limit(rateLimited(now.Add(time.Hour).Format(time.RFC3339)))
	manual()
	next := f.ticket("Waiting").S("url")
	f.now = now.Add(2 * time.Hour)
	f.cycle(t.Context(), succeeded, true, "")
	f.guest = nil
	manual()
	f.cycle(t.Context(), succeeded, true, next)
}

func TestPatrolReportsRateLimitOnceAndStartsSavedInstructionAfterReset(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprint(known), func(t *testing.T) {
			f := newPatrolFixture(t, branviltest.NewWorld(t, nil))
			f.cli = "codex"
			reset := f.now.Add(time.Hour)
			f.limit("")
			if known {
				reset = reset.Add(time.Hour)
				f.limit(rateLimited(reset.Format(time.RFC3339)))
			}
			f.cycle(t.Context(), succeeded, true, f.ticket("Stopped").S("url"))
			f.guest = nil
			chat := &queuedChat{}
			f.run.opts.Chat = chat
			f.run.opts.Runner.Boundary = new(execution.Boundary)
			i := execution.Instruction{Owner: patrolPerson, Receiver: "rowan", Kind: "ticket", URL: f.ticket("Requested").S("url"), Event: "event", Text: "start", Thread: "T", Channel: "C", Service: "local"}
			if err := f.run.appendEvidence(observability.OpenRunStore(f.run.opts.Setting.Workspace), f.records()[0].RunID, "work_instruction", []execution.Instruction{i}); err != nil {
				t.Fatal(err)
			}
			for _, at := range []time.Time{f.now, reset.Add(-time.Minute), reset} {
				f.now = at
				f.member.cycle(t.Context(), f.run, false, at)
				if len(chat.replies) != 1 || chat.replies[0] != "rowan/C/T "+base.T("en", "cli.member.instruction_rate_limited", "url", i.URL) || at.Before(reset) && len(f.calls) != 1 {
					t.Fatal(at, f.calls, chat.replies)
				}
			}
			if len(f.calls) != 2 || f.calls[1] != i.URL {
				t.Fatal(f.calls)
			}
		})
	}
}

func TestPatrolKeepsLimitWhenEarlierWorkSucceeds(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	rowan := f.rowan()
	f.cli = "codex"
	started := f.ticket("Already running").S("url")
	w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": "Stops first", "assignee": "rowan", "lane": "ready"})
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

func TestPatrolAllowsExistingWorkAndRepairsDespiteLimit(t *testing.T) {
	f, repair := repairFixture(t)
	w := f.world
	f.cli = "codex"
	f.limit(futureReset)
	f.cycle(t.Context(), succeeded, true, f.ticket("Stopped").S("url"))
	next := f.ticket("Wait")
	path := w.RepoPath() + "/tickets/"
	f.cycle(t.Context(), succeeded, true, "")
	continued := f.ticket("Continue")
	w.Want(200, "PUT", path+continued.S("key")+"/board", w.Owner, map[string]any{"lane": "in_progress"})
	f.cycle(t.Context(), succeeded, false, continued.S("url"))
	w.PushChange("feature", "file", "change")
	pull := w.OpenPull("feature", nil)
	w.Want(201, "POST", w.PullPath(1)+"/comments", w.Rowan, map[string]any{"body": "Please check."})
	f.cycle(t.Context(), succeeded, false, pull.S("url"))
	w.Want(200, "PUT", path+repair.S("key")+"/board", w.Owner, map[string]any{"lane": "ready"})
	f.cycle(t.Context(), succeeded, false, repair.S("url"))
	if w.OK(path+next.S("key"), w.Owner).S("lane") != "ready" {
		t.Fatal(f.calls)
	}
}
