package client

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitCheckout is a checkout at dir run by the machine's Git, without its
// configuration.
func gitCheckout(t *testing.T, dir string) *checkout {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	if !filepath.IsAbs(program) {
		t.Skip("git is not on an absolute PATH")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	env := Environment{Git: program, Entries: []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
	}}
	return &checkout{root: dir, env: env, language: "en"}
}

// gitText is Git's trimmed output in k, which must succeed.
func gitText(t *testing.T, k *checkout, args ...string) string {
	t.Helper()
	value, err := k.text(args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return value
}

func TestTrackingRetriesOnceAfterARealBundleWithAMissingPrerequisite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	origin := gitCheckout(t, filepath.Join(root, "origin"))
	gitText(t, origin, "init", "-q", "-b", "main")
	commit := func(message string) string {
		gitText(t, origin, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "--allow-empty", "-m", message)
		return gitText(t, origin, "rev-parse", "HEAD")
	}
	base := commit("base")
	work := gitCheckout(t, filepath.Join(root, "checkout"))
	gitText(t, origin, "clone", "-q", ".", work.root)
	missing := commit("missing prerequisite")
	tip := commit("remote tip")
	incremental, full := filepath.Join(root, "incremental.bundle"), filepath.Join(root, "full.bundle")
	for path, excluded := range map[string][]string{incremental: {missing, strings.Repeat("0", 40)}, full: {}} {
		if made, err := origin.bundle("refs/heads/main", excluded, path); err != nil || !made {
			t.Fatalf("%s: %v %v", path, made, err)
		}
	}
	header := func(path string) []string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		head, _, _ := strings.Cut(string(data), "\n\n")
		return strings.Split(head, "\n")
	}
	if !slices.ContainsFunc(header(incremental), func(line string) bool { return strings.HasPrefix(line, "-"+missing+" ") }) {
		t.Error("the incremental bundle does not require the missing commit")
	}
	if slices.ContainsFunc(header(full), func(line string) bool { return strings.HasPrefix(line, "-") }) {
		t.Error("the full bundle has a prerequisite")
	}
	client := &OwnerClient{language: "en"}
	unneeded := filepath.Join(root, "unneeded.bundle")
	if made, err := origin.bundle("refs/heads/main", []string{tip}, unneeded); err != nil || made {
		t.Fatalf("an unneeded bundle: %v %v", made, err)
	}
	if _, err := os.Stat(unneeded); err == nil {
		t.Error("an unneeded bundle was written")
	}
	if _, err := work.track(client, map[string]any{"refs/heads/main": tip}, full); err == nil {
		t.Error("a local branch was tracked")
	}
	if _, _, code, err := work.call(nil, nil, "cat-file", "-e", tip); err != nil || code == 0 {
		t.Error("a refused tracking received objects")
	}
	attempts := 0
	err := work.receiveTracking(client, filepath.Join(root, "returned.bundle"), func(known []string, path string) (map[string]any, error) {
		if got := gitText(t, work, "rev-parse", "refs/remotes/origin/main"); got != base {
			t.Errorf("tracking moved to %s before the bundle", got)
		}
		bundle := full
		if attempts == 0 {
			if !slices.Contains(known, base) || slices.Contains(known, missing) {
				t.Errorf("first known %v", known)
			}
			bundle = incremental
		} else if len(known) != 0 {
			t.Errorf("retried with known %v", known)
		}
		attempts++
		data, err := os.ReadFile(bundle)
		if err == nil {
			err = os.WriteFile(path, data, 0o600)
		}
		return map[string]any{"refs": map[string]any{"refs/remotes/origin/main": tip}}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Errorf("%d attempts", attempts)
	}
	if got := gitText(t, work, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Errorf("tracking at %s, want %s", got, tip)
	}
}
