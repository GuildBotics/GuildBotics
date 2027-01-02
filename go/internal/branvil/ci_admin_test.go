package branvil_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/runner/ci"
)

// loadEnded is the image operation once it has ended.
func loadEnded(w *branviltest.World) branviltest.J {
	w.T.Helper()
	var operation branviltest.J
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if operation = w.OK("/admin/ci", w.Owner).At("operation"); operation.S("state") != "running" || time.Now().After(deadline) {
			return operation
		}
	}
}

// imageFiles are the files of the Hub's image directory by name.
func imageFiles(t *testing.T, data string) map[string]string {
	t.Helper()
	dir := filepath.Join(data, "ci", "images")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(content)
	}
	return files
}

// An archive for the Hub's CPU is loaded from the Hub's own copy. One that
// fails its inspection changes neither the catalog nor the source, is not
// loaded, and leaves no copy; what an interrupted load left goes too.
func TestOnlyAnInspectedCopyIsCatalogedAndLoaded(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	loads := make(chan string, 2)
	w.Service.SetHubRunner(branvil.HubRunner{Execute: func(_ context.Context, op branvil.RunnerOperation) (branvil.RunnerResult, error) {
		if op.Action == "load" {
			loads <- op.Target
		}
		return branvil.RunnerResult{}, nil
	}})
	dir := filepath.Join(w.Data, "ci", "images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".tmp1"), []byte("interrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := branviltest.DockerArchive(t, ci.Architecture(), "1")
	content, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	w.Want(http.StatusAccepted, "POST", "/admin/ci/images/load", w.Owner, map[string]any{"path": archive})
	if operation := loadEnded(w); operation.S("state") != "succeeded" || len(loads) != 1 {
		t.Fatalf("operation %v, loads %d", operation, len(loads))
	}
	target := <-loads
	if copied, err := os.ReadFile(target); err != nil || filepath.Dir(target) != dir || !bytes.Equal(copied, content) {
		t.Errorf("loaded %s: %v", target, err)
	}
	before := imageFiles(t, w.Data)
	if len(before) != 2 {
		t.Errorf("image files %d", len(before))
	}

	refused := branviltest.DockerArchive(t, "riscv64", "1")
	content, err = os.ReadFile(refused)
	if err != nil {
		t.Fatal(err)
	}
	w.Want(http.StatusAccepted, "POST", "/admin/ci/images/load", w.Owner, map[string]any{"path": refused})
	if operation := loadEnded(w); operation.S("state") != "failed" || len(loads) != 0 {
		t.Errorf("operation %v, loads %d", operation, len(loads))
	}
	if after := imageFiles(t, w.Data); len(after) != len(before) || after["catalog.json"] != before["catalog.json"] {
		t.Errorf("image files changed: %d, then %d", len(before), len(after))
	}
	if source, err := os.ReadFile(refused); err != nil || !bytes.Equal(source, content) {
		t.Errorf("the source changed: %v", err)
	}
}

// An inspected archive is registered before it is loaded, so a load that
// fails leaves the new version registered in place of the old one, and
// adding the old archive again brings the old one back.
func TestAFailedLoadLeavesTheNewVersionRegistered(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	var fail atomic.Bool
	w.Service.SetHubRunner(branvil.HubRunner{Execute: func(_ context.Context, op branvil.RunnerOperation) (branvil.RunnerResult, error) {
		if op.Action == "load" && fail.Load() {
			return branvil.RunnerResult{}, errors.New("load failed")
		}
		return branvil.RunnerResult{}, nil
	}})
	previous, next := branviltest.DockerArchive(t, ci.Architecture(), "1"), branviltest.DockerArchive(t, ci.Architecture(), "2")
	for _, step := range []struct {
		archive, state string
	}{{previous, "succeeded"}, {next, "failed"}, {previous, "succeeded"}} {
		fail.Store(step.state == "failed")
		w.Want(http.StatusAccepted, "POST", "/admin/ci/images/load", w.Owner, map[string]any{"path": step.archive})
		if operation := loadEnded(w); operation.S("state") != step.state {
			t.Fatalf("operation %v, want %s", operation, step.state)
		}
		content, err := os.ReadFile(step.archive)
		if err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("%x", sha256.Sum256(content))
		catalog, err := cifile.ListImages(w.Data)
		if err != nil || len(catalog) != 1 || catalog[0].ID != id {
			t.Fatalf("catalog %v, want only %s: %v", catalog, id, err)
		}
		if files := imageFiles(t, w.Data); len(files) != 2 || files[id+".tar"] != string(content) {
			t.Errorf("%d image files, want the catalog and %s.tar", len(files), id)
		}
	}
}

// Stopping the service ends a copy in progress and removes what it wrote.
func TestStoppingTheServiceEndsALoadAndItsCopy(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	archive := filepath.Join(w.Dir, "endless.tar")
	file, err := os.Create(archive)
	if err == nil {
		// Sparse, and longer than any copy the stop leaves time for.
		err = errors.Join(file.Truncate(1<<40), file.Close())
	}
	if err != nil {
		t.Fatal(err)
	}
	v := w.Want(http.StatusAccepted, "POST", "/admin/ci/images/load", w.Owner, map[string]any{"path": archive})
	if v.S("operation", "state") != "running" {
		t.Fatalf("operation %v", v.At("operation"))
	}
	w.Want(http.StatusConflict, "POST", "/admin/ci/images/pull", w.Owner, map[string]any{"reference": branviltest.RunnerImage})
	w.Restart()
	entries, err := os.ReadDir(filepath.Join(w.Data, "ci", "images"))
	if err != nil && !os.IsNotExist(err) || len(entries) != 0 {
		t.Errorf("the ended load left %v, %v", entries, err)
	}
}

// The file a load was accepted for is the one it copies, whatever the name
// turns into meanwhile: the name alternates between an archive and a link to
// another one, which must never be stored.
func TestALoadCopiesTheFileItWasAcceptedFor(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	w := branviltest.NewWorld(t, nil)
	w.Service.SetHubRunner(branvil.HubRunner{Execute: func(context.Context, branvil.RunnerOperation) (branvil.RunnerResult, error) {
		return branvil.RunnerResult{}, nil
	}})
	given, architecture := branviltest.ForeignArchive(t)
	other := branviltest.DockerArchive(t, architecture, "2")
	want, err := cifile.InspectImages(given)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path, next := filepath.Join(dir, "image.tar"), filepath.Join(dir, "next")
	place := func(create func(string, string) error, source string) {
		if err := create(source, next); err != nil {
			t.Error(err)
		} else if err := os.Rename(next, path); err != nil {
			t.Error(err)
		}
	}
	place(os.Link, given)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				place(os.Symlink, other)
				place(os.Link, given)
			}
		}
	}()
	defer func() { close(stop); <-stopped }()
	for accepted, tries := 0, 0; accepted < 30; tries++ {
		if tries == 2000 {
			t.Fatalf("only %d loads were accepted", accepted)
		}
		if status, _ := w.Post("/admin/ci/images/load", w.Owner, map[string]any{"path": path}); status != http.StatusAccepted {
			continue
		}
		accepted++
		if operation := loadEnded(w); operation.S("state") != "succeeded" {
			t.Fatalf("operation %v", operation)
		}
		catalog, err := cifile.ListImages(w.Data)
		if err != nil || len(catalog) != 1 || !slices.Equal(catalog[0].Images, want) {
			t.Fatalf("load %d stored another file: %v %v", accepted, catalog, err)
		}
	}
}

// An archive for the other CPU goes into the Hub's catalog for that CPU's
// runners; the Hub's own image cache is never touched.
func TestForeignArchiveIsStoredWithoutTouchingTheExecutor(t *testing.T) {
	t.Parallel()
	cache := filepath.Join(t.TempDir(), "cache")
	w := branviltest.NewWorld(t, func(data string) {
		text := "[runner]\ndata_dir = " + strconv.Quote(cache) + "\n"
		if err := os.WriteFile(filepath.Join(data, "config.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	archive, architecture := branviltest.ForeignArchive(t)
	w.Want(http.StatusAccepted, "POST", "/admin/ci/images/load", w.Owner, map[string]any{"path": archive})
	operation := loadEnded(w)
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
