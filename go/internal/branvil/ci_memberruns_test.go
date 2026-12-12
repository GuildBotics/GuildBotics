package branvil

import (
	"fmt"
	"net/http"
	"strings"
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
	limits.CPUMultiplierPercent, limits.MemoryReservePercent = 100, 20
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
	if total := capacity()[0].Total; total == nil || total.CPUs != 8 || total.MemoryMiB != 8000 {
		t.Fatalf("total %+v", total)
	}
	limits.CPUMultiplierPercent = 50
	if err := a.SetRunnerLimits("runner", limits); err != nil {
		t.Fatal(err)
	}
	candidates := capacity()
	if candidates[0].Total.CPUs != 4 || candidates[0].Ready != nil {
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

// schedulingHost places waiting member runs as the Hub does, by the slots
// CI leaves.
type schedulingHost struct {
	// ownerHost has no live session, no owner token and no client release.
	ownerHost
	mu               sync.Mutex
	running, waiting uint64
	queuedAt         time.Time
}

func (h *schedulingHost) place(admission CIAdmission, maxJobs uint32) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting == 0 || h.running+admission.Usage.Slots >= uint64(maxJobs) ||
		!admission.AllowsMember(maxJobs, h.running, h.queuedAt) {
		return false
	}
	h.running++
	h.waiting--
	return true
}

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
	return h.place(c.CI, c.Limits.MaxJobs)
}

func (h *schedulingHost) MemberRunsForRunner(runner string, _ *ci.RunnerReport, capacity *MemberRunCapacity) *ci.ClaimedWork {
	if capacity == nil {
		return nil
	}
	for _, candidate := range capacity.Remote {
		if candidate.Name == runner && candidate.Ready != nil && h.place(candidate.Ready.CI, candidate.Ready.Limits.MaxJobs) {
			return &ci.ClaimedWork{Work: ci.WorkMember, Claim: &ci.MemberClaim{ID: "fixture", LeaseSecs: 60}, Keep: []string{}}
		}
	}
	return nil
}

func (h *schedulingHost) MemberRunnerRequest(http.ResponseWriter, *http.Request, string, MemberRunnerRoute) {
	panic("this fixture does not serve runner member requests")
}

func TestCIAndMemberRunsShareSlotsWhenTheHubOrARemoteRunnerPolls(t *testing.T) {
	t.Parallel()
	const ciQueued = "2026-01-02T00:00:00.000Z"
	queued := must[time.Time](t)(base.ParseRFC3339(ciQueued))
	day := 24 * time.Hour
	older, newer := queued.Add(-day), queued.Add(day)
	for _, runner := range []string{HubRunnerName, "fixture-runner"} {
		for _, c := range []struct {
			slots                                  uint32
			activeCI, activeMembers, jobs, waiting uint64
			age                                    time.Time
			image, memory                          bool
			grants                                 string
		}{
			{2, 1, 0, 2, 1, newer, true, true, "M"},
			{2, 0, 1, 1, 1, older, true, true, "C"},
			{2, 0, 0, 2, 2, older, true, true, "MC"},
			{2, 0, 0, 2, 2, newer, true, true, "CM"},
			{2, 1, 0, 10, 1, newer, true, true, "M"},
			{3, 1, 1, 2, 1, older, true, true, "M"},
			{3, 1, 1, 2, 1, newer, true, true, "C"},
			{2, 0, 0, 0, 2, newer, true, true, "MM"},
			{2, 0, 0, 2, 0, older, true, true, "CC"},
			{2, 0, 1, 1, 1, newer, false, true, "M"},
			{2, 0, 1, 1, 1, newer, true, false, "M"},
			{1, 0, 0, 1, 1, older, true, true, "C"},
		} {
			a, _ := ciServiceApp(t)
			host := &schedulingHost{}
			a.SetHost(host)
			limits := a.ci.settings.Limits()
			limits.MaxJobs, limits.MaxCPUs, limits.MaxMemoryMiB = c.slots, 1, 1024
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
				for n := range c.jobs + c.activeCI {
					job := ciJob(fmt.Sprintf("build-%02d", n))
					job.TimeoutSecs = nil
					jobs = append(jobs, job)
				}
				if _, err := Register(w, Registration{Repo: "repo_1", RepoPath: "acme/demo", SHA: "head", Tree: ptr("tree"),
					Branch: "main", Pipeline: PipelineState{State: PipelineJobs, Jobs: jobs}, Inputs: map[string]string{}}, 20, ciQueued); err != nil {
					return err
				}
				for range c.activeCI {
					if claimed, err := claim(w, runner, 60, now()); err != nil || claimed == nil {
						return fmt.Errorf("active CI: %v %v", claimed, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			host.running, host.waiting, host.queuedAt = c.activeMembers, c.waiting, c.age
			report := ci.RunnerReport{Version: base.BuildVersion(), MaxJobs: c.slots, Architecture: "amd64",
				Executor: "fixture", ExecutorState: ci.ExecutorReady, Images: []ci.Image{}, Accept: true,
				Machine: &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 16384, AvailableMemoryMiB: 16384}}
			if c.image {
				report.Images = []ci.Image{{Reference: "alpine", Architecture: "amd64", Digest: "sha256:" + strings.Repeat("1", 64)}}
			}
			if !c.memory {
				report.Machine.AvailableMemoryMiB = 1
			}
			// The Hub's CI subprocess has no remote member worker.
			if runner != HubRunnerName {
				report.MemberRuns = &ci.MemberInventory{Snapshots: []string{"fixture-image"}, Checkouts: []string{}}
			}
			for _, expected := range c.grants {
				before := host.MemberUsage(runner).Slots
				answer, err := a.Claim(t.Context(), &caller{member: member}, report)
				if err != nil {
					t.Fatal(err)
				}
				actual := 'C'
				if host.MemberUsage(runner).Slots > before {
					actual = 'M'
				}
				what := fmt.Sprintf("%s, expected %s, active CI %d, active members %d", runner, c.grants, c.activeCI, c.activeMembers)
				if actual != expected {
					t.Fatalf("%s: granted %c", what, actual)
				}
				switch answer := answer.(type) {
				case nil:
					if actual != 'M' || runner != HubRunnerName {
						t.Fatalf("%s: no content", what)
					}
				case *ci.ClaimedWork:
					if actual != 'M' || runner == HubRunnerName || answer.Work != ci.WorkMember {
						t.Fatalf("%s: %+v", what, answer)
					}
				case *ClaimView:
					if actual != 'C' || !strings.HasPrefix(answer.Job.Name, "build-") {
						t.Fatalf("%s: %+v", what, answer)
					}
				default:
					t.Fatalf("%s: %T", what, answer)
				}
			}
		}
	}
}
