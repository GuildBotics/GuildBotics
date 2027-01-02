package client

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
)

func TestCleanupRemovesOnlyThisExecutablesOldImages(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "client.exe")
	for _, name := range []string{"client.exe", "client.exe.old-first", "client.exe.old-second", "other.exe.old-one", "user.tmp"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "client.exe.old-directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cleanupOld(exe); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"client.exe.old-first", "client.exe.old-second"} {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			t.Errorf("%s stayed", name)
		}
	}
	for _, name := range []string{"client.exe", "other.exe.old-one", "user.tmp", "client.exe.old-directory"} {
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			t.Errorf("%s went: %v", name, err)
		}
	}
}

// The native executable can only request its own target.
func TestUnsupportedUpdateTarget(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Error(r.URL.Path)
		}
		fmt.Fprint(w, `{"version":"new"}`)
	}))
	defer hub.Close()
	owner := &OwnerClient{http: hub.Client(), origin: hub.URL, language: "ja"}
	if _, err := prepareAt(t.Context(), owner, filepath.Join(t.TempDir(), "client"), "old", "unsupported", Environment{}, nil); err == nil ||
		err.Error() != base.T("ja", "cli.server.update_unsupported") {
		t.Fatal(err)
	}
}
