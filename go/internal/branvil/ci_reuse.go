package branvil

import (
	"cmp"
	"slices"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

func reuseBasis(a *Attempt) ci.Basis {
	if a.CacheScope == "protected" || len(a.Job.Paths) == 0 || a.Inputs == nil || a.Job.VerifiedSHA {
		return ci.BasisTree
	}
	return ci.BasisPaths
}

func sameRunTree(r *store.Reader, a, source *Attempt) (bool, error) {
	run, err := GetRun(r, a.Repo, a.SHA)
	if err != nil || run == nil || run.Tree == nil {
		return false, err
	}
	other, err := GetRun(r, source.Repo, source.SHA)
	return err == nil && other != nil && other.Tree != nil && *run.Tree == *other.Tree, err
}

func reusedBasis(r *store.Reader, a, source *Attempt) (*ci.Basis, error) {
	if a.ReusedFrom == nil {
		return nil, nil
	}
	same, err := sameRunTree(r, a, source)
	if same {
		return ptr(ci.BasisTree), err
	}
	return ptr(ci.BasisPaths), err
}

// onlyReports is whether the artifacts are test reports alone, which like the
// conclusion depend on nothing but the job's inputs.
func onlyReports(artifacts []ci.ArtifactDef) bool {
	return !slices.ContainsFunc(artifacts, func(d ci.ArtifactDef) bool { return d.JUnit == nil || len(d.Paths) != 1 })
}

func reusable(a, source *Attempt) bool {
	return a.Purpose == PurposeCheck && a.AllowReuse && a.ID != source.ID &&
		a.Repo == source.Repo && sameJob(&a.Job, &source.Job) &&
		(a.SHA == source.SHA || onlyReports(a.Job.Artifacts)) && a.Network == source.Network &&
		source.Status == "completed" && source.concluded("success") && source.ReusedFrom == nil &&
		source.ImageDigest != nil && (a.Job.Cache == nil || source.CacheKey != nil) &&
		(!a.Job.VerifiedSHA || sameJSON(a.VerifiedSHA, source.VerifiedSHA))
}

type reuseSourceKey struct {
	table  store.Table
	prefix string
}

func reuseSources(r *store.Reader, a *Attempt, table store.Table, prefix []byte) ([]Attempt, error) {
	entries, err := r.PrefixRaw(table, prefix, nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	var candidates []Attempt
	if table == store.IxCIInputs {
		for _, entry := range entries {
			source, err := GetAttempt(r, string(entry.Value))
			if err != nil {
				return nil, err
			}
			if source == nil {
				return nil, errInternal("inputs index attempt is missing")
			}
			candidates = append(candidates, *source)
		}
	} else {
		for _, entry := range entries {
			source, err := getRecord[Run](r, store.CIRuns, entry.Value)
			if err != nil {
				return nil, err
			}
			if source == nil {
				return nil, errInternal("tree index run is missing")
			}
			attempts, err := AttemptsOf(r, a.Repo, source.SHA)
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, attempts...)
		}
	}
	return candidates, nil
}

func (s *snapshot) reuseOf(r *store.Reader, a *Attempt, cache map[reuseSourceKey][]Attempt) (*ci.Reuse, error) {
	basis := reuseBasis(a)
	table := store.IxCIInputs
	var prefix []byte
	if basis == ci.BasisPaths {
		prefix = store.Key{}.S(a.Repo).S(a.Job.Name).S(*a.Inputs)
	} else {
		run := s.runs[[2]string{a.Repo, a.SHA}]
		if run == nil || run.Tree == nil {
			return nil, nil
		}
		table, prefix = store.IxCITree, store.Key{}.S(a.Repo).S(*run.Tree)
	}
	key := reuseSourceKey{table, string(prefix)}
	candidates, ok := cache[key]
	if !ok {
		var err error
		candidates, err = reuseSources(r, a, table, prefix)
		if err != nil {
			return nil, err
		}
		cache[key] = candidates
	}
	var best *Attempt
	for i := range candidates {
		source := &candidates[i]
		if !reusable(a, source) || source.LogsPruned || source.ArtifactsPruned {
			continue
		}
		if best == nil || cmp.Or(cmp.Compare(deref(source.FinishedAt), deref(best.FinishedAt)), cmp.Compare(source.Seq, best.Seq)) > 0 {
			best = source
		}
	}
	if best == nil {
		return nil, nil
	}
	return &ci.Reuse{AttemptID: best.ID, SHA: best.SHA, ImageDigest: *best.ImageDigest, Basis: basis}, nil
}

func finishReuse(w *store.Writer, a, source *Attempt, conclusion string, info *ci.ResultInfo, at string) (*Attempt, error) {
	invalid := errInvalid("The reuse source must be a successful execution of the same tree (or contents of paths), job, network, and image.")
	if conclusion != "success" || info.CacheKey != nil || !reusable(a, source) || !sameJSON(info.ImageDigest, source.ImageDigest) {
		return nil, invalid
	}
	r := &w.Reader
	run, err := GetRun(r, a.Repo, a.SHA)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, invalid
	}
	repair, err := repairIsRun(r, run)
	if err != nil {
		return nil, err
	}
	same, err := sameRunTree(r, a, source)
	if err != nil {
		return nil, err
	}
	basis := reuseBasis(a)
	if (repair || basis == ci.BasisTree) && !same || !repair && basis == ci.BasisPaths && !sameJSON(a.Inputs, source.Inputs) {
		return nil, invalid
	}
	if run.CacheScope == "protected" && basis == ci.BasisPaths && !same && !a.CancelRequested {
		next, err := newAttempt(w, run, &a.Job, a.Network, at)
		if err == nil {
			next.Seq = a.Seq
		}
		return next, err
	}
	return nil, nil
}
