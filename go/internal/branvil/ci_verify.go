package branvil

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

type verifiedCommit struct {
	SHA string `json:"sha"`
	At  string `json:"at"`
}

type failedJob struct {
	Name      string  `json:"name"`
	AttemptID *string `json:"attempt_id"`
	Details   *string `json:"details"`
}

type verification struct {
	SHA          string          `json:"sha"`
	Base         *string         `json:"base"`
	State        string          `json:"state"`
	StartedAt    string          `json:"started_at"`
	FinishedAt   *string         `json:"finished_at"`
	FailedJobs   []failedJob     `json:"failed_jobs"`
	FailingSince *string         `json:"failing_since"`
	LastVerified *verifiedCommit `json:"last_verified"`
}

func verificationKey(repo, branch string) []byte {
	key := store.Key{}.S(repo)
	if branch != "" {
		key = key.S(branch)
	}
	return key
}

func verificationOf(r *store.Reader, repo, branch string) (*verification, error) {
	return getRecord[verification](r, store.CIVerifications, verificationKey(repo, branch))
}

func verifyRunning(r *store.Reader, repo, sha string) (bool, error) {
	v, err := verificationOf(r, repo, "")
	return v != nil && v.State == "running" && v.SHA == sha, err
}

func verifiedSHA(r *store.Reader, repo string) (*string, error) {
	v, err := verificationOf(r, repo, "")
	if v == nil {
		return nil, err
	}
	return &v.SHA, err
}

func latestVerifiedSHA(r *store.Reader, repo string) (*string, error) {
	v, err := verificationOf(r, repo, "")
	if v == nil || v.LastVerified == nil {
		return nil, err
	}
	return &v.LastVerified.SHA, err
}

func reopenVerification(w *store.Writer, old *Attempt) (bool, error) {
	v, err := verificationOf(&w.Reader, old.Repo, "")
	if err != nil || v == nil || v.State != "failed" || v.SHA != old.SHA || old.concluded("success") {
		return false, err
	}
	repo, err := getRecord[Repo](&w.Reader, store.Repos, idKey(old.Repo))
	if err != nil || repo == nil {
		return false, err
	}
	sha, err := refTip(&w.Reader, repo.ID, repo.DefaultBranch)
	if err != nil || sha != old.SHA {
		return false, err
	}
	v.State, v.FinishedAt, v.FailedJobs = "running", nil, []failedJob{}
	return true, w.Put(store.CIVerifications, verificationKey(repo.ID, ""), v)
}

func (a *App) runVerification(ctx context.Context, sub *Subscription) {
	defer sub.Cancel()
	for {
		notice, ok := sub.Next(ctx)
		if !ok {
			return
		}
		if !notice.Reset && notice.Change.Kind != "check" {
			continue
		}
		repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) {
			return store.PrefixAll[Repo](r, store.Repos, nil)
		})
		if err != nil {
			slog.Warn("CI verification repositories", "error", err)
			continue
		}
		for _, repo := range repos {
			if !notice.Reset && repo.Path != notice.Change.Path {
				continue
			}
			err := a.Locked(ctx, repo.ID, func(ctx context.Context) error {
				current, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByID(r, repo.ID) })
				if err != nil {
					return err
				}
				if _, err := a.advanceVerification(ctx, current, false); err != nil {
					return err
				}
				return a.advanceNarrowings(ctx, current)
			})
			if err != nil && ctx.Err() == nil {
				slog.Warn("CI verification", "repository", repo.Path, "error", err)
			}
			a.Events.Publish("verification", repo.Path, "")
		}
	}
}

// advanceVerification runs under the repository lock. The record pins the
// current batch before any jobs register, including across restarts.
func (a *App) advanceVerification(ctx context.Context, repo *Repo, recover bool) (int, error) {
	if repo.Archived {
		return 0, nil
	}
	v, err := read(a.Store, func(r *store.Reader) (*verification, error) { return verificationOf(r, repo.ID, "") })
	if err != nil {
		return 0, err
	}
	dir := a.Layout.RepoDir(repo.Path)
	tips, err := a.git.branchTips(ctx, dir)
	if err != nil {
		return 0, err
	}
	tip := tips[repo.DefaultBranch]
	count := 0
	register := func(sha string) error {
		reg, err := a.registration(ctx, repo, repo.DefaultBranch, sha)
		if err != nil {
			return err
		}
		changed, err := a.register(ctx, repo, sha, reg)
		if changed {
			count++
			a.publishChecks([][2]string{{repo.Path, sha}})
		}
		return err
	}
	if v != nil && v.State == "running" {
		if recover {
			if err := register(v.SHA); err != nil {
				return count, err
			}
		}
		if err := a.finishVerification(ctx, repo, v); err != nil || v.State == "running" {
			return count, err
		}
	}
	if v != nil && tip != v.SHA {
		left, err := write(a.Store, func(w *store.Writer) (bool, error) {
			return BranchLeft(w, repo.ID, v.SHA, repo.DefaultBranch, tip, now())
		})
		if err != nil {
			return count, err
		}
		if left {
			a.publishChecks([][2]string{{repo.Path, v.SHA}})
		}
	}
	if tip == "" || v != nil && tip == v.SHA {
		return count, nil
	}
	next := verification{SHA: tip, State: "running", StartedAt: now(), FailedJobs: []failedJob{}}
	if v != nil {
		next.FailingSince, next.LastVerified = v.FailingSince, v.LastVerified
		if next.LastVerified != nil {
			next.Base = &next.LastVerified.SHA
		}
	}
	if err := a.Store.Write(func(w *store.Writer) error {
		return w.Put(store.CIVerifications, verificationKey(repo.ID, ""), &next)
	}); err != nil {
		return count, err
	}
	a.Events.Publish("verification", repo.Path, "")
	registered := count
	err = register(tip)
	if err == nil && registered == count {
		a.publishChecks([][2]string{{repo.Path, tip}})
	}
	return count, err
}

type releaseNote struct {
	Job       string `json:"job"`
	AttemptID string `json:"attempt_id"`
	Message   string `json:"message"`
}

func (a *App) finishVerification(ctx context.Context, repo *Repo, v *verification) error {
	var notes []releaseNote
	checks, err := read(a.Store, func(r *store.Reader) (*CIChecks, error) {
		run, err := GetRun(r, repo.ID, v.SHA)
		if err != nil || run == nil {
			return nil, err
		}
		latest, err := CurrentAttempts(r, repo.ID, v.SHA, run.Pipeline.JobList())
		if err != nil {
			return nil, err
		}
		sources := make(map[string]Source, len(latest))
		for _, attempt := range latest {
			source, err := sourceOf(r, &attempt)
			if err != nil {
				return nil, err
			}
			sources[attempt.ID] = source
			for _, message := range source.Attempt.ReleasePoints {
				notes = append(notes, releaseNote{Job: attempt.Job.Name, AttemptID: attempt.ID, Message: message})
			}
		}
		return ptr(a.runChecks(run, latest, sources)), nil
	})
	if err != nil || checks == nil || slices.ContainsFunc(checks.Checks, func(c CICheck) bool { return c.Status != "completed" }) {
		return err
	}
	at := now()
	v.FinishedAt = &at
	for _, check := range checks.Checks {
		if !check.Succeeded() {
			v.FailedJobs = append(v.FailedJobs, failedJob{check.Name, check.AttemptID, check.Details})
		}
	}
	if len(v.FailedJobs) == 0 {
		// Persist release points before installing the verified ref.
		if err := a.Store.Write(func(w *store.Writer) error {
			key := RunKey(repo.ID, v.SHA)
			if len(notes) > 0 {
				return w.Put(store.CIReleasePoints, key, notes)
			}
			_, err := w.Del(store.CIReleasePoints, key)
			return err
		}); err != nil {
			return err
		}
		dir := a.Layout.RepoDir(repo.Path)
		refs, err := a.git.allRefs(ctx, dir)
		if err != nil {
			return err
		}
		ref := "refs/branvil/verified/" + v.SHA
		if refs[ref] != v.SHA {
			if _, err := a.git.runOK(ctx, dir, "update-ref", "-m", "verify default branch", ref, v.SHA, zeroSHA); err != nil {
				return err
			}
		}
		v.State, v.LastVerified, v.FailingSince = "passed", &verifiedCommit{v.SHA, at}, nil
	} else {
		v.State = "failed"
		if v.FailingSince == nil {
			v.FailingSince = &v.SHA
		}
	}
	var ready []startable
	closed, err := write(a.Store, func(w *store.Writer) ([]ItemID, error) {
		if err := w.Put(store.CIVerifications, verificationKey(repo.ID, ""), v); err != nil {
			return nil, err
		}
		if v.State == "failed" {
			if err := recordRepair(w, repo.ID, "", v); err != nil {
				return nil, err
			}
			return nil, startNarrowings(w, repo.ID, v, at)
		}
		if err := abandonNarrowings(w, repo.ID, at); err != nil {
			return nil, err
		}
		closed, err := closeRepairs(w, repo, "", v.SHA)
		if err == nil {
			ready, err = startableAfter(&w.Reader, a.BaseURL, closed...)
		}
		return closed, err
	})
	if err != nil {
		return err
	}
	a.notifyStartable(ready)
	a.publishRepairChanges(repo, closed...)
	a.Events.Publish("verification", repo.Path, "")
	return nil
}

type verificationHistory struct {
	tip     string
	refs    map[string]string
	current *verification
}

func (a *App) verificationHistory(ctx context.Context, repo *Repo) (verificationHistory, error) {
	refs, err := a.git.allRefs(ctx, a.Layout.RepoDir(repo.Path))
	if err != nil {
		return verificationHistory{}, err
	}
	v, err := read(a.Store, func(r *store.Reader) (*verification, error) { return verificationOf(r, repo.ID, "") })
	return verificationHistory{refs["refs/heads/"+repo.DefaultBranch], refs, v}, err
}

// newer returns the first-parent successors in nearest-first order.
func (h *verificationHistory) newer(ctx context.Context, a *App, repo *Repo, sha string) ([]string, bool, error) {
	if h.tip == "" {
		return nil, false, nil
	}
	if h.tip == sha {
		return nil, true, nil
	}
	text, err := a.git.runOK(ctx, a.Layout.RepoDir(repo.Path), "rev-list", "--first-parent", "--exclude-first-parent-only", "--parents", sha+".."+h.tip, "--")
	if err != nil {
		return nil, false, err
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	last := strings.Fields(lines[len(lines)-1])
	if len(last) < 2 || last[1] != sha {
		return nil, false, nil
	}
	slices.Reverse(lines)
	for i, line := range lines {
		lines[i], _, _ = strings.Cut(line, " ")
	}
	return lines, true, nil
}

func (h *verificationHistory) mark(r *store.Reader, repo *Repo, sha string) (string, error) {
	if h.refs["refs/branvil/verified/"+sha] == sha {
		return "verified", nil
	}
	if v := h.current; v != nil {
		switch {
		case v.SHA == sha && v.State == "running":
			return "verifying", nil
		case v.SHA == sha && v.State == "failed", deref(v.FailingSince) == sha:
			return "failed", nil
		}
	}
	run, err := GetRun(r, repo.ID, sha)
	if run != nil && slices.Contains(run.ProtectedBranches, repo.DefaultBranch) {
		return "failed", err
	}
	return "", err
}

type verificationCommitInfo struct {
	SHA          string  `json:"sha"`
	Title        string  `json:"title"`
	Author       string  `json:"author"`
	AuthorMember *string `json:"author_member"`
	AuthoredAt   string  `json:"authored_at"`
}

func parseVerificationCommit(line string, authors commitAuthors) (verificationCommitInfo, error) {
	fields := strings.SplitN(line, "\x00", 5)
	if len(fields) != 5 {
		return verificationCommitInfo{}, errInternal("Invalid Git log record")
	}
	at, err := parseTime(fields[4])
	if err != nil {
		return verificationCommitInfo{}, err
	}
	return verificationCommitInfo{fields[0], fields[1], fields[2], authors.member(fields[3]), at}, nil
}
