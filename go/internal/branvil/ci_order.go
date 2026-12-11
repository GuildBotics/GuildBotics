package branvil

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// Shared first-parent history for estimates and admission order.

// EstimateDepth is how many first-parent commits, the commit itself first,
// the estimate of a job's duration looks at.
const EstimateDepth = 20

// JobHistory is what a commit's first-parent ancestry says of its jobs.
type JobHistory struct {
	// Took is by job name the duration of its latest actual success, the
	// commit itself included.
	Took map[string]uint64
	// previous is the nearest ancestor run (strictly excluding the commit):
	// whether a protected branch wanted it, and its current attempts.
	previous *previousRun
}

type previousRun struct {
	protected bool
	attempts  []Attempt
}

// JobHistory reads sha's job history; nil when Git or the store cannot say
// (logged).
func (a *App) JobHistory(ctx context.Context, repo *Repo, sha string) *JobHistory {
	a.ci.historyReads.Add(1)
	out, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "rev-list", "--first-parent",
		fmt.Sprintf("--max-count=%d", EstimateDepth+1), sha)
	if err != nil {
		slog.Warn(fmt.Sprintf("CI: cannot list the ancestors of %s for job history: %v", sha, err))
		return nil
	}
	ancestors := strings.Split(out, "\n")
	history, err := read(a.Store, func(r *store.Reader) (*JobHistory, error) {
		h := &JobHistory{Took: map[string]uint64{}}
		for i, commit := range ancestors {
			if i > 0 && h.previous == nil {
				run, err := GetRun(r, repo.ID, commit)
				if err != nil {
					return nil, err
				}
				if run != nil {
					attempts, err := CurrentAttempts(r, repo.ID, commit, run.Pipeline.JobList())
					if err != nil {
						return nil, err
					}
					h.previous = &previousRun{run.CacheScope == "protected", attempts}
				}
			}
			if i >= EstimateDepth {
				continue
			}
			attempts, err := AttemptsOf(r, repo.ID, commit)
			if err != nil {
				return nil, err
			}
			for _, x := range slices.Backward(attempts) {
				if !x.concluded("success") || x.ReusedFrom != nil {
					continue
				}
				if _, known := h.Took[x.Job.Name]; known {
					continue
				}
				if secs := DurationSecs(&x); secs != nil {
					h.Took[x.Job.Name] = *secs
				}
			}
		}
		return h, nil
	})
	if err != nil {
		slog.Warn(fmt.Sprintf("CI: cannot read job history: %v", err))
		return nil
	}
	return history
}

// AdmissionOrder is the order in which the jobs of sha's pipeline are
// queued: those that failed on the previous run first, then the others,
// then those that succeeded, each by their latest duration (unknown last);
// none when the history cannot be read.
func (a *App) AdmissionOrder(ctx context.Context, repo *Repo, sha string, pipeline *PipelineState) []string {
	jobs := pipeline.JobList()
	if jobs == nil {
		return nil
	}
	history := a.JobHistory(ctx, repo, sha)
	if history == nil {
		return nil
	}
	return history.order(jobs)
}

func (h *JobHistory) order(jobs []ci.JobDef) []string {
	type key struct {
		group   int
		unknown bool
		took    uint64
	}
	keyOf := func(job *ci.JobDef) key {
		group := 1
		if h.previous != nil {
			if i := slices.IndexFunc(h.previous.attempts, func(a Attempt) bool { return a.Job.Name == job.Name }); i >= 0 {
				group = historyGroup(h.previous.protected, &h.previous.attempts[i])
			}
		}
		took, known := h.Took[job.Name]
		return key{group, !known, took}
	}
	sorted := slices.Clone(jobs)
	slices.SortStableFunc(sorted, func(x, y ci.JobDef) int {
		a, b := keyOf(&x), keyOf(&y)
		switch {
		case a.group != b.group:
			return a.group - b.group
		case a.unknown != b.unknown:
			if a.unknown {
				return 1
			}
			return -1
		}
		return compareUint(a.took, b.took)
	})
	names := make([]string, len(sorted))
	for i, job := range sorted {
		names[i] = job.Name
	}
	return names
}

// historyGroup is a job's admission group by its previous attempt: an
// unprotected failure first, a success last.
func historyGroup(protected bool, a *Attempt) int {
	if a.Status != "completed" || a.PathSkip != nil || a.Superseded || a.Conclusion == nil {
		return 1
	}
	switch *a.Conclusion {
	case "success":
		return 2
	case "failure", "timed_out", "startup_failure", "cancelled":
		if !protected {
			return 0
		}
	}
	return 1
}
