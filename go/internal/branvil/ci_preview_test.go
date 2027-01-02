package branvil

import (
	"testing"
	"testing/synctest"
)

func TestPreviewSettingsDuringPublication(t *testing.T) {
	for _, tc := range []struct {
		name  string
		patch RepoPatch
		wait  bool
	}{
		{"approvals", RepoPatch{RequiredApprovals: ptr(uint64(1))}, false},
		{"archive", RepoPatch{Archived: ptr(true)}, true},
		{"publication", RepoPatch{PublishPreviews: ptr(false)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, owner, repo, _ := pullFixture(t)
			tc.patch.Revision = repo.Revision
			synctest.Test(t, func(t *testing.T) {
				unlock := must[func()](t)(a.upstream.previews.lock(t.Context(), repo.ID))
				done := make(chan error, 1)
				go func() {
					_, err := a.updateRepo(t.Context(), owner, repo.Path, tc.patch)
					done <- err
				}()
				synctest.Wait()
				waiting := len(done) == 0
				unlock()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if waiting != tc.wait {
					t.Errorf("waited for publication = %v, want %v", waiting, tc.wait)
				}
			})
		})
	}
}
