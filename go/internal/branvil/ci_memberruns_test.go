package branvil

import (
	"fmt"
	"net/http"
	"slices"

	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

func TestMemberRunCapacityUsesCurrentLimitsAndRequiresAnOnlineMachineReport(t *testing.T) {
	t.Parallel()
	a, _ := ciServiceApp(t)
	runnerMembers(t, a, "runner")
	capacity := func() []RemoteMemberCapacity {
		t.Helper()
		got := must[*MemberRunCapacity](t)(read(a.Store, func(r *store.Reader) (*MemberRunCapacity, error) {
			return a.memberRunCapacity(r, false)
		}))
		return got.Remote
	}
	if got := capacity(); len(got) != 0 {
		t.Fatalf("a runner without member runs offers %+v", got)
	}
	if err := a.SetRunnerMemberRuns("runner", true); err != nil {
		t.Fatal(err)
	}
	limits := a.ci.settings.Limits()
	limits.MemoryReservePercent = 20
	if err := a.SetRunnerLimits("runner", limits); err != nil {
		t.Fatal(err)
	}
	if got := capacity(); got[0].Total != nil {
		t.Fatalf("an unreported runner has a total %+v", got[0].Total)
	}
	a.ReportRunner("runner", "", testReport())
	if got := capacity(); got[0].Total != nil {
		t.Fatalf("a report without its machine has a total %+v", got[0].Total)
	}
	report := testReport()
	report.Accept = false
	report.Machine = &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 10000}
	a.ReportRunner("runner", "", report)
	if total := capacity()[0].Total; total == nil || total.MemoryMiB != 8000 {
		t.Fatalf("total %+v", total)
	}
	limits.MemberCPUs = 4
	if err := a.SetRunnerLimits("runner", limits); err != nil {
		t.Fatal(err)
	}
	candidates := capacity()
	if candidates[0].Allocation.CPUs != 4 || candidates[0].Ready != nil {
		t.Fatalf("after the limits changed: %+v", candidates[0])
	}
	report.Accept = true
	report.MemberRuns = &ci.MemberInventory{Checkouts: []string{}}
	a.ReportRunner("runner", "", report)
	if capacity()[0].Ready != nil {
		t.Fatal("a runner without a member snapshot is ready")
	}
	report.MemberRuns.Snapshots = []string{"ready"}
	report.Version = "different-version"
	a.ReportRunner("runner", "", report)
	if capacity()[0].Ready != nil {
		t.Fatal("a runner of another build is ready")
	}
	report.Version = base.BuildVersion()
	a.ReportRunner("runner", "", report)
	if capacity()[0].Ready == nil {
		t.Fatal("the runner is not ready")
	}
	age(a, "runner", (ci.MemberLeaseSecs+1)*time.Second)
	if capacity()[0].Ready != nil {
		t.Fatal("a runner silent for longer than a lease is ready")
	}
	if err := a.SetRunnerMemberRuns("runner", false); err != nil {
		t.Fatal(err)
	}
	if got := capacity(); len(got) != 0 {
		t.Fatalf("a runner switched off offers %+v", got)
	}
	if err := a.SetRunnerMemberRuns("runner", true); err != nil {
		t.Fatal(err)
	}
	a.runnerStopped("runner")
	if capacity()[0].Total != nil {
		t.Fatal("a stopped runner has a total")
	}
}

type schedulingHost struct {
	// ownerHost has no live session, no owner token and no client release.
	ownerHost
	mu               sync.Mutex
	running, waiting uint64
}

func (h *schedulingHost) place(maxJobs uint32) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting == 0 || h.running >= uint64(maxJobs) {
		return false
	}
	h.running++
	h.waiting--
	return true
}

func (h *schedulingHost) MemberSamples(string, uint8, uint32) ([]RunSample, error) { return nil, nil }

func (h *schedulingHost) MemberUsage(string, *ci.Machine) MemberUsage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return MemberUsage{Usage: ci.Usage{Slots: h.running}}
}

func (h *schedulingHost) MemberWorkWaiting() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.waiting > 0
}

func (h *schedulingHost) MemberSubjects(string) []string       { return nil }
func (h *schedulingHost) MemberSubjectClosed(string)           {}
func (h *schedulingHost) MemberRunnerDeleted(string, []string) {}
func (h *schedulingHost) PlaceHubMemberRun(c *MemberRunCapacity) bool {
	return h.place(c.Limits.MaxMemberRuns)
}

func (h *schedulingHost) MemberRunsForRunner(runner string, _ *ci.RunnerReport, capacity *MemberRunCapacity) *ci.ClaimedWork {
	if capacity == nil {
		return nil
	}
	for _, candidate := range capacity.Remote {
		if candidate.Name == runner && candidate.Ready != nil && h.place(candidate.Ready.Limits.MaxMemberRuns) {
			return &ci.ClaimedWork{Work: ci.WorkMember, Claim: &ci.MemberClaim{ID: "fixture", LeaseSecs: 60}, Keep: []string{}}
		}
	}
	return nil
}

func (h *schedulingHost) MemberRunnerRequest(http.ResponseWriter, *http.Request, string, MemberRunnerRoute) {
	panic("this fixture does not serve runner member requests")
}

func TestCIAndMemberRunsHaveIndependentSlotsWhenTheHubOrARemoteRunnerPolls(t *testing.T) {
	t.Parallel()
	const ciQueued = "2026-01-02T00:00:00.000Z"
	for _, runner := range []string{HubRunnerName, "fixture-runner"} {
		for _, membersFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/membersFirst=%t", runner, membersFirst), func(t *testing.T) {
				a, _ := ciServiceApp(t)
				host := &schedulingHost{}
				a.SetHost(host)
				limits := a.ci.settings.Limits()
				limits.MaxMemberRuns = 2
				limits.MaxJobs, limits.MaxCPUs, limits.MaxMemoryMiB = 1, 1, 1024
				settings := a.ci.settings
				for _, err := range []error{
					settings.SetLimits(runner, limits), settings.SetCIEnabled(runner, true),
					settings.SetMemberRunsEnabled(runner, true),
				} {
					if err != nil {
						t.Fatal(err)
					}
				}
				if runner != HubRunnerName {
					if err := settings.SetMemberRunsEnabled(HubRunnerName, false); err != nil {
						t.Fatal(err)
					}
				}
				var member *Member
				if err := a.Store.Write(func(w *store.Writer) error {
					var err error
					if member, err = InsertMember(w, NewMember{Name: runner, Kind: MemberRunner}); err != nil {
						return err
					}
					putCIRepo(t, w, 0)
					jobs := []ci.JobDef{}
					for n := range 2 {
						job := ciJob(fmt.Sprintf("build-%02d", n))
						job.TimeoutSecs = nil
						jobs = append(jobs, job)
					}
					if _, err := Register(w, Registration{Repo: "repo_1", RepoPath: "acme/demo", SHA: "head", Tree: ptr("tree"),
						Branch: "main", Pipeline: PipelineState{State: PipelineJobs, Jobs: jobs}, Inputs: map[string]string{}}, 20, ciQueued); err != nil {
						return err
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}

				report := ci.RunnerReport{Version: base.BuildVersion(), MaxJobs: 1, Architecture: "amd64",
					Executor: "fixture", ExecutorState: ci.ExecutorReady, Images: []ci.Image{}, Accept: true,
					Machine: &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 16384, AvailableMemoryMiB: 16384}}
				report.Images = []ci.Image{heldImage()}
				// The Hub's CI subprocess has no remote member worker.
				if runner != HubRunnerName {
					report.MemberRuns = &ci.MemberInventory{Snapshots: []string{"fixture-image"}, Checkouts: []string{}}
				}
				// A low disk report blocks both kinds of work, even after a failed
				// sample or a partial recovery. The queued jobs survive.
				skew := 20 * time.Second
				if membersFirst {
					skew = -skew
				}
				host.waiting = 1
				for _, free := range []uint64{64<<30 - 1, 0, 64 << 30, 80<<30 - 1} {
					machine := *report.Machine
					machine.Disk = &ci.Disk{Total: 256 << 30, Available: free, MeasuredAt: time.Now().Add(skew)}
					if free == 0 {
						machine.Disk = nil
					}
					report.Machine = &machine
					answer, err := a.Claim(t.Context(), &caller{member: member}, report)
					if _, claimed := answer.(*ClaimView); err != nil || claimed || host.running != 0 {
						t.Fatalf("paused: %v %v", answer, err)
					}
					view, err := a.RunnerDiagnostics(nil)
					if err != nil || len(view.Runners) != 1 || !view.Runners[0].DiskPaused || len(view.Runners[0].DiskWait) != 1 || view.Runners[0].DiskWait[0] != "acme/demo" {
						t.Fatalf("paused diagnostics: %+v %v", view, err)
					}
				}
				host.waiting = 0
				recovered := *report.Machine
				recovered.Disk = &ci.Disk{Total: 256 << 30, Available: 80 << 30, MeasuredAt: time.Now().Add(skew)}
				report.Machine = &recovered
				claimCI := func() {
					t.Helper()
					first, err := a.Claim(t.Context(), &caller{member: member}, report)
					if _, ok := first.(*ClaimView); err != nil || !ok {
						t.Fatalf("%s: first CI claim %v %v", runner, first, err)
					}
					report.RunningJobs = 1
				}
				if !membersFirst {
					claimCI()
				}
				host.waiting = 3
				for n := range 2 {
					answer, err := a.Claim(t.Context(), &caller{member: member}, report)
					if err != nil || host.MemberUsage(runner, report.Machine).Slots != uint64(n+1) {
						t.Fatalf("%s: member claim %d: %v %v", runner, n, answer, err)
					}
					if runner != HubRunnerName {
						work, ok := answer.(*ci.ClaimedWork)
						if !ok || work.Work != ci.WorkMember {
							t.Fatalf("remote claim: %v", answer)
						}
					}
				}
				if membersFirst {
					claimCI()
				}
				// The active attempt counts even if the next report is stale.
				report.RunningJobs = 0
				if extra, err := a.Claim(t.Context(), &caller{member: member}, report); err != nil || extra != nil || host.running != 2 {
					t.Fatalf("extra claim %v %v", extra, err)
				}
			})
		}
	}
}

func TestDiskAdmissionBoundaries(t *testing.T) {
	now := time.Now()
	for _, prior := range []bool{false, true} {
		for _, disk := range []*ci.Disk{nil, {}, {Total: 1, Used: 2}, {Total: 100 << 30, Used: 30 << 30, Available: 80 << 30}} {
			if diskPaused(prior, &ci.Machine{Disk: disk}) != prior {
				t.Fatalf("prior=%v invalid disk=%v", prior, disk)
			}
		}
		for _, boundary := range []int64{64, 80, 96, 128} {
			for _, delta := range []int64{-1, 0, 1} {
				free := uint64((boundary << 30) + delta)
				m := &ci.Machine{Disk: &ci.Disk{Total: 256 << 30, Available: free, MeasuredAt: now}}
				want := free < 64<<30 || prior && free < 80<<30
				if diskPaused(prior, m) != want {
					t.Fatalf("prior=%v free=%d", prior, free)
				}
			}
		}
	}
}

func TestQueuedJobUsesAnotherMachineDuringDiskPause(t *testing.T) {
	a, _ := ciServiceApp(t)
	runnerMembers(t, a, HubRunnerName, "peer")
	for _, name := range []string{HubRunnerName, "peer"} {
		if err := a.ci.settings.SetCIEnabled(name, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Store.Write(func(w *store.Writer) error { putCIRepo(t, w, 0); return nil }); err != nil {
		t.Fatal(err)
	}
	registerTest(t, a, ciT0)
	report := testReport()
	report.Architecture = "amd64"
	report.Images = []ci.Image{heldImage()}
	report.Machine = &ci.Machine{LogicalCPUs: 16, TotalMemoryMiB: 32768, AvailableMemoryMiB: 32768, Disk: &ci.Disk{Total: 256 << 30, Available: 63 << 30, MeasuredAt: time.Now().Add(20 * time.Second)}}
	a.ReportRunner(HubRunnerName, "", report)
	peer := *report.Machine
	peer.Disk = &ci.Disk{Total: 256 << 30, Available: 64 << 30, MeasuredAt: time.Now()}
	report.Machine = &peer
	a.ReportRunner("peer", "", report)
	age(a, HubRunnerName, ramReportMaxAge+time.Second)
	view, err := a.RunnerDiagnostics(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range view.Runners {
		if len(r.DiskWait) > 0 || r.Name == HubRunnerName && (!r.DiskPaused || r.Machine.Disk != nil) {
			t.Fatalf("unexpected diagnostic %+v", r)
		}
	}
	answer, err := a.Claim(t.Context(), &caller{member: &Member{Name: "peer", Kind: MemberRunner}}, report)
	if _, ok := answer.(*ClaimView); !ok || err != nil {
		t.Fatalf("peer claim: %v %v", answer, err)
	}
}

func TestHubDiskSampleControlsCIAlternatives(t *testing.T) {
	a, _ := ciServiceApp(t)
	runnerMembers(t, a, HubRunnerName)
	if err := a.ci.settings.SetCIEnabled(HubRunnerName, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	low := &ci.Disk{Total: 256 << 30, Used: 204 << 30, Available: 52 << 30, MeasuredAt: now.Add(-time.Second)}
	high := &ci.Disk{Total: 512 << 30, Used: 432 << 30, Available: 80 << 30, MeasuredAt: now}
	for _, tc := range []struct {
		member, runner, want *ci.Disk
		paused               bool
	}{
		{low, high, low, true}, {high, high, high, false}, {high, low, low, true},
	} {
		a.SetHubRunner(HubRunner{MemberDisk: func() *ci.Disk { return tc.member }})
		report := testReport()
		report.Machine = &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 16384, Disk: tc.runner}
		a.ReportRunner(HubRunnerName, "", report)
		view := must[*RunnerDiagnostics](t)(a.RunnerDiagnostics(nil))
		row := view.Runners[0]
		if row.DiskPaused != tc.paused || row.Machine.Disk == nil || *row.Machine.Disk != *tc.want {
			t.Fatalf("member %v, CI %v: got %+v, paused %v", tc.member, tc.runner, row.Machine.Disk, row.DiskPaused)
		}
		alternatives := must[[]ClaimRunner](t)(read(a.Store, func(r *store.Reader) ([]ClaimRunner, error) { return a.onlineAlternatives(r, "peer") }))
		if (len(alternatives) == 0) != tc.paused {
			t.Fatalf("paused %v, alternatives %v", tc.paused, alternatives)
		}
	}
}

type memberBootHost struct{ schedulingHost }

func (*memberBootHost) MemberUsage(runner string, machine *ci.Machine) MemberUsage {
	if runner != "windows" {
		return MemberUsage{}
	}
	usage := MemberUsage{Usage: ci.Usage{Slots: 1, MemoryMiB: 4096}}
	if machine != nil && machine.Commit != nil && !slices.Contains(machine.Commit.StartedMemberRuns, "run-1") {
		usage.PendingCommitMiB = ci.PendingCommitMiB(4096)
	}
	return usage
}

func TestClaimReservesMemberBootUntilReportedStarted(t *testing.T) {
	a, _ := ciServiceApp(t)
	a.SetHost(&memberBootHost{})
	const runner = "windows"
	runnerMembers(t, a, runner)
	if err := a.ci.settings.SetCIEnabled(runner, true); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Write(func(w *store.Writer) error { putCIRepo(t, w, 0); return nil }); err != nil {
		t.Fatal(err)
	}
	registerTest(t, a, ciT0)
	limits, _ := a.ci.settings.RunnerLimits(runner)
	report := testReport()
	report.Architecture = "amd64"
	report.Images = []ci.Image{heldImage()}
	report.Machine = &ci.Machine{LogicalCPUs: 16, TotalMemoryMiB: 32768, AvailableMemoryMiB: 32768}
	caller := &caller{member: &Member{Name: runner, Kind: MemberRunner}}
	// The same sample fits the CI job alone, but not a pending member VM as well.
	available := ci.PendingCommitMiB(limits.MaxMemoryMiB) + limits.MemoryReserveMiB(report.Machine.TotalMemoryMiB)
	report.Machine.Commit = &ci.CommitMemory{AvailableMiB: available}
	if got, err := a.Claim(t.Context(), caller, report); err != nil || got != nil {
		t.Fatalf("before boot: %T, %v", got, err)
	}
	report.Machine.Commit = &ci.CommitMemory{AvailableMiB: available, StartedMemberRuns: []string{"run-1"}}
	got, err := a.Claim(t.Context(), caller, report)
	if _, ok := got.(*ClaimView); err != nil || !ok {
		t.Fatalf("after boot: %T, %v", got, err)
	}
}
