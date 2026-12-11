package branvil

import (
	"fmt"
	"slices"
	"strconv"

	"guildbotics/go/internal/branvil/store"
)

// Scheduling, admission, and display decisions from the current store
// snapshot.

// Class is a queued job's priority class; a lower class runs first.
type Class int

const (
	ClassProtected Class = iota
	ClassRepair
	ClassLanding
	ClassNormal
	ClassDeferred
	ClassVerify
	ClassLast
)

// Priority is a class and, for the classes that wait, why.
type Priority struct {
	Class  Class
	Reason *string
}

func priorityWhy(class Class, reason string) Priority { return Priority{class, &reason} }

// snapshot memoizes the classes of one read or admission decision, never
// persistent state.
type snapshot struct {
	runs    map[[2]string]Priority
	retryID *string
}

// newSnapshot classifies as if the attempt retryID (when not nil) were
// queued again.
func newSnapshot(retryID *string) *snapshot {
	return &snapshot{runs: map[[2]string]Priority{}, retryID: retryID}
}

// classifier memoizes pull request classes while classifying one run (which
// can have several branches).
type classifier struct {
	pulls   map[string]Priority
	retryID *string
}

// ClassOf is the class of a queued attempt.
func ClassOf(r *store.Reader, a *Attempt) (Priority, error) { return newSnapshot(nil).classOf(r, a) }

func (s *snapshot) classOf(r *store.Reader, a *Attempt) (Priority, error) {
	if a.Purpose == PurposeProbe {
		return Priority{Class: ClassLanding}, nil
	}
	if a.RetryDecision != nil && a.RetryDecision.AfterFailure {
		verified, err := verifiedSHA(r, a.Repo)
		if err != nil {
			return Priority{}, err
		}
		if verified != nil && *verified == a.SHA {
			return Priority{Class: ClassProtected}, nil
		}
	}
	key := [2]string{a.Repo, a.SHA}
	if p, ok := s.runs[key]; ok {
		return p, nil
	}
	run, err := GetRun(r, a.Repo, a.SHA)
	if err != nil {
		return Priority{}, err
	}
	p := priorityWhy(ClassLast, "no CI run")
	if run != nil {
		if p, err = (&classifier{pulls: map[string]Priority{}, retryID: s.retryID}).classifyRun(r, run); err != nil {
			return Priority{}, err
		}
	}
	s.runs[key] = p
	return p, nil
}

func (c *classifier) classifyRun(r *store.Reader, run *Run) (Priority, error) {
	var repo Repo
	found, err := r.Get(store.Repos, idKey(run.Repo), &repo)
	if err != nil || !found {
		return priorityWhy(ClassLast, "no repository record"), err
	}
	var best *Priority
	for _, branch := range run.Branches {
		p, err := c.branch(r, &repo, run, branch)
		if err != nil {
			return Priority{}, err
		}
		if best == nil || p.Class < best.Class {
			best = &p
		}
	}
	if best == nil {
		return priorityWhy(ClassLast, "no branch wants this commit"), nil
	}
	return *best, nil
}

func (c *classifier) branch(r *store.Reader, repo *Repo, run *Run, branch string) (Priority, error) {
	if branch == repo.DefaultBranch {
		verified, err := verifiedSHA(r, repo.ID)
		if err != nil {
			return Priority{}, err
		}
		if verified != nil && *verified == run.SHA {
			return priorityWhy(ClassVerify, "main is verified after the jobs that lead to a merge"), nil
		}
	}
	if repo.IsProtected(branch) {
		return Priority{Class: ClassProtected}, nil
	}
	raws, err := r.PrefixRaw(store.IxOpenPulls, store.Key{}.S(repo.ID).S(branch), nil, store.NoLimit)
	if err != nil {
		return Priority{}, err
	}
	var best *Priority
	for _, raw := range raws {
		number, err := strconv.ParseUint(string(raw.Value), 10, 64)
		if err != nil {
			return Priority{}, errInternal("invalid open pull index")
		}
		var p Pull
		found, err := r.Get(store.Pulls, itemKey(repo.ID, number), &p)
		if err != nil {
			return Priority{}, err
		}
		if !found {
			continue
		}
		key := fmt.Sprintf("%s\x00%d\x00%s", repo.ID, number, run.SHA)
		priority, ok := c.pulls[key]
		if !ok {
			if p.Draft {
				priority = priorityWhy(ClassLast, "draft pull request")
			} else {
				failed, err := failedCheck(r, repo, run, &p, c.retryID)
				if err != nil {
					return Priority{}, err
				}
				if priority, err = pullClass(r, repo, run, &p, failed); err != nil {
					return Priority{}, err
				}
			}
			c.pulls[key] = priority
		}
		if best == nil || priority.Class < best.Class {
			best = &priority
		}
	}
	if best == nil {
		return priorityWhy(ClassLast, "no open pull request"), nil
	}
	return *best, nil
}

// failedCheck is the first required check of p that failed on this commit,
// nil for none. The landing record holds what the pull request's base
// requires of this head.
func failedCheck(r *store.Reader, repo *Repo, run *Run, p *Pull, retryID *string) (*string, error) {
	var landing landingState
	found, err := r.Get(store.Landing, itemKey(repo.ID, p.Number), &landing)
	if err != nil || !found || landing.Head != run.SHA || len(landing.RequiredJobs) == 0 {
		return nil, err
	}
	latest, err := CurrentAttempts(r, repo.ID, run.SHA, run.Pipeline.JobList())
	if err != nil {
		return nil, err
	}
	for i := range latest {
		if retryID != nil && latest[i].ID == *retryID {
			latest[i].Status, latest[i].Conclusion = "queued", nil
		}
	}
	checks := RunChecks(run, latest, 0, func(a *Attempt) CICheck {
		return CICheck{Name: a.Job.Name, Status: a.Status, Conclusion: a.Conclusion, PathSkip: a.PathSkip}
	})
	inherited, err := repairFailingJobs(r, repo.ID)
	if err != nil {
		return nil, err
	}
	for _, name := range landing.RequiredJobs {
		if slices.Contains(inherited, name) {
			continue
		}
		i := slices.IndexFunc(checks.Checks, func(c CICheck) bool { return c.Name == name })
		if i < 0 || checks.Checks[i].Status == "completed" && !checks.Checks[i].HeadSatisfied() {
			return &name, nil
		}
	}
	return nil, nil
}

func pullClass(r *store.Reader, repo *Repo, run *Run, p *Pull, failed *string) (Priority, error) {
	if failed != nil {
		return priorityWhy(ClassDeferred, fmt.Sprintf("required check %s failed on this commit", *failed)), nil
	}
	reviews, err := reviewsOf(r, p)
	if err != nil {
		return Priority{}, err
	}
	states := reviewStates(p, reviews, run.SHA)
	approved := approvals(states)
	if approved < repo.RequiredApprovals {
		i := slices.IndexFunc(states, func(s ReviewState) bool {
			return !s.Outdated && s.Verdict != nil && *s.Verdict == "request_changes"
		})
		if i >= 0 {
			open, err := unanswered(r, p, "")
			if err != nil {
				return Priority{}, err
			}
			if len(open) > 0 {
				return priorityWhy(ClassDeferred, fmt.Sprintf("changes requested by %s (approvals %d/%d)",
					states[i].Member, approved, repo.RequiredApprovals)), nil
			}
		}
	}
	if repair, err := repairIsPull(r, p); err != nil || repair {
		return Priority{Class: ClassRepair}, err
	}
	if approved >= repo.RequiredApprovals {
		held, err := landingHeld(r, repo, p)
		if err != nil || !held {
			return Priority{Class: ClassLanding}, err
		}
	}
	return Priority{Class: ClassNormal}, nil
}

// RunClass classifies a run, also before it has been persisted.
func RunClass(r *store.Reader, run *Run) (Priority, error) {
	return (&classifier{pulls: map[string]Priority{}}).classifyRun(r, run)
}

// Details are existing with the class's deferral explained, for a job
// that waits (waiting is that its run waits for room, which says it).
func (p Priority) Details(existing *string, waiting bool) *string {
	if p.Reason == nil {
		return existing
	}
	suffix := ""
	switch {
	case p.Class == ClassDeferred && !waiting:
		suffix = " It runs when no protected-branch, near-landing or normal job is queued."
	case p.Class == ClassLast && !waiting:
		suffix = " It runs when no other job is queued."
	case p.Class == ClassDeferred || p.Class == ClassVerify || p.Class == ClassLast:
	default:
		return existing
	}
	prefix := ""
	if existing != nil {
		prefix = *existing + " "
	}
	return ptr(fmt.Sprintf("%sDeferred: %s.%s", prefix, *p.Reason, suffix))
}

// AttemptDetails are a's details as shown: a queued attempt also says why
// it waits.
func AttemptDetails(r *store.Reader, a *Attempt) (*string, error) {
	existing := a.DisplayDetails()
	if a.Status != "queued" {
		return existing, nil
	}
	p, err := ClassOf(r, a)
	if err != nil {
		return nil, err
	}
	return p.Details(existing, false), nil
}
