//go:build amd64

package client

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
)

// storageMachine is a Linux runner machine whose home and GuildBotics root
// are both writable by group, as an old install under umask 0002 left them.
func storageMachine(t *testing.T) (m Machine, home, root string) {
	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(temp, "home")
	root = filepath.Join(home, ".guildbotics")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	// No private ancestor may stand above them, or nothing below would count.
	for dir, perm := range map[string]fs.FileMode{filepath.Dir(temp): 0o755, temp: 0o755, home: 0o775, root: 0o775} {
		if err := os.Chmod(dir, perm); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{"HOME": home, base.HomeEnv: root, protocol.PortEnv: "7878", "LANGUAGE": "en"}
	m = Machine{
		Env:      Environment{Lookup: func(name string) (string, bool) { value, ok := env[name]; return value, ok }},
		LookPath: func(string) (string, error) { return "", errors.New("absent") },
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
	if err := join(t.Context(), m, false, true, kvm, "bvt_fixture"); err == nil || err.Error() != unsafe {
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
	if err := join(t.Context(), m, false, true, kvm, "bvt_fixture"); err == nil || err.Error() != serviceError("en").Error() {
		t.Fatal(err)
	}
	if permissions(t, root) != 0o755 || permissions(t, filepath.Join(root, "runner"))&0o022 != 0 {
		t.Fatalf("root %o, runner %o", permissions(t, root), permissions(t, filepath.Join(root, "runner")))
	}
}

func TestJoinedRunnerStopsWithHowToFixUnsafeStorage(t *testing.T) {
	m, home, _ := storageMachine(t)
	code, err := ServeRunner(t.Context(), runner.Options{Token: "fixture"}, m)
	if unsafe := base.T("en", "cli.server.runner_storage_unprotected", "path", home); code != 1 || err == nil || err.Error() != unsafe {
		t.Fatal(code, err)
	}
}
