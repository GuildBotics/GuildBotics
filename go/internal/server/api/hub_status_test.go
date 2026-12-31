package api_test

import (
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

func TestHubStatusShowsBuildAndDrainingWithoutWritingWorkspace(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	dir := t.TempDir()
	pkg := filepath.Join(dir, "guildbotics")
	sha := strings.Repeat("a", 40)
	replacement := strings.Repeat("b", 40)
	build := filepath.Join(dir, "hub-build.json")
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	f := newSetupFixture(t, servertest.Options{Package: pkg, Now: func() time.Time { return now }})
	f.init(t, nil)
	project := filepath.Join(f.config(), "team", "project.yml")
	replaceFixtureFile(t, project, "language: en\nservices:\n  code_hosting_service: {name: branvil}\n")
	status := func() map[string]any { return f.result(t, "GET", "/hub-status", nil, 200) }
	for _, write := range []bool{false, true} {
		if write {
			replaceFixtureFile(t, build, `{}`)
		}
		if got := status(); got["current"] != nil || got["operation"] != nil {
			t.Fatal(got)
		}
	}
	for _, tag := range []any{nil, "release/test"} {
		metadata := map[string]any{"sha": sha, "subject": "Built source", "remote": world.URL + "/git/acme/demo.git"}
		if tag != nil {
			metadata["tag"] = tag
		}
		replaceFixtureFile(t, build, string(must(base.EncodeJSON(metadata))))
		want := map[string]any{"sha": sha, "subject": "Built source", "tag": tag, "url": nil}
		got := status()
		if _, releases := got["releases"]; !reflect.DeepEqual(got["current"], want) || releases {
			t.Fatal(got)
		}
	}
	f.API.AttachCodeHost(schedulerBranvil{world.Service})
	if row := diagnosticFields(t, status()["current"]); row["url"] != world.URL+"/workspaces/acme/repos/demo/commits/"+sha {
		t.Fatal(row)
	}
	for _, invalid := range []map[string]any{
		{"phase": "draining", "commit": sha, "subject": "Title"},
		{"phase": "preparing", "commit": sha[:39], "subject": "Title"},
		{"phase": "preparing", "commit": strings.Repeat("z", 40), "subject": "Title"},
		{"phase": "preparing", "commit": sha},
	} {
		wantConfigCode(t, f.result(t, "POST", "/hub-status", invalid, 400), "validation_error")
	}
	if got := status(); got["operation"] != nil || got["target"] != nil {
		t.Fatal(got)
	}
	prepare := map[string]any{"phase": "preparing", "commit": replacement, "subject": "Next"}
	f.result(t, "POST", "/hub-status", prepare, 200)
	state := f.result(t, "GET", "/hub-status", nil, 200)
	if target := diagnosticFields(t, state["target"]); target["sha"] != replacement || target["subject"] != "Next" || target["url"] != world.URL+"/workspaces/acme/repos/demo/commits/"+replacement {
		t.Fatal(target)
	}
	if operation := diagnosticFields(t, state["operation"]); operation["kind"] != "update" || operation["phase"] != "preparing" ||
		!reflect.DeepEqual(operation["waiting"], map[string]any{"runs": float64(0), "ci_jobs": float64(0)}) {
		t.Fatal(operation)
	}
	replaceFixtureFile(t, build, `{"sha":"`+sha+`","subject":"Built source","tag":"release/test","remote":"https://unrecognized.test/demo.git"}`)
	state = status()
	if current := diagnosticFields(t, state["current"]); current["sha"] != sha || current["subject"] != "Built source" ||
		current["tag"] != "release/test" || current["url"] != nil || diagnosticFields(t, state["target"])["url"] != nil {
		t.Fatal(state)
	}
	f.result(t, "POST", "/hub-status", map[string]any{"clear": true}, 200)
	if state = status(); state["operation"] != nil || state["target"] != nil {
		t.Fatal(state)
	}
	f.result(t, "POST", "/hub-status", prepare, 200)
	configBefore := fileBytes(t, project)
	f.result(t, "POST", "/shutdown", map[string]any{"reason": "update"}, 202)
	f.result(t, "POST", "/hub-status", map[string]any{"clear": true}, 200)
	state = f.result(t, "GET", "/hub-status", nil, 200)
	if operation := diagnosticFields(t, state["operation"]); operation["phase"] != "draining" || operation["commit"] != replacement {
		t.Fatal(operation)
	}
	if !reflect.DeepEqual(fileBytes(t, project), configBefore) {
		t.Fatal("maintenance changed the shared configuration")
	}
	for _, p := range []string{"/verify", "/diagnostics/scenario", "/diagnostics/troubleshoot"} {
		wantConfigCode(t, f.result(t, "POST", p, nil, 503), "server_stopping")
	}
}

func TestHubDefaultStopDiscardsPreparedUpdate(t *testing.T) {
	f := newSetupFixture(t, servertest.Options{})
	f.result(t, "POST", "/hub-status", map[string]any{"phase": "preparing", "commit": strings.Repeat("a", 40), "subject": "Next"}, 200)
	f.result(t, "POST", "/shutdown", map[string]any{}, 202)
	got := f.result(t, "GET", "/hub-status", nil, 200)
	operation := diagnosticFields(t, got["operation"])
	if operation["kind"] != "stop" || operation["phase"] != "draining" || operation["commit"] != nil || got["target"] != nil {
		t.Fatal(got)
	}
}

func TestHubManualUpdateConfirmationUsesSessionAndMatchesSteps(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".local", "state", "guildbotics", "Hub-copy")
	f := newSetupFixture(t, servertest.Options{HubExecutable: filepath.Join(dir, "builds", "current")})
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const next = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	write := func(commit string, version string) {
		replaceFixtureFile(t, filepath.Join(dir, base.HubUpdateStateFile),
			`{"status":{"kind":"manual","sha":"`+commit+`","release":"release/test","steps":[{"version":`+version+`,"ticket":"https://example.test/task"}]},"update_failure":null}`)
	}
	write(sha, "8")
	read := func() map[string]any {
		return diagnosticFields(t, f.result(t, "GET", "/hub-status", nil, 200)["update"])
	}
	if got := read(); got["confirmed"] != false || got["sha"] != sha || got["kind"] != "manual" {
		t.Fatal(got)
	}
	confirm := api.Prefix + "/hub-status/confirm"
	f.request(t, "POST", "/hub-status/confirm", map[string]any{"sha": sha}, 401)
	cookie, csrf := sessionOf(t, f.Fixture)
	call := func(sha, csrf string) servertest.Response {
		return f.Do(t, f.Request(t, "POST", confirm, map[string]any{"sha": sha}, "Cookie", cookie, loopbackauth.CSRFHeader, csrf))
	}
	if result := call(sha, ""); result.Status != http.StatusForbidden {
		t.Fatal(result.Status)
	}
	if result := call(next, csrf); result.Status != 409 || result.JSON(t)["code"] != "hub_update_changed" {
		t.Fatalf("%d %s", result.Status, result.Body)
	}
	if result := call(sha, csrf); result.Status != 200 {
		t.Fatalf("%d %s", result.Status, result.Body)
	}
	if got := read(); got["confirmed"] != true {
		t.Fatal(got)
	}
	write(next, "8")
	if got := read(); got["confirmed"] != false || got["sha"] != next {
		t.Fatal(got)
	}
	write(sha, "9")
	if got := read(); got["confirmed"] != false {
		t.Fatal(got)
	}
	replaceFixtureFile(t, filepath.Join(dir, base.HubUpdateStateFile),
		`{"status":null,"update_failure":{"kind":"failed","sha":"`+next+`","stage":"build","reason":"failed","next":"retry"}}`)
	if got := read(); got["kind"] != "failed" || got["stage"] != "build" || got["next"] != "retry" {
		t.Fatal(got)
	}
	f.result(t, "POST", "/shutdown", map[string]any{"reason": "stop"}, 202)
	if result := call(next, csrf); result.Status != 409 || result.JSON(t)["code"] != "server_stopping" {
		t.Fatalf("%d %s", result.Status, result.Body)
	}
}

func TestHubUpdatePreferencesPinTheDisplayedRelease(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "guildbotics", "Hub")
	f := newSetupFixture(t, servertest.Options{HubExecutable: filepath.Join(dir, "builds", "current")})
	path := "/hub-status/preferences"
	p := base.HubPreferences{Channel: "stable", Paused: true}
	cookie, csrf := sessionOf(t, f.Fixture)
	save := func(want int) {
		t.Helper()
		got := f.Do(t, f.Request(t, "POST", api.Prefix+path, p, "Cookie", cookie, loopbackauth.CSRFHeader, csrf))
		if got.Status != want {
			t.Fatalf("%d %s", got.Status, got.Body)
		}
	}
	f.request(t, "POST", path, p, 401)
	save(200)
	sha := strings.Repeat("a", 40)
	replaceFixtureFile(t, filepath.Join(dir, base.HubUpdateStateFile), `{"check":{"channel":"stable","state":"available","sha":"`+sha+`"},"status":{"kind":"manual","sha":"`+sha+`","release":"stable/new","steps":[]}}`)
	status := func() map[string]any { return f.result(t, "GET", "/hub-status", nil, 200) }
	if status()["update"] != nil {
		t.Fatal("unexpected banner while paused")
	}
	replaceFixtureFile(t, filepath.Join(dir, base.HubUpdateStateFile), `{"update_failure":{"kind":"failed","stage":"update","sha":"`+sha+`","reason":"interrupted","next":"recover"}}`)
	if status()["update"] == nil {
		t.Fatal("lost failure while paused")
	}
	replaceFixtureFile(t, filepath.Join(dir, base.HubUpdateStateFile), `{"check":{"channel":"stable","state":"available","sha":"`+sha+`"},"status":{"kind":"manual","sha":"`+sha+`","release":"stable/new","steps":[]}}`)
	p.Until = strings.Repeat("b", 40)
	save(409)
	p.Until = sha
	save(200)
	if status()["update"] == nil || diagnosticFields(t, status()["preferences"])["until"] != sha {
		t.Fatal(status())
	}

	request := diagnosticFields(t, status()["preferences"])["request"].(string)
	replaceFixtureFile(t, filepath.Join(dir, base.HubUpdateStateFile), `{"check":{"channel":"stable","state":"available","sha":"`+sha+`"},"attempt":"`+sha+`","result":"failed","finished_request":"`+request+`"}`)
	if diagnosticFields(t, status()["preferences"])["until"] != "" {
		t.Fatal("failed request still active")
	}
	save(200)
	if diagnosticFields(t, status()["preferences"])["until"] != sha {
		t.Fatal("new request suppressed")
	}
}

func TestWindowsHubUpdateStatus(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".guildbotics-hub", "Hub-test")
	f := newSetupFixture(t, servertest.Options{HubExecutable: filepath.Join(dir, "builds", "current.exe")})
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	replaceFixtureFile(t, filepath.Join(dir, base.HubUpdateStateFile),
		`{"status":{"kind":"manual","sha":"`+sha+`","release":"stable/test","steps":[{"version":8,"ticket":"https://example.test/task"}]}}`)
	read := func() map[string]any {
		got := f.result(t, "GET", "/hub-status", nil, 200)
		if got["preferences"] == nil {
			t.Fatal(got)
		}
		return diagnosticFields(t, got["update"])
	}
	if got := read(); got["confirmed"] != false || got["kind"] != "manual" || got["sha"] != sha {
		t.Fatal(got)
	}
	cookie, csrf := sessionOf(t, f.Fixture)
	res := f.Do(t, f.Request(t, "POST", api.Prefix+"/hub-status/confirm", map[string]any{"sha": sha}, "Cookie", cookie, loopbackauth.CSRFHeader, csrf))
	if res.Status != 200 || read()["confirmed"] != true {
		t.Fatal(res.Status)
	}
}
