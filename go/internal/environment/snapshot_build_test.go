package environment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

const (
	current = "guildbotics-0123456789abcdef"
	other   = "guildbotics-fedcba9876543210"
	kept    = "guildbotics-00000000000000ff"
)

// state is the snapshot's state, failing the test when it cannot be read.
func state(t *testing.T, workspace, name string) SnapshotStatus {
	t.Helper()
	status, err := ReadSnapshotStatus(workspace, name)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// builds makes the snapshot name in the directory it is given.
func builds(name string) func(context.Context, string) (string, error) {
	return func(_ context.Context, dir string) (string, error) {
		path := filepath.Join(dir, name)
		return path, os.Mkdir(path, 0o700)
	}
}

// fails is a build that fails with reason.
func fails(reason string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) { return "", errors.New(reason) }
}

// free is whether no one holds the build lock of dir.
func free(t *testing.T, dir string) bool {
	t.Helper()
	lock, err := base.TryLock(filepath.Join(dir, vm.SnapshotBuildLock))
	if err != nil {
		t.Fatal(err)
	}
	if lock != nil {
		lock.Release()
	}
	return lock != nil
}

func hold(t *testing.T, dir string) *base.FileLock {
	t.Helper()
	lock, err := base.TryLock(filepath.Join(dir, vm.SnapshotBuildLock))
	if err != nil || lock == nil {
		t.Fatal(lock, err)
	}
	return lock
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHangingBuildsReleaseTheLockOnTimeoutOrCallerAbortAndAllowRetry(t *testing.T) {
	t.Parallel()
	for _, abort := range []bool{false, true} {
		for _, cleanup := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				workspace := t.TempDir()
				dir := SnapshotsDir(workspace)
				started, hung := make(chan struct{}), make(chan struct{})
				defer close(hung)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				type result struct {
					path string
					err  error
				}
				done := make(chan result, 1)
				go func() {
					path, err := BuildSnapshot(ctx, workspace, current, "en", func(ctx context.Context, dir string) (string, error) {
						close(started)
						if cleanup {
							// Its cleanup, once stopped, never ends.
							<-ctx.Done()
						}
						<-hung
						return "", errors.New("unused")
					})
					done <- result{path, err}
				}()
				<-started
				if abort {
					cancel()
				}
				ended := <-done
				if abort {
					if !errors.Is(ended.err, context.Canceled) || exists(filepath.Join(dir, current+".failed")) {
						t.Fatalf("aborted: %v", ended.err)
					}
					if !state(t, workspace, current).NeedsBuild(time.Now()) {
						t.Error("an aborted build is not retried")
					}
				} else {
					failure, ok := errors.AsType[*vm.Failure](ended.err)
					reason := base.T("en", snapshotKeys+"build_timeout", "minutes", "30")
					if !ok || failure.Text("en") != reason || state(t, workspace, current).Detail != reason {
						t.Fatalf("timed out: %v", ended.err)
					}
				}
				if !free(t, dir) {
					t.Fatal("the lock outlives the build")
				}
				path, err := BuildSnapshot(t.Context(), workspace, current, "en", builds(current))
				if err != nil || state(t, workspace, current).State != SnapshotReady || path != filepath.Join(dir, current) {
					t.Fatalf("retry: %s %v", path, err)
				}
			})
		}
	}
}

func TestATimedOutBuildRecordsFailureReleasesItsLockAndKeepsOldSnapshots(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		workspace := t.TempDir()
		dir := SnapshotsDir(workspace)
		old := filepath.Join(dir, "guildbotics-1111111111111111")
		mkdir(t, old)
		began := time.Now()
		_, err := BuildSnapshot(t.Context(), workspace, current, "ja", func(ctx context.Context, _ string) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		})
		reason := base.T("ja", snapshotKeys+"build_timeout", "minutes", "30")
		if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Text("ja") != reason {
			t.Fatal(err)
		}
		if elapsed := time.Since(began); elapsed != buildTimeout {
			t.Errorf("gave up after %s", elapsed)
		}
		if status := state(t, workspace, current); status.State != SnapshotFailed || status.Detail != reason {
			t.Errorf("%+v", status)
		}
		if !exists(old) || !free(t, dir) {
			t.Error("the old snapshot or the lock")
		}
	})
}

func TestAStatusReaderDoesNotLookLikeASnapshotWriter(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	mkdir(t, filepath.Join(dir, current))
	path := filepath.Join(dir, vm.SnapshotBuildLock)
	write(t, path, "")
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := base.TryLockWholeFile(reader, true)
	if err != nil || shared == nil {
		t.Fatal(shared, err)
	}
	defer shared.Release()
	if ready, err := ReadySnapshot(workspace, current); err != nil || ready != filepath.Join(dir, current) {
		t.Fatalf("%s %v", ready, err)
	}
	if free(t, dir) {
		t.Error("a writer takes the lock a reader holds")
	}
}

func TestNonSnapshotEntriesDoNotMakeAStaleRecipe(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	mkdir(t, filepath.Join(dir, "other"))
	write(t, filepath.Join(dir, other), "not a directory")
	write(t, filepath.Join(dir, other+".failed"), "old failure")
	if got := state(t, workspace, current).State; got != SnapshotMissing {
		t.Errorf("%s", got)
	}
	for _, name := range []string{"../escape", "guildbotics-../../escape", "guildbotics-a", "guildbotics-0123456789abcdeF"} {
		_, err := ReadSnapshotStatus(workspace, name)
		if failure, ok := errors.AsType[*vm.Failure](err); !ok || failure.Key != snapshotKeys+"invalid_name" {
			t.Errorf("%s: %v", name, err)
		}
	}
	mkdir(t, filepath.Join(dir, current+".failed"))
	if _, err := ReadSnapshotStatus(workspace, current); err == nil {
		t.Error("a directory as the failure is read")
	}
}

func TestPrebuildAndUpkeepRebuildPreserveBothRecipesUntilActivation(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	mkdir(t, filepath.Join(dir, other))
	for _, name := range []string{current, other} {
		if _, err := BuildSnapshot(t.Context(), workspace, name, "en", func(ctx context.Context, dir string) (string, error) {
			path := filepath.Join(dir, name)
			return path, os.MkdirAll(path, 0o700)
		}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{current, other} {
			if got := state(t, workspace, name).State; got != SnapshotReady {
				t.Errorf("%s: %s", name, got)
			}
		}
	}
	// A failed activation can return to the old recipe without rebuilding it.
	if path, err := ReadySnapshot(workspace, other); err != nil || path != filepath.Join(dir, other) {
		t.Fatal(path, err)
	}
	write(t, filepath.Join(dir, other+".failed"), "old failure")
	mkdir(t, filepath.Join(dir, "unrelated"))
	mkdir(t, filepath.Join(dir, kept))
	// A recipe the caller keeps stays with its failure.
	held := "guildbotics-2222222222222222"
	mkdir(t, filepath.Join(dir, held))
	write(t, filepath.Join(dir, held+".failed"), "held failure")
	removed, err := PruneSnapshots(workspace, current, func(recipe string) bool { return recipe == held },
		func(path string) (bool, error) {
			if free(t, dir) {
				t.Error("pruning without the lock")
			}
			// A snapshot the removal keeps stays, and is not reported.
			if filepath.Base(path) == kept {
				return false, nil
			}
			return true, os.RemoveAll(path)
		})
	if err != nil || !slices.Equal(removed, []string{other}) {
		t.Fatal(removed, err)
	}
	for path, want := range map[string]bool{
		kept: true, other: false, other + ".failed": false, "unrelated": true, held: true, held + ".failed": true,
	} {
		if exists(filepath.Join(dir, path)) != want {
			t.Errorf("%s: kept %t", path, !want)
		}
	}
	if got := state(t, workspace, current).State; got != SnapshotReady {
		t.Error(got)
	}
}

func TestPruningRequiresAReadyActiveRecipeAndKeepsItOnRemovalFailure(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	mkdir(t, filepath.Join(dir, other))
	never := func(string) (bool, error) {
		t.Error("an unready or concurrently built recipe prunes")
		return false, nil
	}
	for _, failed := range []bool{false, true} {
		if failed {
			mkdir(t, filepath.Join(dir, current))
			write(t, filepath.Join(dir, current+".failed"), "failed")
		}
		if _, err := PruneSnapshots(workspace, current, nil, never); err == nil || !exists(filepath.Join(dir, other)) {
			t.Errorf("failed %t: %v", failed, err)
		}
	}
	if err := os.Remove(filepath.Join(dir, current+".failed")); err != nil {
		t.Fatal(err)
	}
	lock := hold(t, dir)
	if _, err := PruneSnapshots(workspace, current, nil, never); err == nil {
		t.Error("pruned under a build")
	}
	if path, err := PreparedSnapshot(workspace, current); err != nil || path != filepath.Join(dir, current) {
		t.Errorf("prepared: %s %v", path, err)
	}
	if _, err := PreparedSnapshot(workspace, "../other"); err == nil {
		t.Error("prepared an invalid name")
	}
	lock.Release()
	if _, err := PruneSnapshots(workspace, current, nil, func(string) (bool, error) {
		return false, errors.New("runtime removal failed")
	}); err == nil {
		t.Error("a failed removal is a success")
	}
	if state(t, workspace, current).State != SnapshotReady || !exists(filepath.Join(dir, other)) {
		t.Error("a failed removal changed the snapshots")
	}
}

func TestFailedBuildsAreRememberedAndPreserveOldSnapshots(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	old := filepath.Join(SnapshotsDir(workspace), other)
	mkdir(t, old)
	if _, err := BuildSnapshot(t.Context(), workspace, current, "en", fails("broken")); err == nil {
		t.Fatal("a failed build succeeded")
	}
	status := state(t, workspace, current)
	if status.State != SnapshotFailed || status.Detail != "broken" || !exists(old) {
		t.Fatalf("%+v", status)
	}
	if status.NeedsBuild(time.Now()) {
		t.Error("a failure is rebuilt at once")
	}
}

func TestRemovingSnapshotsUsesTheRuntimeRemovalAndKeepsLoginFiles(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	mkdir(t, filepath.Join(dir, current))
	write(t, filepath.Join(dir, current+".failed"), "broken")
	login := filepath.Join(workspace, ".guildbotics", "local", "agent_environment", "logins")
	mkdir(t, login)
	write(t, filepath.Join(login, "fixture"), "fake-login-state")
	var removed []string
	names, err := RemoveSnapshots(workspace, func(path string) error {
		removed = append(removed, path)
		return os.RemoveAll(path)
	})
	if err != nil || !slices.Equal(names, []string{current}) || !slices.Equal(removed, []string{filepath.Join(dir, current)}) {
		t.Fatal(names, removed, err)
	}
	if data, err := os.ReadFile(filepath.Join(login, "fixture")); err != nil || string(data) != "fake-login-state" {
		t.Error("the login went", err)
	}
	if exists(filepath.Join(dir, current+".failed")) {
		t.Error("the failure stays")
	}
	lock := hold(t, dir)
	defer lock.Release()
	if _, err := RemoveSnapshots(workspace, func(string) error {
		t.Error("removed under a build")
		return nil
	}); err == nil {
		t.Error("removal under a build succeeded")
	}
}

func TestAutomaticRetryPersistsBacksOffCapsAndResetsAfterSuccess(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	dir := SnapshotsDir(workspace)
	marker := filepath.Join(dir, current+".failed")
	ended := func() time.Time {
		info, err := os.Stat(marker)
		if err != nil {
			t.Fatal(err)
		}
		return info.ModTime()
	}
	for _, delay := range []time.Duration{600, 1200, 2400, 4800, 9600, 19200, 21600, 21600} {
		if _, err := BuildSnapshot(t.Context(), workspace, current, "en", fails("temporary outage")); err == nil {
			t.Fatal("a failed build succeeded")
		}
		// Every reading reloads the persisted count and deadline.
		at := ended().Add(delay * time.Second)
		failed := state(t, workspace, current)
		if !failed.NextRetry.Equal(at) || failed.NeedsBuild(at.Add(-time.Nanosecond)) ||
			!state(t, workspace, current).NeedsBuild(at) {
			t.Fatalf("after %s: retried at %s", delay, failed.NextRetry)
		}
		if !state(t, workspace, other).NeedsBuild(time.Now()) {
			t.Error("another recipe waits for this one's back-off")
		}
	}
	if _, err := BuildSnapshot(t.Context(), workspace, current, "en", builds(current)); err != nil {
		t.Fatal(err)
	}
	ready := state(t, workspace, current)
	if !ready.NextRetry.IsZero() || ready.NeedsBuild(time.Now()) || exists(filepath.Join(dir, current+".retry")) {
		t.Fatalf("%+v", ready)
	}
	if _, err := BuildSnapshot(t.Context(), workspace, current, "en", fails("new outage")); err == nil {
		t.Fatal("a failed build succeeded")
	}
	if got := state(t, workspace, current).NextRetry; !got.Equal(ended().Add(600 * time.Second)) {
		t.Errorf("after a success: retried at %s", got)
	}
	if _, err := RemoveSnapshots(workspace, os.RemoveAll); err != nil || exists(filepath.Join(dir, current+".retry")) {
		t.Error("the retry count outlives the removal", err)
	}
}

func TestUpkeepRunsAtOnceThenEveryThirtySeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var runs []time.Duration
		began := time.Now()
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			keepUp(ctx, func(context.Context) { runs = append(runs, time.Since(began)) })
		}()
		time.Sleep(upkeepEvery + time.Second)
		synctest.Wait()
		cancel()
		<-ended
		if !slices.Equal(runs, []time.Duration{0, upkeepEvery}) {
			t.Errorf("%v", runs)
		}
	})
}
