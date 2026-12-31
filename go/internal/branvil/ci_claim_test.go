package branvil

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// claimFor is ClaimImages for runner with peers as the alternatives.
func claimFor(w *store.Writer, runner ClaimRunner, leaseSecs uint64, now string, peers ...ClaimRunner) (*Claimed, *ResourceWait, error) {
	return ClaimImages(w, runner, leaseSecs, now, func() ([]ClaimRunner, error) { return peers, nil })
}

// claimedJob is the job name runner claims with peers, failing the test
// when it claims nothing.
func claimedJob(t *testing.T, w *store.Writer, runner ClaimRunner, peers ...ClaimRunner) *Claimed {
	t.Helper()
	c, _, err := claimFor(w, runner, 60, ciT0, peers...)
	if err != nil || c == nil {
		t.Fatalf("%s claimed %v: %v", runner.Name, c, err)
	}
	return c
}

func registerClaimed(t *testing.T, w *store.Writer, registration Registration) {
	t.Helper()
	if _, err := Register(w, registration, 10, ciT0); err != nil {
		t.Fatal(err)
	}
}

func firstScheduled(t *testing.T, w *store.Writer) Attempt {
	t.Helper()
	scheduled := must[[]QueuedJob](t)(ScheduledJobs(&w.Reader, false))
	return scheduled[0].Attempt
}

func TestRAMMemoryAdmissionUsesTheRunnerStartupThresholds(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		registerClaimed(t, w, ramRegistration("head", "feature", "rust-test"))
		attempt := firstScheduled(t, w)
		for _, c := range []struct {
			vm, available uint64
			commit        *uint64
			allowed       bool
		}{
			{7679, 18_000, nil, false},
			{7680, 18_000, nil, true},
			{8192, 18_000, nil, true},
			{7680, 9679, nil, false},
			{7680, 9680, ptr(uint64(9679)), false},
			{7680, 9680, ptr(uint64(9680)), true},
		} {
			runner := claimRunner("runner", c.vm)
			runner.Machine.AvailableMemoryMiB = c.available
			if c.commit != nil {
				runner.Machine.Commit = &ci.CommitMemory{AvailableMiB: *c.commit, StartedAttempts: []string{}}
			}
			startup := attempt.Job.RAMWorkspace.MemoryAllows(attempt.Job.TmpfsMiB, c.vm, runner.Limits, runner.Machine)
			if startup != c.allowed {
				t.Errorf("%d %d %v: startup %v", c.vm, c.available, c.commit, startup)
			}
			if got := runner.ramAllows(&attempt, runner.ramMemory(runner.budget(nil), resources{})); got != startup {
				t.Errorf("%d %d %v: RAM allowed %v", c.vm, c.available, c.commit, got)
			}
		}
		runner := claimRunner("runner", 7680)
		runner.Limits.MaxJobs = 2
		active := attempt
		active.Runner = ptr("runner")
		active.Allocation = &Allocation{CPUs: 1, VMMemoryMiB: 7680, ReservedMemoryMiB: 11_000}
		if runner.ramAllows(&attempt, runner.ramMemory(runner.budget([]Attempt{active}), resources{})) {
			t.Error("RAM allowed beside a held allocation")
		}
		return nil
	})
}

func TestConcurrentClaimsPairTheRAMJobAndKeepBothSlotsWorking(t *testing.T) {
	t.Parallel()
	for _, names := range [][]string{{"rust-test", "rust-clippy"}, {"rust-clippy", "rust-test"}} {
		s := ciStore(t, func(w *store.Writer) error {
			registerClaimed(t, w, ramRegistration("head", "feature", names...))
			return nil
		})
		start := make(chan struct{})
		var wg sync.WaitGroup
		claimed := map[string]*Attempt{}
		var mu sync.Mutex
		claimAs := func(name string, vm uint64, other string, otherVM uint64) {
			defer wg.Done()
			<-start
			c, err := write(s, func(w *store.Writer) (*Claimed, error) {
				c, _, err := claimFor(w, claimRunner(name, vm), 60, ciT0, claimRunner(other, otherVM))
				return c, err
			})
			if err != nil || c == nil {
				t.Errorf("%s claimed %v: %v", name, c, err)
				return
			}
			mu.Lock()
			claimed[name] = &c.Attempt
			mu.Unlock()
		}
		wg.Add(2)
		go claimAs("hub", 6144, "linux", 8192)
		go claimAs("linux", 8192, "hub", 6144)
		close(start)
		wg.Wait()
		hub, linux := claimed["hub"], claimed["linux"]
		if hub == nil || linux == nil {
			continue
		}
		if hub.Job.Name != "rust-clippy" || linux.Job.Name != "rust-test" || hub.ID == linux.ID {
			t.Errorf("%v: hub %s, linux %s", names, hub.Job.Name, linux.Job.Name)
		}
	}
}

func TestRAMPreferenceFallsBackWhenThePeerCannotStartIt(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"busy", "stale", "unknown", "cache-miss", "cache-other-repo", "guest-unsupported",
		"image", "retry-selected", "retry-excluded"} {
		ciStore(t, func(w *store.Writer) error {
			registration := ramRegistration("head", "feature", "rust-test", "rust-clippy")
			peer := claimRunner("linux", 8192)
			switch c {
			case "busy":
				registerClaimed(t, w, reg("busy", "elsewhere", "busy"))
				claimedJob(t, w, claimRunner("linux", 8192))
			case "stale":
				peer.RAMFresh = false
			case "unknown":
				peer.Machine = nil
			case "cache-miss":
				peer.CacheGroups = &[]string{}
			case "cache-other-repo":
				peer.CacheGroups = ptr(publishedCacheGroups(&registration, "acme/other"))
			case "guest-unsupported":
				peer.RAMUnsupportedImages = []string{heldImage().Digest}
			case "image":
				peer.Images = nil

			}
			registerClaimed(t, w, registration)
			if strings.HasPrefix(c, "retry") {
				a := firstScheduled(t, w)
				selection := RunnerSelection{ExcludeRunners: []string{"linux"}}
				if c == "retry-selected" {
					selection = RunnerSelection{Runner: ptr("hub"), ExcludeRunners: []string{}}
				}
				a.RetryDecision = ptr(retryDecisionOf(&a, nil, selection))
				if err := w.Put(store.CIAttempts, AttemptKey(a.ID), &a); err != nil {
					return err
				}
			}
			if got := claimedJob(t, w, claimRunner("hub", 6144), peer).Attempt.Job.Name; got != "rust-test" {
				t.Errorf("%s: claimed %s", c, got)
			}
			return nil
		})
	}
}

func TestRAMPreferencePreservesPriorityBetweenRuns(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"earlier", "main"} {
		ciStore(t, func(w *store.Writer) error {
			requireTest(t, w)
			registerClaimed(t, w, reg("earlier", branch, "other"))
			registerClaimed(t, w, ramRegistration("head", "feature", "rust-clippy", "rust-test"))
			if got := claimedJob(t, w, claimRunner("linux", 8192), claimRunner("hub", 6144)).Attempt.SHA; got != "earlier" {
				t.Errorf("%s: claimed %s", branch, got)
			}
			return nil
		})
	}
}

func TestRAMPreferenceClaimsTheJobWithFewestCapableRunners(t *testing.T) {
	t.Parallel()
	runners := []struct {
		name string
		vm   uint64
	}{{"hub", 6144}, {"windows", 8192}, {"linux", 16384}}
	for i, expected := range []string{"client-windows", "rust-test", "rust-cli-blackbox"} {
		name, vm := runners[i].name, runners[i].vm
		for _, hubState := range []string{"free", "full", "low-memory"} {
			if name == "hub" && hubState != "free" {
				continue
			}
			for _, diskFirst := range []bool{true, false} {
				what := fmt.Sprintf("%s, %s, %v", name, hubState, diskFirst)
				ciStore(t, func(w *store.Writer) error {
					names := []string{"client-windows", "rust-test", "rust-test-branvil", "rust-cli-blackbox"}
					if diskFirst {
						names = append([]string{"disk"}, names...)
					}
					registration := reg("head", "main", names...)
					for j := range registration.Pipeline.Jobs {
						job := &registration.Pipeline.Jobs[j]
						maxMiB, tmpfs := uint32(4608), ptr(uint32(2048))
						switch job.Name {
						case "disk":
							continue
						case "client-windows":
							maxMiB, tmpfs = 3072, nil
						case "rust-cli-blackbox":
							maxMiB, tmpfs = 7200, nil
						}
						job.TmpfsMiB = tmpfs
						job.RAMWorkspace = &ci.RAMWorkspace{Paths: []string{"target"}, MaxMiB: maxMiB}
						job.Cache = &ci.CacheDef{Paths: []string{"target"}, KeyFiles: []string{}}
					}
					groups := publishedCacheGroups(&registration, registration.RepoPath)
					registerClaimed(t, w, registration)
					report := func(name string, vm uint64) ClaimRunner {
						r := claimRunner(name, vm)
						r.CacheGroups = ptr(slices.Clone(groups))
						r.Machine.TotalMemoryMiB, r.Machine.AvailableMemoryMiB = 32_768, 28_000
						if name == "hub" {
							r.HasFreeSlot = hubState != "full"
							if hubState == "low-memory" {
								r.Machine.AvailableMemoryMiB = 0
							}
						}
						return r
					}
					requester := report(name, vm)
					var peers []ClaimRunner
					for _, peer := range runners {
						if peer.name != name {
							peers = append(peers, report(peer.name, peer.vm))
						}
					}
					c, _, err := claimFor(w, requester, 60, ciT0, peers...)
					if err != nil || c == nil {
						t.Fatalf("no claim for %s: %v", what, err)
					}
					if c.Attempt.Job.Name != expected {
						t.Errorf("%s: claimed %s", what, c.Attempt.Job.Name)
					}
					if !requester.ramAllows(&c.Attempt, requester.Machine) {
						t.Errorf("%s: not in RAM", what)
					}
					return nil
				})
			}
		}
	}
}

func TestRAMPreferenceImprovesAdoptionWithoutDelayingTheCheckGroup(t *testing.T) {
	t.Parallel()
	// A two-slot workload with a warm cache and a supported guest. Keep the
	// command durations and both poll orders fixed across policies.
	type outcome struct{ adopted, maxWait, elapsed uint64 }
	seconds := func(s string) int64 { return must[time.Time](t)(base.ParseRFC3339(s)).Unix() }
	for _, c := range []struct {
		branch, firstPoller string
		names               []string
	}{
		{"feature", "hub", []string{"rust-test", "rust-clippy"}},
		{"main", "linux", []string{"rust-clippy", "rust-test"}},
	} {
		run := func(preferRAM, cacheReported bool) outcome {
			var out outcome
			ciStore(t, func(w *store.Writer) error {
				registration := ramRegistration("head", c.branch, c.names...)
				var groups *[]string
				if cacheReported {
					groups = ptr(publishedCacheGroups(&registration, registration.RepoPath))
				}
				registerClaimed(t, w, registration)
				var runners [2]ClaimRunner
				for i, r := range []struct {
					name string
					vm   uint64
				}{{"hub", 6144}, {"linux", 8192}} {
					runners[i] = claimRunner(r.name, r.vm)
					runners[i].RAMFresh, runners[i].CacheGroups = preferRAM, groups
				}
				first := 0
				if c.firstPoller == "linux" {
					first = 1
				}
				type executed struct {
					ram      bool
					duration uint64
					claim    *Claimed
				}
				var done []executed
				for _, index := range []int{first, 1 - first} {
					report := runners[index]
					claimed, _, err := claimFor(w, report, 300, ciT0, runners[1-index])
					if err != nil || claimed == nil {
						t.Fatalf("no claim: %v", err)
					}
					a := &claimed.Attempt
					ram := a.Job.RAMWorkspace != nil &&
						a.Job.RAMWorkspace.MemoryAllows(a.Job.TmpfsMiB, a.Allocation.VMMemoryMiB, report.Limits, report.Machine)
					duration := uint64(30)
					if a.Job.Name == "rust-test" {
						duration = 90
					}
					done = append(done, executed{ram, duration, claimed})
				}
				slices.SortStableFunc(done, func(x, y executed) int { return compareUint(x.duration, y.duration) })
				for _, e := range done {
					a := must[*Attempt](t)(finish(w, e.claim, "success", ci.ResultInfo{}, Later(ciT0, e.duration)))
					if *a.StartedAt != ciT0 {
						t.Errorf("started at %s", *a.StartedAt)
					}
					started := seconds(*a.StartedAt)
					out.maxWait = max(out.maxWait, uint64(started-seconds(a.CreatedAt)))
					out.elapsed = max(out.elapsed, uint64(started-seconds(ciT0))+*DurationSecs(a))
					if e.ram {
						out.adopted++
					}
				}
				return nil
			})
			return out
		}
		for _, cacheReported := range []bool{false, true} {
			if before := run(false, cacheReported); before != (outcome{0, 0, 90}) {
				t.Errorf("%s, cache reported %v: without RAM %v", c.branch, cacheReported, before)
			}
			if after := run(true, cacheReported); after != (outcome{1, 0, 90}) {
				t.Errorf("%s, cache reported %v: with RAM %v", c.branch, cacheReported, after)
			}
		}
	}
}

func TestWindowsCommitAdmissionReservesTheFullVMUntilItStarts(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		limits := ciLimits()
		limits.MaxJobs, limits.MaxMemoryMiB, limits.MemoryReservePercent = 2, 8192, 10
		claimAt := func(now string, commit, available uint64, started ...string) (*Claimed, *ResourceWait) {
			t.Helper()
			machine := &ci.Machine{LogicalCPUs: 16, TotalMemoryMiB: 32768, AvailableMemoryMiB: available,
				Commit: &ci.CommitMemory{AvailableMiB: commit, StartedAttempts: append([]string{}, started...)}}
			c, wait, err := claimImages(w, "windows", 300, now, []ci.Image{heldImage()}, limits, machine)
			if err != nil {
				t.Fatal(err)
			}
			return c, wait
		}
		deferralOf := func(id string) ResourceDeferral {
			return must[*Attempt](t)(GetAttempt(&w.Reader, id)).RunnerDeferrals["windows"]
		}
		registerClaimed(t, w, reg("sha", "main", "first", "second"))
		unclaimed, wait := claimAt(ciT0, 11596, 24576)
		if unclaimed != nil || wait == nil || wait.CPUShortfall != 0 || wait.MemoryShortfallMiB != 0 || wait.CommitShortfallMiB != 1 {
			return fmt.Errorf("%v %+v", unclaimed, wait)
		}
		// The host keeps 3277 MiB once and each pending VM needs 8192 + 128 MiB.
		first, _ := claimAt(ciT0, 16989, 24576)
		if first == nil {
			return fmt.Errorf("first claim refused")
		}
		if c, reason := claimAt(ciT0, 16989, 22320); c != nil || reason == nil || reason.MemoryShortfallMiB != 0 || reason.CommitShortfallMiB != 2928 {
			return fmt.Errorf("second claimed=%v wait=%+v", c != nil, reason)
		}
		if unclaimed, wait = claimAt(ciT2, 15821, 24576); unclaimed != nil || wait.CommitShortfallMiB != 4096 {
			return fmt.Errorf("%v %+v", unclaimed, wait)
		}
		_, same := claimAt(Later(ciT2, 2), 15821, 24000)
		deferral := deferralOf(same.AttemptID)
		if deferral.At != ciT2 || deferral.Machine.AvailableMemoryMiB != 24576 || same.CommitShortfallMiB != 4096 {
			t.Errorf("deferral %+v, wait %+v", deferral, same)
		}
		_, early := claimAt(Later(ciT2, 59), 16845, 23500)
		if early.CommitShortfallMiB != 3072 || !sameJSON(deferralOf(early.AttemptID), deferral) {
			t.Errorf("early %+v", early)
		}
		updatedAt := Later(ciT2, 60)
		if _, changed := claimAt(updatedAt, 16845, 23500); changed.CommitShortfallMiB != 3072 {
			t.Errorf("changed %+v", changed)
		}
		second, _ := claimAt(Later(ciT2, 62), 11597, 24576, first.Attempt.ID)
		if second == nil || second.Attempt.Job.Name == first.Attempt.Job.Name {
			return fmt.Errorf("second %v", second)
		}
		deferral = second.Attempt.RunnerDeferrals["windows"]
		if deferral.At != updatedAt || deferral.CommitShortfallMiB != 3072 || deferral.Machine.AvailableMemoryMiB != 23500 {
			t.Errorf("second's deferral %+v", deferral)
		}
		return nil
	})
}

func TestCommitReleasedWhenAttemptEnds(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		registerClaimed(t, w, reg("sha", "main", "first", "second"))
		runner := claimRunner("windows", 8192)
		runner.Limits.MaxJobs = 2
		runner.Limits.MemoryReservePercent = 0
		runner.MemberUsage = MemberUsage{Usage: ci.Usage{Slots: 1, MemoryMiB: 512}, PendingCommitMiB: ci.PendingCommitMiB(512)}
		runner.Machine.Commit = &ci.CommitMemory{AvailableMiB: 8320 + ci.PendingCommitMiB(512) - 1, StartedAttempts: []string{}}
		if c, wait, err := claimFor(w, runner, 300, ciT0); err != nil || c != nil || wait == nil || wait.CommitShortfallMiB != 1 {
			return fmt.Errorf("member reservation: %+v %v", wait, err)
		}
		runner.Machine.Commit.AvailableMiB = 8320
		runner.MemberUsage.PendingCommitMiB = 0
		first, _, err := claimFor(w, runner, 60, ciT0)
		if first == nil || err != nil {
			return fmt.Errorf("started member VM blocked CI: %v", err)
		}
		must[*Attempt](t)(finish(w, first, "success", ci.ResultInfo{}, ciT0))
		if second, _, err := claimFor(w, runner, 300, ciT2); err != nil || second == nil {
			return fmt.Errorf("reservation retained: %v", err)
		}
		return nil
	})
}

func TestProtectedRunnerStartupFailureRetriesElsewhereBeforeFallingBack(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		registerClaimed(t, w, reg("sha", "main", "test"))
		runner := func(name string) ClaimRunner {
			return ClaimRunner{Name: name, Images: []ci.Image{heldImage()}, Limits: ciLimits(), HasFreeSlot: true}
		}
		claimAt := func(name, now string, peers ...ClaimRunner) *Claimed {
			t.Helper()
			c, _, err := claimFor(w, runner(name), 60, now, peers...)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		first := claimAt("windows", ciT0)
		must[*Attempt](t)(finish(w, first, "startup_failure", ci.ResultInfo{}, ciT0))
		until := Later(ciT0, runnerRetryGraceSecs)
		if claimAt("windows", ciT0) != nil || claimAt("windows", until, runner("linux")) != nil {
			t.Error("the failed runner took the retry while another could")
		}
		second := claimAt("linux", ciT0)
		if second.Attempt.AutoRetry.Number != 1 {
			t.Errorf("second %+v", second.Attempt.AutoRetry)
		}
		ended := must[*Attempt](t)(finish(w, second, "success", ci.ResultInfo{}, ciT0))
		history := must[[]Attempt](t)(AttemptsOf(&w.Reader, "repo_1", "sha"))
		recovery := ended.RunnerRecovery(history)
		if recovery == nil || recovery.FailedAttempt != first.Attempt.ID || recovery.FailedRunner != "windows" ||
			recovery.SuccessfulRunner != "linux" {
			t.Errorf("recovery %+v", recovery)
		}

		registerClaimed(t, w, reg("solo", "main", "test"))
		first = claimAt("windows", ciT0)
		must[*Attempt](t)(finish(w, first, "timed_out", ci.ResultInfo{}, ciT0))
		if claimAt("windows", ciT0) != nil {
			t.Error("the failed runner took the retry during the grace")
		}
		fallback := claimAt("windows", until)
		if fallback.Attempt.AutoRetry.Number != 1 || *fallback.Attempt.Runner != "windows" {
			t.Errorf("fallback %+v", fallback.Attempt)
		}
		return nil
	})
}

func TestResourceClaimsRouteToARunnerThatFitsAndReserveTheHead(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		limits := ciLimits()
		limits.MemoryReservePercent, limits.MaxJobs, limits.MaxMemoryMiB = 0, 2, 8192
		machine := func(total, available uint64) *ci.Machine {
			return &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: total, AvailableMemoryMiB: available}
		}
		takeAs := func(runner string, m *ci.Machine, now string) (*Claimed, *ResourceWait) {
			t.Helper()
			c, wait, err := claimImages(w, runner, 60, now, []ci.Image{heldImage()}, limits, m)
			if err != nil {
				t.Fatal(err)
			}
			return c, wait
		}
		for _, sample := range []struct {
			name string
			peak *uint64
		}{
			{"heavy", ptr(uint64(6000))},
			{"light", ptr(uint64(3000))},
			// A host-only sample from a runner without guest telemetry must
			// leave the fallback at the configured VM allocation.
			{"cold", nil},
		} {
			registerClaimed(t, w, reg(sample.name, "sample", sample.name))
			c, _ := takeAs("sampling", nil, ciT0)
			must[*Attempt](t)(finish(w, c, "success", ci.ResultInfo{PeakMemoryMiB: ptr(uint64(8192)),
				Resources: &ci.AttemptResources{GuestPeakMemoryMiB: sample.peak}}, ciT1))
		}
		registerClaimed(t, w, reg("queued", "feature", "heavy", "light", "cold"))
		blocked, reason := takeAs("busy-small", machine(8500, 3500), ciT0)
		if blocked != nil {
			t.Fatal("light would take the head's reserved memory")
		}
		if reason.Job != "heavy" || reason.CPUShortfall != 0 || reason.MemoryShortfallMiB != 2500 {
			t.Errorf("reason %+v", reason)
		}
		deferral := func(id, runner string) ResourceDeferral {
			return must[*Attempt](t)(GetAttempt(&w.Reader, id)).RunnerDeferrals[runner]
		}
		firstDeferral := deferral(reason.AttemptID, "busy-small")
		if firstDeferral.At != ciT0 {
			t.Errorf("first deferral %+v", firstDeferral)
		}
		for _, c := range []struct{ seconds, available uint64 }{{2, 3501}, {59, 4000}, {60, 3500}} {
			blocked, live := takeAs("busy-small", machine(8500, c.available), Later(ciT0, c.seconds))
			if blocked != nil || live.MemoryShortfallMiB != 6000-c.available {
				t.Errorf("%+v: %v %+v", c, blocked, live)
			}
			if !sameJSON(deferral(reason.AttemptID, "busy-small"), firstDeferral) {
				t.Errorf("%+v: the deferral was rewritten", c)
			}
		}
		if blocked, _ := takeAs("busy-large", machine(9000, 3500), ciT0); blocked != nil {
			t.Error("starting light would consume the head's OS memory reserve")
		}
		updatedAt := Later(ciT0, 60)
		if blocked, _ := takeAs("busy-small", machine(8500, 4000), updatedAt); blocked != nil {
			t.Error("still blocked")
		}
		if older, _ := takeAs("busy-small", machine(8500, 3500), ciT0); older != nil {
			t.Error("older report")
		}
		light, _ := takeAs("small-machine", machine(5500, 3500), ciT1)
		if light.Attempt.Job.Name != "light" || light.Attempt.Allocation.ReservedMemoryMiB != 3000 {
			t.Errorf("light %+v", light.Attempt)
		}
		claimed, _ := takeAs("idle", machine(8500, 8500), ciT2)
		heavy := must[*Attempt](t)(GetAttempt(&w.Reader, claimed.Attempt.ID))
		if heavy.Job.Name != "heavy" || heavy.Allocation.ReservedMemoryMiB != 6000 {
			t.Errorf("heavy %+v", heavy)
		}
		wantClaim := RunnerClaim{Machine: snapshotOf(machine(8500, 8500)), MemorySamples: ptr(uint64(1)),
			Budget: &ClaimBudget{MemoryReserveMiB: 0, RemainingCPUs: 4, RemainingMemoryMiB: 2500}}
		if !sameJSON(heavy.RunnerClaim, &wantClaim) {
			t.Errorf("heavy's claim %+v", heavy.RunnerClaim)
		}
		last := heavy.RunnerDeferrals["busy-small"]
		if len(heavy.RunnerDeferrals) != 3 || last.At != updatedAt || last.MemoryShortfallMiB != 2000 ||
			last.Machine.AvailableMemoryMiB != 4000 {
			t.Errorf("heavy's deferrals %+v", heavy.RunnerDeferrals)
		}
		cold, _ := takeAs("unknown", nil, ciT2)
		if got := cold.Attempt.RunnerDeferrals["small-machine"].MemoryShortfallMiB; got != limits.MaxMemoryMiB-3500 {
			t.Errorf("cold's shortfall on small-machine %d", got)
		}
		if cold.Attempt.Allocation.ReservedMemoryMiB != limits.MaxMemoryMiB {
			t.Errorf("cold's allocation %+v", cold.Attempt.Allocation)
		}
		if !sameJSON(cold.Attempt.RunnerClaim, &RunnerClaim{MemorySamples: ptr(uint64(0))}) {
			t.Errorf("cold's claim %+v", cold.Attempt.RunnerClaim)
		}
		return nil
	})
}

func TestResourceClaimsCountHeldAllocationsAndKeepTheDefaultCPUCapacity(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		registerClaimed(t, w, reg("queued", "feature", "a", "b", "c"))
		claimWith := func(limits ci.JobLimits, now string) (*Claimed, *ResourceWait) {
			t.Helper()
			machine := &ci.Machine{LogicalCPUs: 4, TotalMemoryMiB: 20000, AvailableMemoryMiB: 20000}
			c, wait, err := claimImages(w, "r", 60, now, []ci.Image{heldImage()}, limits, machine)
			if err != nil {
				t.Fatal(err)
			}
			return c, wait
		}
		limits := ciLimits()
		limits.MaxJobs = 3
		if first, _ := claimWith(limits, ciT0); first.Attempt.Job.Name != "a" {
			t.Errorf("first %s", first.Attempt.Job.Name)
		}
		for _, name := range []string{"b", "c"} {
			c, _ := claimWith(limits, ciT1)
			d := c.Attempt.RunnerDeferrals["r"]
			if c.Attempt.Job.Name != name || d.CPUShortfall != 0 {
				t.Errorf("%s: %s %+v", name, c.Attempt.Job.Name, d)
			}
		}
		return nil
	})
}

func TestInventoryFiltersClaimsAndMissingImagesExpire(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		registerClaimed(t, w, reg("s1", "feature", "test"))
		queued := firstScheduled(t, w)
		image := ci.Image{Reference: "wrong/image", Architecture: "arm64", Digest: "sha256:test"}
		claimWith := func(images ...ci.Image) *Claimed {
			t.Helper()
			c, _, err := claimImages(w, "r", 60, ciT0, images, ciLimits(), nil)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		if claimWith() != nil || claimWith(image) != nil {
			t.Error("claimed without the image")
		}
		image.Reference, image.Architecture = queued.Job.Image, "ppc64"
		if claimWith(image) != nil {
			t.Error("claimed with an unsupported architecture")
		}
		image.Architecture = "amd64"
		if claimWith(image) == nil {
			t.Error("not claimed with the image")
		}
		registerClaimed(t, w, reg("s2", "feature", "test"))
		changed := must[[][2]string](t)(FailUnavailable(w, ciT1, ciT2, func(a *Attempt) []CINotice {
			return []CINotice{{"runner_image_missing", map[string]string{"runner": "r", "cpu": "amd64"}}}
		}))
		if len(changed) == 0 {
			t.Error("nothing failed")
		}
		failed := must[[]Attempt](t)(AttemptsOf(&w.Reader, "repo_1", "s2"))
		if !slices.ContainsFunc(failed, func(a Attempt) bool {
			return a.concluded("startup_failure") && strings.Contains(*a.Details, "amd64")
		}) {
			t.Errorf("failed %+v", failed)
		}
		return nil
	})
}

func TestWindowsQueueSeparatesNetworkPoliciesForTheSameImage(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		for _, name := range []string{"online", "offline"} {
			r := reg(name, name, "test")
			r.Network = name == "online"
			r.Pipeline.Jobs[0].OS = ci.Windows
			if _, err := Register(w, r, 10, ciT0); err != nil {
				return err
			}
		}
		runner := claimRunner("windows", 8192)
		runner.Images[0].OS = ci.Windows
		for _, name := range []string{"offline", "online"} {
			runner.Name = name
			runner.Images[0].PublicNetwork = name == "online"
			got, _, err := claimFor(w, runner, 60, ciT0)
			if err != nil {
				return err
			}
			if got == nil || got.Attempt.Network != runner.Images[0].PublicNetwork || got.Attempt.SHA != name {
				return fmt.Errorf("%s runner claimed %+v", name, got)
			}
		}
		return nil
	})
}

func TestCommitDeferralReturnsBranchCheckToQueue(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		registerClaimed(t, w, reg("sha", "feature", "test"))
		runner := claimRunner("one", 8192)
		runner.Machine.Commit = &ci.CommitMemory{AvailableMiB: 12000, StartedAttempts: []string{}}
		first := claimedJob(t, w, runner)
		stopped, err := finish(w, first, "commit_deferred", ci.ResultInfo{}, ciT0)
		if err != nil {
			return err
		}
		if stopped.Conclusion == nil || *stopped.Conclusion != "cancelled" {
			return fmt.Errorf("unexpected conclusion: %v", stopped.Conclusion)
		}
		runner.Machine.Commit.AvailableMiB = 8192
		if c, wait, err := claimFor(w, runner, 60, ciT0); err != nil || c != nil || wait == nil || wait.CommitShortfallMiB == 0 {
			return fmt.Errorf("expected commit wait: %+v %v", wait, err)
		}
		other, _, err := claimFor(w, claimRunner("two", 8192), 60, ciT0)
		if err != nil || other == nil {
			return fmt.Errorf("no alternate claim: %v", err)
		}
		a := other.Attempt
		if a.Seq != first.Attempt.Seq || a.ID == first.Attempt.ID || a.AutoRetry != nil || a.CacheScope != first.Attempt.CacheScope || a.Allocation == nil {
			return fmt.Errorf("lost queue position or allocation: %s", a.ID)
		}
		_, err = finish(w, other, "success", ci.ResultInfo{}, ciT0)
		return err
	})
}

func TestCommitDeferralPreservesProtectedRetry(t *testing.T) {
	t.Parallel()
	ciStore(t, func(w *store.Writer) error {
		requireTest(t, w)
		registerClaimed(t, w, reg("sha", "main", "test"))
		failed := claimRunner("failed", 8192)
		other := claimRunner("other", 8192)
		first := claimedJob(t, w, failed)
		if _, err := finish(w, first, "startup_failure", ci.ResultInfo{}, ciT0); err != nil {
			return err
		}
		retry := claimedJob(t, w, other)
		if _, err := finish(w, retry, ci.CommitDeferred, ci.ResultInfo{}, ciT0); err != nil {
			return err
		}
		if c, _, err := claimFor(w, failed, 60, ciT0); err != nil || c != nil {
			return fmt.Errorf("lost preference: %v", err)
		}
		claimedJob(t, w, other)
		if _, err := InterruptRunning(w, nil, "stopped", ciT0); err != nil {
			return err
		}
		resumed := claimedJob(t, w, other)
		if _, err := finish(w, resumed, ci.CommitDeferred, ci.ResultInfo{}, ciT0); err != nil {
			return err
		}
		next := claimedJob(t, w, other)
		if !next.Attempt.AfterInterrupt || next.Attempt.AutoRetry == nil || next.Attempt.AutoRetry.Number != 1 {
			return fmt.Errorf("changed retry budget")
		}
		if _, err := Cancel(w, next.Attempt.ID, "owner", ciT0); err != nil {
			return err
		}
		if _, err := finish(w, next, ci.CommitDeferred, ci.ResultInfo{}, ciT0); err != nil {
			return err
		}
		if c, _, err := claimFor(w, other, 60, ciT0); err != nil || c != nil {
			return fmt.Errorf("cancelled work returned: %v", err)
		}
		return nil
	})
}
