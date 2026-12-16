package branviltest

import (
	"archive/tar"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/runner/ci"
)

// ForeignArchive is a docker-save archive of test/image:dev for the CPU
// this machine is not.
func ForeignArchive(t *testing.T) (path, architecture string) {
	t.Helper()
	architecture = "arm64"
	if ci.Architecture() == "arm64" {
		architecture = "amd64"
	}
	return DockerArchive(t, architecture, "1"), architecture
}

// DockerArchive is a docker-save archive of test/image:dev for
// architecture, without layers, its configuration differing by version.
func DockerArchive(t *testing.T, architecture, version string) string {
	t.Helper()
	files := map[string]any{
		"manifest.json": []map[string]any{{"Config": "config.json", "RepoTags": []string{"test/image:dev"}, "Layers": []string{}}},
		"config.json": map[string]any{"architecture": architecture, "os": "linux", "version": version,
			"rootfs": map[string]any{"type": "layers", "diff_ids": []string{}}, "config": map[string]any{}},
	}
	path := filepath.Join(t.TempDir(), "image.tar")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	w := tar.NewWriter(out)
	for _, name := range []string{"manifest.json", "config.json"} {
		data, err := json.Marshal(files[name])
		if err == nil {
			err = w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))})
		}
		if err == nil {
			_, err = w.Write(data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}
