package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

const helper = "fixture-helper"

// configPath is the path of the workspace's configuration file rel.
func configPath(f *servertest.Fixture, rel string) string {
	return filepath.Join(f.Workspace(), ".guildbotics", "config", filepath.FromSlash(rel))
}

// addAgent adds the agent person to the fixture's team, active or not.
func addAgent(t *testing.T, f *servertest.Fixture, person, name string, active bool) {
	t.Helper()
	replaceFixtureFile(t, configPath(f, "team/members/"+person+"/member.yml"), fmt.Sprintf("is_active: %t\n", active))
	replaceFixtureFile(t, filepath.Join(f.Root, "identity", ".guildbotics", "config", "team", "members", person, "identity.yml"),
		"person_id: "+person+"\nname: "+name+"\nperson_type: agent\n")
}

// receiptID is an ID of a receipt the fixture's server issued now.
func receiptID() string {
	return fmt.Sprintf("instance.%d.%s", commands.ReceiptTime(), uuid.NewString())
}

// pipeOf is the input the entry's command reads as piped.
func pipeOf(t *testing.T, entry environment.Entry) string {
	t.Helper()
	request, err := envtest.Request(entry)
	if err != nil {
		t.Error(err)
	}
	return request.Pipe
}

// awaitReceipt is the receipt id's state once its run has finished.
func awaitReceipt(t *testing.T, f *servertest.Fixture, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		state := f.Call(t, "GET", api.Prefix+"/commands/runs/"+id, nil).JSON(t)
		if state["state"] == "finished" {
			return state
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("receipt %s never finished", id)
	return nil
}

// diagnostics are the records of the workspace's diagnostics index of
// type kind.
func diagnostics(t *testing.T, f *servertest.Fixture, kind string) []map[string]any {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "diagnostics.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var found []map[string]any
	for line := range strings.Lines(string(text)) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["type"] == kind {
			found = append(found, record)
		}
	}
	return found
}

// traceRecords are the records of the trace id of type kind.
func traceRecords(t *testing.T, f *servertest.Fixture, id, kind string) []map[string]any {
	t.Helper()
	text := must(os.ReadFile(filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "sessions", id+".jsonl")))
	var found []map[string]any
	for line := range strings.Lines(string(text)) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["type"] == kind {
			found = append(found, record)
		}
	}
	return found
}

// A run asked under the client's ID is the server's: the client reads its
// result by the ID once it ended, however its request went; the ID never
// starts work twice, and an ID this server did not issue, or issued too
// long ago, starts none. A client's directory is checked by name before,
// and the history it did not send must be completed first.
func TestAReceiptRunsOnceAndKeepsItsResult(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	f, workspaceID := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		runs.Add(1)
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "ValueError", Message: "No input."}}, nil
	})
	f.API.StartSystemSession()
	replaceFixtureFile(t, configPath(f, "commands/functions/probe.py"), "async def main(context):\n    return 'done'\n")
	app := "Bearer " + f.AppToken(t, "Laptop")
	absent := filepath.Join(f.Root, "client-only", "absent")
	for _, c := range []struct {
		extra  map[string]any
		status int
	}{{nil, http.StatusOK}, {map[string]any{"cwd": "/host"}, http.StatusBadRequest}, {map[string]any{"input_ids": []string{"host-upload"}}, http.StatusBadRequest}} {
		body := map[string]any{"command": "functions/probe", "person": member, "preflight": true,
			"client_cwd": "/c/Users/me/repo", "expected_workspace": workspaceID}
		for key, value := range c.extra {
			body[key] = value
		}
		if response := f.Do(t, f.Request(t, "POST", runPath, body, "Authorization", app)); response.Status != c.status {
			t.Errorf("an app's preflight %v: %d %s", c.extra, response.Status, response.Body)
		}
	}
	mixed := f.Call(t, "POST", runPath, map[string]any{"command": "functions/probe", "person": member, "preflight": true,
		"cwd": f.Root, "client_cwd": absent})
	if mixed.Status != http.StatusUnprocessableEntity {
		t.Errorf("both directories: %d %s", mixed.Status, mixed.Body)
	}
	preflight := f.Call(t, "POST", runPath, map[string]any{"command": "functions/probe", "person": member, "preflight": true,
		"client_cwd": absent, "expected_workspace": workspaceID, "remotes": map[string]string{"external": "https://unavailable.invalid/repo.git"}})
	var declaration map[string]any
	if preflight.Status != http.StatusOK || json.Unmarshal([]byte(preflight.JSON(t)["output"].(string)), &declaration) != nil ||
		!reflect.DeepEqual(declaration, map[string]any{"read_only": false, "person": member, "remotes": []any{}}) {
		t.Errorf("preflight %d %s", preflight.Status, preflight.Body)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "client-only")); !os.IsNotExist(err) {
		t.Errorf("a preflight made the client's directory: %v", err)
	}
	upload := map[string]any{"directories": []any{}, "nested": []any{}, "git": nil,
		"files": []any{map[string]any{"path": "notes.txt", "executable": false, "source": map[string]any{"content": base64.StdEncoding.EncodeToString([]byte("notes"))}}}}
	id := receiptID()
	data := map[string]any{"command": "functions/probe", "person": member, "request_id": id, "expected_workspace": workspaceID,
		"client_cwd": absent, "upload": upload}
	// The history a client did not send is completed before anything is
	// kept for it.
	incremental := map[string]any{"directories": []any{}, "files": []any{}, "nested": []any{}, "git": map[string]any{
		"bundle": "", "bases": []string{"refs/remotes/origin/main"}, "object_format": "sha1", "head": "refs/heads/main",
		"refs": map[string]any{}, "index": nil, "exclude": nil, "remotes": map[string]string{"origin": "https://unavailable.invalid/repo.git"},
		"objects": map[string]any{}, "shared_indexes": map[string]any{}}}
	history := f.Call(t, "POST", runPath, map[string]any{"command": "functions/probe", "person": member, "request_id": id,
		"client_cwd": absent, "upload": incremental})
	if history.Status != http.StatusConflict || history.JSON(t)["code"] != "command_history_required" {
		t.Errorf("history: %d %s", history.Status, history.Body)
	}
	// An upload is checked before an ID is kept or anything runs.
	for _, receipt := range []bool{true, false} {
		invalid := map[string]any{"command": "functions/probe", "person": member, "client_cwd": absent,
			"upload": map[string]any{"directories": []any{}, "nested": []any{}, "git": nil,
				"files": []any{map[string]any{"path": "../invalid", "executable": false, "source": map[string]any{"content": ""}}}}}
		if receipt {
			invalid["request_id"] = id
		}
		if response := f.Call(t, "POST", runPath, invalid); response.Status != http.StatusUnprocessableEntity || response.JSON(t)["code"] != "validation_error" {
			t.Errorf("an invalid upload: %d %s", response.Status, response.Body)
		}
	}
	if missing := f.Call(t, "GET", api.Prefix+"/commands/runs/"+id, nil); missing.Status != http.StatusNotFound || runs.Load() != 0 {
		t.Fatalf("refused requests kept or ran: %d %s, %d runs", missing.Status, missing.Body, runs.Load())
	}
	// The first request goes away unread; the second is the same ID.
	ctx, cancel := context.WithCancel(t.Context())
	first := f.Request(t, "POST", runPath, data, "Authorization", "Bearer "+f.Token)
	if response, err := f.Client.Do(first.WithContext(ctx)); err == nil {
		response.Body.Close()
	}
	cancel()
	if repeated := f.Call(t, "POST", runPath, data); repeated.Status != http.StatusOK {
		t.Fatalf("repeated: %d %s", repeated.Status, repeated.Body)
	}
	result := awaitReceipt(t, f, id)
	if result["status"] != float64(http.StatusBadRequest) || result["result"].(map[string]any)["message"] != "No input." {
		t.Errorf("result %v", result)
	}
	// A run that ended, as the command's own failure, is no error of the
	// server's diagnostics.
	records, _ := f.Call(t, "GET", api.Prefix+"/diagnostics/global", nil).JSON(t)["records"].([]any)
	for _, record := range records {
		if record, _ := record.(map[string]any); record["level"] == "ERROR" {
			t.Errorf("diagnostics %v", record)
		}
	}
	if again := f.Call(t, "POST", runPath, data).JSON(t); !reflect.DeepEqual(again, result) || runs.Load() != 1 {
		t.Errorf("again %v, %d runs", again, runs.Load())
	}
	for _, other := range []string{"unknown", "restarted." + strings.TrimPrefix(receiptID(), "instance."), "instance.1." + uuid.NewString()} {
		if response := f.Call(t, "POST", runPath, map[string]any{"command": "functions/probe", "request_id": other}); response.Status != http.StatusNotFound {
			t.Errorf("%s: %d %s", other, response.Status, response.Body)
		}
	}
	if response := f.Call(t, "GET", api.Prefix+"/commands/runs/unknown", nil); response.Status != http.StatusNotFound {
		t.Errorf("an unknown result: %d", response.Status)
	}
	// A refusal once the ID is kept is the run's result.
	wrong := receiptID()
	if response := f.Call(t, "POST", runPath, map[string]any{"command": "functions/probe", "request_id": wrong, "expected_workspace": "different"}); response.Status != http.StatusOK {
		t.Fatalf("wrong workspace: %d %s", response.Status, response.Body)
	}
	if refused := awaitReceipt(t, f, wrong); refused["status"] != float64(http.StatusConflict) ||
		refused["result"].(map[string]any)["code"] != "command_workspace_changed" || runs.Load() != 1 {
		t.Errorf("wrong workspace: %v", refused)
	}
	// A store holding only runs under way takes no other ID.
	receipts := f.API.Receipts()
	for range commands.ReceiptCapacity {
		if ok, refusal := receipts.Admit(receiptID(), "instance"); !ok && refusal != nil && refusal.Code == "command_results_full" {
			break
		}
	}
	if full := f.Call(t, "POST", runPath, map[string]any{"command": "functions/probe", "request_id": receiptID()}); full.Status != http.StatusTooManyRequests ||
		full.JSON(t)["code"] != "command_results_full" || runs.Load() != 1 {
		t.Errorf("full: %d %s", full.Status, full.Body)
	}
}

// One manual run that writes holds the Hub's place until it has settled:
// another is refused with how to cancel the first, which only its own CLI
// authorization or the owner may; cancelling it leaves the other work and
// the server running, and frees the place.
func TestCancellingAWritingRunReleasesItsSlotAndLeavesOtherWorkRunning(t *testing.T) {
	t.Parallel()
	writing, reading, finished, dropped := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	f, _ := runFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		switch pipeOf(t, entry) {
		case "blocked":
			close(writing)
			<-ctx.Done()
			close(dropped)
			return wire.CommandReplyJson{}, ctx.Err()
		case "look":
			close(reading)
			<-finished
		}
		return wire.CommandReplyJson{TextOutput: "finished"}, nil
	})
	var once sync.Once
	finish := func() { once.Do(func() { close(finished) }) }
	t.Cleanup(finish)
	addAgent(t, f, helper, "Helper", true)
	replaceFixtureFile(t, configPath(f, "commands/write.md"), "---\nbrain: none\n---\n")
	replaceFixtureFile(t, configPath(f, "commands/look.md"), "---\nbrain: none\nread_only: true\n---\n")
	caller, other := "Bearer "+f.AppToken(t, "First"), "Bearer "+f.AppToken(t, "Second")
	receipt := receiptID()
	submitted := f.Do(t, f.Request(t, "POST", runPath, map[string]any{"command": "write", "message": "blocked", "person": member,
		"request_id": receipt, "client_cwd": filepath.Join(f.Root, "other-device"),
		"upload": map[string]any{"directories": []any{}, "files": []any{}, "nested": []any{}, "git": nil}}, "Authorization", caller))
	if submitted.Status != http.StatusOK {
		t.Fatalf("submitted %d %s", submitted.Status, submitted.Body)
	}
	look := make(chan servertest.Response, 1)
	go func() {
		look <- f.Call(t, "POST", runPath, map[string]any{"command": "look", "person": helper, "message": "look"})
	}()
	select {
	case <-writing:
	case <-time.After(10 * time.Second):
		t.Fatalf("the run did not start: %s", f.Call(t, "GET", api.Prefix+"/commands/runs/"+receipt, nil).Body)
	}
	<-reading
	busy := f.Call(t, "POST", runPath, map[string]any{"command": "write", "person": helper})
	body := busy.JSON(t)
	trace, _ := body["context"].(map[string]any)["trace_id"].(string)
	if busy.Status != http.StatusConflict || body["code"] != "command_already_running" || trace == "" ||
		body["message"] != base.T("en", "app_api.errors.command_already_running_with_id", "id", trace) {
		t.Fatalf("busy %d %s", busy.Status, busy.Body)
	}
	cancelPath := func(id string) string { return api.Prefix + "/commands/runs/" + id + "/cancel" }
	for _, c := range []struct {
		path, credential string
		status           int
	}{{cancelPath(trace), "", http.StatusUnauthorized}, {cancelPath(receipt), other, http.StatusForbidden}, {cancelPath(receipt), caller, http.StatusOK}} {
		var headers []string
		if c.credential != "" {
			headers = []string{"Authorization", c.credential}
		}
		response := f.Do(t, f.Request(t, "POST", c.path, nil, headers...))
		if response.Status != c.status {
			t.Fatalf("cancel %s: %d %s", c.path, response.Status, response.Body)
		}
		if c.status == http.StatusOK && response.JSON(t)["request_id"] != receipt {
			t.Errorf("cancelled %s", response.Body)
		}
		select {
		case <-dropped:
			if c.status != http.StatusOK {
				t.Fatal("cancelled by a caller who may not")
			}
		default:
			if c.status == http.StatusOK {
				t.Fatal("answered before the run let its place go")
			}
		}
	}
	if again := f.Call(t, "POST", cancelPath(trace), nil); again.Status != http.StatusNotFound || again.JSON(t)["code"] != "command_run_not_active" {
		t.Errorf("cancelled twice: %d %s", again.Status, again.Body)
	}
	record := must(observability.OpenRunStore(f.Workspace()).Read(trace))
	if record == nil || record.Status != observability.Cancelled {
		t.Errorf("record %+v", record)
	}
	select {
	case <-f.API.Work.Cancelled():
		t.Error("the server's work was cancelled")
	default:
	}
	finish()
	if next := f.Call(t, "POST", runPath, map[string]any{"command": "write", "person": helper}); next.Status != http.StatusOK {
		t.Errorf("the place stayed taken: %d %s", next.Status, next.Body)
	}
	result := awaitReceipt(t, f, receipt)["result"].(map[string]any)
	if result["code"] != "command_cancelled" || result["message"] != base.T("en", "app_api.errors.command_cancelled_by_user") || result["worktree_changes"] != nil {
		t.Errorf("result %v", result)
	}
	if looked := <-look; looked.Status != http.StatusOK || looked.JSON(t)["output"] != "finished" {
		t.Errorf("look %d %s", looked.Status, looked.Body)
	}
}

// A run refused for its member never started: no trace, but its failure is
// published and recorded with what the person may choose instead.
func TestARunRefusedForItsMemberPublishesAFailedEventWithoutATrace(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("a refused run started")
		return wire.CommandReplyJson{}, nil
	})
	replaceFixtureFile(t, configPath(f, "commands/demo.md"), "---\nbrain: none\n---\n")
	ghost := f.Call(t, "POST", runPath, map[string]any{"command": "demo", "person": "ghost"})
	if ghost.Status != http.StatusBadRequest || ghost.JSON(t)["code"] != "person_not_found" {
		t.Fatalf("ghost %d %s", ghost.Status, ghost.Body)
	}
	failed := diagnostics(t, f, "command.failed")
	if len(failed) != 1 || failed[0]["trace_id"] != nil || !reflect.DeepEqual(failed[0]["payload"], map[string]any{
		"command": "demo", "code": "person_not_found", "identifier": "ghost", "available": []any{member + " (Fixture Member)"}}) {
		t.Errorf("failed %v", failed)
	}
	// With no member active there is no default to run as.
	addAgent(t, f, helper, "Helper", false)
	replaceFixtureFile(t, configPath(f, "team/members/"+member+"/member.yml"), "is_active: false\n")
	unnamed := f.Call(t, "POST", runPath, map[string]any{"command": "demo"})
	available := []any{helper + " (Helper)", member + " (Fixture Member)"}
	listed := helper + " (Helper), " + member + " (Fixture Member)"
	if body := unnamed.JSON(t); unnamed.Status != http.StatusBadRequest || body["code"] != "person_selection_required" ||
		body["message"] != base.T("en", "app_api.errors.person_selection_required", "available", listed) ||
		!reflect.DeepEqual(body["context"], map[string]any{"available": available}) {
		t.Errorf("unnamed %d %s", unnamed.Status, unnamed.Body)
	}
	if failed := diagnostics(t, f, "command.failed"); len(failed) != 2 || !reflect.DeepEqual(failed[1]["payload"],
		map[string]any{"command": "demo", "code": "person_selection_required", "available": available}) {
		t.Errorf("failed %v", failed)
	}
	if started := diagnostics(t, f, "command.started"); len(started) != 0 {
		t.Errorf("started %v", started)
	}
}

// A run records and publishes its start and its failure, under the member
// it ran as, the team's default when it names none, and lets its place go.
func TestARunRecordsItsStartAndFailureAndReleasesItsPlace(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "ValueError", Message: "Nothing to do."}}, nil
	})
	replaceFixtureFile(t, configPath(f, "commands/demo.md"), "---\nbrain: none\n---\n")
	for _, body := range []map[string]any{{"command": "demo"}, {"command": "demo", "person": member}} {
		response := f.Call(t, "POST", runPath, body)
		answer := response.JSON(t)
		trace, _ := answer["context"].(map[string]any)["trace_id"].(string)
		if response.Status != http.StatusBadRequest || answer["code"] != "command_error" || trace == "" {
			t.Fatalf("%v: %d %s", body, response.Status, response.Body)
		}
		started, failed := traceRecords(t, f, trace, "command.started"), traceRecords(t, f, trace, "command.failed")
		if len(started) != 1 || len(failed) != 1 {
			t.Fatalf("records %v %v", started, failed)
		}
		attributes, _ := started[0]["attributes"].(map[string]any)
		if started[0]["source"] != "manual" || attributes["run.entry"] != "command" || attributes["server.instance_id"] != "instance" ||
			!reflect.DeepEqual(started[0]["payload"], map[string]any{"command": "demo", "person": member}) {
			t.Errorf("started %v", started[0])
		}
		payload, _ := failed[0]["payload"].(map[string]any)
		if payload["command"] != "demo" || payload["person"] != member || payload["error_type"] != "CommandError" ||
			payload["code"] != "" || payload["message"] != answer["message"] {
			t.Errorf("failed %v", failed[0])
		}
		summary := must(observability.OpenRunStore(f.Workspace()).Read(trace))
		if summary == nil || summary.Source != "manual" || summary.MemberID != member || summary.Status != observability.Failed {
			t.Errorf("record %+v", summary)
		}
	}
}

type bootFailureFixture struct{ *vm.Failure }

func (f bootFailureFixture) Unwrap() error { return f.Failure }
func (f bootFailureFixture) BootDiagnostics() map[string]string {
	return map[string]string{
		"runtime.log": strings.Repeat("history\n", 100) + "runtime tail fixture-secret-678",
		"kernel.log":  "kernel tail",
		"exec.log":    "exec fixture",
	}
}

func TestAMemberRunKeepsBootTailsInLocalDiagnostics(t *testing.T) {
	t.Parallel()
	guest := envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{}, bootFailureFixture{&vm.Failure{Key: "intelligences.agent_environment.runtime.start_failed",
			Runtime: true, Params: []string{"memory_mib", "4096", "cpus", "2"}, Cause: fmt.Errorf("relay unavailable")}}
	})
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg, Inherited: func(key string) (string, bool) {
		return "fixture-secret-678", key == "OPENAI_API_KEY"
	}}), pkg)
	replaceFixtureFile(t, configPath(f, "commands/demo.md"), "---\nbrain: none\n---\n")
	var announced map[string]any
	f.API.Watch(func(record map[string]any) {
		if record["type"] == "command.failed" {
			announced = record["payload"].(map[string]any)
		}
	})
	answer := f.Call(t, "POST", runPath, map[string]any{"command": "demo", "person": member})
	if answer.Status != http.StatusInternalServerError || answer.JSON(t)["code"] != "internal_error" {
		t.Fatalf("unexpected response: %d %s", answer.Status, answer.Body)
	}
	if announced["message"] != nil || announced["error_type"] != "AgentRuntimeError" {
		t.Errorf("announced failure %v", announced)
	}
	failed := diagnostics(t, f, "command.failed")
	if len(failed) != 1 {
		t.Fatalf("failed records %v", failed)
	}
	message, _ := failed[0]["payload"].(map[string]any)["message"].(string)
	for _, want := range []string{"relay unavailable", "runtime tail ***", "kernel tail"} {
		if !strings.Contains(message, want) {
			t.Errorf("diagnostic message missing %q", want)
		}
	}
	for _, absent := range []string{"exec fixture", "fixture-secret-678"} {
		if strings.Contains(message, absent) {
			t.Errorf("diagnostic message contains %q", absent)
		}
	}
	for _, tail := range []string{"runtime tail", "kernel tail", "exec fixture", "fixture-secret-678"} {
		if strings.Contains(string(answer.Body), tail) {
			t.Errorf("response contains %q", tail)
		}
	}
}

// An upload is kept apart in a directory of its own under the ID it
// answers, which a run selects it by.
func TestAnUploadAnswersTheIDARunSelectsItBy(t *testing.T) {
	t.Parallel()
	var mounted atomic.Value
	f, _ := runFixture(t, func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		mounted.Store(entry.Boot.Mounts)
		return wire.CommandReplyJson{}, nil
	})
	multipart := func(name, filename, content string) string {
		return "--fixture\r\nContent-Disposition: form-data; name=\"" + name + "\"; filename=\"" + filename + "\"\r\n" +
			"Content-Type: image/png\r\n\r\n" + content + "\r\n--fixture--\r\n"
	}
	upload := func(body string) servertest.Response {
		return f.Call(t, "POST", api.Prefix+"/commands/input-files", body, "Content-Type", "multipart/form-data; boundary=fixture")
	}
	response := upload(multipart("file", "../../clipboard.png", "e2e-image"))
	body := response.JSON(t)
	id, _ := body["id"].(string)
	path, _ := body["path"].(string)
	if response.Status != http.StatusOK || filepath.Base(filepath.Dir(path)) != id || filepath.Base(path) != "clipboard.png" ||
		string(must(os.ReadFile(path))) != "e2e-image" || body["guest_path"] != must(environment.GuestPath(path)) {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	for _, c := range []struct{ body, key string }{
		{multipart("file", "empty.txt", ""), "command_input_file_empty"},
		{multipart("other", "a.txt", "x"), ""},
	} {
		refused := upload(c.body)
		code := "command_input_file_invalid"
		if c.key == "" {
			code = "validation_error"
		}
		if refused.Status == http.StatusOK || refused.JSON(t)["code"] != code ||
			c.key != "" && refused.JSON(t)["message"] != base.T("en", "app_api.errors."+c.key) {
			t.Errorf("%s: %d %s", c.key, refused.Status, refused.Body)
		}
	}
	ran := f.Call(t, "POST", runPath, map[string]any{"command": probe, "input_ids": []string{id}})
	if ran.Status != http.StatusOK {
		t.Fatalf("run %d %s", ran.Status, ran.Body)
	}
	if !slices.ContainsFunc(mounted.Load().([]vm.Mount), func(m vm.Mount) bool {
		return m.Host == filepath.Dir(path) && m.Readonly && m.Guest == must(environment.GuestPath(m.Host))
	}) {
		t.Errorf("mounts %v", mounted.Load())
	}
	if refused := f.Call(t, "POST", runPath, map[string]any{"command": probe, "input_ids": []string{"../outside"}}); refused.Status != http.StatusBadRequest ||
		refused.JSON(t)["code"] != "command_input_file_invalid" {
		t.Errorf("an unknown upload: %d %s", refused.Status, refused.Body)
	}
}

// While another run holds the manual place, a run that writes is refused
// with that run's ID before it starts; one that only reads runs.
func TestAWritingRunWhileAnotherHoldsTheManualSlotIsAConflict(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{TextOutput: "looked"}, nil
	})
	replaceFixtureFile(t, configPath(f, "commands/write.md"), "---\nbrain: none\n---\n")
	replaceFixtureFile(t, configPath(f, "commands/look.md"), "---\nbrain: none\nread_only: true\n---\n")
	defer f.API.OccupyManual("inflight-id")()
	busy := f.Call(t, "POST", runPath, map[string]any{"command": "write", "person": member})
	if body := busy.JSON(t); busy.Status != http.StatusConflict || body["code"] != "command_already_running" ||
		body["message"] != base.T("en", "app_api.errors.command_already_running_with_id", "id", "inflight-id") ||
		!reflect.DeepEqual(body["context"], map[string]any{"trace_id": "inflight-id"}) {
		t.Errorf("busy %d %s", busy.Status, busy.Body)
	}
	if started := diagnostics(t, f, "command.started"); len(started) != 0 {
		t.Errorf("a refused run started: %v", started)
	}
	if looked := f.Call(t, "POST", runPath, map[string]any{"command": "look", "person": member}); looked.Status != http.StatusOK ||
		looked.JSON(t)["output"] != "looked" || len(diagnostics(t, f, "command.started")) != 1 {
		t.Errorf("look %d %s", looked.Status, looked.Body)
	}
}

// A run the screen guards with the file it selected runs only that file,
// at the revision the screen read, as the member resolves it; otherwise
// it is refused before it starts, saying why.
func TestAGuardedRunMustRunExactlyTheSelectedFileAsItWasRead(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("a guarded run started")
		return wire.CommandReplyJson{}, nil
	})
	greet := configPath(f, "commands/greet.md")
	replaceFixtureFile(t, greet, "---\nbrain: none\n---\n")
	replaceFixtureFile(t, configPath(f, "commands/other.md"), "---\nbrain: none\n---\n")
	current := config.CommandFileRevision(must(os.ReadFile(greet)))
	guarded := func(command, revision string, person any) map[string]any {
		return map[string]any{"command": command, "person": person, "expected_command_file_id": config.CommandFileID("greet.md"),
			"expected_command_file_revision": revision}
	}
	expect := func(body map[string]any, code string, context map[string]any) {
		t.Helper()
		response := f.Call(t, "POST", runPath, body)
		answer := response.JSON(t)
		if response.Status != http.StatusConflict || answer["code"] != code || !reflect.DeepEqual(answer["context"], context) ||
			answer["message"] != base.T("en", "app_api.errors.command_not_runtime_target") {
			t.Errorf("%v: %d %s", body, response.Status, response.Body)
		}
	}
	expect(guarded("greet", "stale", member), "command_file_changed", map[string]any{"current_revision": current})
	expect(guarded("other", current, member), "command_file_shadowed", map[string]any{"shadow_source": "workspace"})
	replaceFixtureFile(t, configPath(f, "team/members/"+member+"/commands/greet.md"), "---\nbrain: none\n---\n")
	expect(guarded("greet", current, member), "command_file_shadowed", map[string]any{"shadow_source": "member"})
	expect(guarded("greet", current, nil), "command_file_shadowed", map[string]any{"shadow_source": "member"})
	unknown := f.Call(t, "POST", runPath, map[string]any{"command": "greet", "expected_command_file_id": config.CommandFileID("missing.md"),
		"expected_command_file_revision": current})
	if unknown.Status != http.StatusNotFound || unknown.JSON(t)["code"] != "command_file_not_found" {
		t.Errorf("unknown %d %s", unknown.Status, unknown.Body)
	}
	if started := diagnostics(t, f, "command.started"); len(started) != 0 {
		t.Errorf("started %v", started)
	}
}

// A guarded run of a source that does not validate, or that needs what
// the project does not provide, is refused before it starts.
func TestAGuardedRunOfAnInvalidSourceOrWithAnUnmetRequirementIsRefused(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("a guarded run started")
		return wire.CommandReplyJson{}, nil
	})
	guarded := func(command, file string) servertest.Response {
		path := configPath(f, "commands/"+file)
		return f.Call(t, "POST", runPath, map[string]any{"command": command, "person": member,
			"expected_command_file_id": config.CommandFileID(file), "expected_command_file_revision": config.CommandFileRevision(must(os.ReadFile(path)))})
	}
	notTarget := base.T("en", "app_api.errors.command_not_runtime_target")
	replaceFixtureFile(t, configPath(f, "commands/broken.md"), "---\nargs:\n  - name: text\n---\n")
	broken := guarded("broken", "broken.md")
	if body := broken.JSON(t); broken.Status != http.StatusConflict || body["code"] != "command_file_invalid_source" ||
		body["message"] != notTarget || body["context"].(map[string]any)["message"] != "Command 'args' must be a mapping." {
		t.Errorf("broken %d %s", broken.Status, broken.Body)
	}
	replaceFixtureFile(t, configPath(f, "commands/tickets.py"),
		"COMMAND_METADATA = {\"requires\": [\"ticket_service\"]}\n\n\ndef main(context):\n    return ''\n")
	tickets := guarded("tickets", "tickets.py")
	if body := tickets.JSON(t); tickets.Status != http.StatusConflict || body["code"] != "command_requirement_missing" ||
		body["message"] != notTarget || !reflect.DeepEqual(body["context"], map[string]any{}) {
		t.Errorf("tickets %d %s", tickets.Status, tickets.Body)
	}
}

// The machine is kept awake while a command runs, however it ends: it
// succeeds, fails, the device refuses it before its microVM starts, or it
// is cancelled.
func TestACommandKeepsTheMachineAwakeUntilItEnds(t *testing.T) {
	t.Parallel()
	var holds, held atomic.Int32
	var f *servertest.Fixture
	reply := func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		if held.Load() != 1 {
			t.Errorf("held %d while running", held.Load())
		}
		switch pipeOf(t, entry) {
		case "fail":
			return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "ValueError", Message: "No."}}, nil
		case "cancel":
			f.API.Work.Cancel()
			<-ctx.Done()
			return wire.CommandReplyJson{}, ctx.Err()
		}
		return wire.CommandReplyJson{TextOutput: "ok"}, nil
	}
	pkg := must(filepath.Abs("../../../../guildbotics"))
	guest := &switchedGuest{Guest: envtest.Guest(reply)}
	f, _ = runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg, HoldAwake: func() func() {
		holds.Add(1)
		held.Add(1)
		return func() { held.Add(-1) }
	}}), pkg)
	run := func(pipe string, status int) {
		t.Helper()
		if response := f.Call(t, "POST", runPath, map[string]any{"command": probe, "message": pipe}); response.Status != status {
			t.Errorf("%q: %d %s", pipe, response.Status, response.Body)
		}
		if held.Load() != 0 {
			t.Errorf("%q: still held", pipe)
		}
	}
	run("", http.StatusOK)
	run("fail", http.StatusBadRequest)
	// Without a runtime the device refuses the run before its microVM.
	guest.unavailable.Store(true)
	run("refused", http.StatusBadRequest)
	guest.unavailable.Store(false)
	run("cancel", http.StatusServiceUnavailable)
	if holds.Load() != 4 {
		t.Errorf("%d holds", holds.Load())
	}
}

// switchedGuest is a stand-in guest whose machine has no runtime while
// unavailable.
type switchedGuest struct {
	envtest.Guest
	unavailable atomic.Bool
}

func (g *switchedGuest) Machine() environment.Machine {
	if !g.unavailable.Load() {
		return g.Guest.Machine()
	}
	return environment.Machine{Open: func(context.Context) (environment.ImageStore, error) {
		return nil, &vm.Failure{Key: "intelligences.agent_environment.runtime.not_installed"}
	}}
}

// A preflight names the client's remotes whose repository the member's
// code host holds, and no other.
func TestAPreflightNamesTheRemotesTheMembersCodeHostHolds(t *testing.T) {
	t.Parallel()
	f, _ := runFixture(t, func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		t.Error("a preflight ran")
		return wire.CommandReplyJson{}, nil
	})
	w := branviltest.NewWorld(t, nil)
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
		return fmt.Errorf("no workspace %s", branviltest.WS)
	}); err != nil {
		t.Fatal(err)
	}
	f.API.AttachCodeHost(schedulerBranvil{w.Service})
	replaceFixtureFile(t, configPath(f, "team/project.yml"), "language: en\nservices:\n  code_hosting_service: {name: branvil}\n")
	w.Member(w.Owner, member, "agent")
	agent := w.Service.Agent(branviltest.WS, member, "Fixture Member", nil)
	defer agent.Close()
	origin := must(agent.CloneURL(branviltest.Repo))
	preflight := f.Call(t, "POST", runPath, map[string]any{"command": probe, "person": member, "preflight": true,
		"client_cwd": filepath.Join(f.Root, "client-only"), "remotes": map[string]string{"origin": origin, "external": "https://unavailable.invalid/repo.git"}})
	var declaration map[string]any
	if preflight.Status != http.StatusOK || json.Unmarshal([]byte(preflight.JSON(t)["output"].(string)), &declaration) != nil ||
		!reflect.DeepEqual(declaration, map[string]any{"read_only": true, "person": member, "remotes": []any{"origin"}}) {
		t.Errorf("preflight %d %s", preflight.Status, preflight.Body)
	}
}

// The ticket workflow asked for by name alone, by the owner or a CLI
// authorization, runs the next ticket of the member's patrol, its start and
// failure published under the trace it answers; asked with arguments it is
// a command as any other, and picks no ticket.
func TestTheTicketWorkflowByNameAloneRunsTheNextTicketAndWithArgumentsACommand(t *testing.T) {
	t.Parallel()
	var given []environment.Entry
	var announced []map[string]any
	var mu sync.Mutex
	f, _ := runFixture(t, func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
		mu.Lock()
		given = append(given, e)
		mu.Unlock()
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "ValueError", Message: "Cannot fix it."}}, nil
	})
	s, path := patrolFixture(t, f)
	url := readyFixtureTicket(t, s, path, "Manual")
	// What the screens are told of the runs, in the order it is told.
	f.API.Watch(func(event map[string]any) {
		mu.Lock()
		announced = append(announced, event)
		mu.Unlock()
	})
	app := "Bearer " + f.AppToken(t, "Laptop")
	response := f.Do(t, f.Request(t, "POST", runPath, map[string]any{"command": patrol, "person": member,
		"client_cwd": filepath.Join(f.Root, "client")}, "Authorization", app))
	answer := response.JSON(t)
	trace, _ := answer["context"].(map[string]any)["trace_id"].(string)
	if response.Status != http.StatusBadRequest || answer["code"] != "command_error" || trace == "" {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	mu.Lock()
	var streamed []string
	for _, event := range announced {
		if event["trace_id"] == trace {
			streamed = append(streamed, event["type"].(string))
		}
	}
	mu.Unlock()
	if !slices.Equal(streamed, []string{"command.started", "command.failed"}) {
		t.Errorf("streamed %v", streamed)
	}
	record := must(observability.OpenRunStore(f.Workspace()).Read(trace))
	workflow, facts := must(envtest.Request(given[0])), must(envtest.Facts(given[0]))
	// The ticket's run works where the patrol's would, not in the client's
	// directory.
	if record == nil || record.Source != "manual" || workflow.Name != patrol || workflow.Invocation == nil ||
		facts.RunID != trace || facts.WorkIdentity != url || strings.Contains(workflow.Cwd, "client") {
		t.Errorf("record %+v, request %+v, facts %+v", record, workflow, facts)
	}
	// With arguments, the workflow's file runs as asked, for no ticket.
	before := len(given)
	ran := f.Call(t, "POST", runPath, map[string]any{"command": patrol, "person": member, "args": []string{"--dry-run"}})
	if ran.Status != http.StatusBadRequest || ran.JSON(t)["code"] != "command_error" || len(given) != before+1 {
		t.Fatalf("with arguments %d %s, %d runs", ran.Status, ran.Body, len(given)-before)
	}
	request, facts := must(envtest.Request(given[before])), must(envtest.Facts(given[before]))
	if request.Name != patrol || !slices.Equal(request.Args, []string{"--dry-run"}) || request.Invocation != nil || facts.WorkKind != "manual" {
		t.Errorf("request %+v facts %+v", request, facts)
	}
}
