package observability

// Device health folded from recorded facts (crates/gb-observability/tests/health.rs).
// The alerts still carry their screen-facing `code` and `actions`, so the
// tests compare them as the Rust ones do.

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base"
)

type healthFixture struct {
	t     *testing.T
	dir   string
	store Diagnostics
}

func newHealthFixture(t *testing.T) healthFixture {
	dir := t.TempDir()
	return healthFixture{t: t, dir: dir, store: openHealthStore(dir)}
}

// openHealthStore opens the workspace's diagnostics as a newly started
// process does.
func openHealthStore(dir string) Diagnostics {
	return NewRecorder(slog.New(slog.DiscardHandler)).Diagnostics(dir)
}

func (f healthFixture) record(r map[string]any) {
	f.store.Record(r)
}

func (f healthFixture) list() []any {
	return f.view(map[string]any{}, nil, "")
}

func (f healthFixture) view(runtime any, conditions []map[string]any, dismiss string) []any {
	return listedAlerts(f.t, f.store, runtime, conditions, dismiss)
}

func (f healthFixture) dismiss(id string) {
	f.view(map[string]any{}, nil, id)
}

func (f healthFixture) path() string {
	return filepath.Join(f.dir, ".guildbotics", "local", "run", "diagnostics.jsonl")
}

func (f healthFixture) statePath() string {
	return filepath.Join(filepath.Dir(f.path()), "system-alerts.json")
}

func (f healthFixture) state() map[string]any {
	f.t.Helper()
	data, err := os.ReadFile(f.statePath())
	if err != nil {
		f.t.Fatal(err)
	}
	return healthObject(f.t, string(data))
}

func listedAlerts(t *testing.T, store Diagnostics, runtime any, conditions []map[string]any, dismiss string) []any {
	t.Helper()
	alerts, ok := get(ListSystemAlerts(store, runtime, conditions, dismiss), "alerts").([]any)
	if !ok {
		t.Fatal("the alerts are not a list")
	}
	return alerts
}

// healthJSON is the JSON value of text, as the records are read.
func healthJSON(t *testing.T, text string) any {
	t.Helper()
	value, err := base.ParseJSON([]byte(text))
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return value
}

func healthObject(t *testing.T, text string) map[string]any {
	t.Helper()
	object, ok := healthJSON(t, text).(map[string]any)
	if !ok {
		t.Fatalf("%s is not an object", text)
	}
	return object
}

func healthEvent(t *testing.T, kind string) map[string]any {
	return healthObject(t, fmt.Sprintf(`{"kind":"event","type":%q,"timestamp":"2026-07-11T10:00:00+09:00",
		"trace_id":"trace-1","person_id":"alice","command":"workflows/demo","payload":{}}`, kind))
}

func healthCall(t *testing.T, status, service, provider, category string) map[string]any {
	r := healthEvent(t, "span."+status)
	r["attributes"] = healthJSON(t, fmt.Sprintf(`{"credential.provider":%q,"llm.provider":%q,"error.category":%q,
		"error.status_code":429,"error.response":%q}`, service, provider, category, category+" answer"))
	return r
}

func healthCheck(t *testing.T, eventType, service, status string) map[string]any {
	r := healthEvent(t, eventType)
	r["payload"] = healthJSON(t, fmt.Sprintf(`{"checks":[{"section":%q,"code":"llm_api_key","status":%q,
		"person_id":"alice","credential":true,"context":{"provider":"openai"}}]}`, service, status))
	return r
}

func healthRefused(t *testing.T, provider string) map[string]any {
	r := healthEvent(t, "credential.failed")
	r["payload"] = map[string]any{"provider": provider}
	return r
}

// healthTurn is a CLI agent turn's end; specified is its model_specified as
// JSON.
func healthTurn(t *testing.T, person, tool, model, specified, effort, stamp, status string) map[string]any {
	return healthObject(t, fmt.Sprintf(`{"kind":"event","type":"span.%s","timestamp":%q,"person_id":%q,
		"attributes":{"agent.kind":"cli_agent","agent.adapter":%q},
		"payload":{"model":%q,"model_specified":%s,"effort":%q}}`, status, stamp, person, tool, model, specified, effort))
}

// healthListening is the runtime of a listener on chat, refused for alice
// when failed.
func healthListening(t *testing.T, chat string, failed bool) map[string]any {
	persons := "[]"
	if failed {
		persons = `["alice"]`
	}
	return healthObject(t, fmt.Sprintf(`{"events":{"events_chat_provider":%q,"events_auth_failed_persons":%s,
		"started_at":"2026-07-11T10:00:00+09:00"}}`, chat, persons))
}

func wantHealthJSON(t *testing.T, got any, want string) {
	t.Helper()
	if !equal(got, healthJSON(t, want)) {
		t.Fatalf("got %s, want %s", compact(got), want)
	}
}

// wantAlert checks the fields of want, a JSON object, in alert.
func wantAlert(t *testing.T, alert any, want string) {
	t.Helper()
	for key, value := range healthObject(t, want) {
		if !equal(get(alert, key), value) {
			t.Fatalf("%s of %s is not %s", key, compact(alert), compact(value))
		}
	}
}

func wantAlertCount(t *testing.T, alerts []any, n int) {
	t.Helper()
	if len(alerts) != n {
		t.Fatalf("got %d alerts, want %d: %s", len(alerts), n, compact(alerts))
	}
}

func alertIDs(alerts []any) []any {
	ids := []any{}
	for _, a := range alerts {
		ids = append(ids, get(a, "id"))
	}
	return ids
}

func findAlert(t *testing.T, alerts []any, id string) any {
	t.Helper()
	for _, a := range alerts {
		if eqStr(get(a, "id"), id) {
			return a
		}
	}
	t.Fatalf("no alert %s in %s", id, compact(alerts))
	return nil
}

func hasAlert(alerts []any, id string) bool {
	for _, a := range alerts {
		if eqStr(get(a, "id"), id) {
			return true
		}
	}
	return false
}

// Listing again with nothing new leaves the saved alert state untouched.
func TestUnchangedAlertStateIsNotRewritten(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	f.list()
	old := time.Unix(123, 0)
	if err := os.Chtimes(f.statePath(), time.Time{}, old); err != nil {
		t.Fatal(err)
	}
	f.list()
	if info, err := os.Stat(f.statePath()); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("the state was rewritten: %v %v", info, err)
	}
}

const alertSaveChild = "alert-save-child="

// sigxfsz is SIGXFSZ, the same number on Linux, macOS and the BSDs; the
// syscall package names it on Unix only.
const sigxfsz = syscall.Signal(0x19)

// A save cut off by the file size limit leaves the saved state, dismissals
// included, as it was.
//
// The Rust child is killed by SIGXFSZ when its save passes the limit. Go's
// runtime ignores SIGXFSZ (the write fails with EFBIG instead), so the child
// here takes the signal and ends as its default action would.
func TestInterruptedAlertSavePreservesDismissedState(t *testing.T) {
	for _, arg := range flag.Args() {
		if workspace, ok := strings.CutPrefix(arg, alertSaveChild); ok {
			exceeded := make(chan os.Signal, 1)
			signal.Notify(exceeded, sigxfsz)
			ListSystemAlerts(openHealthStore(workspace), map[string]any{}, nil, "")
			select {
			case <-exceeded:
				os.Exit(128 + int(sigxfsz))
			case <-time.After(10 * time.Second):
			}
			return
		}
	}
	if runtime.GOOS == "windows" {
		t.Skip("the file size limit is a Unix one")
	}
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	f.list()
	f.dismiss("command_failed:alice:workflows/demo")
	before, err := os.ReadFile(f.statePath())
	if err != nil {
		t.Fatal(err)
	}
	r := healthEvent(t, "command.failed")
	r["command"] = strings.Repeat("x", 20000)
	f.record(r)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := base.Command(context.Background(), "/bin/sh", []string{"-c",
		`ulimit -c 0; ulimit -f 1; exec "$1" -test.run='^TestInterruptedAlertSavePreservesDismissedState$' "$2"`,
		"alert-save-test", exe, alertSaveChild + f.dir}, []string{}, f.dir)
	if output, err := child.CombinedOutput(); err == nil {
		t.Fatalf("the child's save was not interrupted:\n%s", output)
	}
	if after, err := os.ReadFile(f.statePath()); err != nil || string(after) != string(before) {
		t.Fatalf("the alert state changed: %v", err)
	}
	alerts := f.list()
	wantAlertCount(t, alerts, 1)
	if eqStr(get(alerts[0], "id"), "command_failed:alice:workflows/demo") {
		t.Fatal("the dismissed alert is shown again")
	}
}

// Each member's last finished or failed turn of each CLI agent is read as
// recorded, by when it happened rather than when it was written.
func TestLatestFinishedOrFailedTurnPerMemberAndTool(t *testing.T) {
	f := newHealthFixture(t)
	for _, r := range [][7]string{
		{"alice", "codex", "old", "false", "low", "2026-09-29T10:00:00Z", "finished"},
		{"alice", "claude", "sonnet", "true", "high", "2026-09-29T10:00:00Z", "finished"},
		{"bob", "codex", "bob-model", "false", "xhigh", "2026-09-29T10:00:00Z", "finished"},
		{"alice", "codex", "", "false", "", "2026-09-29T12:00:00Z", "failed"},
		{"alice", "codex", "late-arriving-old", "false", "", "2026-09-29T19:30:00+09:00", "finished"},
		{"alice", "codex", "still-running", "false", "", "2026-09-30T00:00:00Z", "started"},
	} {
		f.record(healthTurn(t, r[0], r[1], r[2], r[3], r[4], r[5], r[6]))
	}
	wantHealthJSON(t, f.store.LastCLIAgentTurns(), `[
		{"person_id":"alice","agent":"claude","model":"sonnet","model_specified":true,"effort":"high","timestamp":"2026-09-29T10:00:00Z"},
		{"person_id":"alice","agent":"codex","model":"","model_specified":false,"effort":"","timestamp":"2026-09-29T12:00:00Z"},
		{"person_id":"bob","agent":"codex","model":"bob-model","model_specified":false,"effort":"xhigh","timestamp":"2026-09-29T10:00:00Z"}
	]`)
}

// A turn missing its member, tool, model choice or time is left out rather
// than completed from the current settings.
func TestIncompleteTurnFactsAreNotInferredFromCurrentSettings(t *testing.T) {
	for _, c := range [][4]string{
		{"", "codex", "false", "2026-09-29T10:00:00Z"},
		{"alice", "", "false", "2026-09-29T10:00:00Z"},
		{"alice", "codex", "null", "2026-09-29T10:00:00Z"},
		{"alice", "codex", "false", "invalid"},
	} {
		f := newHealthFixture(t)
		f.record(healthTurn(t, c[0], c[1], "actual", c[2], "", c[3], "finished"))
		wantHealthJSON(t, f.store.LastCLIAgentTurns(), `[]`)
	}
}

// The latest call of each inference provider decides whether it is failing,
// and only a failure of a known category counts.
func TestEachKeysLatestCallDecidesItsState(t *testing.T) {
	f := newHealthFixture(t)
	for _, c := range [][5]string{
		{"failed", "2026-10-08T10:00:00Z", "llm", "openai", "credit"},
		{"finished", "2026-10-08T10:05:00Z", "llm", "openai", ""},
		{"failed", "2026-10-08T10:00:00Z", "llm", "anthropic", "credit"},
		{"failed", "2026-10-08T19:10:00+09:00", "llm", "anthropic", "rate_limit"},
		{"finished", "2026-10-08T19:00:00+09:00", "llm", "anthropic", ""},
		{"failed", "2026-10-08T10:00:00Z", "jev", "", "authentication"},
		{"failed", "2026-10-08T11:00:00Z", "jev", "", ""},
	} {
		r := healthCall(t, c[0], c[2], c[3], c[4])
		r["timestamp"] = c[1]
		f.record(r)
	}
	other := healthEvent(t, "span.failed")
	other["attributes"] = map[string]any{"agent.kind": "cli_agent", "error.category": "credit"}
	f.record(other)
	wantHealthJSON(t, f.store.InferenceFailures(), `{
		"llm":{"anthropic":{"category":"rate_limit","timestamp":"2026-10-08T19:10:00+09:00","status_code":429,"response":"rate_limit answer"}},
		"jev":{"category":"authentication","timestamp":"2026-10-08T10:00:00Z","status_code":429,"response":"authentication answer"}}`)
}

// A workspace without records has no turns and no failures.
func TestNoRecordsReadAsNoTurnsAndNoFailures(t *testing.T) {
	f := newHealthFixture(t)
	wantHealthJSON(t, f.store.LastCLIAgentTurns(), `[]`)
	wantHealthJSON(t, f.store.InferenceFailures(), `{"llm":{},"jev":null}`)
}

// A failed credential check opens the member's alert, and a passing one
// closes it.
func TestCredentialAlertOpensOnFirstErrorAndClosesOnSuccess(t *testing.T) {
	for _, p := range []string{"github", "slack"} {
		f := newHealthFixture(t)
		f.record(healthCheck(t, "diagnostics.completed", p, "error"))
		a := f.list()
		wantAlertCount(t, a, 1)
		wantAlert(t, a[0], fmt.Sprintf(`{"id":"credential:%s:alice","code":"credential","provider":%q,
			"person_id":"alice","severity":"critical"}`, p, p))
		f.record(healthCheck(t, "diagnostics.completed", p, "ok"))
		wantAlertCount(t, f.list(), 0)
	}
}

// Repeated failures of a command are one warning counting them, closed by a
// later success of the member.
func TestCommandFailureWarnsOnceAndLaterSuccessClosesIt(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	r := healthEvent(t, "command.failed")
	r["trace_id"] = "trace-2"
	f.record(r)
	wantAlert(t, f.list()[0], `{"code":"command_failed","severity":"warning","occurrence_count":2}`)
	r = healthEvent(t, "command.finished")
	r["trace_id"] = "trace-3"
	r["command"] = "other"
	f.record(r)
	wantAlertCount(t, f.list(), 0)
}

// An open alert is kept in the saved state, past a rotated index and a
// restarted service.
func TestUnresolvedAlertSurvivesDiagnosticsRotationAndServiceRestart(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	wantAlertCount(t, f.list(), 1)
	if err := os.WriteFile(f.path(), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	restarted := listedAlerts(t, openHealthStore(f.dir), map[string]any{}, nil, "")
	wantAlert(t, restarted[0], `{"code":"command_failed"}`)
}

// The trace that was rate limited does not close its own warning by
// finishing.
func TestRateLimitIsNotClosedByFinishFromSameTrace(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "workflow.rate_limited"))
	f.record(healthEvent(t, "command.finished"))
	wantAlert(t, f.list()[0], `{"code":"rate_limited"}`)
}

// A rate limit of the command replaces its earlier failure warning.
func TestRateLimitReplacesCommandFailureFromAnEarlierTrace(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	r := healthEvent(t, "workflow.rate_limited")
	r["trace_id"] = "trace-2"
	f.record(r)
	a := f.list()
	wantAlertCount(t, a, 1)
	wantAlert(t, a[0], `{"code":"rate_limited"}`)
}

// A failed check that is not about a credential opens no credential alert.
func TestNonCredentialDiagnosticErrorDoesNotOpenCredentialAlert(t *testing.T) {
	f := newHealthFixture(t)
	for _, p := range []string{"github", "slack"} {
		r := healthCheck(t, "diagnostics.completed", p, "error")
		get(r, "payload", "checks").([]any)[0].(map[string]any)["credential"] = false
		f.record(r)
	}
	wantAlertCount(t, f.list(), 0)
}

// Members failing the same provider's key share one alert of the provider,
// closed by a successful call to it.
func TestLlmDiagnosticsOpenOneAlertPerProvider(t *testing.T) {
	f := newHealthFixture(t)
	r := healthCheck(t, "diagnostics.completed", "llm", "error")
	payload := r["payload"].(map[string]any)
	bob := cloneObject(payload["checks"].([]any)[0].(map[string]any))
	bob["person_id"] = "bob"
	payload["checks"] = append(payload["checks"].([]any), bob)
	f.record(r)
	a := f.list()
	wantAlertCount(t, a, 1)
	wantAlert(t, a[0], `{"id":"credential:llm:openai","code":"credential_llm","person_id":"","command":"openai"}`)
	f.record(healthCall(t, "finished", "llm", "openai", ""))
	wantAlertCount(t, f.list(), 0)
}

// Finding the key configured closes the alert of its missing key.
func TestFindingTheKeyConfiguredClosesItsMissingKeyAlert(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthCheck(t, "diagnostics.completed", "llm", "error"))
	wantAlert(t, f.list()[0], `{"id":"credential:llm:openai"}`)
	f.record(healthCheck(t, "verify.completed", "llm", "ok"))
	wantAlertCount(t, f.list(), 0)
}

// A call refused for authentication or credit opens its provider's alert,
// in place of the command's warning, until a call to it succeeds.
func TestARefusedInferenceCallOpensTheProvidersAlertUntilOneSucceeds(t *testing.T) {
	for _, s := range [][3]string{{"llm", "openai", "credential_llm"}, {"jev", "", "credential_jev"}} {
		service, provider, code := s[0], s[1], s[2]
		for _, category := range []string{"authentication", "credit"} {
			for _, first := range []bool{false, true} {
				f := newHealthFixture(t)
				if first {
					f.record(healthEvent(t, "command.failed"))
				}
				f.record(healthCall(t, "failed", service, provider, category))
				if !first {
					f.record(healthEvent(t, "command.failed"))
				}
				a := f.list()
				wantAlertCount(t, a, 1)
				wantAlert(t, a[0], fmt.Sprintf(`{"id":"inference:%s:%s","code":%q,"reason":%q,"command":%q,
					"trace_id":"trace-1"}`, service, provider, code, category, provider))
				f.record(healthCall(t, "finished", "llm", "anthropic", ""))
				wantAlertCount(t, f.list(), 1)
				f.record(healthCall(t, "finished", service, provider, ""))
				wantAlertCount(t, f.list(), 0)
			}
		}
	}
}

// A refusal that passes by itself, such as a rate limit, opens no alert.
func TestARefusalThatPassesByItselfOpensNoAlert(t *testing.T) {
	for _, c := range []string{"rate_limit", "other", ""} {
		f := newHealthFixture(t)
		f.record(healthCall(t, "failed", "llm", "openai", c))
		wantAlertCount(t, f.list(), 0)
	}
}

// Checking that the key is configured never closes a refusal; only a
// successful call does.
func TestCheckingTheKeyIsConfiguredNeverSettlesARefusal(t *testing.T) {
	for _, checks := range [][][2]string{
		{{"verify.completed", "ok"}},
		{{"verify.completed", "error"}, {"verify.completed", "ok"}},
		{{"verify.completed", ""}},
		{{"diagnostics.completed", "error"}, {"verify.completed", "ok"}},
		{{"diagnostics.completed", ""}},
	} {
		f := newHealthFixture(t)
		f.record(healthCall(t, "failed", "llm", "openai", "credit"))
		for _, c := range checks {
			r := healthCheck(t, c[0], "llm", c[1])
			if c[1] == "" {
				r["payload"] = map[string]any{"checks": []any{}}
			}
			f.record(r)
		}
		reasons := []any{}
		for _, a := range f.list() {
			if !eqStr(get(a, "reason"), "") {
				reasons = append(reasons, get(a, "reason"))
			}
		}
		wantHealthJSON(t, reasons, `["credit"]`)
		f.record(healthCall(t, "finished", "llm", "openai", ""))
		wantAlertCount(t, f.list(), 0)
	}
}

// Full diagnostics keep the provider alerts, which belong to no member.
func TestFullDiagnosticsKeepProviderAlertsOfNoMember(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthCall(t, "failed", "llm", "openai", "authentication"))
	r := healthEvent(t, "diagnostics.completed")
	r["payload"] = healthJSON(t, `{"active_members":["alice"],"checks":[]}`)
	f.record(r)
	wantAlert(t, f.list()[0], `{"id":"inference:llm:openai"}`)
}

// A provider refusing a member opens the member's credential alert of it.
func TestAProvidersRefusalOpensTheMembersCredentialAlert(t *testing.T) {
	for _, p := range []string{"branvil", "github", "local", "slack"} {
		f := newHealthFixture(t)
		f.record(healthRefused(t, p))
		a := f.list()
		wantAlertCount(t, a, 1)
		wantAlert(t, a[0], fmt.Sprintf(`{"id":"credential:%s:alice","code":"credential","provider":%q,
			"person_id":"alice"}`, p, p))
	}
}

// Full diagnostics close the alerts of members no longer active.
func TestFullDiagnosticsClosesAlertForRemovedMember(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthRefused(t, "github"))
	wantAlertCount(t, f.list(), 1)
	r := healthEvent(t, "diagnostics.completed")
	r["payload"] = healthJSON(t, `{"active_members":[],"scope_person_id":""}`)
	f.record(r)
	wantAlertCount(t, f.list(), 0)
}

// Full diagnostics naming the providers in use close the member alerts of
// the others; without the list they close none.
func TestFullDiagnosticsClosesTheAlertsOfProvidersNoLongerUsed(t *testing.T) {
	for _, c := range []struct {
		providers any
		want      string
	}{
		{[]any{"github"}, `["credential:github:alice","credential:llm:openai"]`},
		{nil, `["credential:github:alice","credential:llm:openai","credential:slack:alice"]`},
	} {
		f := newHealthFixture(t)
		f.record(healthRefused(t, "github"))
		f.record(healthRefused(t, "slack"))
		f.record(healthCheck(t, "diagnostics.completed", "llm", "error"))
		wantAlertCount(t, f.list(), 3)
		r := healthEvent(t, "diagnostics.completed")
		payload := healthObject(t, `{"active_members":["alice"],"scope_person_id":""}`)
		if c.providers != nil {
			payload["providers"] = c.providers
		}
		r["payload"] = payload
		f.record(r)
		wantHealthJSON(t, alertIDs(f.list()), c.want)
	}
}

// A credential refusal replaces the warning of the command it failed, in
// either order.
func TestCredentialFailureReplacesCommandWarningForSameTrace(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		f := newHealthFixture(t)
		records := []map[string]any{healthEvent(t, "command.failed"), healthRefused(t, "github")}
		if reverse {
			records[0], records[1] = records[1], records[0]
		}
		for _, r := range records {
			f.record(r)
		}
		a := f.list()
		wantAlertCount(t, a, 1)
		wantAlert(t, a[0], `{"id":"credential:github:alice"}`)
	}
}

// A CLI agent's refusal opens no member credential alert.
func TestCliAgentDiagnosticsDoNotCreateMemberCredentialAlerts(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthRefused(t, "cli_agent"))
	wantAlertCount(t, f.list(), 0)
}

// Dismissing hides the current occurrence, also after a restart, and a later
// failure opens it again.
func TestDismissHidesCurrentOccurrenceAndLaterFailureReopens(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	wantAlert(t, f.list()[0], `{"dismissible":true}`)
	f.dismiss(str(f.list()[0], "id"))
	wantAlertCount(t, f.list(), 0)
	wantAlertCount(t, listedAlerts(t, openHealthStore(f.dir), map[string]any{}, nil, ""), 0)
	r := healthEvent(t, "command.failed")
	r["trace_id"] = "trace-2"
	f.record(r)
	wantAlert(t, f.list()[0], `{"code":"command_failed"}`)
}

// A dismissed failure still in a rotated index is not read again.
func TestDismissedFailureIsNotReplayedAfterDiagnosticsRotation(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	wantAlert(t, f.list()[0], `{"dismissible":true}`)
	f.dismiss(str(f.list()[0], "id"))
	old, err := os.ReadFile(f.path())
	if err != nil {
		t.Fatal(err)
	}
	rows := lines(string(old))
	rotated := rows[len(rows)-1] + "\n" + `{"kind":"log","message":"noise"}` + "\n"
	if err := os.WriteFile(f.path(), []byte(rotated), 0o666); err != nil {
		t.Fatal(err)
	}
	wantAlertCount(t, f.list(), 0)
}

// The saved state keeps where the reading stopped, not the records read.
func TestStateTracksACompactIncrementalCursor(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	f.list()
	s := f.state()
	info, err := os.Stat(f.path())
	if err != nil {
		t.Fatal(err)
	}
	if !eqU64(s["version"], 3) || !eqU64(get(s, "cursor", "offset"), uint64(info.Size())) {
		t.Fatalf("got %s for an index of %d bytes", compact(s), info.Size())
	}
	if _, ok := s["processed"]; ok {
		t.Fatal("the state keeps the processed records")
	}
}

// A state of the hashed version is upgraded without reading its records
// again.
func TestHashStateMigratesWithoutReplayingOldEvents(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	original := f.list()
	s := f.state()
	s["version"] = uint64(2)
	s["processed"] = []any{"legacy-record-hash"}
	delete(s, "cursor")
	if err := os.WriteFile(f.statePath(), []byte(compact(s)), 0o666); err != nil {
		t.Fatal(err)
	}
	if got := f.list(); !equal(got, original) {
		t.Fatalf("got %s, want %s", compact(got), compact(original))
	}
	s = f.state()
	if _, ok := s["processed"]; !eqU64(s["version"], 3) || ok {
		t.Fatalf("the state is not upgraded: %s", compact(s))
	}
}

// A saved state that reads as null is a state of another version, as the
// Rust version reads it: the records before it are not replayed.
func TestANullStateIsNotTakenForNoStateAndReplaysNothing(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "command.failed"))
	if err := os.WriteFile(f.statePath(), []byte("null"), 0o666); err != nil {
		t.Fatal(err)
	}
	wantAlertCount(t, f.list(), 0)
	if s := f.state(); !eqU64(s["version"], 3) {
		t.Fatalf("the state is not rewritten: %s", compact(s))
	}
}

// A listener refused for a member opens the member's credential alert of
// the chat.
func TestAListenerRefusedForAMemberOpensItsCredentialAlert(t *testing.T) {
	for _, chat := range []string{"slack", "local"} {
		f := newHealthFixture(t)
		a := f.view(healthListening(t, chat, true), nil, "")
		wantAlertCount(t, a, 1)
		wantAlert(t, a[0], fmt.Sprintf(`{"id":"credential:%s:alice","code":"credential","provider":%q,
			"person_id":"alice","severity":"critical"}`, chat, chat))
	}
}

// A member's missing chat token is its own alert beside a refusal, and a
// dismissal of it lasts only until the token is found.
func TestMissingChatTokensRemainVisibleSeparatelyAndReappearAfterRecovery(t *testing.T) {
	for _, provider := range []string{"slack", "local"} {
		f := newHealthFixture(t)
		runtime := healthListening(t, provider, true)
		events := runtime["events"].(map[string]any)
		events["events_missing_credential_persons"] = []any{"bob", "bob"}
		key := "credential_missing:" + provider + ":bob"
		alerts := f.view(runtime, nil, "")
		wantAlertCount(t, alerts, 2)
		wantAlert(t, findAlert(t, alerts, key), fmt.Sprintf(`{"code":"credential_missing","person_id":"bob",
			"provider":%q,"severity":"warning","actions":["setup"]}`, provider))
		wantAlert(t, findAlert(t, alerts, "credential:"+provider+":alice"), `{"code":"credential","person_id":"alice"}`)
		wantAlertCount(t, f.view(runtime, nil, key), 1)
		wantAlertCount(t, f.view(runtime, nil, ""), 1)
		wantAlertCount(t, f.view(healthListening(t, provider, false), nil, ""), 0)
		wantAlertCount(t, f.view(runtime, nil, ""), 2)
		events["events_auth_failed_persons"] = []any{}
		a := f.view(runtime, nil, "")
		wantAlertCount(t, a, 1)
		if eqStr(get(a[0], "code"), "credential") {
			t.Fatalf("the refusal alert stays: %s", compact(a))
		}
	}
}

// A dismissed listener alert stays hidden while its condition lasts, and
// comes back once it resolved and recurs.
func TestRuntimeAlertDismissalLastsUntilConditionResolves(t *testing.T) {
	f := newHealthFixture(t)
	for _, chat := range []string{"slack", "local"} {
		r := healthListening(t, chat, true)
		a := f.view(r, nil, "")
		wantAlertCount(t, a, 1)
		wantAlertCount(t, f.view(r, nil, str(a[0], "id")), 0)
		wantAlertCount(t, f.view(r, nil, ""), 0)
	}
	wantAlertCount(t, f.view(healthListening(t, "local", false), nil, ""), 0)
	wantAlert(t, f.view(healthListening(t, "local", true), nil, "")[0], `{"id":"credential:local:alice"}`)
	wantAlertCount(t, f.view(healthListening(t, "slack", true), nil, ""), 0)
}

// A stopped worker stays an alert until the scheduler runs again.
func TestWorkerFailurePersistsUntilSchedulerRestarts(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "scheduler.worker.failed"))
	wantAlert(t, f.list()[0], `{"code":"worker_stopped"}`)
	f.record(healthEvent(t, "scheduler.running"))
	wantAlertCount(t, f.list(), 0)
}

// Each environment problem is one alert of the thing to fix, which cannot be
// The alerts of present conditions the caller finds, such as the agent
// environment's problems, are shown as given while given: never dismissed,
// and never saved. (Which alert each problem opens is the screens' API's.)
func TestPresentConditionsAreShownWhileGivenAndNeverDismissed(t *testing.T) {
	f := newHealthFixture(t)
	var conditions []map[string]any
	for _, text := range []string{
		`{"id":"agent-environment:device","code":"agent_environment_unavailable","severity":"warning","reason":"missing"}`,
		`{"id":"agent-environment:rowan:default","code":"agent_environment_slot_blocked","severity":"warning","reason":"path"}`,
	} {
		conditions = append(conditions, healthObject(t, text))
	}
	a := f.view(map[string]any{}, conditions, "")
	wantAlertCount(t, a, 2)
	for _, condition := range conditions {
		found := findAlert(t, a, str(condition, "id"))
		wantAlert(t, found, compact(condition))
		wantAlert(t, found, `{"dismissible":false}`)
		wantAlertCount(t, f.view(map[string]any{}, conditions, str(condition, "id")), 2)
	}
	wantAlertCount(t, f.list(), 0)
	if dismissed := get(f.state(), "dismissed"); len(dismissed.([]any)) != 0 {
		t.Errorf("dismissed %s", compact(dismissed))
	}
}

// The same credential verified again closes its alert, a dismissed one
// included; another member's verification does not.
func TestCredentialAlertClosesWhenTheSameCredentialIsVerifiedAgain(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthRefused(t, "github"))
	wantAlert(t, f.list()[0], `{"code":"credential","provider":"github","person_id":"alice"}`)
	f.dismiss("credential:github:alice")
	r := healthEvent(t, "credential.verified")
	r["payload"] = map[string]any{"provider": "github"}
	f.record(r)
	wantAlertCount(t, f.list(), 0)
	f.record(healthRefused(t, "github"))
	r["person_id"] = "bob"
	f.record(r)
	wantAlert(t, f.list()[0], `{"id":"credential:github:alice"}`)
}

// A command failed for the CLI agent's login leaves only the environment's
// tool alert, not an execution warning.
func TestCliAuthenticationCommandFailureDoesNotLeaveAnExecutionAlert(t *testing.T) {
	f := newHealthFixture(t)
	r := healthEvent(t, "command.failed")
	r["payload"] = map[string]any{"code": "cli_agent_authentication"}
	f.record(r)
	a := f.view(map[string]any{}, []map[string]any{{"id": "agent-environment:tool:codex", "reason": "Log in again"}}, "")
	wantAlertCount(t, a, 1)
	wantAlert(t, a[0], `{"id":"agent-environment:tool:codex"}`)
	wantAlertCount(t, f.list(), 0)
}

// A failed event reception stays an alert while stopped, and closes when it
// runs again.
func TestReceptionFailureAlertSurvivesStopAndClearsOnRestart(t *testing.T) {
	f := newHealthFixture(t)
	f.record(healthEvent(t, "events.failed"))
	wantAlert(t, findAlert(t, f.list(), "runtime:events"), `{"code":"events_failed","severity":"critical"}`)
	f.record(healthEvent(t, "events.stopped"))
	if !hasAlert(f.list(), "runtime:events") {
		t.Fatal("the reception alert closed on stop")
	}
	f.record(healthEvent(t, "events.running"))
	if hasAlert(f.list(), "runtime:events") {
		t.Fatal("the reception alert stays after running again")
	}
}
