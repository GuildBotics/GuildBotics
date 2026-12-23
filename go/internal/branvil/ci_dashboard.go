package branvil

import (
	"cmp"
	"math"
	"slices"
	"time"

	"guildbotics/go/internal/runner/ci"
)

type jobPeak struct {
	ID    string  `json:"id"`
	Value float64 `json:"value"`
	Peak  uint64  `json:"peak"`
	Limit uint64  `json:"limit"`
}

type jobFailure struct {
	ID   string `json:"id"`
	At   string `json:"at"`
	Kind string `json:"kind"`
}

type jobSummary struct {
	Job     string       `json:"job"`
	Since   string       `json:"since"`
	Runs    int          `json:"runs"`
	Failed  int          `json:"failed"`
	Startup int          `json:"startup"`
	Timeout int          `json:"timeout"`
	Recent  []jobFailure `json:"recent"`
	Median  *float64     `json:"median"`
	Longest *jobPeak     `json:"longest"`
	Memory  *jobPeak     `json:"memory"`
	Space   *jobPeak     `json:"space"`
	Areas   []*spaceRow  `json:"areas"`
	// Each series starts on Since. Null distinguishes missing data from zero.
	Times        [30]*float64 `json:"times"`
	FailureRates [30]*float64 `json:"failure_rates"`
	RecentRate   *float64     `json:"recent_rate"`
	PreviousRate *float64     `json:"previous_rate"`
	Memories     [30]*float64 `json:"memories"`
	Spaces       [30]*float64 `json:"spaces"`
}

type jobSamples struct {
	jobSummary
	areas     map[string]*spaceRow
	durations []uint64
	days      [30][]uint64
	counts    [30]executionCounts
}

type executionCounts struct {
	runs, failed int
}

func failureRate(days []executionCounts) *float64 {
	var runs, failed int
	for _, day := range days {
		runs += day.runs
		failed += day.failed
	}
	if runs == 0 {
		return nil
	}
	return ptr(math.Round(10000*float64(failed)/float64(runs)) / 100)
}

func median(xs []uint64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	slices.Sort(xs)
	return ptr((float64(xs[len(xs)/2]) + float64(xs[(len(xs)-1)/2])) / 2)
}

func addSpaces(rows map[string]*spaceRow, x *spaceAttempt, visit func(*spacePoint)) {
	if x.Spaces == nil {
		return
	}
	for i, u := range []*ci.SpaceUsage{x.Spaces.Tmp, x.Spaces.Work, x.Spaces.RAM} {
		if u == nil || u.Limit == 0 {
			continue
		}
		area := []string{"/tmp", "/work", "RAM"}[i]
		if rows[area] == nil {
			rows[area] = &spaceRow{Job: x.Job.Name, Area: area}
		}
		p := &spacePoint{x.ID, *x.Finished, x.Runner, u.Peak, u.Limit, 0, ""}
		rows[area].add(p)
		if visit != nil {
			visit(p)
		}
	}
}

func maximum(day **float64, overall **jobPeak, id string, peak, limit uint64) {
	value := 100 * float64(peak) / float64(limit)
	if *day == nil || value > **day {
		*day = ptr(value)
	}
	if *overall == nil || value > (*overall).Value {
		*overall = &jobPeak{id, value, peak, limit}
	}
}

func (j *jobSamples) addExecution(x *spaceAttempt, d int) {
	j.Runs++
	j.counts[d].runs++
	if x.Conclusion == "success" {
		if secs := DurationSecs(&Attempt{StartedAt: x.Started, FinishedAt: x.Finished}); secs != nil {
			j.durations = append(j.durations, *secs)
			j.days[d] = append(j.days[d], *secs)
			if j.Longest == nil || float64(*secs) > j.Longest.Value {
				j.Longest = &jobPeak{ID: x.ID, Value: float64(*secs)}
			}
		}
	} else {
		j.Failed++
		j.counts[d].failed++
		switch x.Conclusion {
		case "startup_failure":
			j.Startup++
		case "timed_out":
			j.Timeout++
		}
		j.Recent = append(j.Recent, jobFailure{x.ID, *x.Finished, x.Conclusion})
	}
	if x.Resources.Peak != nil && x.Allocation.Memory > 0 {
		maximum(&j.Memories[d], &j.Memory, x.ID, *x.Resources.Peak, x.Allocation.Memory)
	}
}

func summarizeJobs(xs []*spaceAttempt, since time.Time) []jobSummary {
	jobs := map[string]*jobSamples{}
	days := map[string]int{}
	for i := range 30 {
		days[since.AddDate(0, 0, i).Format(time.DateOnly)] = i
	}
	for _, x := range xs {
		d, ok := days[(*x.Finished)[:10]]
		if !ok {
			continue
		}
		j := jobs[x.Job.Name]
		if j == nil {
			j = &jobSamples{areas: map[string]*spaceRow{}}
			j.Job = x.Job.Name
			j.Since = since.Format(time.DateOnly)
			jobs[j.Job] = j
		}
		// Workspace alerts follow every measurement, even from a cancelled run.
		addSpaces(j.areas, x, func(p *spacePoint) { maximum(&j.Spaces[d], &j.Space, x.ID, p.Peak, p.Limit) })
		if x.executed() {
			j.addExecution(x, d)
		}
	}
	out := []jobSummary{}
	for _, j := range jobs {
		if j.Runs == 0 {
			continue
		}
		j.Median = median(j.durations)
		for d, secs := range j.days {
			j.Times[d] = median(secs)
			j.FailureRates[d] = failureRate(j.counts[d : d+1])
			for _, v := range []*float64{j.Memories[d], j.Spaces[d]} {
				if v != nil {
					*v = math.Round(*v*100) / 100
				}
			}
		}
		j.PreviousRate = failureRate(j.counts[24:27])
		j.RecentRate = failureRate(j.counts[27:])
		slices.Reverse(j.Recent)
		j.Recent = j.Recent[:min(3, len(j.Recent))]
		for _, r := range j.areas {
			r.Previous = nil
			j.Areas = append(j.Areas, r)
		}
		slices.SortFunc(j.Areas, func(a, b *spaceRow) int {
			return cmp.Or(cmp.Compare(spaceSeverity(b.State), spaceSeverity(a.State)), cmp.Compare(b.Latest.Percent, a.Latest.Percent), cmp.Compare(a.Area, b.Area))
		})
		out = append(out, j.jobSummary)
	}
	slices.SortFunc(out, func(a, b jobSummary) int { return cmp.Compare(a.Job, b.Job) })
	return out
}

func spaceSeverity(s string) int { return slices.Index([]string{"normal", "caution", "warning"}, s) }
