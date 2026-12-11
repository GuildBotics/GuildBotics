package branvil

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil/store"
)

// The supervised runner gets its token through the environment the host
// built for it, never a failpoint; each start mints a new token, which puts the jobs
// the previous child held back in their place, and an exiting child is
// started again after the backoff.
func TestTheHubRunnerIsRestartedWithAFreshTokenInItsEnvironmentOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in runner is a shell script")
	}
	t.Parallel()
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	program := filepath.Join(dir, "runner.sh")
	script := "#!/bin/sh\n{ echo \"args:$*\"; env; echo ---; } >> " + runs + "\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s := ciStore(t, func(w *store.Writer) error {
		putCIRepo(t, w, 0)
		if _, err := Register(w, reg("aaaa", "main", "build"), 8, ciT0); err != nil {
			return err
		}
		_, err := claim(w, HubRunnerName, 60, ciT0)
		return err
	})
	cfg := &Config{ConfigFile: defaultConfigFile(), DataDir: dir, File: filepath.Join(dir, "config.toml")}
	a := NewApp(cfg, "http://127.0.0.1:7878", s, &MemoryVault{}, "git")
	a.SetHubRunner(HubRunner{Program: program, Env: []string{"GUILDBOTICS_FAILPOINT=merge", "HOST_VALUE=kept"}})
	ctx, cancel := context.WithCancel(context.Background())
	var waits []time.Duration
	a.superviseHubRunner(ctx, "http://127.0.0.1:7878", func(_ context.Context, d time.Duration) bool {
		if waits = append(waits, d); len(waits) == 2 {
			cancel()
		}
		return ctx.Err() == nil
	})
	if !slices.Equal(waits, []time.Duration{2 * time.Second, 4 * time.Second}) {
		t.Errorf("waits %v", waits)
	}
	text, err := os.ReadFile(runs)
	if err != nil {
		t.Fatal(err)
	}
	starts := strings.Split(strings.TrimSuffix(string(text), "---\n"), "---\n")
	if len(starts) != 2 {
		t.Fatalf("starts %q", starts)
	}
	var tokens []string
	for _, start := range starts {
		if !strings.Contains(start, "\nHOST_VALUE=kept\n") {
			t.Errorf("the child lacks the host's environment: %q", start)
		}
		lines := strings.Split(strings.TrimSpace(start), "\n")
		want := "args:runner --url http://127.0.0.1:7878 --data-dir " + dir + " --config " + cfg.File
		if lines[0] != want || strings.Contains(lines[0], "brv_") {
			t.Errorf("arguments %q", lines[0])
		}
		for _, line := range lines[1:] {
			if token, ok := strings.CutPrefix(line, "GUILDBOTICS_RUNNER_TOKEN="); ok {
				tokens = append(tokens, token)
			} else if strings.HasPrefix(line, "GUILDBOTICS_") {
				t.Errorf("the child got %s", line)
			}
		}
	}
	if len(tokens) != 2 || tokens[0] == tokens[1] {
		t.Fatalf("tokens %q", tokens)
	}
	if _, err := a.authenticateToken(tokens[0]); err == nil {
		t.Error("the first child's token still authenticates")
	}
	if m, err := a.authenticateToken(tokens[1]); err != nil || m.Kind != MemberRunner || m.Name != HubRunnerName {
		t.Errorf("the current token: %v %v", m, err)
	}
	attempts := must[[]Attempt](t)(read(s, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, "repo_1", "aaaa") }))
	if len(attempts) != 2 || attempts[0].Status != "completed" || attempts[1].Status != "queued" {
		t.Errorf("the held job is not back in the queue: %+v", attempts)
	}
}

// A long run starts the backoff over; otherwise it doubles up to its cap.
func TestTheRunnerBackoffDoublesToItsCapAndResetsAfterASteadyRun(t *testing.T) {
	t.Parallel()
	backoff, waits := supervisorBackoff, []time.Duration{}
	for range 8 {
		var wait time.Duration
		wait, backoff = nextBackoff(backoff, time.Second)
		waits = append(waits, wait)
	}
	want := []time.Duration{2, 4, 8, 16, 32, 64, 120, 120}
	for i := range want {
		want[i] *= time.Second
	}
	if !slices.Equal(waits, want) {
		t.Errorf("waits %v", waits)
	}
	if wait, next := nextBackoff(backoff, 301*time.Second); wait != 2*time.Second || next != 4*time.Second {
		t.Errorf("after a steady run: %v %v", wait, next)
	}
}
