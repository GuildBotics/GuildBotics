package environment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/vm/vmtest"
)

func init() {
	testRoles["image-sweep"] = func() int { return vmtest.Checked(sweepImages) }
	testRoles["idle-sweep"] = afterIdle(func(ctx context.Context, r *vm.Runtime, _ string) error {
		return r.SweepImages(ctx, nil)
	})
	testRoles["idle-prune"] = afterIdle(func(ctx context.Context, r *vm.Runtime, root string) error {
		path := filepath.Join(SnapshotsDir(root), sweepCurrent)
		if err := vmtest.Snapshot(path, vmtest.Sha([]byte("stale"))); err != nil {
			return err
		}
		return r.RemoveSnapshot(ctx, path)
	})
	testRoles["idle-volumes"] = afterIdle(func(ctx context.Context, r *vm.Runtime, _ string) error {
		return RetireMemberDisks(ctx, r)
	})
}

func TestCleanupWithoutAnOpenCatalogConnection(t *testing.T) {
	for _, role := range []string{"idle-sweep", "idle-prune", "idle-volumes"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			vmtest.InRole(t, role)
		})
	}
}

// Make the catalog unavailable during Open so each cleanup starts with
// no live connections, just as after the SDK retires idle connections.
func afterIdle(cleanup func(context.Context, *vm.Runtime, string) error) func() int {
	return func() int {
		return vmtest.Checked(func(ctx context.Context, c *vmtest.Checks, home, root string) {
			path := filepath.Join(home, "db", "msb.db")
			if err := os.MkdirAll(path, 0o700); err != nil {
				c.Expect(false, "blocking the catalog: %v", err)
				return
			}
			r, err := vm.Open(ctx, home, vmtest.Bundle)
			if c.Expect(err == nil, "opening: %v", err); err != nil {
				return
			}
			if err := os.Remove(path); err != nil {
				c.Expect(false, "unblocking the catalog: %v", err)
				return
			}
			err = cleanup(ctx, r, root)
			if c.Expect(err == nil, "cleaning up: %v", err); err != nil {
				return
			}
			err = vmtest.SandboxReference(home, "")
			c.Expect(err == nil, "closing a separate connection: %v", err)
		})
	}
}

// sweepCurrent is the recipe's snapshot the workspace built last.
const sweepCurrent = "guildbotics-bbbbbbbbbbbbbbbb"

// sweepImages drives the runtime's store through retiring and sweeping:
// tagged images and the images snapshots name stay, unused versions go.
func sweepImages(ctx context.Context, c *vmtest.Checks, home, root string) {
	r, err := vm.Open(ctx, home, vmtest.Bundle)
	c.Expect(err == nil, "opening: %v", err)
	if err != nil {
		return
	}
	must := func(err error, what string) bool {
		c.Expect(err == nil, "%s: %v", what, err)
		return err == nil
	}
	must(vmtest.SandboxReference(home, ""), "closing a separate connection after open")
	archive := func(file, tag, content string) string {
		layer, err := vmtest.ImageArchive(filepath.Join(root, file), tag, content)
		must(err, file)
		return layer
	}
	load := func(file string) string {
		images, err := r.LoadImage(ctx, filepath.Join(root, file), nil)
		if !must(err, "loading "+file) {
			return ""
		}
		manifest, err := vmtest.Manifest(ctx, images[0].Reference)
		must(err, "inspecting "+file)
		return manifest
	}
	snapshot := func(workspace, name, manifest string) string {
		path := filepath.Join(SnapshotsDir(workspace), name)
		must(vmtest.Snapshot(path, manifest), name)
		return path
	}
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	indexedRow := func(path string) bool {
		rows, err := vmtest.Rows(ctx)
		must(err, "rows")
		canonical, _ := base.Canonicalize(path)
		return slices.Contains(rows, canonical) || slices.Contains(rows, path)
	}
	held := func(want ...string) {
		got, err := vmtest.Held(ctx)
		c.Expect(err == nil && slices.Equal(got, want), "held %v, not %v: %v", got, want, err)
	}
	built, other, gone := filepath.Join(root, "built"), filepath.Join(root, "other"), filepath.Join(root, "gone")
	indexed := []string{SnapshotsDir(built), SnapshotsDir(other)}

	v1 := archive("v1.tar", vmtest.SweepTag, "one\n")
	m1 := load("v1.tar")
	staleLayer := archive("stale.tar", "test/stale:x", "stale\n")
	stale := load("stale.tar")
	unusedLayer := archive("unused.tar", "test/unused:x", "unused\n")
	load("unused.tar")
	for _, tag := range []string{"test/stale:x", "test/unused:x"} {
		must(vmtest.Untag(ctx, tag), "untagging "+tag)
	}
	ciLayer := archive("ci.tar", "test/ci:dev", "ci\n")
	ci := load("ci.tar")
	// Indexed while it exists, then gone: its row outlives it.
	gonePath, err := base.Canonicalize(snapshot(gone, "guildbotics-cccccccccccccccc", stale))
	must(err, "canonical")
	must(vmtest.Reindex(ctx, SnapshotsDir(gone)), "reindexing")
	must(os.RemoveAll(gonePath), "removing the gone snapshot")
	// The previous build of this workspace and another workspace's, of v1.
	previous := snapshot(built, "guildbotics-aaaaaaaaaaaaaaaa", m1)
	shared := snapshot(other, "guildbotics-dddddddddddddddd", m1)

	// Reloading the tag leaves v1 with no tag: only its snapshots name it.
	m2Layer := archive("v2.tar", vmtest.SweepTag, "two\n")
	m2 := load("v2.tar")
	current := snapshot(built, sweepCurrent, m2)
	prebuilt := snapshot(built, "guildbotics-eeeeeeeeeeeeeeee", m2)
	if len(*c) > 0 {
		return
	}

	// A load in progress defers the sweep, removing nothing.
	loading, err := base.TryLock(filepath.Join(home, "images.lock"))
	must(err, "holding the image lock")
	err = r.SweepImages(ctx, indexed)
	failure, _ := errors.AsType[*vm.Failure](err)
	c.Expect(failure != nil && failure.Key == runtimeKeys+"images_busy", "a sweep during a load: %v", err)
	c.Expect(vmtest.Layer(home, unusedLayer), "a deferred sweep removed an unused layer")
	loading.Release()

	// A build in the gone snapshot's directory may be putting a new one there.
	building, err := base.TryLock(filepath.Join(SnapshotsDir(gone), vm.SnapshotBuildLock))
	must(err, "holding the build lock")
	must(Retire(ctx, r, built, sweepCurrent, indexed), "retiring")
	c.Expect(!exists(previous), "the previous image's snapshot stays")
	c.Expect(exists(current) && exists(prebuilt) && exists(shared), "a snapshot of the image built or another workspace's went")
	held("test/ci:dev", ci, vmtest.SweepTag, m2)
	c.Expect(vmtest.Layer(home, v1), "another workspace's snapshot does not keep v1")
	c.Expect(vmtest.Layer(home, unusedLayer), "a building directory's rows did not hold the sweep back")
	c.Expect(indexedRow(gonePath), "a building directory lost its rows")
	c.Expect(vmtest.Layer(home, staleLayer), "the image a building directory's row names went")
	building.Release()

	// Once the other workspace drops its snapshot, v1 goes; shared layers stay.
	must(os.RemoveAll(shared), "removing the shared snapshot")
	must(r.SweepImages(ctx, indexed), "sweeping")
	c.Expect(!vmtest.Layer(home, v1), "v1 stays with no snapshot")
	c.Expect(!indexedRow(gonePath), "the row of a removed snapshot stays")
	c.Expect(!vmtest.Layer(home, staleLayer) && !vmtest.Layer(home, unusedLayer), "an unused image stays")
	c.Expect(vmtest.Layer(home, ciLayer), "a tagged image went")
	held("test/ci:dev", ci, vmtest.SweepTag, m2)
	c.Expect(vmtest.Layer(home, vmtest.BaseLayer()), "the shared base layer went")

	// A runner can prune an obsolete snapshot without dropping the tag in its
	// shared runtime home, even after that tag's last snapshot is gone.
	runnerIndex := []string{SnapshotsDir(home), SnapshotsDir(built), SnapshotsDir(other)}
	runnerOld := snapshot(home, "guildbotics-1111111111111111", m2)
	runnerCurrent := snapshot(home, "guildbotics-2222222222222222", m2)
	fallback := snapshot(home, "guildbotics-3333333333333333", m2)
	_, err = PruneSnapshots(home, filepath.Base(fallback), func(recipe string) bool {
		return recipe == filepath.Base(runnerCurrent)
	}, func(path string) (bool, error) { return true, r.RemoveSnapshot(ctx, path) })
	must(err, "pruning")
	c.Expect(!exists(runnerOld) && exists(runnerCurrent) && exists(fallback), "pruning kept the wrong snapshots")
	for _, path := range []string{runnerCurrent, fallback, current, prebuilt} {
		must(r.RemoveSnapshot(ctx, path), "removing "+path)
	}
	must(r.SweepImages(ctx, runnerIndex), "sweeping the runner's")
	tagged, err := vmtest.Manifest(ctx, vmtest.SweepTag)
	c.Expect(err == nil && tagged == m2, "the tag is on %s: %v", tagged, err)
	c.Expect(vmtest.Layer(home, vmtest.BaseLayer()), "the shared base layer went")

	// A running microVM keeps the image it boots.
	runningLayer := archive("running.tar", "test/running:x", "running\n")
	running := load("running.tar")
	must(vmtest.Untag(ctx, "test/running:x"), "untagging")
	must(vmtest.SandboxReference(home, running), "recording a running microVM")
	must(r.SweepImages(ctx, indexed), "sweeping")
	c.Expect(vmtest.Layer(home, runningLayer), "a running microVM's image went")

	// A cancelled volume listing on a second open must not release the
	// first runtime's catalog before the fixture closes its connection.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = vm.Open(cancelled, home, vmtest.Bundle)
	c.Expect(err == nil || errors.Is(err, context.Canceled), "reopening: %v", err)
	must(vmtest.SandboxReference(home, ""), "removing the running microVM")
	must(r.SweepImages(ctx, indexed), "sweeping")
	c.Expect(!vmtest.Layer(home, runningLayer), "an image no microVM boots stays")

	// Snapshots in different workspaces can share a name and protect both images.
	v3 := archive("v3.tar", "test/three:x", "three\n")
	m3 := load("v3.tar")
	first := snapshot(built, "guildbotics-ffffffffffffffff", m3)
	second := snapshot(other, "guildbotics-ffffffffffffffff", m2)
	must(r.SweepImages(ctx, indexed), "sweeping")
	c.Expect(indexedRow(first) && indexedRow(second), "a snapshot sharing a name is not indexed")
	c.Expect(vmtest.Layer(home, m2Layer) && vmtest.Layer(home, v3), "an image a snapshot names went")
}

func TestTaggedAndSnapshotImagesStayAndUnusedVersionsGo(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "image-sweep")
}
