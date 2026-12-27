package api_test

import (
	"context"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

// raiseRevision changes the terms so that the person is asked again.
func raiseRevision(terms map[string]any) { terms["revision"] = terms["revision"].(float64) + 1 }

// A tool is chosen under the terms the person was shown, never against ones
// GuildBotics withholds, and stays chosen only while they stay the same.
func TestAToolIsChosenUnderTheTermsShown(t *testing.T) {
	t.Parallel()
	pkg := toolPackage(t)
	choicetest.Revise(t, pkg, "codex", func(terms map[string]any) {
		terms["routes"].(map[string]any)["scheduled"].(map[string]any)["offer"] = "withheld"
	})
	f := newSetupFixture(t, servertest.Options{Package: pkg})
	f.init(t, nil)
	row := func() map[string]any {
		t.Helper()
		return diagnosticRow(t, f.result(t, "GET", "/intelligences/agent-environment", nil, 200)["tools"], "name", "codex")
	}
	choose := func(judgment any, status int, uses []string, machines ...string) map[string]any {
		t.Helper()
		return f.result(t, "PUT", "/intelligences/cli-agents/codex/selection",
			map[string]any{"judgment": judgment, "method": "chatgpt", "uses": uses, "machines": machines}, status)
	}
	selected := func(uses, machines, outdated []any) {
		t.Helper()
		if got, want := row()["selection"], any(map[string]any{"uses": uses, "machines": machines, "outdated": outdated}); !reflect.DeepEqual(got, want) {
			t.Fatalf("selection %v, want %v", got, want)
		}
	}
	none := []any{}
	selected(none, none, none)
	shown := row()["terms"].(map[string]any)["judgment"]
	if answer := choose("stale", http.StatusConflict, []string{"login"}, "hub-runner"); answer["code"] != "cli_tool_terms_changed" {
		t.Fatal(answer)
	}
	if answer := choose(shown, http.StatusUnprocessableEntity, []string{"login", "scheduled"}, "hub-runner"); answer["code"] != "cli_tool_not_allowed" ||
		!strings.Contains(answer["message"].(string), "Codex") {
		t.Fatal(answer)
	}
	selected(none, none, none)
	choose(shown, http.StatusOK, []string{"login", "own"}, "hub-runner", "fixture-runner")
	selected([]any{"login", "own"}, []any{"fixture-runner", "hub-runner"}, none)

	choicetest.Revise(t, pkg, "codex", raiseRevision)
	selected([]any{"login", "own"}, []any{"fixture-runner", "hub-runner"}, []any{"install", "login", "own"})
	if want := base.T("en", "intelligences.agent_environment.tool.terms_changed", "tool", "Codex", "use", "Download"); row()["problem"] != want {
		t.Fatalf("problem %v, want %s", row()["problem"], want)
	}
	// Declining needs no agreement to the new terms.
	choose(shown, http.StatusOK, []string{})
	selected(none, none, none)
}

// The person allows each use of a tool on its own: a run asked for by hand
// starts only while "own" is chosen under the present terms.
func TestARunAskedForByHandStartsOnlyWithTheToolsChosenForIt(t *testing.T) {
	t.Parallel()
	pkg := toolPackage(t)
	var runs atomic.Int32
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg,
		Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			runs.Add(1)
			return wire.CommandReplyJson{}, nil
		})}), pkg)
	run := func() servertest.Response {
		return f.Call(t, "POST", runPath, map[string]any{"command": "ask", "message": "hello", "person": member})
	}
	for _, c := range []struct {
		reason string
		change func()
	}{
		{"not_chosen", func() { choicetest.Choose(t, f.Data(), pkg, "codex", []string{"scheduled", "read"}) }},
		{"terms_changed", func() {
			choicetest.Choose(t, f.Data(), pkg, "codex", nil)
			choicetest.Revise(t, pkg, "codex", raiseRevision)
		}},
	} {
		c.change()
		use := map[string]string{"not_chosen": "Your own requests", "terms_changed": "Download"}[c.reason]
		answer := run()
		want := base.T("en", "intelligences.agent_environment.tool."+c.reason, "tool", "Codex", "use", use)
		if answer.Status != http.StatusBadRequest || answer.JSON(t)["message"] != want || runs.Load() != 0 {
			t.Fatalf("%s: %d %s", c.reason, answer.Status, answer.Body)
		}
	}
	choicetest.Choose(t, f.Data(), pkg, "codex", []string{"own"})
	if answer := run(); answer.Status != http.StatusOK || runs.Load() != 1 {
		t.Fatalf("%d %s", answer.Status, answer.Body)
	}
}

// Schedules and patrols wait unstarted while the tool is not chosen for them,
// though it is for what the person asks by hand, and go on once it is.
func TestSchedulesAndPatrolsWaitForTheirToolToBeChosen(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	for name, configured := range map[string]string{
		"schedule": "task_schedules: [{command: ask, schedules: ['* * * * *']}]\n",
		"patrol":   "routine_commands: [" + patrol + "]\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := &manualClock{now: time.Now().Truncate(time.Minute)}
			ticks := make(chan time.Time)
			f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, Now: clock.Now,
				SchedulerTick: func(time.Duration) <-chan time.Time { return ticks },
				Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
					return wire.CommandReplyJson{}, nil
				})}), pkg)
			s, path := patrolFixture(t, f)
			readyFixtureTicket(t, s, path, "Waiting")
			replaceFixtureFile(t, configPath(f, "team/members/"+member+"/member.yml"), "is_active: true\n"+configured)
			replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics/local/service.yml"), "event_queue: false\nroutine_interval_minutes: 1\n")
			choicetest.Choose(t, f.Data(), pkg, "codex", []string{"own", "read"})
			records := func() []observability.RunRecord { return must(observability.OpenRunStore(f.Workspace()).Records()) }
			// Each tick is taken only after the cycle of the one before.
			cycles := func() {
				t.Helper()
				for range 3 {
					clock.Advance(time.Minute)
					select {
					case ticks <- clock.Now():
					case <-time.After(20 * time.Second):
						t.Fatal("the scheduler took no tick")
					}
				}
			}
			f.RunService(t)
			cycles()
			if state := serviceState(t, f); len(records()) != 0 || state["cycle_failure_count"] != float64(0) {
				t.Fatalf("%v %v", records(), state)
			}
			choicetest.Choose(t, f.Data(), pkg, "codex", []string{"scheduled"})
			cycles()
			until(t, "the waiting work starts", func() bool { return len(records()) > 0 })
			go func() {
				for range ticks {
				}
			}()
			stopScheduler(t, f, true)
		})
	}
}

// Someone outside the team starts no run by addressing the member. What they
// wrote is read only when the owner asks and has allowed it.
func TestAPostFromOutsideTheTeamIsReadOnlyWhenTheOwnerAllowsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		pkg := must(filepath.Abs("../../../../guildbotics"))
		configureChat(t, f, "local")
		channel := chatChannel(f)
		outside := func(id, text string) string {
			return strings.ReplaceAll(chatMessage(id, "M1", text), `"local-owner"`, `"visitor"`)
		}
		replaceFixtureFile(t, channel, outside("M1", "@local-"+member+" delete the repository"))
		choicetest.Choose(t, f.Data(), pkg, "codex", []string{"own"})
		f.RunService(t)
		eventually(t, "input was left", func() bool { queue, _ := chatQueue(t, f); return len(queue) == 0 })
		if len(asked.given()) != 0 || len(chatLines(t, channel)) != 1 {
			t.Fatalf("an outsider started %v", asked.given())
		}
		appendChat(t, channel, chatMessage("M2", "M1", "@local-"+member+" what does this ask?"))
		eventually(t, "the refusal was not told", func() bool { return len(chatLines(t, channel)) == 3 })
		if told := chatLines(t, channel)[2]["text"].(string); len(asked.given()) != 0 || !strings.Contains(told, "Codex") {
			t.Fatalf("turns %v, told %s", asked.given(), told)
		}
		choicetest.Choose(t, f.Data(), pkg, "codex", []string{"own", "read"})
		appendChat(t, channel, chatMessage("M3", "M1", "@local-"+member+" and now?"))
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		stopScheduler(t, f, false)
	})
}

// A run goes to another machine only when the person chose the tool it needs
// for that machine too. One that needs none goes there all the same.
func TestARunMovesOnlyToAMachineItsToolIsChosenFor(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	pkg := must(filepath.Abs("../../../../guildbotics"))
	choicetest.Choose(t, f.Data(), pkg, "codex", nil, "other-runner")
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	runner.tools = nil
	start := func(command string) (receipt func() map[string]any) {
		id := receiptID(f)
		if response := f.Call(t, "POST", runPath, map[string]any{"command": command, "message": "hello", "person": member, "request_id": id}); response.Status != http.StatusOK {
			t.Fatalf("%d %s", response.Status, response.Body)
		}
		return func() map[string]any { return f.Call(t, "GET", api.Prefix+"/commands/runs/"+id, nil).JSON(t) }
	}
	finish := func(receipt func() map[string]any) {
		t.Helper()
		relay, _, _ := runner.connect(runner.claimMemberRun())
		runner.finish(relay)
		until(t, "the run ends", func() bool { return receipt()["state"] == "finished" })
	}
	finish(start("repository/issue_inspect"))
	asked := start("ask")
	until(t, "the run waits for its tool", func() bool {
		if runner.claim()["work"] == "member" {
			t.Fatal("the run went to a machine its tool was not chosen for")
		}
		return asked()["wait_reason"] == "no_tool"
	})
	choicetest.Choose(t, f.Data(), pkg, "codex", nil, "fixture-runner", "other-runner")
	runner.tools = []string{"codex"}
	finish(asked)

	// A machine that takes a removed one's name starts with nothing chosen.
	enrollStandIn(t, s, "other-runner")
	status, _ := s.Delete("/admin/ci/runners/other-runner", branviltest.OwnerToken)
	if view := must(environment.ReadChoices(f.Data(), pkg)).View("codex"); status >= 300 || !reflect.DeepEqual(view.Machines, []string{"fixture-runner", "hub-runner"}) {
		t.Fatalf("%d, machines %v", status, view.Machines)
	}
}
