//go:build amd64

package client

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
)

type refusedTransport struct{ t *testing.T }

func (r refusedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.t.Errorf("requested %s before the storage was secure", req.URL)
	return nil, errors.New("refused")
}

// storageMachine is a Linux runner machine whose home and GuildBotics root
// are both writable by group, as an old install under umask 0002 left them.
// They sit right under /tmp, sticky and owned by root, so that no private
// ancestor such as a 0700 TMPDIR hides them from the rule.
func storageMachine(t *testing.T) (m Machine, home, root string) {
	temp, err := os.MkdirTemp("/tmp", "guildbotics-storage-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(temp) })
	if temp, err = filepath.EvalSymlinks(temp); err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(temp, "home")
	root = filepath.Join(home, ".guildbotics")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for dir, perm := range map[string]fs.FileMode{temp: 0o755, home: 0o775, root: 0o775} {
		if err := os.Chmod(dir, perm); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{"HOME": home, base.HomeEnv: root, protocol.PortEnv: "7878", "LANGUAGE": "en"}
	m = Machine{
		Env:       Environment{Lookup: func(name string) (string, bool) { value, ok := env[name]; return value, ok }},
		LookPath:  func(string) (string, error) { return "", errors.New("absent") },
		Transport: refusedTransport{t},
	}
	return m, home, root
}

func permissions(t *testing.T, path string) fs.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestJoinSecuresGuildBoticsStorageAndStopsAtAnotherUnsafeDirectory(t *testing.T) {
	m, home, root := storageMachine(t)
	kvm := func() error { return nil }
	unsafe := base.T("en", "cli.server.runner_storage_unprotected", "path", home)
	// The home is not GuildBotics's to change: nothing starts, and the root
	// below it is left for the next attempt.
	m.LookPath = func(name string) (string, error) {
		t.Fatalf("looked up %s before the storage was secure", name)
		return "", nil
	}
	if err := join(t.Context(), m, kvm, "bvt_fixture"); err == nil || err.Error() != unsafe {
		t.Fatal(err)
	}
	if permissions(t, home) != 0o775 {
		t.Fatalf("home %o", permissions(t, home))
	}
	// With the home fixed, the join secures its own root and goes on to the
	// service manager.
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	m.LookPath = func(string) (string, error) { return "", errors.New("absent") }
	if err := join(t.Context(), m, kvm, "bvt_fixture"); err == nil || err.Error() != serviceError("en").Error() {
		t.Fatal(err)
	}
	if permissions(t, root) != 0o755 || permissions(t, filepath.Join(root, "runner"))&0o022 != 0 {
		t.Fatalf("root %o, runner %o", permissions(t, root), permissions(t, filepath.Join(root, "runner")))
	}
}

// Storage that cannot be prepared stops the join with the path, the
// system's reason and what to check, rather than the bare system error.
func TestJoinExplainsStorageItCannotPrepare(t *testing.T) {
	m, home, root := storageMachine(t)
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	storage := filepath.Join(root, "runner")
	if err := os.WriteFile(storage, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m.LookPath = func(name string) (string, error) {
		t.Fatalf("looked up %s before the storage was prepared", name)
		return "", nil
	}
	failed := base.T("en", "cli.server.runner_storage_failed", "path", storage, "reason", "not a directory")
	if err := join(t.Context(), m, func() error { return nil }, "bvt_fixture"); err == nil || err.Error() != failed {
		t.Fatal(err)
	}
}

func TestJoinedRunnerStopsWithHowToFixUnsafeStorage(t *testing.T) {
	m, home, _ := storageMachine(t)
	code, err := ServeRunner(t.Context(), runner.Options{Token: "fixture"}, m)
	if unsafe := base.T("en", "cli.server.runner_storage_unprotected", "path", home); code != 1 || err == nil || err.Error() != unsafe {
		t.Fatal(code, err)
	}
}

func TestRunnerRejectsUnsafeStorage(t *testing.T) {
	for _, child := range []string{"", "msb-home", "member-runs", "runtime", "work"} {
		m, home, root := storageMachine(t)
		dir := filepath.Join(home, "external")
		unsafe := filepath.Join(dir, child)
		if err := os.MkdirAll(unsafe, 0755); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{home, dir} {
			if err := os.Chmod(path, 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(unsafe, 0775); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "runner"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "runner", "config.toml"), []byte("[runner]\ndata_dir = '"+dir+"'\n"), 0600); err != nil {
			t.Fatal(err)
		}
		code, err := ServeRunner(t.Context(), runner.Options{Token: "fixture"}, m)
		if want := base.T("en", "cli.server.runner_storage_unprotected", "path", unsafe); code != 1 || err == nil || err.Error() != want {
			t.Fatal(child, code, err)
		}
	}
}
