package branvil

import (
	"strings"
	"testing"
	"testing/synctest"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The CI API's own tests (Rust ci/api.rs tests).

// A retry waits for the repository lock that ref cleanup holds, so it
// follows the cleanup: the attempt it queues is the deferred retry of a
// commit no branch wants, and it can still be claimed.
func TestRetryWaitsForRefCleanupAndKeepsTheNewAttemptClaimable(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"gate/3", "feature"} {
		t.Run(branch, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				a := NewApp(&Config{ConfigFile: defaultConfigFile(), DataDir: dir}, "http://127.0.0.1:7878", openStore(t), &MemoryVault{}, "git")
				repo := &Repo{ID: "repo_1", Path: "acme/demo", Workspace: "ws_1", DefaultBranch: "main",
					ProtectedBranches: []string{}, ReviewRounds: 3, Labels: []string{}, Revision: 1, CreatedAt: now()}
				member := &caller{member: &Member{Name: "member1", DisplayName: "Member 1", Kind: MemberAgent, CreatedAt: now()}}
				failed := must[*Attempt](t)(write(a.Store, func(w *store.Writer) (*Attempt, error) {
					if err := putIndexed(w, store.Repos, idKey(repo.ID), nil, repo, repoIndex(repo)); err != nil {
						return nil, err
					}
					at := now()
					registration := Registration{Repo: repo.ID, RepoPath: repo.Path, SHA: "gate-sha", Tree: ptr("gate-tree"),
						Branch: branch, Pipeline: ciJobs("build"), Inputs: map[string]string{}}
					if _, err := Register(w, registration, 10, at); err != nil {
						return nil, err
					}
					c, err := claim(w, "runner1", 60, at)
					if err != nil {
						return nil, err
					}
					return finish(w, c, "failure", ci.ResultInfo{}, at)
				}))
				unlock := must[func()](t)(a.repoLocks.lock(t.Context(), repo.ID))
				type result struct {
					view *AttemptView
					err  error
				}
				done := make(chan result, 1)
				go func() {
					view, err := a.RetryJob(t.Context(), member, repo.Path, failed.ID, RunnerSelection{})
					done <- result{view, err}
				}()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("retry must wait until ref cleanup has finished")
				default:
				}
				must[bool](t)(write(a.Store, func(w *store.Writer) (bool, error) {
					return BranchLeft(w, repo.ID, "gate-sha", branch, "a deletion of the branch", now())
				}))
				unlock()
				retried := <-done
				if retried.err != nil {
					t.Fatal(retried.err)
				}
				checks := must[CIChecks](t)(a.HeadChecks(t.Context(), repo, "gate-sha"))
				if d := checks.Checks[0].Details; d == nil ||
					!strings.Contains(*d, "Deferred: no branch wants this commit. It runs when no other job is queued.") {
					t.Fatalf("check details %v", d)
				}
				if d := retried.view.Details; d == nil || !strings.Contains(*d, "Deferred: no branch wants this commit.") {
					t.Fatalf("retry details %v", d)
				}
				claimed := must[*Claimed](t)(write(a.Store, func(w *store.Writer) (*Claimed, error) {
					return claim(w, "runner1", 60, now())
				}))
				if claimed == nil {
					t.Fatal("the accepted retry must still be claimable")
				}
				x := claimed.Attempt
				if x.SHA != "gate-sha" || x.Number != failed.Number+1 || x.Superseded || x.AllowReuse || x.CacheScope != failed.CacheScope {
					t.Fatalf("claimed %+v after %+v", x, failed)
				}
			})
		})
	}
}
