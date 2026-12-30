package memberruns

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/ops/membergit"
)

// opened is a Hub that keeps its placements in a directory of its own.
func opened(t *testing.T) *Hub {
	t.Helper()
	h, err := Open(filepath.Join(t.TempDir(), "placements.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// claimHub has the Hub take work as it polls for its own capacity.
func claimHub(h *Hub, machine ci.Machine, limits ci.JobLimits) {
	h.FillLocalCapacity(&branvil.MemberRunCapacity{HubEnabled: true, HubMachine: &machine, Limits: limits})
}

// named is a snapshot every runner knows under one name.
func named(name string) Snapshot {
	return NewSnapshot(nil, func(string, string) []string { return []string{name} })
}

func work(id, key string) *Work {
	return WithCheckout(id, Checkout{Key: key, Repository: "example", Subject: key, Snapshot: named("recipe")})
}

func machine() ci.Machine {
	return ci.Machine{LogicalCPUs: 4, TotalMemoryMiB: 16000, AvailableMemoryMiB: 16000}
}

func defaultLimits() ci.JobLimits {
	config := ci.DefaultExecutorConfig()
	return config.Limits()
}

func report(limits ci.JobLimits) ci.RunnerReport {
	m := machine()
	return ci.RunnerReport{Version: base.BuildVersion(), MaxJobs: limits.MaxJobs, Architecture: "test", Executor: "test",
		ExecutorState: ci.ExecutorReady, Accept: true, Machine: &m,
		MemberRuns: &ci.MemberInventory{Snapshots: []string{"recipe"}, Checkouts: []string{"cached"}}}
}

// clone is report with a machine and an inventory of its own.
func clone(r ci.RunnerReport) ci.RunnerReport {
	if r.Machine != nil {
		m := *r.Machine
		r.Machine = &m
	}
	if r.MemberRuns != nil {
		inventory := *r.MemberRuns
		inventory.Snapshots = slices.Clone(inventory.Snapshots)
		inventory.Checkouts = slices.Clone(inventory.Checkouts)
		r.MemberRuns = &inventory
	}
	r.Images = slices.Clone(r.Images)
	return r
}

type remoteRunner struct {
	name   string
	report ci.RunnerReport
	ci     ci.Usage
}

func capacity(limits ci.JobLimits, hubEnabled bool, remote ...remoteRunner) *branvil.MemberRunCapacity {
	c := &branvil.MemberRunCapacity{HubEnabled: hubEnabled, Limits: limits}
	if hubEnabled {
		m := machine()
		c.HubMachine = &m
	}
	for _, runner := range remote {
		var total *ci.Usage
		if runner.report.Machine != nil {
			usage := ci.Capacity(runner.report.Machine, limits)
			total = &usage
		}
		offered := branvil.RemoteMemberCapacity{Name: runner.name, Allocation: limits.MemberAllocation(), Total: total, Unavailable: !runner.report.CanRun()}
		if inventory := runner.report.MemberRuns; inventory != nil && len(inventory.Snapshots) > 0 && !offered.Unavailable {
			offered.Ready = &branvil.RemoteMemberReady{Report: clone(runner.report), Limits: limits, CI: runner.ci}
		}
		c.Remote = append(c.Remote, offered)
	}
	return c
}

// claim claims as a free runner holding the default snapshot.
func (h *Hub) claim(runner string, limits ci.JobLimits) *ci.MemberClaim {
	r := report(limits)
	work := h.RemoteClaim(runner, &r, capacity(limits, false, remoteRunner{runner, r, ci.Usage{}}))
	if work == nil || work.Work != ci.WorkMember {
		return nil
	}
	return work.Claim
}

func (h *Hub) hubWith(capacity *branvil.MemberRunCapacity) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := machine()
	h.assign(HubRunner, &m, capacity)
}

func (h *Hub) keepOf(name string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.keep(name)
}

// received is the wait's answer, if it has one.
func received(w *Wait) (Admission, bool) {
	select {
	case admission := <-w.Placement:
		return admission, true
	default:
		return Admission{}, false
	}
}

// placedOn is the machine the wait was placed on; "" for none yet.
func placedOn(t *testing.T, w *Wait) string {
	t.Helper()
	admission, ok := received(w)
	if !ok {
		return ""
	}
	if admission.Err != nil {
		t.Fatalf("refused: %v", admission.Err)
	}
	return admission.Placement.Runner()
}

func TestSeparateMemberSlots(t *testing.T) {
	for _, runner := range []string{HubRunner, "remote"} {
		h := opened(t)
		limits := defaultLimits()
		limits.MaxMemberRuns = 2
		r := report(limits)
		r.RunningJobs = 1
		active := ci.Usage{Slots: 1, MemoryMiB: 1000}
		c := capacity(limits, true)
		c.CI = active
		c.HubMachine = r.Machine
		if runner != HubRunner {
			c = capacity(limits, false, remoteRunner{runner, r, active})
		}
		for i := range 3 {
			id := fmt.Sprint(i)
			wait := h.Enqueue(work(id, id))
			if runner == HubRunner {
				h.FillLocalCapacity(c)
			} else {
				h.RemoteClaim(runner, &r, c)
			}
			if got := placedOn(t, wait); (got == runner) != (i < 2) {
				t.Fatalf("%s run %d: %s", runner, i, got)
			}
		}
	}
}
func TestHubTakesOnlyOverflowAndHubOnlyWorkWhenItPollsFirst(t *testing.T) {
	h := opened(t)
	remoteLimits := defaultLimits()
	remoteLimits.MaxMemberRuns = 1
	r := report(remoteLimits)
	candidates := capacity(remoteLimits, true, remoteRunner{"runner", r, ci.Usage{}})
	candidates.Limits.MaxMemberRuns = 2

	first := h.Enqueue(work("first", "first"))
	overflow := h.Enqueue(work("overflow", "overflow"))
	manual := h.Enqueue(HubOnly())

	h.hubWith(candidates)
	if got := placedOn(t, first); got != "" {
		t.Fatalf("the first run went to %s", got)
	}
	if got := placedOn(t, overflow); got != HubRunner {
		t.Fatalf("the overflow went to %q", got)
	}
	h.hubWith(candidates)
	if got := placedOn(t, manual); got != HubRunner {
		t.Fatalf("the Hub-only run went to %q", got)
	}
	h.RemoteClaim("runner", &r, candidates)
	if got := placedOn(t, first); got != "runner" {
		t.Fatalf("the first run went to %q", got)
	}
}

func TestHubOnlyWorkDoesNotWaitForOrChangeACheckout(t *testing.T) {
	limits := defaultLimits()
	limits.MaxMemberRuns = 2
	for _, runner := range []string{"runner", HubRunner} {
		for _, running := range []bool{false, true} {
			h := opened(t)
			original := h.Enqueue(work("original", "work"))
			if runner == HubRunner {
				claimHub(h, machine(), limits)
			} else if h.claim(runner, limits) == nil {
				t.Fatal("the runner took nothing")
			}
			if !running {
				original.Registration.Release()
			}
			h.mu.Lock()
			h.locations["work"].Slot = "reused-slot"
			h.locations["work"].lostCheckout = true
			h.mu.Unlock()
			checkLocation := func() {
				t.Helper()
				h.mu.Lock()
				defer h.mu.Unlock()
				place := h.locations["work"]
				if len(h.locations) != 1 || place.Runner != runner || place.Slot != "reused-slot" ||
					place.running != running || !place.waitingSince.IsZero() || !place.lostCheckout {
					t.Fatalf("%s (running=%v): %+v", runner, running, place)
				}
			}
			hubSlots := h.Usage(HubRunner, nil).Slots
			diagnostic := h.Enqueue(HubOnly())

			claimHub(h, machine(), limits)
			admission, ok := received(diagnostic)
			if !ok || admission.Err != nil || admission.Placement.Lease() != nil || admission.Placement.Checkout() != "" {
				t.Fatalf("Hub-only work must start beside the checkout on %s (running=%v): %+v", runner, running, admission)
			}
			if diagnostic.Registration.LostCheckout() {
				t.Fatal("Hub-only work lost a checkout")
			}
			if got := h.Usage(HubRunner, nil).Slots; got != hubSlots+1 {
				t.Fatalf("the Hub holds %d slots", got)
			}
			checkLocation()

			diagnostic.Registration.Release()
			if got := h.Usage(HubRunner, nil).Slots; got != hubSlots {
				t.Fatalf("the Hub holds %d slots", got)
			}
			if (h.Lease("original") != nil) != (runner != HubRunner && running) {
				t.Fatal("the original run's lease changed")
			}
			checkLocation()
		}
	}
}

func TestAnIdleCheckoutOutranksAColdRunnerAndTheRunnerWinsAnIdleTie(t *testing.T) {
	limits := defaultLimits()
	for _, row := range []struct {
		hubIdle, remoteIdle bool
		expected            string
	}{
		{false, false, "runner"},
		{false, true, "runner"},
		{true, false, HubRunner},
		{true, true, "runner"},
	} {
		h := opened(t)
		r := report(limits)
		if row.hubIdle {
			run := h.Enqueue(work("hub-old", "hub-old"))
			claimHub(h, machine(), limits)
			run.Registration.Release()
			h.CloseSubject("hub-old")
		}
		if row.remoteIdle {
			old := h.Enqueue(work("runner-old", "runner-old"))
			if h.claim("runner", limits) == nil {
				t.Fatal("the runner took nothing")
			}
			old.Registration.Release()
			h.CloseSubject("runner-old")
			r.MemberRuns.Checkouts = append(r.MemberRuns.Checkouts, "runner-old")
		}
		candidates := capacity(limits, true, remoteRunner{"runner", r, ci.Usage{}})
		next := h.Enqueue(work("next", "next"))
		claim := func(place string) (Placement, bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			m := machine()
			return h.assign(place, &m, candidates)
		}
		other := HubRunner
		if row.expected == HubRunner {
			other = "runner"
		}
		if _, ok := claim(other); ok {
			t.Fatalf("%+v: %s took the run", row, other)
		}
		assigned, ok := claim(row.expected)
		if !ok {
			t.Fatalf("%+v: %s took nothing", row, row.expected)
		}
		if got := placedOn(t, next); got != row.expected {
			t.Fatalf("%+v: placed on %q", row, got)
		}
		if row.remoteIdle {
			if assigned.Lease() == nil || assigned.Lease().Slot() != "runner-old" {
				t.Fatalf("%+v: %+v", row, assigned)
			}
		}
	}
}

func TestRemoteTiesPreferTheMostFreeSlotsThenTheFirstPoll(t *testing.T) {
	limits := defaultLimits()
	limits.MaxMemberRuns = 2
	busy := ci.Usage{Slots: 1}
	for _, row := range []struct {
		left, right ci.Usage
		winner      string
	}{
		{busy, ci.Usage{}, "second"},
		{ci.Usage{}, ci.Usage{}, "first"},
	} {
		h := opened(t)
		r := report(limits)
		candidates := capacity(limits, false, remoteRunner{"second", r, row.right}, remoteRunner{"first", r, row.left})
		candidates.Remote[1].Ready.Limits.MaxMemberRuns -= uint32(row.left.Slots)
		run := h.Enqueue(work("job", "job"))
		claim := func(runner string) ci.WorkKind { return h.RemoteClaim(runner, &r, candidates).Work }
		first := claim("first")
		if row.winner == "second" {
			if first != ci.WorkIdle || claim("second") != ci.WorkMember {
				t.Fatalf("%+v: the second runner did not take the run", row)
			}
		} else if first != ci.WorkMember {
			t.Fatalf("%+v: the first runner did not take the run", row)
		}
		if got := placedOn(t, run); got != row.winner {
			t.Fatalf("%+v: placed on %q", row, got)
		}
	}
}

func TestDisconnectedAndRestartedRunnersReuseAReportedClosedCheckout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "placements.json")
		h, err := Open(file, nil)
		if err != nil {
			t.Fatal(err)
		}
		limits := defaultLimits()
		r := report(limits)
		h.mu.Lock()
		for _, place := range [][2]string{{"missing", "example"}, {"one", "example"}, {"two", "example"}, {"other", "other"}} {
			subject := place[0]
			h.locations[place[0]] = &location{Runner: "runner", Slot: place[0], Repository: place[1], Subject: &subject, Closed: true}
		}
		h.runnerSeen["runner"] = time.Now()
		h.save()
		h.mu.Unlock()

		time.Sleep((ci.MemberLeaseSecs + 1) * time.Second)
		r.MemberRuns.Checkouts = []string{"one", "two", "other"}
		observe := func(h *Hub) {
			t.Helper()
			work := h.RemoteClaim("runner", &r, nil)
			if work == nil || work.Work != ci.WorkIdle || !slices.Equal(work.Keep, []string{"one", "other"}) {
				t.Fatalf("expected an idle report keeping one and other: %+v", work)
			}
		}
		observe(h)
		h, err = Open(file, nil)
		if err != nil {
			t.Fatal(err)
		}
		observe(h)
		next := h.Enqueue(work("next", "next"))
		h.RemoteClaim("runner", &r, capacity(limits, false, remoteRunner{"runner", r, ci.Usage{}}))
		admission, ok := received(next)
		if !ok || admission.Placement.Lease() == nil || admission.Placement.Lease().Slot() != "one" {
			t.Fatalf("the runner must reuse a checkout: %+v", admission)
		}
	})
}

// The login a machine told of stands only while the machine is there.
func TestAMachineThatWentAwayNoLongerTellsOfItsLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, pkg := t.TempDir(), filepath.Join("..", "..", "..", "..", "..", "guildbotics")
		choicetest.Choose(t, data, pkg, environment.ClaudeTool, "runner")
		h, err := Open(filepath.Join(data, "placements.json"), nil)
		if err != nil {
			t.Fatal(err)
		}
		r := report(defaultLimits())
		r.MemberRuns.Claude = &ci.ClaudeLogin{Contract: "claude-ai", State: string(environment.ClaudeReady), ID: "one", Disk: "disk"}
		h.RemoteClaim("runner", &r, nil)
		for _, want := range []environment.ClaudeState{environment.ClaudeReady, ""} {
			machines, err := h.ClaudeMachines(data, pkg, false)
			if err != nil || !slices.Contains(machines, environment.ClaudeMachine{Machine: "runner", State: want}) {
				t.Errorf("want %q: %v %v", want, machines, err)
			}
			time.Sleep((ci.MemberLeaseSecs + 1) * time.Second)
		}
		// It is back, but tells nothing of member runs.
		h.RemoteClaim("runner", &r, nil)
		r.MemberRuns = nil
		h.RemoteClaim("runner", &r, nil)
		if machines, err := h.ClaudeMachines(data, pkg, false); err != nil || !slices.Contains(machines, environment.ClaudeMachine{Machine: "runner"}) {
			t.Errorf("without member runs: %v %v", machines, err)
		}
	})
}

// Work waits for a chosen machine that is away, whatever it last told of its
// login, and for its environment; what the machine tells once it is back
// decides: of the environment this work needs, not of another one.
func TestClaudeWorkWaitsForAMachineThatIsAwayOrPreparing(t *testing.T) {
	t.Parallel()
	data, pkg := t.TempDir(), filepath.Join("..", "..", "..", "..", "..", "guildbotics")
	choicetest.Choose(t, data, pkg, environment.ClaudeTool, "runner")
	limits := defaultLimits()
	failed := &ci.PreparationState{State: ci.PreparationFailed, Reason: ci.FailureSnapshot}
	digest := "sha256:" + strings.Repeat("a", 64)
	image := config.BaseImage{Reference: "example/agent:dev", Digests: map[string]string{"amd64": digest}}
	both, declared, common := []string{"claude", "claude@" + digest}, []string{"claude@" + digest}, []string{"claude"}
	for _, back := range []struct {
		state       environment.ClaudeState
		snapshots   []string
		preparation *ci.PreparationState
		// unusable is a login the last work could not use.
		unusable, refused bool
	}{
		{environment.ClaudeReady, both, nil, false, false},
		{environment.ClaudeSignedOut, both, nil, false, true},
		{environment.ClaudePreparing, nil, failed, false, true},
		{environment.ClaudeReady, common, failed, false, true},
		{environment.ClaudePreparing, declared, failed, false, false},
		{environment.ClaudePreparing, declared, failed, true, true},
	} {
		h := opened(t)
		var preparation *ci.PreparationState
		var snapshots []string
		tell := func(state environment.ClaudeState, online bool) {
			r := report(limits)
			r.Architecture, r.Images = "amd64", []ci.Image{{Reference: image.Reference, Architecture: "amd64", Digest: digest}}
			r.MemberRuns.Claude = &ci.ClaudeLogin{Contract: "claude-ai", State: string(state), ID: "one", Disk: "disk"}
			r.MemberRuns.Preparation, r.MemberRuns.Snapshots = preparation, snapshots
			offered := capacity(limits, false, remoteRunner{"runner", r, ci.Usage{}})
			offered.Remote[0].Online = online
			if online {
				h.RemoteClaim("runner", &r, offered)
			} else {
				offered.Remote[0].Ready = nil
			}
			h.FillLocalCapacity(offered)
		}
		tell(environment.ClaudeSignedOut, true)
		w := work("asked", "asked")
		w.claude = &claudeWork{data: data, pkg: pkg, contract: "claude-ai"}
		w.checkout.Snapshot = NewSnapshot(&image, func(_, held string) []string { return []string{"claude@" + held} })
		wait := h.Enqueue(w)
		for _, away := range []bool{true, false} {
			tell(environment.ClaudePreparing, !away)
			if admission, ok := received(wait); ok {
				t.Fatalf("away %t: %+v", away, admission)
			}
		}
		if back.unusable {
			unusable, _ := h.claudeOn(w.claude, "runner")
			unusable()
		}
		preparation, snapshots = back.preparation, back.snapshots
		tell(back.state, true)
		admission, ok := received(wait)
		if _, unready := errors.AsType[environment.ClaudeUnready](admission.Err); !ok || unready != back.refused {
			t.Errorf("back %+v: %t %+v", back, ok, admission)
		}
	}
}

// Work whose image is declared for another CPU than a machine's never waits for
// that one, though the machine is all prepared: it goes to a machine of the
// CPU, waits for one that starts no microVM for now, or ends with the reason.
func TestClaudeWorkGoesOnlyWhereItsImageIsDeclaredForTheCPU(t *testing.T) {
	t.Parallel()
	data, pkg := t.TempDir(), filepath.Join("..", "..", "..", "..", "..", "guildbotics")
	choicetest.Choose(t, data, pkg, environment.ClaudeTool, "amd", "arm")
	limits := defaultLimits()
	digest := "sha256:" + strings.Repeat("a", 64)
	image := config.BaseImage{Reference: "example/agent:dev", Digests: map[string]string{"arm64": digest}}
	machineOf := func(name, architecture string) remoteRunner {
		r := report(limits)
		r.Architecture, r.Images = architecture, []ci.Image{{Reference: image.Reference, Architecture: architecture, Digest: digest}}
		r.MemberRuns.Snapshots = []string{"claude", "claude@" + digest}
		r.MemberRuns.Claude = &ci.ClaudeLogin{Contract: "claude-ai", State: string(environment.ClaudeReady), ID: "one", Disk: "disk"}
		r.MemberRuns.Preparation = &ci.PreparationState{State: ci.PreparationReady}
		return remoteRunner{name, r, ci.Usage{}}
	}
	amd, arm, broken := machineOf("amd", "amd64"), machineOf("arm", "arm64"), machineOf("arm", "arm64")
	broken.report.ExecutorState = ci.ExecutorUnavailable
	for want, machines := range map[string][]remoteRunner{"refused": {amd}, "waits": {amd, broken}, "placed": {amd, arm}} {
		h := opened(t)
		w := work("asked", "asked")
		w.claude = &claudeWork{data: data, pkg: pkg, contract: "claude-ai"}
		w.checkout.Snapshot = NewSnapshot(&image, func(_, held string) []string { return []string{"claude@" + held} })
		wait := h.Enqueue(w)
		offered := capacity(limits, false, machines...)
		for i, runner := range machines {
			offered.Remote[i].Online = true
			h.RemoteClaim(runner.name, &runner.report, offered)
		}
		h.FillLocalCapacity(offered)
		admission, ok := received(wait)
		unready, _ := errors.AsType[environment.ClaudeUnready](admission.Err)
		got := "waits"
		if ok && admission.Err == nil && admission.Placement.Runner() == "arm" {
			got = "placed"
		} else if slices.Equal(unready, environment.ClaudeUnready{{Machine: "amd", State: environment.ClaudeOtherCPU}}) {
			got = "refused"
		}
		if got != want {
			t.Errorf("%s, not %s: %t %+v", got, want, ok, admission)
		}
	}
}

func TestBuildCacheOwnersFollowWorkspaceRegistrationAndMemberParticipation(t *testing.T) {
	// macOS reaches the temporary directory through /var, which host paths spell /private/var.
	root, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(root, "identity")
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	withoutTeam := filepath.Join(root, "without-team")
	if err := os.Mkdir(withoutTeam, 0o755); err != nil {
		t.Fatal(err)
	}
	register := func(paths ...string) {
		data, err := json.Marshal(paths)
		if err == nil {
			err = os.WriteFile(filepath.Join(root, "workspaces.json"), data, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, member := range [][2]string{{first, "alice"}, {first, "bob"}, {second, "alice"}} {
		team := filepath.Join(member[0], ".guildbotics", "config", "team")
		write(filepath.Join(team, "project.yml"), "name: example")
		write(filepath.Join(team, "members", member[1], "member.yml"), "is_active: true")
		write(filepath.Join(identity, ".guildbotics", "config", "team", "members", member[1], "identity.yml"),
			"person_id: "+member[1]+"\nname: Test member")
	}

	register(first, withoutTeam, second)
	firstAlice, firstBob, secondAlice := BuildCacheKey(first, "alice"), BuildCacheKey(first, "bob"), BuildCacheKey(second, "alice")
	keep := func() []string {
		t.Helper()
		caches, err := buildCaches(root, identity)
		if err != nil {
			t.Fatal(err)
		}
		return caches
	}
	if got, want := keep(), slices.Sorted(slices.Values([]string{firstAlice, firstBob, secondAlice})); !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}

	if err := os.Remove(filepath.Join(first, ".guildbotics", "config", "team", "members", "bob", "member.yml")); err != nil {
		t.Fatal(err)
	}
	register(first)
	if got := keep(); !slices.Equal(got, []string{firstAlice}) {
		t.Fatalf("%v, want only %s", got, firstAlice)
	}

	legacy := environment.CheckoutFolder(environment.VolumeKey(first))
	tracked := environment.CheckoutFolder(strings.Repeat("a", 64))
	firstDisk, secondDisk := environment.CacheFolder(firstAlice), environment.CacheFolder(firstAlice+"-2")
	disks := &volumes{home: t.TempDir(), names: map[string]bool{
		legacy: true, tracked: true, firstDisk: true, secondDisk: true,
		environment.CacheFolder(firstBob): true, environment.CacheFolder(firstBob + "-2"): true,
	}}
	h := opened(t)
	retired := "gb-workspace-" + environment.VolumeKey(environment.VolumeKey(second))
	disks.names[retired+"-works"], disks.names[retired+"-cache"] = true, true
	write(filepath.Join(disks.home, "claude-folders", retired, environment.CacheFolder(secondAlice)), "")
	h.collectMemberFolders(t.Context(), disks, []string{first}, identity)
	want := map[string]bool{}
	if !maps.Equal(disks.names, want) {
		t.Fatalf("kept disks: %v, want %v", disks.names, want)
	}

	// A broken project file is an error, not a workspace without a team.
	project := filepath.Join(first, ".guildbotics", "config", "team", "project.yml")
	refused := func() {
		t.Helper()
		_, err := buildCaches(root, identity)
		if file, ok := errors.AsType[*config.FileError](err); !ok || file.Path != project {
			t.Fatalf("%v", err)
		}
	}
	write(project, "[")
	refused()
	if runtime.GOOS == "windows" {
		return // the link is a Unix one
	}
	if err := errors.Join(os.Remove(project), os.Symlink("nowhere.yml", project)); err != nil {
		t.Fatal(err)
	}
	refused()
	h.collectMemberFolders(t.Context(), disks, []string{first}, identity)
	if !maps.Equal(disks.names, want) {
		t.Fatalf("disks kept without the project: %v, want %v", disks.names, want)
	}
}

func TestCustomWorkRequiresTheClaimingCPUsSnapshotAndCurrentImage(t *testing.T) {
	h := opened(t)
	limits := defaultLimits()
	recipe := environment.Recipe{Image: "base:1"}
	arm, amd := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	image := config.BaseImage{Reference: "example/agent:dev", Digests: map[string]string{"arm64": arm, "amd64": amd}}
	custom := work("custom", "custom")
	custom.checkout.Snapshot = NewSnapshot(&image, func(_, held string) []string { return []string{recipe.Name(held)} })
	waiting := h.Enqueue(custom)
	if got := h.preparationImages(filepath.Dir(h.file), "."); len(got) != 2 {
		t.Fatalf("preparation images %v", got)
	}
	r := report(limits)
	r.Architecture = "amd64"
	claim := func(r ci.RunnerReport) ci.WorkKind {
		return h.RemoteClaim("remote", &r, capacity(limits, false, remoteRunner{"remote", r, ci.Usage{}})).Work
	}

	// An arm64 artifact plus the correct amd64 image cannot run the job.
	r.MemberRuns.Snapshots = append(r.MemberRuns.Snapshots, recipe.Name(arm))
	r.Images = append(r.Images, ci.Image{Reference: image.Reference, Architecture: "amd64", Digest: amd})
	if claim(r) != ci.WorkIdle {
		t.Fatal("an arm64 snapshot ran amd64 work")
	}

	expected := recipe.Name(amd)
	r.MemberRuns.Snapshots = append(r.MemberRuns.Snapshots, expected)
	other := r.Images[0]
	other.Reference = "example/other:dev"
	wrongDigest := r.Images[0]
	wrongDigest.Digest = arm
	for _, held := range [][]ci.Image{nil, {wrongDigest}, {other}} {
		mismatched := clone(r)
		mismatched.Images = held
		if claim(mismatched) != ci.WorkIdle {
			t.Fatalf("custom work ran holding %v", held)
		}
	}

	// A missing custom image does not prevent a default-image claim.
	defaultWork := h.Enqueue(work("default", "default"))
	missing := clone(r)
	missing.Images = nil
	if claim(missing) != ci.WorkMember {
		t.Fatal("the default-image work was not claimed")
	}
	if admission, ok := received(defaultWork); !ok || admission.Placement.Lease() == nil {
		t.Fatalf("%+v", admission)
	}
	defaultWork.Registration.Release()
	if claim(r) != ci.WorkMember {
		t.Fatal("custom work must be assigned")
	}
	admission, ok := received(waiting)
	if !ok || admission.Placement.Lease() == nil || admission.Placement.Lease().Snapshot() != expected {
		t.Fatalf("custom work must be assigned its snapshot: %+v", admission)
	}
}

func TestMemberMemoryWaitAndRefusal(t *testing.T) {
	h := opened(t)
	limits := defaultLimits()
	m := machine()
	m.AvailableMemoryMiB = 5000
	wait := h.Enqueue(work("first", "first"))
	claimHub(h, m, limits)
	if _, ok := received(wait); ok {
		t.Fatal("must wait for free memory")
	}
	limits.MemoryReservePercent = 80
	claimHub(h, m, limits)
	admission, ok := received(wait)
	refusal, isRefusal := errors.AsType[*CapacityRefusal](admission.Err)
	if !ok || !isRefusal || !strings.Contains(refusal.Render("en"), "3200 MiB") {
		t.Fatalf("expected memory refusal: %+v", admission)
	}
}
func TestHubCompactsExistingRecordsAndKeepsIdleCheckoutPriority(t *testing.T) {
	file := filepath.Join(t.TempDir(), "placements.json")
	saved := map[string]map[string]any{}
	for _, place := range []struct {
		slot, repository string
		closed           bool
	}{{"old-1", "example", true}, {"old-2", "example", true}, {"other", "other", true}, {"active-work", "example", false}} {
		saved[place.slot] = map[string]any{"runner": HubRunner, "slot": place.slot, "repository": place.repository,
			"subject": place.slot, "closed": place.closed}
	}
	data, err := json.Marshal(saved)
	if err == nil {
		err = os.WriteFile(file, data, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	h, err := Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	data, err = os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &persisted)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(func(yield func(string) bool) {
		for key := range persisted {
			if !yield(key) {
				return
			}
		}
	}); !slices.Equal(got, []string{"active-work", "old-1", "other"}) {
		t.Fatalf("persisted %v", got)
	}
	h.CloseSubject("active-work")
	if got := h.keepOf(HubRunner); len(got) != 2 {
		t.Fatalf("the Hub keeps %v", got)
	}

	first := work("first", "first")
	first.checkout.Repository = "no-idle-checkout"
	firstWait := h.Enqueue(first)
	preferred := h.Enqueue(work("preferred", "preferred"))
	claimHub(h, machine(), defaultLimits())
	if _, ok := received(firstWait); ok {
		t.Fatal("the cold run went first")
	}
	if got := placedOn(t, preferred); got != HubRunner {
		t.Fatalf("the run with an idle checkout went to %q", got)
	}
}

func TestCollectionPreservesDisconnectedAndActiveCheckoutsAndRemovesObsoleteRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		file := filepath.Join(root, "placements.json")
		h, err := Open(file, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkouts := filepath.Join(root, ".guildbotics", "local", "member_git", "bot", "runner-checkouts")
		checkout := func(runner, slot string) string {
			path := filepath.Join(checkouts, membergit.RunnerCheckoutKey(runner, slot))
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "checkout.json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		}
		limits := defaultLimits()
		for _, runner := range []string{"deleted", "offline", "moving", "ending"} {
			run := h.Enqueue(work(runner, runner))
			if h.claim(runner, limits) == nil {
				t.Fatalf("%s took nothing", runner)
			}
			run.Registration.Release()
		}
		deleted, offline := checkout("deleted", "deleted"), checkout("offline", "offline")
		moved, ended := checkout("moving", "moving"), checkout("ending", "ending")
		orphan := checkout("previously-deleted", "previously-relocated")
		next := h.Enqueue(work("resumed", "moving"))
		time.Sleep(relocateAfter)
		claim := h.claim("new", limits)
		if claim == nil {
			t.Fatal("the new runner took nothing")
		}
		slot := h.Lease(claim.ID).Slot()
		active := checkout("new", slot)
		h.CloseSubject("offline")
		h.CloseSubject("ending")
		h.mu.Lock()
		h.observe("ending", &ci.RunnerReport{MemberRuns: &ci.MemberInventory{Snapshots: []string{"recipe"}, Checkouts: []string{"ending"}}})
		h.mu.Unlock()
		h.ForgetRunner("DELETED", []string{root})
		if _, err := os.Lstat(deleted); err == nil {
			t.Fatal("the deleted runner's checkout stays")
		}
		if got := h.keepOf("deleted"); len(got) != 0 {
			t.Fatalf("the deleted runner keeps %v", got)
		}
		h.collect(func(name string) bool { return slices.Contains([]string{"offline", "moving", "ending", "new"}, name) }, []string{root})
		for _, path := range []string{deleted, moved, orphan} {
			if _, err := os.Lstat(path); err == nil {
				t.Fatalf("%s stays", path)
			}
		}
		for _, path := range []string{offline, ended, active} {
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("%s is gone: %v", path, err)
			}
		}
		if got := h.keepOf("deleted"); len(got) != 0 {
			t.Fatalf("the deleted runner keeps %v", got)
		}
		if got := h.keepOf("offline"); !slices.Equal(got, []string{"offline"}) {
			t.Fatalf("the offline runner keeps %v", got)
		}
		next.Registration.Release()
		reopened, err := Open(file, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := reopened.keepOf("new"); !slices.Equal(got, []string{slot}) {
			t.Fatalf("the new runner keeps %v, want %s", got, slot)
		}
	})
}

// volumes is a runtime's named disks, or a runtime that cannot be read.
type volumes struct {
	home       string
	names      map[string]bool
	unreadable bool
}

func (v *volumes) Home() string { return v.home }
func (v *volumes) VolumeKeys(_ context.Context, prefix string) ([]string, error) {
	if v.unreadable {
		return nil, errors.New("the runtime cannot be read")
	}
	var keys []string
	for name := range v.names {
		if key, ok := strings.CutPrefix(name, prefix); ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

func (v *volumes) RemoveVolume(_ context.Context, name string) error {
	delete(v.names, name)
	return nil
}

func TestCollectionDeletesTakenOverClonesAndPreservesLiveCheckouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		h, err := Open(filepath.Join(root, "placements.json"), nil)
		if err != nil {
			t.Fatal(err)
		}
		local := filepath.Join(root, ".guildbotics", "local")
		member := filepath.Join(local, "member_git", "bot")
		limits := defaultLimits()
		limits.MaxMemberRuns = 2

		remoteRun := h.Enqueue(work("remote-run", "ticket"))
		if h.claim("runner", limits) == nil {
			t.Fatal("the runner took nothing")
		}
		remoteRun.Registration.Release()
		moved := h.Enqueue(work("hub-run", "ticket"))
		time.Sleep(relocateAfter)
		claimHub(h, machine(), limits)
		admission, ok := received(moved)
		slot := admission.Placement.Checkout()
		if !ok || admission.Placement.Lease() != nil || slot == "" {
			t.Fatalf("the resumed work must have a Hub checkout: %+v", admission)
		}

		warmWork := work("warm", "a-warm")
		warm := h.Enqueue(warmWork)
		claimHub(h, machine(), limits)
		if _, ok := received(warm); !ok {
			t.Fatal("the Hub did not prepare the second checkout")
		}
		warm.Registration.Release()
		h.CloseSubject("a-warm")

		writeRecord := func(group, slot string) {
			if err := os.MkdirAll(group, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(group, slot+".json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		groups := filepath.Join(member, "runner-checkouts")
		hubKey := membergit.RunnerCheckoutKey(HubRunner, slot)
		hubGroup := filepath.Join(groups, hubKey)
		remoteGroup := filepath.Join(groups, membergit.RunnerCheckoutKey("runner", "ticket"))
		ordinaryGroup := filepath.Join(member, "checkouts")
		writeRecord(hubGroup, strings.Repeat("1", 64))
		writeRecord(remoteGroup, strings.Repeat("2", 64))
		writeRecord(ordinaryGroup, strings.Repeat("3", 64))
		// The disks of the taken-over checkout, the member's own Hub clones,
		// and a disk no checkout names.
		own := environment.VolumeKey(filepath.Join(local, "clones", "bot"))
		unrelated := strings.Repeat("4", 64)
		runtime := &volumes{home: t.TempDir()}
		dir := filepath.Join(runtime.home, "claude-folders", "workspace")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		marker := func(key string) {
			if err := os.WriteFile(filepath.Join(dir, environment.CheckoutFolder(key)), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, key := range []string{slot, own, unrelated} {
			marker(key)
		}
		clones := func() []string {
			keys, err := environment.MemberFolderKeys(runtime, environment.CheckoutFolderPrefix)
			if err != nil {
				t.Fatal(err)
			}
			return keys
		}
		everything := slices.Sorted(slices.Values([]string{slot, own, unrelated}))
		exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }

		collect := func() { h.collect(func(name string) bool { return name == "runner" }, []string{root}) }
		remove := func(v membergit.Volumes) {
			membergit.RemoveRetiredRunnerCheckouts(t.Context(), h.log, root, HubRunner, v)
		}
		h.CloseSubject("ticket")
		collect()
		remove(runtime)
		if !exists(hubGroup) || exists(remoteGroup) || !slices.Equal(clones(), everything) {
			t.Fatal("the running Hub checkout must stay, and only the remote one go")
		}

		moved.Registration.Release()
		collect()
		remove(runtime)
		if !exists(hubGroup) {
			t.Fatal("the Hub checkout went while its work item is open")
		}

		// Records stay until the disk is gone: an unreadable runtime keeps
		// them for the next upkeep.
		h.CloseSubject("ticket")
		if got := h.keepOf(HubRunner); !slices.Equal(got, []string{"a-warm"}) {
			t.Fatalf("the Hub keeps %v", got)
		}
		collect()
		retired := filepath.Join(groups, ".retired-"+hubKey)
		if exists(hubGroup) || !exists(retired) {
			t.Fatal("the closed checkout's records were not retired")
		}
		remove(&volumes{home: filepath.Join(ordinaryGroup, strings.Repeat("3", 64)+".json")})
		if !exists(retired) || !slices.Equal(clones(), everything) {
			t.Fatal("an unreadable runtime removed something")
		}

		remove(runtime)
		if exists(retired) || !slices.Equal(clones(), slices.Sorted(slices.Values([]string{own, unrelated}))) || !exists(ordinaryGroup) {
			t.Fatalf("the retired checkout's disk and records must go, and only they: %v", clones())
		}

		// A checkout placed again at the slot keeps the disk.
		marker(slot)
		if err := os.Mkdir(retired, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecord(hubGroup, strings.Repeat("1", 64))
		remove(runtime)
		if exists(retired) || !exists(hubGroup) || !slices.Equal(clones(), everything) {
			t.Fatal("a checkout placed again lost its disk")
		}
	})
}

func TestAnIdleCheckoutOnlyTakesPriorityWhenItsRunnerCanFitTheRun(t *testing.T) {
	limits := defaultLimits()
	h := opened(t)
	r := report(limits)
	r.MemberRuns.Checkouts = append(r.MemberRuns.Checkouts, "cached")
	finished := h.Enqueue(work("finished", "cached"))
	h.RemoteClaim("remote", &r, capacity(limits, false, remoteRunner{"remote", r, ci.Usage{}}))
	finished.Registration.Release()
	h.CloseSubject("cached")

	pending := h.Enqueue(work("next", "next"))
	candidates := func(r ci.RunnerReport) *branvil.MemberRunCapacity {
		return capacity(limits, true, remoteRunner{"remote", r, ci.Usage{}})
	}
	h.hubWith(candidates(r))
	if _, ok := received(pending); ok {
		t.Fatal("the Hub took the run the idle checkout's runner fits")
	}

	r.Machine.AvailableMemoryMiB = 2000
	h.hubWith(candidates(r))
	if got := placedOn(t, pending); got != HubRunner {
		t.Fatalf("the run went to %q", got)
	}
}

func TestRunnerKeepsAnUnanchoredCheckoutOnlyWhileRunning(t *testing.T) {
	h := opened(t)
	w := h.Enqueue(WithCheckout("one", Checkout{Key: "temporary", Snapshot: named("recipe")}))
	if claim := h.claim("runner", defaultLimits()); claim == nil || claim.ID != "one" {
		t.Fatalf("claim: %v", claim)
	}
	if keep := h.keepOf("runner"); !slices.Equal(keep, []string{"temporary"}) {
		t.Errorf("active: %v", keep)
	}
	w.Registration.Release()
	if keep := h.keepOf("runner"); len(keep) != 0 {
		t.Errorf("finished: %v", keep)
	}
}

func TestChatPlacementIsReusedByThePullAfterRestart(t *testing.T) {
	h := opened(t)
	w := work("chat", "thread")
	w.checkout.Subject = ""
	wait := h.Enqueue(w)
	claimHub(h, machine(), defaultLimits())
	first, ok := received(wait)
	if !ok || first.Err != nil {
		t.Fatal(first)
	}
	h.retain(first.Placement, "pull", "example", "pull")
	wait.Registration.Release()
	next, err := Open(h.file, nil)
	if err != nil {
		t.Fatal(err)
	}
	again := next.Enqueue(work("checks", "pull"))
	defer again.Registration.Release()
	claimHub(next, machine(), defaultLimits())
	resumed, ok := received(again)
	if !ok || resumed.Err != nil || resumed.Placement.Checkout() != "thread" {
		t.Fatal(resumed)
	}
}

func TestWorkLeavesABusyReadyRunnerAfterTwoMinutesAndAQuietOneAfterTen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := opened(t)
		limits := defaultLimits()
		limits.MaxMemberRuns = 1
		r := report(limits)
		pollAs := func(runner string, ready ...string) {
			var remote []remoteRunner
			for _, name := range ready {
				remote = append(remote, remoteRunner{name, r, ci.Usage{}})
			}
			h.RemoteClaim(runner, &r, capacity(limits, false, remote...))
		}
		// holder keeps the checkouts of a and b, and is full with c.
		for _, key := range []string{"a", "b"} {
			run := h.Enqueue(work(key, key))
			pollAs("holder", "holder")
			if got := placedOn(t, run); got != "holder" {
				t.Fatalf("%s went to %q", key, got)
			}
			run.Registration.Release()
		}
		busy := h.Enqueue(work("c", "c"))
		pollAs("holder", "holder")
		if got := placedOn(t, busy); got != "holder" {
			t.Fatalf("c went to %q", got)
		}

		// Ready and full: a waits two minutes, then another runner takes it.
		resumed := h.Enqueue(work("a-again", "a"))
		time.Sleep(relocateFromBusyAfter - time.Second)
		pollAs("other", "holder", "other")
		if got := placedOn(t, resumed); got != "" {
			t.Fatalf("a left its ready runner early for %q", got)
		}
		time.Sleep(time.Second)
		pollAs("other", "holder", "other")
		if got := placedOn(t, resumed); got != "other" {
			t.Fatalf("a went to %q after two minutes", got)
		}

		// Preparing the snapshot, or quiet: b waits ten minutes for holder.
		quiet := h.Enqueue(work("b-again", "b"))
		time.Sleep(relocateFromBusyAfter)
		preparing := clone(r)
		preparing.MemberRuns.Snapshots = []string{"older"}
		h.RemoteClaim("spare", &r, capacity(limits, false, remoteRunner{"holder", preparing, ci.Usage{}}, remoteRunner{"spare", r, ci.Usage{}}))
		if got := placedOn(t, quiet); got != "" {
			t.Fatalf("b left a runner preparing its snapshot early for %q", got)
		}
		pollAs("spare", "spare")
		if got := placedOn(t, quiet); got != "" {
			t.Fatalf("b left its quiet runner early for %q", got)
		}
		time.Sleep(relocateAfter - relocateFromBusyAfter)
		pollAs("spare", "spare")
		if got := placedOn(t, quiet); got != "spare" {
			t.Fatalf("b went to %q after ten minutes", got)
		}

		// Freed within the two minutes, holder resumes its own checkout.
		busy.Registration.Release()
		back := h.Enqueue(work("c-again", "c"))
		pollAs("third", "holder", "third")
		if got := placedOn(t, back); got != "" {
			t.Fatalf("c left its free runner for %q", got)
		}
		pollAs("holder", "holder", "third")
		if got := placedOn(t, back); got != "holder" {
			t.Fatalf("c went to %q instead of its free runner", got)
		}
	})
}

func TestDiskPausePlacement(t *testing.T) {
	h := opened(t)
	limits := defaultLimits()
	limits.MaxMemberRuns = 1
	r := report(limits)
	c := capacity(limits, true, remoteRunner{"other", r, ci.Usage{}})
	c.HubDiskPaused = true
	c.HubMachine.Disk = &ci.Disk{Available: 52 << 30}
	c.Remote[0].Online = true
	wait := h.Enqueue(work("first", "first"))
	h.FillLocalCapacity(c)
	if result := h.RemoteClaim("other", &r, c); result == nil || result.Work != ci.WorkMember {
		t.Fatalf("alternate: %+v", result)
	}
	if a, ok := received(wait); !ok || a.Placement.Runner() != "other" {
		t.Fatalf("placement: %+v", a)
	}
	// With the remote slot occupied, overflow must not go to the paused Hub.
	wait = h.Enqueue(work("second", "second"))
	h.FillLocalCapacity(c)
	if _, ok := received(wait); ok {
		t.Fatal("overflow must wait while the Hub is paused")
	}
	c.Remote[0].DiskPaused = true
	c.Remote[0].Ready = nil
	h.FillLocalCapacity(c)
	a, ok := received(wait)
	refusal, isDisk := errors.AsType[diskRefusal](a.Err)
	if !ok || !isDisk || !strings.Contains(refusal.Render("en"), "52.00 GiB") || !strings.Contains(refusal.Render("en"), "other") {
		t.Fatalf("refusal: %+v", a)
	}
	if h.Usage("other", nil).Slots != 1 {
		t.Fatal("running work lost")
	}
}

func TestClaudeAdmissionSharesOnlyCompatibleBoots(t *testing.T) {
	for _, runner := range []string{HubRunner, "remote"} {
		t.Run(runner, func(t *testing.T) {
			h := opened(t)
			data, pkg := t.TempDir(), filepath.Join("..", "..", "..", "..", "..", "guildbotics")
			choicetest.Choose(t, data, pkg, environment.ClaudeTool, runner)
			limits := defaultLimits()
			limits.MaxMemberRuns = 2
			r := report(limits)
			r.MemberRuns.Claude = &ci.ClaudeLogin{Contract: "claude-ai", State: string(environment.ClaudeReady), Disk: "disk", ID: "one"}
			if runner == HubRunner {
				raw, err := json.Marshal(environment.ClaudeLogin{Contract: "claude-ai", State: environment.ClaudeReady, Disk: "disk", ID: "one"})
				if err != nil {
					t.Fatal(err)
				}
				if err = base.AtomicWrite(filepath.Join(data, "msb", "claude-login.json"), raw); err != nil {
					t.Fatal(err)
				}
			}
			poll := func() {
				if runner == HubRunner {
					claimHub(h, machine(), limits)
				} else {
					h.RemoteClaim(runner, &r, capacity(limits, false, remoteRunner{runner, r, ci.Usage{}}))
				}
			}
			queue := func(id, network string) *Wait {
				w := work(id, id)
				w.claude = &claudeWork{data: data, pkg: pkg, contract: "claude-ai", built: func() error { return nil }, declaration: network}
				return h.Enqueue(w)
			}
			check := func(wait *Wait, want string) {
				t.Helper()
				poll()
				if got := placedOn(t, wait); got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
			}
			first, second, third := queue("ticket", "a"), queue("chat", "a"), queue("third", "a")
			check(first, runner)
			check(second, runner)
			check(third, "")
			first.Registration.Release()
			check(third, runner)
			older, later := queue("older", "b"), queue("later", "a")
			second.Registration.Release()
			check(later, "")
			third.Registration.Release()
			check(older, runner)
			check(later, "")
			older.Registration.Release()
			check(later, runner)
			limits.MemberCPUs++
			changed := queue("changed", "a")
			check(changed, "")
			later.Registration.Release()
			check(changed, runner)
			changed.Registration.Release()
			if runner != "remote" {
				return
			}
			r.Machine.Commit = &ci.CommitMemory{AvailableMiB: uint64(limits.MemberMemoryMiB)}
			one, two := queue("one", "a"), queue("two", "a")
			check(one, runner)
			check(two, "")
			one.Registration.Release()
			check(two, runner)
			two.Registration.Release()
			for _, darwin := range []bool{false, true} {
				r.MemberRuns.Darwin = darwin
				r.Machine.AvailableMemoryMiB = r.Machine.TotalMemoryMiB
				r.Machine.Commit = &ci.CommitMemory{AvailableMiB: 2 * uint64(limits.MemberMemoryMiB)}
				if darwin {
					r.Machine.Commit = nil
				}
				a, b := queue("a", "a"), queue("b", "a")
				check(a, runner)
				check(b, runner)
				a.Registration.Release()
				r.Machine.AvailableMemoryMiB = 0
				if !darwin {
					r.Machine.Commit.AvailableMiB = 0
				}
				reuse := queue("reuse", "a")
				check(reuse, runner)
				b.Registration.Release()
				reuse.Registration.Release()
			}
		})
	}
}

func TestWorkspaceAdmissionWaitsOnlyForItsOwnIncompatibleBoot(t *testing.T) {
	for _, name := range []string{HubRunner, "remote"} {
		t.Run(name, func(t *testing.T) {
			h := opened(t)
			limits := defaultLimits()
			limits.MaxMemberRuns = 2
			r := report(limits)
			poll := func() {
				if name == HubRunner {
					claimHub(h, machine(), limits)
				} else {
					h.RemoteClaim(name, &r, capacity(limits, false, remoteRunner{name, r, ci.Usage{}}))
				}
			}
			queue := func(id, workspace, config string) *Wait {
				w := work(id, id)
				w.workspace, w.declaration = workspace, config
				return h.Enqueue(w)
			}
			a := queue("one", "first", "a")
			poll()
			change := queue("two", "first", "b")
			b := queue("three", "second", "c")
			poll()
			if placedOn(t, a) != name || placedOn(t, b) != name || placedOn(t, change) != "" {
				t.Fatal("boot admission crossed workspaces")
			}
			a.Registration.Release()
			poll()
			if placedOn(t, change) != name {
				t.Fatal("declaration change still waiting")
			}
			change.Registration.Release()
			b.Registration.Release()
		})
	}
}

func TestWorkspaceCommitAcrossSamples(t *testing.T) {
	for _, sample := range []string{"stale", "fresh", "lower"} {
		h := opened(t)
		limits := defaultLimits()
		limits.MaxMemberRuns = 3
		limits.MemberMemoryMiB = 8192
		r := report(limits)
		r.Machine.TotalMemoryMiB = 65536
		r.Machine.AvailableMemoryMiB = 65536
		r.Machine.Commit = &ci.CommitMemory{AvailableMiB: 24576}
		if sample == "lower" {
			r.Machine.Commit.AvailableMiB = 40960
		}
		claim := func(id, group string, want uint32) {
			w := work(id, id)
			w.workspace = group
			a := h.Enqueue(w)
			t.Cleanup(a.Registration.Release)
			h.RemoteClaim("remote", &r, capacity(limits, false, remoteRunner{"remote", r, ci.Usage{}}))
			if (placedOn(t, a) == "remote") != (want > 0) || w.size.slots != want {
				t.Errorf("%s: %s got %d slots, want %d", sample, id, w.size.slots, want)
			}
		}
		if sample == "lower" {
			claim("one", "A", 3)
			r.Machine.Commit.AvailableMiB = 8192
			claim("two", "B", 1)
			claim("three", "C", 0)
			continue
		}
		claim("one", "A", 2)
		host := BranvilHost{Hub: h}
		check := func(want uint64, started ...string) {
			t.Helper()
			r.Machine.Commit.StartedMemberRuns = started
			if got := host.MemberUsage("remote", r.Machine).PendingCommitMiB; got != want {
				t.Errorf("started %v: pending %d, want %d", started, got, want)
			}
		}
		check(ci.PendingCommitMiB(16384))
		check(0, "one")
		if sample != "stale" {
			r.Machine.Commit.AvailableMiB = 8192
		}
		claim("two", "B", 1)
		r.Machine.Commit.AvailableMiB = 0
		claim("three", "A", 2)
		check(ci.PendingCommitMiB(16384) + ci.PendingCommitMiB(8192))
		check(ci.PendingCommitMiB(8192), "one")
		check(0, "two", "three")
	}
}

func TestRetireWorkspaceDisks(t *testing.T) {
	v := &volumes{home: t.TempDir(), names: map[string]bool{}}
	disk := "gb-workspace-" + environment.VolumeKey("A")
	for _, s := range []string{"-works", "-cache"} {
		v.names[disk+s] = true
	}
	dir := filepath.Join(v.home, "claude-folders", disk)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	name := environment.CacheFolder(environment.VolumeKey("user"))
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
	sweep := func(want int) {
		if err := environment.RetireMemberDisks(t.Context(), v); err != nil {
			t.Fatal(err)
		}
		if len(v.names) != want {
			t.Fatalf("want %d volumes, got %v", want, v.names)
		}
	}
	sweep(2)
	lock, err := base.TryLock(filepath.Join(v.home, disk+"-active.lock"))
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	if err := environment.RemoveMemberFolder(t.Context(), v, name); err != nil {
		t.Fatal(err)
	}
	sweep(2)
	lock.Release()
	sweep(0)
}
