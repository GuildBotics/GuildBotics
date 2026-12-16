package branvil_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/cifile"
)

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
	archive, architecture := branviltest.ForeignArchive(t)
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
	runner := branviltest.NewRunner(w, "runner1")
	images := w.OK("/runner/images?architecture="+architecture, runner.Token)
	if len(images.Items()) != 1 || images.S(0, "images", 0, "architecture") != architecture || images.S(0, "images", 0, "reference") != "test/image:dev" {
		t.Fatalf("runner catalog: %v", images)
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
