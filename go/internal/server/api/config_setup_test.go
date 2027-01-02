package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/setup"
	"guildbotics/go/internal/workspace"
)

type setupFixture struct {
	*servertest.Fixture
	pkg string
}

func newSetupFixture(t *testing.T, opts servertest.Options) setupFixture {
	t.Helper()
	if opts.Package == "" {
		opts.Package = must(filepath.Abs("../../../../guildbotics"))
	}
	f := servertest.New(t, opts)
	f.Keys.Set(servertest.Fixed)
	return setupFixture{f, opts.Package}
}

func (f setupFixture) config() string { return filepath.Join(f.Workspace(), ".guildbotics", "config") }
func (f setupFixture) identity() string {
	return filepath.Join(f.Root, "identity", ".guildbotics", "config")
}

func (f setupFixture) request(t *testing.T, method, path string, body any, want int, headers ...string) servertest.Response {
	t.Helper()
	response := f.Call(t, method, api.Prefix+path, body, headers...)
	if response.Status != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, response.Status, want, response.Body)
	}
	return response
}

func (f setupFixture) result(t *testing.T, method, path string, body any, want int) map[string]any {
	t.Helper()
	return f.request(t, method, path, body, want).JSON(t)
}

func (f setupFixture) init(t *testing.T, options map[string]any) map[string]any {
	t.Helper()
	form := map[string]any{"language": "en", "config_dir": f.config()}
	maps.Copy(form, options)
	return f.result(t, "POST", "/config/init", form, 200)
}

func agentSetup(id string) map[string]any {
	return map[string]any{"person_id": id, "person_name": "Test", "person_type": "agent", "is_active": true}
}

func (f setupFixture) add(t *testing.T, form map[string]any) map[string]any {
	t.Helper()
	form = maps.Clone(form)
	form["config_dir"] = f.config()
	return f.result(t, "POST", "/config/members", form, 200)
}

func configValue(t *testing.T, path string) map[string]any {
	t.Helper()
	value, err := config.ParseYAML(string(fileBytes(t, path)))
	if err != nil {
		t.Fatal(err)
	}
	return value.(map[string]any)
}

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	value, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s: want absent, got %v", path, err)
	}
}

func wantConfigCode(t *testing.T, response map[string]any, code string) {
	t.Helper()
	if response["code"] != code {
		t.Fatalf("want %s, got %v", code, response)
	}
}

func TestConfigProjectRoundTripRevisionsAndWorkspaceSecrets(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	wantConfigCode(t, f.result(t, "GET", "/config/project", nil, 400), "project_not_found")
	form := map[string]any{"language": "en", "description": "Ours", "llm_api_type": "openai", "cli_agent": "codex", "provider_api_keys": map[string]string{"openai": "sk-synthetic"}}
	created := f.init(t, form)
	files := []string{"intelligences/cli_agent_mapping.yml", "intelligences/model_mapping.yml", "team/project.yml"}
	revisions := created["revisions"].(map[string]any)
	if !reflect.DeepEqual(slices.Sorted(maps.Keys(revisions)), files) {
		t.Fatalf("project revisions = %v", revisions)
	}
	for _, name := range files {
		if revisions[name] != config.BlobID(fileBytes(t, filepath.Join(f.config(), name))) {
			t.Fatalf("incorrect revision for %s", name)
		}
	}
	view := f.result(t, "GET", "/config/project", nil, 200)
	if !reflect.DeepEqual(view["revisions"], revisions) || view["config_dir"] != f.config() || view["description"] != "Ours" || view["llm_api_type"] != "openai" || view["cli_agent"] != "codex" {
		t.Fatalf("project view %v", view)
	}
	if view["provider_api_keys"].(map[string]any)["openai"] != true {
		t.Fatal("saved key presence missing")
	}
	assertMissing(t, filepath.Join(f.Workspace(), ".env"))
	assertMissing(t, filepath.Join(f.identity(), "secrets.yml"))
	if keys := configValue(t, filepath.Join(f.config(), "secrets.yml")); keys["keys"] == nil {
		t.Fatal("no workspace secret index")
	}
	err := filepath.WalkDir(f.Root, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && bytes.Contains(fileBytes(t, path), []byte("sk-synthetic")) {
			t.Errorf("secret in %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	update := map[string]any{"language": "ja", "description": "changed", "config_dir": f.config(), "expected_revisions": revisions,
		"provider_api_keys": map[string]string{"gemini": "synthetic-second"}}
	saved := f.result(t, "PUT", "/config/project", update, 200)
	view = f.result(t, "GET", "/config/project", nil, 200)
	keys := view["provider_api_keys"].(map[string]any)
	if keys["openai"] != true || keys["gemini"] != true || !reflect.DeepEqual(view["revisions"], saved["revisions"]) || view["cli_agent"] != "codex" {
		t.Fatalf("project update %v", view)
	}
	wantConfigCode(t, f.result(t, "PUT", "/config/project", update, 409), "config_changed")
	update["expected_revisions"] = saved["revisions"]
	f.request(t, "PUT", "/config/project", update, 200)
	delete(update, "expected_revisions")
	f.request(t, "PUT", "/config/project", update, 200)
}

func TestConfigProjectRoundTripWithNullDescription(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	project := filepath.Join(f.config(), "team", "project.yml")
	replaceFixtureFile(t, project, "language: en\ndescription:\n")

	view := f.result(t, "GET", "/config/project", nil, 200)
	if view["description"] != "" {
		t.Errorf("null description returned as %q", view["description"])
	}
	form := map[string]any{"config_dir": f.config(), "language": view["language"],
		"description": view["description"], "expected_revisions": view["revisions"]}
	f.request(t, "PUT", "/config/project", form, 200)
	if value := configValue(t, project)["description"]; value != nil && value != "" {
		t.Errorf("saved description = %q, want empty", value)
	}
}

func TestConfigProjectRejectsUnavailableSecretStore(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "ja"} {
		t.Run(lang, func(t *testing.T) {
			f := newSetupFixture(t, servertest.Options{})
			f.init(t, map[string]any{"provider_api_keys": map[string]string{"openai": "sk-synthetic"}})
			f.Keys.Set(servertest.Locked)
			check := func(f setupFixture, method, path string, body any) {
				t.Helper()
				response := f.request(t, method, path, body, 503, "X-GuildBotics-Language", lang)
				answer := response.JSON(t)
				wantConfigCode(t, answer, "secret_store_unavailable")
				msg, _ := answer["message"].(string)
				prefix := strings.TrimSpace(base.T(lang, "app_api.errors.secret_store_unavailable", "reason", ""))
				if !strings.HasPrefix(msg, prefix) || strings.TrimSpace(msg) == prefix ||
					strings.Contains(msg, "%{") || strings.Contains(msg, "sk-synthetic") || strings.Contains(msg, "sk-replacement") ||
					!reflect.DeepEqual(answer["context"], map[string]any{}) {
					t.Fatalf("%s %s: invalid secret-store response", method, path)
				}
			}
			cipher := filepath.Join(f.Workspace(), ".guildbotics", "local", "secrets.enc.json")
			before := configBytes(t, f.config(), cipher)
			check(f, "POST", "/scheduler/start", nil)
			check(f, "GET", "/config/project", nil)
			check(f, "PUT", "/config/project", map[string]any{"config_dir": f.config(), "language": "en",
				"description": "refused update", "provider_api_keys": map[string]string{"openai": "sk-replacement"}})
			if !reflect.DeepEqual(configBytes(t, f.config(), cipher), before) {
				t.Fatal("locked store changed project files")
			}
			other := newSetupFixture(t, servertest.Options{})
			other.Keys.Set(servertest.Locked)
			check(other, "POST", "/config/init", map[string]any{"config_dir": other.config(), "language": "en",
				"provider_api_keys": map[string]string{"openai": "sk-replacement"}})
			assertMissing(t, other.config())
			assertMissing(t, filepath.Join(other.Workspace(), ".guildbotics", "local", "secrets.enc.json"))
		})
	}
}

func TestConfigProjectRejectsInvalidServiceUpdates(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, map[string]any{"services": map[string]any{"ticket_service": map[string]any{"name": "branvil"}}})
	for _, id := range []string{"alice", "bob"} {
		f.add(t, agentSetup(id))
	}
	project := filepath.Join(f.config(), "team", "project.yml")
	if got := configValue(t, filepath.Join(f.config(), "team", "members", "alice", "member.yml"))["routine_commands"]; !reflect.DeepEqual(got, []any{"workflows/ticket_driven_workflow"}) {
		t.Fatalf("new member routine commands: %v", got)
	}
	f.request(t, "PUT", "/config/project/default-person", map[string]any{"person_id": "alice"}, 200)
	f.request(t, "DELETE", "/config/members/bob", nil, 200)
	if configValue(t, project)["default_person_id"] != "alice" {
		t.Fatal("removing another member cleared the default")
	}
	f.request(t, "DELETE", "/config/members/alice", nil, 200)
	if configValue(t, project)["default_person_id"] != nil {
		t.Fatal("removed default member remained selected")
	}
	if got := configValue(t, filepath.Join(f.config(), "team", "project.yml"))["services"]; !reflect.DeepEqual(got, map[string]any{"ticket_service": map[string]any{"name": "branvil"}}) {
		t.Fatalf("ticket service: %v", got)
	}
	before := configBytes(t, f.config())
	for _, services := range []map[string]any{
		{"ticket_service": map[string]any{"name": "beta"}},
		{"ticket_service": map[string]any{"name": "jira"}},
		{"ticket_service": map[string]any{}},
		{"wiki_service": map[string]any{"name": "alpha"}},
	} {
		form := map[string]any{"config_dir": f.config(), "language": "en", "description": "refused update", "services": services}
		wantConfigCode(t, f.result(t, "PUT", "/config/project", form, 422), "validation_error")
		if !reflect.DeepEqual(configBytes(t, f.config()), before) {
			t.Fatalf("refused services changed configuration: %v", services)
		}
	}
}

func TestConfigProjectPreservesUneditedFieldsAndRefusesStaleOrMalformedFiles(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	project := filepath.Join(f.config(), "team", "project.yml")
	models := filepath.Join(f.config(), "intelligences", "model_mapping.yml")
	replaceFixtureFile(t, project, "language: en\nname: retained\ndefault_person_id: alex\nservices: {chat_service: {name: Slack, base_url: https://slack.invalid/api}}\n")
	replaceFixtureFile(t, models, "default: models/anthropic/custom.yml\nanthropic: models/anthropic/custom.yml\nother: models/other/default.yml\n")
	view := f.result(t, "GET", "/config/project", nil, 200)
	if view["llm_api_type"] != "anthropic" || view["services"].(map[string]any)["chat_service"].(map[string]any)["name"] != "slack" {
		t.Fatalf("project view %v", view)
	}
	form := map[string]any{"language": "ja", "config_dir": f.config(), "expected_revisions": view["revisions"]}
	replaceFixtureFile(t, models, "default: models/anthropic/changed.yml\nother: models/other/default.yml\n")
	wantConfigCode(t, f.result(t, "PUT", "/config/project", form, 409), "config_changed")
	form["expected_revisions"] = f.result(t, "GET", "/config/project", nil, 200)["revisions"]
	f.request(t, "PUT", "/config/project", form, 200)
	current := configValue(t, project)
	if current["name"] != "retained" || current["default_person_id"] != "alex" || current["services"] != nil || configValue(t, models)["default"] != "models/anthropic/changed.yml" {
		t.Fatalf("saved project %v", current)
	}
	cli := filepath.Join(f.config(), "intelligences", "cli_agent_mapping.yml")
	if err := os.Remove(cli); err != nil {
		t.Fatal(err)
	}
	form["expected_revisions"] = f.result(t, "GET", "/config/project", nil, 200)["revisions"]
	if form["expected_revisions"].(map[string]any)["intelligences/cli_agent_mapping.yml"] != "" {
		t.Fatal("missing CLI mapping has a revision")
	}
	replaceFixtureFile(t, cli, "default: claude\n")
	wantConfigCode(t, f.result(t, "PUT", "/config/project", form, 409), "config_changed")
	if string(fileBytes(t, cli)) != "default: claude\n" {
		t.Fatal("new CLI mapping was replaced")
	}
	form["expected_revisions"] = map[string]any{"../outside": ""}
	wantConfigCode(t, f.result(t, "PUT", "/config/project", form, 400), "config_revision_invalid")
	delete(form, "expected_revisions")
	replaceFixtureFile(t, project, "invalid: [\n")
	f.request(t, "PUT", "/config/project", form, 500)
	if string(fileBytes(t, project)) != "invalid: [\n" {
		t.Fatal("invalid project overwritten")
	}
}

func TestConfigInitValidatesLocationAndServicesAndCopiesTemplates(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.request(t, "POST", "/config/init", map[string]any{"language": "en", "config_dir": f.config(), "services": map[string]any{"ticket_service": map[string]any{"name": "slack"}}}, 422)
	assertMissing(t, filepath.Join(f.config(), "team", "project.yml"))
	assertMissing(t, filepath.Join(f.Data(), "workspaces.json"))
	f.request(t, "POST", "/config/init", map[string]any{"language": "en", "config_dir": f.config(), "llm_api_type": "../unsafe"}, 422)
	f.init(t, map[string]any{"language": "ja"})
	for _, name := range []string{"intelligences/cli_agents/codex/default.yml", "intelligences/cli_agents/claude/default.yml", "intelligences/cli_agents/grok/default.yml"} {
		want := fileBytes(t, filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates", name))
		if got := fileBytes(t, filepath.Join(f.config(), name)); !bytes.Equal(got, want) {
			t.Errorf("changed template %s", name)
		}
	}
	first := fileBytes(t, filepath.Join(f.config(), "commands", "translate.md"))
	want := fileBytes(t, filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates", "sample_commands", "ja", "translate.md"))
	if !bytes.Equal(first, want) {
		t.Fatal("sample differs from template")
	}
	custom := filepath.Join(f.config(), "intelligences", "cli_agents", "codex", "default.yml")
	replaceFixtureFile(t, custom, "edited\n")
	f.request(t, "PUT", "/config/project", map[string]any{"language": "en", "config_dir": f.config()}, 200)
	if string(fileBytes(t, custom)) != "edited\n" || !bytes.Equal(fileBytes(t, filepath.Join(f.config(), "commands", "translate.md")), first) {
		t.Fatal("update overwrote sample or CLI definition")
	}
}

// The samples go only where there are no commands, those a link leads to
// included.
func TestSavingTheProjectWritesNothingWhereCommandsAreLinks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	for _, linked := range []string{"directory", "file"} {
		f := newSetupFixture(t, servertest.Options{})
		f.init(t, nil)
		commands, stored := filepath.Join(f.config(), "commands"), filepath.Join(f.config(), "stored")
		samples, err := filepath.Glob(filepath.Join(commands, "*.md"))
		if err != nil || len(samples) == 0 {
			t.Fatalf("the samples: %v, %v", samples, err)
		}
		name := filepath.Base(samples[0])
		if err := os.RemoveAll(commands); err != nil {
			t.Fatal(err)
		}
		replaceFixtureFile(t, filepath.Join(stored, name), "edited\n")
		link, target := commands, stored
		if linked == "file" {
			if err := os.Mkdir(commands, 0o755); err != nil {
				t.Fatal(err)
			}
			link, target = filepath.Join(commands, name), filepath.Join(stored, name)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		before := fixtureFiles(t, f.Workspace())
		refused := f.result(t, "PUT", "/config/project", map[string]any{"language": "ja", "config_dir": f.config()}, 400)
		wantConfigCode(t, refused, "unsafe_host_path")
		if !strings.Contains(fmt.Sprint(refused["message"]), link) {
			t.Errorf("a linked %s: %v", linked, refused)
		}
		if after := fixtureFiles(t, f.Workspace()); !maps.Equal(before, after) {
			t.Errorf("a linked %s: %v became %v", linked, before, after)
		}
	}
}

// The member's directory is reached through a directory outside, so removing
// it is refused: before the member's credentials go.
func TestARefusedIdentityDeletionKeepsTheMembersCredentials(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, map[string]any{"provider_api_keys": map[string]string{"openai": "synthetic-model-key"}})
	form := agentSetup("alice")
	form["accounts"] = map[string]any{"slack": map[string]string{"bot_token": "xoxb-synthetic"}}
	f.add(t, form)
	members, outside, stored := filepath.Join(f.config(), "team", "members"), filepath.Join(f.Root, "outside"), filepath.Join(f.config(), "stored")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(members, "alice"), stored); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(members); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{members: outside, filepath.Join(outside, "alice"): stored} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	f.request(t, "DELETE", "/identities/alice", nil, 400)
	if target, err := os.Readlink(filepath.Join(outside, "alice")); err != nil || target != stored {
		t.Errorf("the outside link is %q, %v", target, err)
	}
	if err := errors.Join(os.Remove(members), os.Mkdir(members, 0o755), os.Rename(stored, filepath.Join(members, "alice"))); err != nil {
		t.Fatal(err)
	}
	account := f.result(t, "GET", "/config/members/alice", nil, 200)["accounts"].(map[string]any)["slack"].(map[string]any)
	if account["has_bot_token"] != true {
		t.Errorf("the credentials are gone: %v", account)
	}
}

func TestConfigMemberFormsWriteSeparateFilesAndKeepUneditedIdentity(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, map[string]any{"provider_api_keys": map[string]string{"openai": "synthetic-model-key"}, "services": map[string]any{"ticket_service": map[string]any{"name": "branvil"}, "chat_service": map[string]any{"name": "slack"}}})
	form := agentSetup("alice")
	otherMember := agentSetup("bob")
	otherMember["accounts"] = map[string]any{"slack": map[string]string{"bot_token": "xoxb-bob"}}
	f.add(t, otherMember)
	form["chat_channels"] = []string{"  #general ", "C01234567"}
	form["chat_channel_participation"] = map[string]string{" #general ": "SOCIAL", "C01234567": " muted "}
	form["task_schedules"] = []any{map[string]any{"command": "  tidy  ", "schedules": []string{" 0 6 * * * ", " "}}}
	form["accounts"] = map[string]any{"slack": map[string]any{"bot_token": "xoxb-synthetic", "app_token": "xapp-synthetic"}}
	added := f.add(t, form)
	identity := filepath.Join(f.identity(), "team", "members", "alice", "identity.yml")
	member := filepath.Join(f.config(), "team", "members", "alice", "member.yml")
	outside := filepath.Join(f.Root, "not-a-member")
	replaceFixtureFile(t, filepath.Join(outside, "keep"), "unrelated")
	basetest.Link(t, outside, filepath.Join(filepath.Dir(member), "linked"), true)
	oldIdentity, oldMember := fileBytes(t, identity), fileBytes(t, member)
	rev := added["revisions"].(map[string]any)
	if rev["team/members/alice/identity.yml"] != config.BlobID(oldIdentity) || rev["team/members/alice/member.yml"] != config.BlobID(oldMember) {
		t.Fatal("save revisions are not the written bytes")
	}
	participation := configValue(t, member)
	if strings.Contains(string(oldIdentity), "synthetic") || strings.Contains(string(oldMember), "synthetic") || len(participation["routine_commands"].([]any)) != 1 ||
		!reflect.DeepEqual(participation["task_schedules"], []any{map[string]any{"command": "tidy", "schedules": []any{"0 6 * * *"}}}) {
		t.Fatalf("unexpected participation %s", oldMember)
	}
	chats := participation["message_channels"].([]any)
	if chats[0].(map[string]any)["chat"].(map[string]any)["channel_name"] != "general" || chats[1].(map[string]any)["chat"].(map[string]any)["channel_id"] != "C01234567" {
		t.Fatalf("channels %v", chats)
	}
	view := f.result(t, "GET", "/config/members/alice", nil, 200)
	account := view["accounts"].(map[string]any)["slack"].(map[string]any)
	if account["has_bot_token"] != true || account["has_app_token"] != true || view["participating"] != true ||
		!reflect.DeepEqual(view["chat_channel_participation"], map[string]any{"general": "social", "C01234567": "muted"}) {
		t.Fatalf("saved member view %v", view)
	}
	team := f.result(t, "GET", "/team", nil, 200)
	if team["default_person_id"] != "alice" || team["members"].([]any)[0].(map[string]any)["roles"] != nil {
		t.Fatalf("team %v", team)
	}
	chosen := f.result(t, "PUT", "/config/project/default-person", map[string]any{"person_id": "alice"}, 200)
	if read := f.result(t, "GET", "/config/project", nil, 200); !reflect.DeepEqual(chosen["revisions"], read["revisions"]) {
		t.Fatal("default-person receipt differs from persisted revisions")
	}
	form["config_dir"] = f.config()
	form["expected_revisions"] = view["revisions"]
	form["accounts"] = map[string]any{"slack": map[string]any{"bot_token": " ", "app_token": " "}}
	form["person_name"], form["git_email"] = "Alice B", "a@example.com"
	f.request(t, "PUT", "/config/members/alice", form, 200)
	if got := configValue(t, identity); !reflect.DeepEqual(got["account_info"], map[string]any{"git_user": "Alice B", "git_email": "a@example.com"}) ||
		got["profile"] != nil {
		t.Fatalf("member update stored %v", got)
	}
	wantConfigCode(t, f.result(t, "PUT", "/config/members/alice", form, 409), "config_changed")
	removed := f.result(t, "DELETE", "/config/members/alice", nil, 200)
	if !reflect.DeepEqual(removed["revisions"], map[string]any{"team/members/alice/member.yml": ""}) {
		t.Fatal(removed)
	}
	assertMissing(t, filepath.Dir(member))
	if string(fileBytes(t, filepath.Join(outside, "keep"))) != "unrelated" {
		t.Fatal("member removal followed a symbolic link")
	}
	view = f.result(t, "GET", "/config/members/alice", nil, 200)
	account = view["accounts"].(map[string]any)["slack"].(map[string]any)
	if account["has_bot_token"] != true || view["participating"] != false || configValue(t, filepath.Join(f.config(), "team", "project.yml"))["default_person_id"] != nil {
		t.Fatal("removal changed identity or kept its default")
	}
	deleted := f.result(t, "DELETE", "/identities/alice", nil, 200)
	if !reflect.DeepEqual(deleted["revisions"], map[string]any{"team/members/alice/identity.yml": ""}) {
		t.Fatal(deleted)
	}
	repo := must(config.NewRepository(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())))
	device := config.DeviceKey{Keychain: f.Keys, MachineRoot: filepath.Dir(f.Data())}
	if keys := must(repo.Secrets(config.IdentityScope, device).Values()); !maps.Equal(keys, map[string]string{"BOB_SLACK_BOT_TOKEN": "xoxb-bob"}) {
		t.Fatal("identity deletion did not remove only Alice's tokens")
	}
	if keys := must(repo.Secrets(config.WorkspaceScope, device).Values()); !maps.Equal(keys, map[string]string{"OPENAI_API_KEY": "synthetic-model-key"}) {
		t.Fatal("identity deletion changed workspace credentials")
	}
	deleted = f.result(t, "DELETE", "/identities/bob", nil, 200)
	if !reflect.DeepEqual(deleted["revisions"], map[string]any{"team/members/bob/identity.yml": "", "team/members/bob/member.yml": ""}) {
		t.Fatal(deleted)
	}
	assertMissing(t, filepath.Dir(identity))
	wantConfigCode(t, f.result(t, "GET", "/config/members/alice", nil, 400), "person_not_found")
}

func TestConfigMemberRefusalsPreserveFilesAndSecrets(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	form := agentSetup("alice")
	form["config_dir"] = f.config()
	for _, name := range []string{"is_active", "person_type"} {
		invalid := maps.Clone(form)
		delete(invalid, name)
		wantConfigCode(t, f.result(t, "POST", "/config/members", invalid, 422), "validation_error")
	}
	for _, entry := range []map[string]any{{"command": " ", "schedules": []string{"0 6 * * *"}}, {"command": "tidy", "schedules": []string{"0 6 * *"}}} {
		form["task_schedules"] = []any{entry}
		wantConfigCode(t, f.result(t, "POST", "/config/members", form, 422), "validation_error")
	}
	delete(form, "task_schedules")
	wantConfigCode(t, f.result(t, "PUT", "/config/members/bob", form, 400), "person_id_mismatch")
	form["accounts"] = map[string]any{"branvil": map[string]any{}}
	f.request(t, "POST", "/config/members", form, 422)
	form["accounts"] = map[string]any{"slack": map[string]any{"bot_token": "xoxb-synthetic"}}
	f.Keys.Set(servertest.Locked)
	wantConfigCode(t, f.result(t, "POST", "/config/members", form, 503), "secret_store_unavailable")
	assertMissing(t, filepath.Join(f.identity(), "team", "members", "alice", "identity.yml"))
	assertMissing(t, filepath.Join(f.config(), "team", "members", "alice", "member.yml"))
	f.Keys.Set(servertest.Fixed)
	form["person_id"] = "same-one"
	f.add(t, form)
	form["person_id"] = "same_one"
	wantConfigCode(t, f.result(t, "POST", "/config/members", form, 400), "person_env_prefix_conflict")
	assertMissing(t, filepath.Join(f.identity(), "team", "members", "same_one"))
}

func TestConfigMemberIdentityAndParticipationRoundTripAndOmitClearedFields(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	const memberPath = "/config/members/alice"
	person := agentSetup("alice")
	person["config_dir"], person["person_name"], person["git_email"] = f.config(), "{Ann}", "a@example.com"
	person["speaking_style"] = "{calm}"
	person["chat_channels"] = []string{"room"}
	person["routine_commands"] = []string{"workflows/x", " check --all ", " "}
	person["task_schedules"] = []map[string]any{
		{"command": " report --daily ", "schedules": []string{"0 9 * * 1", " 30 17 * * 5 ", ""}},
		{"command": "weekly", "schedules": []string{"0 0 * * 0"}},
	}
	f.add(t, person)
	identity := filepath.Join(f.identity(), "team", "members", "alice", "identity.yml")
	participation := filepath.Join(f.config(), "team", "members", "alice", "member.yml")
	savedIdentity := configValue(t, identity)
	wantIdentity := map[string]any{
		"account_info": map[string]any{"git_user": "{Ann}", "git_email": "a@example.com"},
		"name":         "{Ann}", "person_id": "alice", "person_type": "agent",
		"speaking_style": "{calm}",
	}
	if !reflect.DeepEqual(savedIdentity, wantIdentity) {
		t.Fatalf("identity = %v, want %v", savedIdentity, wantIdentity)
	}
	savedMember := configValue(t, participation)
	wantKeys := []string{"is_active", "message_channels", "routine_commands", "task_schedules"}
	if got := slices.Sorted(maps.Keys(savedMember)); !slices.Equal(got, wantKeys) {
		t.Fatalf("participation fields = %v, want %v", got, wantKeys)
	}
	routine := []any{"workflows/x", "check --all"}
	schedules := []any{
		map[string]any{"command": "report --daily", "schedules": []any{"0 9 * * 1", "30 17 * * 5"}},
		map[string]any{"command": "weekly", "schedules": []any{"0 0 * * 0"}},
	}
	if !reflect.DeepEqual(savedMember["routine_commands"], routine) || !reflect.DeepEqual(savedMember["task_schedules"], schedules) {
		t.Fatal(savedMember)
	}
	got := f.result(t, "GET", memberPath, nil, 200)
	for key, want := range map[string]any{"person_name": "{Ann}", "git_email": "a@example.com", "speaking_style": "{calm}",
		"routine_commands": routine, "task_schedules": schedules,
	} {
		if !reflect.DeepEqual(got[key], want) {
			t.Fatalf("member %s = %v, want %v", key, got[key], want)
		}
	}
	cleared := map[string]any{"config_dir": f.config(), "person_id": "alice", "person_name": "Ann", "person_type": "agent", "is_active": false, "expected_revisions": got["revisions"]}
	f.request(t, "PUT", memberPath, cleared, 200)
	if fields := slices.Sorted(maps.Keys(configValue(t, participation))); !slices.Equal(fields, []string{"is_active"}) {
		t.Fatalf("cleared participation fields: %v", fields)
	}
	wantCleared := map[string]any{"account_info": map[string]any{"git_user": "Ann"}, "name": "Ann", "person_id": "alice", "person_type": "agent"}
	if got := configValue(t, identity); !reflect.DeepEqual(got, wantCleared) {
		t.Fatalf("cleared identity %v", got)
	}
}

func TestConfigMemberRoundTripWithNullFields(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	identity := filepath.Join(f.identity(), "team", "members", "alice", "identity.yml")
	member := filepath.Join(f.config(), "team", "members", "alice", "member.yml")
	replaceFixtureFile(t, identity, "person_id: alice\nname: Test\nperson_type: agent\nspeaking_style:\naccount_info:\n  git_email:\n")
	replaceFixtureFile(t, member, "is_active: true\nmessage_channels:\n- name:\n  chat: {enabled: true}\nroutine_commands: [null]\n")

	const memberPath = "/config/members/alice"
	view := f.result(t, "GET", memberPath, nil, 200)
	if view["speaking_style"] != "" || view["git_email"] != "" || !reflect.DeepEqual(view["chat_channels"], []any{}) {
		t.Errorf("null fields returned as speaking_style=%q, git_email=%q, chat_channels=%v",
			view["speaking_style"], view["git_email"], view["chat_channels"])
	}
	if !reflect.DeepEqual(view["routine_commands"], []any{}) {
		t.Errorf("null routine command returned as %v", view["routine_commands"])
	}
	form := map[string]any{"config_dir": f.config(), "person_id": view["person_id"],
		"person_name": view["person_name"], "person_type": view["person_type"], "is_active": view["is_active"],
		"speaking_style": view["speaking_style"], "git_email": view["git_email"],
		"chat_channels": view["chat_channels"], "routine_commands": view["routine_commands"], "expected_revisions": view["revisions"]}
	f.request(t, "PUT", memberPath, form, 200)
	saved := configValue(t, identity)
	account := saved["account_info"].(map[string]any)
	if style, email := saved["speaking_style"], account["git_email"]; (style != nil && style != "") || (email != nil && email != "") {
		t.Errorf("saved speaking_style=%q, git_email=%q, want empty", style, email)
	}
	participation := configValue(t, member)
	if participation["message_channels"] != nil || participation["routine_commands"] != nil {
		t.Errorf("saved phantom channels or commands: %v", participation)
	}
}

func TestConfigMemberOrphansCanBeReadAndRemoved(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "old name", "member.yml"), "is_active: true\n")
	if got := f.result(t, "GET", "/config/members/old%20name", nil, 200); got["participating"] != true || got["roles"] != nil {
		t.Fatalf("old member %v", got)
	}
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "empty", "unrelated.yml"), "unused")
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "members", "legacy", "member.yml"),
		"task_schedules: [{command: keep, schedules: [' 0 6 * * * ', ' ']}, {command: ' ', schedules: []}, {command: skip, schedules: ['0 6 * *']}]\n")
	legacy := f.result(t, "GET", "/config/members/legacy", nil, 200)
	if !reflect.DeepEqual(legacy["task_schedules"], []any{map[string]any{"command": "keep", "schedules": []any{"0 6 * * *"}}}) {
		t.Fatalf("legacy schedules %v", legacy["task_schedules"])
	}
	wantConfigCode(t, f.result(t, "GET", "/config/members/empty", nil, 400), "person_not_found")
	f.request(t, "DELETE", "/config/members/old%20name", nil, 200)
}

func TestUnreadableMemberSettingsRefuseReadAndSave(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	for _, test := range []struct{ id, root, name, contents, reason string }{
		{"alice", f.identity(), "identity.yml", "\xff", "UTF-8"},
		{"bob", f.config(), "member.yml", "is_active: [\n", "YAML"},
	} {
		form := agentSetup(test.id)
		f.add(t, form)
		form["config_dir"] = f.config()
		path := filepath.Join(test.root, "team", "members", test.id, test.name)
		replaceFixtureFile(t, path, test.contents)
		for _, method := range []string{"GET", "PUT"} {
			var body any
			if method == "PUT" {
				body = form
			}
			got := f.result(t, method, "/config/members/"+test.id, body, 400)
			message := fmt.Sprint(got["message"])
			if !strings.Contains(message, path) || !strings.Contains(message, test.reason) || string(fileBytes(t, path)) != test.contents {
				t.Fatalf("%s %s: %v", method, path, got)
			}
		}
	}
	team := f.result(t, "GET", "/team", nil, 200)
	for _, id := range []string{"alice", "bob"} {
		diagnosticRow(t, team["members"], "person_id", id)
	}
}

// sharedConfigRequests names each shared configuration writer and produces
// the request its screen sends. The route catalog test accounts for every
// mutation using this list and the other write destinations.
type configWriteRequest struct {
	body    any
	headers []string
	query   string
}

func sharedConfigRequests(t *testing.T, configDir string) map[string]configWriteRequest {
	t.Helper()
	picture, mime := avatarForm(t, "a.png", "png")
	member := agentSetup("agent1")
	member["config_dir"], member["person_name"] = configDir, "Changed Name"
	member["is_active"] = false
	return map[string]configWriteRequest{
		"PUT /config/intelligences":                     {body: map[string]any{"config_dir": configDir, "model_mapping": map[string]any{"default": "models/openai/default.yml"}}},
		"POST /config/init":                             {body: map[string]any{"language": "en", "config_dir": configDir}},
		"PUT /config/project":                           {body: map[string]any{"language": "ja", "config_dir": configDir}},
		"PUT /config/project/default-person":            {body: map[string]any{"person_id": "agent1"}},
		"POST /config/members":                          {body: maps.Clone(member)},
		"PUT /config/members/{name}":                    {body: member},
		"DELETE /config/members/{name}":                 {},
		"POST /config/members/{name}/avatar":            {body: picture, headers: []string{"Content-Type", mime}},
		"POST /config/members/{name}/avatar/{provider}": {},
		"DELETE /identities/{name}":                     {},
		"PUT /transcripts/settings":                     {body: map[string]any{"detail": "full", "retention_days": 7}},
		"POST /commands/files":                          {body: map[string]any{"command": "lock_create", "format": "markdown"}},
		"PUT /commands/files/{id}":                      {body: map[string]any{"content": "Updated"}},
		"DELETE /commands/files/{id}":                   {},
		"POST /commands/author/apply": {body: map[string]any{"changes": []config.Change{{
			Operation: config.OperationCreate, Command: "lock_apply", Format: "markdown",
			RelativePath: "lock_apply.md", Content: "Proposed command",
		}}}},
	}
}

func configBytes(t *testing.T, roots ...string) map[string][32]byte {
	t.Helper()
	files := map[string][32]byte{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() {
				files[path] = sha256.Sum256(fileBytes(t, path))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func TestConfigWritesUseTheSharedLocksAndReadOnlyListsRemainAvailable(t *testing.T) {
	t.Parallel()
	f, slack := slackSetupFixture(t)
	requests := sharedConfigRequests(t, f.config())
	// Use an existing member and both current revisions, as the editor does.
	requests["POST /config/members"].body.(map[string]any)["expected_revisions"] =
		f.result(t, "GET", "/config/members/agent1", nil, 200)["revisions"]
	command := f.result(t, "POST", "/commands/files", map[string]any{"command": "lock_existing", "format": "markdown"}, 200)
	commandID, revision := command["id"].(string), command["revision"].(string)
	requests["PUT /commands/files/{id}"].body.(map[string]any)["expected_revision"] = revision
	requests["DELETE /commands/files/{id}"] = configWriteRequest{query: "?expected_revision=" + url.QueryEscape(revision)}
	for _, root := range []string{filepath.Join(f.Root, "identity"), f.Workspace()} {
		t.Run(filepath.Base(root), func(t *testing.T) {
			lock, err := base.AcquireIdentityLock(root, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Release()
			roots := []string{f.config(), f.identity(), filepath.Join(filepath.Dir(f.identity()), "local", "secrets.enc.json")}
			before := configBytes(t, roots...)
			for _, route := range slices.Sorted(maps.Keys(requests)) {
				t.Run(route, func(t *testing.T) {
					method, path, _ := strings.Cut(route, " ")
					path = strings.NewReplacer("{name}", "agent1", "{provider}", "slack", "{id}", commandID).Replace(path)
					request := requests[route]
					answer := f.request(t, method, path+request.query, request.body, 503, request.headers...).JSON(t)
					wantConfigCode(t, answer, "config_busy")
					if !reflect.DeepEqual(configBytes(t, roots...), before) {
						t.Fatal("refused writer changed shared configuration")
					}
				})
			}
			wantConfigCode(t, f.result(t, "GET", "/config/project", nil, 503), "config_busy")
			wantConfigCode(t, f.result(t, "GET", "/config/members/agent1", nil, 503), "config_busy")
			f.request(t, "GET", "/team", nil, 200)
			f.request(t, "GET", "/identities", nil, 200)
		})
	}
	if len(slack.methods()) != 0 {
		t.Fatal("refused avatar import contacted Slack")
	}
}

func TestConfigDefaultPersonRefusesLockBeforeReadingBrokenSettings(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{ConfigWriteTimeout: time.Millisecond})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	lock, err := base.AcquireIdentityLock(filepath.Join(f.Root, "identity"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := os.Remove(filepath.Join(f.config(), "team", "members", "alice", "member.yml")); err != nil {
		t.Fatal(err)
	}
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "project.yml"), "[")
	replaceFixtureFile(t, filepath.Join(f.identity(), "team", "members", "alice", "identity.yml"), "person_type: human\n")
	before := configBytes(t, f.config(), f.identity())
	wantConfigCode(t, f.result(t, "PUT", "/config/project/default-person", map[string]any{"person_id": "alice"}, 503), "config_busy")
	if !reflect.DeepEqual(configBytes(t, f.config(), f.identity()), before) {
		t.Fatal("refused default-person save changed configuration")
	}
}

func avatarForm(t *testing.T, name, body string) (string, string) {
	t.Helper()
	var content bytes.Buffer
	writer := multipart.NewWriter(&content)
	file, err := writer.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	return content.String(), writer.FormDataContentType()
}

func TestConfigMemberAvatarReplacesItsFileAndRequiresOwnerOrSession(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.add(t, agentSetup("alice"))
	const path = "/config/members/alice/avatar"
	if got := f.result(t, "GET", "/config/members/alice", nil, 200)["avatar_timestamp"]; got != float64(0) {
		t.Fatalf("missing avatar timestamp = %v", got)
	}
	wantConfigCode(t, f.result(t, "GET", path, nil, 404), "avatar_not_found")
	dir := filepath.Join(f.identity(), "team", "members", "alice")
	replaceFixtureFile(t, filepath.Join(dir, "AVATAR.JPG"), "old")
	replaceFixtureFile(t, filepath.Join(dir, "AVATAR.PNG"), "previous")
	upload := func(name, body string, want int) servertest.Response {
		t.Helper()
		content, mime := avatarForm(t, name, body)
		return f.request(t, "POST", path, content, want, "Content-Type", mime)
	}
	uploaded := upload("picture.PNG", "new", 200).JSON(t)
	picture := filepath.Join(dir, "avatar.png")
	if want := float64(must(os.Stat(picture)).ModTime().Unix()); uploaded["avatar_timestamp"] != want {
		t.Fatalf("avatar_timestamp = %v, file mtime = %v", uploaded["avatar_timestamp"], want)
	}
	assertMissing(t, filepath.Join(dir, "AVATAR.JPG"))
	var pictures int
	for _, entry := range must(os.ReadDir(dir)) {
		if strings.EqualFold(entry.Name(), "avatar.png") {
			pictures++
		}
	}
	if pictures != 1 {
		t.Fatalf("found %d PNG avatars after replacement", pictures)
	}
	mtime := time.Unix(1700000000, 0)
	if err := os.Chtimes(picture, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if got := f.result(t, "GET", "/config/members/alice", nil, 200)["avatar_timestamp"]; got != float64(mtime.Unix()) {
		t.Fatalf("member avatar timestamp = %v, want %d", got, mtime.Unix())
	}
	cookie, _ := sessionOf(t, f.Fixture)
	response := f.Do(t, f.Request(t, "GET", api.Prefix+path, nil, "Cookie", cookie))
	if response.Status != 200 || string(response.Body) != "new" || response.Header.Get("Cache-Control") != "no-cache" || response.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("avatar response %d %s %v", response.Status, response.Body, response.Header)
	}
	if response := f.Do(t, f.Request(t, "GET", api.Prefix+path+"?token="+url.QueryEscape(f.Token), nil)); response.Status != 401 {
		t.Fatalf("unauthenticated avatar %d", response.Status)
	}
	wantConfigCode(t, upload("picture.png", strings.Repeat("a", setup.AvatarLimit+1), 400).JSON(t), "avatar_invalid")
	if string(fileBytes(t, filepath.Join(dir, "avatar.png"))) != "new" {
		t.Fatal("oversize upload replaced the picture")
	}
}

func TestConfigWorkspaceStatusSwitchHealthAndRegistry(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	initial := f.result(t, "GET", "/config/status", nil, 200)
	if initial["project_file_exists"] != false || initial["workspace"] != f.Workspace() {
		t.Fatalf("initial status %v", initial)
	}
	f.init(t, nil)
	f.API.StartSystemSession()
	oldID := f.result(t, "GET", "/health", nil, 200)["workspace_id"]
	other := filepath.Join(f.Root, "other")
	replaceFixtureFile(t, filepath.Join(other, ".guildbotics", "config", "team", "project.yml"), "language: en\n")
	directory := map[string]any{"workspace_dir": other}
	got := f.result(t, "POST", "/workspace", directory, 200)
	dir := filepath.Join(other, ".guildbotics", "config")
	if got["config_dir"] != dir || got["workspace"] != other || got["project_file_exists"] != true ||
		!reflect.DeepEqual(got, f.result(t, "GET", "/config/status", nil, 200)) {
		t.Fatalf("new status %v", got)
	}
	selected := configValue(t, filepath.Join(f.Data(), "active-workspace.json"))
	health := f.result(t, "GET", "/health", nil, 200)
	if selected["workspace"] != other || selected["config_dir"] != dir || health["workspace"] != other ||
		health["workspace_id"] == oldID || health["service_instance_id"] != "instance" || health["machine_name"] != servertest.MachineName {
		t.Fatalf("selection %v health %v", selected, health)
	}
	oldRun := filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "sessions")
	newRun := filepath.Join(other, ".guildbotics", "local", "run", "sessions")
	for _, item := range []struct{ path, event string }{{oldRun, "system.finished"}, {newRun, "workspace.changed"}} {
		entries, err := os.ReadDir(item.path)
		if err != nil || len(entries) != 1 {
			t.Fatalf("sessions in %s: %v", item.path, err)
		}
		if contents := fileBytes(t, filepath.Join(item.path, entries[0].Name())); !bytes.Contains(contents, []byte(item.event)) || !bytes.Contains(contents, []byte(`"service_run_id":"instance"`)) {
			t.Fatalf("missing %s or instance", item.event)
		}
	}
	wantConfigCode(t, f.result(t, "DELETE", "/device/workspaces", directory, 400), "unsafe_host_path")
	left := f.request(t, "DELETE", "/device/workspaces", map[string]any{"workspace_dir": f.Workspace()}, 200)
	var paths []string
	if err := json.Unmarshal(left.Body, &paths); err != nil || !slices.Equal(paths, []string{other}) {
		t.Fatalf("registry %s (%v)", left.Body, err)
	}
	fileBytes(t, filepath.Join(f.config(), "team", "project.yml"))
	obsolete := filepath.Join(f.Root, "gone")
	if err := os.Mkdir(obsolete, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Register(f.Data(), obsolete); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(obsolete); err != nil {
		t.Fatal(err)
	}
	left = f.request(t, "DELETE", "/device/workspaces", map[string]any{"workspace_dir": obsolete}, 200)
	if err := json.Unmarshal(left.Body, &paths); err != nil || !slices.Equal(paths, []string{other}) {
		t.Fatalf("registry after forgetting missing workspace %s (%v)", left.Body, err)
	}

}

func TestConfigWorkspaceRefusesActiveWorkAndInvalidOrStalePaths(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	missing := filepath.Join(f.Root, "missing")
	wantConfigCode(t, f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": missing}, 400), "workspace_not_found")
	path := filepath.Join(f.Root, "file")
	replaceFixtureFile(t, path, "x")
	wantConfigCode(t, f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": path}, 400), "workspace_not_directory")
	other := filepath.Join(f.Root, "other")
	replaceFixtureFile(t, filepath.Join(other, ".guildbotics", "config", "team", "project.yml"), "language: en\n")
	release, ok := f.API.Admit()
	if !ok {
		t.Fatal("unable to admit work")
	}
	func() {
		defer release()
		if err := os.Remove(workspace.WorkspaceIdentityPath(f.Workspace())); err != nil {
			t.Fatal(err)
		}
		f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": f.Workspace() + string(filepath.Separator) + "."}, 200)
		if _, found, err := workspace.ReadWorkspaceIdentity(f.Workspace()); err != nil || !found {
			t.Fatalf("reselected workspace identity: found=%v err=%v", found, err)
		}
		blocked := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 409)
		wantConfigCode(t, blocked, "workspace_switch_blocked_by_active_work")
		if blocked["context"].(map[string]any)["active_work_count"] != float64(1) {
			t.Fatalf("blocked switch %v", blocked)
		}
		if f.result(t, "GET", "/health", nil, 200)["workspace"] != f.Workspace() {
			t.Fatal("blocked switch moved workspace")
		}
	}()
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	wantConfigCode(t, f.result(t, "PUT", "/config/project", map[string]any{"config_dir": f.config(), "language": "en"}, 409), "config_changed")
	form := agentSetup("alice")
	form["config_dir"] = f.config()
	wantConfigCode(t, f.result(t, "POST", "/config/members", form, 409), "config_changed")
}

func TestConfigComposedSavesRequireTheSelectedDirectory(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.add(t, agentSetup("agent1"))
	other := filepath.Join(f.Root, "other", ".guildbotics", "config")
	for path := range configBytes(t, f.config()) {
		rel := must(filepath.Rel(f.config(), path))
		replaceFixtureFile(t, filepath.Join(other, rel), string(fileBytes(t, path)))
	}
	before := configBytes(t, f.config(), other, f.identity())
	requests := sharedConfigRequests(t, f.config())
	paths := strings.NewReplacer("{name}", "agent1")
	for _, route := range []string{"PUT /config/intelligences", "PUT /config/project", "POST /config/members", "PUT /config/members/{name}"} {
		t.Run(route, func(t *testing.T) {
			method, path, _ := strings.Cut(route, " ")
			path = paths.Replace(path)
			get := path
			if method == "POST" {
				get += "/agent1"
			}
			form := maps.Clone(requests[route].body.(map[string]any))
			form["expected_revisions"] = f.result(t, "GET", get, nil, 200)["revisions"]
			form["config_dir"] = other
			wantConfigCode(t, f.result(t, method, path, form, 409), "config_changed")
			delete(form, "config_dir")
			wantConfigCode(t, f.result(t, method, path, form, 422), "validation_error")
		})
	}
	if !reflect.DeepEqual(configBytes(t, f.config(), other, f.identity()), before) {
		t.Fatal("refused saves changed shared configuration")
	}
}

func TestConfigWorkspaceSwitchRefusesRunningServiceUntilStopped(t *testing.T) {
	t.Parallel()
	fixture, id := runFixture(t, nil)
	f := setupFixture{Fixture: fixture}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics", "local", "service.yml"), "scheduled: true\nroutine: false\nevent_queue: false\n")
	state := func() map[string]any { return f.result(t, "GET", "/scheduler/status", nil, 200) }
	if state()["has_active_work"] != false {
		t.Fatal("initial work status was active")
	}
	f.API.StartSystemSession()
	f.RunService(t)
	other := filepath.Join(f.Root, "other")
	third := filepath.Join(f.Root, "third")
	replaceFixtureFile(t, filepath.Join(other, ".env"), "")
	replaceFixtureFile(t, filepath.Join(third, ".env"), "HOME=/elsewhere\nUSERPROFILE=x\n")
	selection := filepath.Join(f.Data(), "active-workspace.json")
	form := map[string]any{"workspace_dir": other}
	if state()["has_active_work"] != true {
		t.Fatal("running service was never reported active")
	}
	refused := f.result(t, "POST", "/workspace", form, 409)
	wantConfigCode(t, refused, "workspace_switch_blocked_by_active_work")
	want := map[string]any{"active_work_count": float64(0), "scheduler_state": "running", "events_state": "stopped"}
	if !reflect.DeepEqual(refused["context"], want) {
		t.Fatalf("switch context = %v, want %v", refused["context"], want)
	}
	assertMissing(t, selection)
	if got := f.result(t, "GET", "/health", nil, 200)["workspace"]; got != f.Workspace() {
		t.Fatalf("refused switch selected %v", got)
	}
	if state()["scheduler"].(map[string]any)["running"] != true {
		t.Fatal("refused switch stopped the scheduler")
	}
	assertMissing(t, filepath.Join(other, ".guildbotics", "local", "run"))
	if registered := must(workspace.Registered(f.Data())); slices.Contains(registered, other) {
		t.Fatal("refused switch registered the destination")
	}
	current := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": f.Workspace()}, 200)
	if current["workspace"] != f.Workspace() || must(workspace.ReadActive(f.Data())) != f.Workspace() {
		t.Fatal("reselection did not persist the current workspace")
	}
	if identity, found, err := workspace.ReadWorkspaceIdentity(f.Workspace()); err != nil || !found || identity.WorkspaceID != id {
		t.Fatalf("reselection changed workspace identity: found=%v err=%v", found, err)
	}
	if state()["scheduler"].(map[string]any)["running"] != true {
		t.Fatal("reselection stopped the scheduler")
	}
	if got := stopScheduler(t, fixture, true)["has_active_work"]; got != false {
		t.Fatalf("stopped work status = %v", got)
	}
	sessions := filepath.Join(f.Workspace(), ".guildbotics", "local", "run", "sessions")
	entries := must(os.ReadDir(sessions))
	if len(entries) != 1 || bytes.Contains(fileBytes(t, filepath.Join(sessions, entries[0].Name())), []byte("system.finished")) {
		t.Fatal("stopping the scheduler ended the server transcript")
	}
	for _, root := range []string{other, third} {
		switched := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": root}, 200)
		if switched["workspace"] != root || switched["cwd"] != "" || switched["machine_state_dir"] != f.Data() || switched["project_file_exists"] != false {
			t.Fatal(switched)
		}
		if got := configValue(t, selection); !reflect.DeepEqual(got, map[string]any{"workspace": root, "config_dir": filepath.Join(root, ".guildbotics", "config")}) {
			t.Fatal(got)
		}
		if got := f.result(t, "GET", "/health", nil, 200)["workspace"]; got != root {
			t.Fatalf("persisted workspace = %v", got)
		}
		if got := f.result(t, "GET", "/team", nil, 200)["members"]; !reflect.DeepEqual(got, []any{}) {
			t.Fatalf("uninitialized team = %v", got)
		}
		if got := state()["has_active_work"]; got != false {
			t.Fatalf("idle switch started work: %v", got)
		}
	}
}

func TestConfigServiceSettingsMergeAndPreserveLegacyRecordsOnRefusal(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	const path = "/service/settings"
	defaults := f.result(t, "GET", path, nil, 200)
	want := map[string]any{"start_with_server": false, "keep_awake": false, "scheduled": true, "routine": true, "event_queue": true,
		"routine_interval_minutes": float64(3), "max_consecutive_errors": float64(3), "max_in_progress_tickets": float64(5)}
	if !reflect.DeepEqual(defaults, want) {
		t.Fatalf("defaults %v", defaults)
	}
	file := filepath.Join(f.Workspace(), ".guildbotics", "local", "service.yml")
	assertMissing(t, file)
	replaceFixtureFile(t, file, "keep_awake: true\n")
	for _, change := range []map[string]any{{"max_consecutive_errors": 21}, {"max_in_progress_tickets": 21}, {"routine_interval_minutes": 1441}, {"unknown": true}} {
		wantConfigCode(t, f.result(t, "PATCH", path, change, 422), "validation_error")
		if string(fileBytes(t, file)) != "keep_awake: true\n" {
			t.Fatal("invalid patch wrote the file")
		}
	}
	f.request(t, "PATCH", path, map[string]any{"scheduled": false}, 200)
	saved := f.result(t, "PATCH", path, map[string]any{"event_queue": false, "max_in_progress_tickets": 20}, 200)
	want["keep_awake"], want["scheduled"], want["event_queue"], want["max_in_progress_tickets"] = true, false, false, float64(20)
	if !reflect.DeepEqual(saved, want) || !reflect.DeepEqual(saved, f.result(t, "GET", path, nil, 200)) {
		t.Fatalf("saved settings %v", saved)
	}
	wantConfigCode(t, f.result(t, "PATCH", path, map[string]any{"routine": false}, 422), "validation_error")
	const unknownSettings = "synthetic_private_field: true\n"
	replaceFixtureFile(t, file, unknownSettings)
	refused := f.request(t, "PATCH", path, map[string]any{}, 400, "X-GuildBotics-Language", "ja").JSON(t)
	if refused["context"].(map[string]any)["path"] != file || string(fileBytes(t, file)) != unknownSettings ||
		strings.Contains(fmt.Sprint(refused), "synthetic_private_field") {
		t.Fatalf("invalid service file %v", refused)
	}
	wantConfigCode(t, refused, "service_settings_invalid")
	empty := newSetupFixture(t, servertest.Options{NoWorkspace: true})
	wantConfigCode(t, empty.result(t, http.MethodGet, path, nil, 400), "config_not_found")
}

func TestConfigTranscriptSettingsDefaultsUsageAndRetentionValidation(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	const path = "/transcripts/settings"
	run := filepath.Join(f.Workspace(), ".guildbotics", "local", "run")
	replaceFixtureFile(t, filepath.Join(run, "sessions", "fixture.jsonl"), "session\n")
	replaceFixtureFile(t, filepath.Join(run, "diagnostics.jsonl"), "index\n")
	status := f.result(t, "GET", path, nil, 200)
	if status["detail"] != "standard" || status["retention_days"] != float64(30) || status["total_size_bytes"] != float64(8) || status["index_size_bytes"] != float64(6) {
		t.Fatalf("transcripts %v", status)
	}
	got := f.result(t, "PUT", path, map[string]any{"detail": "full", "retention_days": 7}, 200)
	if got["detail"] != "full" || got["retention_days"] != float64(7) || !reflect.DeepEqual(got, f.result(t, "GET", path, nil, 200)) {
		t.Fatalf("save transcripts %v", got)
	}
	file := filepath.Join(f.config(), "transcripts.yml")
	old := fileBytes(t, file)
	for _, days := range []int{0, 3651} {
		f.request(t, "PUT", path, map[string]any{"detail": "full", "retention_days": days}, 422)
		if !bytes.Equal(fileBytes(t, file), old) {
			t.Fatal("invalid retention wrote the file")
		}
	}
	for _, test := range []struct {
		stored string
		days   float64
	}{{"\" 7 \"", 7}, {"\"0\"", 1}, {"0", 30}, {"-2", 1}, {"invalid", 30}, {"null", 30}, {"7.0", 30}} {
		replaceFixtureFile(t, file, "retention_days: "+test.stored+"\n")
		if got := f.result(t, "GET", path, nil, 200)["retention_days"]; got != test.days {
			t.Errorf("%s: %v", test.stored, got)
		}
	}
}

func TestConfigIdentityJoinsAnotherWorkspaceAndRepairsStoredFields(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	form := agentSetup("alice")
	f.add(t, form)
	path := filepath.Join(f.identity(), "team", "members", "alice", "identity.yml")
	replaceFixtureFile(t, path, "person_id: other\nname: Prior\nperson_type: agent\naccount_info: {foreign_id: keeper, git_user: Prior}\n")
	other := filepath.Join(f.Root, "other")
	newDir := filepath.Join(other, ".guildbotics", "config")
	f.request(t, "POST", "/config/init", map[string]any{"language": "en", "config_dir": newDir}, 200)
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	view := f.result(t, "GET", "/config/members/alice", nil, 200)
	if view["participating"] != false || view["person_name"] != "Prior" {
		t.Fatalf("shared identity %v", view)
	}
	revisions := view["revisions"].(map[string]any)
	if revisions["team/members/alice/member.yml"] != "" || revisions["team/members/alice/identity.yml"] != config.BlobID(fileBytes(t, path)) {
		t.Fatalf("join revisions %v", revisions)
	}
	form["config_dir"], form["expected_revisions"] = newDir, revisions
	f.request(t, "POST", "/config/members", form, 200)
	identity := configValue(t, path)
	account := identity["account_info"].(map[string]any)
	if identity["person_id"] != "alice" || account["foreign_id"] != "keeper" || account["git_user"] != "Test" {
		t.Fatalf("repaired identity %v", identity)
	}
	fileBytes(t, filepath.Join(f.config(), "team", "members", "alice", "member.yml"))
	fileBytes(t, filepath.Join(newDir, "team", "members", "alice", "member.yml"))
}

// A Hub has one person, whichever of its workspaces registers them. Several
// registered before stay until one is deleted.
func TestConfigRegistersOnePersonForTheWholeHub(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	directory := f.config()
	save := func(method, id, kind string, want int) map[string]any {
		t.Helper()
		form, path := agentSetup(id), "/config/members"
		form["person_type"], form["config_dir"] = kind, directory
		if kind == "human" {
			form["accounts"] = map[string]any{"slack": map[string]any{"user_id": "U01234567"}}
		}
		if stored := f.Call(t, "GET", api.Prefix+path+"/"+id, nil); stored.Status == http.StatusOK {
			form["expected_revisions"] = stored.JSON(t)["revisions"]
		}
		if method == "PUT" {
			path += "/" + id
		}
		return f.result(t, method, path, form, want)
	}
	const refused = "person_human_registered"
	save("POST", "alice", "human", 200)
	wantConfigCode(t, save("POST", "bob", "human", 400), refused)
	other := filepath.Join(f.Root, "other")
	directory = filepath.Join(other, ".guildbotics", "config")
	f.request(t, "POST", "/config/init", map[string]any{"language": "en", "config_dir": directory}, 200)
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	wantConfigCode(t, save("POST", "bob", "human", 400), refused)
	save("POST", "bob", "agent", 200)
	wantConfigCode(t, save("PUT", "bob", "human", 400), refused)

	// The same person joins, but not while the Hub has several.
	replaceFixtureFile(t, filepath.Join(f.identity(), "team/members/carol/identity.yml"), "person_id: carol\nname: Carol\nperson_type: human\n")
	wantConfigCode(t, save("POST", "alice", "human", 400), refused)
	f.request(t, "DELETE", "/identities/carol", nil, 200)
	save("POST", "alice", "human", 200)

	// A broken identity might be another person.
	identity := filepath.Join(f.identity(), "team/members/alice/identity.yml")
	replaceFixtureFile(t, identity, "[broken")
	wantConfigCode(t, save("POST", "dave", "human", 400), "member_config_invalid")
}

func TestConfigHumanHasNoRoutineAndDefaultMustBeAnAgent(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, map[string]any{"services": map[string]any{"ticket_service": map[string]any{"name": "branvil"}}})
	form := agentSetup("human1")
	form["person_type"] = "human"
	form["chat_channels"], form["routine_commands"] = []string{"general"}, []string{"something"}
	form["accounts"] = map[string]any{"slack": map[string]any{"user_id": "U01234567"}}
	f.add(t, form)
	stored := configValue(t, filepath.Join(f.config(), "team", "members", "human1", "member.yml"))
	if stored["is_active"] != false || stored["routine_commands"] != nil || stored["message_channels"] != nil {
		t.Fatalf("human participation %v", stored)
	}
	const route = "/config/project/default-person"
	wantConfigCode(t, f.result(t, "PUT", route, map[string]any{"person_id": "human1"}, 400), "person_not_executable")
	wantConfigCode(t, f.result(t, "PUT", route, map[string]any{"person_id": "unknown"}, 400), "person_not_found")
	f.add(t, agentSetup("agent1"))
	f.request(t, "PUT", route, map[string]any{"person_id": "agent1"}, 200)
	f.request(t, "PUT", route, map[string]any{"person_id": ""}, 200)
	if configValue(t, filepath.Join(f.config(), "team", "project.yml"))["default_person_id"] != nil {
		t.Fatal("default not cleared")
	}
}

func TestConfigWorkspaceSwitchSeparatesWorkspaceKeys(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, map[string]any{"provider_api_keys": map[string]string{"openai": "synthetic-only-in-first-workspace"}})
	other := filepath.Join(f.Root, "other")
	dir := filepath.Join(other, ".guildbotics", "config")
	f.request(t, "POST", "/config/init", map[string]any{"language": "en", "config_dir": dir}, 200)
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	view := f.result(t, "GET", "/config/project", nil, 200)
	if view["provider_api_keys"].(map[string]any)["openai"] != false {
		t.Fatal("new workspace can see the previous workspace's key")
	}
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": f.Workspace()}, 200)
	view = f.result(t, "GET", "/config/project", nil, 200)
	if view["provider_api_keys"].(map[string]any)["openai"] != true {
		t.Fatal("previous workspace lost its key")
	}
}

func TestConfigInitPreservesProjectOnInvalidWorkspaceIdentity(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, map[string]any{"description": "Original"})
	project := filepath.Join(f.config(), setup.ProjectFile)
	before := fileBytes(t, project)
	replaceFixtureFile(t, workspace.WorkspaceIdentityPath(f.Workspace()), "broken")
	f.request(t, "POST", "/config/init", map[string]any{"config_dir": f.config(), "language": "ja"}, 500)
	if !bytes.Equal(before, fileBytes(t, project)) {
		t.Fatal("invalid workspace identity did not prevent project replacement")
	}
}

func TestConfigInitDoesNotOpenAWorkspaceDuringShutdown(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{NoWorkspace: true})
	f.API.Shutdown.Request(false)
	f.API.Work.Close()
	f.request(t, "POST", "/config/init", map[string]any{"config_dir": f.config(), "language": "en"}, 503)
	assertMissing(t, filepath.Join(f.Data(), workspace.ActiveFile))
}

func TestConfigStatusWithoutWorkspace(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{NoWorkspace: true})
	status := f.result(t, "GET", "/config/status", nil, 200)
	for _, key := range []string{"workspace", "config_dir", "project_file", "storage_dir", "workspace_state_dir", "workspace_local_dir"} {
		if status[key] != nil {
			t.Errorf("%s should be null: %v", key, status[key])
		}
	}
}

func TestConfigStaleMemberChecksIdentityAndParticipationBeforeWriting(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	form := agentSetup("alice")
	f.add(t, form)
	form["config_dir"] = f.config()
	identity := filepath.Join(f.identity(), "team", "members", "alice", "identity.yml")
	participation := filepath.Join(f.config(), "team", "members", "alice", "member.yml")
	for _, path := range []string{identity, participation} {
		got := f.result(t, "GET", "/config/members/alice", nil, 200)
		form["expected_revisions"] = got["revisions"]
		replaceFixtureFile(t, path, string(fileBytes(t, path))+"\n")
		oldIdentity, oldParticipation := fileBytes(t, identity), fileBytes(t, participation)
		rejected := f.result(t, "PUT", "/config/members/alice", form, 409)
		wantConfigCode(t, rejected, "config_changed")
		context := rejected["context"].(map[string]any)
		if !strings.HasSuffix(path, strings.ReplaceAll(context["path"].(string), "/", string(filepath.Separator))) ||
			!bytes.Equal(oldIdentity, fileBytes(t, identity)) || !bytes.Equal(oldParticipation, fileBytes(t, participation)) {
			t.Fatalf("stale save wrote files or named the wrong one: %v", context)
		}
		revision := context["revisions"].(map[string]any)
		if len(revision) != 1 || revision[strings.TrimPrefix(context["path"].(string), "config/")] != config.BlobID(fileBytes(t, path)) {
			t.Fatalf("stale revisions %v", context)
		}
	}
}

func TestConfigIdentityDeletionKeepsSharedOrUnavailableSecrets(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	form := agentSetup("same_one")
	form["accounts"] = map[string]any{"slack": map[string]string{"bot_token": "xoxb-synthetic"}}
	f.add(t, form)
	identity := filepath.Join(f.identity(), "team", "members", "same_one", "identity.yml")
	member := filepath.Join(f.config(), "team", "members", "same_one", "member.yml")
	f.Keys.Set(servertest.Locked)
	wantConfigCode(t, f.result(t, "DELETE", "/identities/same_one", nil, 503), "secret_store_unavailable")
	fileBytes(t, identity)
	fileBytes(t, member)
	// A broken legacy identity can share an uppercased environment prefix.
	foreign := filepath.Join(f.identity(), "team", "members", "same-one", "identity.yml")
	replaceFixtureFile(t, foreign, "person_id: same-one\nname: Foreign\nperson_type: agent\n")
	f.request(t, "DELETE", "/identities/same-one", nil, 200)
	assertMissing(t, foreign)
	f.Keys.Set(servertest.Fixed)
	got := f.result(t, "GET", "/config/members/same_one", nil, 200)
	if got["accounts"].(map[string]any)["slack"].(map[string]any)["has_bot_token"] != true {
		t.Fatal("shared key was removed")
	}
}

func TestConfigWorkspaceReselectionRefusesClosedWork(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.API.Work.Close()
	got := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": f.Workspace()}, 503)
	wantConfigCode(t, got, "server_stopping")
	assertMissing(t, workspace.WorkspaceIdentityPath(f.Workspace()))
	assertMissing(t, filepath.Join(f.Data(), workspace.ActiveFile))
}

func TestConfigWorkspaceSwitchFinishesAfterTheRequestIsCancelled(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	other := filepath.Join(f.Root, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := base.HoldLock(filepath.Join(f.Data(), "workspaces.lock"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := f.Request(t, "POST", api.Prefix+"/workspace", map[string]any{"workspace_dir": other}, "Authorization", "Bearer "+f.Token).WithContext(ctx)
	reply := make(chan error, 1)
	go func() {
		response, err := f.Client.Do(request)
		if response != nil {
			response.Body.Close()
		}
		reply <- err
	}()
	waitForConfigSwitch(t, f)
	cancel()
	if err := <-reply; !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned request error %v", err)
	}
	if f.result(t, "GET", "/health", nil, 200)["workspace"] != f.Workspace() {
		t.Fatal("switch published before persisting registry")
	}
	reselect := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": f.Workspace()}, 409)
	wantConfigCode(t, reselect, "workspace_switch_blocked_by_active_work")
	wantConfigCode(t, f.result(t, "POST", "/scheduler/start", nil, 409), "command_workspace_changing")
	wantConfigCode(t, f.result(t, "POST", "/member/run", map[string]any{"version": "x", "workspace_id": "x", "arguments": []string{"help"}}, 409), "command_workspace_changing")
	f.API.Work.Close()
	lock.Release()
	f.API.Work.Wait()
	if f.result(t, "GET", "/config/status", nil, 200)["workspace"] != other {
		t.Fatal("switch cancelled with its request")
	}
	if got := configValue(t, filepath.Join(f.Data(), "active-workspace.json"))["workspace"]; got != other {
		t.Fatalf("persisted selection %v", got)
	}
}

func TestConfigLocalAndUnconfiguredChatStoreChannelNames(t *testing.T) {
	t.Parallel()
	for _, services := range []map[string]any{{}, {"chat_service": map[string]any{"name": "local"}}} {
		f := newSetupFixture(t, servertest.Options{})
		f.init(t, map[string]any{"services": services})
		form := agentSetup("alice")
		form["chat_channels"] = []string{"#C0123456789"}
		f.add(t, form)
		member := configValue(t, filepath.Join(f.config(), "team", "members", "alice", "member.yml"))
		channel := member["message_channels"].([]any)[0].(map[string]any)
		if !reflect.DeepEqual(channel["channel_info"], map[string]any{}) ||
			!reflect.DeepEqual(channel["chat"], map[string]any{"enabled": true, "participation": "strict", "channel_name": "C0123456789"}) {
			t.Fatalf("channel %v", channel)
		}
	}
	f := newSetupFixture(t, servertest.Options{})
	for _, service := range []string{"code_hosting_service", "ticket_service"} {
		f.request(t, "POST", "/config/init", map[string]any{"config_dir": f.config(), "language": "en", "services": map[string]any{service: map[string]any{"name": "local"}}}, 422)
	}
}

func TestConfigFormerExchangePathOpensLikeOtherWorkspacePaths(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	old := filepath.Join(f.Root, "home", "Documents", "GuildBotics")
	inside := filepath.Join(old, "workspace")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(f.Root, "home", "link")
		if err := os.Symlink(old, link); err != nil {
			t.Fatal(err)
		}
		wantConfigCode(t, f.result(t, "POST", "/config/init", map[string]any{"config_dir": filepath.Join(link, "ws", ".guildbotics", "config"), "language": "en"}, 400), "invalid_workspace_location")
	}
	got := f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": inside}, 200)
	if got["workspace"] != inside {
		t.Fatalf("selected %v", got)
	}
}

func TestConfigEmptyWorkspaceModelRetainsTheTemplateKey(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "models", "openai", "default.yml"), "")
	replaceFixtureFile(t, filepath.Join(f.config(), "intelligences", "models", "custom", "default.yml"), "api_key_env: CUSTOM_KEY\n")
	f.request(t, "PUT", "/config/project", map[string]any{"language": "en", "config_dir": f.config(),
		"provider_api_keys": map[string]any{"openai": " o ", "custom": " c "}}, 200)
	view := f.result(t, "GET", "/config/project", nil, 200)
	keys := view["provider_api_keys"].(map[string]any)
	if keys["openai"] != true || keys["custom"] != true {
		t.Fatalf("model key presence %v", keys)
	}
	repository, err := config.NewRepository(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()))
	if err != nil {
		t.Fatal(err)
	}
	values, err := repository.Secrets(config.WorkspaceScope, config.DeviceKey{Keychain: f.Keys, MachineRoot: filepath.Dir(f.Data())}).Values()
	if err != nil || values["OPENAI_API_KEY"] != "o" || values["CUSTOM_KEY"] != "c" {
		t.Fatal("model keys were not saved and trimmed")
	}
}

func TestConfigForgettingAWorkspaceWaitsForItsSelection(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	other := filepath.Join(f.Root, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	lock := must(base.HoldLock(filepath.Join(f.Data(), "workspaces.lock"), time.Second))
	defer lock.Release()
	form := map[string]any{"workspace_dir": other}
	switched, forgotten := make(chan servertest.Response, 1), make(chan servertest.Response, 1)
	go func() { switched <- f.Call(t, "POST", api.Prefix+"/workspace", form) }()
	waitForConfigSwitch(t, f)
	go func() { forgotten <- f.Call(t, "DELETE", api.Prefix+"/device/workspaces", form) }()
	lock.Release()
	if got := <-switched; got.Status != 200 {
		t.Fatalf("switch: %d %s", got.Status, got.Body)
	}
	denied := <-forgotten
	if denied.Status != 400 {
		t.Fatalf("forget selected workspace: %d %s", denied.Status, denied.Body)
	}
	wantConfigCode(t, denied.JSON(t), "unsafe_host_path")
	if selected := configValue(t, filepath.Join(f.Data(), "active-workspace.json")); selected["workspace"] != other {
		t.Fatal(selected)
	}
	registry := f.request(t, "GET", "/device/workspaces", nil, 200)
	var paths []string
	if err := json.Unmarshal(registry.Body, &paths); err != nil || !slices.Contains(paths, other) {
		t.Fatalf("workspace registry %s (%v)", registry.Body, err)
	}
}

func waitForConfigSwitch(t *testing.T, f setupFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	wait := time.NewTicker(time.Millisecond)
	defer wait.Stop()
	for {
		release, ok := f.API.Admit()
		if !ok {
			return
		}
		release()
		select {
		case <-wait.C:
		case <-ctx.Done():
			t.Fatal("workspace switch did not acquire its admission lock")
		}
	}
}

func TestInitBrokenRegistry(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	replaceFixtureFile(t, filepath.Join(f.Data(), "workspaces.json"), "[")
	r := f.request(t, "POST", "/config/init", map[string]any{"config_dir": f.config(), "language": "en"}, 400)
	if r.JSON(t)["code"] != "invalid_workspace_location" || !strings.Contains(r.JSON(t)["message"].(string), "workspaces.json") {
		t.Fatal(string(r.Body))
	}
}
