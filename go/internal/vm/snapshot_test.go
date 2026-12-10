package vm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestASnapshotBootsOnlyOnItsOneRawLayer(t *testing.T) {
	t.Parallel()
	const layer = "layer_0123456789abcdef0123456789abcdef"
	manifest := func(backing string) string {
		return `{"format_version":1,"image":{"reference":"node:24.22.1-bookworm","manifest_digest":"sha256:aa"},
			"root_disk":{"layout":"managed"},"state":{"kind":"file","disk_format":"raw","filesystem":"ext4",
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
