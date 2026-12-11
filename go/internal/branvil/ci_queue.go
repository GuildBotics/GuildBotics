package branvil

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner/ci"
)

// The CI queue: every transaction on runs and attempts. Times are the
// stored form and compare as strings.

const (
	runnerRetryGraceSecs = 30
	// deferralRefreshSecs is how long a runner's recorded deferral stands
	// before the same runner records a changed one.
	deferralRefreshSecs = 60
	maxDetails          = 4 << 10
)

// resources are CPUs and MiB of memory.
type resources struct{ cpus, memory uint64 }

func (r resources) minus(o resources) resources {
	return resources{saturatingSub(r.cpus, o.cpus), saturatingSub(r.memory, o.memory)}
}

func (r resources) plus(o resources) resources {
	return resources{saturatingAdd(r.cpus, o.cpus), saturatingAdd(r.memory, o.memory)}
}

func saturatingSub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}

func saturatingAdd(a, b uint64) uint64 {
	if a+b < a {
		return ^uint64(0)
	}
	return a + b
}

// openPullsOf are the open pull requests of repo whose head is branch.
func openPullsOf(r *store.Reader, repo, branch string) ([]uint64, error) {
	raws, err := r.PrefixRaw(store.IxOpenPulls, store.Key{}.S(repo).S(branch), nil, store.NoLimit)
	var pulls []uint64
	for _, raw := range raws {
		if n, err := strconv.ParseUint(string(raw.Value), 10, 64); err == nil {
			pulls = append(pulls, n)
		}
	}
	return pulls, err
}

// refTip is the recorded tip of repo's branch, "" for none.
func refTip(r *store.Reader, repo, branch string) (string, error) {
	var tip string
	_, err := r.Get(store.Refs, store.Key{}.S(repo).S("refs/heads/"+branch), &tip)
	return tip, err
}

// KeepsCache is whether the cache a's job saved may be kept.
func KeepsCache(r *store.Reader, a *Attempt) (bool, error) {
	if a.Job.Cache == nil || a.Purpose != PurposeCheck {
		return false, nil
	}
	if a.CacheScope == "protected" {
		return true, nil
	}
	run, err := GetRun(r, a.Repo, a.SHA)
	if err != nil || run == nil {
		return false, err
	}
	if run.CacheLandedAt != nil {
		return true, nil
	}
	return cacheHead(r, run)
}

// cacheHead is whether run's commit is the tip of a branch an open pull
// request into a protected branch has as head.
func cacheHead(r *store.Reader, run *Run) (bool, error) {
	var repo Repo
	if found, err := r.Get(store.Repos, idKey(run.Repo), &repo); err != nil || !found {
		return false, err
	}
	for _, branch := range run.Branches {
		tip, err := refTip(r, run.Repo, branch)
		if err != nil {
			return false, err
		}
		if tip != run.SHA {
			continue
		}
		raws, err := r.PrefixRaw(store.IxOpenPulls, store.Key{}.S(run.Repo).S(branch), nil, store.NoLimit)
		if err != nil {
			return false, err
		}
		for _, raw := range raws {
			number, err := strconv.ParseUint(string(raw.Value), 10, 64)
			if err != nil {
				return false, errInternal(err)
			}
			var pull Pull
			found, err := r.Get(store.Pulls, itemKey(run.Repo, number), &pull)
			if err != nil {
				return false, err
			}
			if found && repo.IsProtected(pull.Base) {
				return true, nil
			}
		}
	}
	return false, nil
}

// CacheDecision is what runner, which saved the cache of attempt id, does
// with the pending image.
func CacheDecision(r *store.Reader, runner, id string) (ci.CacheDecision, error) {
	discard := ci.CacheDecision{Kind: ci.CacheDiscard}
	a, err := GetAttempt(r, id)
	if err != nil || a == nil {
		return discard, err
	}
	if a.Runner == nil || fold(*a.Runner) != fold(runner) || a.Purpose != PurposeCheck || a.Job.Cache == nil {
		return discard, nil
	}
	if a.Status == "in_progress" {
		return ci.CacheDecision{Kind: ci.CacheKeep}, nil
	}
	if !a.concluded("success") || a.ReusedFrom != nil || a.CacheKey == nil {
		return discard, nil
	}
	run, err := GetRun(r, a.Repo, a.SHA)
	if err != nil || run == nil {
		return discard, err
	}
	at := run.CacheLandedAt
	if a.CacheScope == "protected" {
		at = a.FinishedAt
	}
	if at != nil {
		t, err := base.ParseRFC3339(*at)
		if err != nil {
			return discard, errInternal(err)
		}
		return ci.CacheDecision{Kind: ci.CachePublish, At: t.UTC()}, nil
	}
	head, err := cacheHead(r, run)
	if err != nil || !head {
		return discard, err
	}
	return ci.CacheDecision{Kind: ci.CacheKeep}, nil
}

// jobsToRun are the jobs of run's pipeline that have no current attempt,
// or whose current attempt ended because the commit was replaced, and, once
// a protected branch wants the commit (a fast-forward merge), the jobs whose
// current attempt reused another tree's result by the contents of paths.
func jobsToRun(r *store.Reader, run *Run) ([]ci.JobDef, error) {
	jobs := run.Pipeline.JobList()
	if jobs == nil {
		return nil, nil
	}
	current, err := CurrentAttempts(r, run.Repo, run.SHA, jobs)
	if err != nil {
		return nil, err
	}
	protected := run.CacheScope == "protected"
	repair, err := repairIsRun(r, run)
	if err != nil {
		return nil, err
	}
	var out []ci.JobDef
	for _, j := range jobs {
		if run.Skips(j.Name) {
			continue
		}
		i := slices.IndexFunc(current, func(a Attempt) bool { return a.Job.Name == j.Name })
		again := i < 0
		if !again {
			a := &current[i]
			again = protected && a.Status == "completed" && !a.concluded("success") && a.CacheScope != "protected" ||
				a.Superseded || a.PathSkip != nil
			if !again && (protected || repair) {
				source, err := sourceOf(r, a)
				if err != nil {
					return nil, err
				}
				again = source.Basis != nil && *source.Basis == ci.BasisPaths
			}
		}
		if again {
			out = append(out, j)
		}
	}
	return out, nil
}

// Source is the attempt that owns a result's files (ResultAttempt) and how
// the result was reused, nil when it was not.
type Source struct {
	Attempt Attempt
	Basis   *ci.Basis
}

func sourceOf(r *store.Reader, a *Attempt) (Source, error) {
	attempt, err := ResultAttempt(r, a)
	if err != nil {
		return Source{}, err
	}
	basis, err := reusedBasis(r, a, attempt)
	return Source{*attempt, basis}, err
}

// ResultAttempt is the attempt that owns a's artifact files. Reuse never
// chains.
func ResultAttempt(r *store.Reader, a *Attempt) (*Attempt, error) {
	if a.ReusedFrom == nil {
		return a, nil
	}
	source, err := GetAttempt(r, *a.ReusedFrom)
	if err == nil && source == nil {
		err = errInternal("reuse source is missing")
	}
	return source, err
}

func nextNumber(r *store.Reader, repo, sha, job string) (uint64, error) {
	raws, err := r.PrefixRaw(store.IxCISha, store.Key{}.S(repo).S(sha).S(job), nil, store.NoLimit)
	if err != nil || len(raws) == 0 {
		return 1, err
	}
	parts, ok := store.DecodeKey(raws[len(raws)-1].Key, "sssu")
	if !ok {
		return 1, nil
	}
	return parts[3].Num + 1, nil
}

// admissionCount is the queued attempts that compete with class, up to
// limit, with a manual retry of retryID (when not nil) applied.
func admissionCount(r *store.Reader, class Class, limit int, retryID *string) (int, error) {
	snapshot := newSnapshot(retryID)
	raws, err := r.PrefixRaw(store.IxCIPending, nil, nil, store.NoLimit)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, raw := range raws {
		a, err := pendingAttempt(r, raw.Value)
		if err != nil {
			return 0, err
		}
		p, err := snapshot.classOf(r, a)
		if err != nil {
			return 0, err
		}
		if p.Class != ClassVerify && (class >= ClassDeferred || p.Class < ClassDeferred) {
			count++
			if count >= limit {
				break
			}
		}
	}
	return count, nil
}

func pendingAttempt(r *store.Reader, id []byte) (*Attempt, error) {
	a, err := GetAttempt(r, string(id))
	if err == nil && a == nil {
		err = errInternal("pending attempt is missing")
	}
	return a, err
}

// cut keeps the first 4 KiB of text, at a character boundary.
func cut(text string) string {
	if len(text) <= maxDetails {
		return text
	}
	end := maxDetails
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…"
}

func newAttempt(w *store.Writer, run *Run, job *ci.JobDef, network bool, now string) (*Attempt, error) {
	return newJob(w, run.Repo, run.RepoPath, run.SHA, run.CacheScope, job, network, now)
}

func newJob(w *store.Writer, repo, path, sha, scope string, job *ci.JobDef, network bool, now string) (*Attempt, error) {
	number, err := nextNumber(&w.Reader, repo, sha, job.Name)
	if err != nil {
		return nil, err
	}
	seq, err := w.Next("ci_seq")
	if err != nil {
		return nil, err
	}
	return &Attempt{ID: newID("att"), Purpose: PurposeCheck, RunnerDeferrals: SortedMap[ResourceDeferral]{},
		Repo: repo, RepoPath: path, SHA: sha, Job: *job, ReleasePoints: []string{}, AllowReuse: true,
		Number: number, Seq: seq, Status: "queued", CIDisabledRunners: []string{}, CacheScope: scope,
		Network: network, CreatedAt: now, Artifacts: []ArtifactMeta{}}, nil
}

func conclude(a *Attempt, conclusion string, details *string, now string) {
	a.Status = "completed"
	a.Conclusion = &conclusion
	a.Details = nil
	if details != nil {
		a.Details = ptr(cut(*details))
	}
	a.LeaseHash, a.LeaseExpiresAt = nil, nil
	a.FinishedAt = &now
}

// Registration is what a registration asks for.
type Registration struct {
	// Order is the admission order of the job names only; never persisted.
	Order     []string
	Selection *JobSelection
	Repo      string
	RepoPath  string
	SHA       string
	Tree      *string
	Branch    string
	Protected bool
	Pipeline  PipelineState
	Network   bool
	// Inputs are the run's inputs from now on.
	Inputs map[string]string
}

func beforeVerification(r *store.Reader, run *Run, queueMax int) ([]PriorCheck, error) {
	var attempts []Attempt
	if jobs := run.Pipeline.JobList(); jobs != nil {
		var err error
		if attempts, err = CurrentAttempts(r, run.Repo, run.SHA, jobs); err != nil {
			return nil, err
		}
	}
	reuse := map[string]*PriorReuse{}
	for i := range attempts {
		source, err := sourceOf(r, &attempts[i])
		if err != nil {
			return nil, err
		}
		if source.Basis != nil {
			reuse[attempts[i].ID] = &PriorReuse{source.Attempt.ID, source.Attempt.SHA, *source.Basis}
		}
	}
	report := RunChecks(run, attempts, queueMax, func(a *Attempt) CICheck {
		return CICheck{Name: a.Job.Name, Status: a.Status, Conclusion: a.Conclusion, AttemptID: &a.ID,
			Attempt: &a.Number, PathSkip: a.PathSkip}
	})
	out := make([]PriorCheck, len(report.Checks))
	for i, check := range report.Checks {
		out[i] = PriorCheck{Result: check.MergeCheck()}
		if check.AttemptID != nil {
			out[i].Reuse = reuse[*check.AttemptID]
			delete(reuse, *check.AttemptID)
		}
	}
	return out, nil
}

// Register records that a branch wants CI of a commit. It creates the run
// or adds the branch to the existing run, and queues (when they fit) the
// jobs without a current attempt: all of a new run's, the replaced ones of
// a superseded run that becomes a tip again. It reports whether anything
// visible changed.
func Register(w *store.Writer, reg Registration, queueMax int, now string) (bool, error) {
	r := &w.Reader
	scope := "branch:" + reg.Branch
	if reg.Protected {
		scope = "protected"
	}
	old, err := GetRun(r, reg.Repo, reg.SHA)
	if err != nil {
		return false, err
	}
	// The pull requests whose head this registration is for.
	var asking []uint64
	if !reg.Protected {
		if asking, err = openPullsOf(r, reg.Repo, reg.Branch); err != nil {
			return false, err
		}
	}
	var run Run
	if old != nil {
		run = *old
		run.Branches = slices.Clone(old.Branches)
		run.ProtectedBranches = slices.Clone(old.ProtectedBranches)
		if !slices.Contains(run.Branches, reg.Branch) {
			run.Branches = append(run.Branches, reg.Branch)
		}
		if reg.Protected {
			if len(old.ProtectedBranches) == 0 {
				prior, err := beforeVerification(r, old, queueMax)
				if err != nil {
					return false, err
				}
				run.BeforeVerification = &prior
			}
			run.CacheScope = scope
			if run.CacheLandedAt == nil {
				run.CacheLandedAt = &now
			}
			if !slices.Contains(run.ProtectedBranches, reg.Branch) {
				run.ProtectedBranches = append(run.ProtectedBranches, reg.Branch)
			}
		}
		run.SupersededBy = nil
		// The registration read the commit's own pipeline. The comparison
		// is of the parsed jobs, so a change to what the parser yields for
		// the same file runs the jobs again.
		if !sameJSON(run.Pipeline, reg.Pipeline) {
			if _, err := TakePipeline(w, &run, reg.Pipeline,
				"Stopped: the commit's pipeline does not define this job so.", now); err != nil {
				return false, err
			}
		}
	} else {
		seq, err := w.Next("ci_seq")
		if err != nil {
			return false, err
		}
		run = Run{Repo: reg.Repo, RepoPath: reg.RepoPath, SHA: reg.SHA, Tree: reg.Tree, Seq: seq, CreatedAt: now,
			ProtectedBranches: []string{}, Branches: []string{reg.Branch}, Pipeline: reg.Pipeline,
			CacheScope: scope, Pulls: []uint64{}}
		if reg.Protected {
			run.ProtectedBranches = []string{reg.Branch}
			run.CacheLandedAt = &now
		}
	}
	run.Inputs = SortedMap[string](reg.Inputs)
	if run.Inputs == nil {
		run.Inputs = SortedMap[string]{}
	}
	run.Pulls = slices.Clone(run.Pulls)
	for _, pull := range asking {
		if at, found := slices.BinarySearch(run.Pulls, pull); !found {
			run.Pulls = slices.Insert(run.Pulls, at, pull)
		}
	}
	run.Selection = reg.Selection
	if run.CacheScope == "protected" {
		run.Selection = nil
	}
	if run.CacheScope == "protected" && old != nil && old.CacheScope != "protected" {
		attempts, err := AttemptsOf(r, run.Repo, run.SHA)
		if err != nil {
			return false, err
		}
		for i := range attempts {
			a := &attempts[i]
			if a.RetryDecision != nil && !a.RetryDecision.Selection.IsEmpty() {
				if _, err := stop(w, a, "Stopped: protected-branch checks select their runner automatically.", true, now); err != nil {
					return false, err
				}
			}
		}
	}
	// Skipped attempts consume no queue capacity, including while waiting.
	skipped, err := registerSkips(w, &run, reg.Network, now)
	if err != nil {
		return false, err
	}
	queued := false
	if !run.Waiting {
		todo, err := jobsToRun(r, &run)
		if err != nil {
			return false, err
		}
		if queued, err = admitJobs(w, &run, todo, reg.Order, reg.Network, queueMax, now); err != nil {
			return false, err
		}
	}
	changed := old == nil || !sameJSON(old, &run)
	if err := PutRun(w, &run); err != nil {
		return false, err
	}
	return queued || skipped || changed, nil
}

// registerSkips records the selection's skip of every skipped job, keeping
// real executions and manual retries and refreshing only decisions.
func registerSkips(w *store.Writer, run *Run, network bool, now string) (bool, error) {
	jobs := run.Pipeline.JobList()
	if jobs == nil {
		return false, nil
	}
	current, err := CurrentAttempts(&w.Reader, run.Repo, run.SHA, jobs)
	if err != nil {
		return false, err
	}
	skipped := false
	for j := range jobs {
		job := &jobs[j]
		if !run.Skips(job.Name) {
			continue
		}
		skip := PathSkip{Reason: SkipPaths, Paths: job.Paths, Bases: run.Selection.Bases}
		if slices.Contains(run.Selection.PostMergeJobs, job.Name) {
			skip.Reason = SkipPostMerge
		}
		var old *Attempt
		if i := slices.IndexFunc(current, func(a Attempt) bool { return a.Job.Name == job.Name }); i >= 0 {
			old = &current[i]
		}
		if old != nil && (!old.Superseded && old.PathSkip == nil && (old.Status != "queued" || !old.AllowReuse) ||
			old.PathSkip != nil && sameJSON(old.PathSkip, &skip)) {
			continue
		}
		var a *Attempt
		var replaced *Attempt
		if old != nil && old.Status == "queued" && !old.Superseded {
			copied := *old
			a, replaced = &copied, old
		} else if a, err = newAttempt(w, run, job, network, now); err != nil {
			return false, err
		}
		conclude(a, "skipped", ptr(skip.Text()), now)
		a.PathSkip = &skip
		if err := putAttempt(w, replaced, a); err != nil {
			return false, err
		}
		skipped = true
	}
	return skipped, nil
}

// TakePipeline gives run (written by the caller) its commit's pipeline.
// Every unfinished attempt of a job definition the pipeline does not have
// is stopped with why, so nothing runs, or is queued again after an
// interruption, that is not the commit's. It returns how many it stopped.
func TakePipeline(w *store.Writer, run *Run, pipeline PipelineState, why, now string) (int, error) {
	run.Pipeline = pipeline
	jobs := run.Pipeline.JobList()
	attempts, err := AttemptsOf(&w.Reader, run.Repo, run.SHA)
	if err != nil {
		return 0, err
	}
	stopped := 0
	for i := range attempts {
		if hasJob(jobs, &attempts[i].Job) {
			continue
		}
		ok, err := stop(w, &attempts[i], why, false, now)
		if err != nil {
			return 0, err
		}
		if ok {
			stopped++
		}
	}
	return stopped, nil
}

// stop ends an unfinished attempt: a queued one is concluded `cancelled`,
// a running one is asked to stop. It returns false for a finished one.
func stop(w *store.Writer, a *Attempt, why string, superseded bool, now string) (bool, error) {
	x := *a
	switch a.Status {
	case "queued":
		conclude(&x, "cancelled", &why, now)
	case "in_progress":
		x.CancelRequested = true
		x.Details = &why
	default:
		return false, nil
	}
	x.Superseded = x.Superseded || superseded
	return true, putAttempt(w, a, &x)
}

// StopRepo ends the CI work of the repository repo (its id): every
// unfinished attempt stops and its waiting runs leave the waiting queue.
func StopRepo(w *store.Writer, repo, why, now string) error {
	r := &w.Reader
	pending, err := r.PrefixRaw(store.IxCIPending, nil, nil, store.NoLimit)
	if err != nil {
		return err
	}
	var ids []string
	for _, raw := range pending {
		ids = append(ids, string(raw.Value))
	}
	running, err := active(r)
	if err != nil {
		return err
	}
	for _, a := range running {
		ids = append(ids, a.ID)
	}
	for _, id := range ids {
		a, err := GetAttempt(r, id)
		if err != nil {
			return err
		}
		if a != nil && a.Repo == repo {
			if _, err := stop(w, a, why, false, now); err != nil {
				return err
			}
		}
	}
	waiting, err := r.PrefixRaw(store.IxCIWaiting, nil, nil, store.NoLimit)
	if err != nil {
		return err
	}
	for _, raw := range waiting {
		run, err := getRecord[Run](r, store.CIRuns, raw.Value)
		if err != nil {
			return err
		}
		if run != nil && run.Repo == repo {
			run.Waiting = false
			if err := PutRun(w, run); err != nil {
				return err
			}
		}
	}
	return nil
}

// admitJobs queues jobs of run when they all fit, else marks the run
// waiting. It reports whether it queued any.
func admitJobs(w *store.Writer, run *Run, jobs []ci.JobDef, order []string, network bool, queueMax int, now string) (bool, error) {
	r := &w.Reader
	if len(jobs) == 0 {
		run.Waiting = false
		return false, nil
	}
	verifying, err := verifyRunning(r, run.Repo, run.SHA)
	if err != nil {
		return false, err
	}
	if !verifying {
		p, err := RunClass(r, run)
		if err != nil {
			return false, err
		}
		count, err := admissionCount(r, p.Class, queueMax+1, nil)
		if err != nil {
			return false, err
		}
		if count+len(jobs) > queueMax {
			run.Waiting = true
			return false, nil
		}
	}
	position := func(name string) int {
		if i := slices.Index(order, name); i >= 0 {
			return i
		}
		return len(order)
	}
	sorted := slices.Clone(jobs)
	slices.SortStableFunc(sorted, func(a, b ci.JobDef) int { return position(a.Name) - position(b.Name) })
	for i := range sorted {
		a, err := newAttempt(w, run, &sorted[i], network, now)
		if err != nil {
			return false, err
		}
		if err := putAttempt(w, nil, a); err != nil {
			return false, err
		}
	}
	run.Waiting = false
	return true, nil
}

// AdmissionOrders are ephemeral admission orders by repository id and
// commit.
type AdmissionOrders map[[2]string][]string

// WaitingCandidates are the waiting runs that fit, in class, then
// registration order. The same capacity snapshot is used before Git reads
// and at admission; earlier candidates consume virtual slots in their own
// class.
func WaitingCandidates(r *store.Reader, queueMax int) ([]Run, error) {
	raws, err := r.PrefixRaw(store.IxCIWaiting, nil, nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	type entry struct {
		class Class
		run   Run
	}
	var waiting []entry
	for _, raw := range raws {
		run, err := getRecord[Run](r, store.CIRuns, raw.Value)
		if err != nil {
			return nil, err
		}
		if run != nil {
			p, err := RunClass(r, run)
			if err != nil {
				return nil, err
			}
			waiting = append(waiting, entry{p.Class, *run})
		}
	}
	slices.SortStableFunc(waiting, func(a, b entry) int {
		if a.class != b.class {
			return int(a.class) - int(b.class)
		}
		return compareUint(a.run.Seq, b.run.Seq)
	})
	var admitted []Run
	added, activeAdded := 0, 0
	for _, e := range waiting {
		jobs, err := jobsToRun(r, &e.run)
		if err != nil {
			return nil, err
		}
		count := len(jobs)
		isActive := e.class < ClassDeferred
		extra := added
		if isActive {
			extra = activeAdded
		}
		if count != 0 {
			queued, err := admissionCount(r, e.class, queueMax+1, nil)
			if err != nil {
				return nil, err
			}
			if queued+extra+count > queueMax {
				break
			}
		}
		added += count
		if isActive {
			activeAdded += count
		}
		admitted = append(admitted, e.run)
	}
	return admitted, nil
}

func compareUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// AdmitWaiting admits waiting runs in class order, then registration order,
// while they fit. It returns the (repository path, commit) of every run
// admitted.
func AdmitWaiting(w *store.Writer, queueMax int, orders AdmissionOrders, now string) ([][2]string, error) {
	r := &w.Reader
	candidates, err := WaitingCandidates(r, queueMax)
	if err != nil {
		return nil, err
	}
	var admitted [][2]string
	for i := range candidates {
		run := &candidates[i]
		network, err := networkOf(r, run.Repo)
		if err != nil {
			return nil, err
		}
		jobs, err := jobsToRun(r, run)
		if err != nil {
			return nil, err
		}
		if _, err := admitJobs(w, run, jobs, orders[[2]string{run.Repo, run.SHA}], network, queueMax, now); err != nil {
			return nil, err
		}
		if run.Waiting {
			break
		}
		if err := PutRun(w, run); err != nil {
			return nil, err
		}
		admitted = append(admitted, [2]string{run.RepoPath, run.SHA})
	}
	return admitted, nil
}

func networkOf(r *store.Reader, repo string) (bool, error) {
	var x Repo
	found, err := r.Get(store.Repos, idKey(repo), &x)
	return found && x.CINetwork, err
}

// BranchLeft records that branch moved away from sha (to by, or was
// deleted). When no branch wants the commit any more, its queued attempts
// are cancelled and its running ones asked to stop: their results can only
// ever describe sha.
func BranchLeft(w *store.Writer, repo, sha, branch, by, now string) (bool, error) {
	r := &w.Reader
	if verifying, err := verifyRunning(r, repo, sha); err != nil || verifying {
		return false, err
	}
	old, err := GetRun(r, repo, sha)
	if err != nil || old == nil {
		return false, err
	}
	run := *old
	run.Branches = slices.DeleteFunc(slices.Clone(old.Branches), func(b string) bool { return b == branch })
	if len(run.Branches) == 0 && run.SupersededBy == nil {
		run.SupersededBy = &by
		run.Waiting = false
		reason := fmt.Sprintf("Superseded: %s moved from %s to %s.", branch, sha, by)
		attempts, err := AttemptsOf(r, repo, sha)
		if err != nil {
			return false, err
		}
		for i := range attempts {
			if attempts[i].Purpose == PurposeCheck {
				if _, err := stop(w, &attempts[i], reason, true, now); err != nil {
					return false, err
				}
			}
		}
	}
	if sameJSON(&run, old) {
		return false, nil
	}
	return true, PutRun(w, &run)
}

// Claimed is what a runner receives with a claimed attempt.
type Claimed struct {
	Attempt   Attempt   `json:"attempt"`
	Lease     string    `json:"lease"`
	ExpiresAt string    `json:"expires_at"`
	Reuse     *ci.Reuse `json:"reuse"`
}

// QueuedJob is a queued attempt as the scheduler sees it: with the scope,
// inputs and verified commit of its run copied in, its reuse candidate, and
// its class.
type QueuedJob struct {
	Attempt Attempt
	Reuse   *ci.Reuse
	class   Class
}

// ScheduledJobs is the queue order before applying a runner's image
// inventory, without changing any attempt or lease: just the best class
// (firstOnly) or every class.
func ScheduledJobs(r *store.Reader, firstOnly bool) ([]QueuedJob, error) {
	snapshot := newSnapshot(nil)
	best := ClassLast
	raws, err := r.PrefixRaw(store.IxCIPending, nil, nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	var candidates []QueuedJob
	for _, raw := range raws {
		a, err := pendingAttempt(r, raw.Value)
		if err != nil {
			return nil, err
		}
		p, err := snapshot.classOf(r, a)
		if err != nil {
			return nil, err
		}
		if firstOnly && p.Class > best {
			continue
		}
		if firstOnly && p.Class < best {
			best = p.Class
			candidates = candidates[:0]
		}
		// A protected branch may have come to want this commit since admission.
		run, err := GetRun(r, a.Repo, a.SHA)
		if err != nil {
			return nil, err
		}
		if a.Purpose == PurposeCheck && run != nil {
			a.CacheScope = run.CacheScope
		}
		if a.Job.VerifiedSHA {
			if a.VerifiedSHA, err = latestVerifiedSHA(r, a.Repo); err != nil {
				return nil, err
			}
		}
		repair := false
		if run != nil {
			if repair, err = repairIsRun(r, run); err != nil {
				return nil, err
			}
		}
		a.Inputs = nil
		if run != nil && !repair {
			if digest, ok := run.Inputs[a.Job.Name]; ok {
				a.Inputs = &digest
			}
		}
		candidates = append(candidates, QueuedJob{Attempt: *a, class: p.Class})
	}
	sources := map[reuseSourceKey][]Attempt{}
	for i := range candidates {
		c := &candidates[i]
		if c.Attempt.AllowReuse && c.Attempt.Purpose == PurposeCheck {
			if c.Reuse, err = reuseOf(r, &c.Attempt, sources); err != nil {
				return nil, err
			}
		}
		if firstOnly && c.Reuse != nil {
			return []QueuedJob{*c}, nil
		}
	}
	slices.SortStableFunc(candidates, func(a, b QueuedJob) int {
		if a.class != b.class {
			return int(a.class) - int(b.class)
		}
		if (a.Reuse == nil) != (b.Reuse == nil) {
			if a.Reuse == nil {
				return 1
			}
			return -1
		}
		return compareUint(a.Attempt.Seq, b.Attempt.Seq)
	})
	return candidates, nil
}

// ClaimRunner is a runner asking for work, as its latest report describes
// it.
type ClaimRunner struct {
	Name        string
	Images      []ci.Image
	Limits      ci.JobLimits
	Machine     *ci.Machine
	HasFreeSlot bool
	RAMFresh    bool
	// CacheGroups are the cache fingerprints the runner holds; nil is
	// unknown, which allows every one.
	CacheGroups          *[]string
	RAMUnsupportedImages []string
	MemberUsage          ci.Usage
}

func (c *ClaimRunner) ramMemory(b *budget, reserve resources) *ci.Machine {
	if c.Machine == nil || !c.RAMFresh {
		return nil
	}
	machine := *c.Machine
	if b.physical {
		hostReserve := c.Limits.MemoryReserveMiB(machine.TotalMemoryMiB)
		machine.AvailableMemoryMiB = min(machine.AvailableMemoryMiB,
			saturatingAdd(saturatingSub(b.free.memory, reserve.memory), hostReserve))
	}
	if machine.Commit != nil {
		commit := *machine.Commit
		commit.AvailableMiB = 0
		if b.commit != nil {
			commit.AvailableMiB = *b.commit
		}
		machine.Commit = &commit
	}
	return &machine
}

func (c *ClaimRunner) ramAllows(a *Attempt, machine *ci.Machine) bool {
	return a.Job.RAMWorkspace != nil && machine != nil &&
		a.Job.RAMWorkspace.MemoryAllows(a.Job.TmpfsMiB, c.Limits.MaxMemoryMiB, c.Limits, machine) &&
		c.ramCacheAvailable(a)
}

func (c *ClaimRunner) ramCacheAvailable(a *Attempt) bool {
	cache := a.Job.Cache
	return cache != nil && (c.CacheGroups == nil ||
		slices.Contains(*c.CacheGroups, ci.CacheOwnerForJob(a.RepoPath, &a.Job, cache).Fingerprint()))
}

func (c *ClaimRunner) ramCapable(a *Attempt) bool {
	ram, machine := a.Job.RAMWorkspace, c.Machine
	if ram == nil || machine == nil ||
		!ram.MemoryCapacityAllows(a.Job.TmpfsMiB, c.Limits.MaxMemoryMiB, c.Limits, machine.TotalMemoryMiB) {
		return false
	}
	if total, _ := capacity(machine, c.Limits, nil, ci.Usage{}); total.cpus < uint64(c.Limits.MaxCPUs) {
		return false
	}
	i := slices.IndexFunc(c.Images, func(image ci.Image) bool { return image.Supports(a.Job.Image) })
	return i >= 0 && !slices.Contains(c.RAMUnsupportedImages, c.Images[i].Digest) && c.ramCacheAvailable(a)
}

func runsOn(a *Attempt, runner string) bool {
	return a.Runner != nil && fold(*a.Runner) == fold(runner)
}

func (c *ClaimRunner) budget(running []Attempt) *budget {
	if !c.HasFreeSlot {
		return nil
	}
	if c.Machine == nil {
		return &budget{}
	}
	var mine []*Attempt
	for i := range running {
		if runsOn(&running[i], c.Name) {
			mine = append(mine, &running[i])
		}
	}
	if uint64(len(mine))+c.MemberUsage.Slots >= uint64(c.Limits.MaxJobs) {
		return nil
	}
	b := &budget{physical: true}
	b.total, b.free = capacity(c.Machine, c.Limits, mine, c.MemberUsage)
	if commit := c.Machine.Commit; commit != nil {
		free := commit.AvailableMiB
		for _, a := range mine {
			if !slices.Contains(commit.StartedAttempts, a.ID) && a.Allocation != nil {
				free = saturatingSub(free, a.Allocation.VMMemoryMiB)
			}
		}
		b.commit = ptr(saturatingSub(free, c.MemberUsage.MemoryMiB))
	}
	return b
}

// budget is what a runner has left: physical CPUs and memory (total and
// free) when it reported its machine, and commit memory when the machine
// accounts for it.
type budget struct {
	physical    bool
	total, free resources
	commit      *uint64
}

func (b *budget) shortfall(allocation Allocation, reserve resources) (resources, uint64) {
	var physical resources
	if b.physical {
		physical = allocation.resources().minus(b.free.minus(reserve))
	}
	var commit uint64
	if b.commit != nil {
		commit = saturatingSub(allocation.VMMemoryMiB, *b.commit)
	}
	return physical, commit
}

func allocationOf(r *store.Reader, a *Attempt, limits ci.JobLimits) (Allocation, uint64, error) {
	reserved, samples, err := estimateMemory(r, a, limits)
	return Allocation{CPUs: limits.MaxCPUs, VMMemoryMiB: limits.MaxMemoryMiB, ReservedMemoryMiB: reserved}, samples, err
}

// ClaimQueue is one read of the queue for claims: the running attempts and
// the scheduled order.
type ClaimQueue struct {
	active  []Attempt
	ordered []QueuedJob
}

// ReadClaimQueue reads the queue.
func ReadClaimQueue(r *store.Reader) (*ClaimQueue, error) {
	running, err := active(r)
	if err != nil {
		return nil, err
	}
	ordered, err := ScheduledJobs(r, false)
	return &ClaimQueue{running, ordered}, err
}

// UsageByRunner is what the attempts runner name runs hold.
func (q *ClaimQueue) UsageByRunner(name string) ci.Usage {
	var usage ci.Usage
	for i := range q.active {
		a := &q.active[i]
		if !runsOn(a, name) {
			continue
		}
		var held resources
		if a.Allocation != nil {
			held = a.Allocation.resources()
		}
		usage = usage.Plus(ci.Usage{Slots: 1, CPUs: held.cpus, MemoryMiB: held.memory})
	}
	return usage
}

// NextJob is the attempt runner would claim now; alternatives are the
// other runners that could take work, read only when a choice needs them.
func (q *ClaimQueue) NextJob(r *store.Reader, runner *ClaimRunner, now string, alternatives func() ([]ClaimRunner, error)) (*Attempt, error) {
	choice, _, err := q.selectFor(r, runner, now, alternatives)
	if err != nil || choice == nil {
		return nil, err
	}
	return &q.ordered[choice.index].Attempt, nil
}

func (q *ClaimQueue) selectFor(r *store.Reader, runner *ClaimRunner, now string, alternatives func() ([]ClaimRunner, error)) (*claimChoice, []claimWait, error) {
	var peers []ClaimRunner
	if slices.ContainsFunc(q.ordered, func(j QueuedJob) bool {
		a := &j.Attempt
		return a.Purpose == PurposeCheck && a.Job.RAMWorkspace != nil && a.Job.Cache != nil ||
			a.RetryDecision != nil && a.RetryDecision.PreferOtherUntil != nil && now >= *a.RetryDecision.PreferOtherUntil
	}) {
		var err error
		if peers, err = alternatives(); err != nil {
			return nil, nil, err
		}
	}
	scan := claimScan{ordered: q.ordered, active: q.active, now: now, runners: []*ClaimRunner{runner}}
	for i := range peers {
		scan.runners = append(scan.runners, &peers[i])
	}
	choices, waits, err := scan.choices(r, runner)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case len(choices) >= 2 && choices[0].allocation != nil:
		choice, err := scan.preferRAM(r, choices, peers)
		return &choice, waits, err
	case len(choices) > 0:
		return &choices[0], waits, nil
	}
	return nil, waits, nil
}

// ClaimImages chooses a compatible attempt for runner and reserves its
// capacity in the lease transaction. The wait is what kept the runner from
// the first attempt it could have run, if anything.
func ClaimImages(w *store.Writer, runner ClaimRunner, leaseSecs uint64, now string, alternatives func() ([]ClaimRunner, error)) (*Claimed, *ResourceWait, error) {
	r := &w.Reader
	queue, err := ReadClaimQueue(r)
	if err != nil {
		return nil, nil, err
	}
	choice, waits, err := queue.selectFor(r, &runner, now, alternatives)
	if err != nil {
		return nil, nil, err
	}
	machine := snapshotOf(runner.Machine)
	refreshCutoff := Earlier(now, deferralRefreshSecs)
	for _, wait := range waits {
		a := &queue.ordered[wait.index].Attempt
		previous, ok := a.RunnerDeferrals[runner.Name]
		if ok && !(previous.At <= refreshCutoff && previous.ResourceWait != wait.reason) {
			continue
		}
		// Do not persist the run-derived fields of the scheduling copy.
		stored, err := pendingAttempt(r, []byte(a.ID))
		if err != nil {
			return nil, nil, err
		}
		if stored.RunnerDeferrals == nil {
			stored.RunnerDeferrals = SortedMap[ResourceDeferral]{}
		}
		stored.RunnerDeferrals[runner.Name] = ResourceDeferral{At: now, Machine: machine, ResourceWait: wait.reason}
		if err := w.Put(store.CIAttempts, AttemptKey(a.ID), stored); err != nil {
			return nil, nil, err
		}
	}
	var waiting *ResourceWait
	if i := slices.IndexFunc(waits, func(w claimWait) bool { return w.beforeChoice }); i >= 0 {
		waiting = &waits[i].reason
	}
	if choice == nil {
		return nil, waiting, nil
	}
	chosen := queue.ordered[choice.index]
	reuse := chosen.Reuse
	if choice.allocation != nil {
		reuse = nil
	}
	a := chosen.Attempt
	a.RunnerClaim = &RunnerClaim{Machine: machine, MemorySamples: choice.memorySamples, Budget: choice.budget}
	claimed, err := claimSelected(w, runner.Name, leaseSecs, now, a, reuse, choice.allocation)
	return claimed, waiting, err
}

type claimChoice struct {
	index         int
	allocation    *Allocation
	memorySamples *uint64
	budget        *ClaimBudget
	ram           bool
}

type claimWait struct {
	index        int
	beforeChoice bool
	reason       ResourceWait
}

type claimScan struct {
	ordered []QueuedJob
	active  []Attempt
	now     string
	runners []*ClaimRunner
}

type estimate struct {
	allocation Allocation
	samples    uint64
}

func (s *claimScan) choices(r *store.Reader, runner *ClaimRunner) ([]claimChoice, []claimWait, error) {
	var choices []claimChoice
	var waiting []claimWait
	b := runner.budget(s.active)
	if b == nil {
		return choices, waiting, nil
	}
	var reserve resources
	ramMemory := runner.ramMemory(b, reserve)
	estimates := map[[2]string]estimate{}
	// The queue view ranks any reuse candidate first. Claim order depends on
	// the runner's image, including when comparing choices for a peer.
	type entry struct {
		index        int
		image        *ci.Image
		reuseMatches bool
	}
	images := map[string]*ci.Image{}
	ordered := make([]entry, len(s.ordered))
	for index := range s.ordered {
		j := &s.ordered[index]
		image, ok := images[j.Attempt.Job.Image]
		if !ok {
			if i := slices.IndexFunc(runner.Images, func(x ci.Image) bool { return x.Supports(j.Attempt.Job.Image) }); i >= 0 {
				image = &runner.Images[i]
			}
			images[j.Attempt.Job.Image] = image
		}
		ordered[index] = entry{index, image, j.Reuse != nil && image != nil && j.Reuse.ImageDigest == image.Digest}
	}
	slices.SortStableFunc(ordered, func(x, y entry) int {
		a, b := &s.ordered[x.index], &s.ordered[y.index]
		if a.class != b.class {
			return int(a.class) - int(b.class)
		}
		if x.reuseMatches != y.reuseMatches {
			if x.reuseMatches {
				return -1
			}
			return 1
		}
		return compareUint(a.Attempt.Seq, b.Attempt.Seq)
	})
	for _, e := range ordered {
		j := &s.ordered[e.index]
		a := &j.Attempt
		if len(choices) > 0 {
			head := &s.ordered[choices[0].index]
			// Immediate reuse ends the scan. RAM can only reorder ordinary
			// checks of this class, repository, and commit.
			if j.class != head.class || a.Purpose != PurposeCheck || head.Attempt.Purpose != PurposeCheck ||
				a.Repo != head.Attempt.Repo || a.SHA != head.Attempt.SHA {
				break
			}
		}
		if e.image == nil {
			continue
		}
		if retry := a.RetryDecision; retry != nil {
			if !retry.Selection.allows(runner.Name) {
				continue
			}
			if until := retry.PreferOtherUntil; until != nil && retry.isFailedRunner(runner.Name) {
				if s.now < *until {
					continue
				}
				other, err := alternativeCanRun(r, a, s.runners, runner, s.active)
				if err != nil {
					return nil, nil, err
				}
				if other {
					continue
				}
			}
		}
		if e.reuseMatches {
			choices = append(choices, claimChoice{index: e.index})
			break
		}
		key := [2]string{a.Repo, a.Job.Name}
		est, ok := estimates[key]
		if !ok {
			allocation, samples, err := allocationOf(r, a, runner.Limits)
			if err != nil {
				return nil, nil, err
			}
			est = estimate{allocation, samples}
			estimates[key] = est
		}
		short, commitShortfall := b.shortfall(est.allocation, reserve)
		if short == (resources{}) && commitShortfall == 0 {
			choice := claimChoice{index: e.index, allocation: &est.allocation, memorySamples: ptr(est.samples),
				ram: a.Purpose == PurposeCheck && runner.ramAllows(a, ramMemory) &&
					!slices.Contains(runner.RAMUnsupportedImages, e.image.Digest)}
			if b.physical && runner.Machine != nil {
				remaining := b.free.minus(reserve).minus(est.allocation.resources())
				choice.budget = &ClaimBudget{MemoryReserveMiB: runner.Limits.MemoryReserveMiB(runner.Machine.TotalMemoryMiB),
					RemainingCPUs: remaining.cpus, RemainingMemoryMiB: remaining.memory}
				if b.commit != nil {
					choice.budget.RemainingCommitMiB = ptr(saturatingSub(*b.commit, est.allocation.VMMemoryMiB))
				}
			}
			choices = append(choices, choice)
			continue
		}
		beforeChoice := len(choices) == 0
		waiting = append(waiting, claimWait{index: e.index, beforeChoice: beforeChoice, reason: ResourceWait{
			AttemptID: a.ID, Repo: a.RepoPath, Job: a.Job.Name, CPUShortfall: short.cpus,
			MemoryShortfallMiB: short.memory, CommitShortfallMiB: commitShortfall}})
		need := est.allocation.resources()
		if beforeChoice && reserve == (resources{}) && b.physical && need.minus(b.total) == (resources{}) {
			reserve = need
			ramMemory = runner.ramMemory(b, reserve)
		}
	}
	return choices, waiting, nil
}

func (s *claimScan) preferRAM(r *store.Reader, choices []claimChoice, peers []ClaimRunner) (claimChoice, error) {
	first := choices[0]
	if ram := s.preferredRAM(choices); ram != nil {
		if ram.index == first.index {
			return first, nil
		}
		// If the peer would otherwise execute this job and cannot start
		// ours, keep both slots working.
		for i := range peers {
			other, _, err := s.choices(r, &peers[i])
			if err != nil {
				return first, err
			}
			if len(other) > 0 && other[0].index == ram.index &&
				!slices.ContainsFunc(other, func(c claimChoice) bool { return c.index == first.index }) {
				return first, nil
			}
		}
		return *ram, nil
	}
	if s.ordered[first.index].Attempt.Job.RAMWorkspace != nil {
		// A disk runner that polls first can take another job immediately
		// when a peer can take its first job in RAM in this same group.
		for i := range peers {
			peer := &peers[i]
			if !peer.RAMFresh || peer.Machine == nil {
				continue
			}
			other, _, err := s.choices(r, peer)
			if err != nil {
				return first, err
			}
			if preferred := s.preferredRAM(other); preferred != nil && preferred.index == first.index {
				for _, candidate := range choices[1:] {
					if !slices.ContainsFunc(other, func(c claimChoice) bool { return c.index == candidate.index && c.ram }) {
						return candidate, nil
					}
				}
				return choices[1], nil
			}
		}
	}
	return first, nil
}

// preferredRAM is the RAM choice the fewest runners could take in RAM,
// queue order breaking ties. Every RAM choice already includes the runner
// choosing it; counting it as well leaves the ranking intact.
func (s *claimScan) preferredRAM(choices []claimChoice) *claimChoice {
	var best *claimChoice
	bestCount := 0
	for i := range choices {
		if !choices[i].ram {
			continue
		}
		count := 0
		for _, runner := range s.runners {
			if runner.ramCapable(&s.ordered[choices[i].index].Attempt) {
				count++
			}
		}
		if best == nil || count < bestCount {
			best, bestCount = &choices[i], count
		}
	}
	return best
}

func alternativeCanRun(r *store.Reader, a *Attempt, alternatives []*ClaimRunner, requester *ClaimRunner, running []Attempt) (bool, error) {
	for _, runner := range alternatives {
		if fold(runner.Name) == fold(requester.Name) || a.RetryDecision != nil && !a.RetryDecision.Selection.allows(runner.Name) {
			continue
		}
		jobs := 0
		for i := range running {
			if runsOn(&running[i], runner.Name) {
				jobs++
			}
		}
		if jobs >= int(runner.Limits.MaxJobs) ||
			!slices.ContainsFunc(runner.Images, func(i ci.Image) bool { return i.Supports(a.Job.Image) }) {
			continue
		}
		b := runner.budget(running)
		if b == nil {
			continue
		}
		allocation, _, err := allocationOf(r, a, runner.Limits)
		if err != nil {
			return false, err
		}
		if short, commit := b.shortfall(allocation, resources{}); short == (resources{}) && commit == 0 {
			return true, nil
		}
	}
	return false, nil
}

// capacity is the total and the free CPUs and memory of machine with
// running (and the member runs' usage) holding their share.
func capacity(machine *ci.Machine, limits ci.JobLimits, running []*Attempt, memberUsage ci.Usage) (resources, resources) {
	offered := ci.Capacity(machine, limits)
	reserve := limits.MemoryReserveMiB(machine.TotalMemoryMiB)
	total := resources{offered.CPUs, offered.MemoryMiB}
	used := resources{memberUsage.CPUs, memberUsage.MemoryMiB}
	for _, a := range running {
		if a.Allocation != nil {
			used = used.plus(a.Allocation.resources())
		}
	}
	free := total.minus(used)
	free.memory = min(free.memory, saturatingSub(machine.AvailableMemoryMiB, reserve))
	return total, free
}

// estimateMemory is the 90th percentile of the guest peaks of the latest 20
// successes of a's job at this allocation, and how many there were; the VM
// size without any.
func estimateMemory(r *store.Reader, a *Attempt, limits ci.JobLimits) (uint64, uint64, error) {
	raws, err := r.PrefixRaw(store.IxCIMemory, memoryKey(a, limits.MaxCPUs, limits.MaxMemoryMiB), nil, 20)
	if err != nil {
		return 0, 0, err
	}
	samples := make([]uint64, len(raws))
	for i, raw := range raws {
		if len(raw.Value) != 8 {
			return 0, 0, errInternal("invalid CI memory sample")
		}
		samples[i] = binary.BigEndian.Uint64(raw.Value)
	}
	if len(samples) == 0 {
		return limits.MaxMemoryMiB, 0, nil
	}
	slices.Sort(samples)
	n := len(samples)
	return samples[(n*9+9)/10-1], uint64(n), nil
}

func claimSelected(w *store.Writer, runner string, leaseSecs uint64, now string, a Attempt, reuse *ci.Reuse, allocation *Allocation) (*Claimed, error) {
	old, err := GetAttempt(&w.Reader, a.ID)
	if err != nil {
		return nil, err
	}
	lease := "bvl_" + loopbackauth.RandomSecret(24)
	expiresAt := Later(now, leaseSecs)
	a.Status = "in_progress"
	a.WaitForRunner = false
	a.LeaseHash = ptr(leaseHash(lease))
	a.LeaseExpiresAt = &expiresAt
	a.Runner = &runner
	a.Allocation = allocation
	a.StartedAt = &now
	if err := putAttempt(w, old, &a); err != nil {
		return nil, err
	}
	return &Claimed{Attempt: a, Lease: lease, ExpiresAt: expiresAt, Reuse: reuse}, nil
}

func leaseHash(lease string) string {
	sum := sha256.Sum256([]byte(lease))
	return hex.EncodeToString(sum[:])
}

// DurationSecs is how long a completed attempt ran, from its claim to its
// conclusion.
func DurationSecs(a *Attempt) *uint64 {
	if a.StartedAt == nil || a.FinishedAt == nil {
		return nil
	}
	started, err1 := base.ParseRFC3339(*a.StartedAt)
	finished, err2 := base.ParseRFC3339(*a.FinishedAt)
	if err1 != nil || err2 != nil {
		return nil
	}
	secs := int64(finished.Sub(started) / time.Second)
	if secs < 0 {
		return nil
	}
	return ptr(uint64(secs))
}

// Later is secs after now (or after the current time, when now does not
// read).
func Later(now string, secs uint64) string { return shifted(now, time.Duration(secs)*time.Second) }

// Earlier is secs before now.
func Earlier(now string, secs uint64) string { return shifted(now, -time.Duration(secs)*time.Second) }

func shifted(now string, by time.Duration) string {
	t, err := base.ParseRFC3339(now)
	if err != nil {
		t = time.Now()
	}
	return formatTime(t.Add(by))
}

// Leased is attempt id when lease is its current, unexpired lease.
// Anything else (expired, concluded, superseded by a re-queue, another
// runner's) is 409 conflict.
func Leased(r *store.Reader, id, lease, now string) (*Attempt, error) {
	stale := errConflict("The lease is not the current lease of attempt %s (expired, cancelled, or superseded).", id)
	a, err := GetAttempt(r, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, stale
	}
	current, expires := "", ""
	if a.LeaseHash != nil {
		current = *a.LeaseHash
	}
	if a.LeaseExpiresAt != nil {
		expires = *a.LeaseExpiresAt
	}
	same := subtle.ConstantTimeCompare([]byte(current), []byte(leaseHash(lease))) == 1
	if a.Status != "in_progress" || !same || expires < now {
		return nil, stale
	}
	return a, nil
}

// Heartbeat renews the lease; the attempt tells the runner whether to
// stop.
func Heartbeat(w *store.Writer, id, lease string, leaseSecs uint64, now string) (*Attempt, error) {
	old, err := Leased(&w.Reader, id, lease, now)
	if err != nil {
		return nil, err
	}
	a := *old
	a.LeaseExpiresAt = ptr(Later(now, leaseSecs))
	return &a, putAttempt(w, old, &a)
}

// RecordReportResults keeps the release points and the failing tests the
// log and artifacts showed, so they outlive the files.
func RecordReportResults(w *store.Writer, a *Attempt, points []string, failedTests *[]string) (*Attempt, error) {
	if len(points) == 0 && failedTests == nil {
		return a, nil
	}
	next := *a
	next.FailedTests = failedTests
	next.ReleasePoints = []string{}
	for _, p := range points[:min(len(points), ci.MaxReleasePoints)] {
		next.ReleasePoints = append(next.ReleasePoints, ci.ReleasePointMessage(p))
	}
	return &next, putAttempt(w, a, &next)
}

// Finish concludes a leased attempt with the runner's result. A
// cancellation that was requested wins over the reported conclusion.
func Finish(w *store.Writer, id, lease, conclusion string, details *string, info ci.ResultInfo, now string) (*Attempt, error) {
	r := &w.Reader
	if !slices.Contains(Conclusions, conclusion) && conclusion != "deferred" {
		return nil, errInvalid("conclusion must be one of %s.", strings.Join(Conclusions, ", "))
	}
	if info.ImageDigest != nil && !ci.ValidDigest(*info.ImageDigest) {
		return nil, errInvalid("image_digest must be a configuration digest, sha256:<64 hex>.")
	}
	old, err := Leased(r, id, lease, now)
	if err != nil {
		return nil, err
	}
	a := *old
	if conclusion == "deferred" && !a.CancelRequested {
		if a.Allocation != nil {
			return nil, errInvalid("An execution cannot defer a held lease.")
		}
		// A reuse claim can lose its image between the inventory and lookup.
		// Return its position; a new claim must admit any actual execution.
		a.Status = "queued"
		a.LeaseHash, a.LeaseExpiresAt, a.Runner, a.RunnerClaim, a.StartedAt = nil, nil, nil, nil, nil
		return &a, putAttempt(w, old, &a)
	}
	if key := info.CacheKey; key != nil && (len(*key) != 64 || !allHex(*key) || a.Job.Cache == nil) {
		return nil, errInvalid("cache_key must be a SHA-256 key of a job with a cache.")
	}
	var rerun *Attempt
	if info.ReusedFrom != nil {
		source, err := GetAttempt(r, *info.ReusedFrom)
		if err != nil {
			return nil, err
		}
		if source == nil {
			return nil, errInvalid("No reuse source.")
		}
		if rerun, err = finishReuse(w, &a, source, conclusion, &info, now); err != nil {
			return nil, err
		}
	}
	a.ImageDigest = info.ImageDigest
	a.PeakMemoryMiB = nil
	if info.PeakMemoryMiB != nil && *info.PeakMemoryMiB > 0 {
		a.PeakMemoryMiB = info.PeakMemoryMiB
	}
	a.Resources = nil
	if info.Resources != nil && info.ReusedFrom == nil {
		res := *info.Resources
		if peak := res.GuestPeakMemoryMiB; peak != nil && (*peak == 0 || a.Allocation == nil || *peak > a.Allocation.VMMemoryMiB) {
			res.GuestPeakMemoryMiB = nil
		}
		a.Resources = &res
	}
	a.CacheKey = info.CacheKey
	if rerun != nil {
		conclude(&a, "cancelled", ptr("Stopped: the commit became a protected branch's; it runs again as one."), now)
		if err := putAttempt(w, old, &a); err != nil {
			return nil, err
		}
		return &a, putAttempt(w, nil, rerun)
	}
	if a.CancelRequested {
		why := "Cancelled."
		if a.Details != nil {
			why = *a.Details
		}
		if details != nil {
			why += fmt.Sprintf(" (the runner reported %s: %s)", conclusion, *details)
		}
		conclude(&a, "cancelled", &why, now)
	} else {
		conclude(&a, conclusion, details, now)
		a.ReusedFrom = info.ReusedFrom
	}
	var next *Attempt
	if a.Failed() {
		if next, err = prepareAutoRetry(w, &a, retryNormal, now); err != nil {
			return nil, err
		}
	}
	if err := putAttempt(w, old, &a); err != nil {
		return nil, err
	}
	if next != nil {
		return &a, putAttempt(w, nil, next)
	}
	return &a, nil
}

func allHex(s string) bool {
	return !strings.ContainsFunc(s, func(c rune) bool { return !strings.ContainsRune("0123456789abcdefABCDEF", c) })
}

// retryBudget is how an automatic retry counts: against the budget of
// three, as an absence retry waiting for a runner, or, when the runners for
// CI are disabled, without counting.
type retryBudget int

const (
	retryNormal retryBudget = iota
	retryAbsent
	retryDisabled
)

// prepareAutoRetry is the automatic retry of a protected check's failure
// old, nil when there is none. It prepares the replacement before the
// finished attempt's guidance is chosen; the caller saves the finished
// attempt first, as both use its old queue position.
func prepareAutoRetry(w *store.Writer, old *Attempt, b retryBudget, now string) (*Attempt, error) {
	r := &w.Reader
	if old.Purpose != PurposeCheck || old.CancelRequested || old.Superseded {
		return nil, nil
	}
	run, err := GetRun(r, old.Repo, old.SHA)
	if err != nil || run == nil {
		return nil, err
	}
	number := uint64(1)
	if old.AutoRetry != nil {
		number = old.AutoRetry.Number + 1
	}
	if run.CacheScope != "protected" || run.SupersededBy != nil || b != retryDisabled && number > MaxAutoRetries {
		return nil, nil
	}
	if found, err := r.Exists(store.Repos, idKey(old.Repo)); err != nil || !found {
		return nil, err
	}
	jobs := run.Pipeline.JobList()
	if jobs == nil {
		return nil, nil
	}
	current, err := CurrentAttempts(r, old.Repo, old.SHA, jobs)
	if err != nil || !slices.ContainsFunc(current, func(a Attempt) bool { return a.ID == old.ID }) {
		return nil, err
	}
	next, err := newAttempt(w, run, &old.Job, old.Network, now)
	if err != nil {
		return nil, err
	}
	next.Seq = old.Seq
	if b == retryDisabled {
		next.AutoRetry = clonePtr(old.AutoRetry)
	} else {
		root := old.ID
		if old.AutoRetry != nil {
			root = old.AutoRetry.RootAttempt
		}
		next.AutoRetry = &AutoRetry{RootAttempt: root, Number: number}
	}
	decision := retryDecisionOf(old, nil, RunnerSelection{ExcludeRunners: []string{}})
	decision.AfterFailure = decision.AfterFailure || old.RetryDecision != nil && old.RetryDecision.AfterFailure
	if decision.FailedRunner != nil {
		decision.PreferOtherUntil = ptr(Later(now, runnerRetryGraceSecs))
	}
	next.RetryDecision = &decision
	next.AllowReuse = false
	next.WaitForRunner = b != retryNormal
	return next, nil
}

// AddArtifact records an uploaded artifact (the file is already in place).
func AddArtifact(w *store.Writer, id, lease string, meta ArtifactMeta, now string) error {
	old, err := Leased(&w.Reader, id, lease, now)
	if err != nil {
		return err
	}
	a := *old
	a.Artifacts = append(slices.DeleteFunc(slices.Clone(old.Artifacts), func(x ArtifactMeta) bool { return x.Name == meta.Name }), meta)
	return putAttempt(w, old, &a)
}

// Cancel cancels a queued attempt now, or asks the runner of a running one
// to stop. A completed attempt is returned unchanged.
func Cancel(w *store.Writer, id, who, now string) (*Attempt, error) {
	old, err := GetAttempt(&w.Reader, id)
	if err != nil {
		return nil, err
	}
	if old == nil {
		return nil, errNotFound("No CI attempt %s.", id)
	}
	a := *old
	reason := fmt.Sprintf("Cancelled by %s.", who)
	switch {
	case old.Status == "queued":
		conclude(&a, "cancelled", &reason, now)
	case old.Status == "in_progress" && !old.CancelRequested:
		a.CancelRequested = true
		a.Details = &reason
	default:
		return old, nil
	}
	return &a, putAttempt(w, old, &a)
}

// RunnerSelectionSupported is whether a manual retry of run may select its
// runner: an unprotected commit some open pull request has as head.
func RunnerSelectionSupported(r *store.Reader, run *Run) (bool, error) {
	if run.CacheScope == "protected" {
		return false, nil
	}
	for _, branch := range run.Branches {
		raws, err := r.PrefixRaw(store.IxOpenPulls, store.Key{}.S(run.Repo).S(branch), nil, 1)
		if err != nil || len(raws) > 0 {
			return err == nil, err
		}
	}
	return false, nil
}

// RetrySelected queues, on who's request, a new attempt of the same job
// (with the same recorded definition) after the job's latest current
// attempt completed, on the runners selection allows.
func RetrySelected(w *store.Writer, id string, queueMax int, now, who string, selection RunnerSelection) (*Attempt, error) {
	r := &w.Reader
	old, err := GetAttempt(r, id)
	if err != nil {
		return nil, err
	}
	if old == nil {
		return nil, errNotFound("No CI attempt %s.", id)
	}
	if old.Purpose != PurposeCheck {
		return nil, errConflict("Only check attempts can be manually retried.")
	}
	if old.Status != "completed" {
		return nil, errConflict("Attempt %s is %s; only a completed attempt can be retried.", id, old.Status)
	}
	run, err := GetRun(r, old.Repo, old.SHA)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, errInternal("attempt without a run")
	}
	current, err := CurrentAttempts(r, old.Repo, old.SHA, run.Pipeline.JobList())
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(current, func(a Attempt) bool { return a.ID == old.ID }) {
		return nil, errConflict("Attempt %s is not the latest attempt of job %s as the commit's pipeline defines it.", id, old.Job.Name)
	}
	if !selection.IsEmpty() {
		supported, err := RunnerSelectionSupported(r, run)
		if err != nil {
			return nil, err
		}
		if !supported {
			return nil, errConflictCode("retry_pr_head_required", "Runner selection requires a current, unprotected pull request head.")
		}
	}
	decision := retryDecisionOf(old, &who, selection)
	replacement := *old
	replacement.RetryDecision = &decision
	p, err := newSnapshot(&old.ID).classOf(r, &replacement)
	if err != nil {
		return nil, err
	}
	reopened, err := reopenVerification(w, old)
	if err != nil {
		return nil, err
	}
	if !reopened {
		count, err := admissionCount(r, p.Class, queueMax+1, &old.ID)
		if err != nil {
			return nil, err
		}
		if count >= queueMax {
			return nil, errUnavailable("The CI queue is full (%d queued attempts); retry later.", queueMax)
		}
	}
	network, err := networkOf(r, old.Repo)
	if err != nil {
		return nil, err
	}
	a, err := newAttempt(w, run, &old.Job, network, now)
	if err != nil {
		return nil, err
	}
	a.AllowReuse = false
	a.RetryDecision = &decision
	return a, putAttempt(w, nil, a)
}

// Expire handles every in-progress attempt whose lease expired before now
// (the runner died, lost the service, or the service was down) as
// interrupted. It returns the (repository path, commit) of each.
func Expire(w *store.Writer, now string) ([][2]string, error) {
	return interruptWhere(w, now, "the runner stopped renewing its lease (runner lost or GuildBotics restarted)",
		func(a *Attempt) bool { return a.LeaseExpiresAt == nil || *a.LeaseExpiresAt < now })
}

// InterruptRunning handles every in-progress attempt (of runner only, when
// not nil) as interrupted (why): the service stopped before it finished,
// or the runner did.
func InterruptRunning(w *store.Writer, runner *string, why, now string) ([][2]string, error) {
	return interruptWhere(w, now, why, func(a *Attempt) bool { return runner == nil || runsOn(a, *runner) })
}

func interruptWhere(w *store.Writer, now, why string, which func(*Attempt) bool) ([][2]string, error) {
	running, err := active(&w.Reader)
	if err != nil {
		return nil, err
	}
	var changed [][2]string
	for i := range running {
		old := &running[i]
		if !which(old) {
			continue
		}
		if err := interrupt(w, old, why, now); err != nil {
			return nil, err
		}
		changed = append(changed, [2]string{old.RepoPath, old.SHA})
	}
	return changed, nil
}

func active(r *store.Reader) ([]Attempt, error) {
	keys, err := r.PrefixRaw(store.IxCIActive, nil, nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	var out []Attempt
	for _, k := range keys {
		parts, ok := store.DecodeKey(k.Key, "s")
		if !ok {
			continue
		}
		a, err := GetAttempt(r, parts[0].Str)
		if err != nil {
			return nil, err
		}
		if a != nil {
			out = append(out, *a)
		}
	}
	return out, nil
}

// NextSweepAt is the next lease expiry, or the age at which a queued
// attempt can fail for lack of a runner, nil for none.
func NextSweepAt(r *store.Reader, sweptAt string, absentSecs uint64) (*string, error) {
	running, err := active(r)
	if err != nil {
		return nil, err
	}
	var next *string
	earliest := func(at string) {
		if next == nil || at < *next {
			next = &at
		}
	}
	for i := range running {
		if running[i].LeaseExpiresAt != nil {
			earliest(*running[i].LeaseExpiresAt)
		}
	}
	before := Earlier(sweptAt, absentSecs)
	raws, err := r.PrefixRaw(store.IxCIPending, nil, nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	var queued *string
	for _, raw := range raws {
		a, err := GetAttempt(r, string(raw.Value))
		if err != nil {
			return nil, err
		}
		if a != nil && canFailWithoutRunner(a) && a.CreatedAt >= before && (queued == nil || a.CreatedAt < *queued) {
			queued = &a.CreatedAt
		}
	}
	if queued != nil {
		earliest(Later(*queued, absentSecs))
	}
	return next, nil
}

// RunningByRunner is the in-progress attempts by (folded) runner name.
func RunningByRunner(r *store.Reader) (map[string]int, error) {
	running, err := active(r)
	counts := map[string]int{}
	for _, a := range running {
		if a.Runner != nil {
			counts[fold(*a.Runner)]++
		}
	}
	return counts, err
}

// requeued is the same work as old, queued at its original position
// without carrying runner state.
func requeued(w *store.Writer, old *Attempt, now string) (*Attempt, error) {
	next, err := newJob(w, old.Repo, old.RepoPath, old.SHA, old.CacheScope, &old.Job, old.Network, now)
	if err != nil {
		return nil, err
	}
	next.Seq = old.Seq
	next.AllowReuse = old.AllowReuse
	next.AutoRetry = clonePtr(old.AutoRetry)
	if old.RetryDecision != nil {
		next.RetryDecision = old.RetryDecision.afterInterruption()
	}
	next.Purpose = old.Purpose
	next.CacheKey = old.CacheKey
	return next, nil
}

// YieldChecks stops the running checks of a commit that is not near
// landing, each queued again in its place; queued work keeps its place.
func YieldChecks(w *store.Writer, repo, sha, who, now string) ([]Attempt, error) {
	r := &w.Reader
	run, err := GetRun(r, repo, sha)
	if err != nil || run == nil {
		return nil, err
	}
	p, err := RunClass(r, run)
	if err != nil || p.Class < ClassDeferred {
		return nil, err
	}
	jobs := run.Pipeline.JobList()
	if jobs == nil {
		return nil, nil
	}
	current, err := CurrentAttempts(r, repo, sha, jobs)
	if err != nil {
		return nil, err
	}
	var yielded []Attempt
	for i := range current {
		old := &current[i]
		if old.Purpose != PurposeCheck || old.Status != "in_progress" || old.CancelRequested || old.Superseded {
			continue
		}
		stopped := *old
		stopped.CancelRequested = true
		stopped.Details = ptr(fmt.Sprintf("Yielded: %s is changing this commit; queued again in its place.", who))
		next, err := requeued(w, old, now)
		if err != nil {
			return nil, err
		}
		if err := putAttempt(w, old, &stopped); err != nil {
			return nil, err
		}
		if err := putAttempt(w, nil, next); err != nil {
			return nil, err
		}
		yielded = append(yielded, *next)
	}
	return yielded, nil
}

// interrupt concludes the in-progress attempt old `cancelled` as
// interrupted (why). The first interruption of a job that was not
// cancelled or superseded is queued again as a new attempt in the place old
// had in the queue, ahead of what was queued after it. A second
// interruption may use the automatic retry budget of a protected check.
func interrupt(w *store.Writer, old *Attempt, why, now string) error {
	a := *old
	requeue := !old.CancelRequested && !old.Superseded && !old.AfterInterrupt
	// Its definition is the run's: taking another pipeline stops unfinished
	// attempts of definitions it does not have.
	var next *Attempt
	var err error
	switch {
	case requeue:
		if next, err = requeued(w, old, now); err != nil {
			return err
		}
		next.AfterInterrupt = true
	case old.AfterInterrupt:
		if next, err = prepareAutoRetry(w, old, retryNormal, now); err != nil {
			return err
		}
	}
	var details string
	switch {
	case old.CancelRequested:
		why0 := "Cancelled."
		if old.Details != nil {
			why0 = *old.Details
		}
		details = fmt.Sprintf("%s It ended unfinished: %s.", why0, why)
	case requeue:
		details = fmt.Sprintf("Interrupted: %s; queued again in its place.", why)
	default:
		details = fmt.Sprintf("Interrupted twice: %s; %s.", why, old.recoveryHint(next))
	}
	conclude(&a, "cancelled", &details, now)
	if err := putAttempt(w, old, &a); err != nil {
		return err
	}
	if next != nil {
		return putAttempt(w, nil, next)
	}
	return nil
}

func canFailWithoutRunner(a *Attempt) bool {
	return !a.WaitForRunner && (a.RetryDecision == nil || a.RetryDecision.Selection.Runner == nil)
}

// FailUnavailable concludes `startup_failure` for the queued attempts
// created before before (no runner took them in time) for which reason has
// details, except retries already waiting for a runner.
func FailUnavailable(w *store.Writer, before, now string, reason func(*Attempt) *string) ([][2]string, error) {
	return FailUnavailableAttempts(w, now, func(a *Attempt) (*Unavailable, error) {
		if a.CreatedAt >= before || !canFailWithoutRunner(a) {
			return nil, nil
		}
		details := reason(a)
		if details == nil {
			return nil, nil
		}
		return &Unavailable{Details: *details}, nil
	})
}

// Unavailable is why no runner can take a queued attempt: no runner took it
// in time (Details), or the runners for CI are disabled (Disabled: Details
// is then the locale's runners_disabled message naming Runners, which the
// attempt records).
type Unavailable struct {
	Details  string
	Disabled bool
	Runners  []string
}

// FitsRunner is whether the runner name, with its images, limits and
// machine (nil when unreported), could ever run a.
func FitsRunner(r *store.Reader, a *Attempt, name string, images []ci.Image, limits ci.JobLimits, machine *ci.Machine) (bool, error) {
	if !slices.ContainsFunc(images, func(i ci.Image) bool { return i.Supports(a.Job.Image) }) || !a.AllowsRunner(name) {
		return false, nil
	}
	if machine == nil {
		return true, nil
	}
	allocation, _, err := allocationOf(r, a, limits)
	if err != nil {
		return false, err
	}
	total, _ := capacity(machine, limits, nil, ci.Usage{})
	return allocation.resources().minus(total) == resources{}, nil
}

// FailUnavailableAttempts concludes `startup_failure` for every queued
// attempt reason gives a reason for, with its recovery: an automatic retry
// of a protected check, or the hint to retry.
func FailUnavailableAttempts(w *store.Writer, now string, reason func(*Attempt) (*Unavailable, error)) ([][2]string, error) {
	r := &w.Reader
	raws, err := r.PrefixRaw(store.IxCIPending, nil, nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	var changed [][2]string
	for _, raw := range raws {
		old, err := GetAttempt(r, string(raw.Value))
		if err != nil {
			return nil, err
		}
		// An automatic recovery is already queued and waiting for a claim.
		if old == nil || old.WaitForRunner {
			continue
		}
		why, err := reason(old)
		if err != nil {
			return nil, err
		}
		if why == nil {
			continue
		}
		a := *old
		conclude(&a, "startup_failure", nil, now)
		b := retryAbsent
		if why.Disabled {
			b = retryDisabled
			a.CIDisabledRunners = why.Runners
		}
		next, err := prepareAutoRetry(w, &a, b, now)
		if err != nil {
			return nil, err
		}
		details := why.Details
		if !why.Disabled {
			details = cut(fmt.Sprintf("%s; %s.", why.Details, old.recoveryHint(next)))
		}
		a.Details = &details
		if err := putAttempt(w, old, &a); err != nil {
			return nil, err
		}
		if next != nil {
			if err := putAttempt(w, nil, next); err != nil {
				return nil, err
			}
		}
		changed = append(changed, [2]string{old.RepoPath, old.SHA})
	}
	return changed, nil
}

// Prunable are completed attempts, other than those of the kept
// (repository id, commit) and of the repositories skipped, with artifacts
// that still exist and finished before artifacts, or whose logs still exist
// and finished before logs; at most limit.
func Prunable(r *store.Reader, artifacts, logs string, kept map[[2]string]bool, skipped map[string]bool, limit int) ([]Attempt, error) {
	all, err := store.PrefixAll[Attempt](r, store.CIAttempts, nil)
	if err != nil {
		return nil, err
	}
	var out []Attempt
	for _, a := range all {
		f := a.FinishedAt
		if a.Status == "completed" && f != nil && (a.HasArtifacts() && *f < artifacts || !a.LogsPruned && *f < logs) &&
			!kept[[2]string{a.Repo, a.SHA}] && !skipped[a.Repo] {
			out = append(out, a)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// MarkPruned records the artifacts, the log or both of attempt id as
// deleted.
func MarkPruned(w *store.Writer, id string, artifacts, logs bool) error {
	old, err := GetAttempt(&w.Reader, id)
	if err != nil || old == nil {
		return err
	}
	a := *old
	a.ArtifactsPruned = a.ArtifactsPruned || artifacts
	a.LogsPruned = a.LogsPruned || logs
	return putAttempt(w, old, &a)
}

// Counts are, for diagnostics, the queued and in-progress attempts and the
// waiting runs.
func Counts(r *store.Reader) (queued, inProgress, waiting int, err error) {
	count := func(table store.Table) int {
		if err != nil {
			return 0
		}
		var raws []store.Raw
		raws, err = r.PrefixRaw(table, nil, nil, store.NoLimit)
		return len(raws)
	}
	queued, inProgress, waiting = count(store.IxCIPending), count(store.IxCIActive), count(store.IxCIWaiting)
	return queued, inProgress, waiting, err
}
