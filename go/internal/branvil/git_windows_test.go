package branvil_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

// Hold a ref lock from an actual receive hook. Its open handle prevents
// deletion while the hook still lives, even if http-backend has exited.
func TestWindowsInterruptedPush(t *testing.T) {
	for _, mode := range []string{"timeout", "crash"} {
		t.Run(mode, func(t *testing.T) {
			w := branviltest.NewWorld(t, nil)
			token := w.FixtureToken("mira", "push")
			url := w.URL
			var wait func()
			var process *os.Process
			if mode == "crash" {
				w.Stop()
				url, wait, process = startCrashFixture(t, w, "")
			} else {
				w.Service.Config.Limits.GitHTTPTimeoutSecs = 3
			}
			layout := branvil.Layout(w.Data)
			hook := filepath.Join(layout.Hooks(), "pre-receive")
			old, err := os.ReadFile(hook)
			if err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nexport GB_TEST_ROLE=blocked-hook\nexec '" + strings.ReplaceAll(filepath.ToSlash(exe), "'", "'\\''") + "'\n"
			if err = os.WriteFile(hook, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ref := "HEAD:refs/heads/interrupted"
			done := make(chan error, 1)
			go func() {
				_, err := branviltest.GitHTTP(t, w.Work, "mira", token, "push", url+"/git/acme/demo.git", ref)
				done <- err
			}()
			lock := filepath.Join(layout.RepoDir(branviltest.Repo), "refs", "heads", "interrupted.lock")
			deadline := time.Now().Add(20 * time.Second)
			for {
				if _, err := os.Stat(lock); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("push ended before hook: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
				if time.Now().After(deadline) {
					t.Fatal("hook did not start")
				}
			}
			if process != nil {
				if err := process.Kill(); err != nil {
					t.Fatal(err)
				}
				wait()
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("interrupted push succeeded")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("push did not stop")
			}
			if process != nil {
				w.Restart()
			} else if err := os.WriteFile(hook, old, 0700); err != nil {
				t.Fatal(err)
			}
			w.PushTo(branviltest.Repo, ref)
			if got := w.OK(w.RepoPath()+"/branches/interrupted", w.Mira).S("sha"); got != w.Git("rev-parse", "HEAD") {
				t.Fatal("retry not visible")
			}
			entries, err := os.ReadDir(w.Data)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "git-request-") {
					t.Fatal("request survived")
				}
			}
		})
	}
}
