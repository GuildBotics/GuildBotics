package api_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

func instructWork(t *testing.T, f *servertest.Fixture, id, option, url, input string) protocol.MemberResult {
	t.Helper()
	return memberResult(t, f.Call(t, "POST", api.Prefix+"/member/run", protocol.MemberRequest{
		Version: base.BuildVersion(), WorkspaceID: id,
		Arguments: []string{"task", "instruct", "--person", member, option, url, "--content-stdin"}, Stdin: input,
	}))
}

func TestDirectPatrolInstruction(t *testing.T) {
	t.Parallel()
	const input = "  change order\nonly once\n"
	f, id := runFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		inv := req.Invocation
		var batch []map[string]string
		if json.Unmarshal(inv.Payload["chat_instructions"], &batch) != nil || len(batch) != 1 || batch[0]["text"] != input || batch[0]["service"] != "member" {
			return wire.CommandReplyJson{}, fmt.Errorf("instruction %v", batch)
		}
		url := inv.Work.Identity
		if err := hostMember(ctx, e, "Done", "task", "complete", "--status", "done"); err == nil || !strings.Contains(err.Error(), url) {
			return wire.CommandReplyJson{}, fmt.Errorf("missing reply guard: %v", err)
		}
		if err := hostMember(ctx, e, "Updated", "ticket", "comment", "--url", url); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, e, "Done", "task", "complete", "--status", "done")
	})
	s, path := patrolFixture(t, f)
	setRoutine(t, f, patrol, 3)
	choicetest.Confirmed(t, f.Data(), "codex", "login", "own", "read")
	held := s.Want(201, "POST", path, branviltest.OwnerToken, map[string]any{"title": "Later", "lane": "new", "assignee": member}).S("url")
	f.RunService(t)
	defer stopScheduler(t, f, true)
	issue := func(url string) protocol.MemberResult { return instructWork(t, f, id, "--issue-url", url, input) }
	check := func(url, status, reason string) string {
		t.Helper()
		res := issue(url)
		var got map[string]string
		if res.ExitCode != 0 || json.Unmarshal([]byte(res.Stdout), &got) != nil || got["status"] != status || got["reason"] != reason || got["url"] != url {
			t.Fatal(res)
		}
		return got["run_id"]
	}
	check(held, "not_started", "lane")
	prefs := configPath(f, "team/members/"+member+"/member.yml")
	replaceFixtureFile(t, prefs, "is_active: false\n")
	if r := issue(held); r.ExitCode != 1 || !strings.Contains(r.Stderr, base.T("en", "cli.member.inactive_agent", "person", member)) {
		t.Fatal(r)
	}
	replaceFixtureFile(t, prefs, "is_active: true\nroutine_commands: ["+patrol+"]\n")
	url := readyFixtureTicket(t, s, path, "Change")
	check(url, "not_started", "tool")
	choicetest.Choose(t, f.Data(), must(filepath.Abs("../../../../guildbotics")), "codex")
	run := finished(t, f, check(url, "started", ""))
	if run.Result == nil || run.Result.Status != observability.Done || run.Result.SubjectURL != url {
		t.Fatalf("unexpected run %s: %s %v", run.RunID, run.Status, run.Result)
	}
}

func priorPatrolRun(t *testing.T, f *servertest.Fixture, at time.Time, run observability.RunRecord) {
	t.Helper()
	now := base.FormatRFC3339(at.Add(-time.Minute))
	run.MemberID, run.StartedAt, run.FinishedAt, run.DeviceID = member, now, &now, "device"
	run.ExecutionMode, run.Status = observability.Autonomous, observability.Succeeded
	if err := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()).Transaction(func(w *base.Writer) error {
		_, err := observability.OpenRunStore(f.Workspace()).Start(w, run, observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func savedInput(kind, url, event string) map[string]string {
	return map[string]string{"owner": member, "kind": kind, "url": url, "receiver": member, "channel_id": "C1", "thread_id": "M1", "event_id": event, "service": "local", "text": "adjust order"}
}

const patrolChat = "routine_commands: [" + patrol + "]\nmessage_channels:\n- name: general\n  chat: {channel_id: C1}\n"

func TestSavedPatrolInstructions(t *testing.T) {
	t.Parallel()
	starts := make(patrolStarts)
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		if !strings.Contains(string(req.Invocation.Payload["chat_instructions"]), "adjust order") {
			t.Error("mention lost its instruction")
		}
		return starts.guest(ctx, e)
	}, "scheduled: false\nmax_in_progress_tickets: 1\n", patrolChat)
	s, path := patrolFixture(t, f)
	const owner = branviltest.OwnerToken
	s.Member(owner, "rowan", "agent")
	blocker := s.Want(201, "POST", path, owner, map[string]any{"title": "In progress", "lane": "in_progress", "assignee": "rowan"})
	channel := chatChannel(f)
	replaceFixtureFile(t, channel, chatMessage("M1", "M1", "Please adjust"))
	addOwner(t, f)
	var closedURL string
	var batch []map[string]string
	for reason, fields := range map[string]map[string]any{
		"interactive": {"interactive": true, "lane": "ready"},
		"blocked":     {"lane": "ready", "blocked_by": []string{blocker.S("url")}},
		"lane":        {"lane": "new"},
		"limit":       {"lane": "ready"},
		"closed":      {"lane": "new"},
	} {
		fields["title"], fields["assignee"] = reason, member
		ticket := s.Want(201, "POST", path, owner, fields)
		if reason == "closed" {
			closedURL = ticket.S("url")
			s.Want(200, "PATCH", path+"/"+ticket.S("key"), owner, map[string]any{"state": "closed"})
		}
		batch = append(batch, savedInput("ticket", ticket.S("url"), reason))
	}
	mention := s.Want(201, "POST", path, owner, map[string]any{"title": "Question", "body": "ask @" + member, "assignee": "rowan", "lane": "ready"})
	unreachable := savedInput("ticket", closedURL, "unreachable")
	unreachable["thread_id"] = "removed"
	notices := batch
	batch = append(batch, unreachable, savedInput("ticket_mention", mention.S("url"), "mention"))
	priorPatrolRun(t, f, clock.Now(), observability.RunRecord{RunID: "prior", WorkKind: "chat", ProviderEvidence: []any{map[string]any{"type": "work_instruction", "payload": batch}}})
	f.RunService(t)
	defer stopScheduler(t, f, true)
	if got := starts.next(t); got.WorkKind != "ticket_mention" || got.WorkIdentity != mention.S("url") {
		t.Fatalf("unexpected work: %s %s", got.WorkKind, got.WorkIdentity)
	}
	clock.Advance(time.Minute)
	tick()
	tick()
	if len(chatLines(t, channel)) != len(notices)+1 {
		t.Fatal("unexpected instruction reply", chatLines(t, channel))
	}
	if s.OK(path+"/"+mention.S("key"), owner).S("lane") != "ready" {
		t.Fatal("mention moved ticket")
	}
	for _, i := range notices {
		want := base.T("en", "cli.member.instruction_"+i["event_id"], "url", i["url"])
		if got := replies(t, channel, want); len(got) != 1 || got[0]["thread_id"] != "M1" {
			t.Fatal(want, chatLines(t, channel))
		}
	}
	for _, raw := range must(observability.OpenRunStore(f.Workspace()).Read("prior")).ProviderEvidence {
		item := raw.(map[string]any)
		if item["type"] == "instruction_closed" {
			marker := item["payload"].([]any)[0].(map[string]any)
			if marker["url"] == closedURL && marker["event_id"] == "unreachable" {
				return
			}
		}
	}
	t.Fatal("closed instruction was not retired in the source run")
}

func pausedPull(url string) map[string]string {
	pause := savedInput("pull_request", url, "stop")
	pause["action"], pause["position"], pause["text"] = "pause", "2020-01-01T00:00:00.000000Z 1", "stop"
	return pause
}

func TestAwaitedPatrolPull(t *testing.T) {
	for _, origin := range []string{"chat", "command"} {
		t.Run(origin, func(t *testing.T) {
			t.Parallel()
			starts := make(patrolStarts)
			var pullURL string
			write := make(chan struct{})

			f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				req, err := envtest.Request(e)
				if err != nil || req.Name != patrol {
					return wire.CommandReplyJson{}, err
				}
				inv := req.Invocation
				if inv.Work.Kind == "ticket" {
					<-ctx.Done()
					return wire.CommandReplyJson{}, ctx.Err()
				}
				if string(inv.Payload["awaited_run_id"]) != `"prior"` {
					t.Error("missing prior run")
				}
				facts, err := envtest.Facts(e)
				if err != nil {
					return wire.CommandReplyJson{}, err
				}
				select {
				case starts <- facts:
				case <-ctx.Done():
					return wire.CommandReplyJson{}, ctx.Err()
				}
				if origin == "command" {
					select {
					case <-write:
					case <-ctx.Done():
						return wire.CommandReplyJson{}, ctx.Err()
					}
					err = hostMember(ctx, e, "Updated", "pr", "comment", "--url", pullURL)
					if err == nil {
						err = hostMember(ctx, e, "Waiting", "task", "complete", "--status", "blocked")
					}
					return wire.CommandReplyJson{}, err
				}
				var inputs []map[string]any
				if err := json.Unmarshal(inv.Payload["chat_instructions"], &inputs); err != nil || len(inputs) != 2 || inputs[0]["text"] != "adjust order" || inputs[1]["action"] != "resume" || inputs[1]["author_id"] != "alice" {
					t.Error("unexpected instructions", inputs, err)
				}
				if err := hostMember(ctx, e, "Changed", "pr", "comment", "--url", inv.Work.Identity); err != nil {
					return wire.CommandReplyJson{}, err
				}
				return wire.CommandReplyJson{}, hostMember(ctx, e, "Changed", "task", "complete", "--status", "done")
			}, "scheduled: false\n", patrolChat)
			w := pullPatrolFixture(t, f, nil)
			author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
			defer author.Close()
			var links []branvil.LinkInput
			if origin == "command" {
				path := w.RepoPath() + "/tickets"
				dep := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Dependency", "lane": "ready", "assignee": member})
				ticket := w.Want(201, "POST", path, w.Owner, map[string]any{"title": "Waiting", "assignee": member, "lane": "in_progress"})
				w.Want(200, "PATCH", path+"/"+ticket.S("key"), w.Owner, map[string]any{"add_blocked_by": []string{dep.S("url")}})
				links = append(links, branvil.LinkInput{URL: ticket.S("url")})
			}
			pull, _ := requestFeedback(t, w, author, "topic", links...)
			pullURL = pull.URL
			replaceFixtureFile(t, configPath(f, "team/project.yml"), "language: en\nservices:\n  ticket_service: {name: branvil}\n  code_hosting_service: {name: branvil}\n  chat_service: {name: local}\n")
			addOwner(t, f)
			channel := chatChannel(f)
			replaceFixtureFile(t, channel, chatMessage("M1", "M1", "Please adjust"))
			kind, subject := "pull_request", pull.URL
			run := observability.RunRecord{RunID: "prior", WorkKind: "chat", WorkIdentity: observability.WorkIdentity{"service": "local", "channel_id": "C1", "thread_id": "M1"}, Result: &observability.RunResult{SubjectType: "chat", SubjectID: "M1", Status: observability.AwaitingChecks}}
			if origin == "command" {
				kind, subject = "tools/update-dependencies", "prior"
				run.WorkKind, run.WorkIdentity, run.Result.SubjectType = kind, observability.WorkIdentity{"run_id": "prior"}, kind
			} else {
				input := savedInput(kind, subject, "C1:M2")
				input["position"] = "2020-01-01T00:01:00.000000Z 2"
				run.ProviderEvidence = []any{map[string]any{"type": "work_instruction", "payload": []map[string]string{pausedPull(subject), input}}}
				w.Want(201, "POST", w.PullPath(pull.Number)+"/comments", w.Rowan, map[string]any{"body": "/resume"})
			}
			wait := must(base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: base.ReasonAwaitingChecks, PersonID: member, RunID: "prior", Head: pull.HeadSHA, WorkKind: kind, WorkIdentity: subject}))
			run.ProviderEvidence = append(run.ProviderEvidence, map[string]any{"type": "checks_awaited", "payload": map[string]any{"target": map[string]any{"url": pull.URL}, "meta": wait.Payload()}})
			priorPatrolRun(t, f, clock.Now(), run)
			f.RunService(t)
			defer stopScheduler(t, f, true)
			if origin == "chat" {
				tick()
				clock.Advance(time.Minute)
				tick()
				tick()
				if len(must(observability.OpenRunStore(f.Workspace()).Records())) != 1 {
					t.Fatal("non-owner resumed paused checks")
				}
				w.Want(201, "POST", w.PullPath(pull.Number)+"/comments", w.Owner, map[string]any{"body": "/resume"})
				clock.Advance(time.Minute)
				tick()
			}
			got := starts.next(t)
			if got.WorkKind != kind || got.WorkIdentity != subject {
				t.Fatalf("unexpected work: %s %s", got.WorkKind, got.WorkIdentity)
			}
			if origin == "command" {
				res := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
				if res.Status != 409 || !strings.Contains(string(res.Body), got.RunID) {
					t.Fatalf("%d %s", res.Status, res.Body)
				}
				close(write)
				r := finished(t, f, got.RunID)
				if r.Result == nil || r.Result.Status != observability.Blocked {
					t.Fatalf("command did not wait quietly: %v %v %v", r.Result, r.Status, r.WorkIdentity)
				}
				trace := observability.NewRecorder(nil).Diagnostics(f.Workspace())
				until(t, "dependency notification suppressed", func() bool { return must(trace.Event(got.RunID, "work_stop.suppressed")) != nil })
				return
			}
			if r := finished(t, f, got.RunID); r.Status != observability.Succeeded {
				t.Fatal(r)
			}
			clock.Advance(time.Hour)
			tick()
			tick()
			eventually(t, "missing thread reply", func() bool { return len(replies(t, channel, "Changed")) == 1 })
			if len(replies(t, channel, "Changed")) != 1 || len(must(observability.OpenRunStore(f.Workspace()).Records())) != 2 {
				t.Fatal(chatLines(t, channel))
			}
		})
	}
}

func TestSavedPatrolRateLimit(t *testing.T) {
	t.Parallel()
	starts := make(patrolStarts)
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		if !strings.Contains(string(req.Invocation.Payload["chat_instructions"]), "adjust order") {
			t.Error("lost saved input")
		}
		return starts.guest(ctx, e)
	}, "scheduled: false\n", patrolChat)
	s, path := patrolFixture(t, f)
	addOwner(t, f)
	channel := chatChannel(f)
	replaceFixtureFile(t, channel, chatMessage("M1", "M1", "Please adjust"))
	url := readyFixtureTicket(t, s, path, "Waiting")
	at := clock.Now().Format(time.RFC3339)
	seedCLILimits(t, f, at, map[string]cliLimit{"limit": {tool: "codex", at: at, reset: clock.Now().Add(time.Hour).Format(time.RFC3339)}})
	priorPatrolRun(t, f, clock.Now(), observability.RunRecord{RunID: "prior", WorkKind: "chat", ProviderEvidence: []any{map[string]any{"type": "work_instruction", "payload": []map[string]string{savedInput("ticket", url, "C1:M2")}}}})
	f.RunService(t)
	defer stopScheduler(t, f, true)
	want := base.T("en", "cli.member.instruction_rate_limited", "url", url)
	eventually(t, "missing rate limit notice", func() bool { return len(replies(t, channel, want)) == 1 })
	clock.Advance(59 * time.Minute)
	tick()
	tick()
	if len(must(observability.OpenRunStore(f.Workspace()).Records())) != 2 {
		t.Fatal("started before reset")
	}
	clock.Advance(time.Minute)
	tick()
	if got := starts.next(t); got.WorkIdentity != url || len(replies(t, channel, want)) != 1 {
		t.Fatalf("unexpected work: %s %s", got.WorkKind, got.WorkIdentity)
	}
}

func TestRateStoppedTicketAndLinkedPullTakeTurns(t *testing.T) {
	t.Parallel()
	starts := make(patrolStarts)
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		if req.Invocation.Source == "manual" {
			return wire.CommandReplyJson{}, fmt.Errorf("manual patrol started while pull was paused")
		}
		return starts.guest(ctx, e)
	}, "routine: false\n", "task_schedules: [{command: "+patrol+", schedules: ['* * * * *']}]\n")
	w := pullPatrolFixture(t, f, nil)
	path := w.RepoPath() + "/tickets"
	author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
	defer author.Close()
	stopped := func(title, reset string) branviltest.J {
		ticket := w.Want(201, "POST", path, w.Owner, map[string]any{"title": title, "lane": "in_progress", "assignee": member})
		url := ticket.S("url")
		at := must(time.Parse(time.RFC3339Nano, ticket.S("created_at"))).Add(time.Hour)
		clock.Advance(at.Sub(clock.Now()))
		status := must(base.NewWorkflowStatus(base.WorkflowStatusFields{PersonID: member, Reason: base.ReasonRateLimited, RetryAfterAt: reset}))
		priorPatrolRun(t, f, clock.Now(), observability.RunRecord{RunID: "prior-" + title, WorkKind: "ticket", WorkIdentity: observability.WorkIdentity{"ticket_url": url}, ProviderEvidence: []any{map[string]any{"type": "work_held", "payload": map[string]any{"target": map[string]any{"url": url}, "status": status.Payload()}}}})
		return ticket
	}
	const past = "2001-01-01T00:00:00Z"
	url := stopped("resume", past).S("url")
	other := stopped("unknown", "").S("url")
	stopped("later", "2099-01-01T00:00:00Z")
	blocked := stopped("blocked", past)

	w.Want(200, "PATCH", path+"/"+blocked.S("key"), w.Owner, map[string]any{"add_blocked_by": []string{other}})
	w.PushChange("old", "old.txt", "old")
	old := must(author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: "old", Title: "Paused", Tickets: []branvil.LinkInput{{URL: url}, {URL: other}}})).View
	priorPatrolRun(t, f, clock.Now(), observability.RunRecord{RunID: "pause", WorkKind: "chat", ProviderEvidence: []any{map[string]any{"type": "work_instruction", "payload": []map[string]string{pausedPull(old.URL)}}}})

	w.PushChange("topic", "file", "change")
	pull := must(author.CreatePull(t.Context(), branviltest.Repo, branvil.NewPull{Head: "topic", Title: "Both", Tickets: []branvil.LinkInput{{URL: url}, {URL: other}}})).View
	res := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
	if res.Status != 200 || res.JSON(t)["trace_id"] != "" {
		t.Fatalf("patrol with paused pull: %d %s", res.Status, res.Body)
	}
	w.Want(200, "POST", w.PullPath(old.Number)+"/close", w.Owner, nil)
	f.RunService(t)
	defer stopScheduler(t, f, true)
	tick()
	clock.Advance(time.Minute)
	tick()
	if got := starts.next(t); got.WorkIdentity != url {
		t.Fatalf("unexpected work: %s %s", got.WorkKind, got.WorkIdentity)
	}
	w.Want(201, "POST", w.PullPath(pull.Number)+"/comments", w.Rowan, map[string]any{"body": "Please revise."})
	next := readyFixtureTicket(t, w.Server, path, "Independent")
	clock.Advance(time.Minute)
	tick()
	if got := starts.next(t); got.WorkIdentity != next {
		t.Fatalf("unexpected work: %s %s", got.WorkKind, got.WorkIdentity)
	}
}

func TestPatrolManualSuccessClearsLatestReset(t *testing.T) {
	t.Parallel()
	var next string
	starts := make(patrolStarts)
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(e)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		if facts.WorkIdentity != next {
			key := map[string]string{"person_id": member, "work_kind": facts.WorkKind, "work_identity": facts.WorkIdentity, "adapter": "codex"}
			if code, _, err := hostCall(ctx, e, "resolve", map[string]any{"key": key, "model": "one", "policy": "auto"}); code != 200 || err != nil {
				return wire.CommandReplyJson{}, fmt.Errorf("resolve %d %v", code, err)
			}
			if err := hostMember(ctx, e, "Checked", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
				return wire.CommandReplyJson{}, err
			}
			return wire.CommandReplyJson{}, hostMember(ctx, e, "Done", "task", "complete", "--status", "done")
		}
		return starts.guest(ctx, e)
	}, "scheduled: false\n", "routine_commands: ["+patrol+"]\n")
	s, path := patrolFixture(t, f)
	dir := "team/members/" + member + "/intelligences/"
	replaceFixtureFile(t, configPath(f, dir+"cli_agent_mapping.yml"), "default: cli_agents/codex/custom.yml\n")
	replaceFixtureFile(t, configPath(f, dir+"cli_agents/codex/custom.yml"), "parameters: {model: base}\neffort: {high: {model: one}}\n")
	at := clock.Now().Format(time.RFC3339)
	seedCLILimits(t, f, at, map[string]cliLimit{
		"long":  {tool: "codex", model: "one", at: at, reset: clock.Now().Add(3 * time.Hour).Format(time.RFC3339)},
		"short": {tool: "codex", model: "one", at: at, reset: clock.Now().Add(time.Hour).Format(time.RFC3339)},
		"other": {tool: "codex", model: "two", at: at, reset: clock.Now().Add(4 * time.Hour).Format(time.RFC3339)},
	})
	clock.Advance(2 * time.Hour)
	next = readyFixtureTicket(t, s, path, "Automatic")
	f.RunService(t)
	defer stopScheduler(t, f, true)
	tick()
	tick()
	if len(must(observability.OpenRunStore(f.Workspace()).Records())) != 3 {
		t.Fatal("earlier reset released limit")
	}
	manual := readyFixtureTicket(t, s, path, "Manual")
	res := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member})
	if res.Status != 200 {
		t.Fatal(string(res.Body))
	}
	if run := finished(t, f, res.JSON(t)["trace_id"].(string)); run.WorkIdentity["ticket_url"] != manual {
		t.Fatalf("unexpected run %s: %s %v", run.RunID, run.Status, run.Result)
	}
	clock.Advance(time.Hour / 2)
	tick()
	if got := starts.next(t); got.WorkIdentity != next {
		t.Fatalf("unexpected work: %s %s", got.WorkKind, got.WorkIdentity)
	}
}

func TestDeferredPatrolRetriesBeforeRoutineInterval(t *testing.T) {
	t.Parallel()
	var first atomic.Bool
	starts := make(patrolStarts, 1)
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		if !first.Swap(true) {
			return wire.CommandReplyJson{}, &commands.PlacementFailure{Code: commands.RunnerCapacity, ErrorType: "PlacementError", Deferred: true, Say: func(string) string { return "No slot" }}
		}
		return starts.guest(ctx, e)
	}, "scheduled: false\nroutine_interval_minutes: 60\n", "routine_commands: ["+patrol+"]\n")
	s, path := patrolFixture(t, f)
	url := readyFixtureTicket(t, s, path, "Retry")
	f.RunService(t)
	defer stopScheduler(t, f, true)
	run := awaitRun(t, f, member)
	if run.Status != observability.Deferred || run.WorkIdentity["ticket_url"] != url {
		t.Fatalf("unexpected run %s: %s %v", run.RunID, run.Status, run.Result)
	}
	// The run record settles before the worker receives the completion.
	// Keep polling across the retry boundary, well before the hourly scan.
	for range 24 {
		if len(starts) > 0 {
			break
		}
		clock.Advance(5 * time.Second)
		tick()
	}
	if got := starts.next(t); got.WorkIdentity != url || got.RunID == run.RunID {
		t.Fatalf("unexpected work: %s %s", got.WorkKind, got.WorkIdentity)
	}
}

func TestDirectPatrolInstructionResumesBlockedPull(t *testing.T) {
	t.Parallel()
	f, clock, tick := scheduledFixture(t, func(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		req, err := envtest.Request(e)
		if err != nil || req.Name != patrol {
			return wire.CommandReplyJson{}, err
		}
		if err := hostMember(ctx, e, "Runner unavailable", "pr", "comment", "--url", req.Invocation.Work.Identity); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, e, "Waiting", "task", "complete", "--status", "blocked")
	}, "scheduled: false\nroutine_interval_minutes: 1\n", "routine_commands: ["+patrol+"]\n")
	w := pullPatrolFixture(t, f, nil)
	author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
	defer author.Close()
	pull, at := requestFeedback(t, w, author, "standalone")
	clock.Advance(at.Add(time.Hour).Sub(clock.Now()))
	f.RunService(t)
	defer stopScheduler(t, f, true)
	first := awaitRun(t, f, member)
	if first.Result == nil || first.Result.Status != observability.Blocked {
		t.Fatal(first.Result)
	}
	until(t, "first run releases its work", func() bool {
		return len(f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)["active_works"].([]any)) == 0
	})
	clock.Advance(time.Minute)
	tick()
	tick()
	if len(must(observability.OpenRunStore(f.Workspace()).Records())) != 1 {
		t.Fatal("patrol resumed a blocked pull")
	}
	id := f.Call(t, "GET", api.Prefix+"/health", nil).JSON(t)["workspace_id"].(string)
	res := instructWork(t, f, id, "--pr-url", pull.URL, "Try again")
	var got map[string]string
	if res.ExitCode != 0 || json.Unmarshal([]byte(res.Stdout), &got) != nil || got["status"] != "started" || got["work_kind"] != "pull_request" || got["url"] != pull.URL || got["run_id"] == first.RunID {
		t.Fatal(res)
	}
	if run := finished(t, f, got["run_id"]); run.Result == nil || run.Result.Status != observability.Blocked || run.Result.SubjectURL != pull.URL {
		t.Fatal(run.Result)
	}
}

func TestDirectPatrolInstructionRequiresReadableLinks(t *testing.T) {
	t.Parallel()
	f, id := runFixture(t, nil)
	w := pullPatrolFixture(t, f, nil)
	author := w.Service.Agent(branviltest.WS, member, "Fixture", nil)
	defer author.Close()
	ticket := func(title string) branvil.LinkInput {
		return branvil.LinkInput{URL: w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": title, "assignee": member}).S("url")}
	}
	pull, _ := requestFeedback(t, w, author, "linked", ticket("First"), ticket("Second"), ticket("Missing"))
	// Simulate a missing ticket record while the pull still lists all links.
	if err := w.Service.Store.Write(func(writer *store.Writer) error {
		tickets, err := store.PrefixAll[branvil.Ticket](&writer.Reader, store.Tickets, nil)
		if err != nil {
			return err
		}
		for _, ticket := range tickets {
			if ticket.Title == "Missing" {
				_, err := writer.Del(store.Tickets, store.Key{}.S(ticket.Repo).U(ticket.Number))
				return err
			}
		}
		return fmt.Errorf("missing fixture ticket")
	}); err != nil {
		t.Fatal(err)
	}
	res := instructWork(t, f, id, "--pr-url", pull.URL, "Try again")
	if res.ExitCode != 1 || res.Stderr == "" || len(must(observability.OpenRunStore(f.Workspace()).Records())) != 0 {
		t.Fatal(res)
	}
}
