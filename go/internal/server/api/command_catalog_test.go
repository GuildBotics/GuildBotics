package api_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/setup"
)

// commandsFixture is a server whose workspace has a project in a language,
// set up as a new project is (its mappings and CLI agents from the
// templates), the active agent bot named Test, and no command.
type commandsFixture struct {
	*servertest.Fixture
	t   *testing.T
	pkg string
}

func newCommandsFixture(t *testing.T, language string, guest environment.Guest) *commandsFixture {
	t.Helper()
	pkg := must(filepath.Abs("../../../../guildbotics"))
	c := &commandsFixture{servertest.New(t, servertest.Options{Package: pkg, Guest: guest}), t, pkg}
	c.write(filepath.Join(c.config(), "team", "project.yml"), "language: "+language+"\n")
	templates := filepath.Join(pkg, "templates", "intelligences")
	for _, file := range []string{"model_mapping.yml", "cli_agent_mapping.yml"} {
		c.write(filepath.Join(c.config(), "intelligences", file), string(must(os.ReadFile(filepath.Join(templates, file)))))
	}
	agents := must(filepath.Glob(filepath.Join(templates, "cli_agents", "*", "*.yml")))
	for _, agent := range agents {
		relative := must(filepath.Rel(templates, agent))
		c.write(filepath.Join(c.config(), "intelligences", relative), string(must(os.ReadFile(agent))))
	}
	c.add("bot")
	if err := os.MkdirAll(c.commands(), 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

// add adds the active agent id, named Test.
func (c *commandsFixture) add(id string) {
	c.write(filepath.Join(c.config(), "team", "members", id, "member.yml"), "is_active: true\n")
	c.write(filepath.Join(c.Root, "identity", ".guildbotics", "config", "team", "members", id, "identity.yml"),
		"person_id: "+id+"\nname: Test\nperson_type: agent\n")
}

func (c *commandsFixture) config() string {
	return filepath.Join(c.Workspace(), ".guildbotics", "config")
}

func (c *commandsFixture) commands() string { return filepath.Join(c.config(), "commands") }

func (c *commandsFixture) write(path, text string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

// call sends a request as the owner, reading English, and its answer.
func (c *commandsFixture) call(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	response := c.Call(c.t, method, api.Prefix+path, body, "x-guildbotics-language", "en")
	var answer map[string]any
	if err := json.Unmarshal(response.Body, &answer); err != nil {
		c.t.Fatalf("%s %s: %d %q", method, path, response.Status, response.Body)
	}
	return response.Status, answer
}

// get is what the server answers path, which it must answer.
func (c *commandsFixture) get(path string) map[string]any {
	c.t.Helper()
	status, answer := c.call("GET", path, nil)
	if status != http.StatusOK {
		c.t.Fatalf("%s: %d %v", path, status, answer)
	}
	return answer
}

func (c *commandsFixture) options(path string) []any {
	c.t.Helper()
	return c.get(path)["options"].([]any)
}

func option(t *testing.T, options []any, command string) map[string]any {
	t.Helper()
	for _, o := range options {
		if o.(map[string]any)["command"] == command {
			return o.(map[string]any)
		}
	}
	t.Fatalf("%s is not listed: %v", command, options)
	return nil
}

func optionNames(options []any) []string {
	names := []string{}
	for _, o := range options {
		names = append(names, o.(map[string]any)["command"].(string))
	}
	return names
}

func kinds(o map[string]any) []string {
	found := []string{}
	for _, r := range o["requirements"].([]any) {
		found = append(found, r.(map[string]any)["kind"].(string))
	}
	return found
}

func requirement(t *testing.T, o map[string]any, kind string) map[string]any {
	t.Helper()
	for _, r := range o["requirements"].([]any) {
		if r.(map[string]any)["kind"] == kind {
			return r.(map[string]any)
		}
	}
	t.Fatalf("no %s requirement: %v", kind, o)
	return nil
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	return string(must(json.Marshal(v, json.Deterministic(true))))
}

func sameJSON(t *testing.T, got any, want string) bool {
	t.Helper()
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(got, wanted)
}

// A member's broken file is the person's to fix, on every screen that
// reads the team.
func TestABrokenMemberFileIsThePersonsToFix(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	member := filepath.Join(c.config(), "team", "members", "bot", "member.yml")
	c.write(member, "[broken\n")
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/commands/options", nil},
		{"GET", "/commands/routine-options", nil},
		{"POST", "/commands/run", map[string]any{"command": "hello"}},
	} {
		status, answer := c.call(request.method, request.path, request.body)
		if status != http.StatusBadRequest || answer["code"] != "member_config_invalid" ||
			!sameJSON(t, answer["context"], jsonOf(t, map[string]any{"path": member})) {
			t.Errorf("%s: %d %v", request.path, status, answer)
		}
	}
}

// objectKeys are the keys of the object at the start of text, in order.
func objectKeys(t *testing.T, text []byte) []string {
	t.Helper()
	decoder := jsontext.NewDecoder(bytes.NewReader(text))
	if token, err := decoder.ReadToken(); err != nil || token.Kind() != '{' {
		t.Fatalf("%q: %v", text, err)
	}
	var keys []string
	for decoder.PeekKind() != '}' {
		key := must(decoder.ReadToken())
		keys = append(keys, key.String())
		if err := decoder.SkipValue(); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestTheOptionEndpointsAnswerTheFrozenShape(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	hello := filepath.Join(c.commands(), "hello.md")
	c.write(hello, "---\nbrain: none\n---\nHi.\n")
	response := c.Call(t, "GET", api.Prefix+"/commands/options", nil)
	var listed struct {
		Options []jsontext.Value `json:"options"`
	}
	if err := json.Unmarshal(response.Body, &listed); err != nil || len(listed.Options) != 1 {
		t.Fatalf("%s %v", response.Body, err)
	}
	if keys := objectKeys(t, listed.Options[0]); !slices.Equal(keys, []string{"command", "label", "description", "category",
		"source", "path", "arguments", "inputs", "routine_eligible", "requirements"}) {
		t.Errorf("fields %v", keys)
	}
	o := option(t, c.options("/commands/options"), "hello")
	if o["label"] != "Hello" || o["routine_eligible"] != true || o["path"] != hello {
		t.Errorf("hello %v", o)
	}
	c.write(hello, "---\nbrain: none\nroutine: true\n---\nHi.\n")
	routine := c.get("/commands/routine-options")
	if names := optionNames(routine["options"].([]any)); !slices.Equal(names, []string{"hello", "workflows/ticket_driven_workflow"}) ||
		routine["default_command"] != "workflows/ticket_driven_workflow" {
		t.Errorf("routines %v", routine)
	}
}

func TestTheCommandOptionsListNoBundledTemplateByItself(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	if options := c.options("/commands/options"); len(options) != 0 {
		t.Errorf("listed %v", options)
	}
	if err := os.RemoveAll(c.commands()); err != nil {
		t.Fatal(err)
	}
	if options := c.options("/commands/options"); len(options) != 0 {
		t.Errorf("listed %v", options)
	}
	if _, err := os.Stat(c.commands()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("listing created the commands: %v", err)
	}
}

func TestAnOptionIsTheMembersOwnCommandBeforeTheSharedOneInTheProjectsLanguage(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "ja", nil)
	c.add("alice")
	c.write(filepath.Join(c.commands(), "greet.md"), "---\nname: Shared Greet\n---\n")
	c.write(filepath.Join(c.config(), "team", "members", "bot", "commands", "greet.md"), "---\nname: Member Greet\n---\n")
	c.write(filepath.Join(c.config(), "team", "members", "alice", "commands", "private.md"), "---\nname: Private\n---\n")
	for file, name := range map[string]string{"note.md": "Plain Note", "note.en.md": "English Note", "note.ja.md": "Japanese Note"} {
		c.write(filepath.Join(c.commands(), file), "---\nname: "+name+"\n---\n")
	}
	c.write(filepath.Join(c.Root, "home", ".guildbotics", "config", "commands", "greet.md"), "---\nname: Home Greet\n---\n")
	bot := c.options("/commands/options?person=bot")
	if names := optionNames(bot); !slices.Equal(names, []string{"greet", "note"}) {
		t.Errorf("bot %v", names)
	}
	if greet := option(t, bot, "greet"); greet["label"] != "Member Greet" || greet["source"] != "workspace" {
		t.Errorf("greet %v", greet)
	}
	if note := option(t, bot, "note"); note["label"] != "Japanese Note" {
		t.Errorf("note %v", note)
	}
	alice := c.options("/commands/options?person=alice")
	if names := optionNames(alice); !slices.Equal(names, []string{"greet", "note", "private"}) ||
		option(t, alice, "greet")["label"] != "Shared Greet" {
		t.Errorf("alice %v", alice)
	}
	// A language without its own file reads the English one.
	d := newCommandsFixture(t, "en", nil)
	d.write(filepath.Join(d.config(), "team", "project.yml"), "language: de\n")
	for file, name := range map[string]string{"note.md": "Plain Note", "note.en.md": "English Note"} {
		d.write(filepath.Join(d.commands(), file), "---\nname: "+name+"\n---\n")
	}
	if note := option(t, d.options("/commands/options"), "note"); note["label"] != "English Note" {
		t.Errorf("note %v", note)
	}
}

type argument struct {
	name, kind string
	required   bool
	defaults   string
}

func arguments(o map[string]any) []argument {
	found := []argument{}
	for _, a := range o["arguments"].([]any) {
		a := a.(map[string]any)
		found = append(found, argument{a["name"].(string), a["kind"].(string), a["required"].(bool), a["default"].(string)})
	}
	return found
}

func namesAndKinds(arguments []argument) []string {
	found := []string{}
	for _, a := range arguments {
		found = append(found, a.name+":"+a.kind)
	}
	return found
}

func TestAnOptionDescribesItsLabelCategoryArgumentsAndInputs(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	for file, text := range map[string]string{
		"workflows/demo.py": "COMMAND_METADATA = {\"requires\": [\"ticket_service\"]}\n\n\nasync def main(context, title, count='3', *, dry_run='False'):\n    \"\"\"Run a demo workflow.\"\"\"\n",
		"yaml_task.yml":     "description: Convert ${1} using ${format}.\ncommands:\n  - print: done\n",
		"declared.md":       "---\nargs:\n  file:\n    required: true\n  language:\n    default: English\n---\n${file} ${language} ${style}\n",
		"placeholders.md":   "---\ndescription: ${1} ${target}\n---\n${1} ${2} {{ extra_note }}\n",
		"system.md":         "---\nbrain: none\nroutine: true\ncommands:\n  - script: uname -s\n---\n{system__1}\n",
		"sub/system.md":     "---\nbrain: none\nroutine: true\ncommands:\n  - script: uname -s\n---\n{system__1}\n",
		"inputs.md":         "---\ninputs:\n  defined_args: hidden\n  extra_args: optional\n  message: required\n---\n",
		"sometimes.md":      "---\ninputs:\n  message: sometimes\n---\n",
	} {
		c.write(filepath.Join(c.commands(), file), text)
	}
	listed := c.options("/commands/options")
	demo := option(t, listed, "workflows/demo")
	if demo["label"] != "Demo" || demo["description"] != "Run a demo workflow." || demo["category"] != "workflow" ||
		!slices.Equal(arguments(demo), []argument{{"title", "positional", true, ""}, {"count", "positional", false, "3"}, {"dry_run", "keyword", false, "False"}}) ||
		!slices.Equal(kinds(demo), []string{"environment", "ticket_service"}) {
		t.Errorf("demo %v", demo)
	}
	if got := namesAndKinds(arguments(option(t, listed, "yaml_task"))); !slices.Equal(got, []string{"1:positional", "format:keyword"}) {
		t.Errorf("yaml_task %v", got)
	}
	if got := arguments(option(t, listed, "declared")); !slices.Equal(got,
		[]argument{{"file", "keyword", true, ""}, {"language", "keyword", false, "English"}, {"style", "keyword", true, ""}}) {
		t.Errorf("declared %v", got)
	}
	if got := namesAndKinds(arguments(option(t, listed, "placeholders"))); !slices.Equal(got,
		[]string{"1:positional", "2:positional", "extra_note:keyword", "target:keyword"}) {
		t.Errorf("placeholders %v", got)
	}
	routines := c.options("/commands/routine-options")
	for _, command := range []string{"system", "sub/system"} {
		listedOne, routineOne := option(t, listed, command), option(t, routines, command)
		if len(listedOne["arguments"].([]any)) != 0 || len(routineOne["arguments"].([]any)) != 0 ||
			routineOne["routine_eligible"] != true || listedOne["category"] != "custom" {
			t.Errorf("%s: %v %v", command, listedOne, routineOne)
		}
	}
	if inputs := option(t, listed, "inputs")["inputs"]; !sameJSON(t, inputs, `{"defined_args":"hidden","extra_args":"optional","message":"required"}`) {
		t.Errorf("inputs %v", inputs)
	}
	if inputs := option(t, listed, "sometimes")["inputs"]; !sameJSON(t, inputs, `{"defined_args":"auto","extra_args":"hidden","message":"optional"}`) {
		t.Errorf("sometimes %v", inputs)
	}
}

func TestAnUnreadableCommandIsListedWithEmptyMetadata(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	c.write(filepath.Join(c.commands(), "ok.md"), "---\nbrain: none\n---\n")
	c.write(filepath.Join(c.commands(), "broken.yml"), "commands: [\n")
	c.write(filepath.Join(c.commands(), "broken.py"), "def main(:\n")
	listed := c.options("/commands/options")
	broken := option(t, listed, "broken")
	if names := optionNames(listed); !slices.Equal(names, []string{"broken", "ok"}) || !strings.HasSuffix(broken["path"].(string), "broken.py") ||
		!slices.Equal(kinds(broken), []string{"environment"}) || len(broken["arguments"].([]any)) != 0 {
		t.Errorf("listed %v", listed)
	}
}

func TestAnOptionNeedsWhatItsBrainItsDeclarationAndItsSubcommandsRun(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	for file, text := range map[string]string{
		"plain.md":        "Explain.\n",
		"agent.md":        "---\nbrain: agent\n---\n",
		"none.md":         "---\nbrain: ' None '\n---\n",
		"cli-task.md":     "---\nbrain: workspace_actor\n---\n",
		"nested.yml":      "commands:\n  - command: cli-task file=README.md\n  - prompt: Explain the summary.\n",
		"scripted.py":     "COMMAND_METADATA = {\"requires\": [\"cli_agent\"]}\n\n\ndef main(context):\n    return ''\n",
		"edit.md":         "---\nbrain: workspace_actor\n---\n",
		"inline-edit.yml": "commands:\n  - prompt: Edit.\n    brain: workspace_actor\n",
		"unmapped.md":     "---\nbrain: cli\n---\n",
		"loop.yml":        "commands:\n  - loop\n",
		"unreadable.md":   "---\nbrain: [\n---\n",
		"named.yml":       "commands:\n  - command: null\n    name: cli-task\n  - path: ''\n    name: plain\n",
	} {
		c.write(filepath.Join(c.commands(), file), text)
	}
	intelligences := filepath.Join(c.config(), "intelligences")
	mapping := "default:\n  kind: model\n  model: default\nworkspace_actor:\n  kind: ai_cli\n  cli_agent: default\n"
	c.write(filepath.Join(intelligences, "brain_mapping.yml"), mapping)
	listed := c.options("/commands/options")
	for command, expected := range map[string][]string{
		"plain":       {"environment", "llm"},
		"agent":       {"environment", "llm"},
		"none":        {"environment"},
		"nested":      {"cli_agent", "environment", "llm"},
		"scripted":    {"cli_agent", "environment"},
		"edit":        {"cli_agent", "environment"},
		"inline-edit": {"cli_agent", "environment"},
		"unmapped":    {"environment", "llm"},
		"loop":        {"environment"},
		"unreadable":  {"environment", "llm"},
		"named":       {"cli_agent", "environment", "llm"},
	} {
		if got := kinds(option(t, listed, command)); !slices.Equal(got, expected) {
			t.Errorf("%s: %v", command, got)
		}
	}
	// A mapping holding a slot it cannot use is read as no mapping at all.
	for _, change := range []struct{ file, text string }{
		{"brain_mapping.yml", "default:\n  kind: model\n  model: default\nworkspace_actor:\n  kind: ai_cli\n"},
		{"brain_mapping.yml", "default:\n  kind: bogus\nworkspace_actor:\n  kind: ai_cli\n  cli_agent: default\n"},
		{"cli_agent_mapping.yml", "default: cli_agents/codex/default.yml\nother: cli_agents/nope/a.yml\n"},
	} {
		path := filepath.Join(intelligences, change.file)
		kept, err := os.ReadFile(path)
		c.write(path, change.text)
		if got := kinds(option(t, c.options("/commands/options"), "edit")); !slices.Equal(got, []string{"environment"}) {
			t.Errorf("%s: %v", change.text, got)
		}
		if err == nil {
			c.write(path, string(kept))
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	// The workspace's mapping has no agent slot: it runs an inference model.
	if err := os.Remove(filepath.Join(intelligences, "brain_mapping.yml")); err != nil {
		t.Fatal(err)
	}
	if got := kinds(option(t, c.options("/commands/options"), "agent")); !slices.Equal(got, []string{"cli_agent", "environment"}) {
		t.Errorf("agent %v", got)
	}
}

func TestARequirementIsMetAsTheDeviceAndTheProjectProvideIt(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	c.write(filepath.Join(c.commands(), "tickets.py"),
		"COMMAND_METADATA = {\"requires\": [\"ticket_service\", \"chat_service\"]}\n\n\ndef main(context):\n    return ''\n")
	c.write(filepath.Join(c.commands(), "agent.md"), "---\nbrain: agent\n---\n")
	c.write(filepath.Join(c.commands(), "scripted.py"), "COMMAND_METADATA = {\"requires\": [\"cli_agent\"]}\n\n\ndef main(context):\n    return ''\n")
	project := filepath.Join(c.config(), "team", "project.yml")
	for _, served := range []struct {
		services     string
		ticket, chat bool
	}{
		{"{}", false, false},
		{`{"ticket_service": {"name": "branvil"}}`, true, false},
		{`{"ticket_service": {"name": "local"}, "chat_service": {"name": "slack"}}`, true, true},
		{`{"ticket_service": {"name": 1}, "chat_service": {"name": ""}}`, true, false},
	} {
		c.write(project, "language: en\nservices: "+served.services+"\n")
		tickets := option(t, c.options("/commands/options"), "tickets")
		for kind, met := range map[string]bool{"ticket_service": served.ticket, "chat_service": served.chat} {
			if r := requirement(t, tickets, kind); r["satisfied"] != met || r["message"] != "" {
				t.Errorf("%s %s: %v", served.services, kind, r)
			}
		}
	}
	listed := c.options("/commands/options")
	// The fixture's device runs no microVM, and has no tool login.
	if environment := requirement(t, option(t, listed, "agent"), "environment"); environment["satisfied"] != false || environment["message"] == "" {
		t.Errorf("environment %v", environment)
	}
	if tool := requirement(t, option(t, listed, "agent"), "cli_agent"); tool["satisfied"] != false ||
		tool["message"] != base.T("en", "intelligences.agent_environment.tool.credentials_missing_browser", "tool", "Codex") {
		t.Errorf("tool %v", tool)
	}
	if tool := requirement(t, option(t, listed, "scripted"), "cli_agent"); !sameJSON(t, tool, `{"kind":"cli_agent","satisfied":true,"message":""}`) {
		t.Errorf("scripted %v", tool)
	}
	// A saved login is met, though a past turn failed to authenticate.
	c.write(filepath.Join(c.config(), "intelligences", "cli_agent_mapping.yml"), "default: cli_agents/claude/default.yml\n")
	tool := filepath.Join(c.Data(), "agent_environment", "claude")
	login := `{"claudeAiOauth": {"accessToken": "synthetic", "refreshToken": "synthetic", "expiresAt": 4102444800000}}`
	device := config.DeviceKey{MachineRoot: filepath.Join(c.Root, "machine"), Keychain: c.Keys}
	if err := config.SealCredentials(device, filepath.Join(tool, "login.sealed"), "claude:default:claude-oauth",
		config.CredentialFiles{".credentials.json": []byte(login)}); err != nil {
		t.Fatal(err)
	}
	c.write(filepath.Join(tool, "authentication-failed"), "")
	if tool := requirement(t, option(t, c.options("/commands/options"), "agent"), "cli_agent"); !sameJSON(t, tool, `{"kind":"cli_agent","satisfied":true,"message":""}`) {
		t.Errorf("logged in %v", tool)
	}
}

func TestALLMRequirementIsMetByAProvidersKey(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	c.write(filepath.Join(c.commands(), "plain.md"), "Explain.\n")
	met := func() any {
		return requirement(t, option(t, c.options("/commands/options"), "plain"), "llm")["satisfied"]
	}
	if met() != false {
		t.Error("met without a key")
	}
	keys := setup.ProviderEnvKeys(filepath.Join(c.pkg, "templates"), filepath.Join(c.config(), "intelligences", "models"))
	key := keys[slices.Sorted(maps.Keys(keys))[0]]
	device := config.DeviceKey{MachineRoot: filepath.Join(c.Root, "machine"), Keychain: c.Keys}
	store := must(config.NewSecretStore(base.NewSharedWrites(filepath.Join(c.Root, "identity"), c.Workspace()), config.WorkspaceScope, device))
	if err := store.Set(key, "value"); err != nil {
		t.Fatal(err)
	}
	if met() != true {
		t.Error("unmet with a key")
	}
}

func TestAnUnknownPersonIsRefusedWithTheMembersAvailable(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	for _, path := range []string{"/commands/options?person=missing", "/commands/routine-options?person=missing"} {
		status, answer := c.call("GET", path, nil)
		if status != http.StatusBadRequest || answer["code"] != "person_not_found" ||
			answer["message"] != base.T("en", "app_api.errors.person_not_found.plain", "person", "missing") ||
			!sameJSON(t, answer["context"], `{"identifier":"missing","available":["bot"]}`) {
			t.Errorf("%s: %d %v", path, status, answer)
		}
	}
}

func TestRoutineOptionsListTheRoutinesWithTheirEligibilityAndDefault(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "ja", nil)
	routine := func(name, front string) {
		c.write(filepath.Join(c.commands(), name+".md"), "---\nroutine: true\nbrain: none\n"+front+"---\n${input}\n")
	}
	routine("needs_input", "")
	routine("message", "inputs:\n  message: required\n")
	routine("hidden", "inputs:\n  defined_args: hidden\n")
	c.write(filepath.Join(c.commands(), "defaulted.md"), "---\nroutine: true\nbrain: none\nargs:\n  language:\n    default: English\n---\n${language}\n")
	c.write(filepath.Join(c.commands(), "my_routine.py"),
		"COMMAND_METADATA = {\"name\": {\"en\": \"My Routine\", \"ja\": \"私の巡回\"}, \"description\": {\"en\": \"Runs.\", \"ja\": \"私の巡回処理を実行します。\"}, \"routine\": True}\n\n\ndef main(context):\n    \"\"\"Docstring.\"\"\"\n")
	c.write(filepath.Join(c.commands(), "summarize.md"), "---\nbrain: none\n---\n")
	listed := c.options("/commands/routine-options")
	if names := optionNames(listed); !slices.Equal(names, []string{"defaulted", "hidden", "message", "my_routine", "needs_input", "workflows/ticket_driven_workflow"}) {
		t.Errorf("routines %v", names)
	}
	for command, eligible := range map[string]bool{"needs_input": false, "message": false, "hidden": true, "defaulted": true, "my_routine": true} {
		if o := option(t, listed, command); o["routine_eligible"] != eligible {
			t.Errorf("%s: %v", command, o)
		}
	}
	if mine := option(t, listed, "my_routine"); mine["label"] != "私の巡回" || mine["description"] != "私の巡回処理を実行します。" {
		t.Errorf("my_routine %v", mine)
	}
	if ticket := option(t, listed, "workflows/ticket_driven_workflow"); ticket["source"] != "template" || ticket["category"] != "workflow" ||
		ticket["label"] != "チケット駆動ワークフロー" || ticket["description"] != "対応可能なチケットまたは PR を1件取得し、AI CLIツールへ委譲します。" {
		t.Errorf("ticket %v", ticket)
	}
	if !slices.Contains(optionNames(c.options("/commands/options")), "summarize") {
		t.Error("summarize is not an option")
	}
	if routines := c.get("/commands/routine-options"); routines["default_command"] != "workflows/ticket_driven_workflow" {
		t.Errorf("default %v", routines["default_command"])
	}
	// A workspace's ticket workflow is the one listed and the default.
	c.write(filepath.Join(c.commands(), "workflows", "ticket_driven_workflow.md"), "---\nname: Local Ticket\nroutine: true\nbrain: none\n---\n")
	var tickets []map[string]any
	for _, o := range c.options("/commands/routine-options") {
		if o := o.(map[string]any); o["command"] == "workflows/ticket_driven_workflow" {
			tickets = append(tickets, o)
		}
	}
	if len(tickets) != 1 || tickets[0]["source"] != "workspace" || tickets[0]["label"] != "Local Ticket" {
		t.Errorf("tickets %v", tickets)
	}
}

func TestTheRoutineDefaultIsTheFirstEligibleRoutineOrNone(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	c.write(filepath.Join(c.commands(), "workflows", "ticket_driven_workflow.md"), "---\nroutine: true\nbrain: none\n---\n${needed}\n")
	c.write(filepath.Join(c.commands(), "zeta.md"), "---\nroutine: true\nbrain: none\n---\n")
	if chosen := c.get("/commands/routine-options")["default_command"]; chosen != "zeta" {
		t.Errorf("default %v", chosen)
	}
	if err := os.Remove(filepath.Join(c.commands(), "zeta.md")); err != nil {
		t.Fatal(err)
	}
	if chosen := c.get("/commands/routine-options")["default_command"]; chosen != "" {
		t.Errorf("default %v", chosen)
	}
}

// statusOf is the execution status of the shared file relative as
// revision, for person ("" for none named).
func (c *commandsFixture) statusOf(relative, revision, person string) map[string]any {
	path := "/commands/files/" + config.CommandFileID(relative) + "/execution-status?expected_revision=" + revision
	if person != "" {
		path += "&person=" + person
	}
	return c.get(path)
}

func revisionOf(t *testing.T, path string) string {
	t.Helper()
	return config.CommandFileRevision(must(os.ReadFile(path)))
}

func TestExecutionStatusMatchesTheEffectiveFileWithItsRequirements(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	greet := filepath.Join(c.commands(), "greet.md")
	c.write(greet, "---\nbrain: none\n---\nHi.\n")
	status := c.statusOf("greet.md", revisionOf(t, greet), "bot")
	if status["blocking_code"] != "command_requirement_missing" || status["matches_selected_file"] != false ||
		!sameJSON(t, status["blocking_context"], `{}`) || !slices.Equal(kinds(status), []string{"environment"}) {
		t.Errorf("the device refuses to run: %v", status)
	}
	// What blocks only the environment's readiness is a requirement, not the file.
	status = c.statusOf("greet.md", "stale", "bot")
	if !sameJSON(t, status, `{"matches_selected_file": false, "requirements": [], "blocking_code": "command_file_changed",
		"blocking_context": {"current_revision": "`+revisionOf(t, greet)+`"}}`) {
		t.Errorf("stale %v", status)
	}
}

func TestExecutionStatusBlocksASourceThatDoesNotValidate(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	broken := filepath.Join(c.commands(), "broken.md")
	for _, source := range []struct {
		bytes   string
		message string
		exact   string
	}{
		{"---\nargs:\n  - name: text\n---\n", "Command 'args' must be a mapping.", ""},
		{"\xff", "Command source must be valid UTF-8.", `{"message":"Command source must be valid UTF-8.","reason":"invalid_utf8"}`},
		{"---\nargs: [\n---\n", "Command frontmatter is not valid YAML.", ""},
		{"---\nrequires: [network]\n---\n", "Command 'requires' must be a list of: llm, cli_agent, code_hosting_service, ticket_service, chat_service.", ""},
	} {
		c.write(broken, source.bytes)
		status := c.statusOf("broken.md", revisionOf(t, broken), "bot")
		context := status["blocking_context"].(map[string]any)
		if status["blocking_code"] != "command_file_invalid_source" || len(status["requirements"].([]any)) != 0 || context["message"] != source.message ||
			source.exact != "" && !sameJSON(t, context, source.exact) {
			t.Errorf("%q: %v", source.bytes, status)
		}
		if strings.Contains(source.message, "YAML") {
			if _, line := context["line"].(string); !line {
				t.Errorf("line %v", context)
			}
			if _, column := context["column"].(string); !column {
				t.Errorf("column %v", context)
			}
		}
	}
}

func TestExecutionStatusReportsAMemberOverrideAndEvaluatesTheDefaultMember(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	greet := filepath.Join(c.commands(), "greet.md")
	c.write(greet, "---\nbrain: none\n---\n")
	c.write(filepath.Join(c.config(), "team", "members", "bot", "commands", "greet.md"), "---\nbrain: none\n---\n")
	for _, person := range []string{"bot", "Test", ""} {
		status := c.statusOf("greet.md", revisionOf(t, greet), person)
		if status["blocking_code"] != "command_file_shadowed" || !sameJSON(t, status["blocking_context"], `{"shadow_source":"member"}`) ||
			len(status["requirements"].([]any)) != 0 {
			t.Errorf("%q: %v", person, status)
		}
	}
	if status := c.statusOf("greet.md", revisionOf(t, greet), "ghost"); !sameJSON(t, status, `{"matches_selected_file": false, "requirements": [],
		"blocking_code": "person_not_found", "blocking_context": {"identifier": "ghost"}}`) {
		t.Errorf("ghost %v", status)
	}
	if status, answer := c.call("GET", "/commands/files/"+config.CommandFileID("greet.md")+"/execution-status", nil); status != http.StatusUnprocessableEntity {
		t.Errorf("no revision: %d %v", status, answer)
	}
}

// link makes link lead to target, in place of what is there.
func (c *commandsFixture) link(target, link string) {
	c.t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(link), 0o755), os.RemoveAll(link), os.Symlink(target, link)); err != nil {
		c.t.Fatal(err)
	}
}

// A definition a link takes outside the configuration says nothing of a
// command: the next one in the order does, and none is left without one.
func TestAnOptionReadsNoDefinitionOutsideTheConfiguration(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	c := newCommandsFixture(t, "ja", nil)
	outside := filepath.Join(c.Root, "outside.md")
	c.write(outside, "---\nname: Outside\ndescription: Outside\nroutine: true\nrequires: [chat_service]\n---\n${outside}\n")
	own := filepath.Join(c.config(), "team", "members", "bot", "commands")
	plain := func(name string) string { return "---\nname: " + name + "\nbrain: none\n---\n" }

	c.link(outside, filepath.Join(own, "member.md"))
	c.write(filepath.Join(c.commands(), "member.md"), plain("Shared"))
	c.link(outside, filepath.Join(c.commands(), "language.ja.md"))
	c.write(filepath.Join(c.commands(), "language.en.md"), plain("English"))
	c.link(outside, filepath.Join(c.commands(), "workflows", "ticket_driven_workflow.md"))
	c.link(outside, filepath.Join(c.commands(), "only.md"))
	c.write(filepath.Join(c.commands(), "real", "inside.md"), plain("Inside"))
	c.link(filepath.Join("real", "inside.md"), filepath.Join(c.commands(), "linked.md"))

	listed := c.options("/commands/options?person=bot")
	if names := optionNames(listed); !slices.Equal(names, []string{"language", "linked", "member", "real/inside"}) {
		t.Errorf("listed %v", names)
	}
	for command, label := range map[string]string{"member": "Shared", "language": "English", "linked": "Inside"} {
		if o := option(t, listed, command); o["label"] != label || o["description"] != "" || len(o["arguments"].([]any)) != 0 ||
			!slices.Equal(kinds(o), []string{"environment"}) {
			t.Errorf("%s: %v", command, o)
		}
	}
	ticket := option(t, c.options("/commands/routine-options?person=bot"), "workflows/ticket_driven_workflow")
	if ticket["source"] != "template" || ticket["label"] != "チケット駆動ワークフロー" {
		t.Errorf("ticket %v", ticket)
	}
	// Nor does it stand in the way of a new file of its name.
	c.link(outside, filepath.Join(c.commands(), "new.ja.md"))
	if status, answer := c.call("POST", "/commands/files", map[string]any{"command": "new", "format": "markdown"}); status != http.StatusOK {
		t.Errorf("new: %d %v", status, answer)
	}
}

// A subcommand named by a path is read only in the configuration: the run
// refuses any other, so what it declares is no need of the command.
func TestAnOptionNeedsNothingOfASubcommandOutsideTheConfiguration(t *testing.T) {
	t.Parallel()
	c := newCommandsFixture(t, "en", nil)
	outside := filepath.Join(c.Root, "outside.yml")
	c.write(outside, "requires: [chat_service]\n")
	c.write(filepath.Join(c.commands(), "shared", "child.yml"), "requires: [ticket_service]\n")
	climbing := filepath.ToSlash(must(filepath.Rel(c.commands(), outside)))
	for file, path := range map[string]string{
		"climbing.yml": climbing, "absolute.yml": filepath.ToSlash(outside), "inside.yml": "../commands/shared/child.yml",
	} {
		c.write(filepath.Join(c.commands(), file), "commands:\n  - path: '"+path+"'\n")
	}
	listed := c.options("/commands/options")
	for command, expected := range map[string][]string{
		"climbing": {"environment"}, "absolute": {"environment"}, "inside": {"environment", "ticket_service"},
	} {
		if got := kinds(option(t, listed, command)); !slices.Equal(got, expected) {
			t.Errorf("%s: %v", command, got)
		}
	}
}

// Commands directories a link takes outside are not even listed, so what is
// wrong there is no error of the screen's.
func TestTheOptionsListNoDirectoryOutsideTheConfiguration(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	c := newCommandsFixture(t, "en", nil)
	outside := filepath.Join(c.Root, "outside")
	c.write(filepath.Join(outside, "taken.md"), "Outside.\n")
	c.link(outside, c.commands())
	c.link(filepath.Join(outside, "taken.md"), filepath.Join(c.config(), "team", "members", "bot", "commands"))
	if options := c.options("/commands/options?person=bot"); len(options) != 0 {
		t.Errorf("listed %v", options)
	}
}
