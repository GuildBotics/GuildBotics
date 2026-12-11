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
	replaceFixtureFile(t, filepath.Join(dir, "hub-build.json"), `{"sha":"`+sha+`","subject":"Built source","tag":"release/test","remote":"`+world.URL+`/git/acme/demo.git"}`)
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	f := newSetupFixture(t, servertest.Options{Package: pkg, Now: func() time.Time { return now }})
	f.init(t, nil)
	project := filepath.Join(f.config(), "team", "project.yml")
	replaceFixtureFile(t, project, "language: en\nservices:\n  code_hosting_service: {name: branvil}\n")
	current := func() map[string]any {
		return diagnosticFields(t, f.result(t, "GET", "/hub-status", nil, 200)["current"])
	}
	if row := current(); row["sha"] != sha || row["subject"] != "Built source" || row["tag"] != "release/test" || row["url"] != nil {
		t.Fatal(row)
	}
	f.API.AttachCodeHost(schedulerBranvil{world.Service})
	if row := current(); row["url"] != world.URL+"/workspaces/acme/repos/demo/commits/"+sha {
		t.Fatal(row)
	}
	f.result(t, "POST", "/hub-status", map[string]any{"phase": "preparing", "commit": "short", "subject": "Next"}, 400)
	f.result(t, "POST", "/hub-status", map[string]any{"phase": "preparing", "commit": replacement, "subject": "Next"}, 200)
	state := f.result(t, "GET", "/hub-status", nil, 200)
	if target := diagnosticFields(t, state["target"]); target["sha"] != replacement || target["url"] != world.URL+"/workspaces/acme/repos/demo/commits/"+replacement {
		t.Fatal(target)
	}
	if operation := diagnosticFields(t, state["operation"]); operation["kind"] != "update" || operation["phase"] != "preparing" ||
		!reflect.DeepEqual(operation["waiting"], map[string]any{"runs": float64(0), "ci_jobs": float64(0)}) {
		t.Fatal(operation)
	}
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

func TestHubManualUpdateConfirmationUsesSessionAndMatchesSteps(t *testing.T) {
	dir := t.TempDir()
	f := newSetupFixture(t, servertest.Options{HubUpdateDir: dir})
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
	if data := string(fileBytes(t, filepath.Join(dir, "auto-update-confirmed.json"))); data != `[{"version":8,"ticket":"https://example.test/task"}]` {
		t.Fatal(data)
	}
	write(next, "8")
	if got := read(); got["confirmed"] != true || got["sha"] != next {
		t.Fatal(got)
	}
	write(next, "9")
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
