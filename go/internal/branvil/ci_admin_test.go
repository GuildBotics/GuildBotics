package branvil_test

import (
	"archive/tar"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/runner/ci"
)

// foreignArchive is a docker-save archive of test/image:dev for the CPU
// this machine is not.
func foreignArchive(t *testing.T) (path, architecture string) {
	t.Helper()
	architecture = "arm64"
	if ci.Architecture() == "arm64" {
		architecture = "amd64"
	}
	return dockerArchive(t, architecture, "1"), architecture
}

// dockerArchive is a docker-save archive of test/image:dev for
// architecture, without layers, its configuration differing by version.
func dockerArchive(t *testing.T, architecture, version string) string {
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

// An archive for the other CPU goes into the Hub's catalog for that CPU's
// runners; the Hub's own image cache is never touched.
func TestForeignArchiveIsStoredWithoutTouchingTheExecutor(t *testing.T) {
	t.Parallel()
	cache := filepath.Join(t.TempDir(), "cache")
	w := branviltest.NewWorld(t, func(data string) {
		text := "[ci.microsandbox]\nhome = " + strconv.Quote(cache) + "\n"
		if err := os.WriteFile(filepath.Join(data, "config.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	archive, architecture := foreignArchive(t)
	w.Want(http.StatusAccepted, "POST", "/admin/ci/images/load", w.Owner, map[string]any{"path": archive})
	var operation branviltest.J
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if operation = w.OK("/admin/ci", w.Owner).At("operation"); operation.S("state") != "running" || time.Now().After(deadline) {
			break
		}
	}
	if operation.S("state") != "succeeded" || operation.S("kind") != "load" || operation.S("target") != archive ||
		operation.S("loaded", 0, "reference") != "test/image:dev" {
		t.Fatalf("operation %v", operation)
	}
	catalog, err := cifile.ListImages(w.Data)
	if err != nil || len(catalog) != 1 || catalog[0].Images[0].Architecture != architecture {
		t.Errorf("catalog %v %v", catalog, err)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Errorf("the executor's home was touched: %v", err)
	}
	// What the load is refused for is said before anything starts.
	status, body := w.Post("/admin/ci/images/load", w.Owner, map[string]any{"path": "relative.tar"})
	branviltest.WantError(t, status, body, http.StatusBadRequest, "invalid", "a relative path")
	status, body = w.Post("/admin/ci/images/load", w.Rowan, map[string]any{"path": archive})
	branviltest.WantError(t, status, body, http.StatusForbidden, "forbidden", "an agent")
}
