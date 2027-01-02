package api_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol/memberrun"
	ciapi "guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/memberruns"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
	"guildbotics/go/internal/workspace"

	"github.com/coder/websocket"
)

// manualClock is the member-run queue's time, which a test advances.
type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
}

type manualTimer struct {
	clock  *manualClock
	at     time.Time
	f      func()
	active bool
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) AfterFunc(d time.Duration, f func()) memberruns.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &manualTimer{clock: c, at: c.now.Add(d), f: f, active: true}
	c.timers = append(c.timers, timer)
	return timer
}

func (t *manualTimer) Reset(d time.Duration) bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := t.active
	t.at, t.active = t.clock.now.Add(d), true
	return was
}

func (t *manualTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := t.active
	t.active = false
	return was
}

// Advance moves the time on by d, calling what falls due.
func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*manualTimer
	for _, timer := range c.timers {
		if timer.active && !timer.at.After(c.now) {
			timer.active = false
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	for _, timer := range due {
		go timer.f()
	}
}

// memberRunFixture is runFixture whose runs the Hub's member-run queue
// places, with a code host that places member runs through it and patrols
// tickets; and the tickets' path.
func memberRunFixture(t *testing.T, guest envtest.Guest) (*servertest.Fixture, *branviltest.Server, string) {
	t.Helper()
	if guest == nil {
		guest = func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
			return wire.CommandReplyJson{}, nil
		}
	}
	pkg := must(filepath.Abs("../../../../guildbotics"))
	f, _ := runFixtureIn(t, servertest.New(t, servertest.Options{Guest: guest, Package: pkg, MemberRuns: true}), pkg)
	host := memberruns.BranvilHost{Host: branviltest.Host{}, Hub: f.MemberRuns,
		Machine: memberruns.Machine{Data: f.Data(), Package: pkg, IdentityRoot: filepath.Join(f.Root, "identity")}}
	s, path := patrolOn(t, f, branviltest.StartHosted(t, filepath.Join(t.TempDir(), "branvil"), &branvil.MemoryVault{}, host))
	return f, s, path
}

// remoteRunners has only the stand-in runners take member runs.
func remoteRunners(t *testing.T, s *branviltest.Server) {
	t.Helper()
	for name, enabled := range map[string]bool{"hub-runner": false, "fixture-runner": true, "other-runner": true} {
		if err := s.Service.App.CISettings().SetMemberRunsEnabled(name, enabled); err != nil {
			t.Fatal(err)
		}
	}
}

// standIn is a runner the code host enrolled, standing in for one on
// another machine: it calls the runner API with its token, as a real
// runner does.
type standIn struct {
	t     *testing.T
	base  string
	token string
	// tools are the AI CLI tools the person chose for it.
	tools []string
	// claude is what the machine tells of its login of Claude Code.
	claude *ci.ClaudeLogin
	// unprepared is a machine that could prepare no environment.
	unprepared bool
	// unavailable is a machine that can start no microVM for now.
	unavailable bool
	obsolete    bool
	lowMemory   bool
}

func enrollStandIn(t *testing.T, s *branviltest.Server, name string) standIn {
	t.Helper()
	return standIn{t: t, base: s.URL + branvil.APIPrefix + "/runner", token: s.Member(branviltest.OwnerToken, name, "runner"), tools: []string{"codex"}}
}

// claim claims work as a ready runner holding the default member snapshot.
func (r standIn) claim() map[string]any { return r.claimWithDisk(nil) }
func (r standIn) claimWithDisk(disk *ci.Disk) map[string]any {
	r.t.Helper()
	recipe := must(environment.LoadRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates"), r.tools))
	snapshots := []string{recipe.Name("")}
	if r.claude != nil {
		snapshots = append(snapshots, must(environment.ClaudeRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates"))).Name(""))
	}
	report := ci.RunnerReport{Version: base.BuildVersion(), MaxJobs: 1, Architecture: environment.DeviceArchitecture(),
		Executor: "fixture", ExecutorState: ci.ExecutorReady, Images: []ci.Image{}, Accept: true,
		Machine:    &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 16384, AvailableMemoryMiB: 16384},
		MemberRuns: &ci.MemberInventory{Snapshots: snapshots, Claude: r.claude, Checkouts: []string{}, Preparation: &ci.PreparationState{State: ci.PreparationReady}}}
	report.Machine.Disk = disk
	if r.obsolete {
		report.Version = "obsolete"
	}
	if r.lowMemory {
		report.Machine.AvailableMemoryMiB = 1
	}
	if r.unavailable {
		report.ExecutorState = ci.ExecutorUnavailable
	}
	if r.unprepared {
		report.MemberRuns.Snapshots = []string{}
		report.MemberRuns.Preparation = &ci.PreparationState{State: ci.PreparationFailed, Reason: ci.FailureSnapshot}
	}
	data := must(json.Marshal(report))
	request := must(http.NewRequest("POST", r.base+"/claim", bytes.NewReader(data)))
	request.Header.Set("Authorization", "Bearer "+r.token)
	request.Header.Set("Content-Type", "application/json")
	response := must(http.DefaultClient.Do(request))
	defer response.Body.Close()
	if response.StatusCode == http.StatusNoContent {
		return nil
	}
	var claimed map[string]any
	if err := json.UnmarshalRead(response.Body, &claimed); err != nil {
		r.t.Fatal(err)
	}
	return claimed
}

// claimMemberRun claims until a member run is given.
func (r standIn) claimMemberRun() map[string]any {
	r.t.Helper()
	for range 600 {
		if claimed := r.claim(); claimed["work"] == "member" {
			return claimed["claim"].(map[string]any)
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatal("no member run was given to the runner")
	return nil
}

// firstRun is the id of the member's first run, once it has started.
func firstRun(t *testing.T, f *servertest.Fixture) string {
	t.Helper()
	var id string
	until(t, "a run starts", func() bool {
		records := must(observability.OpenRunStore(f.Workspace()).Records())
		if len(records) == 1 {
			id = records[0].RunID
		}
		return id != ""
	})
	return id
}

// finished is run id's record once it has ended.
func finished(t *testing.T, f *servertest.Fixture, id string) observability.RunRecord {
	t.Helper()
	var record *observability.RunRecord
	until(t, "run "+id+" ends", func() bool {
		record = must(observability.OpenRunStore(f.Workspace()).Read(id))
		return record != nil && record.Status != observability.Running
	})
	return *record
}

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// diagnosticTrace is the records of the run's trace, as the diagnostics show
// them.
func diagnosticTrace(t *testing.T, f *servertest.Fixture, id string) []map[string]any {
	t.Helper()
	response := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+id, nil)
	if response.Status != http.StatusOK {
		t.Fatalf("trace %d %s", response.Status, response.Body)
	}
	var records []map[string]any
	for _, raw := range response.JSON(t)["records"].([]any) {
		records = append(records, raw.(map[string]any))
	}
	return records
}

func checkUnplaced(t *testing.T, run observability.RunRecord) {
	t.Helper()
	for _, key := range []string{"resources", "runner"} {
		if _, ok := run.Attributes[key]; ok {
			t.Fatalf("unplaced run %s recorded %s", run.RunID, key)
		}
	}
}

// A run no runner can take ends with the code that says why: no runner
// takes member runs, or none is large enough for it.
func TestARunNoRunnerCanTakeEndsWithTheCodeThatSaysWhy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		configure func(*testing.T, *branviltest.Server)
		state     observability.RunState
		code      string
	}{
		// Only a runner on another machine would take member runs, and
		// none is enrolled.
		{func(t *testing.T, s *branviltest.Server) {
			for name, enabled := range map[string]bool{"hub-runner": false, "fixture-runner": true} {
				if err := s.Service.App.CISettings().SetMemberRunsEnabled(name, enabled); err != nil {
					t.Fatal(err)
				}
			}
		}, observability.Deferred, "member_runners_disabled"},
		{func(t *testing.T, s *branviltest.Server) {
			remoteRunners(t, s)
			enrollStandIn(t, s, "fixture-runner").claimWithDisk(&ci.Disk{Total: 256 << 30, Available: 52 << 30, MeasuredAt: time.Now()})
		}, observability.Deferred, "member_disk_paused"},
		// The Hub keeps all of its memory in reserve.
		{func(t *testing.T, s *branviltest.Server) {
			limits := s.Service.App.CISettings().Limits()
			limits.MemoryReservePercent = 100
			if err := s.Service.App.CISettings().SetLimits("", limits); err != nil {
				t.Fatal(err)
			}
		}, observability.Failed, "member_runner_capacity"},
	} {
		f, s, _ := memberRunFixture(t, nil)
		c.configure(t, s)
		setRoutine(t, f, "functions/talk_as hello", 3)
		if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != http.StatusOK {
			t.Fatalf("start %d %s", start.Status, start.Body)
		}
		id := firstRun(t, f)
		run := finished(t, f, id)
		if run.Status != c.state {
			t.Fatalf("%s: ended %s", c.code, run.Status)
		}
		checkUnplaced(t, run)
		trace := diagnosticTrace(t, f, id)
		ended := slices.IndexFunc(trace, func(r map[string]any) bool {
			return r["type"] == "command.deferred" || r["type"] == "command.failed"
		})
		if ended < 0 || trace[ended]["payload"].(map[string]any)["code"] != c.code {
			t.Fatalf("%s: %v", c.code, trace)
		}
		if c.code == "member_runners_disabled" && trace[ended]["payload"].(map[string]any)["message"] != base.T("en", "cli.server.member_runners_disabled") {
			t.Fatalf("missing runner diagnostic: %v", trace[ended])
		}
		stopScheduler(t, f, true)
	}
}

// A forced stop cancels a run still waiting for a runner: the run ends
// cancelled with no runner, and leaves the queue.
func TestAForcedStopCancelsARunWaitingForARunner(t *testing.T) {
	t.Parallel()
	f, s, path := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	setRoutine(t, f, patrol, 3)
	readyFixtureTicket(t, s, path, "Remote work")
	readyFixtureTicket(t, s, path, "More remote work")
	if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != http.StatusOK {
		t.Fatalf("start %d %s", start.Status, start.Body)
	}
	id := firstRun(t, f)
	until(t, "the member waits for capacity", func() bool {
		status := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)
		runs := status["active_works"].([]any)
		if len(runs) != 1 {
			t.Fatalf("more than one pending run: %v", runs)
		}
		active := runs[0].(map[string]any)
		return active["id"] == id && active["waiting_for_capacity"] == true
	})
	if stopped := stopScheduler(t, f, true); stopped["has_active_work"] != false {
		t.Fatalf("stop %v", stopped)
	}
	record := finished(t, f, id)
	checkUnplaced(t, record)
	if record.Status != observability.Cancelled {
		t.Fatalf("%s %v", record.Status, record.Attributes)
	}
	if claimed := runner.claim(); claimed["work"] == "member" {
		t.Fatalf("the cancelled run was given out: %v", claimed)
	}
}

// The run record names the runner that took the run, and says so when the
// run's checkout was left on a runner that has gone quiet and the run moved.
func TestARunRecordsItsRunnerAndACheckoutLeftOnAQuietOne(t *testing.T) {
	t.Parallel()
	f, s, path := memberRunFixture(t, nil)
	// The run fits the Hub machine the test runs on.
	limits := s.Service.App.CISettings().Limits()
	limits.MemberMemoryMiB = 128
	if err := s.Service.App.CISettings().SetLimits(memberruns.HubRunner, limits); err != nil {
		t.Fatal(err)
	}
	clock := &manualClock{now: time.Now()}
	f.MemberRuns.Clock = clock
	if err := s.Service.App.CISettings().SetMemberRunsEnabled("other-runner", true); err != nil {
		t.Fatal(err)
	}
	remote := enrollStandIn(t, s, "other-runner")
	// The runner reports before the run starts: the run waits for it
	// rather than taking the Hub.
	remote.claim()
	setRoutine(t, f, patrol, 3)
	readyFixtureTicket(t, s, path, "Remote work")
	if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != http.StatusOK {
		t.Fatalf("start %d %s", start.Status, start.Body)
	}
	id := remote.claimMemberRun()["id"].(string)
	attributes := func(id string) map[string]string {
		record := must(observability.OpenRunStore(f.Workspace()).Read(id))
		if record == nil {
			return nil
		}
		return record.Attributes
	}
	until(t, "the run records its runner", func() bool { return attributes(id)["runner"] != "" })
	if got := attributes(id); got["runner"] != "other-runner" || got["runner_lost_checkout"] != "" {
		t.Fatalf("first run %v", got)
	}
	// Member status says which machine each run is on.
	placed := map[any]any{}
	for _, row := range f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)["active_works"].([]any) {
		placed[row.(map[string]any)["id"]] = row.(map[string]any)["runner"]
	}
	if placed[id] != "other-runner" {
		t.Fatalf("status %v", placed)
	}
	stopScheduler(t, f, true)
	// The runner that holds the checkout stops taking member runs. The
	// ticket's next run waits for it until it has been quiet long enough,
	// and then moves to the Hub.
	if err := s.Service.App.SetRunnerMemberRuns("other-runner", false); err != nil {
		t.Fatal(err)
	}
	if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != http.StatusOK {
		t.Fatalf("restart %d %s", start.Status, start.Body)
	}
	var moved map[string]string
	until(t, "the run moves to the Hub", func() bool {
		clock.Advance(601 * time.Second)
		for _, record := range must(observability.OpenRunStore(f.Workspace()).Records()) {
			if record.RunID != id && record.Attributes["runner"] != "" {
				moved = record.Attributes
				return true
			}
		}
		return false
	})
	if moved["runner"] != "hub-runner" || moved["runner_lost_checkout"] != "true" {
		t.Fatalf("moved run %v", moved)
	}
	stopScheduler(t, f, true)
}

// A run whose runner goes quiet after taking it ends interrupted with the
// code that says so, and the ticket hears that its runner was lost.
func TestARunWhoseRunnerGoesQuietEndsInterruptedAndTellsTheTicket(t *testing.T) {
	t.Parallel()
	f, s, path := memberRunFixture(t, nil)
	clock := &manualClock{now: time.Now()}
	f.MemberRuns.Clock = clock
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	ticket := readyFixtureTicket(t, s, path, "Remote work")
	setRoutine(t, f, patrol, 3)
	if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != http.StatusOK {
		t.Fatalf("start %d %s", start.Status, start.Body)
	}
	// The runner takes the run, then neither opens its stream nor renews
	// its lease.
	id := runner.claimMemberRun()["id"].(string)
	status := func() observability.RunState {
		if record := must(observability.OpenRunStore(f.Workspace()).Read(id)); record != nil {
			return record.Status
		}
		return ""
	}
	until(t, "the run ends", func() bool {
		clock.Advance(61 * time.Second)
		return status() != "" && status() != observability.Running
	})
	if got := status(); got != observability.Interrupted {
		t.Fatalf("ended %s", got)
	}
	if !slices.ContainsFunc(diagnosticTrace(t, f, id), func(r map[string]any) bool {
		payload, _ := r["payload"].(map[string]any)
		return payload["code"] == "member_runner_interrupted"
	}) {
		t.Fatalf("no record says the runner was lost: %v", diagnosticTrace(t, f, id))
	}
	key := ticket[strings.LastIndex(ticket, "/")+1:]
	var bodies []string
	for _, comment := range s.OK(path+"/"+key+"/comments", branviltest.OwnerToken).Items("items") {
		bodies = append(bodies, comment.S("body"))
	}
	if notice := base.T("en", "cli.server.member_runner_interrupted"); !slices.Equal(bodies, []string{notice}) {
		t.Fatalf("comments %q", bodies)
	}
	stopScheduler(t, f, true)
}

// connect opens the relay of the member run the runner claimed, as its
// worker does; the relay stops at the end of the test.
func (r standIn) connect(claim map[string]any) (*memberrun.Relay, memberrun.Plan, []byte) {
	r.t.Helper()
	return r.connectStream(claim, make(chan []byte, 16))
}

func (r standIn) connectStream(claim map[string]any, incoming chan []byte) (*memberrun.Relay, memberrun.Plan, []byte) {
	r.t.Helper()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+r.token)
	header.Set(ci.LeaseHeader, claim["lease"].(string))
	address := "ws" + strings.TrimPrefix(r.base, "http") + "/member-runs/" + claim["id"].(string) + "/stream"
	conn, _, err := websocket.Dial(r.t.Context(), address, &websocket.DialOptions{HTTPHeader: header,
		CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		r.t.Fatal(err)
	}
	relay := memberrun.NewRelay(context.Background(), nil)
	r.t.Cleanup(relay.Stop)
	go relay.Connect(conn, incoming)
	select {
	case packet := <-incoming:
		control, files, err := memberrun.Decode(packet)
		if err != nil || control.Kind != memberrun.ControlStart {
			r.t.Fatalf("start: %v %v", control.Kind, err)
		}
		return relay, control.Start, files
	case <-relay.Context().Done():
		r.t.Fatal("runner disconnected before start")
	case <-time.After(10 * time.Second):
		r.t.Fatal("no start received")
	}
	return nil, memberrun.Plan{}, nil
}

// A patrolled run's result whose archive names a path beside the run's
// files is refused whole: the run fails, and nothing is written outside.
func TestARunnersResultCannotWriteOutsideTheRunsFiles(t *testing.T) {
	t.Parallel()
	f, s, path := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	readyFixtureTicket(t, s, path, "Remote work")
	setRoutine(t, f, patrol, 3)
	if start := f.Call(t, "POST", schedulerURL+"/start", map[string]any{}); start.Status != http.StatusOK {
		t.Fatalf("start %d %s", start.Status, start.Body)
	}
	claim := runner.claimMemberRun()
	relay, _, _ := runner.connect(claim)
	outside := "escaped-" + strings.ReplaceAll(claim["id"].(string), "-", "")
	var archive bytes.Buffer
	zipped := gzip.NewWriter(&archive)
	writer := tar.NewWriter(zipped)
	if err := writer.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "../" + outside, Mode: 0o644, Size: 4, Format: tar.FormatGNU}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("evil")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	packet := must(memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinish, Finish: memberrun.Finish{
		Reply: memberrun.MemberReply{Reply: must(json.Marshal(wire.CommandReplyJson{}))}}}, archive.Bytes()))
	if err := relay.SendControl(packet); err != nil {
		t.Fatal(err)
	}
	// The failure notification is itself a read-only command on the runner.
	helper := runner.claimMemberRun()
	if helper["id"] != claim["id"] {
		t.Fatalf("unexpected notification run %v", helper)
	}
	notification, _, _ := runner.connect(helper)
	runner.finish(notification)
	if record := finished(t, f, claim["id"].(string)); record.Status != observability.Failed {
		t.Fatalf("ended %s", record.Status)
	}
	for _, dir := range []string{f.Root, f.Data(), filepath.Join(f.Data(), "run"), f.Workspace(), filepath.Dir(f.Workspace())} {
		if _, err := os.Lstat(filepath.Join(dir, outside)); err == nil {
			t.Errorf("%s was written in %s", outside, dir)
		}
	}
	stopScheduler(t, f, true)
}

// A run's artifacts over what the Hub takes are left out, and the run says
// so: it ends as it replied, its session returns for the next run, and the
// artifacts within the limits are saved.
func TestOnlyArtifactsOverTheLimitAreLeftOutOfARunnersResult(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	replaceFixtureFile(t, configPath(f, "commands/report.md"), "---\nbrain: agent\n---\nReport.\n")
	home := t.TempDir()
	recipe := must(environment.LoadRecipe(filepath.Join(must(filepath.Abs("../../../../guildbotics")), "templates"), runner.tools))
	if err := os.MkdirAll(filepath.Join(environment.SnapshotsDir(home), recipe.Name("")), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, over := range []bool{false, true} {
		session := fmt.Sprintf("rollout-over-%t.jsonl", over)
		worker := client.NewWorker(client.WorkerOptions{Root: t.TempDir(), VMHome: home, Log: slog.New(slog.DiscardHandler),
			Guest: envtest.Guest(func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				for _, m := range e.Boot.Mounts {
					var err error
					switch m.Guest {
					case e.Process.Cwd:
						report := filepath.Join(m.Host, "report.bin")
						if err = os.WriteFile(report, []byte("report"), 0o644); err == nil && over {
							// A sparse file: none of its size is written.
							err = os.Truncate(report, 256<<20+1)
						}
					case environment.GuestHome + "/.codex/sessions":
						err = os.WriteFile(filepath.Join(m.Host, session), []byte("conversation"), 0o644)
					}
					if err != nil {
						return wire.CommandReplyJson{}, err
					}
				}
				return wire.CommandReplyJson{TextOutput: "ok"}, nil
			})})
		id := receiptID(f)
		if response := f.Call(t, "POST", runPath, map[string]any{"command": "report", "person": member, "request_id": id}); response.Status != http.StatusOK {
			t.Fatalf("%d %s", response.Status, response.Body)
		}
		var claim ci.MemberClaim
		if err := json.Unmarshal(must(json.Marshal(runner.claimMemberRun())), &claim); err != nil {
			t.Fatal(err)
		}
		if err := worker.Run(t.Context(), ciapi.NewAPI(s.URL, runner.token, nil), claim); err != nil {
			t.Fatal(err)
		}
		if answer := awaitReceipt(t, f, id); answer["status"] != float64(http.StatusOK) {
			t.Fatalf("over=%t: receipt %v", over, answer)
		}
		run := finished(t, f, claim.ID)
		if run.Status != observability.Succeeded {
			t.Fatalf("over=%t: ended %s", over, run.Status)
		}
		if data, err := os.ReadFile(filepath.Join(f.Data(), "agent_environment", "codex", ".codex", "sessions", session)); err != nil || string(data) != "conversation" {
			t.Errorf("over=%t: session %q %v", over, data, err)
		}
		var files []any
		until(t, "the run's files are listed", func() bool {
			listed := f.Call(t, "GET", api.Prefix+"/diagnostics/traces/"+claim.ID+"/files", nil).JSON(t)
			files = listed["files"].([]any)
			return listed["pending"] == false
		})
		trace := diagnosticTrace(t, f, claim.ID)
		notice := slices.IndexFunc(trace, func(r map[string]any) bool { return r["type"] == "command.artifacts_unsaved" })
		if !over {
			if !reflect.DeepEqual(files, []any{"report.bin"}) || notice >= 0 || len(run.ProviderEvidence) != 0 {
				t.Errorf("within the limits: %v %v %v", files, trace, run.ProviderEvidence)
			}
			continue
		}
		if len(files) != 0 || notice < 0 || len(run.ProviderEvidence) != 1 {
			t.Fatalf("over the limits: %v %v %v", files, trace, run.ProviderEvidence)
		}
		shown := trace[notice]["presentation"].(map[string]any)
		if message := fmt.Sprint(shown["message"]); shown["tone"] != "warning" || !strings.Contains(message, "257 MiB") || !strings.Contains(message, "256 MiB") {
			t.Errorf("shown %v", shown)
		}
		evidence := run.ProviderEvidence[0].(map[string]any)
		if size := evidence["payload"].(map[string]any); evidence["type"] != "artifacts_unsaved" || fmt.Sprint(size["max_bytes"]) != strconv.Itoa(256<<20) {
			t.Errorf("recorded %v", evidence)
		}
	}
}

func (r standIn) finish(relay *memberrun.Relay) {
	r.finishWithUsage(relay, nil)
}

func (r standIn) finishWithUsage(relay *memberrun.Relay, usage *sampling.Usage) {
	r.t.Helper()
	r.finishWithReply(relay, usage, wire.CommandReplyJson{})
}

func (r standIn) finishWithReply(relay *memberrun.Relay, usage *sampling.Usage, reply wire.CommandReplyJson) {
	r.t.Helper()
	packet := must(memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinish, Finish: memberrun.Finish{
		Usage: usage, Reply: memberrun.MemberReply{Reply: must(json.Marshal(reply))}}}, must(memberrun.Pack(r.t.TempDir()))))
	if err := relay.SendControl(packet); err != nil {
		r.t.Fatal(err)
	}
}

func TestDiagnosticReportsCapacityWaitUntilPlacement(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	runner.lowMemory = true
	runner.claim()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request := f.Request(t, "POST", api.Prefix+"/diagnostics/scenario", nil,
		"Authorization", "Bearer "+f.Token, "Accept", "application/x-ndjson")
	open := func() *http.Response {
		t.Helper()
		response, err := f.Client.Do(request.Clone(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	next := func(stream *bufio.Scanner) map[string]any {
		t.Helper()
		if !stream.Scan() {
			t.Fatalf("missing diagnostic update: %v", stream.Err())
		}
		var row map[string]any
		if err := json.Unmarshal(stream.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	// Reloading the page closes the waiting request.
	first := open()
	if row := next(bufio.NewScanner(first.Body)); row["waiting_for_capacity"] != true {
		t.Fatal(row)
	}
	first.Body.Close()
	until(t, "the diagnostic is cancelled", func() bool {
		return len(diagnostics(t, f, "command.failed")) == 1
	})
	alerts := f.Call(t, "GET", api.Prefix+"/system-alerts", nil).JSON(t)
	assertNoDiagnosticRow(t, alerts["alerts"], "command_failed")

	response := open()
	defer response.Body.Close()
	stream := bufio.NewScanner(response.Body)
	for range 2 { // The LLM and CLI probes each need a placement.
		if row := next(stream); row["waiting_for_capacity"] != true || !f.MemberRuns.Waiting() {
			t.Fatalf("expected a pending diagnostic: %v", row)
		}
		if runner.claim()["work"] == "member" {
			t.Fatal("placed a probe without enough free memory")
		}
		runner.lowMemory = false
		claim := runner.claimMemberRun()
		if row := next(stream); row["waiting_for_capacity"] != false {
			t.Fatalf("still waiting after placement: %v", row)
		}
		relay, _, _ := runner.connect(claim)
		runner.lowMemory = true
		runner.finishWithReply(relay, nil, wire.CommandReplyJson{TextOutput: "OK"})
	}
	result := next(stream)
	if result["ok"] != true {
		t.Fatal(result)
	}
}

func TestManualCommandWaitsForAnEnabledConnectedRunner(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	runner := enrollStandIn(t, s, "fixture-runner")
	if err := s.Service.App.SetRunnerMemberRuns("hub-runner", false); err != nil {
		t.Fatal(err)
	}
	id := receiptID(f)
	response := f.Call(t, "POST", runPath, map[string]any{"command": "functions/get_os_ui_language", "person": member, "request_id": id})
	if response.Status != http.StatusOK {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	receipt := func() map[string]any { return f.Call(t, "GET", api.Prefix+"/commands/runs/"+id, nil).JSON(t) }
	for _, reason := range []string{"no_runner", "runner_offline", "runner_unavailable"} {
		deadline := time.Now().Add(10 * time.Second)
		for {
			state := receipt()
			if state["state"] == "running" && state["wait_reason"] == reason {
				break
			}
			if state["state"] == "finished" || time.Now().After(deadline) {
				t.Fatalf("want %s, got %v", reason, state)
			}
			time.Sleep(5 * time.Millisecond)
		}
		switch reason {
		case "no_runner":
			remoteRunners(t, s)
		case "runner_offline":
			runner.unavailable = true
			if claimed := runner.claim(); claimed["work"] == "member" {
				t.Fatal("given to a machine that can start no microVM")
			}
		}
	}
	runner.unavailable = false
	relay, _, _ := runner.connect(runner.claimMemberRun())
	if state := receipt(); state["wait_reason"] != nil {
		t.Errorf("claimed: %v", state)
	}
	runner.finish(relay)
	if answer := awaitReceipt(t, f, id); answer["status"] != float64(http.StatusOK) {
		t.Fatalf("receipt %v", answer)
	}
}

func TestManualDiskRefusalAndRecovery(t *testing.T) {
	t.Parallel()
	for _, name := range []string{memberruns.HubRunner, "fixture-runner"} {
		t.Run(name, func(t *testing.T) {
			f, s, _ := memberRunFixture(t, nil)
			var runner standIn
			remote := name != memberruns.HubRunner
			if remote {
				remoteRunners(t, s)
				runner = enrollStandIn(t, s, name)
			} else {
				settings := s.Service.App.CISettings()
				limits := settings.Limits()
				limits.MemberCPUs, limits.MemberMemoryMiB = 1, 64
				if err := settings.SetLimits(name, limits); err != nil {
					t.Fatal(err)
				}
			}
			for _, free := range []uint64{52, 64, 80} {
				disk := &ci.Disk{Total: 256 << 30, Available: free << 30, MeasuredAt: time.Now()}
				if remote {
					runner.claimWithDisk(disk)
				} else {
					s.Service.App.SetHubRunner(branvil.HubRunner{MemberDisk: func() *ci.Disk { return disk }})
				}
				id := receiptID(f)
				response := f.Call(t, "POST", runPath, map[string]any{"command": "functions/get_os_ui_language", "person": member, "request_id": id})
				if response.Status != http.StatusOK {
					t.Fatalf("request: %d", response.Status)
				}
				if free == 80 {
					if remote {
						relay, _, _ := runner.connect(runner.claimMemberRun())
						runner.finish(relay)
					}
					if answer := awaitReceipt(t, f, id); answer["status"] != float64(http.StatusOK) {
						t.Fatalf("recovery: %v", answer)
					}
					continue
				}
				result := fmt.Sprint(awaitReceipt(t, f, id))
				for _, part := range []string{name, fmt.Sprintf("%d.00 GiB", free), "64 GiB", "80 GiB"} {
					if !strings.Contains(result, part) {
						t.Fatalf("expected %s in %s", part, result)
					}
				}
			}
		})
	}
}

func TestRemoteManualCommandCompletesWithTheHubDisabled(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	remoteRunners(t, s)
	limits := s.Service.App.CISettings().Limits()
	limits.MemberCPUs, limits.MemberMemoryMiB = 3, 3072
	if err := s.Service.App.CISettings().SetLimits("fixture-runner", limits); err != nil {
		t.Fatal(err)
	}
	runner := enrollStandIn(t, s, "fixture-runner")
	replaceFixtureFile(t, configPath(f, "commands/functions/manual.py"), "async def main(context):\n    return 'ok'\n")
	inputs := commands.InputsOf(f.Data())
	selected, _, err := inputs.Upload("picked.txt", strings.NewReader("selected"))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := inputs.Upload("other.txt", strings.NewReader("other"))
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"functions/manual", "functions/get_os_ui_language"} {
		id := receiptID(f)
		response := f.Call(t, "POST", runPath, map[string]any{"command": cmd, "input_ids": []string{selected}, "person": member, "request_id": id})
		if response.Status != http.StatusOK {
			t.Fatalf("%d %s", response.Status, response.Body)
		}
		claim := runner.claimMemberRun()
		relay, plan, files := runner.connect(claim)
		if plan.CPUs != 3 || plan.MemoryMiB != 3072 {
			t.Fatalf("remote boot %d/%d", plan.CPUs, plan.MemoryMiB)
		}
		root := t.TempDir()
		if err := memberrun.Unpack(files, root, 64<<20); err != nil {
			t.Fatal(err)
		}
		var found, private bool
		for i, m := range plan.Mounts {
			if m.At == plan.Cwd {
				private = m.Source == memberrun.SourcePrivate
			}
			switch filepath.Base(m.At) {
			case other:
				t.Fatal("unselected input sent")
			case selected:
				found = m.Source == memberrun.SourceReadOnly && string(must(os.ReadFile(filepath.Join(root, strconv.Itoa(i), "picked.txt")))) == "selected"
			}
		}
		if !found || private != (cmd == "functions/get_os_ui_language") {
			t.Fatalf("%s input=%t private=%t", cmd, found, private)
		}
		runner.finish(relay)
		if answer := awaitReceipt(t, f, id); answer["status"] != float64(http.StatusOK) {
			t.Fatalf("receipt %v", answer)
		}
		if record := finished(t, f, claim["id"].(string)); record.Attributes["runner"] != "fixture-runner" {
			t.Errorf("placement %v", record.Attributes)
		}
	}
}

func TestRemoteServiceRunsWithTheHubDisabled(t *testing.T) {
	for _, kind := range []string{"chat", "functions/talk_as hello"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f, s, _ := memberRunFixture(t, nil)
			remoteRunners(t, s)
			runner := enrollStandIn(t, s, "fixture-runner")
			if kind == "chat" {
				configureChat(t, f, "local")
				replaceFixtureFile(t, chatChannel(f), chatMessage("M1", "M1", "@local-"+member+" can you look?"))
			} else {
				setRoutine(t, f, kind, 3)
			}
			f.RunService(t)
			claim := runner.claimMemberRun()
			relay, _, _ := runner.connect(claim)
			runner.finish(relay)
			if record := finished(t, f, claim["id"].(string)); record.WorkKind != kind || record.Attributes["runner"] != "fixture-runner" {
				t.Errorf("run %s on %v", record.WorkKind, record.Attributes["runner"])
			}
		})
	}
}

func TestHubSharesWorkspaceWithSeparateCheckoutsAndPrivateItemlessClones(t *testing.T) {
	t.Parallel()
	type launch struct {
		facts                           wire.CommandFactsJson
		runner, slot, folder, workspace string
		mounted                         bool
	}
	started := make(chan launch, 3)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	f, host, path := memberRunFixture(t, func(ctx context.Context, entry environment.Entry) (wire.CommandReplyJson, error) {
		facts, err := envtest.Facts(entry)
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		runner, slot, _ := entry.Processes.Location()
		if entry.Boot.CPUs != 1 || entry.Boot.MemoryMiB != 64 {
			t.Errorf("Hub boot %d/%d", entry.Boot.CPUs, entry.Boot.MemoryMiB)
		}
		if entry.Slots != 2 {
			t.Errorf("shared VM slots %d", entry.Slots)
		}
		view := launch{facts: facts, runner: runner, slot: slot, workspace: entry.WorkspaceKey}
		for _, mount := range entry.Boot.Mounts {
			if mount.QuotaMiB == environment.WorkDiskMiB {
				view.folder, view.mounted = mount.Folder, true
				break
			}
		}
		started <- view
		select {
		case <-ctx.Done():
			return wire.CommandReplyJson{}, ctx.Err()
		case <-release:
		}
		if facts.WorkKind != "ticket" {
			return wire.CommandReplyJson{}, nil
		}
		if err := hostMember(ctx, entry, "Checked the ticket.", "ticket", "comment", "--url", facts.WorkIdentity); err != nil {
			return wire.CommandReplyJson{}, err
		}
		return wire.CommandReplyJson{}, hostMember(ctx, entry, "Done.", "task", "complete", "--status", "done")
	})
	t.Cleanup(unblock)
	replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"), "dns: {nameservers: [192.0.2.53]}\n")
	replaceFixtureFile(t, configPath(f, "commands/itemless.md"), "---\nbrain: none\n---\n")
	settings := host.Service.App.CISettings()
	limits, _ := settings.RunnerLimits(memberruns.HubRunner)
	limits.MaxMemberRuns, limits.MemberCPUs, limits.MemberMemoryMiB, limits.MemoryReservePercent = 2, 1, 64, 0
	if err := settings.SetLimits(memberruns.HubRunner, limits); err != nil {
		t.Fatal(err)
	}
	first := readyFixtureTicket(t, host, path, "First checkout")
	second := readyFixtureTicket(t, host, path, "Second checkout")
	setRoutine(t, f, patrol, 1)
	hubRunner := enrollStandIn(t, host, memberruns.HubRunner)
	f.RunService(t)
	next := func() launch {
		t.Helper()
		var view launch
		until(t, "the next Hub guest starts", func() bool {
			select {
			case view = <-started:
				return true
			default:
				hubRunner.claim()
				return false
			}
		})
		if view.runner != memberruns.HubRunner || view.facts.PersonID != member || view.facts.Access.ReadOnly || !view.mounted {
			t.Fatalf("expected a writable Hub launch with a clone mount: %+v", view)
		}
		return view
	}
	a, b := next(), next()
	if a.workspace == "" || a.workspace != b.workspace {
		t.Fatal("two works from one workspace selected different boots")
	}
	var placements map[string]struct {
		Subject string `json:"subject"`
		Slot    string `json:"slot"`
	}
	if err := json.Unmarshal(must(os.ReadFile(filepath.Join(f.Data(), memberruns.PlacementsFile))), &placements); err != nil {
		t.Fatal(err)
	}
	slots := map[string]string{}
	for _, placement := range placements {
		slots[placement.Subject] = placement.Slot
	}
	if len(slots) != 2 || slots[first] == "" || slots[second] == "" || slots[first] == slots[second] {
		t.Fatalf("expected two distinct Hub checkout slots: %v", slots)
	}
	seen := map[string]bool{}
	for _, view := range []launch{a, b} {
		subject := view.facts.WorkIdentity
		if slot := slots[subject]; slot == "" || view.slot != slot || view.folder != environment.CheckoutFolder(slot) || seen[subject] {
			t.Fatalf("launch did not mount its assigned checkout folder: %+v, slots %v", view, slots)
		}
		seen[subject] = true
	}
	unblock()
	for _, run := range []launch{a, b} {
		if record := finished(t, f, run.facts.RunID); record.Status != observability.Succeeded {
			t.Fatalf("ticket run ended %s", record.Status)
		}
	}
	stopScheduler(t, f, false)

	response := make(chan servertest.Response, 1)
	go func() {
		response <- f.Call(t, "POST", runPath, map[string]any{"command": "itemless", "person": member})
	}()
	if view := next(); view.folder != "" {
		t.Fatalf("itemless command mounted a persistent checkout: %+v", view)
	}
	if got := <-response; got.Status != http.StatusOK {
		t.Fatalf("itemless command: %d %s", got.Status, got.Body)
	}
}

func TestRunnerDecisionReplay(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	configureChat(t, f, "local")
	replaceFixtureFile(t, chatChannel(f), chatMessage("M1", "M1", "@local-"+member+" can you look?"))
	f.RunService(t)
	claim := runner.claimMemberRun()
	relay, plan, _ := runner.connect(claim)
	var entry environment.Entry
	entry.Process.Env = map[string]string{}
	for _, pair := range plan.Env {
		entry.Process.Env[pair[0]] = pair[1]
	}
	endpoint := must(url.Parse(entry.Process.Env["GUILDBOTICS_HOST_URL"]))
	port := must(strconv.ParseUint(endpoint.Port(), 10, 16))
	ln := must(net.Listen("tcp", "127.0.0.1:0"))
	go relay.Listen(ln, uint16(port))
	endpoint.Host = ln.Addr().String()
	entry.Process.Env["GUILDBOTICS_HOST_URL"] = endpoint.String()
	const id = "abc0123456789defabc0123456789def"
	state := map[string]any{"service": "local", "thread_context_complete": true, "thread_context": "private input"}
	payload := map[string]any{"evaluation_id": id, "question_version": "chat-6", "selection": map[string]any{"route": "agent", "reason": "direct"}, "input": map[string]any{"state": state}}
	if status, _, err := hostCall(t.Context(), entry, "required_io", map[string]any{"record_id": id, "payload": payload}); status != 200 || err != nil {
		t.Fatalf("record %d %v", status, err)
	}
	runner.finish(relay)
	record := finished(t, f, claim["id"].(string))
	path := api.Prefix + "/diagnostics/decisions"
	list := f.Call(t, "GET", path+"?route=agent&person_id="+member+"&source="+record.Source+"&since=2020-01-01T00:00:00Z", nil)
	if list.Status != 200 || !bytes.Contains(list.Body, []byte(id)) || bytes.Contains(list.Body, []byte("private input")) {
		t.Fatalf("list %s", list.Body)
	}
	if r := f.Call(t, "GET", path+"?source=manual", nil); r.Status != 200 || bytes.Contains(r.Body, []byte(id)) {
		t.Fatal("source filter")
	}
	replay := f.Call(t, "GET", path+"/export?evaluation_id="+id, nil).JSON(t)
	var want map[string]any
	data := must(os.ReadFile("../../../../tests/scripts/decision-export.json"))
	if err := json.Unmarshal(data, &want); err != nil || !reflect.DeepEqual(replay, want) {
		t.Fatalf("replay differs from the script fixture: %v", err)
	}
}

func TestOwnerStopsRemoteMemberRun(t *testing.T) {
	t.Parallel()
	f, s, path := memberRunFixture(t, nil)
	remoteRunners(t, s)
	if err := s.Service.App.CISettings().SetMemberRunsEnabled("third-runner", true); err != nil {
		t.Fatal(err)
	}
	ticket := readyFixtureTicket(t, s, path, "Remote work")
	otherPatrolTickets(t, f, s, path)
	f.RunService(t)
	var runner standIn
	var relay *memberrun.Relay
	var id string
	var others []string
	incoming := make(chan []byte, 16)
	for _, name := range []string{"fixture-runner", "other-runner", "third-runner"} {
		remote := enrollStandIn(t, s, name)
		claim := remote.claimMemberRun()
		run := claim["id"].(string)
		if must(observability.OpenRunStore(f.Workspace()).Read(run)).WorkIdentity["ticket_url"] == ticket {
			runner, id = remote, run
			relay, _, _ = runner.connectStream(claim, incoming)
		} else {
			remote.connect(claim)
			others = append(others, run)
		}
	}
	if r := f.Call(t, "POST", api.Prefix+"/members/runs/"+id+"/stop", nil); r.Status != 200 {
		t.Fatalf("stop: %d %s", r.Status, r.Body)
	}
	select {
	case packet := <-incoming:
		control, _, err := memberrun.Decode(packet)
		if err != nil || control.Kind != memberrun.ControlStop {
			t.Fatalf("stop: %v %v", control.Kind, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no remote stop")
	}
	runner.finish(relay)
	if record := finished(t, f, id); record.Status != observability.Cancelled || record.Attributes["cancelled_by"] != "owner" {
		t.Fatal(record.Status)
	}
	assertOtherRuns(t, f, others)
}

func TestOwnerStopsBeforePlacement(t *testing.T) {
	t.Parallel()
	f, s, path := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	readyFixtureTicket(t, s, path, "Queued work")
	setRoutine(t, f, patrol, 3)
	f.RunService(t)
	id := firstRun(t, f)
	until(t, "waiting for placement", func() bool {
		rows := f.Call(t, "GET", api.Prefix+"/members/status", nil).JSON(t)["active_works"].([]any)
		return len(rows) == 1 && rows[0].(map[string]any)["waiting_for_capacity"] == true
	})
	if r := f.Call(t, "POST", api.Prefix+"/members/runs/"+id+"/stop", nil); r.Status != 200 {
		t.Fatal(r.Status)
	}
	record := finished(t, f, id)
	checkUnplaced(t, record)
	if record.Status != observability.Cancelled || runner.claim()["work"] == "member" {
		t.Fatal("cancelled work was placed")
	}
}

func TestMemberRunResourcesInJournalAndTrace(t *testing.T) {
	for _, name := range []string{"hub", "remote", "remote_over_limit", "unavailable"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cpus, memory := uint8(1), uint32(64)
			cpuMs, peak, duration := uint64(321), uint64(52), uint64(456)
			if name == "remote" {
				cpus, memory = 2, 4096
				cpuMs, peak, duration = 1030, 1981, 1000
			}
			usage := sampling.Usage{CPUMs: &cpuMs, GuestPeakMemoryMiB: &peak, DurationMs: &duration}
			want := map[string]any{"cpus": float64(cpus), "memory_mib": float64(memory), "cpu_ms": float64(cpuMs), "guest_peak_memory_mib": float64(peak), "duration_ms": float64(duration)}
			remote := name == "remote" || name == "remote_over_limit"
			if name == "remote_over_limit" {
				usage.GuestPeakMemoryMiB = new(uint64(65))
				want["guest_peak_memory_mib"] = nil
			}
			if name == "unavailable" {
				usage.CPUMs, usage.GuestPeakMemoryMiB = nil, nil
				want["cpu_ms"], want["guest_peak_memory_mib"] = nil, nil
			}
			f, s, _ := memberRunFixture(t, func(_ context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
				*e.Usage = usage
				return wire.CommandReplyJson{}, nil
			})
			replaceFixtureFile(t, configPath(f, "intelligences/agent_environment.yml"), "dns: {nameservers: [192.0.2.53]}\n")
			runnerName := memberruns.HubRunner
			if remote {
				remoteRunners(t, s)
				runnerName = "fixture-runner"
			}
			settings := s.Service.App.CISettings()
			want["runner"] = runnerName
			limits, _ := settings.RunnerLimits(runnerName)
			limits.MemberCPUs, limits.MemberMemoryMiB = cpus, memory
			if err := settings.SetLimits(runnerName, limits); err != nil {
				t.Fatal(err)
			}
			id := receiptID(f)
			response := f.Call(t, "POST", runPath, map[string]any{"command": "functions/get_os_ui_language", "person": member, "request_id": id})
			if response.Status != http.StatusOK {
				t.Fatalf("%d %s", response.Status, response.Body)
			}
			if remote {
				runner := enrollStandIn(t, s, "fixture-runner")
				relay, _, _ := runner.connect(runner.claimMemberRun())
				runner.finishWithUsage(relay, &usage)
			}
			if answer := awaitReceipt(t, f, id); answer["status"] != float64(http.StatusOK) {
				t.Fatalf("receipt %v", answer)
			}
			run := finished(t, f, firstRun(t, f))
			var got map[string]any
			if err := json.Unmarshal([]byte(run.Attributes["resources"]), &got); err != nil || !reflect.DeepEqual(got, want) || run.Status != observability.Succeeded {
				t.Fatalf("journal %s %v: %v", run.Status, run.Attributes, err)
			}
			if name == "remote" {
				if err := workspace.Register(f.Data(), f.Workspace()); err != nil {
					t.Fatal(err)
				}
				runs := observability.OpenRunStore(f.Workspace())
				writes := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())
				if err := writes.Transaction(func(w *base.Writer) error {
					for _, sample := range []struct {
						id, runner string
						state      observability.RunState
					}{
						{"failed", runnerName, observability.Failed}, {"elsewhere", "other-runner", observability.Succeeded},
					} {
						record := observability.RunRecord{RunID: sample.id, WorkKind: "manual", ExecutionMode: observability.Autonomous, MemberID: member, DeviceID: "device", StartedAt: run.StartedAt, Status: observability.Running}
						if _, err := runs.Start(w, record, observability.Redactor{}); err != nil {
							return err
						}
						res := sampling.Resources{Runner: sample.runner, CPUs: limits.MemberCPUs, MemoryMiB: limits.MemberMemoryMiB, Usage: usage}
						res.CPUMs = new(uint64(2000))
						if _, err := runs.Finish(w, sample.id, observability.RunFinish{State: sample.state, Now: *run.FinishedAt, Resources: &res}, observability.Redactor{}); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				preview := func(l ci.JobLimits, enabled bool) branviltest.J {
					return s.Want(http.StatusOK, "POST", "/admin/ci/runners/fixture-runner/capacity", branviltest.OwnerToken, map[string]any{"limits": l, "ci_enabled": enabled, "member_runs_enabled": true})
				}
				limits.MaxCPUs, limits.MaxMemoryMiB, limits.MaxJobs = 1, 3072, 1
				limits.MemoryReservePercent, limits.MaxMemberRuns = 20, 1
				v := preview(limits, false)
				if v.N("full", "max_member_runs") != 3 || v.N("spare", "max_member_runs") != 2 || v.N("estimated_memory_mib") != 4096 {
					t.Errorf("member runs only: %v", v)
				}
				v = preview(limits, true)
				for _, field := range []string{"cpu", "memory"} {
					changed := limits
					if field == "cpu" {
						changed.MemberCPUs++
					} else {
						changed.MemberMemoryMiB++
					}
					result := preview(changed, true)
					if !result.B("members", "cpu_fallback") || !result.B("members", "memory_fallback") {
						t.Errorf("%s: %v", field, result)
					}
				}
				wantCPU := 1 + float64(*usage.CPUMs)/float64(*usage.DurationMs)
				if v.At("members", "cpu_fallback").V != false || !v.B("members", "memory_fallback") ||
					v.N("estimated_memory_mib") != 7168 || v.N("estimated_cpus") != wantCPU || v.N("full", "max_jobs") != 2 {
					t.Fatal(v)
				}
			}
			for _, event := range diagnosticTrace(t, f, run.RunID) {
				if event["type"] == "command.resources" {
					if !reflect.DeepEqual(event["payload"].(map[string]any)["resources"], want) {
						t.Fatalf("trace %v", event)
					}
					return
				}
			}
			t.Fatal("missing command.resources")
		})
	}
}

func TestRemoteFailureKeepsMaskedBootLogs(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	setRoutine(t, f, "functions/talk_as topic=private-input limit=3 a", 3)
	f.RunService(t)
	claim := runner.claimMemberRun()
	relay, _, _ := runner.connect(claim)
	packet := must(memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinish, Finish: memberrun.Finish{
		Reply:    memberrun.MemberReply{Failure: &memberrun.RemoteFailure{Runtime: true, Text: "boot failed for private-input"}},
		BootLogs: map[string]string{"runtime.log": "config-3.yml /tmp/a/file 13 prefix_private-input_suffix limit=3"},
	}}, nil))
	if err := relay.SendControl(packet); err != nil {
		t.Fatal(err)
	}
	id := claim["id"].(string)
	if run := finished(t, f, id); run.Status != observability.Failed {
		t.Fatal(run.Status)
	}
	stopScheduler(t, f, false)
	fact := must(observability.NewRecorder(nil).Diagnostics(f.Workspace()).Event(id, "command.failed"))
	if payload, _ := fact["payload"].(map[string]any); payload["message"] != "boot failed for ***\nruntime.log:\nconfig-3.yml /tmp/a/file 13 prefix_***_suffix ***" {
		t.Errorf("remote failure: %v", payload)
	}
}

func TestIncompatibleRunnerWithMoreSlotsDoesNotBlockMemberWork(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	remoteRunners(t, s)
	current := enrollStandIn(t, s, "fixture-runner")
	old := enrollStandIn(t, s, "other-runner")
	old.obsolete = true
	limits := s.Service.App.CISettings().Limits()
	limits.MaxMemberRuns++
	if err := s.Service.App.CISettings().SetLimits("other-runner", limits); err != nil {
		t.Fatal(err)
	}
	id := receiptID(f)
	if res := f.Call(t, "POST", runPath, map[string]any{"command": "functions/get_os_ui_language", "person": member, "request_id": id}); res.Status != http.StatusOK {
		t.Fatalf("manual command: %d", res.Status)
	}
	until(t, "queued member run", f.MemberRuns.Waiting)
	if got := old.claim()["work"]; got != "idle" {
		t.Fatalf("incompatible runner received %v, want idle", got)
	}
	work := current.claim()
	if work["work"] != "member" {
		t.Fatal("compatible runner could not take the waiting command")
	}
	relay, _, _ := current.connect(work["claim"].(map[string]any))
	current.finish(relay)
	if answer := awaitReceipt(t, f, id); answer["status"] != float64(http.StatusOK) {
		t.Fatalf("receipt %v", answer)
	}
}

func TestRemoteMemberRunLeavesTheCISlotAvailable(t *testing.T) {
	t.Parallel()
	f, s, _ := memberRunFixture(t, nil)
	remoteRunners(t, s)
	runner := enrollStandIn(t, s, "fixture-runner")
	replaceFixtureFile(t, configPath(f, "commands/functions/manual.py"), "async def main(context):\n    return 'ok'\n")
	id := receiptID(f)
	if res := f.Call(t, "POST", runPath, map[string]any{"command": "functions/manual", "person": member, "request_id": id}); res.Status != 200 {
		t.Fatalf("manual command: %d", res.Status)
	}
	relay, _, _ := runner.connect(runner.claimMemberRun())
	dir := t.TempDir()
	must(branviltest.Git(t, dir, "init", "-q", "-b", "main"))
	if err := os.WriteFile(filepath.Join(dir, ".guildbotics-ci.toml"), []byte(branviltest.Pipeline("check", "next")), 0600); err != nil {
		t.Fatal(err)
	}
	must(branviltest.Git(t, dir, "add", "."))
	must(branviltest.Git(t, dir, "commit", "-qm", "pipeline"))
	if out, err := branviltest.GitHTTP(t, dir, "owner", s.FixtureToken("owner", "push"), "push", s.URL+"/git/testing/demo.git", "main"); err != nil {
		t.Fatalf("push: %v %s", err, out)
	}
	worker := branviltest.RunnerAt(t, s.URL, runner.token)
	job := worker.NextClaim()
	if job.S("job", "name") != "check" || worker.Claim() != nil {
		t.Fatal("expected one CI slot alongside the member run")
	}
	if status, _ := worker.Finish(job, "success"); status != 200 {
		t.Fatalf("finish: %d", status)
	}
	runner.finish(relay)
	if answer := awaitReceipt(t, f, id); answer["status"] != float64(http.StatusOK) {
		t.Fatalf("receipt %v", answer)
	}
}
