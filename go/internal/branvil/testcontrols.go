package branvil

import (
	"context"
	"errors"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/runner/ci"
)

// FixtureCheck drives the single CI job of sha, a commit of branch of repo,
// without a runner, for the server the blackbox tests start: it queues the
// job anew and, with a conclusion, finishes it. No client of the service
// reaches it.
func (a *App) FixtureCheck(ctx context.Context, repo, branch, sha string, conclusion *string) error {
	repository, err := read(a.Store, func(r *store.Reader) (*Repo, error) { return repoByPath(r, repo) })
	if err != nil {
		return err
	}
	dir := a.Layout.RepoDir(repo)
	pipeline, err := ReadPipeline(ctx, a.git, dir, sha)
	if err != nil {
		return err
	}
	if len(pipeline.Jobs) != 1 {
		return errors.New("a fixture commit defines one job")
	}
	tree, err := a.git.runOK(ctx, dir, "rev-parse", sha+"^{tree}")
	if err != nil {
		return err
	}
	tree = strings.TrimSpace(tree)
	reg := Registration{Repo: repository.ID, RepoPath: repo, SHA: sha, Tree: &tree, Branch: branch, Protected: branch == "main", Pipeline: pipeline}
	queueMax, at := int(a.ci.config.QueueMax), now()
	_, err = write(a.Store, func(w *store.Writer) (*struct{}, error) {
		if _, err := Register(w, reg, queueMax, at); err != nil {
			return nil, err
		}
		attempts, err := CurrentAttempts(&w.Reader, repository.ID, sha, pipeline.Jobs)
		if err != nil {
			return nil, err
		}
		for _, attempt := range attempts {
			if attempt.Status == "completed" {
				if _, err := RetrySelected(w, attempt.ID, queueMax, at, "fixture", RunnerSelection{}); err != nil {
					return nil, err
				}
			}
		}
		if conclusion == nil {
			return nil, nil
		}
		queued, err := ScheduledJobs(&w.Reader, false)
		if err != nil {
			return nil, err
		}
		for _, job := range queued {
			if job.Attempt.RepoPath == repo && job.Attempt.SHA == sha {
				claimed, err := claimSelected(w, "fixture", 300, at, job.Attempt, job.Reuse, nil)
				if err != nil {
					return nil, err
				}
				digest := "sha256:" + strings.Repeat("2", 64)
				_, err = Finish(w, claimed.Attempt.ID, claimed.Lease, *conclusion, nil, ci.ResultInfo{ImageDigest: &digest}, at)
				return nil, err
			}
		}
		return nil, errors.New("the fixture head has no queued check")
	})
	return err
}

// FixtureMerge approves pull number of repo at head as the owner and
// merges it onto base, as the owner does on the pull request's screen.
func (a *App) FixtureMerge(ctx context.Context, repo string, number uint64, head, base string) error {
	member, err := read(a.Store, func(r *store.Reader) (*Member, error) { return owner(r) })
	if err != nil {
		return err
	}
	c := &caller{member: member}
	if _, err := a.reviewPull(ctx, c, repo, number, NewReview{Verdict: "approve", Commit: head}); err != nil {
		return err
	}
	repository, _, err := a.visiblePull(c, repo, number)
	if err != nil {
		return err
	}
	_, err = a.mergePull(ctx, repository.ID, number, mergeRequest{mergeInput: mergeInput{Head: head, Base: base}}, false)
	return err
}

// FixtureToken seeds credentials for protected branch setup and runner tests.
// Only in-process test fixtures and the test server's stdin reach it.
func (a *App) FixtureToken(name, scope, id, secret string) error {
	return a.Store.Write(func(w *store.Writer) error {
		m, err := memberByName(&w.Reader, name)
		if err != nil {
			return err
		}
		prefix := gitWriteScope
		if scope == "runner" {
			prefix = runnerScope
		}
		t := &Token{ID: "tok_" + prefix + id, Member: fold(m.Name), Label: "fixture", Hash: loopbackauth.Digest(secret), CreatedAt: now()}
		return putIndexed(w, store.Tokens, idKey(t.ID), nil, t, tokenIndex(t))
	})
}
