package branvil

import (
	"testing"
	"time"

	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/runner/ci"
)

func TestRunnerCapacity(t *testing.T) {
	m := &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 10000}
	l := ci.JobLimits{MaxCPUs: 4, MaxJobs: 2, MemberCPUs: 2, MemberMemoryMiB: 2000, MaxMemberRuns: 1, MemoryReservePercent: 20}
	jobs := perRun(nil, 4, 3000)
	runs := perRun(nil, 2, 2000)
	out := planCapacity(m, l, jobs, runs)
	if !out.CI.CPUFallback || !out.Members.MemoryFallback || out.Full.Jobs != 1 || out.Full.Runs != 0 || out.Memory != 8000 || out.CPUs != 10 {
		t.Fatal(out)
	}
	jobs.cpu = 2
	out = planCapacity(m, l, jobs, runs)
	if out.Full.Jobs != 2 || out.Full.Runs != 1 || out.Spare.Jobs != 1 || out.Spare.Runs != 0 || out.CPUs != 6 || out.Allocated != 10 {
		t.Fatal(out)
	}
	l.MaxMemberRuns = 4
	if out = planCapacity(m, l, jobs, runs); out.Full.Jobs != 0 {
		t.Fatal(out)
	}
}

func TestRecentSuccessfulSamples(t *testing.T) {
	var history []RunSample
	for i := range 21 {
		n := uint64(i)
		if i == 0 {
			n = 100
		}
		history = append(history, RunSample{Finished: time.Unix(int64(i), 0), Usage: sampling.Usage{CPUMs: &n, DurationMs: new(uint64(10)), GuestPeakMemoryMiB: new(101 - n)}})
	}
	if got := perRun(history, 4, 4096); got.cpu != 1.8 || got.memory != 98 || got.CPUFallback || got.MemoryFallback {
		t.Fatal(got)
	}
}
