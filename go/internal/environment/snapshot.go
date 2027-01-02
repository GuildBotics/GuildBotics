package environment

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

const (
	snapshotPrefix = "guildbotics-"
	snapshotKeys   = "intelligences.agent_environment.snapshot."
	failedSuffix   = ".failed"
	retrySuffix    = ".retry"
	// buildTimeout is how long a snapshot build may take.
	buildTimeout = 30 * time.Minute
	// upkeepEvery is how often the upkeep looks at the snapshot.
	upkeepEvery = 30 * time.Second
)

// SnapshotsDir is where the workspace keeps the snapshots of this device.
func SnapshotsDir(workspace string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "agent_environment", "snapshots")
}

// SnapshotState is how far the snapshot of a recipe is from booting a command.
type SnapshotState int

const (
	SnapshotMissing SnapshotState = iota
	// SnapshotStale means only another recipe or disk layout is available.
	SnapshotStale
	SnapshotBuilding
	SnapshotFailed
	SnapshotReady
)

// String is the state's name, as the locale keys and the screens name it.
func (s SnapshotState) String() string {
	return [...]string{"missing", "stale", "building", "failed", "ready"}[s]
}

// SnapshotStatus is the snapshot of a recipe on this device: where it is
// built, its state, and for a failed build why, and when it is built again.
type SnapshotStatus struct {
	Path      string
	State     SnapshotState
	Detail    string
	NextRetry time.Time
}

// snapshotPath is where the snapshot name is built: a name is the prefix
// and sixteen lowercase hex digits, and nothing else.
func snapshotPath(workspace, name string) (string, error) {
	digest, ok := strings.CutPrefix(name, snapshotPrefix)
	if !ok || len(digest) != 16 || strings.Trim(digest, "0123456789abcdef") != "" {
		return "", &vm.Failure{Key: snapshotKeys + "invalid_name", Params: []string{"name", name}}
	}
	return filepath.Join(SnapshotsDir(workspace), name), nil
}

// unreadable is a failure to read the snapshots' directory dir.
func unreadable(dir string, err error) error {
	return &vm.Failure{Key: "intelligences.agent_environment.filesystem.unavailable", Params: []string{"path", dir}, Cause: err}
}

// ReadSnapshotStatus is the status of the workspace's snapshot name. Only
// this recipe's failure and directory count, and a running build comes
// first; what cannot be read is an error, never a missing snapshot.
func ReadSnapshotStatus(workspace, name string) (SnapshotStatus, error) {
	return readSnapshotStatus(workspace, name, os.Open)
}

func readSnapshotStatus(workspace, name string, open func(string) (*os.File, error)) (SnapshotStatus, error) {
	path, err := snapshotPath(workspace, name)
	if err != nil {
		return SnapshotStatus{}, err
	}
	dir := filepath.Dir(path)
	// A shared lock: readers do not keep one another, or a writer, waiting long.
	file, err := open(filepath.Join(dir, vm.SnapshotBuildLock))
	switch {
	case err == nil:
		lock, err := base.TryLockWholeFile(file, true)
		if lock == nil {
			file.Close()
			if err != nil {
				return SnapshotStatus{}, unreadable(dir, err)
			}
			return SnapshotStatus{Path: path, State: SnapshotBuilding}, nil
		}
		defer lock.Release()
	case !errors.Is(err, fs.ErrNotExist):
		return SnapshotStatus{}, unreadable(dir, err)
	}
	status, err := builtSnapshot(path)
	if err != nil || status.State != SnapshotMissing {
		return status, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// Windows tells a file read as a directory as missing.
		if info, statErr := os.Stat(dir); statErr == nil && !info.IsDir() {
			return SnapshotStatus{}, unreadable(dir, err)
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return SnapshotStatus{}, unreadable(dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), snapshotPrefix) && entry.IsDir() {
			status.State = SnapshotStale
		}
	}
	return status, nil
}

// builtSnapshot is the snapshot at path as the last build of it left it:
// failed, ready, or missing.
func builtSnapshot(path string) (SnapshotStatus, error) {
	dir := filepath.Dir(path)
	status := SnapshotStatus{Path: path}
	marker := path + failedSuffix
	detail, found, err := base.ReadIfPresent(marker)
	if err != nil {
		return SnapshotStatus{}, unreadable(dir, err)
	}
	if found {
		info, err := os.Stat(marker)
		if err != nil {
			return SnapshotStatus{}, unreadable(dir, err)
		}
		failures, err := failureCount(path)
		if err != nil {
			return SnapshotStatus{}, unreadable(dir, err)
		}
		status.State, status.Detail = SnapshotFailed, strings.TrimSpace(string(detail))
		// The marker's age starts the delay.
		status.NextRetry = info.ModTime().Add(retryDelay(failures))
		return status, nil
	}
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.IsDir():
		changed, err := vm.SnapshotLayoutChanged(path)
		switch {
		case err != nil:
			// Keep a broken cache diagnosable and immediately rebuildable.
			status.State, status.Detail = SnapshotFailed, err.Error()
		case changed:
			status.State = SnapshotStale
		default:
			status.State = SnapshotReady
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return SnapshotStatus{}, unreadable(dir, err)
	}
	return status, nil
}

// failureCount is how many builds of the snapshot at path failed in a row:
// a failure marker without a count is the first.
func failureCount(path string) (uint32, error) {
	count, found, err := base.ReadIfPresent(path + retrySuffix)
	if err != nil || !found {
		return 1, err
	}
	failures, err := strconv.ParseUint(strings.TrimSpace(string(count)), 10, 32)
	if err != nil {
		return 0, err
	}
	return max(uint32(failures), 1), nil
}

// retryDelay is how long after its failures a snapshot is built again: ten
// minutes, doubling for each further failure, six hours at most.
func retryDelay(failures uint32) time.Duration {
	return min(600*time.Second<<min(failures-1, 6), 6*time.Hour)
}

// Ready is the snapshot's directory, or why a command cannot boot on it.
func (s SnapshotStatus) Ready() (string, error) {
	switch s.State {
	case SnapshotReady:
		return s.Path, nil
	case SnapshotFailed:
		return "", &vm.Failure{Key: snapshotKeys + "failed", Params: []string{"detail", s.Detail}}
	}
	return "", &vm.Failure{Key: snapshotKeys + s.State.String()}
}

// Unbuilt is whether err is the refusal of Ready that a build resolves.
func Unbuilt(err error) bool {
	failure, ok := errors.AsType[*vm.Failure](err)
	return ok && slices.Contains([]string{snapshotKeys + "missing", snapshotKeys + "stale", snapshotKeys + "failed"}, failure.Key)
}

// NeedsBuild is whether the snapshot is built at now: a missing or changed
// recipe at once, a failed one once its delay is over.
func (s SnapshotStatus) NeedsBuild(now time.Time) bool {
	return s.State == SnapshotMissing || s.State == SnapshotStale ||
		s.State == SnapshotFailed && !now.Before(s.NextRetry)
}

// ReadySnapshot is the directory of the workspace's snapshot name, if it is
// ready to boot on: no build running, no failure recorded for it, built.
func ReadySnapshot(workspace, name string) (string, error) {
	status, err := ReadSnapshotStatus(workspace, name)
	if err != nil {
		return "", err
	}
	return status.Ready()
}

// PreparedSnapshot is the directory of a snapshot told ready before, while
// a build of another recipe may run: it is there, and no build of it failed.
func PreparedSnapshot(workspace, name string) (string, error) {
	path, err := snapshotPath(workspace, name)
	if err != nil {
		return "", err
	}
	status, err := builtSnapshot(path)
	if err != nil {
		return "", err
	}
	return status.Ready()
}

// buildRunning is the refusal of a change while a build holds the snapshots.
func buildRunning() error { return &vm.Failure{Key: snapshotKeys + "build_running"} }

// BuildSnapshot builds the workspace's snapshot name with perform, given
// ctx and the snapshots' directory, which returns the snapshot it built
// there. One build of the workspace runs at a time across processes. A
// failure is recorded for this recipe only, in language, and every other
// recipe's snapshot stays, for a prebuilt update and a rollback. A build
// that outlasts buildTimeout fails. Once ctx is done, or the build times
// out, the lock is released at once: perform, whose context is then done,
// must leave the directory alone.
func BuildSnapshot(ctx context.Context, workspace, name, language string,
	perform func(ctx context.Context, dir string) (string, error)) (string, error) {
	path, err := snapshotPath(workspace, name)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	lock, err := base.TryLock(filepath.Join(dir, vm.SnapshotBuildLock))
	if err != nil {
		return "", unreadable(dir, err)
	}
	if lock == nil {
		return "", buildRunning()
	}
	defer lock.Release()
	marker, retry := path+failedSuffix, path+retrySuffix
	failures := uint32(1)
	if _, err := os.Lstat(marker); err == nil {
		count, err := failureCount(path)
		if err != nil {
			return "", unreadable(dir, err)
		}
		failures = max(count, count+1) // saturating
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", unreadable(dir, err)
	}
	work, stop := context.WithCancel(ctx)
	defer stop()
	type built struct {
		path string
		err  error
	}
	done := make(chan built, 1)
	go func() {
		path, err := perform(work, dir)
		done <- built{path, err}
	}()
	timeout := time.NewTimer(buildTimeout)
	defer timeout.Stop()
	var failed error
	// Being cancelled comes before what the build did.
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timeout.C:
		stop()
		failed = &vm.Failure{Key: snapshotKeys + "build_timeout", Params: []string{"minutes", strconv.Itoa(int(buildTimeout.Minutes()))}}
	case result := <-done:
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		failed = result.err
		if failed == nil {
			info, err := os.Lstat(result.path)
			if filepath.Dir(result.path) != dir || err != nil || !info.IsDir() {
				failed = &vm.Failure{Key: snapshotKeys + "not_built", Params: []string{"path", result.path}}
			}
		}
		if failed == nil {
			for _, file := range []string{marker, retry} {
				if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return "", unreadable(dir, err)
				}
			}
			return result.path, nil
		}
	}
	reason := failed.Error()
	if failure, ok := errors.AsType[*vm.Failure](failed); ok {
		reason = failure.Text(language)
	}
	if err := base.AtomicWrite(retry, []byte(strconv.FormatUint(uint64(failures), 10))); err != nil {
		return "", unreadable(dir, err)
	}
	if err := base.AtomicWrite(marker, []byte(reason+"\n")); err != nil {
		return "", unreadable(dir, err)
	}
	return "", failed
}

// PruneSnapshots removes, under the build lock, the workspace's snapshots
// of other recipes than name, which must be ready, and their failures and
// retry counts: remove removes a snapshot and tells whether it did. What
// keep holds to a recipe it keeps stays with its failure. It returns the
// names removed, sorted.
func PruneSnapshots(workspace, name string, keep func(recipe string) bool,
	remove func(path string) (bool, error)) ([]string, error) {
	path, err := ReadySnapshot(workspace, name)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	lock, err := base.TryLock(filepath.Join(dir, vm.SnapshotBuildLock))
	if err != nil {
		return nil, unreadable(dir, err)
	}
	if lock == nil {
		return nil, buildRunning()
	}
	defer lock.Release()
	// A build or a removal may have ended before the lock was taken.
	status, err := builtSnapshot(path)
	if err != nil {
		return nil, err
	}
	if _, err := status.Ready(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, entry := range entries {
		other := entry.Name()
		if other == name || !strings.HasPrefix(other, snapshotPrefix) {
			continue
		}
		recipe := strings.TrimSuffix(strings.TrimSuffix(other, failedSuffix), retrySuffix)
		if keep != nil && keep(recipe) {
			continue
		}
		done, err := removeEntry(dir, entry, remove)
		if err != nil {
			return nil, err
		}
		if done {
			removed = append(removed, other)
		}
	}
	slices.Sort(removed)
	return removed, nil
}

// RemoveSnapshots removes, under the build lock, every snapshot of the
// workspace with remove, which removes it with the runtime's record of it,
// and every failure and retry count. Nothing else in the directory goes.
// It returns the names removed, sorted.
func RemoveSnapshots(workspace string, remove func(path string) error) ([]string, error) {
	dir := SnapshotsDir(workspace)
	lock, err := base.TryLock(filepath.Join(dir, vm.SnapshotBuildLock))
	if err != nil {
		return nil, unreadable(dir, err)
	}
	if lock == nil {
		return nil, buildRunning()
	}
	defer lock.Release()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), snapshotPrefix) {
			continue
		}
		done, err := removeEntry(dir, entry, func(path string) (bool, error) { return true, remove(path) })
		if err != nil {
			return nil, err
		}
		if done {
			removed = append(removed, entry.Name())
		}
	}
	slices.Sort(removed)
	return removed, nil
}

// removeEntry removes a snapshot with remove, telling whether it did, or a
// failure marker or retry count; true only for a snapshot removed.
func removeEntry(dir string, entry fs.DirEntry, remove func(path string) (bool, error)) (bool, error) {
	path := filepath.Join(dir, entry.Name())
	switch {
	case entry.IsDir():
		return remove(path)
	case entry.Type().IsRegular() &&
		(strings.HasSuffix(entry.Name(), failedSuffix) || strings.HasSuffix(entry.Name(), retrySuffix)):
		return false, os.Remove(path)
	}
	return false, nil
}

// Upkeep runs once now and every upkeepEvery after, until ctx is done. A
// Linux device without /dev/kvm boots no microVM, and keeps nothing up.
func Upkeep(ctx context.Context, once func(ctx context.Context)) {
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/dev/kvm"); err != nil {
			return
		}
	}
	keepUp(ctx, once)
}

func keepUp(ctx context.Context, once func(ctx context.Context)) {
	ticker := time.NewTicker(upkeepEvery)
	defer ticker.Stop()
	for {
		once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Retire, after a build of the workspace's snapshot name, removes the
// workspace's snapshots of another image, then the images no snapshot in
// indexed, no tag and no microVM uses. Snapshots of the image just built
// stay, so one prebuilt for an update survives.
func Retire(ctx context.Context, r *vm.Runtime, workspace, name string, indexed []string) error {
	path, err := snapshotPath(workspace, name)
	if err != nil {
		return err
	}
	current, err := r.SnapshotImage(ctx, path)
	if err != nil {
		return err
	}
	if _, err := PruneSnapshots(workspace, name, nil, func(path string) (bool, error) {
		if image, err := r.SnapshotImage(ctx, path); err == nil && image == current {
			return false, nil
		}
		return true, r.RemoveSnapshot(ctx, path)
	}); err != nil {
		return err
	}
	return r.SweepImages(ctx, indexed)
}
