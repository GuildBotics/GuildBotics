package vm

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSnapshotOverlayReferencesTheRawLayerWithoutCopyingIt(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS clones raw disks directly")
	}
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "snapshot", "layers", "layer.raw")
	path := filepath.Join(dir, "clones", "guest"+cloneSuffix)
	for _, file := range []string{base, path} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const size = 1 << 20
	if err := os.WriteFile(base, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cloneFile(base, path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	be := binary.BigEndian
	if len(data) >= size || string(data[:4]) != "QFI\xfb" || be.Uint64(data[24:]) != size {
		t.Fatalf("expected a metadata-only qcow2 overlay, got %d bytes", len(data))
	}
	offset, length := be.Uint64(data[8:]), be.Uint32(data[16:])
	backing := string(data[offset : offset+uint64(length)])
	if filepath.Join(filepath.Dir(path), backing) != base {
		t.Fatalf("unexpected backing path %q", backing)
	}
}

func TestASnapshotBootsOnlyOnItsOneRawLayer(t *testing.T) {
	t.Parallel()
	const layer = "layer_0123456789abcdef0123456789abcdef"
	manifest := func(backing string) string {
		return `{"format_version":1,"image":{"reference":"node:24.22.1-bookworm","manifest_digest":"sha256:aa"},
			"root_disk":{"layout":"` + snapshotLayout + `"},"state":{"kind":"file","disk_format":"raw","filesystem":"ext4",
			"virtual_size":1,"head":"` + layer + `","layers":[{"layer_id":"` + layer + `","format":"raw",
			"virtual_size":1,"backing":` + backing + `,"payload":{}}]}}`
	}
	for _, c := range []struct {
		backing string
		want    string
	}{{"null", ""}, {`"layer_00000000000000000000000000000000"`, "intelligences.agent_environment.runtime.snapshot_layers"}} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "snapshot.json"), []byte(manifest(c.backing)), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := readRoot(dir)
		key := ""
		if failure, ok := errors.AsType[*Failure](err); ok {
			key = failure.Key
		} else if err != nil {
			t.Fatal(err)
		}
		if key != c.want {
			t.Fatalf("backing %s: %v", c.backing, err)
		}
		want := root{image: "node:24.22.1-bookworm", digest: "sha256:aa",
			disk: filepath.Join(dir, "layers", layer+".raw"), fstype: "ext4"}
		if err == nil && got != want {
			t.Errorf("%+v", got)
		}
	}
}
