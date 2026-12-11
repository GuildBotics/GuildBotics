package api_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/wire"
)

// The command editor's assistant.

func authoring(mode string) map[string]any {
	if mode == "edit" {
		return map[string]any{"conversation_id": "c-1", "message": "Make it weekly.", "person": "bot",
			"mode": "edit", "command": "reports/weekly", "format": "python",
			"content": "old source", "file_id": "cmVwb3J0cy93ZWVrbHkucHk", "revision": "revision-1"}
	}
	return map[string]any{"conversation_id": "c-1", "message": "Make a command.", "mode": "create"}
}

// assistantFixture is a commands fixture whose microVM answers as reply,
// with the entries it was given.
type assistantFixture struct {
	*commandsFixture
	mu      sync.Mutex
	entries []environment.Entry
}

func newAssistantFixture(t *testing.T, reply func(environment.Entry) (wire.CommandReplyJson, error)) *assistantFixture {
	t.Helper()
	a := &assistantFixture{}
	a.commandsFixture = newCommandsFixture(t, "en", envtest.Guest(func(_ context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		a.mu.Lock()
		a.entries = append(a.entries, entry)
		a.mu.Unlock()
		return reply(entry)
	}))
	recipe := must(environment.LoadRecipe(filepath.Join(a.pkg, "templates")))
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(a.Workspace()), recipe.Name("")), 0o700); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *assistantFixture) last() environment.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.entries[len(a.entries)-1]
}

// records are the records of the trace id, in order.
func (c *commandsFixture) records(id string) []map[string]any {
	c.t.Helper()
	text := must(os.ReadFile(filepath.Join(c.Workspace(), ".guildbotics", "local", "run", "sessions", id+".jsonl")))
	var records []map[string]any
	for line := range strings.Lines(string(text)) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			c.t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func TestAnAuthoringRequestThatBreaksItsModeIsAValidationError(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	var cases []map[string]any
	for _, field := range []string{"command", "format", "file_id", "revision"} {
		edit := authoring("edit")
		delete(edit, field)
		cases = append(cases, edit)
	}
	for field, value := range map[string]string{"command": "x", "format": "python", "content": "x", "file_id": "x", "revision": "x"} {
		create := authoring("create")
		create[field] = value
		cases = append(cases, create)
	}
	long, empty, extra := authoring("create"), authoring("create"), authoring("create")
	long["conversation_id"] = strings.Repeat("c", 129)
	empty["message"] = ""
	extra["unexpected"] = true
	for _, body := range append(cases, long, empty, extra) {
		if status, answer := c.call("POST", "/commands/author", body); status != http.StatusUnprocessableEntity || answer["code"] != "validation_error" {
			t.Errorf("%v: %d %v", body, status, answer)
		}
	}
}

func TestWhereARunWorksIsReadAfterItsMember(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	ghost := authoring("create")
	ghost["person"] = "ghost"
	if _, answer := c.call("POST", "/commands/author", ghost); answer["code"] != "person_not_found" {
		t.Errorf("author %v", answer)
	}
	if _, err := os.Stat(filepath.Join(c.Workspace(), ".guildbotics", "local", "work")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the work directory is made: %v", err)
	}
	if _, answer := c.call("POST", "/commands/run", map[string]any{"command": "hello", "person": "ghost", "cwd": "relative"}); answer["code"] != "person_not_found" {
		t.Errorf("run %v", answer)
	}
}

func TestAnAuthoringTurnIsAReadOnlyRunOfItsConversationAnsweredAsABadGateway(t *testing.T) {
	t.Parallel()
	a := newAssistantFixture(t, func(environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{Failure: &wire.CommandReplyJsonFailure{Command: true, Type: "CommandError", Message: "No model."}}, nil
	})
	a.write(filepath.Join(a.commands(), "shared.md"), "---\nbrain: none\n---\nShared.\n")
	// The manual place is taken and a routine holds the member's lease: a
	// read-only assistant runs anyway.
	defer a.API.OccupyManual("inflight")()
	lease := must(base.TryLock(filepath.Join(a.Workspace(), ".guildbotics", "local", "run", "person-leases", "bot.lock")))
	defer lease.Release()
	status, answer := a.call("POST", "/commands/author", authoring("edit"))
	trace, _ := answer["context"].(map[string]any)["trace_id"].(string)
	if status != http.StatusBadGateway || answer["code"] != "command_authoring_failed" || answer["message"] != "No model." || trace == "" {
		t.Fatalf("%d %v", status, answer)
	}
	records := a.records(trace)
	started, failed := records[0], records[len(records)-1]
	attributes := started["attributes"].(map[string]any)
	if started["type"] != "command.started" || !sameJSON(t, started["payload"], `{"command":"author:reports/weekly","person":"bot"}`) ||
		attributes["command_authoring.conversation_id"] != "c-1" || attributes["run.entry"] != nil {
		t.Errorf("started %v", started)
	}
	if failed["type"] != "command.failed" || failed["payload"].(map[string]any)["command"] != "author:reports/weekly" {
		t.Errorf("failed %v", failed)
	}
	work := filepath.Join(a.Workspace(), ".guildbotics", "local", "work", "command-authoring")
	if info, err := os.Stat(work); err != nil || !info.IsDir() {
		t.Errorf("work directory %v", err)
	}
	request, facts := must(envtest.Request(a.last())), must(envtest.Facts(a.last()))
	if request.Name != "assistants/author_command" || request.Cwd != must(base.NormalizePath(work, "")) || !facts.Access.ReadOnly ||
		facts.WorkKind != "command_authoring" || facts.WorkIdentity != "c-1" || !request.WantsResult {
		t.Errorf("request %+v facts %+v", request, facts)
	}
	if _, created := a.call("POST", "/commands/author", authoring("create")); created["code"] != "command_authoring_failed" ||
		a.records(created["context"].(map[string]any)["trace_id"].(string))[0]["payload"].(map[string]any)["command"] != "author:new-command" {
		t.Errorf("created %v", created)
	}
	// An unknown member is refused as it is, not as the assistant's failure.
	ghost := authoring("create")
	ghost["person"] = "ghost"
	if status, answer := a.call("POST", "/commands/author", ghost); status != http.StatusBadRequest || answer["code"] != "person_not_found" {
		t.Errorf("ghost %d %v", status, answer)
	}
	if refused := diagnostics(t, a.Fixture, "command.failed"); len(refused) == 0 || refused[len(refused)-1]["trace_id"] != nil ||
		refused[len(refused)-1]["payload"].(map[string]any)["command"] != "author:new-command" {
		t.Errorf("ghost's event %v", refused)
	}
	// An assistant that cannot be read is the assistant's failure.
	a.write(filepath.Join(a.config(), "team", "members", "bot", "commands", "assistants", "author_command.md"), "---\n[broken\n---\n")
	if status, answer := a.call("POST", "/commands/author", authoring("create")); status != http.StatusBadGateway || answer["code"] != "command_authoring_failed" {
		t.Errorf("broken %d %v", status, answer)
	}
}

// The assistant reads the editor's state and the shared commands, and the
// editor reads each change it proposes with the file it writes; what is no
// authoring result is the assistant's failure.
func TestTheAssistantReadsTheEditorStateAndItsChangesNameTheirFiles(t *testing.T) {
	t.Parallel()
	var result atomic.Pointer[string]
	proposed := `{"action": "propose_changes", "message": "Done.", "changes": [
		{"operation": "update", "command": "reports/weekly", "format": "python", "content": "new source"},
		{"operation": "create", "command": "reports/helper", "format": "markdown", "content": "---\nbrain: default\n---\n"}]}`
	result.Store(&proposed)
	a := newAssistantFixture(t, func(environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{Result: jsontext.Value(*result.Load())}, nil
	})
	a.write(filepath.Join(a.commands(), "ocr", "extract-text.py"), "def main(context):\n    return ''\n")
	a.write(filepath.Join(a.config(), "team", "members", "bot", "commands", "own.md"), "Own.\n")
	available := `[{"command": "ocr/extract-text", "format": "python", "relative_path": "ocr/extract-text.py",
		"content": "def main(context):\n    return ''\n"}]`
	status, edited := a.call("POST", "/commands/author", authoring("edit"))
	if status != http.StatusOK {
		t.Fatalf("%d %v", status, edited)
	}
	pipe := func() any {
		var read any
		if err := json.Unmarshal([]byte(must(envtest.Request(a.last())).Pipe), &read); err != nil {
			t.Fatal(err)
		}
		return read
	}
	if read := pipe(); !sameJSON(t, read, `{"mode": "edit", "command": "reports/weekly", "format": "python",
		"current_content": "old source", "instruction": "Make it weekly.", "available_commands": `+available+`}`) {
		t.Errorf("edit pipe %v", read)
	}
	trace := edited["trace_id"].(string)
	if !sameJSON(t, edited, `{"trace_id": "`+trace+`", "message": "Done.", "action": "propose_changes", "changes": [
		{"operation": "update", "command": "reports/weekly", "format": "python", "relative_path": "reports/weekly.py",
			"content": "new source", "file_id": "cmVwb3J0cy93ZWVrbHkucHk", "expected_revision": "revision-1"},
		{"operation": "create", "command": "reports/helper", "format": "markdown", "relative_path": "reports/helper.md",
			"content": "---\nbrain: default\n---\n", "file_id": "", "expected_revision": ""}]}`) {
		t.Errorf("edited %v", edited)
	}
	_, created := a.call("POST", "/commands/author", authoring("create"))
	if read := pipe(); !sameJSON(t, read, `{"mode": "create", "command": "", "format": null, "current_content": "",
		"instruction": "Make a command.", "available_commands": `+available+`}`) {
		t.Errorf("create pipe %v", read)
	}
	for _, change := range created["changes"].([]any) {
		if change := change.(map[string]any); change["file_id"] != "" || change["expected_revision"] != "" {
			t.Errorf("created %v", created)
		}
	}
	answered := `{"action": "answer", "message": "Hi.", "changes": [{"operation": "create", "command": "a", "format": "shell", "content": "x"}]}`
	result.Store(&answered)
	status, refused := a.call("POST", "/commands/author", authoring("create"))
	if status != http.StatusBadGateway || refused["code"] != "command_authoring_failed" ||
		refused["message"] != base.T("en", "app_api.errors.command_result_invalid", "command", "assistants/author_command", "kind", "CommandAuthoringResult") {
		t.Errorf("not a result: %d %v", status, refused)
	}
	if keys := slices.Sorted(maps.Keys(refused["context"].(map[string]any))); !slices.Equal(keys, []string{"trace_id"}) {
		t.Errorf("context %v", refused["context"])
	}
}
