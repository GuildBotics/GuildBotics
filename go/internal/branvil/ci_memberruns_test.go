package branvil

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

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

type memberBootHost struct{ ownerHost }

func (*memberBootHost) MemberSamples(string, uint8, uint32) ([]RunSample, error) { return nil, nil }
func (*memberBootHost) MemberWorkWaiting() bool                                  { return false }
func (*memberBootHost) MemberSubjects(string) []string                           { return nil }
func (*memberBootHost) MemberSubjectClosed(string)                               {}
func (*memberBootHost) MemberRunnerDeleted(string, []string)                     {}
func (*memberBootHost) PlaceHubMemberRun(*MemberRunCapacity) bool                { return false }
func (*memberBootHost) MemberRunsForRunner(string, *ci.RunnerReport, *MemberRunCapacity) *ci.ClaimedWork {
	return nil
}
func (*memberBootHost) MemberRunnerRequest(http.ResponseWriter, *http.Request, string, MemberRunnerRoute) {
	panic("unexpected member request")
}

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
