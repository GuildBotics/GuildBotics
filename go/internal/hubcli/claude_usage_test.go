package hubcli

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// Only the hypervisor boundary is simulated. Capture supplies the guest
// reply covered by test_claude_panel_stays_in_the_running_vm.
type panelVM struct {
	*vm.Runtime
	home    string
	percent int
	done    chan struct{}
}

func (m panelVM) Home() string                                         { return m.home }
func (m panelVM) VolumeKeys(context.Context, string) ([]string, error) { return nil, nil }
func (m panelVM) Boot(context.Context, vm.Boot) (environment.RunningVM, error) {
	return panelMachine{panelVM: m}, nil
}

type panelMachine struct {
	*vm.Machine
	panelVM
}

func (m panelMachine) Close() {}
func (m panelMachine) Capture(_ context.Context, argv []string, _ []byte, _ map[string]string, _ int) ([]byte, error) {
	if !slices.Contains(argv, "guildbotics.guest.claude_usage") {
		return nil, nil
	}
	return fmt.Appendf(nil, `{"checked_at":"2026-12-28T10:00:00Z","windows":[{"window":"session","used_percent":%d},{"window":"week","used_percent":23,"resets_at":"2026-12-30T10:00:00Z"}]}`, m.percent), nil
}
func (m panelMachine) Exec(ctx context.Context, _ vm.Process, _ vm.Stop) (vm.Ended, error) {
	select {
	case <-ctx.Done():
		return vm.Ended{}, ctx.Err()
	case <-m.done:
	}
	data, err := json.Marshal(wire.CommandReplyJson{TextOutput: "done"})
	return vm.Ended{Reply: append(data, '\n')}, err
}

func TestClaudeUsageFromBothRunningMachines(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pkg, err := filepath.Abs("../../../guildbotics")
	check(err)
	f := servertest.New(t, servertest.Options{Package: pkg, MemberRuns: true})
	choicetest.Choose(t, f.Data(), pkg, "claude", "remote")
	hub := panelVM{home: filepath.Join(f.Data(), "msb"), percent: 17, done: make(chan struct{})}
	remote := panelVM{home: t.TempDir(), percent: 61, done: make(chan struct{})}
	root := t.TempDir()
	templates := filepath.Join(root, "package", base.BuildVersion(), "templates")
	check(os.CopyFS(templates, os.DirFS(filepath.Join(pkg, "templates"))))
	normal, err := environment.LoadRecipe(templates, nil)
	check(err)
	claude, err := environment.ClaudeRecipe(templates)
	check(err)
	check(os.MkdirAll(filepath.Join(environment.SnapshotsDir(remote.home), normal.Name("")), 0700))
	check(os.MkdirAll(filepath.Join(environment.ClaudeSnapshotsDir(remote.home), claude.Name("")), 0700))
	prep, err := json.Marshal(ci.MemberPreparation{Version: base.BuildVersion(), Enabled: true, Snapshot: new(normal.Name("")), Claude: &ci.ClaudeChoice{Contract: "claude-ai", Chosen: true, Here: true}})
	check(err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(prep) }))
	defer srv.Close()
	worker := client.NewWorker(client.WorkerOptions{Root: root, VMHome: remote.home, Runtime: remote, Log: slog.New(slog.DiscardHandler)})
	endpoint := runner.NewAPI(srv.URL, "fixture", nil)
	login := func(home, state string) {
		check(os.MkdirAll(home, 0700))
		check(os.WriteFile(filepath.Join(home, "claude-login.json"), fmt.Appendf(nil, `{"contract":"claude-ai","state":%q,"id":"operation","disk":"disk"}`, state), 0600))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	finished := make(chan error, 2)
	for _, machine := range []panelVM{hub, remote} {
		login(machine.home, "ready")
		go func() {
			guest := environment.MicroVM{Runtime: machine}
			_, err := guest.Run(ctx, environment.Entry{Claude: &environment.Claude{Person: environment.ClaudePerson, Contract: "claude-ai"}, Boot: vm.Boot{CPUs: 1, MemoryMiB: 1024}})
			finished <- err
		}()
	}
	read := func() map[string]any {
		inv := worker.Inventory(ctx, endpoint)
		f.MemberRuns.RemoteClaim("remote", &ci.RunnerReport{MemberRuns: &inv}, nil)
		response := f.Call(t, "GET", api.Prefix+"/intelligences/cli-agents/claude/usage", nil)
		result := map[string]any{}
		for _, raw := range response.JSON(t)["machines"].([]any) {
			row := raw.(map[string]any)
			result[row["machine"].(string)] = row["usage"]
		}
		return result
	}
	for {
		rows := read()
		if rows[environment.HubMachine] != nil && rows["remote"] != nil {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("early exit: %v", err)
		case <-ctx.Done():
			t.Fatalf("missing readings: %v, inventory %+v", rows, worker.Inventory(ctx, endpoint).Claude)
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(hub.done)
	close(remote.done)
	check(<-finished)
	check(<-finished)
	rows := read()
	for name, want := range map[string]float64{environment.HubMachine: 17, "remote": 61} {
		reading := rows[name].(map[string]any)
		windows := reading["windows"].([]any)
		session, week := windows[0].(map[string]any), windows[1].(map[string]any)
		if session["used_percent"] != want || session["resets_at"] != "" || week["resets_at"] != "2026-12-30T10:00:00Z" || reading["checked_at"] != "2026-12-28T10:00:00Z" {
			t.Fatal(name, reading)
		}
	}
	login(hub.home, "signed_out")
	if read()[environment.HubMachine] != nil {
		t.Fatal("signed out reading")
	}
	check(os.Remove(filepath.Join(hub.home, "claude-login.json")))
	if read()[environment.HubMachine] != nil {
		t.Fatal("deleted reading")
	}
}
