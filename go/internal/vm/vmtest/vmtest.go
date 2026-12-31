// Package vmtest drives the microVM runtime's store in tests: a test binary
// re-run per runtime home, the one its process is bound to, with images and
// snapshots written here, without booting a microVM.
package vmtest

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"guildbotics/go/internal/base/basetest"

	"github.com/google/go-containerregistry/pkg/name"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// SweepTag is the tag the images and snapshots written here are of.
const SweepTag = "test/sweep:dev"

// Bundle is the runtime's files as a build bundles them.
var Bundle = fstest.MapFS{
	"msb":       {Data: []byte("bundled runtime"), Mode: 0o755},
	"libkrunfw": {Data: []byte("bundled runtime"), Mode: 0o755},
}

// Checks are the failures a role found.
type Checks []string

// Expect records the failure format tells unless ok.
func (c *Checks) Expect(ok bool, format string, args ...any) {
	if !ok {
		*c = append(*c, fmt.Sprintf(format, args...))
	}
}

// Checked runs a role on the runtime home in MSB_HOME, under the root in
// its first argument, and tells its failures.
func Checked(role func(ctx context.Context, c *Checks, home, root string)) int {
	var c Checks
	role(context.Background(), &c, os.Getenv("MSB_HOME"), os.Args[1])
	for _, failure := range c {
		fmt.Fprintln(os.Stderr, failure)
	}
	return min(len(c), 1)
}

// InRole runs role in a test binary whose runtime is under a new home.
func InRole(t *testing.T, role string) {
	t.Helper()
	root := t.TempDir()
	env := basetest.NewEnv(t)
	output, err := basetest.Command(t, role, env.With("MSB_HOME", filepath.Join(root, "msb")), root).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// Sha is the digest of data as image manifests name it.
func Sha(data []byte) string {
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

// BaseLayer is the diff ID of the layer every image written here shares.
func BaseLayer() string { return Sha(archived("base.txt", "shared base\n")) }

// ImageArchive writes at path a `docker save` archive of tag: a base layer
// every version shares and one of its own, whose diff ID it returns.
func ImageArchive(path, tag, content string) (string, error) {
	layers := [][]byte{archived("base.txt", "shared base\n"), archived("version.txt", content)}
	ids := []string{Sha(layers[0]), Sha(layers[1])}
	config, err := json.Marshal(map[string]any{
		"architecture": runtime.GOARCH, "os": "linux", "config": map[string]any{"Cmd": []string{"/bin/sh"}},
		"rootfs": map[string]any{"type": "layers", "diff_ids": ids},
	})
	if err != nil {
		return "", err
	}
	configName := Sha(config)[7:] + ".json"
	names := []string{ids[0][7:] + "/layer.tar", ids[1][7:] + "/layer.tar"}
	manifest, err := json.Marshal([]map[string]any{{"Config": configName, "RepoTags": []string{tag}, "Layers": names}})
	if err != nil {
		return "", err
	}
	data := archived("manifest.json", string(manifest), configName, string(config),
		names[0], string(layers[0]), names[1], string(layers[1]))
	return ids[1], os.WriteFile(path, data, 0o600)
}

// Snapshot writes at path a snapshot as the runtime writes one after a
// build, of the image whose manifest is manifest.
func Snapshot(path, manifest string) error {
	return SnapshotOn(path, SweepTag, manifest)
}

// SnapshotOn records the source reference used by the snapshot.
func SnapshotOn(path, reference, manifest string) error {
	const layer = "layer_0123456789abcdef0123456789abcdef"
	layers := filepath.Join(path, "layers")
	if err := os.MkdirAll(layers, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(layers, layer+".raw"), make([]byte, 4096), 0o600); err != nil {
		return err
	}
	layout := "flat"
	if runtime.GOOS == "darwin" {
		layout = "managed"
	}
	descriptor, err := json.Marshal(map[string]any{
		"schema": "microsandbox.snapshot/1", "scope": "file", "snapshot_id": "snap_" + Sha([]byte(path))[7:39], "parent": nil,
		"capture":   map[string]any{"consistency": "crash-consistent", "created_at": "2026-11-12T00:00:00Z", "source_checkpoint": nil, "source_lineage": "build"},
		"image":     map[string]any{"reference": reference, "manifest_digest": manifest},
		"root_disk": map[string]string{"layout": layout},
		"state": map[string]any{"kind": "file", "disk_format": "raw", "filesystem": "ext4", "head": layer, "virtual_size": 4096,
			"layers": []any{map[string]any{"layer_id": layer, "format": "raw", "virtual_size": 4096, "backing": nil, "payload": map[string]any{"file_kind": "regular", "integrity": nil}}}},
		"extensions": map[string]any{}, "requires": []any{},
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(path, "snapshot.json"), descriptor, 0o600)
}

// Reindex has the runtime index the snapshots in dir.
func Reindex(ctx context.Context, dir string) error {
	_, err := msb.ReindexSnapshots(ctx, dir)
	return err
}

// Rows are the paths of the snapshots the runtime's index names.
func Rows(ctx context.Context) ([]string, error) {
	handles, err := msb.ListSnapshots(ctx)
	paths := make([]string, len(handles))
	for i, handle := range handles {
		paths[i] = handle.Reference()
	}
	return paths, err
}

// Layer is whether the runtime holds the layer whose diff ID is id.
func Layer(home, id string) bool {
	_, err := os.Stat(filepath.Join(home, "cache", "layers", strings.ReplaceAll(id, ":", "_")+".erofs"))
	return !errors.Is(err, fs.ErrNotExist)
}

// Manifest is the manifest digest of the image the runtime holds as
// reference.
func Manifest(ctx context.Context, reference string) (string, error) {
	detail, err := msb.Image.Inspect(ctx, reference)
	if err != nil {
		return "", err
	}
	return detail.ManifestDigest(), nil
}

// Untag removes the runtime's reference.
func Untag(ctx context.Context, reference string) error {
	return msb.Image.Remove(ctx, reference, false)
}

// Images are the runtime's references and the manifest each is on.
func Images(ctx context.Context) (map[string]string, error) {
	images, err := msb.Image.List(ctx)
	held := map[string]string{}
	for _, image := range images {
		held[image.Reference()] = image.ManifestDigest()
	}
	return held, err
}

// Held are the images the runtime holds by name, not by digest: a
// reference and its manifest digest in turn, sorted.
func Held(ctx context.Context) ([]string, error) {
	images, err := msb.Image.List(ctx)
	var held [][2]string
	for _, image := range images {
		if !strings.Contains(image.Reference(), "@sha256:") {
			held = append(held, [2]string{image.Reference(), image.ManifestDigest()})
		}
	}
	slices.SortFunc(held, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	var flat []string
	for _, h := range held {
		flat = append(flat, h[0], h[1])
	}
	return flat, err
}

// SandboxReference writes the runtime's record that a running microVM
// boots the image whose manifest is manifest, without booting it; ""
// removes the record.
func SandboxReference(home, manifest string) error {
	// Release unreferenced SDK contexts before the fixture's connection
	// closes. The runtime must keep the same WAL index for the next sweep.
	runtime.GC()
	const script = `
import os
import sqlite3
import sys

with sqlite3.connect(sys.argv[1]) as db:
    db.execute("PRAGMA foreign_keys = ON")
    if sys.argv[2]:
        sandbox = db.execute(
            "INSERT INTO sandbox (name, config, status, ephemeral) VALUES (?, ?, ?, ?)",
            ("image-sweep-fixture", "{}", "Running", False),
        ).lastrowid
        manifest, = db.execute(
            "SELECT id FROM manifest WHERE digest = ?", (sys.argv[2],)
        ).fetchone()
        db.execute(
            "INSERT INTO sandbox_rootfs (sandbox_id, manifest_id, mode, root_disk_kind) VALUES (?, ?, ?, ?)",
            (sandbox, manifest, "erofs", "managed"),
        )
    else:
        db.execute("DELETE FROM sandbox WHERE name = ?", ("image-sweep-fixture",))
shm = sys.argv[1] + "-shm"
before = os.stat(shm)
db.close()
if not os.path.samestat(before, os.stat(shm)):
    raise RuntimeError("the catalog WAL index changed before the next sweep")
`
	// Python on Windows installs no python3.
	python := "python3"
	if runtime.GOOS == "windows" {
		python = "python"
	}
	output, err := exec.Command(python, "-I", "-S", "-c", script, filepath.Join(home, "db", "msb.db"), manifest).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, output)
	}
	return nil
}

// RunnerLeftovers are the microVMs labelled for runner and the job volumes
// named for it that the runtime still holds.
func RunnerLeftovers(ctx context.Context, runner string) ([]string, error) {
	page, err := msb.ListSandboxesWith(ctx, msb.WithListLabels(map[string]string{"branvil.runner": runner}))
	if err != nil {
		return nil, err
	}
	var left []string
	for _, sandbox := range page.Sandboxes {
		left = append(left, fmt.Sprint(sandbox))
	}
	volumes, err := msb.ListVolumes(ctx)
	for _, volume := range volumes {
		if strings.HasPrefix(volume.Name(), "bv-tmp-"+runner+"-") || strings.HasPrefix(volume.Name(), "bv-work-"+runner+"-") {
			left = append(left, volume.Name())
		}
	}
	return left, err
}

// LegacyCache reproduces a manifest written before the SDK recorded pull_auth.
func LegacyCache(home, reference string) error {
	ref, err := name.ParseReference(reference)
	if err != nil {
		return err
	}
	canonical := strings.TrimPrefix(ref.Name(), "index.")
	path := filepath.Join(home, "cache", "manifests", strings.TrimPrefix(Sha([]byte(canonical)), "sha256:")+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]jsontext.Value
	if err = json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if string(fields["pull_auth"]) != `"local_archive"` {
		return fmt.Errorf("archive origin: %s", fields["pull_auth"])
	}
	delete(fields, "pull_auth")
	data, err = json.Marshal(fields)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}
