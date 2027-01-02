package api_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

func awaitRun(t *testing.T, f *servertest.Fixture, person string) observability.RunRecord {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		for _, record := range must(observability.OpenRunStore(f.Workspace()).Records()) {
			if record.MemberID == person && record.FinishedAt != nil {
				return record
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("no settled run for %s: %v", person, serviceState(t, f))
	return observability.RunRecord{}
}

func TestManualPatrolUsesTheSameTicketRun(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if err = hostMember(ctx, e, "Fixed.", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
			return wire.CommandReplyJson{}, err
		}
		err = hostMember(ctx, e, "Done.", "task", "complete", "--status", "done")
		return wire.CommandReplyJson{TextOutput: "Fixed."}, err
	})
	s, path := patrolFixture(t, f)
	url := readyFixtureTicket(t, s, path, "Manual")
	r := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
	if r.Status != http.StatusOK {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	record := awaitRun(t, f, member)
	if record.Status != observability.Succeeded || record.Source != "manual" || record.ExecutionMode != observability.UserInitiated ||
		record.Result == nil || record.Result.SubjectURL != url || r.JSON(t)["trace_id"] != record.RunID {
		t.Fatal(record)
	}
	r = f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
	if r.Status != 200 || r.JSON(t)["trace_id"] != "" || len(must(observability.OpenRunStore(f.Workspace()).Records())) != 1 {
		t.Fatalf("idle command: %d %s", r.Status, r.Body)
	}
}

func TestManualPatrolReportsTheActiveTargetWhileAnIndependentCommandRuns(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	f, _ := runFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, err := envtest.Request(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if request.Name != patrol {
			return wire.CommandReplyJson{TextOutput: "Independent run"}, nil
		}
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return wire.CommandReplyJson{}, ctx.Err()
		}
		facts, err := envtest.Facts(entry)
		if err == nil {
			err = hostMember(ctx, entry, "Checked.", "ticket", "comment", "--url", facts.WorkIdentity)
		}
		if err == nil {
			err = hostMember(ctx, entry, "Done.", "task", "complete", "--status", "done")
		}
		return wire.CommandReplyJson{}, err
	})
	t.Cleanup(unblock)
	host, path := patrolFixture(t, f)
	ticket := readyFixtureTicket(t, host, path, "First ticket")
	setRoutine(t, f, patrol, 3)
	f.RunService(t)
	select {
	case <-started:
	case <-time.After(8 * time.Second):
		t.Fatal("patrol did not start")
	}
	replaceFixtureFile(t, configPath(f, "commands/write.md"), "---\nbrain: none\n---\n")
	independent := f.Call(t, "POST", runPath, map[string]any{"command": "write", "person": member})
	if independent.Status != 200 || independent.JSON(t)["output"] != "Independent run" {
		t.Fatalf("independent run: %d %s", independent.Status, independent.Body)
	}
	current := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)["active_works"].([]any)
	if len(current) != 1 {
		t.Fatalf("active work: %v", current)
	}
	active := current[0].(map[string]any)
	refused := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
	body := refused.JSON(t)
	details, _ := body["context"].(map[string]any)
	if refused.Status != 409 || body["code"] != "work_already_running" || !strings.Contains(fmt.Sprint(body["message"]), ticket) ||
		details["started_at"] != active["started_at"] || details["run_id"] != active["id"] {
		t.Fatalf("duplicate work: %d %s", refused.Status, refused.Body)
	}
	unblock()
	if run := finished(t, f, active["id"].(string)); run.Status != observability.Succeeded {
		t.Fatalf("the original run did not succeed: %+v", run)
	}
}

func workStopHook(t *testing.T, s *branviltest.Server) <-chan string {
	t.Helper()
	hookCalls := make(chan string, 4)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message map[string]any
		if json.UnmarshalRead(r.Body, &message) != nil {
			w.WriteHeader(400)
			return
		}
		text, _ := message["text"].(string)
		hookCalls <- text
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(hook.Close)
	s.Want(200, "PUT", "/admin/webhook", branviltest.OwnerToken, map[string]any{"url": hook.URL})
	return hookCalls
}

// wantNotice fails unless the owner's screen of the workspace shows, once, the
// notice the webhook received as text, of the kind and with its subject at url.
func wantNotice(t *testing.T, s *branviltest.Server, workspace, kind, text, url string) {
	t.Helper()
	shown := 0
	for _, n := range s.OK("/workspaces/"+workspace+"/notices", branviltest.OwnerToken).Items("items") {
		lines := slices.DeleteFunc([]string{n.S("title"), n.S("url"), n.S("body")}, func(s string) bool { return s == "" })
		if strings.Join(lines, "\n") != text {
			continue
		}
		shown++
		if title := n.S("title"); title == "" || strings.Contains(title, "\n") || strings.Contains(title, "://") || n.S("kind") != kind || n.S("url") != url {
			t.Errorf("shown notice: %v", n)
		}
	}
	if shown != 1 {
		t.Errorf("the screen shows %d notices of:\n%s", shown, text)
	}
}

func wantStopComment(t *testing.T, calls <-chan string, url, body string) string {
	t.Helper()
	select {
	case text := <-calls:
		if body == "" || !strings.Contains(text, url) || !strings.Contains(text, body) {
			t.Fatalf("missing work stop URL or body in %q", text)
		}
		return text
	case <-time.After(5 * time.Second):
		t.Fatal("missing work stop webhook")
		return ""
	}
}

func TestSchedulerNotifiesOwnerAndSuppressesWaitForActiveAgent(t *testing.T) {
	for _, reason := range []string{"blocked", "asking", "agent"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			agentOnly := reason == "agent"
			var rotated atomic.Bool
			comment := strings.Repeat("問", 3496) + "fixture-private-value。後半"
			if reason == "asking" {
				comment = strings.Repeat("問", 1200) + "後半 fixture-private-value"
			}
			guest := envtest.Guest(func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				facts, err := envtest.Facts(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				body := comment
				status := []string{"task", "complete", "--status", reason}
				if agentOnly && facts.PersonID == member {
					body = "@rowan can you check?"
					status = []string{"task", "complete", "--status", "asking", "--waiting-for", "rowan"}
				}
				if facts.PersonID != "fixture-member" {
					status = []string{"task", "complete", "--status", "done"}
				}
				if err = hostMember(ctx, e, body, "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
					return wire.CommandReplyJson{}, err
				}
				if reason == "asking" {
					rotated.Store(true)
				}
				err = hostMember(ctx, e, "Waiting.", status...)
				return wire.CommandReplyJson{}, err
			})
			pkg := must(filepath.Abs("../../../../guildbotics"))
			f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg, Inherited: func(key string) (string, bool) {
				if rotated.Load() {
					return "fixture-replacement", key == "OPENAI_API_KEY"
				}
				return "fixture-private-value", key == "OPENAI_API_KEY"
			}}), pkg)
			s, path := patrolFixture(t, f)
			hookCalls := workStopHook(t, s)
			setRoutine(t, f, patrol, 3)
			if agentOnly {
				addRowan(t, f, s)
				replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"),
					"scheduled: false\nevent_queue: false\nmax_in_progress_tickets: 1\n")
				s.Want(201, "POST", path, branviltest.OwnerToken, map[string]any{"title": "Review", "assignee": "rowan", "lane": "ready"})
			}
			lane := "ready"
			if agentOnly {
				lane = "in_progress"
			}
			url := s.Want(201, "POST", path, branviltest.OwnerToken, map[string]any{"title": "Fix fixture-private-value", "assignee": member, "lane": lane}).S("url")
			f.RunService(t)
			run := awaitRun(t, f, member)
			stopScheduler(t, f, false)
			trace := observability.NewRecorder(nil).Diagnostics(f.Workspace())
			if agentOnly {
				if run.Result == nil || run.Result.Status != observability.Asking || len(run.Result.WaitingFor) != 1 || run.Result.WaitingFor[0] != "rowan" {
					t.Fatal(run)
				}
				record, err := trace.Event(run.RunID, "work_stop.suppressed")
				if err != nil || record == nil {
					t.Fatalf("suppression evidence: %v %v", record, err)
				}
				select {
				case <-hookCalls:
					t.Fatal("an agent-only wait notified the owner")
				default:
				}
			} else {
				if run.Result == nil || string(run.Result.Status) != reason {
					t.Fatal(run)
				}
				if reason == "asking" {
					text := wantStopComment(t, hookCalls, url, strings.Repeat("問", 1200)+"後半 ***")
					wantNotice(t, s, "testing", "question", text, url)
					if strings.Contains(text, "fixture-private-value") {
						t.Fatal("webhook exposed a rotated value")
					}
				} else {
					text := wantStopComment(t, hookCalls, url, strings.Repeat("問", 3496)+"***。…")
					wantNotice(t, s, "testing", "stopped", text, url)
					if strings.Contains(text, "後半") {
						t.Fatal("webhook included omitted text")
					}
					if strings.Contains(text, "fixture-private-value") {
						t.Fatal("unmasked webhook")
					}
				}
			}
		})
	}
}

func TestSchedulerFailureSpeechUsesTheBoundRunAndFallsBackToNotice(t *testing.T) {
	for _, speech := range []string{"  I will check the run.  ", ""} {
		t.Run(fmt.Sprint(speech != ""), func(t *testing.T) {
			t.Parallel()
			var held atomic.Bool
			var f *servertest.Fixture
			f, _ = runFixture(t, func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				req, err := envtest.Request(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				if req.Name == patrol {
					return wire.CommandReplyJson{}, errors.New("synthetic ticket failure")
				}
				if req.Name != "functions/talk_as" || req.Invocation != nil || !req.WantsResult {
					t.Errorf("unexpected speech helper: %s (workflow: %t, result: %t)", req.Name, req.Invocation != nil, req.WantsResult)
					return wire.CommandReplyJson{}, errors.New("unexpected helper")
				}
				facts, err := envtest.Facts(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				record, err := observability.OpenRunStore(f.Workspace()).Read(facts.RunID)
				if err != nil || record == nil || record.Status != observability.Running {
					return wire.CommandReplyJson{}, fmt.Errorf("missing held record: %v", err)
				}
				held.Store(true)
				if speech == "" {
					return wire.CommandReplyJson{}, errors.New("synthetic talk_as failure")
				}
				return wire.CommandReplyJson{Result: jsontext.Value(must(json.Marshal(map[string]any{"content": speech})))}, nil
			})
			s, path := patrolFixture(t, f)
			calls := workStopHook(t, s)
			setRoutine(t, f, patrol, 1)
			url := readyFixtureTicket(t, s, path, "Needs attention")
			f.RunService(t)
			run := awaitRun(t, f, member)
			stopScheduler(t, f, false)
			if run.Status != observability.Failed || !held.Load() {
				t.Fatalf("status %s; helper observed: %t", run.Status, held.Load())
			}
			a := s.Service.Agent("testing", member, "Fixture", nil)
			defer a.Close()
			page := must(a.Read(t.Context(), branvil.TicketComments, url, nil, ""))
			var comment branvil.CommentView
			if len(page.Items) != 1 || json.Unmarshal(page.Items[0], &comment) != nil {
				t.Fatalf("failure comments %d", len(page.Items))
			}
			want := strings.TrimSpace(speech)
			if want == "" {
				want = base.T("en", "drivers.task_scheduler.task_error")
			}
			wantNotice(t, s, "testing", "stopped", wantStopComment(t, calls, comment.URL, want), url)
			if comment.Body != want {
				t.Fatalf("comment %q, want %q", comment.Body, want)
			}
		})
	}
}

func pullPatrolFixture(t *testing.T, f *servertest.Fixture, configure func(string)) *branviltest.World {
	t.Helper()
	w := branviltest.NewWorld(t, configure)
	attachPatrolWorld(t, f, w)
	return w
}

func repairPatrolFixture(t *testing.T, f *servertest.Fixture) (*branviltest.World, branviltest.J) {
	t.Helper()
	w := branviltest.NewWorld(t, nil)
	w.Member(w.Owner, member, "agent")
	repair := w.SeedRepair(member)
	attachPatrolWorld(t, f, w)
	return w, repair
}

func attachPatrolWorld(t *testing.T, f *servertest.Fixture, w *branviltest.World) {
	t.Helper()
	ws := f.Workspace()
	if err := w.Service.Store.Write(func(writer *store.Writer) error {
		workspaces, err := store.PrefixAll[branvil.Workspace](&writer.Reader, store.Workspaces, nil)
		if err != nil {
			return err
		}
		for _, entry := range workspaces {
			if entry.Name == branviltest.WS {
				entry.ExecutionRoot = &ws
				return writer.Put(store.Workspaces, store.Key{}.S(entry.ID), &entry)
			}
		}
		return errors.New("workspace not found")
	}); err != nil {
		t.Fatal(err)
	}
	f.API.AttachCodeHost(schedulerBranvil{w.Service})
	replaceFixtureFile(t, filepath.Join(ws, ".guildbotics/config/team/project.yml"),
		"language: en\nservices:\n  ticket_service: {name: branvil}\n  code_hosting_service: {name: branvil}\n")
}

func TestPatrolRecordsFailedSelectionWhenRunHistoryIsUnreadable(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("a failed selection started a command")
		return wire.CommandReplyJson{}, nil
	})
	patrolFixture(t, f)
	setRoutine(t, f, patrol, 1)
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/state/task-runs/broken/result.json"), "{")
	f.RunService(t)
	waitForScheduler(t, f, "report selection failure", func(state map[string]any) bool {
		return state["cycle_failure_count"] == float64(1)
	})
	list := f.Call(t, "GET", api.Prefix+"/diagnostics/traces?source=routine&command="+patrol, nil).JSON(t)
	traces := diagnosticRows(t, list["traces"])
	if len(traces) != 1 || diagnosticFields(t, traces[0])["status"] != "failed" {
		t.Fatalf("selection traces: %v", traces)
	}
	records := diagnosticTrace(t, f, diagnosticFields(t, traces[0])["trace_id"].(string))
	if len(records) == 0 || records[0]["type"] != "command.started" || records[len(records)-1]["type"] != "command.failed" {
		t.Fatalf("selection failure: %v", records)
	}
}

func TestSchedulerReviewLimit(t *testing.T) {
	for _, repair := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair=%t", repair), func(t *testing.T) {
			t.Parallel()
			testReviewLimit(t, repair)
		})
	}
}

func testReviewLimit(t *testing.T, repair bool) {
	starts := make(patrolStarts)
	var guests atomic.Int32
	f, _ := runFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		guests.Add(1)
		if repair {
			return starts.guest(ctx, entry)
		}
		return wire.CommandReplyJson{}, nil
	})
	var w *branviltest.World
	input := branvil.NewPull{Head: "fix", Title: "Review limit"}
	if repair {
		var ticket branviltest.J
		w, ticket = repairPatrolFixture(t, f)
		input.Tickets = []branvil.LinkInput{{URL: ticket.S("url")}}
	} else {
		w = pullPatrolFixture(t, f, nil)
	}
	calls := workStopHook(t, w.Server)
	ws := f.Workspace()
	setRoutine(t, f, patrol, 3)
	_, repo := w.Get(w.RepoPath(), w.Owner)
	revision := repo.(map[string]any)["revision"]
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": revision, "review_rounds": 1})
	sha := w.PushChange("fix", "README.md", "first")
	author := w.Service.Agent(branviltest.WS, "mira", "Mira", nil)
	defer author.Close()
	url := must(author.CreatePull(t.Context(), branviltest.Repo, input)).View.URL
	agent := w.Service.Agent(branviltest.WS, member, "Fixture Member", nil)
	defer agent.Close()
	_, err := agent.Review(t.Context(), url, branvil.NewReview{Verdict: "request_changes", Commit: sha, Body: "Please fix"})
	if err != nil {
		t.Fatal(err)
	}
	w.PushChange("fix", "README.md", "fixed")
	f.RunService(t)
	if repair {
		got := starts.next(t)
		if got.WorkKind != "pull_request_review" || got.WorkIdentity != url || must(agent.PullView(t.Context(), url)).Draft {
			t.Fatalf("expected a review of the new repair head, got %s %s", got.WorkKind, got.WorkIdentity)
		}
		stopScheduler(t, f, true)
		return
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := must(agent.PullView(t.Context(), url))
		page := must(agent.Read(t.Context(), branvil.PullRequestComments, url, nil, ""))
		if got.Draft && len(page.Items) > 0 {
			var comment branvil.CommentView
			if json.Unmarshal(page.Items[0], &comment) != nil || comment.Meta == nil {
				t.Fatal("no review limit notice")
			}
			status, ok := base.WorkflowStatusFromPayload(*comment.Meta)
			if !ok || status.Reason() != base.ReasonReviewLimit {
				t.Fatal("missing review limit reason")
			}
			wantNotice(t, w.Server, branviltest.WS, "stopped", wantStopComment(t, calls, comment.URL, comment.Body), url)
			stopScheduler(t, f, false)
			records := diagnosticTrace(t, f, status.Fields().RunID)
			if len(records) == 0 || records[0]["type"] != "review_limit.started" || records[len(records)-1]["type"] != "review_limit.finished" {
				t.Fatalf("review limit trace: %v", records)
			}
			if guests.Load() != 0 || len(must(observability.OpenRunStore(ws).Records())) != 0 {
				t.Fatal("a guest ran for the review limit")
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("review limit did not draft the pull")
}

func waitForScheduler(t *testing.T, f *servertest.Fixture, what string, ready func(map[string]any) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ready(serviceState(t, f)) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("scheduler did not %s: %v", what, serviceState(t, f))
}

func TestSchedulerOwnerTicketChangeWakesPatrolBeforeItsInterval(t *testing.T) {
	t.Parallel()
	seen := make(chan string, 2)
	f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if err := hostMember(ctx, e, "Fixed.", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
			return wire.CommandReplyJson{}, err
		}
		if err := hostMember(ctx, e, "Done.", "task", "complete", "--status", "done"); err != nil {
			return wire.CommandReplyJson{}, err
		}
		seen <- facts.WorkIdentity
		return wire.CommandReplyJson{}, nil
	})
	s, path := patrolFixture(t, f)
	setRoutine(t, f, patrol, 3)
	first := readyFixtureTicket(t, s, path, "First")
	f.RunService(t)
	waitForScheduler(t, f, "finish its initial patrol", func(status map[string]any) bool { return status["cycle_count"].(float64) >= 1 })
	second := readyFixtureTicket(t, s, path, "Second")
	pending := map[string]bool{first: true, second: true}
	deadline := time.After(10 * time.Second)
	for len(pending) > 0 {
		select {
		case got := <-seen:
			if !pending[got] {
				t.Fatalf("unexpected or repeated work target %s", got)
			}
			delete(pending, got)
		case <-deadline:
			t.Fatalf("patrol did not finish work for %v", pending)
		}
	}
	stopScheduler(t, f, false)
	if runs := must(observability.OpenRunStore(f.Workspace()).Records()); len(runs) != 2 {
		t.Fatal(runs)
	}
}

func TestSchedulerPatrolDefersWhileHubMemberRunsAreDisabled(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		runs.Add(1)
		return wire.CommandReplyJson{}, nil
	})
	s, path := patrolFixture(t, f)
	setRoutine(t, f, patrol, 1)
	readyFixtureTicket(t, s, path, "Waiting")
	if err := s.Service.App.SetRunnerMemberRuns("hub-runner", false); err != nil {
		t.Fatal(err)
	}
	f.RunService(t)
	waitForScheduler(t, f, "defer twice", func(status map[string]any) bool { return status["cycle_count"].(float64) >= 2 })
	view := stopScheduler(t, f, false)["scheduler"].(map[string]any)
	if view["cycle_failure_count"] != float64(0) || runs.Load() != 0 || len(must(observability.OpenRunStore(f.Workspace()).Records())) != 0 {
		t.Fatal(view)
	}
}

func TestSchedulerUnavailableEnvironmentLeavesTicketReadyUntilItReturns(t *testing.T) {
	t.Parallel()
	var ready atomic.Bool
	guest := readinessGuest{ready: &ready, run: func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if err := hostMember(ctx, e, "Fixed.", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, e, "Done.", "task", "complete", "--status", "done")
	}}
	f, _ := runFixtureGuest(t, guest)
	s, path := patrolFixture(t, f)
	setRoutine(t, f, patrol, 1)
	url := readyFixtureTicket(t, s, path, "Waiting")
	agent := s.Service.Agent("testing", member, "Fixture Member", nil)
	defer agent.Close()
	f.RunService(t)
	waitForScheduler(t, f, "defer the first cycle", func(status map[string]any) bool { return status["cycle_count"].(float64) >= 1 })
	view := serviceState(t, f)
	if view["cycle_failure_count"] != float64(0) || must(agent.TicketView(t.Context(), url)).Lane != "ready" ||
		len(must(observability.OpenRunStore(f.Workspace()).Records())) != 0 {
		t.Fatal(view)
	}
	ready.Store(true)
	run := awaitRun(t, f, member)
	if run.Result == nil || run.Result.SubjectURL != url {
		t.Fatal(run)
	}
	stopScheduler(t, f, false)
}

type readinessGuest struct {
	ready *atomic.Bool
	run   envtest.Guest
}

func (g readinessGuest) Machine() environment.Machine {
	if g.ready.Load() {
		return g.run.Machine()
	}
	return environment.Machine{Open: func(context.Context) (environment.ImageStore, error) {
		return nil, errors.New("fixture runtime unavailable")
	}}
}

func (g readinessGuest) Run(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
	return g.run.Run(ctx, e)
}

func TestInterruptingShutdownPreservesPatrolOutcome(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply wire.CommandReplyJson
		err   error
	}{
		{
			name: "guest interruption",
			reply: wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{
				Type: "InterruptedForStop", Message: "fixture turn interrupted",
			}},
		},
		{name: "runtime error", err: errors.New("fixture turn interrupted")},
		{name: "completed work", reply: wire.CommandReplyJson{TextOutput: "Fixed."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			completed := tc.reply.Failure == nil && tc.err == nil
			entered := make(chan struct{})
			f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				close(entered)
				select {
				case <-ctx.Done():
					return wire.CommandReplyJson{}, ctx.Err()
				case <-e.Stop.Interrupted:
					if completed {
						facts, err := envtest.Facts(e)
						if err != nil {
							return wire.CommandReplyJson{}, err
						}
						if err := hostMember(ctx, e, "Fixed.", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
							return wire.CommandReplyJson{}, err
						}
						return tc.reply, hostMember(ctx, e, "Done.", "task", "complete", "--status", "done")
					}
					return tc.reply, tc.err
				}
			})
			s, path := patrolFixture(t, f)
			setRoutine(t, f, patrol, 3)
			url := readyFixtureTicket(t, s, path, "Long work")
			f.RunService(t)
			select {
			case <-entered:
			case <-time.After(7 * time.Second):
				t.Fatal("patrol did not enter")
			}
			stopped := make(chan struct{})
			go func() {
				<-f.API.Shutdown.Stopped()
				f.API.StopService(false, f.API.Shutdown.Interrupting())
				close(stopped)
			}()
			reply := f.Call(t, "POST", api.Prefix+"/shutdown", map[string]any{"interrupt": true})
			if reply.Status != http.StatusAccepted {
				t.Fatalf("%d %s", reply.Status, reply.Body)
			}
			select {
			case <-stopped:
			case <-time.After(7 * time.Second):
				t.Fatal("interrupting stop did not settle")
			}
			record := awaitRun(t, f, member)
			trace := observability.NewRecorder(nil).Diagnostics(f.Workspace())
			if completed {
				if record.Status != observability.Succeeded || record.Attributes["interrupted_for"] != "" || record.Result == nil ||
					record.Result.Status != observability.Done || record.Result.SubjectURL != url {
					t.Errorf("shutdown lost the completed run: %v", record)
				}
				output := must(trace.Event(record.RunID, "command.output"))
				if payload, _ := output["payload"].(map[string]any); payload["output"] != tc.reply.TextOutput {
					t.Errorf("shutdown lost the command output: %v", output)
				}
				if must(trace.Event(record.RunID, "command.finished")) == nil || must(trace.Event(record.RunID, "command.deferred")) != nil {
					t.Error("shutdown did not record a successful command")
				}
				return
			}
			if record.Status != observability.Interrupted || record.Attributes["interrupted_for"] != "server_stop" ||
				!record.LeftWorkUndone() || len(record.ProviderEvidence) != 0 {
				t.Fatal(record)
			}
			agent := s.Service.Agent("testing", member, "Fixture Member", nil)
			defer agent.Close()
			if page := must(agent.Read(t.Context(), branvil.TicketComments, url, nil, "")); len(page.Items) != 0 {
				t.Fatal("interrupted work produced a failure notice")
			}
			if failed := must(trace.Event(record.RunID, "command.failed")); failed != nil {
				t.Errorf("interrupted command recorded a failure: %v", failed)
			}
			deferred := must(trace.Event(record.RunID, "command.deferred"))
			if payload, _ := deferred["payload"].(map[string]any); payload["error_type"] != "InterruptedForStopError" || payload["code"] != "interrupted_for_stop" {
				t.Errorf("interrupted command did not record the expected deferral: %v", deferred)
			}
			alerts := f.Call(t, "GET", api.Prefix+"/system-alerts", nil)
			if alerts.Status != http.StatusOK {
				t.Fatalf("%d %s", alerts.Status, alerts.Body)
			}
			for _, raw := range diagnosticRows(t, alerts.JSON(t)["alerts"]) {
				if alert := diagnosticFields(t, raw); alert["code"] == "command_failed" {
					t.Errorf("interrupted command opened a failure alert: %v", alert)
				}
			}
		})
	}
}

func TestPatrolRateLimitKeepsResetEvidenceWithoutFailingItsWorker(t *testing.T) {
	t.Parallel()
	const reset = "2099-01-01T00:00:00+00:00"
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		details := wire.CommandReplyJsonFailureCliAgentResult{
			"error_category": jsontext.Value(`"rate_limited"`),
			"error_details":  jsontext.Value(`{"retry_after_at":"` + reset + `","retry_after_text":"in a while"}`),
		}
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{
			Type: "CliAgentExecutionError", Message: "synthetic rate limit", CliAgentResult: &details,
		}}, nil
	})
	s, path := patrolFixture(t, f)
	setRoutine(t, f, patrol, 1)
	url := readyFixtureTicket(t, s, path, "Check the reset")
	f.RunService(t)
	record := awaitRun(t, f, member)
	view := stopScheduler(t, f, false)["scheduler"].(map[string]any)
	if view["cycle_failure_count"] != float64(0) || record.Status != observability.Succeeded || record.Result != nil {
		t.Fatalf("%v %v", view, record)
	}
	a := s.Service.Agent("testing", member, "Fixture", nil)
	defer a.Close()
	page := must(a.Read(t.Context(), branvil.TicketComments, url, nil, ""))
	var comment branvil.CommentView
	if len(page.Items) != 1 || json.Unmarshal(page.Items[0], &comment) != nil ||
		comment.Meta == nil || !strings.Contains(string(*comment.Meta), reset) || !strings.Contains(comment.Body, "Reset time:") {
		t.Fatal("rate limit did not preserve its reset in the ticket notice")
	}
	trace := observability.NewRecorder(nil).Diagnostics(f.Workspace())
	if fact, err := trace.Event(record.RunID, "workflow.rate_limited"); err != nil || fact == nil {
		t.Fatalf("rate limit trace: %v %v", fact, err)
	}
	if fact, err := trace.Event(record.RunID, "work_stop.notified"); err != nil || fact != nil {
		t.Fatalf("rate limit work stop: %v %v", fact, err)
	}
}

func TestPatrolStartsReviewAndFeedbackWhileTicketsAreAtLimit(t *testing.T) {
	t.Parallel()
	started := make(chan wire.CommandFactsJson)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var feedbackTicket, feedbackPull, reviewHead string
	f, _ := runFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, err := envtest.Request(entry)
		if err != nil || request.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		facts, err := envtest.Facts(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		// Once the limit is released, more runs can start without a reader.
		select {
		case started <- facts:
			select {
			case <-ctx.Done():
				return wire.CommandReplyJson{}, ctx.Err()
			case <-release:
			}
		case <-ctx.Done():
			return wire.CommandReplyJson{}, ctx.Err()
		case <-release:
		}
		if facts.WorkKind == "pull_request_review" || facts.WorkIdentity == feedbackTicket {
			status, answer, err := hostCall(ctx, entry, "member", map[string]any{"arguments": []string{"context", "--person", facts.PersonID}})
			if err != nil || status != 200 {
				return wire.CommandReplyJson{}, fmt.Errorf("member context: %d %v", status, err)
			}
			result, _ := answer["result"].(map[string]any)
			output, _ := result["stdout"].(string)
			expected := []string{"Reviewing a pull request"}
			if facts.WorkIdentity == feedbackTicket {
				expected = []string{"Handling review feedback", "Fixing the cause of a finding"}
			}
			for _, name := range expected {
				if !strings.Contains(output, "#### "+name+"\n") {
					return wire.CommandReplyJson{}, fmt.Errorf("missing %q in context: %v", name, result["stderr"])
				}
			}
		}
		switch {
		case facts.WorkKind == "pull_request_review":
			err = hostMember(ctx, entry, "Reviewed.", "pr", "review", "--url", facts.WorkIdentity, "--event", "approve", "--head", reviewHead)
		case facts.WorkIdentity == feedbackTicket:
			err = hostMember(ctx, entry, "Clarified.", "pr", "comment", "--url", feedbackPull)
		default:
			err = hostMember(ctx, entry, "Checked.", "ticket", "comment", "--url", facts.WorkIdentity)
		}
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, entry, "Done.", "task", "complete", "--status", "done")
	})
	t.Cleanup(unblock)
	w := pullPatrolFixture(t, f, nil)
	path := w.RepoPath() + "/tickets"
	feedbackTicket = w.Want(201, "POST", path, w.Owner,
		map[string]any{"title": "Feedback work", "assignee": member, "lane": "in_progress"}).S("url")
	longTicket := readyFixtureTicket(t, w.Server, path, "Long work")
	author := w.Service.Agent(branviltest.WS, member, "Fixture Member", nil)
	reviewer := w.Service.Agent(branviltest.WS, "mira", "Mira", nil)
	defer author.Close()
	defer reviewer.Close()
	w.PushChange("authored", "README.md", "member's changes")
	feedbackPull = must(author.CreatePull(t.Context(), branviltest.Repo,
		branvil.NewPull{Head: "authored", Title: "Authored PR", Tickets: []branvil.LinkInput{{URL: feedbackTicket, Closes: true}}})).View.URL
	setRoutine(t, f, patrol, 3)
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "scheduled: false\nevent_queue: false\nmax_in_progress_tickets: 2\nroutine_interval_minutes: 60\n")
	f.RunService(t)
	next := func() wire.CommandFactsJson {
		t.Helper()
		select {
		case facts := <-started:
			return facts
		case <-time.After(15 * time.Second):
			t.Fatal("next work did not start")
			return wire.CommandFactsJson{}
		}
	}
	if facts := next(); facts.WorkIdentity != longTicket {
		t.Fatalf("long ticket never started: %+v", facts)
	}

	newTicket := readyFixtureTicket(t, w.Server, path, "Must remain ready")
	w.Want(200, "PUT", "/members/mira/reviewers/"+member, w.Owner, map[string]any{})
	reviewHead = w.PushChange("needs-review", "other.txt", "independent changes")
	reviewPull := must(reviewer.CreatePull(t.Context(), branviltest.Repo,
		branvil.NewPull{Head: "needs-review", Title: "Awaiting review"})).View.URL
	must(reviewer.CommentPull(t.Context(), feedbackPull, "Please clarify this change.", nil))
	wants := map[string]string{reviewPull: "pull_request_review", feedbackTicket: "ticket"}
	for range 2 {
		facts := next()
		if wants[facts.WorkIdentity] != facts.WorkKind || facts.WorkKind == "" {
			t.Fatalf("unexpected work while the ticket limit is full: %+v", facts)
		}
		delete(wants, facts.WorkIdentity)
	}
	current := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)["active_works"].([]any)
	if len(current) != 3 {
		t.Fatalf("expected three runs of the same member: %v", current)
	}
	if got := must(author.TicketView(t.Context(), newTicket)); got.Lane != "ready" {
		t.Fatalf("the ready ticket was started: %+v", got)
	}
	unblock()
	for _, run := range current {
		if record := finished(t, f, run.(map[string]any)["id"].(string)); record.Status != observability.Succeeded {
			t.Errorf("patrol run failed: %+v", record)
		}
	}
	stopScheduler(t, f, false)
}

func TestFailedRepairDoesNotCountTowardSchedulerErrorLimit(t *testing.T) {
	t.Parallel()
	var repair string
	f, _ := runFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		request, err := envtest.Request(entry)
		if err != nil || request.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		facts, err := envtest.Facts(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if facts.WorkIdentity == repair {
			return wire.CommandReplyJson{}, errors.New("fixture repair did not pass")
		}
		if err := hostMember(ctx, entry, "Checked the ticket.", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, entry, "Done.", "task", "complete", "--status", "done")
	})
	w, ticket := repairPatrolFixture(t, f)
	path := w.RepoPath() + "/tickets"
	repair = w.Want(200, "PUT", path+"/"+ticket.S("key")+"/board", w.Owner, map[string]any{"lane": "ready"}).S("url")
	ordinary := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Independent ticket", "assignee": member, "lane": "in_progress"}).S("url")
	setRoutine(t, f, patrol, 1)
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"),
		"scheduled: false\nevent_queue: false\nmax_consecutive_errors: 1\nmax_in_progress_tickets: 1\n")
	for attempt := 1; attempt <= 2; attempt++ {
		// A new patrol retries the failed repair without another owner comment.
		f.RunService(t)
		waitForScheduler(t, f, "run the repair and finish the independent ticket", func(state map[string]any) bool {
			if state["cycle_failure_count"] != float64(0) {
				t.Fatalf("the repair was counted against the worker: %v", state)
			}
			var failures, completed int
			for _, record := range must(observability.OpenRunStore(f.Workspace()).MemberRecords(member)) {
				switch record.WorkIdentity["ticket_url"] {
				case repair:
					if record.Status == observability.Failed {
						failures++
					}
				case ordinary:
					if record.Status == observability.Succeeded {
						completed++
					}
				}
			}
			return failures == attempt && completed == 1
		})
		if view := stopScheduler(t, f, false)["scheduler"].(map[string]any); view["cycle_failure_count"] != float64(0) {
			t.Fatalf("the repair was counted against the worker: %v", view)
		}
	}
}

func TestOwnerStopsAndResumesPatrol(t *testing.T) {
	t.Parallel()
	started := make(chan wire.CommandFactsJson, 4)
	f, _ := runFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		req, err := envtest.Request(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if len(req.Invocation.Payload["chat_instructions"]) != 0 {
			t.Error("desktop control reached the guest as chat input")
		}
		// Stand in for an AI CLI that never reads turn instructions.
		cli := exec.CommandContext(ctx, "sleep", "60")
		if err := cli.Start(); err != nil {
			return wire.CommandReplyJson{}, err
		}
		started <- facts
		err = cli.Wait()
		return wire.CommandReplyJson{}, err
	})
	host, path := patrolFixture(t, f)
	ticket := readyFixtureTicket(t, host, path, "Stop this work")
	otherPatrolTickets(t, f, host, path)
	f.RunService(t)
	next := func() wire.CommandFactsJson {
		select {
		case facts := <-started:
			return facts
		case <-time.After(10 * time.Second):
			t.Fatal("no patrol run")
			return wire.CommandFactsJson{}
		}
	}
	var first wire.CommandFactsJson
	var others []string
	for range 3 {
		facts := next()
		if facts.WorkIdentity == ticket {
			first = facts
		} else {
			others = append(others, facts.RunID)
		}
	}
	endpoint := api.Prefix + "/members/runs/" + first.RunID
	if r := f.Call(t, "POST", endpoint+"/stop", nil); r.Status != 200 {
		t.Fatalf("stop: %d %s", r.Status, r.Body)
	}
	if record := finished(t, f, first.RunID); record.Status != observability.Cancelled || record.Attributes["cancelled_by"] != "owner" {
		t.Fatal(record.Status, record.Attributes)
	}
	status := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)
	assertOtherRuns(t, f, others)
	paused := status["paused_works"].([]any)
	if len(paused) != 1 || paused[0].(map[string]any)["id"] != first.RunID {
		t.Fatal(status)
	}
	// A manual patrol sees the other busy ticket, skipping the paused one.
	r := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
	details, _ := r.JSON(t)["context"].(map[string]any)
	if r.Status != 409 || (details["run_id"] != others[0] && details["run_id"] != others[1]) {
		t.Fatalf("paused patrol: %d %s", r.Status, r.Body)
	}
	if r := f.Call(t, "POST", endpoint+"/resume", nil); r.Status != 200 {
		t.Fatalf("resume: %d %s", r.Status, r.Body)
	}
	if resumed := next(); resumed.WorkIdentity != ticket || resumed.RunID == first.RunID {
		t.Fatal(resumed.WorkIdentity)
	}
	stopScheduler(t, f, true)
}

func addRowan(t *testing.T, f *servertest.Fixture, s *branviltest.Server) {
	t.Helper()
	root := filepath.Join(f.Workspace(), ".guildbotics", "config", "team", "members", "rowan")
	identity := filepath.Join(f.Root, "identity", ".guildbotics", "config", "team", "members", "rowan")
	replaceFixtureFile(t, filepath.Join(root, "member.yml"), "is_active: true\nroutine_commands: [workflows/ticket_driven_workflow]\n")
	replaceFixtureFile(t, filepath.Join(identity, "identity.yml"), "person_id: rowan\nname: Rowan\nperson_type: agent\n")
	s.Member(branviltest.OwnerToken, "rowan", "agent")

}

func otherPatrolTickets(t *testing.T, f *servertest.Fixture, s *branviltest.Server, path string) {
	t.Helper()
	setRoutine(t, f, patrol, 3)
	addRowan(t, f, s)
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "scheduled: false\nevent_queue: false\nmax_in_progress_tickets: 3\n")
	readyFixtureTicket(t, s, path, "Same member")
	s.Want(201, "POST", path, branviltest.OwnerToken, map[string]any{"title": "Other member", "lane": "ready", "assignee": "rowan"})
}

func assertOtherRuns(t *testing.T, f *servertest.Fixture, ids []string) {
	t.Helper()
	store := observability.OpenRunStore(f.Workspace())
	people := map[string]bool{}
	for _, id := range ids {
		record := must(store.Read(id))
		if record.Status != observability.Running {
			t.Fatalf("other work ended: %s", record.Status)
		}
		people[record.MemberID] = true
	}
	if !people[member] || !people["rowan"] {
		t.Fatalf("other runs: %v", people)
	}
}

func TestManualPatrolExplainsFailure(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, nil)
	run := func(want string) {
		t.Helper()
		r := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
		if r.Status != 400 || !strings.Contains(r.JSON(t)["message"].(string), want) {
			t.Errorf("%d %s", r.Status, r.Body)
		}
	}
	run("This service does not support the operation.")
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/config/team/project.yml"), "[")
	run("project.yml")
}

func TestCapacityComment(t *testing.T) {
	t.Parallel()
	f, s, path := memberRunFixture(t, nil)
	settings := s.Service.App.CISettings()
	limits := settings.Limits()
	limits.MemoryReservePercent = 100
	if err := settings.SetLimits("", limits); err != nil {
		t.Fatal(err)
	}
	ticket := readyFixtureTicket(t, s, path, "Capacity")
	setRoutine(t, f, patrol, 3)
	if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != 200 {
		t.Fatal(start.Status)
	}
	id := firstRun(t, f)
	finished(t, f, id)
	stopScheduler(t, f, true)
	comments := s.OK(path+ticket[strings.LastIndex(ticket, "/"):]+"/comments", branviltest.OwnerToken).Items("items")
	if len(comments) != 1 || !strings.Contains(comments[0].S("body"), "memory limit") {
		t.Fatalf("comments %v", comments)
	}
}

func TestPatrolResumesAfterDependenciesClose(t *testing.T) {
	for _, human := range []bool{false, true} {
		t.Run(fmt.Sprintf("human=%t", human), func(t *testing.T) {
			t.Parallel()
			var reasons []string
			var pull string
			var closed []string
			f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				req, err := envtest.Request(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				var task branvil.Task
				if err := json.Unmarshal(req.Invocation.Payload["task"], &task); err != nil {
					return wire.CommandReplyJson{}, err
				}
				reasons = append(reasons, task.TriggerReason)
				closed = task.ClosedDependencies
				args := []string{"task", "complete", "--status", "blocked"}
				if human {
					args = []string{"task", "complete", "--status", "asking", "--waiting-for", "owner"}
				}
				if task.TriggerReason == "pull_request_feedback" {
					if _, _, err := hostCall(ctx, e, "member", map[string]any{"arguments": []string{"context", "--person", member}}); err != nil {
						return wire.CommandReplyJson{}, err
					}
					err = hostMember(ctx, e, "Waiting on prerequisites.", "pr", "comment", "--url", pull)
				} else {
					err = hostMember(ctx, e, "Waiting.", "ticket", "comment", "--url", req.Invocation.Work.Identity)
				}
				if err == nil {
					err = hostMember(ctx, e, "Waiting.", args...)
				}
				if err != nil {
					t.Error(err)
				}
				return wire.CommandReplyJson{}, err
			})
			addOwner(t, f)
			w := pullPatrolFixture(t, f, nil)
			author := w.Service.Agent(branviltest.WS, member, "Fixture Member", nil)
			defer author.Close()
			path := w.RepoPath() + "/tickets"
			item := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Waiting", "lane": "in_progress", "assignee": member})
			first, last := w.Ticket("First"), w.Ticket("Last")
			w.Want(200, "PATCH", path+"/"+item.S("key"), w.Owner, map[string]any{"add_blocked_by": []string{first.S("url"), last.S("url")}})
			w.PushChange("topic", "change", "update")
			pull = must(author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: "topic", Title: "Work", Tickets: []branvil.LinkInput{{URL: item.S("url")}}})).View.URL
			w.Want(201, "POST", w.PullPath(1)+"/comments", w.Owner, map[string]any{"body": "Check this."})
			poll := func(want string) {
				t.Helper()
				before := len(reasons)
				r := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
				started := r.JSON(t)["trace_id"] != ""
				if r.Status != 200 || started != (want != "") || started && (len(reasons) != before+1 || reasons[before] != want) {
					t.Fatalf("wanted %q, reasons %v, response %d %s", want, reasons, r.Status, r.Body)
				}
			}
			poll("pull_request_feedback")
			must(author.UpdateTicket(t.Context(), first.S("url"), branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{State: new("closed")}}))
			poll("")
			must(author.UpdateTicket(t.Context(), last.S("url"), branvil.AgentTicketUpdate{Patch: branvil.TicketPatch{State: new("closed"), StateReason: base.Maybe[string]{Set: true, Value: new("not_planned")}}}))
			if human {
				poll("")
				w.Want(201, "POST", path+"/"+item.S("key")+"/comments", w.Owner, map[string]any{"body": "Go ahead."})
				poll("issue_comment")
			} else {
				poll("dependencies_closed")
				if len(closed) != 2 || closed[0] != first.S("url") || closed[1] != last.S("url") {
					t.Fatal(closed)
				}
			}
			poll("")
		})
	}
}

func TestRepairCompletesAfterItsPullMergesUnlessMainFailsAgain(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		before, merged, comment, red, closes bool
		reasons                              []string
	}{
		{name: "merged during the resumed run", merged: true, reasons: []string{"working_lane", "pull_request_checks"}},
		{name: "merged before the next run", before: true, merged: true, comment: true, reasons: []string{"working_lane", "issue_comment"}},
		{name: "closed during the resumed run", reasons: []string{"working_lane", "pull_request_checks"}},
		{name: "main failed again after the merge", before: true, merged: true, red: true, reasons: []string{"working_lane", "issue_comment"}},
		{name: "ticket closed during the run after main failed again", before: true, merged: true, red: true, closes: true, reasons: []string{"working_lane", "issue_comment"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reasons []string
			var ticket string
			var end func()
			var completion error
			w := branviltest.NewWorld(t, nil)
			f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				req, err := envtest.Request(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				var task branvil.Task
				if err := json.Unmarshal(req.Invocation.Payload["task"], &task); err != nil {
					return wire.CommandReplyJson{}, err
				}
				reasons = append(reasons, task.TriggerReason)
				if err := hostMember(ctx, e, "Progress.", "ticket", "comment", "--url", ticket); err != nil {
					return wire.CommandReplyJson{}, err
				}
				if len(reasons) == 1 {
					return wire.CommandReplyJson{}, hostMember(ctx, e, "Waiting.", "checks", "await")
				}
				if !tc.before {
					end()
				}
				if tc.closes {
					w.Want(200, "PATCH", w.RepoPath()+"/tickets/1", w.Owner, map[string]any{"state": "closed"})
				}
				completion = hostMember(ctx, e, "Repaired.", "task", "complete", "--status", "done")
				return wire.CommandReplyJson{}, completion
			})
			w.Member(w.Owner, member, "agent")
			runner := branviltest.NewRunner(w, "repair-fixture")
			spare := branviltest.NewRunner(w, "spare-fixture")
			w.Land("setup", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("unit")}}, runner)
			runner.Drain("success")
			ticket = w.SeedRepair(member).S("url")
			runner.URL, spare.URL = w.URL, w.URL
			attachPatrolWorld(t, f, w)
			author := w.Service.Agent(branviltest.WS, member, "Fixture Member", nil)
			defer author.Close()
			must(author.MoveTicket(t.Context(), ticket, "in_progress"))
			w.PushChange("fix", "fix.txt", "fix")
			pull := must(author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: "fix", Title: "Fix", Tickets: []branvil.LinkInput{{URL: ticket}}})).View
			end = func() {
				path := w.PullPath(pull.Number)
				if tc.merged {
					// The ticket stays open until the squash commit is verified.
					w.Want(200, "POST", path+"/merge", w.Owner, map[string]any{"expected_head": pull.HeadSHA, "expected_base": pull.BaseSHA, "method": "squash"})
				} else {
					w.Want(200, "POST", path+"/close", w.Owner, nil)
				}
			}
			poll := func() {
				t.Helper()
				f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
			}
			poll()
			runner.Drain("success")
			if tc.before {
				end()
			}
			if tc.comment {
				w.Want(201, "POST", w.RepoPath()+"/tickets/1/comments", w.Owner, map[string]any{"body": "Thank you."})
			}
			if tc.red {
				branviltest.Eventually(t, "the failure report", func() bool {
					// Retries of a failed job go to another runner.
					runner.Drain("failure")
					spare.Drain("failure")
					page := must(author.Read(t.Context(), branvil.TicketComments, ticket, nil, ""))
					return slices.ContainsFunc(page.Items, func(raw jsontext.Value) bool { return strings.Contains(string(raw), "failed again") })
				})
			}
			poll()
			if !slices.Equal(reasons, tc.reasons) {
				t.Fatalf("runs %v", reasons)
			}
			if done := tc.merged && (!tc.red || tc.closes); done && completion != nil || !done && (completion == nil || !strings.Contains(completion.Error(), base.T("en", "capabilities.task_runs.repair_required"))) {
				t.Fatalf("completion: %v", completion)
			}
		})
	}
}

func TestPatrolNotifiesOnlyForDependenciesOutsidePatrol(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual=%t", manual), func(t *testing.T) {
			t.Parallel()
			var target string
			started := make(chan string, 1)
			f, _ := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				facts, err := envtest.Facts(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				if facts.WorkKind == "pull_request" {
					if _, _, err := hostCall(ctx, e, "member", map[string]any{"arguments": []string{"context", "--person", member}}); err != nil {
						return wire.CommandReplyJson{}, err
					}
					err = hostMember(ctx, e, "Waiting on prerequisites.", "pr", "comment", "--url", facts.WorkIdentity)
				} else {
					err = hostMember(ctx, e, "Waiting on prerequisites.", "ticket", "comment", "--url", facts.WorkIdentity)
				}
				if err == nil {
					status := "done"
					if facts.WorkIdentity == target {
						status = "blocked"
						started <- facts.RunID
					}
					err = hostMember(ctx, e, "Waiting.", "task", "complete", "--status", status)
				}
				return wire.CommandReplyJson{}, err
			})
			w := pullPatrolFixture(t, f, nil)
			s, path := w.Server, w.RepoPath()+"/tickets"
			calls := workStopHook(t, s)
			setRoutine(t, f, patrol, 3)
			item := s.Want(201, "POST", path, branviltest.OwnerToken, map[string]any{"title": "Waiting", "assignee": member, "lane": "in_progress"})
			target = item.S("url")
			var outside []branviltest.J
			var deps []string
			if manual {
				for _, fields := range []map[string]any{
					{"title": "Interactive", "interactive": true, "lane": "ready", "assignee": member},
					{"title": "Unassigned", "lane": "ready"},
				} {
					d := s.Want(201, "POST", path, branviltest.OwnerToken, fields)
					outside = append(outside, d)
					deps = append(deps, d.S("url"))
				}
			}
			next := s.Want(201, "POST", path, branviltest.OwnerToken, map[string]any{"title": "Automatic", "lane": "ready", "assignee": member, "blocked_by": deps})
			s.Want(200, "PATCH", path+"/"+item.S("key"), branviltest.OwnerToken, map[string]any{"add_blocked_by": []string{next.S("url")}})
			if manual {
				other := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Other work", "lane": "in_progress", "assignee": member})
				author := w.Service.Agent(branviltest.WS, member, "Fixture Member", nil)
				defer author.Close()
				w.PushChange("both", "change", "update")
				target = must(author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: "both", Title: "Both tickets", Tickets: []branvil.LinkInput{{URL: item.S("url")}, {URL: other.S("url")}}})).View.URL
				w.Want(201, "POST", w.PullPath(1)+"/comments", w.Owner, map[string]any{"body": "Check this."})
			}
			f.RunService(t)
			var id string
			select {
			case id = <-started:
			case <-time.After(8 * time.Second):
				t.Fatal("no run")
			}
			run := finished(t, f, id)
			stopScheduler(t, f, false)
			if run.Result == nil || run.Result.SubjectID != target || run.Result.Status != observability.Blocked {
				t.Fatal(run)
			}
			if manual {
				text := wantStopComment(t, calls, target, "Waiting on prerequisites.")
				for _, d := range outside {
					if !strings.Contains(text, "#"+d.S("key")+" "+d.S("title")) || !strings.Contains(text, d.S("url")) || strings.Contains(text, next.S("url")) {
						t.Fatal(text)
					}
				}
			} else {
				event, err := observability.NewRecorder(nil).Diagnostics(f.Workspace()).Event(run.RunID, "work_stop.suppressed")
				if err != nil || event == nil || len(calls) != 0 {
					t.Fatalf("suppression %v %v, notifications %d", event, err, len(calls))
				}
			}
		})
	}
}
