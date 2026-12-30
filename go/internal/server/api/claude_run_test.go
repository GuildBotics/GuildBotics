package api_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

const claudeState = "intelligences.agent_environment.claude.state."

// claudeMember has the member work with Claude Code, chosen on machines.
func claudeMember(t *testing.T, f *servertest.Fixture, machines ...string) (pkg string) {
	t.Helper()
	pkg = must(filepath.Abs("../../../../guildbotics"))
	replaceFixtureFile(t, configPath(f, "intelligences/cli_agent_mapping.yml"), "default: cli_agents/claude/default.yml\n")
	chooseClaudeOn(t, f, pkg, machines...)
	return pkg
}

// chooseClaudeOn has the person choose Claude Code on machines, and on no
// other; for none they take their choice back.
func chooseClaudeOn(t *testing.T, f *servertest.Fixture, pkg string, machines ...string) {
	t.Helper()
	request := must(environment.ReadChoices(f.Data(), pkg)).Offered("claude")
	request.Machines = machines
	if err := environment.Choose(f.Data(), pkg, "claude", "Claude Code", request); err != nil {
		t.Fatal(err)
	}
}

// asked is one of the person's requests to the member, as they read it.
func asked(t *testing.T, f *servertest.Fixture) (receipt func() map[string]any) {
	t.Helper()
	id := receiptID(f)
	if response := f.Call(t, "POST", runPath, map[string]any{"command": "ask", "message": "hello", "person": member, "request_id": id}); response.Status != http.StatusOK {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	return func() map[string]any { return f.Call(t, "GET", api.Prefix+"/commands/runs/"+id, nil).JSON(t) }
}

// queued waits until a run waits for a machine.
func queued(t *testing.T, f *servertest.Fixture) {
	t.Helper()
	until(t, "a run waits for a machine", func() bool {
		runs := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)["active_works"].([]any)
		return slices.ContainsFunc(runs, func(run any) bool { return run.(map[string]any)["waiting_for_capacity"] == true })
	})
}

// Claude Code works only on a machine the person chose for it and signed in
// on; the others are never given its work. With none ready
// the request ends with what to do on each machine.
func TestClaudeCodeWorksOnlyWhereThePersonSignedIn(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	pkg := claudeMember(t, f, "fixture-runner", "other-runner")
	remoteRunners(t, s)
	// The one not chosen would be preferred: it has the most free slots.
	for name, slots := range map[string]uint32{"fixture-runner": 2, "third-runner": 3} {
		limits := s.Service.App.CISettings().Limits()
		limits.MaxMemberRuns = slots
		if err := s.Service.App.CISettings().SetLimits(name, limits); err != nil {
			t.Fatal(err)
		}
	}
	first, second := enrollStandIn(t, s, "fixture-runner"), enrollStandIn(t, s, "other-runner")
	unchosen := enrollStandIn(t, s, "third-runner")
	if err := s.Service.App.CISettings().SetMemberRunsEnabled("third-runner", true); err != nil {
		t.Fatal(err)
	}
	login := func(state environment.ClaudeState, id string) *ci.ClaudeLogin {
		return &ci.ClaudeLogin{Contract: "claude-ai", State: string(state), ID: id, Disk: "disk"}
	}
	first.claude, second.claude = login(environment.ClaudeSignedOut, "one"), login(environment.ClaudeNotSetUp, "")
	unchosen.claude = login(environment.ClaudeReady, "one")
	report := func() {
		t.Helper()
		for _, runner := range []standIn{first, second, unchosen} {
			if claimed := runner.claim(); claimed["work"] == "member" {
				t.Fatalf("given to a machine that is not ready: %v", claimed)
			}
		}
	}
	refusal := func(want ...string) {
		t.Helper()
		receipt := asked(t, f)
		until(t, "the request ends", func() bool { report(); return receipt()["state"] == "finished" })
		for _, part := range want {
			if answer := fmt.Sprint(receipt()); !strings.Contains(answer, part) {
				t.Fatalf("no %q in %s", part, answer)
			}
		}
	}
	report()
	refusal("- fixture-runner: "+environment.ClaudeSignedOut.Text("en"), "- other-runner: "+environment.ClaudeNotSetUp.Text("en"))
	// The runs of another contract than the one chosen are not the person's to
	// charge here.
	first.claude = &ci.ClaudeLogin{Contract: "api-key", State: string(environment.ClaudeReady), ID: "two"}
	report()
	refusal("- fixture-runner: " + environment.ClaudeNotSetUp.Text("en"))
	// Its environment could not be prepared: the request does not wait for it.
	first.claude, first.unprepared = login(environment.ClaudePreparing, "three"), true
	report()
	refusal("- fixture-runner: " + environment.ClaudePreparing.Text("en"))
	// The screen leaves such a machine to the placement: the environment that
	// the work needs may be there, or on its way.
	greet := configPath(f, "commands/greet.md")
	replaceFixtureFile(t, greet, "---\nbrain: agent\n---\nHi.\n")
	screen := f.Call(t, "GET", api.Prefix+"/commands/files/"+config.CommandFileID("greet.md")+"/execution-status?expected_revision="+
		config.CommandFileRevision(must(os.ReadFile(greet)))+"&person="+member, nil)
	if requirement(t, screen.JSON(t), "cli_agent")["satisfied"] != true {
		t.Fatalf("the screen refuses: %s", screen.Body)
	}

	first.claude, first.unprepared = login(environment.ClaudeReady, "three"), false
	report()
	running := asked(t, f)
	queued(t, f)
	for range 3 {
		if claimed := unchosen.claim(); claimed["work"] == "member" {
			t.Fatal("given to a machine that is not chosen")
		}
	}
	relay, plan, _ := first.connect(first.claimMemberRun())
	if plan.Claude == nil || plan.Claude.Contract != "claude-ai" || plan.Claude.Conversations == "" || plan.Slots == 0 {
		t.Fatalf("the plan's Claude Code %+v", plan.Claude)
	}
	for _, name := range plan.Env {
		if strings.HasPrefix(name[0], "ANTHROPIC_") || strings.HasPrefix(name[0], "CLAUDE_") {
			t.Fatalf("lent %s", name[0])
		}
	}
	// Its conversation goes on from the disk that machine keeps it on.
	guest := environment.Entry{}
	guest.Process.Env = map[string]string{}
	for _, name := range plan.Env {
		guest.Process.Env[name[0]] = name[1]
	}
	facts := must(envtest.Facts(guest))
	key := map[string]any{"person_id": member, "work_kind": facts.WorkKind, "work_identity": facts.WorkIdentity, "adapter": "claude"}
	resolve := map[string]any{"key": key, "policy": "auto", "model": ""}
	record := map[string]any{"key": key, "healthy": true, "provider_session_id": "session-1"}
	if status, answer, err := hostCall(t.Context(), guest, "save", map[string]any{"record": record}); err != nil || status != http.StatusOK {
		t.Fatalf("%d %v %v", status, answer, err)
	}
	if _, answer, err := hostCall(t.Context(), guest, "resolve", resolve); err != nil || !strings.Contains(fmt.Sprint(answer), "session-1") {
		t.Fatalf("the conversation on its machine: %v %v", answer, err)
	}
	parallel := asked(t, f)
	other, secondPlan, _ := first.connect(first.claimMemberRun())
	if secondPlan.Claude == nil || secondPlan.Slots != 2 || secondPlan.Claude.Conversations != plan.Claude.Conversations {
		t.Fatal("the two runs do not share the member's conversations")
	}
	waiting := asked(t, f)
	queued(t, f)
	for range 3 {
		if claimed := first.claim(); claimed["work"] == "member" {
			t.Fatal("three runs on two slots")
		}
	}
	first.finish(relay)
	until(t, "the run ends", func() bool { return running()["state"] == "finished" })
	relay, _, _ = first.connect(first.claimMemberRun())
	first.finish(other)
	until(t, "the parallel run ends", func() bool { return parallel()["state"] == "finished" })
	first.finish(relay)
	until(t, "the third run ends", func() bool { return waiting()["state"] == "finished" })

	// A choice taken back holds for work that waits already.
	busy := asked(t, f)
	relay, _, _ = first.connect(first.claimMemberRun())
	waiting = asked(t, f)
	queued(t, f)
	chooseClaudeOn(t, f, pkg, "other-runner")
	first.finish(relay)
	until(t, "the run ends", func() bool { return busy()["state"] == "finished" })
	until(t, "the request ends", func() bool { report(); return waiting()["state"] == "finished" })
	if answer := fmt.Sprint(waiting()); strings.Contains(answer, "fixture-runner") || !strings.Contains(answer, "other-runner") {
		t.Fatalf("answered %s", answer)
	}
}

// Work whose contract reached its limit is tried again on another machine of
// the same contract: neither a machine signed in to another one nor the key of
// the ordinary models takes over.
func TestALimitOfClaudeCodeNeverChangesWhoPays(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	claudeMember(t, f, "fixture-runner", "other-runner", "third-runner")
	remoteRunners(t, s)
	configureChat(t, f, "local")
	const key = "synthetic-model-key"
	device := config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}
	secrets := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()), config.WorkspaceScope, device))
	if err := secrets.Set("ANTHROPIC_API_KEY", key); err != nil {
		t.Fatal(err)
	}
	limited, next, elsewhere := enrollStandIn(t, s, "fixture-runner"), enrollStandIn(t, s, "other-runner"), enrollStandIn(t, s, "third-runner")
	if err := s.Service.App.CISettings().SetMemberRunsEnabled("third-runner", true); err != nil {
		t.Fatal(err)
	}
	limited.claude = &ci.ClaudeLogin{Contract: "claude-ai", State: string(environment.ClaudeReady), ID: "one", Disk: "one"}
	next.claude = &ci.ClaudeLogin{Contract: "claude-ai", State: string(environment.ClaudeReady), ID: "two", Disk: "two"}
	elsewhere.claude = &ci.ClaudeLogin{Contract: "api-key", State: string(environment.ClaudeReady), ID: "three", Disk: "three"}
	charged := func(runner standIn) *memberrun.Relay {
		t.Helper()
		relay, plan, files := runner.connect(runner.claimMemberRun())
		if plan.Claude == nil || plan.Claude.Contract != "claude-ai" {
			t.Fatalf("runs %+v", plan.Claude)
		}
		given := string(must(json.Marshal(plan)))
		if strings.Contains(given, key) || strings.Contains(given, "ANTHROPIC_") || bytes.Contains(files, []byte(key)) {
			t.Fatalf("given the key of the ordinary models: %s", given)
		}
		return relay
	}
	replaceFixtureFile(t, chatChannel(f), chatMessage("M1", "M1", "@local-"+member+" can you look?"))
	f.RunService(t)
	defer stopScheduler(t, f, true)
	relay := charged(limited)
	details := wire.CommandReplyJsonFailureCliAgentResult{
		"error_category": jsontext.Value(`"rate_limited"`),
		"error_details":  jsontext.Value(fmt.Sprintf(`{"retry_after_at":%q}`, base.FormatRFC3339(time.Now().Add(2*time.Second).UTC()))),
	}
	limited.finishWithReply(relay, nil, wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{
		Type: "CliAgentExecutionError", Message: "synthetic limit", CliAgentResult: &details}})
	eventually(t, "the work does not wait for the reset", func() bool {
		queue, _ := chatQueue(t, f)
		return len(queue) == 1 && queue[0]["last_error_category"] == "rate_limited"
	})
	queued(t, f)
	for range 3 {
		if claimed := elsewhere.claim(); claimed["work"] == "member" {
			t.Fatal("given to a machine of another contract")
		}
	}
	next.finish(charged(next))
}

// signedIn is the login of Claude Code on the Hub as the person's last sign-in
// there left it.
func signedIn(t *testing.T, f *servertest.Fixture, state environment.ClaudeState, id string) {
	t.Helper()
	data := must(json.Marshal(environment.ClaudeLogin{Contract: "claude-ai", State: state, ID: id, Disk: "disk"}))
	replaceFixtureFile(t, filepath.Join(f.Data(), "msb", "claude-login.json"), string(data))
}

// On the Hub, a turn of Claude Code is lent no login, and asks again whether
// the person still allows it. A login its provider refuses takes no more work
// until the person signs in again.
func TestClaudeCodeOnTheHubSignsInByItself(t *testing.T) {
	t.Parallel()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	var entries []environment.Entry
	turn := func(environment.Entry) {}
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Package: pkg, MemberRuns: true,
		Guest: holdingGuest{func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
			entries = append(entries, e)
			turn(e)
			return wire.CommandReplyJson{}, nil
		}}}), pkg)
	claudeMember(t, f, memberruns.HubRunner)
	run := func(want string) {
		t.Helper()
		started := len(entries)
		answer := f.Call(t, "POST", runPath, map[string]any{"command": "ask", "message": "hello", "person": member})
		if want == "" {
			if answer.Status != http.StatusOK || len(entries) != started+1 {
				t.Fatalf("%d %s", answer.Status, answer.Body)
			}
		} else if message := fmt.Sprint(answer.JSON(t)["message"]); answer.Status == http.StatusOK || !strings.Contains(message, want) || len(entries) != started {
			t.Fatalf("want %q, answered %d %s", want, answer.Status, answer.Body)
		}
	}
	state := func(name string) string { return "- hub-runner: " + base.T("en", claudeState+name) }
	run(state("not_set_up"))
	signedIn(t, f, environment.ClaudeReady, "one")
	const credential = "synthetic-credential"
	disk := filepath.Join(f.Data(), "msb", "volumes", "gb-claude-fixture", ".credentials.json")
	replaceFixtureFile(t, disk, credential)
	run(state("preparing"))
	recipe := must(environment.ClaudeRecipe(filepath.Join(pkg, "templates")))
	if err := os.MkdirAll(filepath.Join(environment.ClaudeSnapshotsDir(filepath.Join(f.Data(), "msb")), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	call := func(e environment.Entry, name string, args map[string]any) (int, map[string]any) {
		status, answer, err := hostCall(t.Context(), e, name, args)
		if err != nil {
			t.Error(err)
		}
		return status, answer
	}
	begin := map[string]any{"tool": "claude", "cwd": ""}
	turn = func(e environment.Entry) {
		begin["cwd"] = e.Process.Cwd
		status, answer := call(e, "begin_turn", begin)
		begun, _ := answer["result"].(map[string]any)
		if env, _ := begun["env"].(map[string]any); status != http.StatusOK || len(env) != 1 || fmt.Sprint(begun["turn_files"]) != "map[]" {
			t.Errorf("began %d with %v", status, begun)
		}
		call(e, "end_turn", map[string]any{"turn_grant": begun["turn_grant"]})
		chooseClaudeOn(t, f, pkg)
		if status, _ := call(e, "begin_turn", begin); status == http.StatusOK {
			t.Error("a turn began after the choice was taken back")
		}
		chooseClaudeOn(t, f, pkg, memberruns.HubRunner)
		if status, _ := call(e, "record", map[string]any{"entries": []any{map[string]any{"type": "credential", "span": nil, "tool": "claude", "failed": true}}}); status != http.StatusOK {
			t.Errorf("the refused login: %d", status)
		}
	}
	run("")
	if entries[0].Claude == nil || len(entries[0].LentMounts) != 0 {
		t.Errorf("Claude Code %+v is lent %v", entries[0].Claude, entries[0].LentMounts)
	}
	turn = func(environment.Entry) {}
	run(state("refused"))
	signedIn(t, f, environment.ClaudeReady, "two")
	run("")

	// What the CLI keeps is in no log, record or diagnostic of those runs.
	traces := f.Call(t, "GET", api.Prefix+"/diagnostics/traces", nil)
	told := [][]byte{traces.Body}
	for _, trace := range traces.JSON(t)["traces"].([]any) {
		told = append(told, f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+fmt.Sprint(trace.(map[string]any)["trace_id"]), nil).Body)
	}
	if len(told) < 3 {
		t.Fatalf("diagnostics of %d runs", len(told)-1)
	}
	if err := filepath.WalkDir(f.Root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && path != disk {
			told = append(told, must(os.ReadFile(path)))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, text := range told {
		if bytes.Contains(text, []byte(credential)) {
			t.Errorf("the credential is in %s", text)
		}
	}

	// A login that is still there does not stand for the person's choice.
	chooseClaudeOn(t, f, pkg, "studio-runner")
	run(base.T("en", "cli.server.member_runner_tools"))
	chooseClaudeOn(t, f, pkg, memberruns.HubRunner)

	// Nothing else runs where that login is.
	choicetest.Choose(t, f.Data(), pkg, "codex")
	replaceFixtureFile(t, configPath(f, "intelligences/cli_agent_mapping.yml"), "default: cli_agents/claude/default.yml\nother: cli_agents/codex/default.yml\n")
	replaceFixtureFile(t, configPath(f, "intelligences/brain_mapping.yml"), "agent: {kind: ai_cli, cli_agent: default}\nother: {kind: ai_cli, cli_agent: other}\n")
	replaceFixtureFile(t, configPath(f, "commands/both.md"), "---\nbrain: other\ncommands:\n  - ask\n---\nhello\n")
	answer := f.Call(t, "POST", runPath, map[string]any{"command": "both", "message": "hello", "person": member})
	if want := base.T("en", "intelligences.agent_environment.claude.alone"); answer.JSON(t)["message"] != want || len(entries) != 2 {
		t.Errorf("answered %s after %d runs", answer.Body, len(entries))
	}
}

func selectUsage(t *testing.T, f *servertest.Fixture, pkg string, machines, readers []string) {
	t.Helper()
	request := must(environment.ReadChoices(f.Data(), pkg)).Offered("claude")
	request.Machines, request.UsageMachines = machines, readers
	reply := f.Call(t, "PUT", api.Prefix+"/intelligences/cli-agents/claude/selection", request)
	if reply.Status != 200 {
		t.Fatal(reply.Status, string(reply.Body))
	}
	saved := must(environment.ReadChoices(f.Data(), pkg)).View("claude")
	if !slices.Equal(saved.UsageMachines, readers) || saved.UsageMachines == nil || !slices.Equal(saved.Machines, machines) {
		t.Fatal(saved)
	}
}

func TestClaudeUsageFollowsTheChosenMachineAndContract(t *testing.T) {
	f, s, _ := memberRunFixture(t, nil)
	pkg := claudeMember(t, f, memberruns.HubRunner, "fixture-runner")
	remoteRunners(t, s)
	r := enrollStandIn(t, s, "fixture-runner")
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	r.claude = &ci.ClaudeLogin{Contract: "claude-ai", State: "ready", ID: "private-operation", Disk: "private-disk", Usage: &base.ClaudeUsage{CheckedAt: now, Windows: []base.ClaudeWindow{{Window: "session", UsedPercent: 37, ResetsAt: now.Add(time.Hour)}}}}
	read := func() string {
		t.Helper()
		r.claim()
		reply := f.Call(t, "GET", api.Prefix+"/intelligences/cli-agents/claude/usage", nil)
		if reply.Status != 200 || strings.Contains(string(reply.Body), "private") {
			t.Fatal(reply.Status, string(reply.Body))
		}
		return string(reply.Body)
	}
	if got := read(); strings.Contains(got, "fixture-runner") || !strings.Contains(got, memberruns.HubRunner) {
		t.Fatal(got)
	}
	both := []string{"fixture-runner", memberruns.HubRunner}
	selectUsage(t, f, pkg, both, both)
	got := read()
	for _, want := range []string{"fixture-runner", memberruns.HubRunner, `"used_percent":37`, "2026-12-28T10:00:00Z", "2026-12-28T11:00:00Z"} {
		if !strings.Contains(got, want) {
			t.Fatal(got)
		}
	}
	for _, state := range []string{"signed_out", "not_set_up"} {
		r.claude.State = state
		if got := read(); strings.Contains(got, "used_percent") {
			t.Fatal(got)
		}
	}
	r.claude.State = "ready"
	r.claude.Contract = "different"
	if got := read(); strings.Contains(got, "used_percent") {
		t.Fatal(got)
	}
	r.claude.Contract = "claude-ai"
	chooseClaudeOn(t, f, pkg)
	if got := read(); strings.Contains(got, "fixture-runner") {
		t.Fatal(got)
	}
}

func TestClaudeUsageRequestsRemoteReadingOnlyOnDemand(t *testing.T) {
	f, s, _ := memberRunFixture(t, nil)
	pkg := claudeMember(t, f, "fixture-runner")
	remoteRunners(t, s)
	r := enrollStandIn(t, s, "fixture-runner")
	r.claude = &ci.ClaudeLogin{Contract: "claude-ai", State: string(environment.ClaudeReady), ID: "first", Disk: "disk"}
	r.claim()
	prepare := func(want bool) {
		t.Helper()
		req := must(http.NewRequest("GET", r.base+"/member-runs/preparation", nil))
		req.Header.Set("Authorization", "Bearer "+r.token)
		resp := must(http.DefaultClient.Do(req))
		defer resp.Body.Close()
		var fields map[string]any
		if err := json.UnmarshalRead(resp.Body, &fields); err != nil || (fields["read_claude_usage"] == true) != want {
			t.Fatalf("preparation %d, request %v: %v", resp.StatusCode, fields["read_claude_usage"], err)
		}
	}
	usage := func() map[string]any { return readUsage(t, setupFixture{f, pkg}, "claude", "") }
	remote := []string{"fixture-runner"}
	invalid := must(environment.ReadChoices(f.Data(), pkg)).Offered("claude")
	invalid.Machines, invalid.UsageMachines = remote, []string{memberruns.HubRunner}
	if reply := f.Call(t, "PUT", api.Prefix+"/intelligences/cli-agents/claude/selection", invalid); reply.Status != http.StatusConflict {
		t.Fatal(reply.Status)
	}
	if got := usage(); len(got["machines"].([]any)) != 0 {
		t.Fatal(got)
	}
	prepare(false)
	selectUsage(t, f, pkg, remote, remote)
	if got := usage(); got["refreshing"] != true {
		t.Fatal(got)
	}
	selectUsage(t, f, pkg, remote, []string{})
	prepare(false)
	if got := usage(); len(got["machines"].([]any)) != 0 {
		t.Fatal(got)
	}
	selectUsage(t, f, pkg, remote, remote)
	if got := usage(); got["refreshing"] != true {
		t.Fatal(got)
	}
	prepare(true)
	prepare(false)
	r.claude.Usage = &base.ClaudeUsage{CheckedAt: time.Now(), Windows: []base.ClaudeWindow{{Window: "week", UsedPercent: 42}}}
	r.claim()
	if got := usage(); got["refreshing"] != false || diagnosticFields(t, got["machines"].([]any)[0])["usage"] == nil {
		t.Fatal(got)
	}
	prepare(false)
	r.claude.Usage.CheckedAt = time.Now().Add(-6 * time.Minute)
	r.claude.UsageFailedAt = time.Now()
	r.claim()
	if got := usage(); diagnosticFields(t, got["machines"].([]any)[0])["reason"] != "readFailed" {
		t.Fatal(got)
	}
	if got := usage(); got["refreshing"] != false || diagnosticFields(t, got["machines"].([]any)[0])["usage"] == nil {
		t.Fatal(got)
	}
	prepare(false)
	r.claude.UsageFailedAt = time.Now().Add(-31 * time.Second)
	r.claim()
	if got := usage(); got["refreshing"] != true || diagnosticFields(t, got["machines"].([]any)[0])["usage"] == nil {
		t.Fatal(got)
	}
	prepare(true)
	if err := s.Service.App.CISettings().SetMemberRunsEnabled("fixture-runner", false); err != nil {
		t.Fatal(err)
	}
	if got := usage(); got["refreshing"] != false {
		t.Fatal(got)
	}
	prepare(false)
	if err := s.Service.App.CISettings().SetMemberRunsEnabled("fixture-runner", true); err != nil {
		t.Fatal(err)
	}
	for _, state := range []environment.ClaudeState{environment.ClaudeSignedOut, environment.ClaudeNotSetUp, environment.ClaudeOtherContract} {
		r.claude.State = string(state)
		r.claim()
		if got := usage(); got["refreshing"] != false || diagnosticFields(t, got["machines"].([]any)[0])["usage"] != nil {
			t.Fatal(got)
		}
		prepare(false)
	}
	chooseClaudeOn(t, f, pkg, memberruns.HubRunner)
	if got := usage(); len(got["machines"].([]any)) != 1 || diagnosticFields(t, got["machines"].([]any)[0])["machine"] != memberruns.HubRunner {
		t.Fatal(got)
	}
	prepare(false)
}

func TestClaudeUsageKeepsReadersWhenTermsChange(t *testing.T) {
	pkg := toolPackage(t)
	f := newSetupFixture(t, servertest.Options{Package: pkg, MemberRuns: true})
	f.init(t, nil)
	selectUsage(t, f.Fixture, pkg, []string{"fixture-runner", memberruns.HubRunner}, []string{memberruns.HubRunner})
	choicetest.Revise(t, pkg, "claude", func(terms map[string]any) {
		terms["routes"].(map[string]any)["scheduled"].(map[string]any)["offer"] = "withheld"
	})
	tool := diagnosticRow(t, f.result(t, "GET", "/intelligences/agent-environment", nil, 200)["tools"], "name", "claude")
	if login := diagnosticRow(t, tool["machines"], "machine", memberruns.HubRunner); login["state"] != "not_set_up" {
		t.Fatal(login)
	}
	check := func() {
		t.Helper()
		got := readUsage(t, f, "claude", "")
		rows := got["machines"].([]any)
		if len(rows) != 1 || got["refreshing"] != false {
			t.Fatal(got)
		}
		row := diagnosticFields(t, rows[0])
		if row["machine"] != memberruns.HubRunner || row["reason"] != "outdated" || row["usage"] != nil {
			t.Fatal(row)
		}
	}

	check()
	choicetest.Revise(t, pkg, "claude", raiseRevision)
	check()
}
