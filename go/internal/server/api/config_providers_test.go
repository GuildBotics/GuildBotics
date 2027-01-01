package api_test

import (
	"database/sql"
	"encoding/base64"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/setup"
	"guildbotics/go/internal/workspace"
)

func TestConfigProviderListingAndSlackManifest(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	response := f.request(t, "GET", "/config/providers", nil, 200)
	var providers []map[string]any
	if err := json.Unmarshal(response.Body, &providers); err != nil || len(providers) != 2 || providers[0]["name"] != "branvil" || providers[1]["name"] != "slack" || providers[1]["avatar"] != true {
		t.Fatalf("providers %s (%v)", response.Body, err)
	}
	const path = "/config/providers/slack/app-registrations"
	for _, lang := range []string{"en", "ja"} {
		rejected := f.request(t, "POST", path, map[string]any{"app_name": "  "}, 400, "X-GuildBotics-Language", lang).JSON(t)
		wantConfigCode(t, rejected, "invalid_slack_app_name")
		if want := base.T(lang, "integrations.slack.setup.invalid_app_name"); rejected["message"] != want {
			t.Fatalf("%s: %v", lang, rejected)
		}
	}
	for _, name := range []string{"My Bot", "チームの bot", strings.Repeat("a", 35)} {
		body := f.result(t, "POST", path, map[string]any{"app_name": " " + name + " "}, 200)
		raw := body["registration_url"].(string)
		link, err := url.Parse(raw)
		if err != nil || link.Scheme != "https" || link.Host != "api.slack.com" || link.Path != "/apps" || link.Query().Get("new_app") != "1" ||
			strings.Contains(raw, "+") || body["app_directory_url"] != "https://api.slack.com/apps" || body["app_name"] != name {
			t.Fatalf("registration %s (%v)", raw, err)
		}
		manifest, err := base.ParseJSON([]byte(link.Query().Get("manifest_json")))
		if err != nil {
			t.Fatal(err)
		}
		m := manifest.(map[string]any)
		scopes := m["oauth_config"].(map[string]any)["scopes"].(map[string]any)["bot"]
		want := []any{"chat:write", "files:write", "reactions:write", "channels:history", "groups:history", "im:history", "mpim:history", "channels:read", "groups:read", "users:read"}
		if !reflect.DeepEqual(scopes, want) {
			t.Fatalf("scopes %v", scopes)
		}
		settings := m["settings"].(map[string]any)
		events := settings["event_subscriptions"].(map[string]any)["bot_events"]
		if settings["socket_mode_enabled"] != true || !reflect.DeepEqual(events, []any{"message.channels", "message.groups", "message.im", "message.mpim"}) {
			t.Fatalf("settings %v", settings)
		}
	}
	f.request(t, "POST", path, map[string]any{}, 422)
	f.request(t, "POST", path, map[string]any{"app_name": strings.Repeat("a", 36)}, 400)
}

type setupSlackDouble struct {
	mu            sync.Mutex
	calls         []string
	failures      map[string]string
	t             *testing.T
	server        *httptest.Server
	avatarStarted chan struct{}
	avatarRelease chan struct{}
	avatarUser    string
	largePicture  bool
}

func slackSetupFixture(t *testing.T) (setupFixture, *setupSlackDouble) {
	t.Helper()
	f := newSetupFixture(t, servertest.Options{ConfigWriteTimeout: time.Millisecond})
	double := &setupSlackDouble{t: t, failures: map[string]string{}}
	double.server = httptest.NewServer(http.HandlerFunc(double.respond))
	t.Cleanup(double.server.Close)
	f.init(t, map[string]any{"services": map[string]any{"chat_service": map[string]any{"name": "slack", "base_url": double.server.URL}}})
	form := agentSetup("agent1")
	form["accounts"] = map[string]any{"slack": map[string]any{"bot_token": "xoxb-synthetic", "app_token": "xapp-synthetic"}}
	f.add(t, form)
	return f, double
}

func (s *setupSlackDouble) respond(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/picture.png" {
		if r.Header.Get("Authorization") != "" {
			s.t.Error("picture download received authorization")
		}
		w.Header().Set("Content-Type", "image/png")
		s.mu.Lock()
		large := s.largePicture
		s.mu.Unlock()
		picture := "picture bytes"
		if large {
			picture = strings.Repeat("p", setup.AvatarLimit+1)
		}
		_, _ = w.Write([]byte(picture))
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/")
	if r.Method != "POST" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		s.t.Error("Slack request lacks its method or authorization")
	}
	if err := r.ParseForm(); err != nil {
		s.t.Error("Slack form was invalid")
	}
	s.mu.Lock()
	s.calls = append(s.calls, method)
	failure := s.failures[method]
	started, release, user := s.avatarStarted, s.avatarRelease, s.avatarUser
	s.mu.Unlock()
	if method == "users.info" && started != nil {
		close(started)
		<-release
	}
	result := map[string]any{"ok": true}
	switch {
	case failure != "":
		result = map[string]any{"ok": false, "error": failure, "needed": "channels:read,groups:read"}
	case method == "auth.test":
		result["user_id"], result["user"], result["team"] = "U01234567", "Test bot", "The workspace"
	case method == "conversations.list":
		if r.Form.Get("limit") == "200" && r.Form.Get("cursor") == "" {
			result["channels"] = []any{}
			result["response_metadata"] = map[string]any{"next_cursor": "next"}
		} else {
			result["channels"] = []map[string]any{{"id": "C01234567", "name": "general"}}
		}
	case method == "conversations.history":
		if r.Form.Get("channel") != "C01234567" || r.Form.Get("limit") != "1" {
			s.t.Error("history did not name the resolved channel")
		}
	case method == "users.info":
		if user != "" && (r.Form.Get("user") != user || r.Header.Get("Authorization") != "Bearer xoxb-synthetic") {
			s.t.Error("avatar probe used the wrong Slack user or credential")
		}
		result["user"] = map[string]any{"profile": map[string]any{"image_512": s.server.URL + "/picture.png"}}
	case method != "apps.connections.open":
		s.t.Errorf("unexpected Slack method %s", method)
	}
	text, err := json.Marshal(result)
	if err != nil {
		s.t.Error(err)
		return
	}
	_, _ = w.Write(text)
}

func (s *setupSlackDouble) fail(method, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[method] = code
}

func (s *setupSlackDouble) methods() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func TestConfigSlackVerifiesEffectiveTokensScopesAndChannels(t *testing.T) {
	t.Parallel()
	f, double := slackSetupFixture(t)
	const path = "/config/providers/slack/verify-tokens"
	form := map[string]any{"person_id": "agent1", "channels": []string{"#general", "C01234567", " "}}
	got := f.result(t, "POST", path, form, 200)
	if got["bot_ok"] != true || got["scopes_ok"] != true || got["app_token_ok"] != true || got["bot_source"] != "stored" || got["app_token_source"] != "stored" ||
		got["bot_user_id"] != "U01234567" || got["bot_display_name"] != "Test bot" || got["workspace"] != "The workspace" ||
		!reflect.DeepEqual(got["channels"], []any{map[string]any{"channel": "#general", "ok": true, "error": ""}, map[string]any{"channel": "C01234567", "ok": true, "error": ""}}) {
		t.Fatalf("verification %v", got)
	}
	if want := []string{"auth.test", "conversations.list", "apps.connections.open", "conversations.list", "conversations.list", "conversations.history", "conversations.history"}; !slices.Equal(double.methods(), want) {
		t.Fatalf("methods %v", double.methods())
	}
	double.fail("conversations.list", "missing_scope")
	form["bot_token"] = " xoxb-explicit-synthetic "
	got = f.result(t, "POST", path, form, 200)
	if got["bot_source"] != "input" || got["scope_error"] != "missing_scope" || got["scope_needed"] != "channels:read,groups:read" || got["scopes_ok"] != false {
		t.Fatalf("scopes %v", got)
	}
	form["bot_token"] = "xapp-wrong"
	got = f.result(t, "POST", path, form, 200)
	if got["bot_error"] != "wrong_token_type" || got["bot_source"] != "input" || got["app_token_ok"] != true {
		t.Fatalf("token types %v", got)
	}
	f.Keys.Set(servertest.Locked)
	wantConfigCode(t, f.result(t, "POST", path, form, 503), "secret_store_unavailable")
	wantConfigCode(t, f.result(t, "GET", "/config/members/agent1", nil, 503), "secret_store_unavailable")
	f.Keys.Set(servertest.Fixed)
	replaceFixtureFile(t, filepath.Join(f.config(), "team", "project.yml"), "broken: [\n")
	n := len(double.methods())
	wantConfigCode(t, f.result(t, "POST", path, form, 400), "project_config_invalid")
	if len(double.methods()) != n {
		t.Fatal("broken project contacted Slack")
	}
}

func TestConfigSlackAvatarUsesMemberAndProjectAndReportsFailures(t *testing.T) {
	t.Parallel()
	f, double := slackSetupFixture(t)
	path := "/config/members/agent1/avatar/slack"
	double.mu.Lock()
	double.avatarUser = "U01234567"
	double.mu.Unlock()
	timestamp := f.result(t, "POST", path, nil, 200)["avatar_timestamp"]
	if timestamp.(float64) <= 0 {
		t.Fatal("avatar has no timestamp")
	}
	if got := f.request(t, "GET", "/config/members/agent1/avatar", nil, 200); string(got.Body) != "picture bytes" || got.Header.Get("Content-Type") != "image/png" {
		t.Fatal("imported picture differs")
	}
	if calls := double.methods(); !slices.Equal(calls, []string{"auth.test", "users.info"}) {
		t.Fatalf("agent avatar calls %v", calls)
	}
	human := agentSetup("human1")
	human["person_type"] = "human"
	human["accounts"] = map[string]any{"slack": map[string]string{"user_id": "U0HUMAN"}}
	f.add(t, human)
	double.mu.Lock()
	double.avatarUser = "U0HUMAN"
	double.mu.Unlock()
	f.request(t, "POST", "/config/members/human1/avatar/slack", nil, 200)
	if calls := double.methods(); !slices.Equal(calls, []string{"auth.test", "users.info", "users.info"}) {
		t.Fatalf("human avatar calls %v", calls)
	}
	double.mu.Lock()
	double.avatarUser = "U01234567"
	double.largePicture = true
	double.mu.Unlock()
	wantConfigCode(t, f.result(t, "POST", path, nil, 400), "avatar_invalid")
	if got := fileBytes(t, filepath.Join(f.identity(), "team", "members", "agent1", "avatar.png")); string(got) != "picture bytes" {
		t.Fatal("oversized download replaced the avatar")
	}
	double.fail("users.info", "missing_scope")
	wantConfigCode(t, f.result(t, "POST", path, nil, 400), "avatar_missing_scope")
	double.fail("users.info", "xoxb-secret")
	refused := f.request(t, "POST", path, nil, 500)
	wantConfigCode(t, refused.JSON(t), "avatar_import_failed")
	if strings.Contains(string(refused.Body), "xoxb-") {
		t.Fatal("Slack error disclosed a credential")
	}
	wantConfigCode(t, f.result(t, "POST", "/config/members/missing/avatar/slack", nil, 400), "person_not_found")
	wantConfigCode(t, f.result(t, "POST", "/config/members/agent1/avatar/unknown", nil, 404), "avatar_provider_unknown")
	identity := filepath.Join(f.identity(), "team", "members", "agent1", "identity.yml")
	replaceFixtureFile(t, identity, "invalid: [\n")
	broken := f.result(t, "POST", path, nil, 400)
	wantConfigCode(t, broken, "member_config_invalid")
	if broken["context"].(map[string]any)["path"] != identity {
		t.Fatalf("bad identity %v", broken)
	}
}

func TestConfigEmbeddedBranvilWorkspacesAndMemberProfiles(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{CodeHost: true})
	const prefix = "/config/providers/branvil/"
	if got := f.result(t, "POST", prefix+"workspaces", map[string]any{}, 400); got["message"] != base.T("en", "integrations.branvil.api.stopped") {
		t.Fatalf("stopped service %v", got)
	}
	host := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(schedulerBranvil{host.Service})
	if rows := f.result(t, "POST", prefix+"workspaces", nil, 200)["workspaces"].([]any); len(rows) != 0 {
		t.Fatalf("initial workspaces %v", rows)
	}
	for _, name := range []string{"acme", "other"} {
		got := f.result(t, "POST", prefix+"workspaces/create", map[string]any{"name": name}, 200)
		if !slices.Contains(got["workspaces"].([]any), any(name)) {
			t.Fatalf("created namespace %v", got)
		}
	}
	f.request(t, "POST", prefix+"workspaces/create", map[string]any{"name": "acme"}, 400)
	f.request(t, "POST", "/config/init", map[string]any{"config_dir": f.config(), "language": "en"}, 200, "X-GuildBotics-Workspace", "acme")
	if got := f.request(t, "GET", "/config/status", nil, 200, "X-GuildBotics-Workspace", "other").JSON(t); got["workspace"] != nil {
		t.Fatalf("unassigned workspace %v", got)
	}
	other := filepath.Join(f.Root, "other")
	f.request(t, "POST", "/config/init", map[string]any{"config_dir": filepath.Join(other, ".guildbotics", "config"), "language": "en"}, 200, "X-GuildBotics-Workspace", "other")
	if got := f.request(t, "GET", "/config/status", nil, 200, "X-GuildBotics-Workspace", "other").JSON(t); got["workspace"] != other || got["workspace_name"] != "other" {
		t.Fatalf("requested workspace %v", got)
	}
	if got := f.request(t, "GET", "/config/project", nil, 200, "X-GuildBotics-Workspace", "other").JSON(t); got["config_dir"] != filepath.Join(other, ".guildbotics", "config") {
		t.Fatalf("other project read from %v", got["config_dir"])
	}
	if f.result(t, "GET", "/health", nil, 200)["workspace"] != f.Workspace() {
		t.Fatal("view switched active workspace")
	}
	form := agentSetup("agent1")
	f.add(t, form)
	member := host.Want(200, "GET", "/members/agent1", branviltest.OwnerToken, nil)
	if member.S("display_name") != "Test" {
		t.Fatal("agent not registered after save")
	}
	form["person_name"], form["config_dir"] = "Renamed", f.config()
	f.request(t, "PUT", "/config/members/agent1", form, 200)
	member = host.Want(200, "GET", "/members/agent1", branviltest.OwnerToken, nil)
	if member.S("display_name") != "Renamed" {
		t.Fatal("agent profile not updated")
	}
	owner := must(host.Service.App.OwnerName())
	human := agentSetup("human1")
	human["person_type"], human["person_name"] = "human", "Person"
	f.add(t, human)
	if got := host.Want(200, "GET", "/members/"+owner, branviltest.OwnerToken, nil); got.S("display_name") != "Person" {
		t.Fatal("owner profile not updated by sole human")
	}
	png := must(base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII="))
	for _, pair := range [][2]string{{"agent1", "agent1"}, {"human1", owner}} {
		body, mime := avatarForm(t, "me.png", string(png))
		f.request(t, "POST", "/config/members/"+pair[0]+"/avatar", body, 200, "Content-Type", mime)
		if got := host.Want(200, "GET", "/members/"+pair[1], branviltest.OwnerToken, nil); got.S("avatar_url") == "" {
			t.Fatalf("code host lacks avatar for %s", pair[1])
		}
	}
	pictured := host.Want(200, "GET", "/members/agent1", branviltest.OwnerToken, nil).S("avatar_url")
	body, mime := avatarForm(t, "me.png", "not a picture")
	f.request(t, "POST", "/config/members/agent1/avatar", body, 200, "Content-Type", mime)
	if got := host.Want(200, "GET", "/members/agent1", branviltest.OwnerToken, nil).S("avatar_url"); got != pictured {
		t.Fatal("invalid picture replaced code host avatar")
	}
	// People registered before a Hub had only one are still edited.
	replaceFixtureFile(t, filepath.Join(f.identity(), "team/members/human2/identity.yml"), "person_id: human2\nname: Second\nperson_type: human\n")
	replaceFixtureFile(t, filepath.Join(f.config(), "team/members/human2/member.yml"), "is_active: false\n")
	human["person_id"], human["person_name"], human["config_dir"] = "human2", "Another", f.config()
	human["expected_revisions"] = f.result(t, "GET", "/config/members/human2", nil, 200)["revisions"]
	f.request(t, "PUT", "/config/members/human2", human, 200)
	if got := host.Want(200, "GET", "/members/"+owner, branviltest.OwnerToken, nil).S("display_name"); got != "Person" {
		t.Fatalf("owner name after second human: %s", got)
	}
	all := f.request(t, "GET", "/device/workspaces", nil, 200)
	if !strings.Contains(string(all.Body), string(must(json.Marshal(f.Workspace())))) {
		t.Fatalf("registered paths %s", all.Body)
	}
}

func TestConfigProviderOperationsRequireOwner(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	for _, route := range []string{"branvil/workspaces", "branvil/workspaces/create", "slack/app-registrations", "slack/verify-tokens"} {
		response := f.Do(t, f.Request(t, "POST", api.Prefix+"/config/providers/"+route, nil))
		if response.Status != 401 {
			t.Fatalf("%s without credential: %d", route, response.Status)
		}
	}
}

func TestSlackProviderChecksDistinguishCredentialsAndSubscriptions(t *testing.T) {
	t.Parallel()
	f, double := slackSetupFixture(t)
	repo, err := config.NewRepository(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()))
	if err != nil {
		t.Fatal(err)
	}
	service := setup.Setup{Repository: repo, Device: config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}}
	agent := setup.SlackMember{ID: "agent1", Channels: []setup.SlackSubscription{{Name: "general"}}}
	if checks := setup.SlackCredentialChecks(agent, "en"); len(checks) != 2 || checks[0].Status != "error" || checks[1].Status != "error" {
		t.Fatalf("required Slack credentials %v", checks)
	}
	for _, member := range []setup.SlackMember{{ID: "human", Human: true, Channels: agent.Channels}, {ID: "agent1"}} {
		if checks := setup.SlackCredentialChecks(member, "ja"); len(checks) != 0 {
			t.Fatalf("optional Slack credentials %v", checks)
		}
	}
	n := len(double.methods())
	withoutBot := api.SlackProviderChecks(t.Context(), service, []setup.SlackMember{agent}, "en")
	if len(double.methods()) != n || len(withoutBot) != 2 || withoutBot[1].Code != "slack_access" || withoutBot[1].Context["error_type"] != "ServiceError" {
		t.Fatalf("missing credentials %v", withoutBot)
	}
	agent.Secrets, err = service.MemberSecrets(agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		method, code string
		want         []string
	}{
		{"", "", []string{"slack_app_token", "slack_bot_auth", "slack_channel_history"}},
		{"apps.connections.open", "invalid_auth", []string{"slack_app_token_invalid", "slack_bot_auth", "slack_channel_history"}},
		{"auth.test", "invalid_auth", []string{"slack_app_token", "slack_access"}},
		{"conversations.history", "not_in_channel", []string{"slack_app_token", "slack_bot_auth", "slack_channel_not_joined"}},
	} {
		double.fail(row.method, row.code)
		got := api.SlackProviderChecks(t.Context(), service, []setup.SlackMember{agent}, "en")
		double.fail(row.method, "")
		var codes []string
		for _, check := range got {
			codes = append(codes, check.Code)
			if check.Person != agent.ID || strings.Contains(check.Message, "synthetic") {
				t.Fatalf("provider result %v", check)
			}
		}
		if !slices.Equal(codes, row.want) {
			t.Fatalf("%s %s: %v", row.method, row.code, codes)
		}
		if row.code == "not_in_channel" && (!reflect.DeepEqual(got[2].Context, map[string]any{"channel_id": "C01234567", "channel": "general", "bot_name": "Test bot"}) || got[2].Credential) {
			t.Fatalf("unjoined channel %v", got[2])
		}
		if row.method == "auth.test" && (got[1].Context["error_type"] != "SlackApiError" || !strings.Contains(got[1].Message, "auth.test")) {
			t.Fatalf("Slack auth failure %v", got[1])
		}
	}
	n = len(double.methods())
	for _, human := range []struct{ user, status string }{{"", "warning"}, {"U01234567", "ok"}, {"invalid", "error"}} {
		got := api.SlackProviderChecks(t.Context(), service, []setup.SlackMember{{ID: "human1", Human: true, User: human.user}}, "ja")
		if len(got) != 1 || got[0].Status != human.status || got[0].Target != human.user || got[0].Credential {
			t.Fatalf("human Slack account %v", got)
		}
	}
	agent.Channels = nil
	got := api.SlackProviderChecks(t.Context(), service, []setup.SlackMember{agent}, "en")
	if len(got) != 1 || got[0].Code != "slack_not_configured" || len(double.methods()) != n {
		t.Fatalf("no subscriptions %v", got)
	}
}

func TestConfigSlackAvatarSurvivesAWorkspaceSwitch(t *testing.T) {
	t.Parallel()
	f, double := slackSetupFixture(t)
	path := filepath.Join(f.identity(), "team", "members", "agent1", "avatar.png")
	const route = "/config/members/agent1/avatar/slack"
	started, resume := make(chan struct{}), make(chan struct{})
	double.mu.Lock()
	double.avatarStarted, double.avatarRelease = started, resume
	double.mu.Unlock()
	var once sync.Once
	unblock := func() { once.Do(func() { close(resume) }) }
	defer unblock()
	done := make(chan servertest.Response, 1)
	go func() { done <- f.Call(t, "POST", api.Prefix+route, nil) }()
	select {
	case <-started:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	other := filepath.Join(f.Root, "other")
	replaceFixtureFile(t, filepath.Join(other, ".guildbotics", "config", "team", "project.yml"), "language: en\n")
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	unblock()
	if response := <-done; response.Status != 200 {
		t.Fatalf("import after switch %d %s", response.Status, response.Body)
	}
	if string(fileBytes(t, path)) != "picture bytes" {
		t.Fatal("import did not reach its original identity")
	}
}

func TestSlackDiagnosticsUseStoredCredentialsAndTolerateLockedVault(t *testing.T) {
	t.Setenv("AGENT1_SLACK_BOT_TOKEN", "xoxb-environment")
	t.Setenv("AGENT1_SLACK_APP_TOKEN", "xapp-environment")
	f, _ := slackSetupFixture(t)
	repository, err := config.NewRepository(base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace()))
	if err != nil {
		t.Fatal(err)
	}
	service := setup.Setup{Repository: repository, Device: config.DeviceKey{MachineRoot: filepath.Dir(f.Data()), Keychain: f.Keys}}
	person := setup.SlackMember{ID: "agent1"}
	member, err := service.DiagnosticMember(person)
	runtime, readErr := service.MemberSecrets(person.ID)
	if err != nil || readErr != nil || !reflect.DeepEqual(member.Secrets, runtime) || member.Secrets[setup.SlackBotToken] != "xoxb-synthetic" {
		t.Fatal("diagnostics and runtime chose different credentials")
	}
	f.Keys.Set(servertest.Locked)
	member, err = service.DiagnosticMember(person)
	if err != nil || len(member.Secrets) != 0 || member.ID != person.ID {
		t.Fatal("diagnostics did not tolerate the locked keychain")
	}
}

func TestInitCreatesNamedWorkspaceWithoutRebindingIt(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{CodeHost: true})
	host := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(schedulerBranvil{host.Service})
	header := []string{"X-GuildBotics-Workspace", "acme"}
	initAt := func(dir string, status int) {
		t.Helper()
		f.request(t, "POST", "/config/init", map[string]any{"config_dir": dir, "language": "en"}, status, header...)
	}
	initAt(f.config(), 200)
	initAt(filepath.Join(f.Root, "other", ".guildbotics", "config"), 409)
	got := f.request(t, "GET", "/config/project", nil, 200, header...).JSON(t)
	if got["config_dir"] != f.config() {
		t.Fatalf("project directory changed to %v", got["config_dir"])
	}
}

func TestWorkspaceStorage(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{CodeHost: true})
	host := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(schedulerBranvil{host.Service})
	const storage = "/workspace/storage"
	change := func(action, from, to string, status int) map[string]any {
		return f.result(t, "POST", storage, map[string]any{"name": "example", "action": action, "from": from, "to": to}, status)
	}
	root := change("create", "", "", 200)["workspace"].(string)
	header := []string{"X-GuildBotics-Workspace", "example"}
	f.request(t, "POST", "/config/init", map[string]any{"config_dir": filepath.Join(root, ".guildbotics", "config"), "language": "en", "description": "Original", "provider_api_keys": map[string]string{"openai": "synthetic"}}, 200, header...)
	read := func() map[string]any { return f.request(t, "GET", "/config/project", nil, 200, header...).JSON(t) }
	f.request(t, "PUT", "/config/project", map[string]any{"config_dir": read()["config_dir"], "language": "ja", "description": "Edited", "expected_revisions": read()["revisions"]}, 200, header...)
	marker := filepath.Join(root, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	target := must(filepath.EvalSymlinks(t.TempDir()))
	conflict := filepath.Join(target, ".guildbotics")
	if err := os.Mkdir(conflict, 0700); err != nil {
		t.Fatal(err)
	}
	change("move", root, target, 409)
	if read()["description"] != "Edited" {
		t.Fatal("lost source")
	}
	if err := os.Remove(conflict); err != nil {
		t.Fatal(err)
	}
	// Refuse a link in the managed configuration after starting the copy.
	link := filepath.Join(root, ".guildbotics", "config", "outside")
	if err := os.Symlink(marker, link); err == nil {
		change("move", root, target, 409)
		paths := must(workspace.Registered(f.Data()))
		if !slices.Contains(paths, root) || slices.Contains(paths, target) || must(host.Service.App.ExecutionRoot("example")) != root {
			t.Fatal("failed copy changed workspace or protection")
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(conflict); !os.IsNotExist(err) {
			t.Fatal("incomplete copy remains")
		}
	}
	// An incomplete snapshot must leave the registration and index intact.
	dbDir := filepath.Join(f.Data(), "msb", "db")
	if err := os.MkdirAll(dbDir, 0700); err != nil {
		t.Fatal(err)
	}
	db := must(sql.Open("sqlite3", filepath.Join(dbDir, "msb.db")))
	defer db.Close()
	must(db.Exec("CREATE TABLE snapshot_index (artifact_path TEXT PRIMARY KEY, group_path TEXT, digest TEXT)"))
	group := environment.SnapshotsDir(root)
	if err := os.MkdirAll(group, 0700); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(group, "abc")
	must(db.Exec("INSERT INTO snapshot_index VALUES (?, ?, 'digest')", artifact, group))
	checkIndex := func(dir string) {
		t.Helper()
		var path, parent string
		if err := db.QueryRow("SELECT artifact_path, group_path FROM snapshot_index").Scan(&path, &parent); err != nil {
			t.Fatal(err)
		}
		if parent != environment.SnapshotsDir(dir) || path != filepath.Join(parent, "abc") {
			t.Fatal(path, parent)
		}
	}
	change("move", root, target, 409)
	checkIndex(root)
	registered := must(workspace.Registered(f.Data()))
	if !slices.Contains(registered, root) || slices.Contains(registered, target) || must(host.Service.App.ExecutionRoot("example")) != root {
		t.Fatal("snapshot failure changed workspace or protection")
	}
	if err := os.Mkdir(artifact, 0700); err != nil {
		t.Fatal(err)
	}
	// A terminated copy leaves both registrations and an incomplete target.
	if err := workspace.Register(f.Data(), target); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, target} {
		hidden := filepath.Join(dir, ".guildbotics")
		if err := os.MkdirAll(hidden, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(hidden, ".move-example"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	journal := must(json.Marshal(map[string]any{"Name": "example", "From": root, "To": target, "Marker": ".move-example", "Selected": false}))
	if err := os.WriteFile(filepath.Join(f.Data(), "workspace-move.json"), journal, 0600); err != nil {
		t.Fatal(err)
	}
	change("move", root, target, 200)
	checkIndex(target)
	if got := read(); got["description"] != "Edited" || got["provider_api_keys"].(map[string]any)["openai"] != true || got["config_dir"] != filepath.Join(target, ".guildbotics", "config") {
		t.Fatal("project did not follow move")
	}
	fileBytes(t, marker)
	identity := filepath.Join(f.Root, "identity")
	if err := workspace.Register(f.Data(), f.Workspace()); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Register(f.Data(), identity); err != nil {
		t.Fatal(err)
	}
	f.request(t, "DELETE", "/device/workspaces", map[string]any{"workspace_dir": f.Workspace()}, 400, header...)
	gone := filepath.Join(f.Root, "gone")
	if err := workspace.Register(f.Data(), gone); err != nil {
		t.Fatal(err)
	}
	list := f.request(t, "GET", "/device/workspaces", nil, 200, header...)
	var paths []string
	if err := json.Unmarshal(list.Body, &paths); err != nil || !slices.Contains(paths, gone) {
		t.Fatal("orphan not listed")
	}
	f.request(t, "DELETE", "/device/workspaces", map[string]any{"workspace_dir": identity}, 400, header...)
	cli := filepath.Join(t.TempDir(), "identity")
	if err := os.Mkdir(cli, 0700); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Register(f.Data(), cli); err != nil {
		t.Fatal(err)
	}
	details := f.result(t, "GET", "/device/workspaces/details", nil, 200)
	if info := details[cli].(map[string]any); info["protected"] != "" || info["available"] != true || info["name"] != "" {
		t.Fatal("unrelated directory classified as system storage")
	}
	f.request(t, "DELETE", "/device/workspaces", map[string]any{"workspace_dir": cli}, 200, header...)
	if _, err := os.Stat(cli); err != nil {
		t.Fatal(err)
	}
	if details[identity].(map[string]any)["protected"] != "identity" || details[f.Workspace()].(map[string]any)["protected"] != "active" {
		t.Fatal("missing protection")
	}
	if details[gone].(map[string]any)["available"] != false || details[target].(map[string]any)["name"] != "example" || details[root] != nil {
		t.Fatal("registration mismatch")
	}
	f.request(t, "DELETE", "/device/workspaces", map[string]any{"workspace_dir": gone}, 200, header...)
	change("delete", target, "", 200)
	fileBytes(t, filepath.Join(target, ".guildbotics", "config", "team", "project.yml"))
	if roots := must(workspace.Registered(f.Data())); slices.Contains(roots, target) || slices.Contains(roots, gone) || slices.Contains(roots, cli) || !slices.Contains(roots, identity) || !slices.Contains(roots, f.Workspace()) {
		t.Fatal("unexpected registry after removal")
	}
	if runtime.GOOS == "windows" {
		// An earlier version could register the selected directory twice.
		second := strings.ToLower(f.Workspace()[:1]) + f.Workspace()[1:]
		registry := must(json.Marshal([]string{second, f.Workspace()}))
		if err := os.WriteFile(filepath.Join(f.Data(), "workspaces.json"), registry, 0600); err != nil {
			t.Fatal(err)
		}
		f.request(t, "DELETE", "/device/workspaces", map[string]any{"workspace_dir": second}, 200, header...)
		if roots := must(workspace.Registered(f.Data())); !slices.Equal(roots, []string{f.Workspace()}) {
			t.Fatal("kept the second registration", roots)
		}
	}
	if f.result(t, "GET", "/health", nil, 200)["workspace"] != f.Workspace() {
		t.Fatal("execution changed")
	}
}

func TestEditingOtherWorkspaceKeepsRunningService(t *testing.T) {
	t.Parallel()
	fixture, id := runFixture(t, nil)
	f := setupFixture{Fixture: fixture}
	host := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(schedulerBranvil{host.Service})
	if err := host.Service.App.RegisterExecutionRoot(f.Workspace(), "alpha"); err != nil {
		t.Fatal(err)
	}
	replaceFixtureFile(t, filepath.Join(f.Workspace(), ".guildbotics", "local", "service.yml"), "scheduled: true\nroutine: false\nevent_queue: false\n")
	const storage = "/workspace/storage"
	root := f.result(t, "POST", storage, map[string]any{"name": "beta", "action": "create"}, 200)["workspace"].(string)
	header := []string{"X-GuildBotics-Workspace", "beta"}
	dir := filepath.Join(root, ".guildbotics", "config")
	f.request(t, "POST", "/config/init", map[string]any{"language": "en", "config_dir": dir}, 200, header...)
	original := fileBytes(t, filepath.Join(f.config(), "team", "project.yml"))
	f.RunService(t)
	read := func() map[string]any { return f.request(t, "GET", "/config/project", nil, 200, header...).JSON(t) }
	f.request(t, "PUT", "/config/project", map[string]any{"language": "ja", "config_dir": dir, "description": "Only beta", "expected_revisions": read()["revisions"]}, 200, header...)
	if read()["description"] != "Only beta" || string(original) != string(fileBytes(t, filepath.Join(f.config(), "team", "project.yml"))) {
		t.Fatal("cross-workspace save")
	}
	f.request(t, "POST", "/commands/files", map[string]any{"command": "probe", "format": "markdown"}, 200, header...)
	f.request(t, "POST", "/commands/author/apply", map[string]any{"changes": []any{change("create", "helper", "shell", "helper.sh", "echo ok")}}, 200, header...)
	for _, name := range []string{"probe.md", "helper.sh"} {
		fileBytes(t, filepath.Join(dir, "commands", name))
		if _, err := os.Stat(filepath.Join(f.config(), "commands", name)); !os.IsNotExist(err) {
			t.Fatal("command leaked to alpha")
		}
		f.request(t, "GET", "/commands/files/"+fileID(name), nil, 200, header...)
	}
	helper := "/commands/files/" + fileID("helper.sh")
	path := filepath.Join(dir, "commands", "helper.sh")
	f.request(t, "PUT", helper, map[string]any{"content": "echo edited", "expected_revision": revisionOf(t, path)}, 200, header...)
	f.request(t, "DELETE", helper+"?expected_revision="+revisionOf(t, path), nil, 200, header...)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("beta helper still exists")
	}
	f.request(t, "POST", "/commands/run", map[string]any{"command": "probe", "person": "alex"}, 409, header...)
	f.request(t, "POST", "/commands/run", map[string]any{"command": "probe", "request_id": receiptID(f.Fixture)}, 409, header...)
	f.request(t, "POST", "/commands/author", authoring("create"), 409, header...)
	doc := filepath.Join(root, ".guildbotics", "state", "documents", "personal", "alex", "doc")
	replaceFixtureFile(t, filepath.Join(doc, "meta.yml"), "title: Beta\ncreated_by: alex\npinned: false\n")
	replaceFixtureFile(t, filepath.Join(doc, "body.md"), "Only beta")
	note := diagnosticRow(t, f.request(t, "GET", "/notes", nil, 200, header...).JSON(t)["notes"], "id", "doc")
	f.request(t, "POST", "/notes", map[string]any{"action": "archive", "id": "doc", "owner": note["owner"], "revision": note["revision"]}, 200, header...)
	remove := map[string]any{"name": "beta", "action": "delete", "from": root}
	f.request(t, "POST", storage, remove, 409)
	f.request(t, "POST", "/workspace", map[string]any{"workspace_dir": root}, 409, header...)
	if health := f.result(t, "GET", "/health", nil, 200); health["workspace_id"] != id || health["workspace"] != f.Workspace() {
		t.Fatal("active workspace changed")
	}
	if f.result(t, "GET", "/scheduler/status", nil, 200)["has_active_work"] != true {
		t.Fatal("service stopped")
	}
	stopScheduler(t, fixture, true)
	host.Want(201, "POST", "/repos", branviltest.OwnerToken, map[string]any{"path": "beta/demo"})
	f.request(t, "POST", storage, remove, 400)
	if read()["description"] != "Only beta" {
		t.Fatal("deletion detached a nonempty workspace")
	}
}

func TestMovingSelectedWorkspacePersistsExecutionTarget(t *testing.T) {
	t.Parallel()
	fixture, id := runFixture(t, nil)
	f := setupFixture{Fixture: fixture}
	host := branviltest.Start(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(schedulerBranvil{host.Service})
	root, target := f.Workspace(), t.TempDir()
	if err := host.Service.App.RegisterExecutionRoot(root, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteActive(f.Data(), root); err != nil {
		t.Fatal(err)
	}
	move := map[string]any{"name": "alpha", "action": "move", "from": root, "to": target}
	f.request(t, "POST", "/workspace/storage", move, 200)
	health := f.result(t, "GET", "/health", nil, 200)
	if health["workspace_id"] != id || health["workspace"] != target || must(workspace.ReadActive(f.Data())) != target || must(host.Service.App.ExecutionRoot("alpha")) != target {
		t.Fatal("moved workspace identity or persisted selection changed")
	}
}
