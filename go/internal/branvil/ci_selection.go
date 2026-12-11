package branvil

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// Pull request head job selection. Git owns pathspec matching; the queue
// receives a snapshot, so admission never needs Git or mutable pull request
// state.

// openPullsOfRepo are the open pull requests of repo.
func openPullsOfRepo(r *store.Reader, repo *Repo) ([]Pull, error) {
	raws, err := r.PrefixRaw(store.IxOpenPulls, idKey(repo.ID), nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	out := make([]Pull, 0, len(raws))
	for _, raw := range raws {
		number, err := strconv.ParseUint(string(raw.Value), 10, 64)
		if err != nil {
			return nil, errInternal(err)
		}
		p, err := loadPull(r, repo, number)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, nil
}

// SelectJobs is which jobs of pipeline the pull request heads at sha run;
// nil runs every job: allJobs, a pipeline without jobs, a commit a
// protected branch wants, or a repair pull request's head.
func (a *App) SelectJobs(ctx context.Context, repo *Repo, sha string, pipeline *PipelineState, allJobs bool) (*JobSelection, error) {
	jobs := pipeline.JobList()
	if allJobs || jobs == nil {
		return nil, nil
	}
	type snapshot struct {
		pulls    []Pull
		previous *Run
	}
	s, err := read(a.Store, func(r *store.Reader) (snapshot, error) {
		pulls, err := openPullsOfRepo(r, repo)
		if err != nil {
			return snapshot{}, err
		}
		previous, err := GetRun(r, repo.ID, sha)
		return snapshot{pulls, previous}, err
	})
	if err != nil {
		return nil, err
	}
	// A protected registration permanently widens this run to all jobs.
	if s.previous != nil && s.previous.CacheScope == "protected" {
		return nil, nil
	}
	tips, err := a.tips(ctx, repo)
	if err != nil {
		return nil, err
	}
	candidates := slices.DeleteFunc(s.pulls, func(p Pull) bool { return tips[p.Head] != sha })
	repair, err := read(a.Store, func(r *store.Reader) (bool, error) {
		for i := range candidates {
			if repair, err := repairIsPull(r, &candidates[i]); err != nil || repair {
				return repair, err
			}
		}
		return false, nil
	})
	if err != nil || repair {
		return nil, err
	}
	bases := []SelectionBase{}
	for _, p := range candidates {
		bases = append(bases, SelectionBase{Pull: p.Number, Base: p.Base, BaseSHA: tips[p.Base]})
	}
	slices.SortStableFunc(bases, func(x, y SelectionBase) int { return compareUint(x.Pull, y.Pull) })
	postMerge, err := a.postMergeJobs(ctx, repo, sha, bases)
	if err != nil {
		return nil, err
	}
	if run := s.previous; run != nil && sameJSON(run.Pipeline, pipeline) && run.Selection != nil &&
		slices.Equal(run.Selection.PostMergeJobs, postMerge) &&
		slices.EqualFunc(run.Selection.Bases, bases, func(x, y SelectionBase) bool {
			return x.Pull == y.Pull && x.Base == y.Base && x.BaseSHA == y.BaseSHA
		}) {
		return run.Selection, nil
	}
	return a.selectBases(ctx, repo, sha, jobs, bases, postMerge)
}

// postMergeJobs are the jobs sha runs only after merge. Each base decides
// for the jobs its pipeline has, so a head cannot exempt itself from them,
// and the head decides for the jobs it adds, or for all of them while no
// base is known. A job runs only after merge when every base says so; an
// invalid base says so of none.
func (a *App) postMergeJobs(ctx context.Context, repo *Repo, sha string, bases []SelectionBase) ([]string, error) {
	dir := a.Layout.RepoDir(repo.Path)
	own, err := ReadPostMerge(ctx, a.git, dir, sha)
	if err != nil || own == nil {
		return []string{}, err
	}
	var decided []map[string]bool
	for _, b := range bases {
		if b.BaseSHA == "" {
			continue
		}
		jobs, err := ReadPostMerge(ctx, a.git, dir, b.BaseSHA)
		if err != nil {
			return nil, err
		}
		decided = append(decided, jobs)
	}
	out := []string{}
	for _, name := range slices.Sorted(maps.Keys(own)) {
		postMerge := own[name]
		if len(decided) > 0 {
			postMerge = !slices.ContainsFunc(decided, func(base map[string]bool) bool {
				if base == nil {
					return true
				}
				says, ok := base[name]
				if !ok {
					says = own[name]
				}
				return !says
			})
		}
		if postMerge {
			out = append(out, name)
		}
	}
	return out, nil
}

func (a *App) selectBases(ctx context.Context, repo *Repo, sha string, jobs []ci.JobDef, bases []SelectionBase, postMergeJobs []string) (*JobSelection, error) {
	dir := a.Layout.RepoDir(repo.Path)
	all := len(bases) == 0
	for i := range bases {
		b := &bases[i]
		if b.BaseSHA == "" {
			all = true
			continue
		}
		out, err := a.git.run(ctx, dir, "merge-base", b.BaseSHA, sha)
		if err != nil {
			return nil, err
		}
		switch out.Status {
		case 0:
			b.MergeBase = ptr(strings.TrimSpace(out.text()))
		case 1:
			all = true
			continue
		default:
			return nil, errInternal(fmt.Sprintf("selecting CI merge-base: %s", strings.TrimSpace(out.Stderr)))
		}
		changed, err := a.pathsChanged(ctx, dir, *b.MergeBase, sha, []string{PipelinePath})
		if err != nil {
			return nil, err
		}
		all = all || changed
	}
	skipped := []string{}
	for _, job := range jobs {
		if all || len(job.Paths) == 0 {
			continue
		}
		changed := false
		for _, b := range bases {
			var err error
			if changed, err = a.pathsChanged(ctx, dir, *b.MergeBase, sha, job.Paths); err != nil {
				return nil, err
			}
			if changed {
				break
			}
		}
		if !changed {
			skipped = append(skipped, job.Name)
		}
	}
	for _, job := range jobs {
		if slices.Contains(postMergeJobs, job.Name) && !slices.Contains(skipped, job.Name) {
			skipped = append(skipped, job.Name)
		}
	}
	return &JobSelection{PostMergeJobs: postMergeJobs, Bases: bases, SkippedJobs: skipped}, nil
}

// JobInputs is the input digest of every job of pipeline with paths at
// sha: the SHA-256 (hex) of the raw diff from the empty tree to sha limited
// to the job's paths, i.e. the (mode, blob, path) of every matching file.
// The digests of the commit's run are kept while its pipeline is the same.
func (a *App) JobInputs(ctx context.Context, repo *Repo, sha string, pipeline *PipelineState) (map[string]string, error) {
	out := map[string]string{}
	jobs := pipeline.JobList()
	if jobs == nil {
		return out, nil
	}
	previous, err := read(a.Store, func(r *store.Reader) (*Run, error) { return GetRun(r, repo.ID, sha) })
	if err != nil {
		return nil, err
	}
	var known map[string]string
	if previous != nil && sameJSON(previous.Pipeline, pipeline) {
		known = previous.Inputs
	}
	dir := a.Layout.RepoDir(repo.Path)
	emptyTree := ""
	for _, job := range jobs {
		if len(job.Paths) == 0 {
			continue
		}
		if digest, ok := known[job.Name]; ok {
			out[job.Name] = digest
			continue
		}
		if emptyTree == "" {
			if emptyTree, err = a.git.runOK(ctx, dir, "hash-object", "-t", "tree", "/dev/null"); err != nil {
				return nil, err
			}
		}
		args := append([]string{"diff-tree", "-r", "-z", "--no-renames", "--raw", emptyTree, sha, "--"}, pathspecs(job.Paths)...)
		diff, err := a.git.run(ctx, dir, args...)
		if err != nil {
			return nil, err
		}
		if !diff.ok() || diff.Truncated {
			return nil, errInternal(fmt.Sprintf("computing CI inputs of %s: %s", job.Name, strings.TrimSpace(diff.Stderr)))
		}
		sum := sha256.Sum256(diff.Stdout)
		out[job.Name] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

func (a *App) pathsChanged(ctx context.Context, dir, base, head string, paths []string) (bool, error) {
	args := append([]string{"diff-tree", "-r", "--quiet", "--no-renames", base, head, "--"}, pathspecs(paths)...)
	out, err := a.git.run(ctx, dir, args...)
	if err != nil {
		return false, err
	}
	switch out.Status {
	case 0:
		return false, nil
	case 1:
		return true, nil
	}
	return false, errInternal(fmt.Sprintf("selecting CI paths: %s", strings.TrimSpace(out.Stderr)))
}

// pathspecs are the Git pathspecs of a job's paths, shared by selection and
// inputs.
func pathspecs(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = ":(glob)" + p
	}
	return out
}
