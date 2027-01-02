package api_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"guildbotics/go/internal/server/servertest"
)

// built is a build of the screens.
func built(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for path, text := range map[string]string{"index.html": "main", "quick.html": "quick", "assets/app.js": "js"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTheMainPageAnswersItsOwnPaths(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true, UI: built(t)})
	for _, path := range []string{
		"/",
		"/workspaces/acme/task-flow",
		"/workspaces/acme/repos/demo/tickets/1",
		"/workspaces/acme/repos/demo/pulls/2",
		"/workspaces/acme/commands",
		"/notes",
		"/workspaces/acme/notes",
		"/enter",
	} {
		response := f.Do(t, f.Request(t, "GET", path, nil))
		if response.Status != http.StatusOK || string(response.Body) != "main" ||
			response.Header.Get("Cache-Control") != "no-cache" || response.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s: %d %q %v", path, response.Status, response.Body, response.Header)
		}
	}
	response := f.Do(t, f.Request(t, "GET", "/assets/app.js", nil))
	if response.Status != http.StatusOK || string(response.Body) != "js" || response.Header.Get("Content-Type") != "text/javascript; charset=utf-8" {
		t.Errorf("asset: %d %q %v", response.Status, response.Body, response.Header)
	}
}

func TestOnlyThePagesAndTheirAssetsAreServed(t *testing.T) {
	t.Parallel()
	dir := built(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.js"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(outside, "secret.js"), filepath.Join(dir, "assets", "linked.js")); err != nil {
			t.Fatal(err)
		}
	}
	f := servertest.New(t, servertest.Options{NoWorkspace: true, UI: dir})
	paths := []string{
		"/quick.html",
		"/unregistered",
		"/assets/../index.html",
		"/assets/%2E%2E/index.html",
		"/assets/linked.js",
		"/assets/missing.js",
	}
	// Each of these leads to a file the page may have, so only the refusal of
	// the name itself answers 404: the names of a share and of a climb joined to
	// the assets, a drive's relative name, which NTFS reads below the assets as
	// a stream of the file C, and a drive's absolute name opened as it is.
	// Elsewhere the routing cleans such a path first.
	if runtime.GOOS == "windows" {
		assets := filepath.Join(dir, "assets")
		share := filepath.Join(assets, "host", "share")
		if err := os.MkdirAll(share, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{filepath.Join(share, "app.js"), assets + `\C:app.js`} {
			if err := os.WriteFile(file, []byte("js"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, path := range []string{`\\host\share\app.js`, `..\assets\app.js`, `C:app.js`, filepath.Join(assets, "app.js")} {
			paths = append(paths, "/assets/"+url.PathEscape(path))
		}
	}
	for _, path := range paths {
		if response := f.Do(t, f.Request(t, "GET", path, nil)); response.Status != http.StatusNotFound || len(response.Body) != 0 {
			t.Errorf("%s: %d %q", path, response.Status, response.Body)
		}
	}
}

func TestUnbuiltScreensSaySo(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true, UI: filepath.Join(t.TempDir(), "missing")})
	response := f.Do(t, f.Request(t, "GET", "/", nil))
	if response.Status != http.StatusServiceUnavailable || !strings.Contains(string(response.Body), "are not built") {
		t.Errorf("%d %s", response.Status, response.Body)
	}
}
