package client

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/protocol/memberrun/memberruntest"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/vm/vmtest"
	"guildbotics/go/internal/wire"
)

// The member-run worker's store is driven by a test binary re-run per
// runtime home, the one its process is bound to, without booting a microVM.
func TestMain(m *testing.M) {
	basetest.Main(m, map[string]func() int{
		"mac-claims": macClaims,
	})
}

func discardLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestRunnerRelayListensOnlyOnIPv4Loopback(t *testing.T) {
	ln, err := relayListener(0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	if !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("listening on %v", addr)
	}
	dialed := make(chan error, 1)
	go func() {
		conn, err := net.Dial("tcp", addr.String())
		if err == nil {
			conn.Close()
		}
		dialed <- err
	}()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := <-dialed; err != nil {
		t.Fatal(err)
	}
	if !conn.RemoteAddr().(*net.TCPAddr).IP.IsLoopback() {
		t.Fatalf("accepted %v", conn.RemoteAddr())
	}
}

func TestPreparationReportsActualWorkAndKeepsTheLastStateDuringChecks(t *testing.T) {
	t.Parallel()
	if flag.NArg() == 2 && flag.Arg(0) == "member-preparation" {
		home := os.Getenv("MSB_HOME")
		synctest.Test(t, func(t *testing.T) {
			var c vmtest.Checks
			preparationReportsActualWork(t.Context(), &c, home, filepath.Dir(home))
			for _, failure := range c {
				t.Error(failure)
			}
		})
		return
	}
	templates, err := filepath.Abs("../../../guildbotics/templates/environment")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env := basetest.NewEnv(t)
	output, err := basetest.Command(t, "", env.With("MSB_HOME", filepath.Join(root, "msb")), "-test.run=^"+t.Name()+"$", "--", "member-preparation", templates).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// served is a request the member-run API stand-in holds until the test
// answers it.
type served struct {
	kind  string
	reply chan<- func(http.ResponseWriter)
}

type preparationTransport chan served

func (requests preparationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	kind, ok := strings.CutPrefix(req.URL.Path, "/api/v1/runner/member-runs/")
	if !ok || req.Method != http.MethodGet {
		return nil, fmt.Errorf("unexpected %s %s", req.Method, req.URL)
	}
	reply := make(chan func(http.ResponseWriter), 1)
	requests <- served{kind, reply}
	w := httptest.NewRecorder()
	(<-reply)(w)
	return w.Result(), nil
}

// preparationReportsActualWork reports the preparation while it is under
// way, keeps the last state while checking again, removes the build caches
// and checkouts the Hub no longer keeps.
func preparationReportsActualWork(ctx context.Context, c *vmtest.Checks, home, root string) {
	r, err := vm.Open(ctx, home, vmtest.Bundle)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	pkg := filepath.Join(root, "package-source")
	environmentDir := filepath.Join(pkg, "templates", "environment")
	if err := os.MkdirAll(environmentDir, 0o755); err != nil {
		c.Expect(false, "%v", err)
		return
	}
	for _, name := range []string{"recipe.json", "cli_provision.json", "requirements.txt"} {
		data, err := os.ReadFile(filepath.Join(flag.Arg(1), name))
		if err == nil {
			err = os.WriteFile(filepath.Join(environmentDir, name), data, 0o644)
		}
		c.Expect(err == nil, "copying %s: %v", name, err)
	}
	recipe, err := environment.LoadRecipe(filepath.Join(pkg, "templates"), nil)
	if c.Expect(err == nil, "the recipe: %v", err); err != nil {
		return
	}
	snapshot := recipe.Name("")
	archive := filepath.Join(root, "default.tar")
	_, err = vmtest.ImageArchive(archive, recipe.Image, "default")
	c.Expect(err == nil, "default archive: %v", err)
	_, err = r.LoadImage(ctx, archive, nil)
	c.Expect(err == nil, "load default: %v", err)
	record := func(n, ref string) {
		manifest, err := vmtest.Manifest(ctx, ref)
		c.Expect(err == nil && vmtest.SnapshotOn(filepath.Join(environment.SnapshotsDir(home), n), ref, manifest) == nil, "snapshot %s: %v", ref, err)
	}
	record(snapshot, recipe.Image)
	preparation := ci.MemberPreparation{Version: base.BuildVersion(), Enabled: true, Snapshot: &snapshot, Images: []ci.Image{}}
	packed, err := memberrun.Pack(pkg)
	c.Expect(err == nil, "packing: %v", err)

	requests := make(chan served)
	api := runner.NewAPI("http://hub.test", "fixture", preparationTransport(requests))
	workRoot := filepath.Join(root, "member-runs")
	w := NewWorker(WorkerOptions{Root: workRoot, VMHome: home, Runtime: r, Log: discardLog(),
		Images: executor.NewMicrosandbox(executor.Options{Home: home, Runtime: r, Runner: "member-runs", Log: discardLog()}).MemberImages()})
	oldCache := filepath.Join(workRoot, "build-cache", strings.Repeat("1", 64), "go-build")
	c.Expect(os.MkdirAll(oldCache, 0o755) == nil, "the old cache")
	checkAgain := func() { time.Sleep(checkEvery) }
	settled := func() ci.MemberInventory {
		synctest.Wait()
		return w.Inventory(ctx, api)
	}
	next := func(kind string) served {
		select {
		case request := <-requests:
			c.Expect(request.kind == kind, "asked for %s, not %s", request.kind, kind)
			return request
		case <-time.After(5 * time.Second):
			c.Expect(false, "no request for %s", kind)
			return served{kind: kind, reply: make(chan func(http.ResponseWriter), 1)}
		}
	}
	state := func(inventory ci.MemberInventory) string {
		data, _ := json.Marshal(inventory.Preparation)
		return string(data)
	}
	jsonReply := func(value any) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.MarshalWrite(w, value)
		}
	}
	const (
		none      = "null"
		preparing = `{"state":"preparing"}`
		ready     = `{"state":"ready"}`
		failed    = `{"state":"failed","reason":"package"}`
	)

	c.Expect(state(w.Inventory(ctx, api)) == none, "a preparation before any")
	for _, retry := range []bool{false, true} {
		request := next("preparation")
		previous := none
		if retry {
			previous = failed
		}
		c.Expect(state(w.Inventory(ctx, api)) == previous, "the state while checking: %v", retry)
		request.reply <- jsonReply(preparation)
		request = next("package")
		report := w.Inventory(ctx, api)
		c.Expect(state(report) == preparing && len(report.Snapshots) == 0, "the state while placing: %+v", report)
		if retry {
			request.reply <- func(w http.ResponseWriter) {
				w.Header().Set("x-guildbotics-version", base.BuildVersion())
				_, _ = w.Write(packed)
			}
			continue
		}
		request.reply <- func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }
		report = settled()
		c.Expect(state(report) == failed && len(report.Snapshots) == 0, "the failed placing: %+v", report)
		checkAgain()
		w.Inventory(ctx, api)
	}
	report := settled()
	c.Expect(state(report) == ready && slices.Equal(report.Snapshots, []string{snapshot}), "prepared: %+v", report)

	kept, removed := strings.Repeat("a", 64), strings.Repeat("b", 64)
	_, err = os.Stat(filepath.Join(workRoot, "build-cache"))
	c.Expect(errors.Is(err, os.ErrNotExist), "the old build caches stay: %v", err)
	for _, key := range []string{kept, removed} {
		_, err := r.CreateDisk(ctx, environment.CacheFolder(key), 128)
		c.Expect(err == nil, "creating the cache %s: %v", key, err)
	}
	checkAgain()
	report = w.Inventory(ctx, api)
	c.Expect(state(report) == ready && slices.Equal(report.Snapshots, []string{snapshot}), "checking again: %+v", report)
	request := next("preparation")
	report = w.Inventory(ctx, api)
	c.Expect(state(report) == ready && slices.Equal(report.Snapshots, []string{snapshot}), "while checking: %+v", report)
	keep := preparation
	keep.BuildCaches = &[]string{kept}
	request.reply <- jsonReply(keep)
	c.Expect(state(settled()) == ready, "checked again")
	keys, err := r.VolumeKeys(ctx, environment.CacheFolderPrefix)
	c.Expect(err == nil && len(keys) == 0, "the build caches: %v %v", keys, err)

	// A check that fails takes nothing away from what is prepared here.
	checkAgain()
	w.Inventory(ctx, api)
	next("preparation").reply <- func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }
	report = settled()
	c.Expect(state(report) == `{"state":"failed","reason":"check"}` && slices.Equal(report.Snapshots, []string{snapshot}), "a failed check: %+v", report)

	// A checkout the Hub no longer keeps loses its clones' disk, and then
	// its directory, which the inventory reports.
	work := filepath.Join(workRoot, "work")
	for _, key := range []string{kept, removed} {
		c.Expect(os.MkdirAll(filepath.Join(work, key, "clones"), 0o755) == nil, "the checkout %s", key)
		dir := filepath.Join(home, "claude-folders", "work")
		c.Expect(os.MkdirAll(dir, 0700) == nil, "marker directory")
		c.Expect(os.WriteFile(filepath.Join(dir, environment.CheckoutFolder(key)), nil, 0600) == nil, "marker")
	}
	w.RetainCheckouts([]string{kept})
	synctest.Wait()
	_, err = os.Stat(filepath.Join(work, removed))
	c.Expect(errors.Is(err, os.ErrNotExist), "the removed checkout stays: %v", err)
	info, err := os.Stat(filepath.Join(work, kept))
	c.Expect(err == nil && info.IsDir(), "the kept checkout is gone: %v", err)
	keys, err = environment.MemberFolderKeys(r, environment.CheckoutFolderPrefix)
	c.Expect(err == nil && slices.Equal(keys, []string{kept}), "the clones: %v %v", keys, err)
	c.Expect(slices.Equal(w.Inventory(ctx, api).Checkouts, []string{kept}), "the checkouts reported")

	// A ready managed snapshot still boots on its OCI image.
	err = vmtest.LegacyCache(home, recipe.Image)
	c.Expect(err == nil, "legacy default: %v", err)
	const tag = "test/declared:dev"
	_, err = vmtest.ImageArchive(archive, tag, "declared")
	c.Expect(err == nil, "declared archive: %v", err)
	loaded, err := r.LoadImage(ctx, archive, nil)
	if err != nil {
		c.Expect(false, "load declared: %v", err)
		return
	}
	digest := loaded[0].ConfigDigest
	declared := recipe.Name(digest)
	record(declared, tag)
	c.Expect(vmtest.LegacyCache(home, tag) == nil, "legacy declared")
	preparation.Images = []ci.Image{{Reference: tag, Architecture: ci.Architecture(), Digest: digest}}
	checkAgain()
	w.Inventory(ctx, api)
	next("preparation").reply <- jsonReply(preparation)
	report = settled()
	if runtime.GOOS == "darwin" {
		c.Expect(len(report.Snapshots) == 0, "advertised a managed snapshot with no reusable image: %+v", report)
	} else {
		c.Expect(len(report.Snapshots) == 2 && slices.Contains(report.Snapshots, snapshot) && slices.Contains(report.Snapshots, declared), "lost the standalone disk: %+v", report)
	}
	c.Expect(vmtest.SnapshotOn(filepath.Join(environment.SnapshotsDir(home), snapshot), "test/missing:dev", vmtest.Sha(nil)) == nil, "missing source")
	checkAgain()
	w.Inventory(ctx, api)
	next("preparation").reply <- jsonReply(preparation)
	report = settled()
	c.Expect(!slices.Contains(report.Snapshots, snapshot), "advertised missing source: %+v", report)
}

// A claimed run joins the Hub's relay with the runner's token and the
// lease, runs the plan it is offered on the staged files, and returns the
// session and the tool state the entry wrote with the reply; once the Hub
// acknowledged it, the run's files go.
func TestAClaimedRunRunsTheOfferedPlanAndReturnsItsFiles(t *testing.T) {
	runClaimed(t, "done", nil)
}

func TestStoppedAndTimedOutRunsReturnFiles(t *testing.T) {
	for _, outcome := range []string{"stop", "timeout"} {
		t.Run(outcome, func(t *testing.T) { runClaimed(t, outcome, nil) })
	}
}

func TestClaudeRunRequiresTheChosenContractHere(t *testing.T) {
	for _, tc := range []struct {
		name    string
		choice  *ci.ClaudeChoice
		outcome string
	}{
		{"unknown", nil, "refused"},
		{"other", &ci.ClaudeChoice{Contract: "console", Chosen: true, Here: true}, "refused"},
		{"chosen", &ci.ClaudeChoice{Contract: "claude-ai", Chosen: true, Here: true}, "done"},
		{"revoked", &ci.ClaudeChoice{Contract: "claude-ai", Chosen: true}, "refused"},
	} {
		t.Run(tc.name, func(t *testing.T) { runClaimed(t, tc.outcome, tc.choice) })
	}
}

func runClaimed(t *testing.T, outcome string, choice *ci.ClaudeChoice) {
	t.Helper()
	root, vmHome := t.TempDir(), t.TempDir()
	snapshot := "guildbotics-0123456789abcdef"
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(vmHome), snapshot), 0o755); err != nil {
		t.Fatal(err)
	}
	staged := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staged, "0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, "0", "earlier.jsonl"), []byte("earlier"), 0o644); err != nil {
		t.Fatal(err)
	}
	archive, err := memberrun.Pack(staged)
	if err != nil {
		t.Fatal(err)
	}
	plan := memberrun.Plan{
		WorkspaceKey: "shared", Slots: 2, LogicalCPUs: 3, Key: strings.Repeat("c", 64), BuildCache: strings.Repeat("d", 64), Snapshot: snapshot, MemoryMiB: 2048, CPUs: 2,
		Mounts: []memberrun.Mount{
			{At: "/session", Source: memberrun.SourceSessionDir, Generated: []memberrun.Generated{{Leaf: "state.json", Index: 1}}},
			{At: "/clones", Source: memberrun.SourceCheckout},
			{At: "/cache", Source: memberrun.SourceBuildCache},
		},
		Cwd: "/clones/work", Env: [][2]string{{"LANGUAGE", "ja"}}, Request: []byte(`{"fixture":true}`),
		ConnectionPorts: []uint16{}, Domains: []string{}, Nameservers: []string{},
	}
	if choice != nil || outcome == "refused" {
		templates := filepath.Join(root, "package", base.BuildVersion(), "templates")
		if err := os.CopyFS(templates, os.DirFS("../../../guildbotics/templates")); err != nil {
			t.Fatal(err)
		}
		recipe, err := environment.ClaudeRecipe(templates)
		if err != nil {
			t.Fatal(err)
		}
		plan.Snapshot = recipe.Name("")
		plan.Claude = &memberrun.Claude{Contract: "claude-ai", Conversations: "conversations"}
		if err := os.MkdirAll(filepath.Join(environment.ClaudeSnapshotsDir(vmHome), plan.Snapshot), 0700); err != nil {
			t.Fatal(err)
		}
		if choice != nil {
			data, err := json.Marshal(choice)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "claude-choice.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	type finished struct {
		control memberrun.Control
		payload []byte
		err     error
	}
	results := make(chan finished, 1)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/v1/runner/member-runs/run-1/stream" || req.Header.Get("Authorization") != "Bearer bvt_fixture" ||
			req.Header.Get(ci.LeaseHeader) != "lease-1" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			results <- finished{err: err}
			return
		}
		relay := memberrun.NewRelay(context.Background(), nil)
		incoming := make(chan []byte, 2)
		go relay.Connect(conn, incoming)
		defer relay.Stop()
		result := func() finished {
			packet, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlStart, Start: plan}, archive)
			if err == nil {
				err = relay.SendControl(packet)
			}
			if err != nil {
				return finished{err: err}
			}
			if outcome == "stop" {
				stop, _ := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlStop}, nil)
				if err := relay.SendControl(stop); err != nil {
					return finished{err: err}
				}
			}
			packet, ok := <-incoming
			if !ok {
				return finished{err: errors.New("the runner left")}
			}
			control, payload, err := memberrun.Decode(packet)
			if err != nil {
				return finished{err: err}
			}
			if entries, _ := os.ReadDir(filepath.Join(root, "runs")); len(entries) != 1 && outcome != "refused" {
				return finished{err: errors.New("the run's files went before the acknowledgement")}
			}
			done, _ := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinished}, nil)
			return finished{control, payload, relay.SendControl(done)}
		}()
		results <- result
		// The runner closes the relay once it has the acknowledgement.
		for range incoming {
		}
	}))
	defer hub.Close()

	var booted environment.Entry
	var w *Worker
	w = NewWorker(WorkerOptions{Root: root, VMHome: vmHome, Unavailable: errors.New("no runtime"), Log: discardLog(),
		Guest: envtest.Guest(func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
			booted = entry
			if len(w.StartedRuns()) != 0 {
				t.Error("counted before boot")
			}
			entry.Started()
			if ids := w.StartedRuns(); len(ids) != 1 || ids[0] != "run-1" {
				t.Errorf("started runs %v", ids)
			}
			entry.Usage.CPUMs = new(uint64(42))
			session := entry.Boot.Mounts[0].Host
			if err := os.WriteFile(filepath.Join(session, "later.jsonl"), []byte("later"), 0o644); err != nil {
				return wire.CommandReplyJson{}, err
			}
			if err := os.WriteFile(filepath.Join(session, "state.json"), []byte("state"), 0o644); err != nil {
				return wire.CommandReplyJson{}, err
			}
			switch outcome {
			case "stop":
				select {
				case <-entry.Stop.Cancelled:
				case <-time.After(5 * time.Second):
					t.Error("no stop")
				}
				return wire.CommandReplyJson{}, &vm.Failure{Key: "cli.server.member_runner_interrupted"}
			case "timeout":
				var reply wire.CommandReplyJson
				err := wire.Read([]byte(`{"text_output":"","failure":{"command":false,"type":"AgentRuntimeError","message":"timed out","cli_agent_result":{"error_category":"timeout"}}}`), &reply)
				return reply, err
			}
			return wire.CommandReplyJson{TextOutput: "done"}, nil
		})})
	api := runner.NewAPI(hub.URL, "bvt_fixture", nil)
	if err := w.Run(t.Context(), api, ci.MemberClaim{ID: "run-1", Lease: "lease-1", LeaseSecs: 60}); err != nil {
		t.Fatal(err)
	}
	if len(w.StartedRuns()) != 0 {
		t.Error("retained finished run")
	}
	result := <-results
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.control.Kind != memberrun.ControlFinish || (result.control.Finish.Reply.Failure != nil) != (outcome == "refused" || outcome == "stop") {
		t.Fatalf("finished with %+v", result.control)
	}
	if outcome == "refused" {
		if booted.Started != nil {
			t.Fatal("unapproved Claude guest started")
		}
		return
	}
	if usage := result.control.Finish.Usage; usage == nil || usage.CPUMs == nil || *usage.CPUMs != 42 {
		t.Fatalf("usage %+v", usage)
	}
	var reply wire.CommandReplyJson
	if outcome != "stop" {
		if err := wire.Read(result.control.Finish.Reply.Reply, &reply); err != nil || (outcome == "done" && reply.TextOutput != "done") || (outcome == "timeout" && reply.Failure == nil) {
			t.Fatalf("the reply %s: %v", result.control.Finish.Reply.Reply, err)
		}
	}
	returned := t.TempDir()
	if err := memberrun.Unpack(result.payload, returned, 1<<20); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"0/earlier.jsonl": "earlier", "0/later.jsonl": "later", "1": "state"} {
		if data, err := os.ReadFile(filepath.Join(returned, filepath.FromSlash(name))); err != nil || string(data) != content {
			t.Errorf("returned %s: %q %v", name, data, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(root, "runs")); err != nil || len(entries) != 0 {
		t.Errorf("run files stay %v %v", entries, err)
	}
	if choice != nil {
		if booted.Claude == nil || booted.Claude.Slots != 2 || booted.Claude.LogicalCPUs != 3 {
			t.Fatal("lost Claude settings")
		}
		return
	}
	if outcome != "done" {
		return
	}
	mounts := booted.Boot.Mounts
	if booted.WorkspaceKey != "shared" || booted.Slots != 2 || booted.LogicalCPUs != 3 {
		t.Fatal("lost shared boot settings")
	}
	if len(mounts) != 3 || mounts[0].Guest != "/session" || mounts[1].Folder != environment.CheckoutFolder(plan.Key) ||
		mounts[1].Host != "" || mounts[2].Folder != environment.CacheFolder(plan.BuildCache) || mounts[2].Readonly || booted.Boot.Snapshot != filepath.Join(environment.SnapshotsDir(vmHome), snapshot) ||
		booted.Process.Env["LANGUAGE"] != "ja" || string(booted.Process.Stdin) != `{"fixture":true}` {
		t.Errorf("booted %+v", booted)
	}
	if info, err := os.Stat(filepath.Join(root, "work", plan.Key)); err != nil || !info.IsDir() {
		t.Errorf("the checkout's directory: %v", err)
	}

}

func TestOfferedResultWhenHubClosesRelay(t *testing.T) {
	for _, ack := range []bool{true, false} {
		name := "without Finished"
		if ack {
			name = "after Finished"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pair := memberruntest.Paired(t, t.Context(), nil)
				var warnings strings.Builder
				home := t.TempDir()
				w := NewWorker(WorkerOptions{Root: t.TempDir(), VMHome: home,
					Log: slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn})),
					Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
						return wire.CommandReplyJson{TextOutput: "done"}, nil
					})})
				plan := memberrun.Plan{Snapshot: "guildbotics-0123456789abcdef", Key: strings.Repeat("c", 64)}
				if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(home), plan.Snapshot), 0o755); err != nil {
					t.Fatal(err)
				}
				archive, err := memberrun.Pack(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				start, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlStart, Start: plan}, archive)
				if err != nil {
					t.Fatal(err)
				}
				incoming := make(chan []byte, 2)
				incoming <- start
				result := make(chan error, 1)
				go func() { result <- w.offered(t.Context(), "run-1", pair.Runner, incoming) }()
				finish, _, err := memberrun.Decode(<-pair.HubIn)
				if err != nil || finish.Kind != memberrun.ControlFinish || finish.Finish.Reply.Failure != nil {
					t.Fatalf("unexpected result: %+v, %v", finish, err)
				}
				if ack {
					done, _ := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinished}, nil)
					if err := pair.Hub.SendControl(done); err != nil {
						t.Fatal(err)
					}
				}
				pair.Hub.Stop()
				// Let the result sender observe the disconnect before the
				// command reader processes the controls already received.
				<-pair.Runner.Context().Done()
				synctest.Wait()
				for packet := range pair.RunnerIn {
					incoming <- packet
				}
				close(incoming)
				err = <-result
				if ack {
					if err != nil || warnings.Len() != 0 {
						t.Fatalf("acknowledged run: %v, %s", err, &warnings)
					}
				} else if err == nil || !strings.Contains(warnings.String(), base.T("en", "cli.server.member_runner_interrupted")) {
					t.Fatalf("missing interruption: %v, %s", err, &warnings)
				}
			})
		})
	}
}
