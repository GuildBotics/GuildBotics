package vm

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// SnapshotBuildLock is the lock a directory of snapshots is changed under:
// a build of one there, or its pruning, holds it.
const SnapshotBuildLock = "build.lock"

// captureDir is where a capture stays, under the directory of snapshots,
// until it is whole. The runtime files a capture under a group of its own,
// a directory nothing but the runtime may read as a snapshot.
const captureDir = ".capture"

// SweepImages removes the images no snapshot, no tag and no microVM uses,
// after bringing the runtime's index of snapshots in line with indexed,
// the directories of snapshots of every workspace on this device. It
// leaves everything as it is while an image load or a boot is starting,
// and keeps the rows of a directory whose build is running.
func (r *Runtime) SweepImages(ctx context.Context, indexed []string) error {
	lock, err := base.TryLock(filepath.Join(r.home, ImageLock))
	if err != nil {
		return err
	}
	if lock == nil {
		return failure("images_busy", nil)
	}
	defer lock.Release()
	rows, err := msb.Snapshot.List(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := removeGoneRow(ctx, row); err != nil {
			return err
		}
	}
	var dirs []string
	for _, dir := range indexed {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		if _, err := msb.Snapshot.Reindex(ctx, dir); err != nil {
			return err
		}
	}
	// Reindexing can skip a snapshot: its image must be kept all the same.
	protected, ok, err := snapshotImages(ctx)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		artifacts, err := msb.Snapshot.ListDir(ctx, dir)
		if err != nil {
			return err
		}
		for _, artifact := range artifacts {
			if !protected[artifact.ImageManifestDigest()] {
				return failure("snapshot_unprotected", nil, "path", artifact.Reference())
			}
		}
	}
	if !ok {
		// A build in its directory may be replacing a snapshot that cannot
		// be opened: its image may be the one it names.
		return nil
	}
	return r.collectImages(ctx, protected)
}

// removeGoneRow removes the index's row of a snapshot that is no longer
// there, unless a build in its directory may be putting a new one there.
func removeGoneRow(ctx context.Context, row *msb.SnapshotHandle) error {
	path := row.Reference()
	file, err := os.Open(filepath.Join(filepath.Dir(path), SnapshotBuildLock))
	switch {
	case err == nil:
		held, err := base.TryLockFile(file)
		if held == nil {
			file.Close()
			return err
		}
		defer held.Release()
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return row.Remove(ctx, true)
	}
	return nil
}

// snapshotImages are the manifest digests of the images the indexed
// snapshots were built on; false when one of them cannot be opened.
func snapshotImages(ctx context.Context) (map[string]bool, bool, error) {
	rows, err := msb.Snapshot.List(ctx)
	if err != nil {
		return nil, false, err
	}
	images, opened := map[string]bool{}, true
	for _, row := range rows {
		artifact, err := row.Open(ctx)
		if err != nil {
			opened = false
			continue
		}
		images[artifact.ImageManifestDigest()] = true
	}
	return images, opened, nil
}

// collectImages removes the references by digest to manifests that
// neither a tag nor a snapshot (in keep) names. The runtime's own prune
// would also remove tagged images no microVM uses.
func (r *Runtime) collectImages(ctx context.Context, keep map[string]bool) error {
	images, err := msb.Image.List(ctx)
	if err != nil {
		return err
	}
	for _, image := range images {
		if !DigestReference(image.Reference()) {
			if err := r.verifyImage(image); err != nil {
				return err
			}
			keep[image.ManifestDigest()] = true
		}
	}
	for _, image := range images {
		if !DigestReference(image.Reference()) || image.ManifestDigest() == "" || keep[image.ManifestDigest()] {
			continue
		}
		if err := msb.Image.Remove(ctx, image.Reference(), false); err != nil && !msb.IsKind(err, msb.ErrImageInUse) {
			return err
		}
	}
	return nil
}

// RemoveSnapshot removes the snapshot at path with the runtime's row of it.
func (r *Runtime) RemoveSnapshot(ctx context.Context, path string) error {
	return msb.Snapshot.Remove(ctx, path, true)
}

// SnapshotImage is the manifest digest of the image the snapshot at path
// was built on.
func (r *Runtime) SnapshotImage(ctx context.Context, path string) (string, error) {
	artifact, err := msb.Snapshot.Open(ctx, path)
	if err != nil {
		return "", err
	}
	return artifact.ImageManifestDigest(), nil
}

// captureSnapshot captures the stopped microVM vm as dir's snapshot name.
// The caller holds dir's build lock.
func captureSnapshot(ctx context.Context, log *slog.Logger, dir, name, vm string) (string, error) {
	captures := filepath.Join(dir, captureDir)
	if _, err := os.Lstat(captures); err == nil {
		// An interrupted build left it: listing settles the capture it was
		// placing, which the index cannot once the capture is gone.
		if _, err := msb.Snapshot.List(ctx); err != nil {
			return "", err
		}
		if err := os.RemoveAll(captures); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	captured, err := msb.Snapshot.Create(ctx, msb.SnapshotCreateOptions{
		Name: name, FromSandbox: vm, DestDir: captures, Group: "build",
	})
	if err != nil {
		return "", err
	}
	return placeSnapshot(ctx, log, dir, name, captured.Reference())
}

// placeSnapshot moves the whole capture at captured to dir's snapshot name,
// in place of the one there, and brings the index, which keeps its image,
// in line.
func placeSnapshot(ctx context.Context, log *slog.Logger, dir, name, captured string) (string, error) {
	captures := filepath.Join(dir, captureDir)
	path := filepath.Join(dir, name)
	// As the index names it, which only a path still there tells.
	captured, err := base.Canonicalize(captured)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(path); err == nil {
		if err := os.Rename(path, filepath.Join(captures, "replaced")); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(captured, path); err != nil {
		return "", err
	}
	// The snapshot is in place; the next sweep settles what else stays.
	err = os.RemoveAll(captures)
	if err == nil {
		_, err = msb.Snapshot.Reindex(ctx, dir)
	}
	if err == nil {
		err = msb.Snapshot.Remove(ctx, captured, true)
	}
	if err != nil {
		log.Warn("the index of snapshots was not settled after a build", "error", err)
	}
	return path, nil
}

// VolumeKeys are what follows prefix in the names of the runtime's named
// volumes that start with it, sorted.
func (r *Runtime) VolumeKeys(ctx context.Context, prefix string) ([]string, error) {
	volumes, err := sdkVolumes.list(ctx)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, volume := range volumes {
		if key, ok := strings.CutPrefix(volume.name, prefix); ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

// RemoveDisk removes the named disk as RemoveVolume does, once no microVM
// holds it.
func (r *Runtime) RemoveDisk(ctx context.Context, name string) error {
	release, err := r.holdDisks(ctx, "", []Mount{{Volume: name}})
	if err != nil {
		return err
	}
	defer release()
	return r.RemoveVolume(ctx, name)
}

// RemoveVolume removes the named volume; one already gone counts as
// removed. A disk a microVM still has attached stays, and the error says
// so. The name stays usable: a later command may make a disk of that name.
func (r *Runtime) RemoveVolume(ctx context.Context, name string) error {
	if err := msb.RemoveVolume(ctx, name); err != nil && !gone(err) {
		return err
	}
	return nil
}
