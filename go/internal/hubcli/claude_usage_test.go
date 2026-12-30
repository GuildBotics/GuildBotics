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
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/memberruns"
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

func (panelVM) CheckSnapshotImage(context.Context, string) error       { return nil }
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

type panelHost struct{ *branvil.Service }

func (h panelHost) MemberApp() *branvil.App                          { return h.App }
func (h panelHost) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.Handler().ServeHTTP(w, r) }

func (m panelVM) Once(ctx context.Context, b vm.Boot, p vm.Process) (vm.Ended, error) {
	if b.User != "guildbotics-claude" || p.Env["GUILDBOTICS_HOST_URL"] != "" || len(b.Network.HostPorts) != 0 {
		return vm.Ended{}, os.ErrInvalid
	}
	data, err := (panelMachine{panelVM: m}).Capture(ctx, p.Argv, nil, p.Env, 4096)
	return vm.Ended{Reply: data}, err
}

func TestClaudeUsageFromBothRunningMachines(t *testing.T) { checkMachineUsage(t, true) }
func TestClaudeUsageBeforeAnyWork(t *testing.T)           { checkMachineUsage(t, false) }

func checkMachineUsage(t *testing.T, running bool) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pkg, err := filepath.Abs("../../../guildbotics")
	check(err)
	hub := &panelVM{percent: 17, done: make(chan struct{})}
	f := servertest.New(t, servertest.Options{Package: pkg, MemberRuns: true, Guest: environment.MicroVM{Runtime: hub}})
	server := branviltest.Start(t, t.TempDir(), &branvil.MemoryVault{})
	f.API.AttachCodeHost(panelHost{server.Service})
	check(server.Service.App.CISettings().SetMemberRunsEnabled("remote", true))
	choices, err := environment.ReadChoices(f.Data(), pkg)
	check(err)
	request := choices.Offered("claude")
	request.Machines = append(request.Machines, "remote")
	selectReaders := func(readers []string) {
		request.UsageMachines = readers
		response := f.Call(t, "PUT", api.Prefix+"/intelligences/cli-agents/claude/selection", request)
		if response.Status != 200 {
			t.Fatal(response.Status, string(response.Body))
		}
	}
	selectReaders([]string{})
	hub.home = filepath.Join(f.Data(), "msb")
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
	check(os.MkdirAll(filepath.Join(environment.ClaudeSnapshotsDir(hub.home), claude.Name("")), 0700))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.MemberRuns.Request(w, r, memberruns.Machine{Data: f.Data(), Package: pkg}, "remote", branvil.MemberRunnerRoute{Kind: branvil.MemberRunnerPreparation, Enabled: true})
	}))
	defer srv.Close()
	worker := client.NewWorker(client.WorkerOptions{Root: root, VMHome: remote.home, Runtime: remote, Log: slog.New(slog.DiscardHandler)})
	endpoint := runner.NewAPI(srv.URL, "fixture", nil)
	login := func(home, state string) {
		check(os.MkdirAll(home, 0700))
		check(os.WriteFile(filepath.Join(home, "claude-login.json"), fmt.Appendf(nil, `{"contract":"claude-ai","state":%q,"id":"operation","disk":"disk"}`, state), 0600))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started := make(chan struct{}, 2)
	finished := make(chan error, 2)
	for _, machine := range []panelVM{*hub, remote} {
		login(machine.home, "ready")
		if !running {
			continue
		}
		go func() {
			guest := environment.MicroVM{Runtime: machine}
			_, err := guest.Run(ctx, environment.Entry{Started: func() { started <- struct{}{} }, Claude: &environment.Claude{Person: environment.ClaudePerson, Contract: "claude-ai"}, Boot: vm.Boot{CPUs: 1, MemoryMiB: 1024}})
			finished <- err
		}()
	}
	if running {
		for range 2 {
			select {
			case <-started:
			case err := <-finished:
				t.Fatalf("early exit: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	read := func() map[string]any {
		response := f.Call(t, "GET", api.Prefix+"/intelligences/cli-agents/claude/usage", nil)
		result := map[string]any{}
		for _, raw := range response.JSON(t)["machines"].([]any) {
			row := raw.(map[string]any)
			result[row["machine"].(string)] = row["usage"]
		}
		return result
	}
	// The previous poll reported a ready login. The worker's next poll
	// picks up the Hub's request and reports its own reading.
	f.MemberRuns.RemoteClaim("remote", &ci.RunnerReport{MemberRuns: &ci.MemberInventory{Claude: &ci.ClaudeLogin{Contract: "claude-ai", State: "ready", ID: "operation", Disk: "disk"}}}, nil)
	if rows := read(); len(rows) != 0 {
		t.Fatal(rows)
	}
	selectReaders(request.Machines)
	read()
	for {
		inv := worker.Inventory(ctx, endpoint)
		if inv.Claude != nil && inv.Claude.State == "ready" {
			f.MemberRuns.RemoteClaim("remote", &ci.RunnerReport{MemberRuns: &inv}, nil)
		}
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
	if running {
		check(<-finished)
		check(<-finished)
	}
	rows := read()
	for name, want := range map[string]float64{environment.HubMachine: 17, "remote": 61} {
		reading := rows[name].(map[string]any)
		windows := reading["windows"].([]any)
		session, week := windows[0].(map[string]any), windows[1].(map[string]any)
		if session["used_percent"] != want || session["resets_at"] != "" || week["resets_at"] != "2026-12-30T10:00:00Z" || reading["checked_at"] != "2026-12-28T10:00:00Z" {
			t.Fatal(name, reading)
		}
	}
	selectReaders([]string{"remote"})
	if rows := read(); len(rows) != 1 || rows["remote"] == nil {
		t.Fatal(rows)
	}
	selectReaders([]string{environment.HubMachine})
	login(hub.home, "signed_out")
	if read()[environment.HubMachine] != nil {
		t.Fatal("signed out reading")
	}
	check(os.Remove(filepath.Join(hub.home, "claude-login.json")))
	if read()[environment.HubMachine] != nil {
		t.Fatal("deleted reading")
	}
}
