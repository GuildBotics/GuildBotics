//go:build unix

package hubcli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
)

// The tool commands speak the language of the workspace's own project: neither
// one outside its settings nor one that never answers is read.
func TestToolCommandsReadTheLanguageOnlyFromTheWorkspacesProject(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	env = env.With("GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"))
	workspace, outside := filepath.Join(env.Home, "workspace"), filepath.Join(env.Home, "outside.yml")
	project := filepath.Join(workspace, workspaceProject)
	writeFixture(t, project, "language: ja\n", 0o600)
	writeFixture(t, outside, "language: ja\n", 0o600)
	for _, stored := range []struct {
		name, said string
		replace    func() error
	}{
		{"own", "保存されていません", func() error { return nil }},
		{"outside", "No login for Codex", func() error { return os.Symlink(outside, project) }},
		{"pipe", "No login for Codex", func() error { return syscall.Mkfifo(project, 0o600) }},
	} {
		if stored.name != "own" {
			if err := os.Remove(project); err != nil {
				t.Fatal(err)
			}
		}
		if err := stored.replace(); err != nil {
			t.Fatal(err)
		}
		cmd := basetest.Command(t, "guildbotics", env, "environment", "--workspace", workspace, "usage", "codex")
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waited := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
		err := cmd.Wait()
		waited.Stop()
		if err == nil || !strings.Contains(out.String(), stored.said) {
			t.Errorf("%s: %v %s", stored.name, err, out.String())
		}
	}
}
