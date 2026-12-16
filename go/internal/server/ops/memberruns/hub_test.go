package memberruns

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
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

var allocation = ci.Usage{Slots: 1, CPUs: 2, MemoryMiB: 4000}

func work(id, key string) *Work {
	return WithCheckout(id, Checkout{Key: key, Repository: "example", Subject: key, Snapshot: DefaultSnapshot("recipe")}, allocation)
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
		c.Remote = append(c.Remote, branvil.RemoteMemberCapacity{Name: runner.name, Total: total,
			Ready: &branvil.RemoteMemberReady{Report: clone(runner.report), Limits: limits, CI: branvil.CIAdmission{Usage: runner.ci}}})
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

func TestLocalPlacementAndRemoteClaimUseTheSameSlotPriority(t *testing.T) {
	ciQueued := time.Unix(10, 0)
	older, newer := ciQueued.Add(-time.Second), ciQueued.Add(time.Second)
	// Both kinds running requires a third slot to test which gets it.
	for _, runner := range []string{HubRunner, "runner"} {
		for _, row := range []struct {
			slots              uint32
			ciRunning, members int
			ciWaiting          bool
			age                time.Time
			fits               bool
			expected           []bool
		}{
			{2, 1, 0, true, newer, true, []bool{true}},
			{2, 0, 1, true, older, true, []bool{false}},
			{2, 0, 0, true, older, true, []bool{true, false}},
			{2, 0, 0, true, newer, true, []bool{false}},
			{3, 1, 1, true, older, true, []bool{true}},
			{3, 1, 1, true, newer, true, []bool{false}},
			{2, 0, 0, false, newer, true, []bool{true, true}},
			{2, 0, 1, false, newer, true, []bool{true}},
			{2, 1, 0, true, older, false, []bool{false}},
			{1, 0, 0, true, older, true, []bool{false}},
		} {
			limits := defaultLimits()
			limits.MaxJobs = row.slots
			h := opened(t)
			r := report(limits)
			claim := func(c *branvil.MemberRunCapacity, r *ci.RunnerReport) bool {
				if runner == HubRunner {
					return h.FillLocalCapacity(c)
				}
				work := h.RemoteClaim(runner, r, c)
				return work != nil && work.Work == ci.WorkMember
			}
			snapshot := func(r ci.RunnerReport, admission branvil.CIAdmission) *branvil.MemberRunCapacity {
				if runner == HubRunner {
					c := capacity(limits, true)
					c.HubMachine = r.Machine
					c.CI = admission
					return c
				}
				c := capacity(limits, false, remoteRunner{runner, r, admission.Usage})
				c.Remote[0].Ready.CI = admission
				return c
			}
			for n := range row.members {
				run := h.Enqueue(work(fmt.Sprint("active-", n), fmt.Sprint("active-", n)))
				if !claim(snapshot(r, branvil.CIAdmission{}), &r) {
					t.Fatalf("%s: the running member was not placed", runner)
				}
				if got := placedOn(t, run); got != runner {
					t.Fatalf("placed on %q", got)
				}
			}
			waits := []*Wait{h.Enqueue(work("first", "first")), h.Enqueue(work("second", "second"))}
			h.mu.Lock()
			for _, w := range h.waiting {
				w.queuedAt = row.age
			}
			h.mu.Unlock()
			if !row.fits {
				r.Machine.AvailableMemoryMiB = 1
			}
			admission := branvil.CIAdmission{Usage: ci.Usage{Slots: uint64(row.ciRunning)}}
			if row.ciWaiting {
				admission.QueuedAt = &ciQueued
			}
			c := snapshot(r, admission)
			for i, granted := range row.expected {
				if got := claim(c, &r); got != granted {
					t.Fatalf("%s, slots %d, running CI %d, running members %d, expected %v", runner, row.slots, row.ciRunning, row.members, row.expected)
				}
				want := ""
				if granted {
					want = runner
				}
				if got := placedOn(t, waits[i]); got != want {
					t.Fatalf("%s: placed on %q, want %q", runner, got, want)
				}
			}
		}
	}
}

func TestHubTakesOnlyOverflowAndHubOnlyWorkWhenItPollsFirst(t *testing.T) {
	h := opened(t)
	remoteLimits := defaultLimits()
	remoteLimits.MaxJobs = 1
	r := report(remoteLimits)
	candidates := capacity(remoteLimits, true, remoteRunner{"runner", r, ci.Usage{}})
	candidates.Limits.MaxJobs = 2

	first := h.Enqueue(work("first", "first"))
	overflow := h.Enqueue(work("overflow", "overflow"))
	manual := h.Enqueue(HubOnly(allocation))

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
	limits.MaxJobs = 2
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
			hubSlots := h.Usage(HubRunner).Slots
			diagnostic := h.Enqueue(HubOnly(allocation))

			claimHub(h, machine(), limits)
			admission, ok := received(diagnostic)
			if !ok || admission.Err != nil || admission.Placement.Lease() != nil || admission.Placement.Checkout() != "" {
				t.Fatalf("Hub-only work must start beside the checkout on %s (running=%v): %+v", runner, running, admission)
			}
			if diagnostic.Registration.LostCheckout() {
				t.Fatal("Hub-only work lost a checkout")
			}
			if got := h.Usage(HubRunner).Slots; got != hubSlots+1 {
				t.Fatalf("the Hub holds %d slots", got)
			}
			checkLocation()

			diagnostic.Registration.Release()
			if got := h.Usage(HubRunner).Slots; got != hubSlots {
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
	limits.MaxJobs = 2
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

func TestBuildCacheOwnersFollowWorkspaceRegistrationAndMemberParticipation(t *testing.T) {
	root := t.TempDir()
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

	legacy := environment.CloneVolume(environment.LegacyCloneKey(first, "alice"))
	tracked := environment.CloneVolume(strings.Repeat("a", 64))
	firstDisk, secondDisk := environment.BuildCacheVolume(firstAlice), environment.BuildCacheVolume(firstAlice+"-2")
	disks := &volumes{names: map[string]bool{
		legacy: true, tracked: true, firstDisk: true, secondDisk: true,
		environment.BuildCacheVolume(firstBob): true, environment.BuildCacheVolume(firstBob + "-2"): true,
	}}
	h := opened(t)
	h.collectMemberDisks(t.Context(), disks, []string{first}, identity)
	want := map[string]bool{tracked: true, firstDisk: true, secondDisk: true}
	if !maps.Equal(disks.names, want) {
		t.Fatalf("kept disks: %v, want %v", disks.names, want)
	}

	// A broken project file is an error, not a workspace without a team.
	project := filepath.Join(first, ".guildbotics", "config", "team", "project.yml")
	write(project, "[")
	_, err := buildCaches(root, identity)
	if file, ok := errors.AsType[*config.FileError](err); !ok || file.Path != project {
		t.Fatalf("%v", err)
	}
}

func TestCustomWorkRequiresTheClaimingCPUsSnapshotAndCurrentImage(t *testing.T) {
	h := opened(t)
	limits := defaultLimits()
	recipe := environment.Recipe{Image: "base:1"}
	arm, amd := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	image := config.BaseImage{Reference: "example/agent:dev", Digests: map[string]string{"arm64": arm, "amd64": amd}}
	custom := work("custom", "custom")
	custom.checkout.Snapshot = CustomSnapshot(image, recipe)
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

func TestWorkNoEligibleMachineFitsIsRefusedWithoutBlockingTheNextRun(t *testing.T) {
	h := opened(t)
	limits := defaultLimits()
	limits.CPUMultiplierPercent, limits.MemoryReservePercent = 100, 10
	large := work("large", "large")
	large.allocation.CPUs, large.allocation.MemoryMiB = 5, 16000
	oversized := h.Enqueue(large)
	// Hub-only work that only the other machine could fit.
	hubOnly := h.Enqueue(HubOnly(ci.Usage{Slots: 1, CPUs: 6, MemoryMiB: 1000}))
	next := h.Enqueue(work("next", "next"))
	m := machine()
	total := ci.Capacity(&m, limits)
	east := total
	east.CPUs, east.MemoryMiB = 8, 2000
	reject := func(unknown string) {
		places := []placeTotal{{true, HubRunner, &total}, {true, "_east_", &east}}
		if unknown != "" {
			places = append(places, placeTotal{false, unknown, nil})
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.rejectUnplaceable(places)
	}
	refusal := func(w *Wait) string {
		t.Helper()
		admission, ok := received(w)
		refusal, isRefusal := errors.AsType[*CapacityRefusal](admission.Err)
		if !ok || !isRefusal {
			t.Fatalf("the run must receive its refusal: %+v", admission)
		}
		return refusal.Render("en")
	}
	// A machine of unknown capacity may still fit the work, but Hub-only
	// work counts only the Hub.
	reject("unknown")
	if _, ok := received(oversized); ok {
		t.Fatal("work a machine of unknown size may fit was refused")
	}
	message := refusal(hubOnly)
	hubLimit := "- `hub-runner` (4 vCPU, 14400 MiB of memory)"
	if !strings.Contains(message, hubLimit) || strings.Contains(message, "_east_") {
		t.Fatal(message)
	}
	reject("")
	message = refusal(oversized)
	if !strings.Contains(message, "5 vCPU and 16000 MiB") || !strings.Contains(message, hubLimit+"\n- `_east_` (8 vCPU, 2000 MiB of memory)") {
		t.Fatal(message)
	}
	claimHub(h, machine(), limits)
	if got := placedOn(t, next); got != HubRunner {
		t.Fatalf("the next run went to %q", got)
	}
}

func TestWaitingForFreeMemoryReservesTheFirstRunUntilCapacityChanges(t *testing.T) {
	h := opened(t)
	limits := defaultLimits()
	m := machine()
	m.AvailableMemoryMiB = 5000
	first := h.Enqueue(work("first", "first"))
	small := work("small", "small")
	small.allocation.MemoryMiB = 1000
	smallWait := h.Enqueue(small)
	check := func(limits ci.JobLimits) {
		total := ci.Capacity(&m, limits)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.rejectUnplaceable([]placeTotal{{true, HubRunner, &total}})
	}
	check(limits)
	claimHub(h, m, limits)
	if _, ok := received(first); ok {
		t.Fatal("the first run was answered")
	}
	if _, ok := received(smallWait); ok {
		t.Fatal("the small run went before the first")
	}

	limits.MemoryReservePercent = 80
	check(limits)
	if admission, ok := received(first); !ok || !errors.As(admission.Err, new(*CapacityRefusal)) {
		t.Fatalf("the first run must be refused: %+v", admission)
	}
	m.AvailableMemoryMiB = m.TotalMemoryMiB
	claimHub(h, m, limits)
	if got := placedOn(t, smallWait); got != HubRunner {
		t.Fatalf("the small run went to %q", got)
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
		h.observe("ending", &ci.MemberInventory{Snapshots: []string{"recipe"}, Checkouts: []string{"ending"}})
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
	names      map[string]bool
	unreadable bool
}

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
		limits.MaxJobs = 2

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
		warmWork.allocation = ci.Usage{Slots: 1, CPUs: 1, MemoryMiB: 1000}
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
		runtime := &volumes{names: map[string]bool{}}
		for _, key := range []string{slot, own, unrelated} {
			runtime.names[environment.CloneVolume(key)] = true
		}
		clones := func() []string {
			keys, err := runtime.VolumeKeys(t.Context(), environment.CloneVolumePrefix)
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
		remove(&volumes{unreadable: true})
		if !exists(retired) || !slices.Equal(clones(), everything) {
			t.Fatal("an unreadable runtime removed something")
		}

		remove(runtime)
		if exists(retired) || !slices.Equal(clones(), slices.Sorted(slices.Values([]string{own, unrelated}))) || !exists(ordinaryGroup) {
			t.Fatalf("the retired checkout's disk and records must go, and only they: %v", clones())
		}

		// A checkout placed again at the slot keeps the disk.
		runtime.names[environment.CloneVolume(slot)] = true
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
	w := h.Enqueue(WithCheckout("one", Checkout{Key: "temporary", Snapshot: DefaultSnapshot("recipe")}, allocation))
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
