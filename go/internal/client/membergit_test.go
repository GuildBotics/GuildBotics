package client

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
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
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin := gitCheckout(t, filepath.Join(root, "origin"))
	gitText(t, origin, "init", "-q", "-b", "main")
	commit := func(message string) string {
		gitText(t, origin, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "--allow-empty", "-m", message)
		return gitText(t, origin, "rev-parse", "HEAD")
	}
	parent := commit("parent")
	base := commit("base")
	work := gitCheckout(t, filepath.Join(root, "checkout"))
	gitText(t, origin, "clone", "-q", ".", work.root)
	missing := commit("missing prerequisite")
	tip := commit("remote tip")
	incremental, full := filepath.Join(root, "incremental.bundle"), filepath.Join(root, "full.bundle")
	gitText(t, origin, "bundle", "create", incremental, "refs/heads/main", "^"+missing)
	gitText(t, origin, "bundle", "create", full, "refs/heads/main")
	gitText(t, work, "remote", "set-url", "origin", "https://example.test/acme/demo")
	for _, ref := range []string{"refs/heads/main", "refs/remotes/origin/main"} {
		attempts := 0
		workspace := t.TempDir()
		env, _ := memberTestHub(t, workspace, func(_ member.Command, req protocol.MemberRequest, upload []byte) (protocol.MemberResult, []byte) {
			result := protocol.MemberResult{Stdout: "{}"}
			switch *req.Phase {
			case protocol.MemberKnown:
				if ref == "refs/heads/main" {
					result.Stdout = `{"known":["` + parent + `","` + missing + `"]}`
				} else {
					result.Stdout = `{"known":["` + base + `"]}`
				}
			case protocol.MemberPush:
				if ref == "refs/heads/main" {
					header, _, _ := bytes.Cut(upload, []byte("\n\n"))
					if !bytes.Contains(header, []byte("-"+parent+" ")) || bytes.Contains(header, []byte(missing)) {
						t.Error("wrong upload prerequisites")
					}
				} else if len(upload) != 0 {
					t.Error("uploaded a known tip")
				}
			case protocol.MemberTracking:
				if got := gitText(t, work, "rev-parse", "refs/remotes/origin/main"); got != base {
					t.Errorf("tracking moved early: %s", got)
				}
				known, _ := json.Marshal(req.Data["known"])
				bundle := full
				if ref == "refs/remotes/origin/main" {
					if attempts == 0 {
						if !bytes.Contains(known, []byte(base)) || bytes.Contains(known, []byte(missing)) {
							t.Errorf("known %s", known)
						}
						bundle = incremental
					} else if string(known) != "[]" {
						t.Errorf("retry known %s", known)
					}
				}
				attempts++
				body, err := os.ReadFile(bundle)
				if err != nil {
					t.Error(err)
				}
				result.Stdout = `{"refs":{"` + ref + `":"` + tip + `"}}`
				result.Metadata = map[string]any{"size": len(body)}
				return result, body
			case protocol.MemberRelease:
			default:
				t.Errorf("phase %v", *req.Phase)
			}
			return result, nil
		})
		env.Cwd, env.Git, env.Entries = work.root, work.env.Git, work.env.Entries
		var stdout, stderr bytes.Buffer
		args := []string{"--workspace", workspace, "git", "push", "--person", "alex", "--workspace-mode", "current", "--repo-path", "."}
		code := RunMember(t.Context(), args, strings.NewReader(""), &stdout, &stderr, env)
		if ref == "refs/heads/main" {
			if code == 0 || attempts != 1 || gitText(t, work, "rev-parse", "HEAD") != base {
				t.Fatalf("local branch: %d %s", code, &stderr)
			}
			if _, _, status, err := work.call(nil, nil, "cat-file", "-e", tip); err != nil || status == 0 {
				t.Fatal("a refused tracking received objects")
			}
		} else if code != 0 || attempts != 2 || gitText(t, work, "rev-parse", ref) != tip {
			t.Fatalf("tracking: %d attempts %d %s", code, attempts, &stderr)
		}
	}
}
