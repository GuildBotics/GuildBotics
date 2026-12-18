package branvil

import (
	"fmt"
	"net/http"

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

func (h *schedulingHost) MemberUsage(string) ci.Usage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return ci.Usage{Slots: h.running}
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
					if err != nil || host.MemberUsage(runner).Slots != uint64(n+1) {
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
