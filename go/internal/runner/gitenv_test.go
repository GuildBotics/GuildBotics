package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

// Git started with GitEnv sees none of the host's Git configuration, and the
// extra variables reach it.
func TestGitEnvIsolatesGitFromTheHost(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_PARAMETERS", "'user.name'='Host Person'")
	name := func(extra ...string) string {
		out, _ := base.Command(context.Background(), git, []string{"config", "user.name"},
			GitEnv(config, extra), dir).Output()
		return strings.TrimSpace(string(out))
	}
	if got := name(); got != "" {
		t.Fatalf("the host's configuration leaked: %q", got)
	}
	extra := []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=Mira Quill"}
	if got := name(extra...); got != "Mira Quill" {
		t.Fatalf("extra variables: %q", got)
	}
}
