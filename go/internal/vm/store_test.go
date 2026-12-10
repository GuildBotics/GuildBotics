package vm

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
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

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// The runtime store is driven by a test binary run again per runtime home,
// the one its process is bound to, without booting a microVM.
func TestMain(m *testing.M) {
	roles := map[string]func() int{
		"doctor":        func() int { return checked(doctor) },
		"not-a-dir":     func() int { return checked(notADirectory) },
		"place-capture": func() int { return checked(placeCaptures) },
		"missing-image": func() int { return checked(missingImage) },
	}
	maps.Copy(roles, realDeviceRoles)
	basetest.Main(m, roles)
}

func missingImage(ctx context.Context, c *checks, home, root string) {
	r, err := Open(ctx, home, bundle)
	c.expect(err == nil, "placing: %v", err)
	dir := filepath.Join(root, "snapshots")
	c.expect(os.MkdirAll(dir, 0o700) == nil, "no directory")
	const missing = "local/missing-stack-fixture:1"
	_, err = r.BuildSnapshot(ctx, Build{
		Dir: dir, Image: missing, MemoryMiB: 512, CPUs: 1, Log: discard(),
		Name: func(string) string { return "unused" }, Output: func(string) {},
	})
	name, _ := key(err)
	c.expect(name == "build_start_failed" && strings.Contains(err.Error(), missing), "%v", err)
}

func TestASnapshotBuildCanReportAMissingLocalImageOnAWorker(t *testing.T) {
	t.Parallel()
	inRole(t, "missing-image")
}

// checks are the failures a role found.
type checks []string

func (c *checks) expect(ok bool, format string, args ...any) {
	if !ok {
		*c = append(*c, fmt.Sprintf(format, args...))
	}
}

// checked runs a role on the runtime home in MSB_HOME, under the root in
// its first argument, and tells its failures.
func checked(role func(ctx context.Context, c *checks, home, root string)) int {
	var c checks
	role(context.Background(), &c, os.Getenv("MSB_HOME"), os.Args[1])
	for _, failure := range c {
		fmt.Fprintln(os.Stderr, failure)
	}
	return min(len(c), 1)
}

// inRole runs role in a test binary whose runtime is under a new home.
func inRole(t *testing.T, role string) {
	t.Helper()
	root := t.TempDir()
	env := basetest.NewEnv(t)
	output, err := basetest.Command(t, role, env.With("MSB_HOME", filepath.Join(root, "msb")), root).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// key is the locale key of err, which a person reads, and its home.
func key(err error) (string, string) {
	failure, ok := errors.AsType[*Failure](err)
	if !ok {
		return fmt.Sprint(err), ""
	}
	home := ""
	if i := slices.Index(failure.Params, "home"); i >= 0 {
		home = failure.Params[i+1]
	}
	return strings.TrimPrefix(failure.Key, runtimeKeys), home
}

// bundle is the runtime's files as a build bundles them.
var bundle = fstest.MapFS{
	"msb":       {Data: []byte("bundled runtime"), Mode: 0o755},
	"libkrunfw": {Data: []byte("bundled runtime"), Mode: 0o755},
}

func doctor(ctx context.Context, c *checks, home, _ string) {
	_, err := Open(ctx, home, fstest.MapFS{})
	name, at := key(err)
	c.expect(name == "not_placed" && at == home, "a missing bundle: %v", err)
	_, err = Open(ctx, home, bundle)
	c.expect(err == nil, "placing: %v", err)
	_, err = Open(ctx, home, nil)
	c.expect(err == nil, "placed: %v", err)
	firmware := filepath.Join(home, "lib", libkrunfw())
	c.expect(os.Remove(firmware) == nil, "no firmware at %s", firmware)
	_, err = Open(ctx, home, bundle)
	_, missing := os.Stat(firmware)
	c.expect(err == nil && missing == nil, "repairing: %v %v", err, missing)
	version := filepath.Join(home, "version")
	c.expect(os.WriteFile(version, []byte("old-version"), 0o600) == nil, "no version file")
	_, err = Open(ctx, home, bundle)
	placed, _ := os.ReadFile(version)
	c.expect(err == nil && string(placed) == msb.SDKVersion(), "replacing an old version: %v %s", err, placed)
}

func notADirectory(ctx context.Context, c *checks, _, root string) {
	home := filepath.Join(root, "not-a-directory")
	c.expect(os.WriteFile(home, []byte("file"), 0o600) == nil, "no file")
	_, err := Open(ctx, home, bundle)
	name, at := key(err)
	c.expect(name == "not_placed" && at == home, "a file as the home: %v", err)
}

func TestDoctorPlacesThePinnedBundleAndRepairsMissingFiles(t *testing.T) {
	t.Parallel()
	inRole(t, "doctor")
}

func TestRuntimeInstallationErrorsNameTheTarget(t *testing.T) {
	t.Parallel()
	inRole(t, "not-a-dir")
}

const sweepTag = "test/sweep:dev"

// sha is the digest of data as image manifests name it.
func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// archived is a tar of files, name and content in turn.
func archived(files ...string) []byte {
	var buffer bytes.Buffer
	w := tar.NewWriter(&buffer)
	for i := 0; i < len(files); i += 2 {
		w.WriteHeader(&tar.Header{Name: files[i], Mode: 0o644, Size: int64(len(files[i+1])), Format: tar.FormatGNU})
		w.Write([]byte(files[i+1]))
	}
	w.Close()
	return buffer.Bytes()
}

// imageArchive writes at path a `docker save` archive of tag: a base layer
// every version shares and one of its own, whose diff ID it returns.
func imageArchive(path, tag, content string) (string, error) {
	layers := [][]byte{archived("base.txt", "shared base\n"), archived("version.txt", content)}
	ids := []string{sha(layers[0]), sha(layers[1])}
	config, err := json.Marshal(map[string]any{
		"architecture": runtime.GOARCH, "os": "linux", "config": map[string]any{"Cmd": []string{"/bin/sh"}},
		"rootfs": map[string]any{"type": "layers", "diff_ids": ids},
	})
	if err != nil {
		return "", err
	}
	configName := sha(config)[7:] + ".json"
	names := []string{ids[0][7:] + "/layer.tar", ids[1][7:] + "/layer.tar"}
	manifest, err := json.Marshal([]map[string]any{{"Config": configName, "RepoTags": []string{tag}, "Layers": names}})
	if err != nil {
		return "", err
	}
	data := archived("manifest.json", string(manifest), configName, string(config),
		names[0], string(layers[0]), names[1], string(layers[1]))
	return ids[1], os.WriteFile(path, data, 0o600)
}

// loaded is the manifest digest of the image the archive at path loads.
func loaded(ctx context.Context, r *Runtime, path string) (string, error) {
	images, err := r.LoadImage(ctx, path, nil)
	if err != nil {
		return "", err
	}
	detail, err := msb.Image.Inspect(ctx, images[0].Reference)
	if err != nil {
		return "", err
	}
	return detail.ManifestDigest(), nil
}

// snapshotAt writes at path a snapshot as the runtime writes one after a
// build, of the image whose manifest is manifest.
func snapshotAt(path, manifest string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(path, "upper.ext4"), make([]byte, 4096), 0o600); err != nil {
		return err
	}
	descriptor, err := json.Marshal(map[string]any{
		"schema": 1, "artifact": "snapshot", "scope": "disk", "created_at": "2026-11-12T00:00:00Z", "parent": nil,
		"image":          map[string]any{"ref": sweepTag, "manifest_digest": manifest},
		"source_sandbox": nil,
		"state": map[string]any{"kind": "file", "format": "raw", "fstype": "ext4",
			"upper": map[string]any{"file": "upper.ext4", "size_bytes": 4096, "integrity": nil}},
		"labels": map[string]any{}, "extensions": map[string]any{}, "requires": []any{},
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(path, "snapshot.json"), descriptor, 0o600)
}

// captured is what a capture into dir leaves: the snapshot in a group
// directory of the runtime's, under the capture directory, indexed there.
func captured(ctx context.Context, dir, manifest string) (string, error) {
	group := filepath.Join(dir, captureDir, "guildbotics-build-fixture")
	artifact := filepath.Join(group, "snap_fixture")
	err := snapshotAt(artifact, manifest)
	if err == nil {
		err = os.WriteFile(filepath.Join(group, "group.json"), []byte(`{"schema":"microsandbox.snapshot-group/1","head":null}`), 0o600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(group, ".group.lock"), nil, 0o600)
	}
	if err == nil {
		_, err = msb.Snapshot.Reindex(ctx, filepath.Dir(group))
	}
	return artifact, err
}

// rows are the paths of the snapshots the runtime's index names.
func rows(ctx context.Context) ([]string, error) {
	handles, err := msb.Snapshot.List(ctx)
	paths := make([]string, len(handles))
	for i, handle := range handles {
		paths[i] = handle.Reference()
	}
	return paths, err
}

// layer is whether the runtime holds the layer whose diff ID is id.
func layer(home, id string) bool {
	_, err := os.Stat(filepath.Join(home, "cache", "layers", strings.ReplaceAll(id, ":", "_")+".erofs"))
	return !errors.Is(err, fs.ErrNotExist)
}

func placeCaptures(ctx context.Context, c *checks, home, root string) {
	r := &Runtime{home: home}
	dir := filepath.Join(root, "workspace", "snapshots")
	const name = "guildbotics-bbbbbbbbbbbbbbbb"
	first, err := imageArchive(filepath.Join(root, "v1.tar"), sweepTag, "one\n")
	c.expect(err == nil, "%v", err)
	manifests := make([]string, 2)
	for i, archive := range []string{"v1.tar", "v2.tar"} {
		if i > 0 {
			_, err = imageArchive(filepath.Join(root, archive), sweepTag, "two\n")
			c.expect(err == nil, "%v", err)
		}
		manifests[i], err = loaded(ctx, r, filepath.Join(root, archive))
		c.expect(err == nil, "loading %s: %v", archive, err)
	}
	if len(*c) > 0 {
		return
	}
	for i, manifest := range manifests {
		artifact, err := captured(ctx, dir, manifest)
		indexed, _ := rows(ctx)
		c.expect(err == nil && len(indexed) == 1+i, "capture %d: %v %v", i, indexed, err)
		path, err := placeSnapshot(ctx, discard(), dir, name, artifact)
		c.expect(err == nil && path == filepath.Join(dir, name), "placing %d: %s %v", i, path, err)
		_, err = os.Lstat(filepath.Join(dir, captureDir))
		c.expect(errors.Is(err, fs.ErrNotExist), "capture %d stays: %v", i, err)
		// The index names the snapshot, and no longer the capture.
		canonical, _ := base.Canonicalize(path)
		indexed, err = rows(ctx)
		c.expect(err == nil && slices.Equal(indexed, []string{canonical}), "placed %d: %v %v", i, indexed, err)
		image, err := r.SnapshotImage(ctx, path)
		c.expect(err == nil && image == manifest, "placed %d on %s %v", i, image, err)
		// An image only the snapshot names stays while it is there. That it
		// goes once replaced needs loads to register their digests.
		err = r.SweepImages(ctx, []string{dir})
		c.expect(err == nil && (i > 0 || layer(home, first)), "sweep %d: %v", i, err)
		if i == 0 {
			// One the runtime cannot read is replaced all the same.
			c.expect(os.Remove(filepath.Join(path, "snapshot.json")) == nil, "no descriptor")
		}
	}
	c.expect(r.RemoveSnapshot(ctx, filepath.Join(dir, name)) == nil, "removing")
	indexed, err := rows(ctx)
	c.expect(err == nil && len(indexed) == 0, "rows left: %v %v", indexed, err)
}

func TestACaptureBecomesTheRecipesSnapshotAndReplacesTheOneThere(t *testing.T) {
	t.Parallel()
	inRole(t, "place-capture")
}
