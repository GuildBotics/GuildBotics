package vm

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/vm/vmtest"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// The runtime store is driven by a test binary run again per runtime home,
// the one its process is bound to, without booting a microVM.
func TestMain(m *testing.M) {
	roles := map[string]func() int{
		"real-device-ci-store": func() int { return vmtest.Checked(sharedImageStore) },
		"doctor":               func() int { return vmtest.Checked(doctor) },
		"not-a-dir":            func() int { return vmtest.Checked(notADirectory) },
		"place-capture":        func() int { return vmtest.Checked(placeCaptures) },
		"mixed-image":          func() int { return vmtest.Checked(mixedImage) },
		"legacy-image":         func() int { return vmtest.Checked(legacyImage) },
		"missing-image":        func() int { return vmtest.Checked(missingImage) },
		"pull":                 func() int { return vmtest.Checked(pullImages) },
	}
	maps.Copy(roles, realDeviceRoles)
	maps.Copy(roles, sigchldRoles)
	basetest.Main(m, roles)
}

func missingImage(ctx context.Context, c *vmtest.Checks, home, root string) {
	r, err := Open(ctx, home, vmtest.Bundle)
	c.Expect(err == nil, "placing: %v", err)
	dir := filepath.Join(root, "snapshots")
	c.Expect(os.MkdirAll(dir, 0o700) == nil, "no directory")
	const missing = "local/missing-stack-fixture:1"
	_, err = r.BuildSnapshot(ctx, Build{
		Dir: dir, Image: missing, MemoryMiB: 512, CPUs: 1, Log: discard(),
		Name: func(string) string { return "unused" }, Output: func(string) {},
	})
	name, _ := commandKey(err)
	c.Expect(name == "build_start_failed" && strings.Contains(err.Error(), missing), "%v", err)
}

func TestASnapshotBuildCanReportAMissingLocalImageOnAWorker(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "missing-image")
}

// commandKey returns the locale key and home only for command failures.
func commandKey(err error) (string, string) {
	failure, ok := errors.AsType[*Failure](err)
	if !ok || failure.Runtime {
		return "", ""
	}
	home := ""
	if i := slices.Index(failure.Params, "home"); i >= 0 {
		home = failure.Params[i+1]
	}
	return strings.TrimPrefix(failure.Key, runtimeKeys), home
}

func doctor(ctx context.Context, c *vmtest.Checks, home, _ string) {
	c.Expect(os.Setenv("PATH", home) == nil, "isolating PATH")
	_, err := Open(ctx, home, nil)
	name, _ := commandKey(err)
	c.Expect(name == "not_installed", "no runtime: %v", err)
	_, err = Open(ctx, home, fstest.MapFS{})
	name, at := commandKey(err)
	c.Expect(name == "not_placed" && at == home, "a missing vmtest.Bundle: %v", err)
	_, err = Open(ctx, home, vmtest.Bundle)
	c.Expect(err == nil, "placing: %v", err)
	_, err = Open(ctx, home, nil)
	c.Expect(err == nil, "placed: %v", err)
	firmware := filepath.Join(home, "lib", libkrunfw())
	c.Expect(os.Remove(firmware) == nil, "no firmware at %s", firmware)
	_, err = Open(ctx, home, vmtest.Bundle)
	_, missing := os.Stat(firmware)
	c.Expect(err == nil && missing == nil, "repairing: %v %v", err, missing)
	version := filepath.Join(home, "version")
	c.Expect(os.WriteFile(version, []byte("old-version"), 0o600) == nil, "no version file")
	_, err = Open(ctx, home, vmtest.Bundle)
	placed, _ := os.ReadFile(version)
	c.Expect(err == nil && string(placed) == msb.SDKVersion(), "replacing an old version: %v %s", err, placed)
}

func notADirectory(ctx context.Context, c *vmtest.Checks, _, root string) {
	home := filepath.Join(root, "not-a-directory")
	c.Expect(os.WriteFile(home, []byte("file"), 0o600) == nil, "no file")
	_, err := Open(ctx, home, vmtest.Bundle)
	name, at := commandKey(err)
	c.Expect(name == "not_placed" && at == home, "a file as the home: %v", err)
}

func TestDoctorPlacesThePinnedBundleAndRepairsMissingFiles(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "doctor")
}

func TestRuntimeInstallationErrorsNameTheTarget(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "not-a-dir")
}

// loaded is the manifest digest of the image the archive at path loads.
func loaded(ctx context.Context, r *Runtime, path string) (string, error) {
	images, err := r.LoadImage(ctx, path, nil)
	if err != nil {
		return "", err
	}
	return vmtest.Manifest(ctx, images[0].Reference)
}

// captured is what a capture into dir leaves: the snapshot in a group
// directory of the runtime's, under the capture directory, indexed there.
func captured(ctx context.Context, dir, manifest string) (string, error) {
	group := filepath.Join(dir, captureDir, "guildbotics-build-fixture")
	artifact := filepath.Join(group, "snap_fixture")
	err := vmtest.Snapshot(artifact, manifest)
	if err == nil {
		err = os.WriteFile(filepath.Join(group, "group.json"), []byte(`{"schema":"microsandbox.snapshot-group/1","head":null}`), 0o600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(group, ".group.lock"), nil, 0o600)
	}
	if err == nil {
		err = vmtest.Reindex(ctx, filepath.Dir(group))
	}
	return artifact, err
}

func placeCaptures(ctx context.Context, c *vmtest.Checks, home, root string) {
	r := &Runtime{home: home}
	dir := filepath.Join(root, "workspace", "snapshots")
	const name = "guildbotics-bbbbbbbbbbbbbbbb"
	first, err := vmtest.ImageArchive(filepath.Join(root, "v1.tar"), vmtest.SweepTag, "one\n")
	c.Expect(err == nil, "%v", err)
	manifests := make([]string, 2)
	for i, archive := range []string{"v1.tar", "v2.tar"} {
		if i > 0 {
			_, err = vmtest.ImageArchive(filepath.Join(root, archive), vmtest.SweepTag, "two\n")
			c.Expect(err == nil, "%v", err)
		}
		manifests[i], err = loaded(ctx, r, filepath.Join(root, archive))
		c.Expect(err == nil, "loading %s: %v", archive, err)
	}
	if len(*c) > 0 {
		return
	}
	for i, manifest := range manifests {
		artifact, err := captured(ctx, dir, manifest)
		indexed, _ := vmtest.Rows(ctx)
		c.Expect(err == nil && len(indexed) == 1+i, "capture %d: %v %v", i, indexed, err)
		capture, err := msb.OpenSnapshot(ctx, artifact)
		if c.Expect(err == nil, "opening capture: %v", err); err != nil {
			return
		}
		build := Build{Dir: dir, Log: discard(), Name: func(string) string { return name }, Digest: vmtest.Sha([]byte("other"))}
		_, err = r.placeSnapshot(ctx, build, capture)
		key, _ := commandKey(err)
		c.Expect(key == "build_not_declared", "wrong image accepted: %v", err)
		build.Digest = ""
		path, err := r.placeSnapshot(ctx, build, capture)
		c.Expect(err == nil && path == filepath.Join(dir, name), "placing %d: %s %v", i, path, err)
		_, err = os.Lstat(filepath.Join(dir, captureDir))
		c.Expect(errors.Is(err, fs.ErrNotExist), "capture %d stays: %v", i, err)
		// The index names the snapshot, and no longer the capture.
		canonical, _ := base.Canonicalize(path)
		indexed, err = vmtest.Rows(ctx)
		c.Expect(err == nil && slices.Equal(indexed, []string{canonical}), "placed %d: %v %v", i, indexed, err)
		image, err := r.SnapshotImage(ctx, path)
		c.Expect(err == nil && image == manifest, "placed %d on %s %v", i, image, err)
		// An image only the snapshot names stays while it is there.
		err = r.SweepImages(ctx, []string{dir})
		c.Expect(err == nil && vmtest.Layer(home, first) == (i == 0), "sweep %d: %v", i, err)
		if i == 0 {
			// One the runtime cannot read is replaced all the same.
			c.Expect(os.Remove(filepath.Join(path, "snapshot.json")) == nil, "no descriptor")
		}
	}
	c.Expect(r.RemoveSnapshot(ctx, filepath.Join(dir, name)) == nil, "removing")
	indexed, err := vmtest.Rows(ctx)
	c.Expect(err == nil && len(indexed) == 0, "rows left: %v %v", indexed, err)
}

func TestACaptureBecomesTheRecipesSnapshotAndReplacesTheOneThere(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "place-capture")
}

func TestInterruptedImageLoadCannotChangeTheImageBehindATag(t *testing.T) {
	vmtest.InRole(t, "mixed-image")
}

func mixedImage(ctx context.Context, c *vmtest.Checks, home, root string) {
	r := &Runtime{home: home}
	path := filepath.Join(root, "image.tar")
	cache := r.manifestPath("docker.io/" + vmtest.SweepTag)
	var previous []byte
	for _, content := range []string{"first", "second"} {
		_, err := vmtest.ImageArchive(path, vmtest.SweepTag, content)
		c.Expect(err == nil, "%v", err)
		_, err = loaded(ctx, r, path)
		c.Expect(err == nil, "%v", err)
		if previous == nil {
			previous, err = os.ReadFile(cache)
			c.Expect(err == nil, "%v", err)
		}
	}
	// Leave the catalog on the second version and restore the first cache entry.
	c.Expect(os.WriteFile(cache, previous, 0o600) == nil, "restore metadata")
	_, err := r.InspectImage(ctx, vmtest.SweepTag, true)
	for _, problem := range []error{err, r.SweepImages(ctx, nil)} {
		key, _ := commandKey(problem)
		c.Expect(key == "image_cache_mismatch", "stale metadata: %v", problem)
	}
	// The image list wraps the cache failure. Keep the reference and cause in both languages.
	for _, change := range []func() error{
		func() error { return os.WriteFile(cache, []byte("{"), 0o600) },
		func() error { return os.Remove(cache) },
	} {
		if err := change(); err != nil {
			c.Expect(false, "%v", err)
			return
		}
		_, err := r.Images(ctx, "", runtime.GOARCH)
		outer, ok := errors.AsType[*Failure](err)
		inner, found := errors.AsType[*Failure](errors.Unwrap(err))
		if !ok || !found || inner.Key != runtimeKeys+"image_cache_unreadable" || inner.Cause == nil {
			c.Expect(false, "cache read: %v", err)
			continue
		}
		for _, lang := range []string{"ja", "en"} {
			message := outer.Text(lang)
			c.Expect(strings.Contains(message, vmtest.SweepTag) && strings.Contains(message, inner.Cause.Error()), "%s: %s", lang, message)
		}
	}
}

func TestLegacyImageAtSnapshotBuildAndBoot(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "legacy-image")
}

func legacyImage(ctx context.Context, c *vmtest.Checks, home, root string) {
	r, err := Open(ctx, home, vmtest.Bundle)
	if err != nil {
		c.Expect(false, "runtime: %v", err)
		return
	}
	path := filepath.Join(root, "image.tar")
	_, err = vmtest.ImageArchive(path, vmtest.SweepTag, "one")
	c.Expect(err == nil, "archive: %v", err)
	manifest, err := loaded(ctx, r, path)
	c.Expect(err == nil, "load: %v", err)
	pin := "test/sweep@" + manifest
	c.Expect(vmtest.LegacyCache(home, pin) == nil, "legacy pin")
	err = vmtest.LegacyCache(home, vmtest.SweepTag)
	c.Expect(err == nil, "legacy cache: %v", err)
	held, err := r.Images(ctx, "", runtime.GOARCH)
	c.Expect(err == nil && (len(held) == 1) == (snapshotLayout == "flat"), "selectable: %v %v", held, err)
	// A different digest stops both paths after the cache check, before a VM boots.
	other := vmtest.Sha([]byte("other"))
	dir := filepath.Join(root, "snapshots")
	snapshot := filepath.Join(dir, "snapshot")
	err = vmtest.Snapshot(snapshot, other)
	c.Expect(err == nil, "snapshot: %v", err)
	_, err = r.BuildSnapshot(ctx, Build{Dir: dir, Image: vmtest.SweepTag, Digest: other, Log: discard()})
	key, _ := commandKey(errors.Unwrap(err))
	wantBuild := "image_cache_origin"
	if snapshotLayout == "flat" {
		wantBuild = "build_image_changed"
	}
	c.Expect(key == wantBuild, "build: %v", err)
	_, err = r.Start(ctx, Boot{Snapshot: snapshot, Log: discard()})
	key, _ = commandKey(errors.Unwrap(err))
	want := "image_cache_origin"
	if snapshotLayout == "flat" {
		want = "snapshot_image"
	}
	c.Expect(key == want, "boot: %v", err)
	loadedImages, err := r.LoadImage(ctx, path, nil)
	if err != nil {
		c.Expect(false, "reload: %v", err)
		return
	}
	artifact, err := captured(ctx, dir, manifest)
	c.Expect(err == nil, "capture: %v", err)
	capture, err := msb.OpenSnapshot(ctx, artifact)
	if err != nil {
		c.Expect(false, "open capture: %v", err)
		return
	}
	build := Build{Dir: dir, Log: discard(), Digest: loadedImages[0].ConfigDigest, Name: func(string) string { return "guildbotics-bbbbbbbbbbbbbbbb" }}
	_, err = r.placeSnapshot(ctx, build, capture)
	c.Expect(err == nil, "place after reload: %v", err)
}
