package workspace_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/workspace"
)

// The machine's Git attributes never change the checkout, even when this
// process's XDG_CONFIG_HOME and HOME hold `* text eol=crlf`.
func TestTheCheckoutIgnoresTheMachinesGitAttributes(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	for _, attributes := range []string{"xdg/git/attributes", "home/.config/git/attributes"} {
		path := filepath.Join(d, filepath.FromSlash(attributes))
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("* text eol=crlf\n"), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	empty := filepath.Join(d, "empty")
	if err := os.WriteFile(empty, nil, 0o666); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + empty, "GIT_TERMINAL_PROMPT=0",
		"XDG_CONFIG_HOME=" + filepath.Join(d, "xdg"), "HOME=" + filepath.Join(d, "home"),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	}
	run := func(args ...string) {
		t.Helper()
		args = append([]string{"-c", "credential.helper="}, args...)
		if out, err := base.Command(context.Background(), git, args, env, d).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	repo := filepath.Join(d, "r")
	if err := os.Mkdir(repo, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("a\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	run("-C", "r", "init", "-q")
	run("-C", "r", "add", "f")
	run("-C", "r", "commit", "-qm", "f")
	run("-C", "r", "bundle", "create", "-q", "../b.bundle", "HEAD")
	// Without the isolation, the attributes apply.
	run("clone", "-q", "b.bundle", "plain")
	if got, _ := os.ReadFile(filepath.Join(d, "plain", "f")); string(got) != "a\r\n" {
		t.Fatalf("the attributes did not apply: %q", got)
	}

	t.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "xdg"))
	t.Setenv("HOME", filepath.Join(d, "home"))
	work, config := filepath.Join(d, "work"), filepath.Join(d, "gitconfig")
	_, _, err = workspace.Checkout(context.Background(), git, runner.GitEnv(config, nil), config,
		filepath.Join(d, "b.bundle"), work, filepath.Join(d, "checkout.tar"))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(work, "f")); string(got) != "a\n" {
		t.Fatalf("the machine's attributes applied: %q", got)
	}
	recorded, err := os.ReadFile(filepath.Join(work, ".git", "config"))
	if err != nil || !strings.HasSuffix(string(recorded), workspace.VMGitConfig) {
		t.Fatalf("%v\n%s", err, recorded)
	}
}
