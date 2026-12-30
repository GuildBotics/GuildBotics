package remoterun

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/executor/executortest"
	"guildbotics/go/internal/server"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// image is the custom image a workspace declares.
const image = "example/member-image:dev"

var digest = "sha256:" + strings.Repeat("d", 64)

// otherCPU is a CPU this machine is not.
func otherCPU() string {
	if ci.Architecture() == "arm64" {
		return "amd64"
	}
	return "arm64"
}

// held is the declared image, held under image as built for cpu.
func held(cpu string) []executor.ImageInfo {
	return []executor.ImageInfo{{Reference: image, Architecture: cpu, Digest: "sha256:" + strings.Repeat("e", 64),
		ConfigDigest: digest}}
}

// packageDir is the Python package the Hub's member runs boot.
func packageDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../../../guildbotics")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// snapshot is the member snapshot built from the image of digest, or the
// default one for "", with the one tool chosen for the runner and more.
func snapshot(t *testing.T, digest string, more ...string) string {
	t.Helper()
	recipe, err := environment.LoadRecipe(filepath.Join(packageDir(t), "templates"), append([]string{"codex"}, more...))
	if err != nil {
		t.Fatal(err)
	}
	return recipe.Name(digest)
}

// holdClaude is the file of the runtime home that holds the builds of Claude
// Code's environment.
const holdClaude = "hold-claude"

// standInRuntime stands in for a runner's microVM runtime: it
// builds a snapshot by making its directory unless it installs a tool
// of failing on a custom image, and removes one by deleting it.
// The disks it holds are those of its runtime home a test plants.
type standInRuntime struct {
	home    string
	failing []string
}

func (standInRuntime) CheckSnapshotImage(context.Context, string) error { return nil }
func (s standInRuntime) Home() string                                   { return s.home }
func (s standInRuntime) VolumeKeys(_ context.Context, prefix string) ([]string, error) {
	held, err := filepath.Glob(filepath.Join(s.home, "volumes", prefix+"*"))
	return held, err
}
func (standInRuntime) RemoveVolume(context.Context, string) error { return nil }
func (s standInRuntime) BuildSnapshot(ctx context.Context, b vm.Build) (string, error) {
	for _, step := range b.Steps {
		b.Output("[" + step.Label + "]")
		if b.Digest != "" && slices.Contains(s.failing, step.Label) {
			return "", &vm.Failure{Key: "intelligences.agent_environment.runtime.build_step_failed", Params: []string{"step", step.Label, "code", "1"}, Step: step.Label}
		}
	}
	for strings.HasPrefix(b.Dir, filepath.Join(s.home, "claude")) && ctx.Err() == nil {
		if _, err := os.Stat(filepath.Join(s.home, holdClaude)); err != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	path := filepath.Join(b.Dir, b.Name(b.Digest))
	return path, os.Mkdir(path, 0o755)
}
func (standInRuntime) RemoveSnapshot(_ context.Context, path string) error { return os.RemoveAll(path) }

// machine is an enrolled runner machine serving the Hub, with its microVM
// and image cache stand-ins.
type machine struct {
	t      *testing.T
	runner string
	base   string
	owner  string
	api    *runner.API
	worker *client.Worker
}

// startMachine starts a runner that takes member runs when enabled, whose
// image cache holds images and whose files plant lays out beforehand, while
// a workspace of the Hub declares image with digests by CPU (none when
// nil). The tools of failing are chosen for the runner too, which cannot
// install them on a custom image. It stops at the end of the test.
func startMachine(t *testing.T, enabled bool, digests map[string]string, images []executor.ImageInfo, plant func(runner string), failing ...string) *machine {
	t.Helper()
	root := t.TempDir()
	data := filepath.Join(root, "hub")
	credentials, err := auth.Open(data, 8765, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	codeHostData := filepath.Join(root, "branvil")
	limits := "[ci.runner_limits.runner-fixture]\nmember_runs_enabled = " + map[bool]string{true: "true", false: "false"}[enabled] + "\n"
	write(t, branvil.Layout(codeHostData).ConfigFile(), limits)
	if digests != nil {
		// A workspace without a team, so that only its declaration is read.
		declared := filepath.Join(root, "declared")
		declaration, err := json.Marshal(map[string]any{"image": map[string]any{"reference": image, "digests": digests}})
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(declared, ".guildbotics", "config", config.AgentEnvironmentPath), string(declaration))
		registry, err := json.Marshal([]string{declared})
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(data, "workspaces.json"), string(registry))
	}
	choicetest.Choose(t, data, packageDir(t), "codex", "runner-fixture")
	for _, tool := range failing {
		choicetest.Download(t, data, packageDir(t), tool, "runner-fixture")
	}
	hub, err := memberruns.Open(filepath.Join(data, memberruns.PlacementsFile), discard())
	if err != nil {
		t.Fatal(err)
	}
	var token string
	codeHost := server.Branvil(codeHostData, branviltest.GitPath(t), &branvil.MemoryVault{}, nil, func(app *branvil.App) error {
		var err error
		token, err = app.MachineRunner("fixture", "", "runner-fixture")
		return err
	})
	embedded, err := codeHost.Prepare(t.Context(), credentials, data, &server.MemberRuns{Hub: hub, Machine: memberruns.Machine{
		Data: data, Package: packageDir(t), IdentityRoot: filepath.Join(root, "identity")}}, func() (map[string]string, error) { return map[string]string{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := &httptest.Server{Listener: listener, Config: &http.Server{Handler: embedded}}
	served.Start()
	owner, err := os.ReadFile(credentials.OwnerTokenPath())
	if err != nil {
		t.Fatal(err)
	}
	m := &machine{t: t, runner: filepath.Join(root, "runner"), base: served.URL, owner: strings.TrimSpace(string(owner))}
	m.api = runner.NewAPI(served.URL, token, nil)
	vmHome := filepath.Join(m.runner, "msb-home")
	if err := os.MkdirAll(environment.SnapshotsDir(vmHome), 0o755); err != nil {
		t.Fatal(err)
	}
	plant(m.runner)
	worker := client.NewWorker(client.WorkerOptions{Root: filepath.Join(m.runner, "member-runs"), VMHome: vmHome,
		Runtime: standInRuntime{vmHome, failing}, Images: executortest.Double{Images: images}, Log: discard(),
		Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			t.Error("the runner runs no member")
			return wire.CommandReplyJson{}, errors.New("no member")
		})})
	m.worker = worker
	serving := runner.NewRunner(m.api, filepath.Join(m.runner, "work"), "")
	serving.IdleWait, serving.MemberRuns, serving.Log = 50*time.Millisecond, worker, discard()
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = serving.Serve(ctx, executortest.NewFake())
	}()
	t.Cleanup(func() {
		stop()
		<-stopped
		served.CloseClientConnections()
		embedded.CloseEvents()
		served.Close()
		embedded.Close()
	})
	return m
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// call is the owner's request to path of the code host's API, answered with
// status.
func (m *machine) call(method, path string, body any, status int) []byte {
	m.t.Helper()
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			m.t.Fatal(err)
		}
		payload = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, m.base+branvil.APIPrefix+path, payload)
	if err != nil {
		m.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+m.owner)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		m.t.Fatal(err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != status {
		m.t.Fatalf("%s %s: %d %s", method, path, response.StatusCode, answer)
	}
	return answer
}

// row is the runner's row of the Hub's runner view, once shown holds of it.
func (m *machine) row(shown func(row map[string]jsontext.Value) bool) map[string]jsontext.Value {
	m.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var view struct {
			Runner struct {
				Runners []map[string]jsontext.Value `json:"runners"`
			} `json:"runner"`
		}
		if err := json.Unmarshal(m.call(http.MethodGet, "/admin/diagnostics", nil, http.StatusOK), &view); err != nil {
			m.t.Fatal(err)
		}
		for _, row := range view.Runner.Runners {
			if string(row["name"]) == `"runner-fixture"` && shown(row) {
				return row
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.t.Fatal("the runner's row never showed")
	return nil
}

// snapshotsOf is the runner's member snapshot directory.
func snapshotsOf(runner string) string {
	return environment.SnapshotsDir(filepath.Join(runner, "msb-home"))
}

// compact is value without insignificant spaces.
func compact(t *testing.T, value jsontext.Value) string {
	t.Helper()
	if value == nil {
		return "null"
	}
	compacted := value.Clone()
	if err := compacted.Compact(); err != nil {
		t.Fatal(err)
	}
	return string(compacted)
}

// prepared starts an enrolled runner that takes member runs, as
// startMachine does, and returns the member VM preparation the Hub's runner
// view shows once it ends, and the snapshots the runner then holds.
func prepared(t *testing.T, digests map[string]string, images []executor.ImageInfo, plant func(runner string)) (string, []string) {
	t.Helper()
	m := startMachine(t, true, digests, images, plant)
	row := m.row(func(row map[string]jsontext.Value) bool {
		var preparation *ci.PreparationState
		return json.Unmarshal(row["member_run_preparation"], &preparation) == nil && preparation != nil &&
			preparation.State != ci.PreparationPreparing
	})
	if string(row["member_runs_enabled"]) != "true" {
		t.Fatalf("the row %v", row)
	}
	entries, err := os.ReadDir(snapshotsOf(m.runner))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return compact(t, row["member_run_preparation"]), names
}

func sorted(names ...string) []string {
	slices.Sort(names)
	return names
}

func expect(t *testing.T, preparation string, snapshots []string, wantPreparation string, wantSnapshots []string) {
	t.Helper()
	if preparation != wantPreparation {
		t.Errorf("the preparation %s, not %s", preparation, wantPreparation)
	}
	if !slices.Equal(snapshots, wantSnapshots) {
		t.Errorf("the snapshots %v, not %v", snapshots, wantSnapshots)
	}
}

// A member snapshot that cannot be built shows the runner failed at the
// snapshot, and leaves it without one.
func TestAMemberSnapshotThatFailsToBuildShowsTheRunnerFailedAtTheSnapshot(t *testing.T) {
	t.Parallel()
	// A file in the snapshot's place keeps the microVM stand-in from making it.
	preparation, snapshots := prepared(t, nil, nil, func(runner string) {
		write(t, filepath.Join(snapshotsOf(runner), snapshot(t, "")), "")
	})
	expect(t, preparation, snapshots, `{"state":"failed","reason":"snapshot"}`, nil)
}

// A tool that cannot be installed on a custom image shows the runner failed at
// the snapshot, which keeps and offers the Hub that image with the other tools,
// and the default one with all.
func TestAToolTheRunnerCannotInstallLeavesItTheOthers(t *testing.T) {
	t.Parallel()
	m := startMachine(t, true, map[string]string{ci.Architecture(): digest}, held(ci.Architecture()), func(string) {}, "grok")
	m.row(func(row map[string]jsontext.Value) bool {
		return row["member_run_preparation"] != nil && compact(t, row["member_run_preparation"]) == `{"state":"failed","reason":"snapshot"}`
	})
	offered, want := m.worker.Inventory(t.Context(), m.api).Snapshots, sorted(snapshot(t, "", "grok"), snapshot(t, digest))
	if !slices.Equal(offered, want) {
		t.Errorf("offered %v, not %v", offered, want)
	}
	for _, name := range want {
		if _, err := os.Stat(filepath.Join(snapshotsOf(m.runner), name)); err != nil {
			t.Error(err)
		}
	}
}

// A custom image the Hub declares for the runner's CPU, which the runner
// holds, becomes a member snapshot beside the default one.
func TestADeclaredCustomImageTheRunnerHoldsBecomesItsSnapshot(t *testing.T) {
	t.Parallel()
	preparation, snapshots := prepared(t, map[string]string{ci.Architecture(): digest}, held(ci.Architecture()), func(string) {})
	expect(t, preparation, snapshots, `{"state":"ready"}`, sorted(snapshot(t, ""), snapshot(t, digest)))
}

// A declared custom image the runner does not hold shows it missing; the
// default snapshot is still built.
func TestADeclaredCustomImageTheRunnerLacksShowsItMissing(t *testing.T) {
	t.Parallel()
	preparation, snapshots := prepared(t, map[string]string{ci.Architecture(): digest}, nil, func(string) {})
	expect(t, preparation, snapshots, `{"state":"failed","reason":"image_missing"}`, []string{snapshot(t, "")})
}

// The declared image held as built for another CPU shows it mismatched, and
// no snapshot is built from it.
func TestACustomImageHeldForAnotherCPUShowsItMismatched(t *testing.T) {
	t.Parallel()
	preparation, snapshots := prepared(t, map[string]string{ci.Architecture(): digest}, held(otherCPU()), func(string) {})
	expect(t, preparation, snapshots, `{"state":"failed","reason":"image_mismatch"}`, []string{snapshot(t, "")})
}

// A custom image the Hub declares only for another CPU shows the runner's
// CPU missing from it.
func TestACustomImageDeclaredOnlyForAnotherCPUShowsTheArchitectureMissing(t *testing.T) {
	t.Parallel()
	preparation, snapshots := prepared(t, map[string]string{otherCPU(): digest}, nil, func(string) {})
	expect(t, preparation, snapshots, `{"state":"failed","reason":"image_architecture"}`, []string{snapshot(t, "")})
}

// Once the current member snapshot is built, the runner deletes the ones of
// earlier recipes.
func TestARunnerDeletesOldMemberSnapshotsOnceTheCurrentOneIsBuilt(t *testing.T) {
	t.Parallel()
	const old = "guildbotics-0123456789abcdef"
	preparation, snapshots := prepared(t, nil, nil, func(runner string) {
		if err := os.Mkdir(filepath.Join(snapshotsOf(runner), old), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	expect(t, preparation, snapshots, `{"state":"ready"}`, []string{snapshot(t, "")})
}

// A runner that already holds the current member snapshot builds nothing:
// it is ready, and keeps the snapshots of earlier recipes until it builds.
func TestARunnerHoldingTheCurrentMemberSnapshotBuildsNothing(t *testing.T) {
	t.Parallel()
	const old = "guildbotics-0123456789abcdef"
	preparation, snapshots := prepared(t, nil, nil, func(runner string) {
		for _, name := range []string{snapshot(t, ""), old} {
			if err := os.Mkdir(filepath.Join(snapshotsOf(runner), name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	})
	expect(t, preparation, snapshots, `{"state":"ready"}`, sorted(snapshot(t, ""), old))
}

// A custom image's snapshot that failed to build is not built again until
// its retry is due: the runner shows it failed at the snapshot meanwhile.
func TestACustomSnapshotThatJustFailedWaitsForItsRetry(t *testing.T) {
	t.Parallel()
	custom := snapshot(t, digest)
	preparation, snapshots := prepared(t, map[string]string{ci.Architecture(): digest}, held(ci.Architecture()), func(runner string) {
		write(t, filepath.Join(snapshotsOf(runner), custom+".failed"), "broke\n")
	})
	expect(t, preparation, snapshots, `{"state":"failed","reason":"snapshot"}`, []string{snapshot(t, "")})
}

// A runner that does not take member runs learns only that from the Hub: no
// member snapshot and none of the custom images declared for its CPU. It
// prepares nothing, so once member runs are turned on the Hub shows no
// preparation of it until it prepares.
func TestARunnerThatTakesNoMemberRunsPreparesNothing(t *testing.T) {
	t.Parallel()
	// The runner removes its former build caches on every round, before it
	// asks whether to prepare: their going marks a round's end.
	former := func(runner string) string { return filepath.Join(runner, "member-runs", "build-cache") }
	m := startMachine(t, false, map[string]string{ci.Architecture(): digest}, nil, func(runner string) {
		if err := os.MkdirAll(former(runner), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	asked, err := m.api.MemberRequest(t.Context(), http.MethodGet, "preparation", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := m.api.Do(asked)
	if err != nil {
		t.Fatal(err)
	}
	var given map[string]jsontext.Value
	err = json.UnmarshalRead(response.Body, &given)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if parts := []string{compact(t, given["enabled"]), compact(t, given["snapshot"]), compact(t, given["images"])}; !slices.Equal(parts, []string{"false", "null", "[]"}) {
		t.Fatalf("the Hub gave %v", given)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(former(m.runner)); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the runner kept its former build caches")
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.call(http.MethodPut, "/admin/ci/runners/runner-fixture/member-runs", map[string]any{"enabled": true}, http.StatusOK)
	// The next round is 20 seconds away; a report after the switch tells
	// what the runner holds of the last one.
	seen := string(m.row(func(map[string]jsontext.Value) bool { return true })["last_seen_at"])
	row := m.row(func(row map[string]jsontext.Value) bool { return string(row["last_seen_at"]) != seen })
	if string(row["member_runs_enabled"]) != "true" || compact(t, row["member_run_preparation"]) != "null" {
		t.Fatalf("the row %v", row)
	}
}

// chooseClaude has the person choose Claude Code for the runner alone.
func chooseClaude(t *testing.T, runner string) {
	t.Helper()
	data := filepath.Join(filepath.Dir(runner), "hub")
	choices, err := environment.ReadChoices(data, packageDir(t))
	if err != nil {
		t.Fatal(err)
	}
	request := choices.Offered("claude")
	request.Machines = []string{"runner-fixture"}
	if err := environment.Choose(data, packageDir(t), "claude", "Claude Code", request); err != nil {
		t.Fatal(err)
	}
}

// A machine chosen for Claude Code gets the choice and what its login needs,
// though it takes no member runs. So does one no longer chosen that still keeps
// a login, for the person to end it.
func TestARunnerHasWhatAClaudeLoginNeeds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		plant func(t *testing.T, runner string)
		want  ci.ClaudeChoice
	}{
		"chosen": {chooseClaude, ci.ClaudeChoice{Contract: "claude-ai", Chosen: true, Here: true}},
		"still signed in": {func(t *testing.T, runner string) {
			write(t, filepath.Join(runner, "msb-home", "volumes", "gb-claude-fixture"), "")
		}, ci.ClaudeChoice{Contract: "claude-ai"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hasWhatAClaudeLoginNeeds(t, c.plant, c.want)
		})
	}
}

func hasWhatAClaudeLoginNeeds(t *testing.T, plant func(t *testing.T, runner string), want ci.ClaudeChoice) {
	m := startMachine(t, false, nil, nil, func(runner string) { plant(t, runner) })
	root := filepath.Join(m.runner, "member-runs")
	var choice ci.ClaudeChoice
	deadline := time.Now().Add(30 * time.Second)
	for {
		told, err := os.ReadFile(filepath.Join(root, "claude-choice.json"))
		placed, _ := filepath.Glob(filepath.Join(root, "package", "*", "guest", "claude_login.py"))
		if err == nil && len(placed) == 1 {
			if err := json.Unmarshal(told, &choice); err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the runner was told %s (%v) and given %v", told, err, placed)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if choice != want {
		t.Errorf("told %+v", choice)
	}
	if entries, err := os.ReadDir(snapshotsOf(m.runner)); err != nil || len(entries) != 0 {
		t.Errorf("built %v %v before the person signs in", entries, err)
	}
}

// A runner whose person signed in to Claude Code prepares its environment, on
// the image a workspace declares too, and tells the Hub that it is ready. It
// boots no such work once the person takes the choice back.
func TestARunnerSignedInToClaudeTellsWhenItIsReady(t *testing.T) {
	t.Parallel()
	cpu := ci.Architecture()
	m := startMachine(t, true, map[string]string{cpu: digest}, held(cpu), func(runner string) {
		chooseClaude(t, runner)
		write(t, filepath.Join(runner, "msb-home", "claude-login.json"), `{"contract":"claude-ai","state":"ready","id":"one","disk":"disk"}`)
		write(t, filepath.Join(runner, "msb-home", holdClaude), "")
		// All the rest is there already.
		pkg := filepath.Join(runner, "member-runs", "package", base.BuildVersion())
		if err := os.CopyFS(filepath.Join(pkg, "templates"), os.DirFS(filepath.Join(packageDir(t), "templates"))); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{snapshot(t, ""), snapshot(t, digest)} {
			if err := os.Mkdir(filepath.Join(snapshotsOf(runner), name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	})
	recipe, err := environment.ClaudeRecipe(filepath.Join(packageDir(t), "templates"))
	if err != nil {
		t.Fatal(err)
	}
	var states []string
	deadline := time.Now().Add(30 * time.Second)
	// The other work does not wait for this environment, which is on its way.
	for {
		told := m.worker.Inventory(t.Context(), m.api)
		if slices.Contains(told.Snapshots, snapshot(t, "")) && slices.Contains(told.Snapshots, snapshot(t, digest)) &&
			told.Preparation != nil && told.Preparation.State == ci.PreparationPreparing {
			if told.Claude == nil || told.Claude.State != "preparing" {
				t.Fatalf("told %+v", told.Claude)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("told %v", told.Snapshots)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.Remove(filepath.Join(m.runner, "msb-home", holdClaude)); err != nil {
		t.Fatal(err)
	}
	for !slices.Contains(states, "ready") {
		if time.Now().After(deadline) {
			t.Fatalf("told %v", states)
		}
		told := m.worker.Inventory(t.Context(), m.api)
		if told.Claude == nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		states = append(states, told.Claude.State)
		want := []string{recipe.Name(""), recipe.Name(digest)}
		if ready := told.Claude.State == "ready"; ready != slices.Contains(told.Snapshots, want[0]) || ready && !slices.Contains(told.Snapshots, want[1]) {
			t.Fatalf("told %+v with %v", told.Claude, told.Snapshots)
		}
		time.Sleep(10 * time.Millisecond)
	}
	write(t, filepath.Join(m.runner, "member-runs", "claude-choice.json"), `{"contract":"claude-ai"}`)
	if told := m.worker.Inventory(t.Context(), m.api); told.Claude != nil {
		t.Errorf("told %+v after the choice was taken back", told.Claude)
	}
}

// While the person's sign-in, a process of its own, builds the environment of
// Claude Code, a runner tells that it is on its way, not that it failed.
func TestARunnerWaitsForTheEnvironmentASignInBuilds(t *testing.T) {
	t.Parallel()
	m := startMachine(t, true, nil, nil, func(runner string) {
		chooseClaude(t, runner)
		home := filepath.Join(runner, "msb-home")
		write(t, filepath.Join(home, "claude-login.json"), `{"contract":"claude-ai","state":"ready","id":"one","disk":"disk"}`)
		dir := environment.ClaudeSnapshotsDir(home)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		lock, err := base.TryLock(filepath.Join(dir, vm.SnapshotBuildLock))
		if err != nil || lock == nil {
			t.Fatalf("the build of the sign-in: %v %v", lock, err)
		}
		t.Cleanup(lock.Release)
	})
	row := m.row(func(row map[string]jsontext.Value) bool {
		told := row["member_run_preparation"]
		return told != nil && !slices.Contains([]string{"null", `{"state":"preparing"}`}, compact(t, told))
	})
	if told := compact(t, row["member_run_preparation"]); told != `{"state":"ready"}` {
		t.Errorf("told %s", told)
	}
	if told := m.worker.Inventory(t.Context(), m.api).Claude; told == nil || told.State != "preparing" {
		t.Errorf("told %+v", told)
	}
}
