package api_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// raiseRevision changes the terms so that the person is asked again.
func raiseRevision(terms map[string]any) { terms["revision"] = terms["revision"].(float64) + 1 }

// A tool is chosen under the terms the person was shown, and stays chosen only
// while they stay the same.
func TestAToolIsChosenUnderTheTermsShown(t *testing.T) {
	t.Parallel()
	pkg := toolPackage(t)
	f := newSetupFixture(t, servertest.Options{Package: pkg})
	f.init(t, nil)
	row := func() map[string]any {
		t.Helper()
		return diagnosticRow(t, f.result(t, "GET", "/intelligences/agent-environment", nil, 200)["tools"], "name", "codex")
	}
	choose := func(judgment any, status int, login bool, machines ...string) map[string]any {
		t.Helper()
		return f.result(t, "PUT", "/intelligences/cli-agents/codex/selection",
			map[string]any{"judgment": judgment, "method": "chatgpt", "login": login, "machines": append([]string{}, machines...)}, status)
	}
	// stands is "", "current", "partial" for uses never confirmed, or "changed".
	selected := func(login bool, stands string, machines ...any) {
		t.Helper()
		if got, want := row()["selection"], any(map[string]any{"login": login, "machines": append([]any{}, machines...),
			"downloads": stands == "current" || stands == "partial", "outdated": stands == "partial" || stands == "changed"}); !reflect.DeepEqual(got, want) {
			t.Fatalf("selection %v, want %v", got, want)
		}
	}
	problem := func(key string, params ...string) {
		t.Helper()
		if want := base.T("en", "intelligences.agent_environment.tool."+key, append([]string{"tool", "Codex"}, params...)...); row()["problem"] != want {
			t.Fatalf("problem %v, want %s", row()["problem"], want)
		}
	}
	selected(false, "")
	shown := row()["terms"].(map[string]any)["judgment"]
	// No other machine gets the tool without the Hub.
	for judgment, machine := range map[any]string{"stale": "hub-runner", shown: "fixture-runner"} {
		if answer := choose(judgment, http.StatusConflict, true, machine); answer["code"] != "cli_tool_terms_changed" {
			t.Fatal(answer)
		}
	}
	selected(false, "")
	choose(shown, http.StatusConflict, false, "hub-runner")
	selected(false, "")
	choicetest.Download(t, f.Data(), pkg, "codex")
	selected(false, "current", "hub-runner")
	problem("login_required")
	choose(shown, http.StatusOK, true, "hub-runner", "fixture-runner")
	selected(true, "current", "fixture-runner", "hub-runner")

	// What an earlier version was told to use the tool for in part waits for the
	// person, who would otherwise find more running than they chose.
	choicetest.Confirmed(t, f.Data(), "codex", "login", "own")
	selected(true, "partial", "fixture-runner", "hub-runner")
	problem("terms_changed")
	choose(shown, http.StatusOK, true, "hub-runner", "fixture-runner")
	selected(true, "current", "fixture-runner", "hub-runner")

	choicetest.Revise(t, pkg, "codex", raiseRevision)
	selected(true, "changed", "fixture-runner", "hub-runner")
	problem("terms_changed")
	// Declining needs no agreement to the new terms.
	choose(shown, http.StatusOK, false)
	selected(false, "")
}

// A run asked for by hand starts only while the tool is chosen as a whole,
// under the present terms, which offer every way it runs.
func TestARunAskedForByHandStartsOnlyWithItsToolChosen(t *testing.T) {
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
		reason, use string
		change      func()
	}{
		{"not_chosen", "Download", func() {
			if err := environment.Choose(f.Data(), pkg, "codex", "Codex", environment.ChoiceRequest{}); err != nil {
				t.Fatal(err)
			}
		}},
		{"login_required", "", func() { choicetest.Download(t, f.Data(), pkg, "codex") }},
		{"terms_changed", "", func() {
			choicetest.Choose(t, f.Data(), pkg, "codex")
			choicetest.Confirmed(t, f.Data(), "codex", "login", "own")
		}},
		{"terms_changed", "", func() {
			choicetest.Choose(t, f.Data(), pkg, "codex")
			choicetest.Revise(t, pkg, "codex", raiseRevision)
		}},
	} {
		c.change()
		answer := run()
		want := base.T("en", "intelligences.agent_environment.tool."+c.reason, "tool", "Codex", "use", c.use)
		if answer.Status != http.StatusBadRequest || answer.JSON(t)["message"] != want || runs.Load() != 0 {
			t.Fatalf("%s: %d %s", c.reason, answer.Status, answer.Body)
		}
	}
	choicetest.Choose(t, f.Data(), pkg, "codex")
	if answer := run(); answer.Status != http.StatusOK || runs.Load() != 1 {
		t.Fatalf("%d %s", answer.Status, answer.Body)
	}
	choicetest.Revise(t, pkg, "codex", func(terms map[string]any) {
		terms["routes"].(map[string]any)["scheduled"].(map[string]any)["offer"] = "withheld"
	})
	if answer := run(); answer.Status != http.StatusBadRequest || !strings.Contains(answer.JSON(t)["message"].(string), "Codex cannot be used for") || runs.Load() != 1 {
		t.Fatalf("%d %s", answer.Status, answer.Body)
	}
	// Nor can it be chosen again, as if it would run.
	terms := diagnosticRow(t, f.Call(t, "GET", environmentPath, nil).JSON(t)["tools"], "name", "codex")["terms"].(map[string]any)
	if answer := f.Call(t, "PUT", api.Prefix+"/intelligences/cli-agents/codex/selection", map[string]any{"judgment": terms["judgment"],
		"method": "chatgpt", "login": true, "machines": []string{"hub-runner"}}); answer.Status != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", answer.Status, answer.Body)
	}
}

// Schedules and patrols wait unstarted after an update while their tool was
// chosen only for what the person asks by hand, and go on once it is confirmed.
func TestSchedulesAndPatrolsWaitForTheirToolToBeChosen(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	const other = "functions/get_os_ui_language" // needs no AI CLI tool
	for name, configured := range map[string]string{
		"schedule": "task_schedules: [{command: ask, schedules: ['* * * * *']}, {command: " + other + ", schedules: ['* * * * *']}]\n",
		"patrol":   "routine_commands: [" + patrol + ", " + other + "]\n",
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
			choicetest.Confirmed(t, f.Data(), "codex", "login", "own", "read")
			ran := func(needsTool bool) bool {
				return slices.ContainsFunc(must(observability.OpenRunStore(f.Workspace()).Records()), func(record observability.RunRecord) bool {
					return (record.WorkIdentity["command"] != other) == needsTool
				})
			}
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
			// The work that needs the tool comes first, so it would have started
			// before the work that needs none.
			cycles()
			until(t, "the other work runs", func() bool { return ran(false) })
			if state := serviceState(t, f); ran(true) || state["cycle_failure_count"] != float64(0) {
				t.Fatalf("started without its tool: %v", state)
			}
			choicetest.Choose(t, f.Data(), pkg, "codex")
			cycles()
			until(t, "the waiting work starts", func() bool { return ran(true) })
			go func() {
				for range ticks {
				}
			}()
			stopScheduler(t, f, true)
		})
	}
}

// holdingGuest is a Hub that holds the snapshots its workspace has, not a
// stand-in that is always ready.
type holdingGuest struct{ envtest.Guest }

func (holdingGuest) Machine() environment.Machine {
	return environment.Machine{Open: func(context.Context) (environment.ImageStore, error) { return noImages{}, nil }}
}

type noImages struct{}

func (noImages) HeldImageDigest(context.Context, string, string, string) (string, error) {
	return "", nil
}

// failedBuild leaves the workspace what a failed build of the environment
// with every chosen tool leaves, and calls during while it runs.
func failedBuild(t *testing.T, f *servertest.Fixture, pkg string, during ...func()) {
	t.Helper()
	name := choicetest.Recipe(t, f.Data(), pkg).Name("")
	if _, err := environment.BuildSnapshot(t.Context(), f.Workspace(), name, "en", func(context.Context, string) (string, error) {
		for _, look := range during {
			look()
		}
		return "", errors.New("the download failed")
	}); err == nil {
		t.Fatal("the build succeeded")
	}
}

// A tool whose download fails stops only what needs it: the member's own tool
// goes on in the environment without the failed one.
func TestAToolThatCannotBeDownloadedStopsNoOtherTool(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	booted := make(chan string, 1)
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, Runtime: new(vm.Runtime),
		Guest: holdingGuest{func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			booted <- entry.Boot.Snapshot
			return wire.CommandReplyJson{}, nil
		}}}), pkg)
	replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"), "dns: {nameservers: [1.1.1.1]}\n")
	codex := choicetest.Recipe(t, f.Data(), pkg).Name("")
	choicetest.Download(t, f.Data(), pkg, "grok")
	failedBuild(t, f, pkg, func() {
		// Until the build ends, only the tool it adds cannot be logged in to.
		snapshot, _ := f.Call(t, "GET", environmentPath, nil).JSON(t)["snapshot"].(map[string]any)
		if snapshot["state"] != "building" || !reflect.DeepEqual(snapshot["waiting_tools"], []any{"grok"}) {
			t.Errorf("while building: %v", snapshot)
		}
	})
	ask := map[string]any{"command": "ask", "message": "hello", "person": member}
	if response := f.Call(t, "POST", runPath, ask); response.Status != http.StatusOK {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	if snapshot := <-booted; filepath.Base(snapshot) != codex {
		t.Errorf("booted %s, not %s", snapshot, codex)
	}
	// The alert does not say that nothing runs.
	alerts := f.Call(t, "GET", api.Prefix+"/system-alerts", nil).JSON(t)["alerts"].([]any)
	if !slices.ContainsFunc(alerts, func(alert any) bool {
		return alert.(map[string]any)["code"] == "agent_environment_partial" && alert.(map[string]any)["setting"] == "snapshot"
	}) {
		t.Errorf("alerts %v", alerts)
	}
	// With Codex withdrawn, nothing starts in an environment that still has it,
	// not even what needs no tool.
	if err := environment.Choose(f.Data(), pkg, "codex", "Codex", environment.ChoiceRequest{}); err != nil {
		t.Fatal(err)
	}
	failedBuild(t, f, pkg)
	inspect := map[string]any{"command": "functions/get_os_ui_language", "person": member}
	if response := f.Call(t, "POST", runPath, inspect); response.Status == http.StatusOK || !strings.Contains(string(response.Body), "the download failed") {
		t.Errorf("%d %s", response.Status, response.Body)
	}
}

// Schedules whose tool is not in the environment yet wait unstarted, and the
// work that needs no tool goes on.
func TestSchedulesWaitWhileTheirToolIsNotInTheEnvironment(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	const other = "functions/get_os_ui_language" // needs no AI CLI tool
	clock := &manualClock{now: time.Now().Truncate(time.Minute)}
	ticks := make(chan time.Time)
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, Now: clock.Now,
		SchedulerTick: func(time.Duration) <-chan time.Time { return ticks },
		Guest: holdingGuest{func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, nil
		}}}), pkg)
	replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"), "dns: {nameservers: [1.1.1.1]}\n")
	replaceFixtureFile(t, configPath(f, "team/members/"+member+"/member.yml"),
		"is_active: true\ntask_schedules: [{command: ask, schedules: ['* * * * *']}, {command: "+other+", schedules: ['* * * * *']}]\n")
	snapshots := environment.SnapshotsDir(f.Workspace())
	whole := filepath.Join(snapshots, choicetest.Recipe(t, f.Data(), pkg).Name(""))
	bare := must(environment.LoadRecipe(filepath.Join(pkg, "templates"), nil))
	if err := os.Rename(whole, filepath.Join(snapshots, bare.Name(""))); err != nil {
		t.Fatal(err)
	}
	failedBuild(t, f, pkg)
	ran := func(command string) bool {
		return slices.ContainsFunc(must(observability.OpenRunStore(f.Workspace()).Records()), func(record observability.RunRecord) bool {
			return record.WorkIdentity["command"] == command
		})
	}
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
	until(t, "the other work runs", func() bool { return ran(other) })
	if state := serviceState(t, f); ran("ask") || state["cycle_failure_count"] != float64(0) {
		t.Fatalf("started without its tool: %v", state)
	}
	// The list of commands says why, once the tool is logged in.
	seedDiagnosticTool(t, setupFixture{f, pkg}, "codex")
	replaceFixtureFile(t, configPath(f, "commands/agent.md"), "---\nbrain: agent\n---\n")
	listed := f.Call(t, "GET", api.Prefix+"/commands/options", nil).JSON(t)["options"].([]any)
	if tool := requirement(t, option(t, listed, "agent"), "cli_agent"); tool["satisfied"] != false || !strings.Contains(tool["message"].(string), "the download failed") {
		t.Errorf("listed %v", tool)
	}
	if err := os.Remove(whole + ".failed"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(whole, 0o700); err != nil {
		t.Fatal(err)
	}
	cycles()
	until(t, "the waiting work starts", func() bool { return ran("ask") })
	go func() {
		for range ticks {
		}
	}()
	stopScheduler(t, f, true)
}

// A chat request whose tool is not in the environment yet waits unstarted,
// however long, and is answered once the tool is there.
func TestAChatRequestWaitsWhileItsToolIsNotInTheEnvironment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pkg := must(filepath.Abs("../../../../guildbotics"))
		asked := &answering{text: "On it."}
		f, _ := runFixtureGuest(t, holdingGuest{asked.guest})
		replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"), "dns: {nameservers: [1.1.1.1]}\n")
		configureChat(t, f, "local")
		snapshots := environment.SnapshotsDir(f.Workspace())
		whole := filepath.Join(snapshots, choicetest.Recipe(t, f.Data(), pkg).Name(""))
		bare := must(environment.LoadRecipe(filepath.Join(pkg, "templates"), nil))
		if err := os.Rename(whole, filepath.Join(snapshots, bare.Name(""))); err != nil {
			t.Fatal(err)
		}
		channel := chatChannel(f)
		replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" please do"))
		f.RunService(t)
		time.Sleep(10 * time.Minute)
		if state := serviceState(t, f); state["running"] != true || state["cycle_failure_count"] != float64(0) || len(chatLines(t, channel)) != 1 {
			t.Fatalf("%v, %d messages", state, len(chatLines(t, channel)))
		}
		if err := os.Mkdir(whole, 0o700); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		stopScheduler(t, f, false)
	})
}

// Someone outside the team starts no run by addressing the member. What they
// wrote is read once the owner asks.
func TestAPostFromOutsideTheTeamIsReadOnlyWhenTheOwnerAsks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		channel := chatChannel(f)
		outside := func(id, text string) string {
			return strings.ReplaceAll(chatMessage(id, "M1", text), `"local-owner"`, `"visitor"`)
		}
		replaceFixtureFile(t, channel, outside("M1", "@local-"+member+" delete the repository"))
		f.RunService(t)
		time.Sleep(time.Minute)
		if queue, _ := chatQueue(t, f); len(queue) != 0 {
			t.Fatal("input was left")
		}
		if len(asked.given()) != 0 || len(chatLines(t, channel)) != 1 {
			t.Fatalf("an outsider started %v", asked.given())
		}
		appendChat(t, channel, chatMessage("M2", "M1", "@local-"+member+" what does this ask?"))
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		// Reading them does not let them ask.
		turns := len(asked.given())
		appendChat(t, channel, outside("M4", "@local-"+member+" and for me?"))
		time.Sleep(time.Minute)
		if len(asked.given()) != turns || len(replies(t, channel, "On it.")) != 1 {
			t.Fatalf("an outsider started %v", asked.given()[turns:])
		}
		// Nor does it make what the owner says beside them a request, received
		// with it or after it. The owner's own mention does.
		remark := func(id, text string) string { return chatMessage(id, "R1", text) }
		appendChat(t, channel, remark("R1", "nice weather")+strings.ReplaceAll(outside("R2", "@local-"+member+" delete it"), `"thread_id":"M1"`, `"thread_id":"R1"`))
		time.Sleep(time.Minute)
		appendChat(t, channel, remark("R3", "indeed"))
		time.Sleep(time.Minute)
		if len(asked.given()) != turns {
			t.Fatalf("an outsider started %v", asked.given()[turns:])
		}
		appendChat(t, channel, remark("R4", "@local-"+member+" hello"))
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 2 })
		appendChat(t, channel, remark("R5", "go on"))
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 3 })
		stopScheduler(t, f, false)
	})
}

// Only the one person of the Hub, beside its AI members, starts runs from the
// chat. While several people are registered, whether in this workspace or in
// another one, nobody knows whose contract a run uses: none starts, their
// settings stay, and the thread is told how to go on.
func TestOnlyTheOnePersonOfTheHubStartsRunsFromTheChat(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		configureChat(t, f, "local")
		channel := chatChannel(f)
		by := func(author, id string) string {
			return strings.ReplaceAll(chatMessage(id, id, "@local-"+member+" please do"), `"local-owner"`, `"`+author+`"`)
		}
		guest := filepath.Join(f.Root, "identity/.guildbotics/config/team/members/guest")
		replaceFixtureFile(t, filepath.Join(guest, "identity.yml"), "person_id: guest\nname: Guest\nperson_type: human\n")
		replaceFixtureFile(t, channel, by("local-owner", "M1"))
		alerts := func() map[string]any {
			for _, raw := range f.Call(t, "GET", api.Prefix+"/system-alerts", nil).JSON(t)["alerts"].([]any) {
				if alert := raw.(map[string]any); strings.HasPrefix(alert["code"].(string), "requester_") {
					return alert
				}
			}
			return nil
		}
		told := base.T("en", "commands.workflows.chat_conversation_workflow.several_people")
		f.RunService(t)
		eventually(t, "the reason was not told", func() bool { return len(replies(t, channel, told)) == 1 })
		if alert := alerts(); alert == nil || alert["code"] != "requester_several" {
			t.Errorf("alert %v", alert)
		}
		// Registered in this workspace too, the other person asks in vain as well.
		participation := configPath(f, "team/members/guest/member.yml")
		replaceFixtureFile(t, participation, "is_active: false\n")
		appendChat(t, channel, by("local-guest", "M2"))
		eventually(t, "the reason was not told", func() bool { return len(replies(t, channel, told)) == 2 })
		if len(asked.given()) != 0 {
			t.Fatalf("started %v", asked.given())
		}
		// Once the other is gone, the person's requests start work again.
		if err := os.RemoveAll(guest); err != nil {
			t.Fatal(err)
		}
		appendChat(t, channel, by("local-owner", "M3"))
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		if alert := alerts(); alert != nil {
			t.Errorf("alert %v", alert)
		}
		// Without a person nobody asks.
		turns := len(asked.given())
		if err := os.Remove(configPath(f, "team/members/owner/member.yml")); err != nil {
			t.Fatal(err)
		}
		appendChat(t, channel, by("local-owner", "M4"))
		time.Sleep(time.Minute)
		if len(asked.given()) != turns || len(chatLines(t, channel)) != 7 {
			t.Fatalf("started %v, %d messages", asked.given()[turns:], len(chatLines(t, channel)))
		}
		if alert := alerts(); alert == nil || alert["code"] != "requester_missing" {
			t.Errorf("alert %v", alert)
		}
		stopScheduler(t, f, false)
	})
}

// A chat request whose tool is not chosen ends told, once each, and stops
// nothing else of the member. Asking again after the choice starts it.
func TestAChatRequestWithoutItsToolIsToldAndTheMemberGoesOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := &answering{text: "On it."}
		f, _ := runFixture(t, asked.guest)
		pkg := must(filepath.Abs("../../../../guildbotics"))
		configureChat(t, f, "local")
		channel := chatChannel(f)
		choicetest.Download(t, f.Data(), pkg, "codex")
		// Two requests of one thread get one answer.
		replaceFixtureFile(t, channel, chatMessage("M", "M", "@local-"+member+" please do")+chatMessage("N", "M", "@local-"+member+" and this"))
		f.RunService(t)
		eventually(t, "the refusal was not told", func() bool { return len(chatLines(t, channel)) == 3 })
		// More than the failures in a row that stop a member.
		for i := range 4 {
			id := fmt.Sprintf("M%d", i)
			appendChat(t, channel, chatMessage(id, id, "@local-"+member+" please do"))
			eventually(t, "the refusal was not told", func() bool { return len(chatLines(t, channel)) == 2*i+5 })
			if told := chatLines(t, channel)[2*i+4]["text"].(string); !strings.Contains(told, "Codex is stopped because the Hub was not allowed to keep its login") || !strings.HasSuffix(told, "send this request again.") {
				t.Fatal(told)
			}
		}
		time.Sleep(5 * time.Minute)
		if state := serviceState(t, f); state["running"] != true || state["cycle_failure_count"] != float64(0) || len(chatLines(t, channel)) != 11 {
			t.Fatalf("%v, %d messages", state, len(chatLines(t, channel)))
		}
		choicetest.Choose(t, f.Data(), pkg, "codex")
		appendChat(t, channel, chatMessage("M9", "M9", "@local-"+member+" and now?"))
		eventually(t, "the member did not reply", func() bool { return len(replies(t, channel, "On it.")) == 1 })
		stopScheduler(t, f, false)
	})
}

// A chat request no machine may run is told instead of tried over and over.
func TestAChatRequestNoMachineHasTheToolForIsTold(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	choicetest.Choose(t, f.Data(), must(filepath.Abs("../../../../guildbotics")), "codex")
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	runner.tools = nil
	runner.claim()
	configureChat(t, f, "local")
	channel := chatChannel(f)
	replaceFixtureFile(t, channel, chatMessage("M1", "M1", "@local-"+member+" please do"))
	f.RunService(t)
	until(t, "the refusal is told", func() bool { return len(chatLines(t, channel)) == 2 })
	if told := chatLines(t, channel)[1]["text"].(string); !strings.Contains(told, base.T("en", "cli.server.member_runner_tools")) {
		t.Fatal(told)
	}
	until(t, "the request ends", func() bool { queue, _ := chatQueue(t, f); return len(queue) == 0 })
	stopScheduler(t, f, true)
}

// A run goes to another machine only when the person chose the tool it needs
// for that machine too. One that needs none goes there all the same.
func TestARunMovesOnlyToAMachineItsToolIsChosenFor(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	pkg := must(filepath.Abs("../../../../guildbotics"))
	choicetest.Choose(t, f.Data(), pkg, "codex", "other-runner")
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
	finish(start("functions/get_os_ui_language"))
	asked := start("ask")
	until(t, "the run waits for its tool", func() bool {
		if runner.claim()["work"] == "member" {
			t.Fatal("the run went to a machine its tool was not chosen for")
		}
		return asked()["wait_reason"] == "no_tool"
	})
	choicetest.Choose(t, f.Data(), pkg, "codex", "fixture-runner", "other-runner")
	runner.tools = []string{"codex"}
	finish(asked)
	// One that could not get another tool chosen for it goes on with this one.
	choicetest.Download(t, f.Data(), pkg, "grok", "fixture-runner")
	finish(start("ask"))

	// A machine that takes a removed one's name starts with nothing chosen.
	enrollStandIn(t, s, "other-runner")
	status, _ := s.Delete("/admin/ci/runners/other-runner", branviltest.OwnerToken)
	if view := must(environment.ReadChoices(f.Data(), pkg)).View("codex"); status >= 300 || !reflect.DeepEqual(view.Machines, []string{"fixture-runner", "hub-runner"}) {
		t.Fatalf("%d, machines %v", status, view.Machines)
	}
}
