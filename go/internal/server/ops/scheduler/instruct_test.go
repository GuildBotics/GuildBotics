package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/config/configtest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
	memberops "guildbotics/go/internal/server/ops/member"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/server/runhistory"
	"guildbotics/go/internal/wire"
)

func TestInstructFromMember(t *testing.T) {
	w := branviltest.NewWorld(t, nil)
	f := newPatrolFixture(t, w)
	s := f.run.opts.Setting
	if err := w.Service.App.RegisterExecutionRoot(s.Workspace, branviltest.WS); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Workspace, ".guildbotics/config/team/project.yml"), []byte("name: Fixture\nlanguage: en\nservices:\n  ticket_service: {name: branvil}\n  code_hosting_service: {name: branvil}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b := new(execution.Boundary)
	f.run.opts.Runner.Boundary = b
	scheduler := New(b, s.Now)
	scheduler.current = f.run
	f.run.members = []*member{f.member}
	f.member.requests = make(chan func(context.Context, bool))
	service := memberops.Service{Workspace: s.Workspace, IdentityRoot: s.IdentityRoot, Data: s.Data, MachineName: "test", Keychain: configtest.UntouchableKeychain(t), Branvil: w.Service.App, Now: s.Now, Recorder: s.Recorder, Boundary: b, Offer: f.run.opts.Runner.Offer, Instruct: scheduler.Instruct}
	const original = "  今回は返信だけ\n順番を維持\n"
	option := "--issue-url"
	issue := func(url string) protocol.MemberResult {
		return service.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"task", "instruct", "--person", patrolPerson, option, url, "--content-stdin"}, Stdin: original}, false, nil, nil).Result
	}
	decode := func(res protocol.MemberResult) map[string]any {
		t.Helper()
		var got map[string]any
		if res.ExitCode != 0 || base.DecodeJSON([]byte(res.Stdout), &got) != nil {
			t.Fatal(res.Stderr, res.Stdout)
		}
		return got
	}
	var beforeRequest func()
	send := func(url string, available bool) map[string]any {
		done := make(chan struct{})
		go func() {
			defer close(done)
			select {
			case request := <-f.member.requests:
				if beforeRequest != nil {
					beforeRequest()
				}
				request(t.Context(), available)
			case <-t.Context().Done():
			}
		}()
		got := decode(issue(url))
		<-done
		return got
	}
	held := w.Want(201, "POST", w.RepoPath()+"/tickets", w.Owner, map[string]any{"title": "later", "assignee": patrolPerson, "lane": "new"}).S("url")
	if got := send(held, true); got["status"] != "not_started" || got["reason"] != "lane" || len(f.records()) != 0 {
		t.Fatal(got)
	}
	url := f.ticket("change").S("url")
	// The scheduler still knows this worker after it is disabled in the workspace.
	prefs := filepath.Join(s.Workspace, ".guildbotics/config/team/members", patrolPerson, "member.yml")
	if err := os.WriteFile(prefs, []byte("is_active: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if res := issue(url); res.ExitCode != 1 || !strings.Contains(res.Stderr, base.T("en", "cli.member.inactive_agent", "person", patrolPerson)) {
		t.Fatal(res)
	}
	if err := os.WriteFile(prefs, []byte("is_active: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// A worker still selecting other work must not be reported as a busy turn.
	if res := issue(url); res.ExitCode != 0 || !strings.Contains(res.Stdout, "patrol_busy") {
		t.Fatal(res)
	}
	if got := send(url, false); got["reason"] != "patrol_busy" || len(f.records()) != 0 {
		t.Fatal(got)
	}
	w.PushChange("multiple", "file", "change")
	pull := w.OpenPull("multiple", []any{map[string]any{"url": held, "closes": false}, map[string]any{"url": f.ticket("another").S("url"), "closes": false}}).S("url")
	res := service.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"task", "instruct", "--person", patrolPerson, "--pr-url", pull, "--content-stdin"}, Stdin: original}, false, nil, nil).Result
	if got := decode(res); got["work_kind"] != "pull_request" || got["url"] != pull || got["reason"] != "patrol_busy" {
		t.Fatal(res.Stderr, res.Stdout)
	}
	var run string
	f.run.opts.Runner.Guest = func(context.Context) (environment.Guest, error) {
		return envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			req, err := envtest.Request(entry)
			if err != nil {
				return wire.CommandReplyJson{}, err
			}
			if req.Name != TicketCommand {
				return wire.CommandReplyJson{}, nil
			}
			var batch []execution.Instruction
			if req.Invocation == nil || base.DecodeJSON(req.Invocation.Payload["chat_instructions"], &batch) != nil || len(batch) != 1 || batch[0].Text != original || batch[0].Service != "member" {
				t.Errorf("input %v", batch)
			}
			run = req.Invocation.RunID
			inv := &host.Invocation{PersonID: patrolPerson, RunID: run, WorkKind: "ticket", WorkIdentity: url}
			call := func(body string, args ...string) protocol.MemberResult {
				return service.Execute(ctx, protocol.MemberRequest{Arguments: append(args, "--person", patrolPerson, "--content-stdin"), Stdin: body}, false, nil, inv).Result
			}
			if r := call("done", "task", "complete", "--status", "done"); r.ExitCode == 0 || !strings.Contains(r.Stderr, url) {
				t.Errorf("missing reply guard: %v", r)
			}
			if r := call("返信だけにします", "ticket", "comment", "--url", url); r.ExitCode != 0 {
				t.Error(r.Stderr)
			}
			if r := call("done", "task", "complete", "--status", "done"); r.ExitCode != 0 {
				t.Error(r.Stderr)
			}
			return wire.CommandReplyJson{}, nil
		}), nil
	}
	if got := send(url, true); got["status"] != "started" || got["url"] != url || got["run_id"] != run || run == "" {
		t.Fatal(got)
	}

	// A direct instruction cannot wake a paused ticket or become a queued chat message.
	paused := f.ticket("paused").S("url")
	stop := execution.Instruction{Owner: patrolPerson, Kind: "ticket", URL: paused, Service: "local", Event: "stop", Action: "pause", Position: "2026-01-01T00:00:00.000000Z 1"}
	beforeRequest = func() {
		if err := b.Instructions.Enqueue(s.Workspace, []execution.Instruction{stop}, func(rows []execution.Instruction) error {
			return f.run.appendEvidence(observability.OpenRunStore(s.Workspace), run, "work_instruction", rows)
		}); err != nil {
			t.Error(err)
		}
	}
	checkPaused := func(got map[string]any) {
		t.Helper()
		if got["status"] != "not_started" || got["reason"] != "paused" || got["message"] != base.T("en", "cli.member.instruct_paused", "url", paused) || len(f.records()) != 1 {
			t.Errorf("paused instruction: %v", got)
		}
	}
	// Pause after the offer but before admission.
	checkPaused(send(paused, true))
	// Already paused before the request.
	checkPaused(decode(issue(paused)))

	// Nobody chose the tool the work needs.
	beforeRequest = nil
	f.member.toolProblems = map[string]string{}
	f.run.opts.Runner.ToolLogin = &toollogin.Service{Data: s.Data}
	if got := send(f.ticket("unchosen").S("url"), true); got["status"] != "not_started" || got["message"] != base.T("en", "cli.member.instruct_tool") {
		t.Errorf("without its tool: %v", got)
	}

	// Patrol leaves a pull request without a ticket stopped; an instruction resumes it.
	f.run.opts.Runner.ToolLogin, f.member.toolProblems = nil, nil
	w.PushChange("no-ticket", "file", "other")
	pull = w.OpenPull("no-ticket", nil).S("url")
	option = "--pr-url"
	f.run.opts.Runner.Guest = func(context.Context) (environment.Guest, error) {
		return envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			req, err := envtest.Request(entry)
			if err != nil || req.Name != TicketCommand {
				return wire.CommandReplyJson{}, err
			}
			run = req.Invocation.RunID
			inv := &host.Invocation{PersonID: patrolPerson, RunID: run, WorkKind: "pull_request", WorkIdentity: pull}
			for _, args := range [][]string{{"pr", "comment", "--url", pull}, {"task", "complete", "--status", "blocked"}} {
				if r := service.Execute(ctx, protocol.MemberRequest{Arguments: append(args, "--person", patrolPerson, "--content-stdin"), Stdin: "The runner is down"}, false, nil, inv).Result; r.ExitCode != 0 {
					t.Error(r.Stderr)
				}
			}
			return wire.CommandReplyJson{}, nil
		}), nil
	}
	for range 2 {
		if got := send(pull, true); got["status"] != "started" || got["url"] != pull || got["run_id"] != run {
			t.Fatal(got)
		}
		if task, err := f.member.code.RefreshPullRequest(t.Context(), pull, runhistory.Read(patrolPerson, f.records())); err != nil || task != nil {
			t.Fatal("patrol resumed the stopped pull request", task, err)
		}
		f.now = f.now.Add(time.Minute)
	}
}
