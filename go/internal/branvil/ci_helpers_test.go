package branvil

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The fixtures of the CI queue and priority tests, as Rust's queue tests
// and priority_tests have them.

const (
	ciT0 = "2026-10-14T10:00:00.000Z"
	ciT1 = "2026-10-14T10:00:30.000Z"
	ciT2 = "2026-10-14T10:02:00.000Z"
	ciT3 = "2026-10-14T10:05:00.000Z"
	// ciDigest is the configuration digest every fixture image has.
	ciDigest   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	ciCacheKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// ciJob is a job running `true` on alpine for at most a minute.
func ciJob(name string) ci.JobDef {
	return ci.JobDef{Name: name, Image: "alpine", Commands: []string{"true"}, Paths: []string{},
		TimeoutSecs: ptr(uint64(60)), Artifacts: []ci.ArtifactDef{}}
}

func ciJobs(names ...string) PipelineState {
	jobs := []ci.JobDef{}
	for _, name := range names {
		jobs = append(jobs, ciJob(name))
	}
	return PipelineState{State: PipelineJobs, Jobs: jobs}
}

// reg is branch's registration of sha in repo_1 (acme/demo) with jobs; only
// main is protected.
func reg(sha, branch string, jobs ...string) Registration {
	return Registration{Repo: "repo_1", RepoPath: "acme/demo", SHA: sha, Tree: ptr("tree-" + sha),
		Branch: branch, Protected: branch == "main", Pipeline: ciJobs(jobs...), Inputs: map[string]string{}}
}

// ciStore runs f in a write transaction of a new store.
func ciStore(t *testing.T, f func(w *store.Writer) error) *store.Store {
	t.Helper()
	s := openStore(t)
	if err := s.Write(f); err != nil {
		t.Fatal(err)
	}
	return s
}

// must fails the test on err.
func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// putCIRepo stores repo_1 (acme/demo, default branch main) requiring
// approvals, with protected branches besides main.
func putCIRepo(t *testing.T, w *store.Writer, approvals uint64, protected ...string) {
	t.Helper()
	repo := Repo{ID: "repo_1", Path: "acme/demo", Workspace: "acme", DefaultBranch: "main",
		ProtectedBranches: append([]string{}, protected...), RequiredApprovals: approvals, ReviewRounds: 3,
		Labels: []string{}, Revision: 1, CreatedAt: ciT0}
	if err := w.Put(store.Repos, idKey(repo.ID), &repo); err != nil {
		t.Fatal(err)
	}
}

// claim hands the highest-priority queued attempt to runner under a new
// lease (Rust's test-only queue::claim).
func claim(w *store.Writer, runner string, leaseSecs uint64, now string) (*Claimed, error) {
	scheduled, err := ScheduledJobs(&w.Reader, true)
	if err != nil || len(scheduled) == 0 {
		return nil, err
	}
	return claimSelected(w, runner, leaseSecs, now, scheduled[0].Attempt, scheduled[0].Reuse, nil)
}

// take claims for "runner" at T0, failing when nothing is queued.
func take(t *testing.T, w *store.Writer) *Claimed {
	t.Helper()
	c, err := claim(w, "runner", 60, ciT0)
	if err != nil || c == nil {
		t.Fatalf("claim: %v %v", c, err)
	}
	return c
}

// finish concludes a claim with conclusion and no details.
func finish(w *store.Writer, c *Claimed, conclusion string, info ci.ResultInfo, now string) (*Attempt, error) {
	return Finish(w, c.Attempt.ID, c.Lease, conclusion, nil, info, now)
}

// retry is a manual retry by "fixture" without a runner selection.
func retry(w *store.Writer, id string, queueMax int, now string) (*Attempt, error) {
	return RetrySelected(w, id, queueMax, now, "fixture", RunnerSelection{})
}

// failQueued concludes `startup_failure` for queued attempts created before
// before (no runner took them in time).
func failQueued(w *store.Writer, before, details, now string) ([][2]string, error) {
	return FailUnavailable(w, before, now, func(*Attempt) []CINotice {
		return []CINotice{{"runner_diagnostic", map[string]string{"detail": details}}}
	})
}

// pendingCount is the queued attempts, up to limit.
func pendingCount(r *store.Reader, limit int) (int, error) {
	raws, err := r.PrefixRaw(store.IxCIPending, nil, nil, limit)
	return len(raws), err
}

// latestAttempts are the current attempts of every job the commit's
// attempts ran.
func latestAttempts(r *store.Reader, repo, sha string) ([]Attempt, error) {
	all, err := AttemptsOf(r, repo, sha)
	if err != nil {
		return nil, err
	}
	jobs := make([]ci.JobDef, len(all))
	for i := range all {
		jobs[i] = all[i].Job
	}
	return CurrentAttempts(r, repo, sha, jobs)
}

// ciLimits are the default executor's job limits.
func ciLimits() ci.JobLimits {
	config := ci.DefaultExecutorConfig()
	return config.Limits()
}

// heldImage is the amd64 alpine image every fixture runner holds.
func heldImage() ci.Image {
	return ci.Image{Reference: "alpine", Architecture: "amd64", Digest: "sha256:" + strings.Repeat("2", 64)}
}

// claimRunner is a runner of an 8-CPU machine with 20000 MiB, 18000 free,
// whose VMs have vmMiB, holding heldImage.
func claimRunner(name string, vmMiB uint64) ClaimRunner {
	limits := ciLimits()
	limits.MaxMemoryMiB = vmMiB
	return ClaimRunner{Name: name, Images: []ci.Image{heldImage()}, Limits: limits,
		Machine:     &ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 20_000, AvailableMemoryMiB: 18_000},
		HasFreeSlot: true, RAMFresh: true}
}

// claimImages claims for a runner with a free slot, these images, limits
// and machine, without RAM and without peers.
func claimImages(w *store.Writer, name string, leaseSecs uint64, now string, images []ci.Image, limits ci.JobLimits, machine *ci.Machine) (*Claimed, *ResourceWait, error) {
	return ClaimImages(w, ClaimRunner{Name: name, Images: images, Limits: limits, Machine: machine, HasFreeSlot: true},
		leaseSecs, now, func() ([]ClaimRunner, error) { return nil, nil })
}

// requireTest stores repo_1 without required approvals or protected
// branches besides main.
func requireTest(t *testing.T, w *store.Writer) { putCIRepo(t, w, 0) }

// sameTree is main's registration of sha with job test, every commit having
// the tree same-tree.
func sameTree(sha string) Registration {
	r := reg(sha, "main", "test")
	r.Tree = ptr("same-tree")
	return r
}

// execute registers sameTree(sha) and runs its job to success at now.
func execute(t *testing.T, s *store.Store, sha, now string) *Attempt {
	t.Helper()
	return must[*Attempt](t)(write(s, func(w *store.Writer) (*Attempt, error) {
		if _, err := Register(w, sameTree(sha), 10, now); err != nil {
			return nil, err
		}
		c, err := claim(w, "r", 60, now)
		if err != nil {
			return nil, err
		}
		return finish(w, c, "success", ci.ResultInfo{ImageDigest: ptr(ciDigest)}, now)
	}))
}

// ramRegistration is reg with the jobs rust-test and rust-test-branvil
// keeping target in RAM (4608 MiB, 2048 MiB of tmpfs) and caching it.
func ramRegistration(sha, branch string, names ...string) Registration {
	r := reg(sha, branch, names...)
	for i := range r.Pipeline.Jobs {
		job := &r.Pipeline.Jobs[i]
		if job.Name == "rust-test" || job.Name == "rust-test-branvil" {
			job.TmpfsMiB = ptr(uint32(2048))
			job.RAMWorkspace = &ci.RAMWorkspace{Paths: []string{"target"}, MaxMiB: 4608}
			job.Cache = &ci.CacheDef{Paths: []string{"target"}, KeyFiles: []string{}}
		}
	}
	return r
}

// publishedCacheGroups are the cache fingerprints of registration's jobs.
func publishedCacheGroups(registration *Registration, repoPath string) []string {
	var groups []string
	for i := range registration.Pipeline.Jobs {
		job := &registration.Pipeline.Jobs[i]
		if job.Cache != nil {
			groups = append(groups, ci.CacheOwnerForJob(repoPath, job, job.Cache).Fingerprint())
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups)
}

// errCode is the code of an *AppError, "" for any other error or none.
func errCode(err error) string {
	var e *AppError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// noIndexProblems fails when the stored indexes differ from the records.
func noIndexProblems(t *testing.T, s *store.Store) {
	t.Helper()
	if problems := must[[]string](t)(read(s, indexProblems)); len(problems) > 0 {
		t.Errorf("index problems: %v", problems)
	}
}
