package branvil

import (
	"slices"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// RunSample is one successful execution at the proposed allocation.
type RunSample struct {
	Finished time.Time
	sampling.Usage
}

type runEstimate struct {
	cpu, memory    float64
	CPUFallback    bool `json:"cpu_fallback"`
	MemoryFallback bool `json:"memory_fallback"`
}

func p90(values []float64, fallback float64) (float64, bool) {
	if len(values) == 0 {
		return fallback, true
	}
	// Nearest rank: ceil(0.9*n).
	slices.Sort(values)
	return values[len(values)-1-len(values)/10], false
}

func perRun(samples []RunSample, cpus, mib float64) runEstimate {
	slices.SortStableFunc(samples, func(a, b RunSample) int { return b.Finished.Compare(a.Finished) })
	var cpu, memory []float64
	for _, s := range samples[:min(20, len(samples))] {
		if s.CPUMs != nil && s.DurationMs != nil && *s.DurationMs > 0 {
			cpu = append(cpu, float64(*s.CPUMs)/float64(*s.DurationMs))
		}
		if s.GuestPeakMemoryMiB != nil {
			memory = append(memory, float64(*s.GuestPeakMemoryMiB))
		}
	}
	var e runEstimate
	e.cpu, e.CPUFallback = p90(cpu, cpus)
	e.memory, e.MemoryFallback = p90(memory, mib)
	return e
}

type shortfall struct {
	Resource string  `json:"resource"`
	Estimate float64 `json:"estimate"`
	Limit    float64 `json:"limit"`
	Other    uint32  `json:"other_count"`
}

type recommendation struct {
	JobShortfalls []shortfall `json:"job_shortfalls,omitempty"`
	RunShortfalls []shortfall `json:"run_shortfalls,omitempty"`
	Jobs          int         `json:"max_jobs"`
	Runs          int         `json:"max_member_runs"`
	CPUs          float64     `json:"cpu_limit"`
	Memory        uint64      `json:"memory_limit_mib"`
}

type capacityView struct {
	CI        runEstimate    `json:"ci"`
	Members   runEstimate    `json:"members"`
	Allocated uint32         `json:"allocated_cpus"`
	CPUs      float64        `json:"estimated_cpus"`
	Memory    uint64         `json:"estimated_memory_mib"`
	Full      recommendation `json:"full"`
	Spare     recommendation `json:"spare"`
}

func (r recommendation) count(one, other runEstimate, current, held uint32) (int, []shortfall) {
	if current == 0 {
		return 0, nil
	}
	n := 64
	var reasons []shortfall
	check := func(resource string, per, shared, limit float64) {
		used := shared * float64(held)
		if per > limit {
			reasons = append(reasons, shortfall{resource, per, limit, 0})
		} else if per+used > limit {
			reasons = append(reasons, shortfall{resource, per + used, limit, held})
		}
		for n > 0 && per*float64(n)+used > limit {
			n--
		}
	}
	check("cpu", one.cpu, other.cpu, r.CPUs)
	check("memory", one.memory, other.memory, float64(r.Memory))
	return n, reasons
}

func planCapacity(m *ci.Machine, l ci.JobLimits, jobs, runs runEstimate) capacityView {
	// The Hub reserves the full allocation for each member run, regardless of past peaks.
	runs.memory, runs.MemoryFallback = float64(l.MemberAllocation().MemoryMiB), true
	cpu := func(j, r uint32) float64 { return jobs.cpu*float64(j) + runs.cpu*float64(r) }
	mem := func(j, r uint32) uint64 { return uint64(jobs.memory)*uint64(j) + uint64(runs.memory)*uint64(r) }
	available := m.TotalMemoryMiB - l.MemoryReserveMiB(m.TotalMemoryMiB)
	recommend := func(fraction float64) recommendation {
		out := recommendation{CPUs: float64(m.LogicalCPUs) * fraction, Memory: uint64(float64(available) * fraction)}
		out.Jobs, out.JobShortfalls = out.count(jobs, runs, l.MaxJobs, l.MaxMemberRuns)
		out.Runs, out.RunShortfalls = out.count(runs, jobs, l.MaxMemberRuns, l.MaxJobs)
		return out
	}
	return capacityView{CI: jobs, Members: runs, Allocated: l.MaxJobs*l.MaxCPUs + l.MaxMemberRuns*uint32(l.MemberCPUs),
		CPUs: cpu(l.MaxJobs, l.MaxMemberRuns), Memory: mem(l.MaxJobs, l.MaxMemberRuns), Full: recommend(1), Spare: recommend(.75)}
}

func (a *App) runnerCapacity(r *request) (*capacityView, error) {
	if err := r.caller.requireOwner(); err != nil {
		return nil, err
	}
	input, err := decode[struct {
		Limits            ci.JobLimits `json:"limits"`
		CIEnabled         bool         `json:"ci_enabled"`
		MemberRunsEnabled bool         `json:"member_runs_enabled"`
	}](r)
	if err != nil {
		return nil, err
	}
	l := input.Limits
	if err := cifile.CheckLimits(l); err != nil {
		return nil, settingsError(err)
	}
	if !input.CIEnabled {
		l.MaxJobs = 0
	}
	if !input.MemberRunsEnabled {
		l.MaxMemberRuns = 0
	}
	seen := a.ci.reports()[fold(r.path("name"))]
	name, m := seen.name, seen.report.Machine
	if m == nil {
		return nil, nil
	}
	var jobs, runs []RunSample
	if host := a.memberRuns(); host != nil {
		runs, err = host.MemberSamples(name, l.MemberCPUs, l.MemberMemoryMiB)
		if err != nil {
			return nil, errInternal(err)
		}
	}
	err = a.Store.Read(func(reader *store.Reader) error {
		return reader.CheckRows(store.CIAttempts, func(_, raw []byte) error {
			var job Attempt
			if err := store.Decode(raw, &job); err != nil {
				return err
			}
			if !job.concluded("success") || job.ReusedFrom != nil || job.Runner == nil || *job.Runner != name || job.FinishedAt == nil ||
				job.Allocation == nil || job.Allocation.CPUs != l.MaxCPUs || job.Allocation.VMMemoryMiB != l.MaxMemoryMiB {
				return nil
			}
			sample, err := job.capacitySample()
			if err != nil {
				return err
			}
			jobs = append(jobs, sample)
			return nil
		})
	})
	if err != nil {
		return nil, errInternal(err)
	}
	out := planCapacity(m, l, perRun(jobs, float64(l.MaxCPUs), float64(l.MaxMemoryMiB)), perRun(runs, float64(l.MemberCPUs), float64(l.MemberMemoryMiB)))
	return &out, nil
}

func (job *Attempt) capacitySample() (RunSample, error) {
	end, err := base.ParseRFC3339(*job.FinishedAt)
	if err != nil {
		return RunSample{}, err
	}
	sample := RunSample{Finished: end}
	if res := job.Resources; res != nil {
		sample.GuestPeakMemoryMiB = res.GuestPeakMemoryMiB
		if job.StartedAt != nil {
			start, err := base.ParseRFC3339(*job.StartedAt)
			if err != nil {
				return RunSample{}, err
			}
			if ms := end.Sub(start).Milliseconds(); ms > 0 {
				sample.DurationMs = new(uint64(ms))
			}
		}
		var total uint64
		for _, counter := range []*uint64{res.Restore.CPUTimeMs, res.Commands.CPUTimeMs, res.Save.CPUTimeMs} {
			if counter != nil {
				total += *counter
				sample.CPUMs = &total
			}
		}
	}

	return sample, nil
}
