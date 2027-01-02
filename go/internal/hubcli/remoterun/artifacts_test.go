package remoterun

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
	"guildbotics/go/internal/workspace"
)

// codeHost is the code host the Hub embeds.
type codeHost struct{ *branvil.Service }

func (h codeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Service.Handler().ServeHTTP(w, r)
}
func (h codeHost) MemberApp() *branvil.App { return h.App }

// A run's artifacts over what the Hub takes are left out, and the run says
// so: it ends as it replied, its session returns for the next run, and the
// artifacts within the limits are saved.
func TestOnlyArtifactsOverTheLimitAreLeftOutOfARunnersResult(t *testing.T) {
	const person, name = "mira", "runner-fixture"
	pkg := packageDir(t)
	f := servertest.New(t, servertest.Options{Package: pkg, MemberRuns: true,
		Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			t.Error("the Hub ran the command itself")
			return wire.CommandReplyJson{}, nil
		})})
	shared, identity := filepath.Join(f.Workspace(), ".guildbotics", "config"), filepath.Join(f.Root, "identity")
	write(t, filepath.Join(shared, "team", "project.yml"), "language: en\n")
	write(t, filepath.Join(shared, "team", "members", person, "member.yml"), "is_active: yes\n")
	write(t, filepath.Join(shared, "commands", "report.md"), "---\nbrain: agent\n---\nReport.\n")
	write(t, filepath.Join(identity, ".guildbotics", "config", "team", "members", person, "identity.yml"),
		"person_id: "+person+"\nname: Mira\nperson_type: agent\n")
	if _, err := workspace.EnsureWorkspaceIdentity(identity, f.Workspace(), time.Now()); err != nil {
		t.Fatal(err)
	}
	choicetest.Choose(t, f.Data(), pkg, "codex", name)
	host := branviltest.StartHosted(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{}, memberruns.BranvilHost{Host: branviltest.Host{}, Hub: f.MemberRuns,
		Machine: memberruns.Machine{Data: f.Data(), Package: pkg, IdentityRoot: identity}})
	f.API.AttachCodeHost(codeHost{host.Service})
	token := host.Member(branviltest.OwnerToken, name, "runner")
	for machine, enabled := range map[string]bool{memberruns.HubRunner: false, name: true} {
		if err := host.Service.App.CISettings().SetMemberRunsEnabled(machine, enabled); err != nil {
			t.Fatal(err)
		}
	}

	root := t.TempDir()
	home := filepath.Join(root, "msb-home")
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(home), snapshot(t, "")), 0o755); err != nil {
		t.Fatal(err)
	}
	var size int64
	var session string
	worker := client.NewWorker(client.WorkerOptions{Root: filepath.Join(root, "member-runs"), VMHome: home, Log: discard(),
		Guest: envtest.Guest(func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
			for _, m := range e.Boot.Mounts {
				switch m.Guest {
				case e.Process.Cwd:
					report := filepath.Join(m.Host, "report.bin")
					write(t, report, "report")
					// A sparse file: none of its size is written.
					if err := os.Truncate(report, size); err != nil {
						return wire.CommandReplyJson{}, err
					}
				case environment.GuestHome + "/.codex/sessions":
					write(t, filepath.Join(m.Host, session), "conversation")
				}
			}
			return wire.CommandReplyJson{TextOutput: "ok"}, nil
		})})
	claim := func() ci.MemberClaim {
		t.Helper()
		report := ci.RunnerReport{Version: base.BuildVersion(), MaxJobs: 1, Architecture: ci.Architecture(),
			Executor: "fixture", ExecutorState: ci.ExecutorReady, Images: []ci.Image{}, Accept: true,
			Machine: &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 16384, AvailableMemoryMiB: 16384},
			MemberRuns: &ci.MemberInventory{Snapshots: []string{snapshot(t, "")}, Checkouts: []string{},
				Preparation: &ci.PreparationState{State: ci.PreparationReady}}}
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			status, answer := host.Call("POST", "/runner/claim", token, report)
			data, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			var work ci.ClaimedWork
			if status == http.StatusOK && json.Unmarshal(data, &work) == nil && work.Claim != nil {
				return *work.Claim
			}
		}
		t.Fatal("the runner was given no run")
		return ci.MemberClaim{}
	}
	for _, over := range []bool{false, true} {
		size, session = 6, fmt.Sprintf("rollout-over-%t.jsonl", over)
		if over {
			size = 256<<20 + 1
		}
		answered := make(chan servertest.Response, 1)
		go func() {
			answered <- f.Call(t, "POST", api.Prefix+"/commands/run", map[string]any{"command": "report", "person": person})
		}()
		run := claim()
		if err := worker.Run(t.Context(), runner.NewAPI(host.URL, token, nil), run); err != nil {
			t.Fatalf("over=%t: %v", over, err)
		}
		if response := <-answered; response.Status != http.StatusOK {
			t.Fatalf("over=%t: %d %s", over, response.Status, response.Body)
		}
		if data, err := os.ReadFile(filepath.Join(f.Data(), "agent_environment", "codex", ".codex", "sessions", session)); err != nil || string(data) != "conversation" {
			t.Errorf("over=%t: session %q %v", over, data, err)
		}
		record, err := observability.OpenRunStore(f.Workspace()).Read(run.ID)
		if err != nil || record == nil || record.Status != observability.Succeeded {
			t.Fatalf("over=%t: run %+v %v", over, record, err)
		}
		listed := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+run.ID+"/files", nil).JSON(t)
		trace := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+run.ID, nil).JSON(t)["records"].([]any)
		notice := slices.IndexFunc(trace, func(r any) bool { return r.(map[string]any)["type"] == "command.artifacts_unsaved" })
		if !over {
			if listed["pending"] != false || !reflect.DeepEqual(listed["files"], []any{"report.bin"}) || notice >= 0 || len(record.ProviderEvidence) != 0 {
				t.Errorf("within the limits: %v %v %v", listed, trace, record.ProviderEvidence)
			}
			continue
		}
		if listed["pending"] != false || len(listed["files"].([]any)) != 0 || notice < 0 || len(record.ProviderEvidence) != 1 {
			t.Fatalf("over the limits: %v %v %v", listed, trace, record.ProviderEvidence)
		}
		shown := trace[notice].(map[string]any)["presentation"].(map[string]any)
		if message := fmt.Sprint(shown["message"]); shown["tone"] != "warning" || !strings.Contains(message, "257 MiB") || !strings.Contains(message, "256 MiB") {
			t.Errorf("shown %v", shown)
		}
		if evidence := record.ProviderEvidence[0].(map[string]any); evidence["type"] != "artifacts_unsaved" {
			t.Errorf("recorded %v", evidence)
		}
	}
}
