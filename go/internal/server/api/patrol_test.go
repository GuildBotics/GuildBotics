package api_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/wire"
)

// Keep the selected work active until the service stops.
type patrolStarts chan wire.CommandFactsJson

func (starts patrolStarts) guest(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
	facts, err := envtest.Facts(entry)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	select {
	case starts <- facts:
		<-ctx.Done()
	case <-ctx.Done():
	}
	return wire.CommandReplyJson{}, ctx.Err()
}

func (starts patrolStarts) next(t *testing.T) wire.CommandFactsJson {
	t.Helper()
	select {
	case facts := <-starts:
		return facts
	case <-time.After(10 * time.Second):
		t.Fatal("no patrol run")
		return wire.CommandFactsJson{}
	}
}

func TestPatrolStartsTransitiveDependencyAtTicketLimit(t *testing.T) {
	t.Parallel()
	starts := make(patrolStarts)
	f, _ := runFixture(t, starts.guest)
	s, path := patrolFixture(t, f)
	const owner = branviltest.OwnerToken
	s.Member(owner, "rowan", "agent")
	setRoutine(t, f, patrol, 3)
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "scheduled: false\nevent_queue: false\nmax_in_progress_tickets: 1\n")
	s.Want(201, "POST", path, owner, map[string]any{"title": "Fills the quota", "lane": "in_progress", "assignee": "rowan"})
	needed := readyFixtureTicket(t, s, path, "Needed")
	unrelated := readyFixtureTicket(t, s, path, "Unrelated")
	middle := s.Want(201, "POST", path, owner, map[string]any{"title": "Intermediate", "lane": "new", "blocked_by": []string{needed}})
	root := s.Want(201, "POST", path, owner, map[string]any{"title": "Interactive", "lane": "in_progress", "interactive": true, "assignee": "rowan"})
	s.Want(200, "PATCH", path+"/"+root.S("key"), owner, map[string]any{"add_blocked_by": []string{middle.S("url")}})
	f.RunService(t)
	if got := starts.next(t); got.WorkIdentity != needed {
		t.Fatalf("started %s, wanted %s", got.WorkIdentity, needed)
	}
	if load := f.Call(t, "GET", api.Prefix+"/service/ticket-load", nil).JSON(t); load["count"] != float64(2) || load["limit"] != float64(1) {
		t.Fatal(load)
	}
	stopScheduler(t, f, true)
	a := s.Service.Agent("testing", member, "Fixture", nil)
	defer a.Close()
	if must(a.TicketView(t.Context(), needed)).Lane != "in_progress" || must(a.TicketView(t.Context(), unrelated)).Lane != "ready" {
		t.Fatal("only the transitive dependency should have moved")
	}
}

func TestPatrolSkipsBusyPullWithTwoAssignedTickets(t *testing.T) {
	t.Parallel()
	starts := make(patrolStarts)
	f, clock, tick := scheduledFixture(t, starts.guest, "routine: false\n", "task_schedules: [{command: "+patrol+", schedules: ['* * * * *']}]\n")
	w := pullPatrolFixture(t, f, nil)
	path := w.RepoPath() + "/tickets"
	var links []branvil.LinkInput
	for _, title := range []string{"First", "Second"} {
		ticket := w.Want(201, "POST", path, w.Owner, map[string]any{"title": title, "assignee": member, "lane": "new"})
		links = append(links, branvil.LinkInput{URL: ticket.S("url")})
	}
	author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
	defer author.Close()
	pull, _ := requestFeedback(t, w, author, "both", links...)
	f.RunService(t)
	tick()
	clock.Advance(time.Minute)
	tick()
	if got := starts.next(t); got.WorkKind != "pull_request" || got.WorkIdentity != pull.URL {
		t.Fatalf("started %s %s, wanted pull %s", got.WorkKind, got.WorkIdentity, pull.URL)
	}
	next := readyFixtureTicket(t, w.Server, path, "Independent")
	clock.Advance(time.Minute)
	tick()
	if got := starts.next(t); got.WorkIdentity != next {
		t.Fatalf("started %s, wanted %s", got.WorkIdentity, next)
	}
	stopScheduler(t, f, true)
}

func TestPatrolResumesTicketAfterItsPullMergesWithoutAReport(t *testing.T) {
	for _, name := range []string{"before the checks run", "during an interrupted checks run", "during interrupted work on a pull with two tickets"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			type turn struct {
				wire.CommandFactsJson
				entry environment.Entry
				end   chan error
			}
			starts := make(chan turn)
			f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				facts, err := envtest.Facts(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				current := turn{facts, e, make(chan error)}
				select {
				case starts <- current:
				case <-ctx.Done():
					return wire.CommandReplyJson{}, ctx.Err()
				}
				select {
				case err = <-current.end:
				case <-ctx.Done():
					err = ctx.Err()
				}
				return wire.CommandReplyJson{}, err
			}, "routine: false\n", "task_schedules: [{command: "+patrol+", schedules: ['* * * * *']}]\n")
			w := pullPatrolFixture(t, f, nil)
			path := w.RepoPath() + "/tickets"
			checks := branviltest.NewRunner(w, "checks")
			w.Land("pipeline", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("check")}}, checks)
			ticket := readyFixtureTicket(t, w.Server, path, "Several parts")
			links := []branvil.LinkInput{{URL: ticket}}
			twoTickets := name == "during interrupted work on a pull with two tickets"
			if twoTickets {
				other := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Other", "assignee": member, "lane": "new"})
				links = append(links, branvil.LinkInput{URL: other.S("url")})
			}
			// Runs must not predate the assignment.
			clock.Advance(time.Until(clock.Now()).Abs() + time.Hour)
			f.RunService(t)
			next := func(want string) turn {
				t.Helper()
				var got turn
				until(t, "the patrol starts a run", func() bool {
					clock.Advance(time.Minute)
					tick()
					select {
					case got = <-starts:
						return true
					default:
						return false
					}
				})
				if got.WorkIdentity != want {
					t.Fatalf("started %s, wanted %s", got.WorkIdentity, want)
				}
				return got
			}
			say := func(run turn, body string, args ...string) {
				t.Helper()
				if err := hostMember(t.Context(), run.entry, body, args...); err != nil {
					t.Fatal(err)
				}
			}

			first := next(ticket)
			author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
			defer author.Close()
			w.PushChange("part", "part.txt", "part")
			pull := must(author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: "part", Title: "Part", Tickets: links})).View
			if twoTickets {
				checks.Drain("success")
				say(first, "One part is ready.", "ticket", "comment", "--url", ticket)
				say(first, "One part is ready.", "task", "complete", "--status", "done", "--work-remains")
				w.Want(201, "POST", w.PullPath(pull.Number)+"/comments", w.Rowan, map[string]any{"body": "Please revise."})
			} else {
				say(first, "Waiting for checks.", "checks", "await")
				checks.Drain("success")
			}
			first.end <- nil
			finished(t, f, first.RunID)
			merge := func() {
				t.Helper()
				w.Want(200, "POST", w.PullPath(pull.Number)+"/merge", w.Owner,
					map[string]any{"expected_head": pull.HeadSHA, "expected_base": pull.BaseSHA})
			}
			if name == "before the checks run" {
				merge()
			} else {
				working := ticket
				if twoTickets {
					working = pull.URL
				}
				run := next(working)
				if twoTickets {
					must(author.CommentPull(t.Context(), pull.URL, "Revised.", nil))
				}
				merge()
				// The working ticket would come first if the run did not hold it.
				next(readyFixtureTicket(t, w.Server, path, "Independent"))
				run.end <- &commands.PlacementFailure{Code: commands.RunnerInterrupted, ErrorType: "InterruptedError",
					Say: commands.Said("cli.server.member_runner_interrupted"), Deferred: true}
				if record := finished(t, f, run.RunID); record.Status != observability.Interrupted {
					t.Fatalf("run ended %s", record.Status)
				}
			}
			next(ticket)
			stopScheduler(t, f, true)
		})
	}
}

func TestPatrolDuringCLIRateLimit(t *testing.T) {
	t.Parallel()
	starts := make(patrolStarts)
	f, clock, tick := scheduledFixture(t, starts.guest, "routine: false\n", "task_schedules: [{command: "+patrol+", schedules: ['* * * * *']}]\n")
	w, repair := repairPatrolFixture(t, f)
	path := w.RepoPath() + "/tickets"
	at := clock.Now().Format(time.RFC3339)
	seedCLILimits(t, f, at, map[string]cliLimit{"prior": {tool: "codex", at: at, reset: clock.Now().Add(time.Hour).Format(time.RFC3339)}})
	wait := readyFixtureTicket(t, w.Server, path, "Must wait")
	// Give the waiting ticket a slot to itself before adding higher-priority work.
	f.RunService(t)
	tick()
	clock.Advance(time.Minute)
	tick()
	tick()
	w.Want(200, "PUT", path+"/"+repair.S("key")+"/board", w.Owner, map[string]any{"lane": "ready"})
	current := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Continue", "assignee": member, "lane": "in_progress"})
	author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
	defer author.Close()
	pull, _ := requestFeedback(t, w, author, "ordinary")
	for _, want := range []string{repair.S("url"), pull.URL, current.S("url")} {
		clock.Advance(time.Minute)
		tick()
		if got := starts.next(t); got.WorkIdentity != want {
			t.Fatalf("during limit started %s, wanted %s", got.WorkIdentity, want)
		}
	}
	stopScheduler(t, f, true)
	if must(author.TicketView(t.Context(), wait)).Lane != "ready" || must(author.TicketView(t.Context(), repair.S("url"))).Lane != "in_progress" {
		t.Fatal("only the repair should have moved")
	}
}

func requestFeedback(t *testing.T, w *branviltest.World, author *branvil.Agent, head string, links ...branvil.LinkInput) (*branvil.PullView, time.Time) {
	t.Helper()
	w.PushChange(head, head+".txt", head)
	pull := must(author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: head, Title: head, Tickets: links})).View
	comment := w.Want(201, "POST", w.PullPath(pull.Number)+"/comments", w.Rowan, map[string]any{"body": "Please revise."})
	return pull, must(time.Parse(time.RFC3339Nano, comment.S("created_at")))
}

func TestScheduledPatrolRetriesRepairFeedbackAfterOtherWork(t *testing.T) {
	t.Parallel()
	starts := make(patrolStarts)
	var repair string
	var failed atomic.Bool
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		facts, err := envtest.Facts(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if facts.WorkIdentity == repair && !failed.Swap(true) {
			select {
			case starts <- facts:
			case <-ctx.Done():
				return wire.CommandReplyJson{}, ctx.Err()
			}
			return wire.CommandReplyJson{}, errors.New("repair failed")
		}
		return starts.guest(ctx, e)
	}, "routine: false\n", "task_schedules: [{command: "+patrol+", schedules: ['1,2 * * * *']}]\n")
	w, ticket := repairPatrolFixture(t, f)
	repair = ticket.S("url")
	author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
	defer author.Close()
	ordinary, _ := requestFeedback(t, w, author, "ordinary")
	fix, at := requestFeedback(t, w, author, "fix", branvil.LinkInput{URL: repair})
	// A comment before the failure must not count as new feedback.
	// Only two occurrences are due. A third start requires a retry.
	start := time.Date(at.Year()+1, time.January, 2, 10, 0, 0, 0, time.Local)
	clock.Advance(start.Sub(clock.Now()))
	f.RunService(t)
	tick()
	for i, want := range []string{repair, ordinary.URL, repair} {
		clock.Advance(time.Minute)
		tick()
		got := starts.next(t)
		if got.WorkIdentity != want {
			t.Fatalf("step %d started %s, want %s", i, got.WorkIdentity, want)
		}
		if i == 0 {
			record := finished(t, f, got.RunID)
			if record.Status != observability.Failed || record.WorkIdentity["pull_request_url"] != fix.URL {
				t.Fatal(record)
			}
		}
	}
	stopScheduler(t, f, true)
}

func TestOnlyOwnerResumeRestartsPausedTicket(t *testing.T) {
	for _, name := range []string{"repair", "linked feedback"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			starts := make(patrolStarts)
			f, clock, tick := scheduledFixture(t, starts.guest, "scheduled: false\n", "routine_commands: ["+patrol+"]\n")
			var w *branviltest.World
			var ticket branviltest.J
			if name == "repair" {
				w, ticket = repairPatrolFixture(t, f)
			} else {
				w = pullPatrolFixture(t, f, nil)
				ticket = w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": "Paused", "assignee": member})
			}
			path := w.RepoPath() + "/tickets/" + ticket.S("key")
			url := w.Want(200, "PUT", path+"/board", w.Owner, map[string]any{"lane": "ready"}).S("url")
			f.RunService(t)
			first := starts.next(t)
			controlRun(t, f, first.RunID, "stop")
			id := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)["workspace_id"].(string)
			res := instructWork(t, f, id, "--issue-url", url, "Continue")
			var answer map[string]string
			if res.ExitCode != 0 || json.Unmarshal([]byte(res.Stdout), &answer) != nil || answer["status"] != "not_started" || answer["reason"] != "paused" {
				t.Fatal(res)
			}
			if name == "linked feedback" {
				author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
				defer author.Close()
				pull, _ := requestFeedback(t, w, author, "linked", branvil.LinkInput{URL: url, Closes: true})
				path = w.PullPath(pull.Number)
			}
			comment := func(author, body string) {
				t.Helper()
				w.Want(201, "POST", path+"/comments", author, map[string]any{"body": body})
			}
			comment(w.Rowan, "/resume")
			comment(w.Owner, "still planning")
			clock.Advance(time.Hour)
			tick()
			tick()
			status := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)
			if len(status["paused_works"].([]any)) != 1 || len(must(observability.OpenRunStore(f.Workspace()).Records())) != 1 {
				t.Fatal("work resumed without the owner's command")
			}
			comment(w.Owner, "/resume")
			clock.Advance(time.Minute)
			tick()
			if got := starts.next(t); got.WorkKind != "ticket" || got.WorkIdentity != url {
				t.Fatalf("resumed %s %s, wanted ticket %s", got.WorkKind, got.WorkIdentity, url)
			}
			stopScheduler(t, f, true)
		})
	}
}
