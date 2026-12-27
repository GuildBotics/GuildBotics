package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/vm"
)

// usageProbes seeds a login for each named tool and installs a private
// microVM whose usage probes announce their tool on started and wait for the
// test's answer on answers[tool]: a reply for that account, or "" for a
// probe that exits non-zero.
func usageProbes(t *testing.T, f setupFixture, names ...string) (started chan string, answers map[string]chan string) {
	t.Helper()
	started, answers = make(chan string, len(names)+1), map[string]chan string{}
	var service *toollogin.Service
	for _, name := range names {
		service, _ = seedDiagnosticTool(t, f, name)
		answers[name] = make(chan string, 1)
	}
	service.Prepare = func(context.Context, string, string) (vm.Boot, toollogin.Private, error) {
		return vm.Boot{}, func(ctx context.Context, _ vm.Boot, p vm.Process, files map[string][]byte, _ []string, _ vm.Dialogue) (vm.PrivateSession, error) {
			name := p.Argv[len(p.Argv)-1]
			started <- name
			select {
			case account := <-answers[name]:
				if account == "" {
					return vm.PrivateSession{Files: files, Ended: vm.Ended{Code: 1}}, nil
				}
				reply := `{"account":"` + account + `","windows":[{"name":"primary","used_percent":12}]}`
				return vm.PrivateSession{Files: files, Ended: vm.Ended{Reply: []byte(reply)}}, nil
			case <-ctx.Done():
				return vm.PrivateSession{}, ctx.Err()
			}
		}, nil
	}
	f.API.SetDiagnosticToolService(service)
	t.Cleanup(func() { f.API.Work.Cancel(); f.API.Work.Close(); f.API.Work.Wait() })
	return started, answers
}

func readUsage(t *testing.T, f setupFixture, name, query string) map[string]any {
	t.Helper()
	return f.result(t, "GET", "/intelligences/cli-agents/"+name+"/usage"+query, nil, 200)
}

// readUsageLater reads in the background; the answer arrives on the channel.
func readUsageLater(t *testing.T, f setupFixture, name, query string) <-chan map[string]any {
	done := make(chan map[string]any, 1)
	go func() { done <- readUsage(t, f, name, query) }()
	return done
}

func usageAccount(t *testing.T, reading map[string]any) any {
	t.Helper()
	if reading["usage"] == nil {
		return nil
	}
	return diagnosticFields(t, reading["usage"])["account"]
}

func noProbeStarted(t *testing.T, started chan string) {
	t.Helper()
	synctest.Wait()
	select {
	case name := <-started:
		t.Fatalf("an extra usage probe started for %s", name)
	default:
	}
}

func TestUsageRouteRefusesUnknownToolsAndAnswersNothingWithoutALogin(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{})
	if response := f.Do(t, f.Request(t, "GET", api.Prefix+"/intelligences/cli-agents/claude/usage?refresh=true", nil)); response.Status != http.StatusUnauthorized {
		t.Fatalf("no credential: %d", response.Status)
	}
	if response := f.Call(t, "GET", api.Prefix+"/intelligences/cli-agents/unknown/usage?refresh=true", nil); response.Status != http.StatusUnprocessableEntity ||
		response.JSON(t)["code"] != "validation_error" {
		t.Fatalf("unknown tool: %d %s", response.Status, response.Body)
	}
	want := map[string]any{"agent": "claude", "usage": nil, "check": nil, "refreshing": false}
	if got := readUsage(t, f, "claude", "?refresh=true"); !reflect.DeepEqual(got, want) {
		t.Fatalf("no login: %v", got)
	}
}

func TestConcurrentUsageRefreshesShareOneProbeAndCachedReadersDoNotWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
		started, answers := usageProbes(t, f, "claude")
		answers["claude"] <- "old"
		if got := readUsage(t, f, "claude", "?refresh=true"); usageAccount(t, got) != "old" {
			t.Fatal(got)
		}
		<-started
		first, second := readUsageLater(t, f, "claude", "?refresh=true"), readUsageLater(t, f, "claude", "?refresh=true")
		synctest.Wait()
		<-started
		noProbeStarted(t, started)
		// A deadlock here means the cached reader waited behind the refresh.
		if cached := readUsage(t, f, "claude", ""); usageAccount(t, cached) != "old" || cached["refreshing"] != true {
			t.Fatal(cached)
		}
		answers["claude"] <- "new"
		one, other := <-first, <-second
		if !reflect.DeepEqual(one, other) || usageAccount(t, one) != "new" || one["refreshing"] != false ||
			diagnosticFields(t, one["check"])["status"] != "succeeded" {
			t.Fatal(one, other)
		}
		if cached := readUsage(t, f, "claude", ""); !reflect.DeepEqual(cached, one) {
			t.Fatal(cached)
		}
		noProbeStarted(t, started)
	})
}

func TestLostCredentialsForgetOneToolsUsageAndRetireItsRunningProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
		started, answers := usageProbes(t, f, "claude", "codex")
		answers["claude"] <- "old"
		readUsage(t, f, "claude", "?refresh=true")
		<-started
		running := readUsageLater(t, f, "claude", "?refresh=true")
		synctest.Wait()
		<-started
		// The slow probe of one tool holds no other tool.
		answers["codex"] <- "other"
		if got := readUsage(t, f, "codex", "?refresh=true"); usageAccount(t, got) != "other" {
			t.Fatal(got)
		}
		<-started
		if err := os.Remove(filepath.Join(f.Data(), "agent_environment", "claude", "login.sealed")); err != nil {
			t.Fatal(err)
		}
		missing := map[string]any{"agent": "claude", "usage": nil, "check": nil, "refreshing": false}
		if got := readUsage(t, f, "claude", ""); !reflect.DeepEqual(got, missing) {
			t.Fatal(got)
		}
		// A new login while the old probe runs neither shows the old reading
		// nor starts a second probe.
		seedDiagnosticTool(t, f, "claude")
		// A deadlock here means the read waited for the retired probe.
		if got := readUsage(t, f, "claude", ""); got["usage"] != nil || got["check"] != nil || got["refreshing"] != true {
			t.Fatal(got)
		}
		noProbeStarted(t, started)
		tools := f.result(t, "GET", "/intelligences/agent-environment", nil, 200)["tools"]
		if claude := diagnosticRow(t, tools, "name", "claude"); claude["usage_check"] != nil {
			t.Fatal(claude)
		}
		if codex := diagnosticRow(t, tools, "name", "codex"); diagnosticFields(t, codex["usage_check"])["status"] != "succeeded" {
			t.Fatal(codex)
		}
		answers["claude"] <- "retired"
		if got := <-running; !reflect.DeepEqual(got, missing) {
			t.Fatal(got)
		}
		// A plain read that starts the new login's probe waits for its reading.
		answers["claude"] <- "current"
		if got := readUsage(t, f, "claude", ""); usageAccount(t, got) != "current" {
			t.Fatal(got)
		}
	})
}

func TestUsageProbesShareTwoSlotsAndReleaseThemOnCompletion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
		started, answers := usageProbes(t, f, "codex", "claude", "grok")
		readings := map[string]<-chan map[string]any{}
		for name := range answers {
			readings[name] = readUsageLater(t, f, name, "?refresh=true")
		}
		synctest.Wait()
		running := []string{<-started, <-started}
		noProbeStarted(t, started)
		for _, name := range running {
			answers[name] <- name
		}
		synctest.Wait()
		last := <-started
		answers[last] <- last
		for name, reading := range readings {
			if got := <-reading; usageAccount(t, got) != name {
				t.Fatal(got)
			}
		}
	})
}

func TestUsageFailureKeepsTheLastReadingAndRetriesAfterThirtySecondsOrFiveMinutes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
		f.API.StartSystemSession()
		t.Cleanup(f.API.FinishSystemSession)
		trace, _ := f.API.DiagnosticRecords().SystemTraceID()
		started, answers := usageProbes(t, f, "claude")
		check := func(reading map[string]any) map[string]any { return diagnosticFields(t, reading["check"]) }
		answers["claude"] <- ""
		failed := readUsage(t, f, "claude", "")
		<-started
		refused := base.T("en", "intelligences.agent_environment.tool.login_refused_browser", "tool", "Claude Code")
		if failed["usage"] != nil || check(failed)["status"] != "failed" || check(failed)["message"] != refused || check(failed)["trace_id"] != trace {
			t.Fatal(failed)
		}
		time.Sleep(29 * time.Second)
		readUsage(t, f, "claude", "")
		noProbeStarted(t, started)
		time.Sleep(2 * time.Second)
		answers["claude"] <- "first"
		succeeded := readUsage(t, f, "claude", "")
		<-started
		if usageAccount(t, succeeded) != "first" || check(succeeded)["status"] != "succeeded" {
			t.Fatal(succeeded)
		}
		time.Sleep(31 * time.Second)
		readUsage(t, f, "claude", "")
		noProbeStarted(t, started)
		time.Sleep(270 * time.Second)
		answers["claude"] <- ""
		if cached := readUsage(t, f, "claude", ""); usageAccount(t, cached) != "first" || cached["refreshing"] != true {
			t.Fatal(cached)
		}
		<-started
		synctest.Wait()
		latest := readUsage(t, f, "claude", "")
		if usageAccount(t, latest) != "first" || check(latest)["status"] != "failed" || check(latest)["checked_at"] == check(succeeded)["checked_at"] {
			t.Fatal(latest)
		}
	})
}

// lockedKeychain answers as a locked keychain does.
type lockedKeychain struct{}

func (lockedKeychain) Read() (string, bool, error) { return "", false, keychain.ErrLocked }
func (lockedKeychain) Create(string) error         { return keychain.ErrLocked }

func TestToolCardsGuideEachCredentialStateToTheBrowserLoginInTheReadersLanguage(t *testing.T) {
	t.Parallel()
	f := newSetupFixture(t, servertest.Options{Package: toolPackage(t)})
	sealed := filepath.Join(f.Data(), "agent_environment", "claude", "login.sealed")
	for _, c := range []struct {
		key   string
		state func(*toollogin.Service, toollogin.Tool) error
	}{
		{"", func(*toollogin.Service, toollogin.Tool) error { return nil }},
		{"authentication_failed_browser", func(s *toollogin.Service, tool toollogin.Tool) error { return s.Outcome(tool, true) }},
		{"credentials_corrupt_browser", func(*toollogin.Service, toollogin.Tool) error {
			return os.WriteFile(sealed, []byte("not a sealed login"), 0o600)
		}},
		{"credentials_unavailable_browser", func(*toollogin.Service, toollogin.Tool) error { f.Keys.Set(servertest.Locked); return nil }},
		{"credentials_locked", func(*toollogin.Service, toollogin.Tool) error {
			f.API.SetDiagnosticToolService(&toollogin.Service{Data: f.Data(), Package: f.pkg, Keychain: lockedKeychain{}})
			return nil
		}},
		{"credentials_missing_browser", func(*toollogin.Service, toollogin.Tool) error { return os.Remove(sealed) }},
	} {
		f.Keys.Set(servertest.Fixed)
		service, tool := seedDiagnosticTool(t, f, "claude")
		f.API.SetDiagnosticToolService(service)
		if err := service.Outcome(tool, false); err != nil {
			t.Fatal(err)
		}
		if err := c.state(service, tool); err != nil {
			t.Fatal(err)
		}
		for _, lang := range []string{"en", "ja"} {
			env := f.request(t, "GET", "/intelligences/agent-environment", nil, 200, "X-GuildBotics-Language", lang).JSON(t)
			card := diagnosticRow(t, env["tools"], "name", "claude")
			want := ""
			if c.key != "" {
				want = base.T(lang, "intelligences.agent_environment.tool."+c.key, "tool", "Claude Code")
			}
			saved := c.key == "" || c.key == "authentication_failed_browser"
			if card["problem"] != want || card["label"] != "Claude Code" || card["credentials_saved"] != saved {
				t.Errorf("%s %s: %v", c.key, lang, card)
			}
		}
	}
}
