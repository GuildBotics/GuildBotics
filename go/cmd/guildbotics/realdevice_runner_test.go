package main

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/vm/vmtest"
)

// The real executor, end to end: a test server, the runner serving its
// claims, and microVMs of the runtime home under
// GUILDBOTICS_REAL_EXECUTOR_DATA, whose store already holds the two images
// below. It runs only while the owner attends, one at a time:
//
//	GUILDBOTICS_REAL_DEVICE=1 GUILDBOTICS_REAL_EXECUTOR_DATA=/absolute/disposable/data \
//	  go test -count=1 -run TestRealDeviceJobsRunInMicroVMsWithoutNetworkOrHostFiles ./go/cmd/guildbotics/
const (
	realImage = "docker.io/library/alpine:3.22"
	// realGitImage has Git, for the job that looks at its checkout.
	realGitImage = "docker.io/library/node:22.23.2-bookworm"
)

// realPipeline probes the job's isolation from the host's home and the
// server's port, its checkout and cache, a failing command and a timeout.
func realPipeline(home, port string) string {
	return fmt.Sprintf(`
[[jobs]]
name = "probe"
image = "%[1]s"
timeout_secs = 120
commands = [
  "echo stdout-line; echo stderr-line >&2",
  "test -f /work/README.md",
  "test ! -e '%[3]s'",
  "test ! -e /var/run/docker.sock",
  "if wget -q -T 5 -O /dev/null http://example.com; then echo NETWORK-OPEN; exit 90; fi",
  "if nc -z -w 3 1.1.1.1 443; then echo NETWORK-OPEN; exit 91; fi",
  "if wget -q -T 3 -O /dev/null http://host.microsandbox.internal:%[4]s/; then echo HOST-OPEN; exit 92; fi",
  "env | sort",
  "touch \"$HOME/x\"",
  "mkdir -p out && echo report > out/report.txt",
]
artifacts = [{name = "report", paths = ["out/"]}]

[[jobs]]
name = "workspace"
image = "%[2]s"
timeout_secs = 120
commands = [
  "test \"$(git rev-parse HEAD)\" = \"$GB_CI_SHA\"",
  "git ls-files | grep -qx README.md",
  "git diff-index --quiet HEAD",
  "test \"$(git describe --tags)\" = v-real",
  "test -z \"$(git remote)\"",
  "test \"$(id -u):$(id -g)\" = 1000:1000",
  "test -z \"$(find /work ! -user 1000)\"",
  "echo secret > /tmp/s && chmod 0 /tmp/s && ! cat /tmp/s",
  "echo secret > s0 && chmod 0 s0 && ! cat s0",
  "grep -q '^/dev/[a-z]* /tmp ext4 ' /proc/mounts",
  "grep -q '^/dev/[a-z]* /work ext4 ' /proc/mounts",
  "touch \"$HOME/x\"",
  "mkdir -p .ci/cache && echo $GB_CI_ATTEMPT >> .ci/cache/attempts && echo cached $(cat .ci/cache/attempts)",
  "mkdir -p out && echo kept > out/kept.txt",
]
cache = { paths = [".ci/cache"], key_files = ["README.md"] }
artifacts = [{name = "kept", paths = ["out/"]}]

[[jobs]]
name = "exit3"
image = "%[1]s"
commands = ["echo before", "exit 3", "echo never"]

[[jobs]]
name = "slow"
image = "%[1]s"
timeout_secs = 5
commands = ["mkdir -p out && echo late > out/late.txt", "echo before-timeout", "sleep 600 & sleep 600"]
artifacts = [{name = "late", paths = ["out/"]}]
`, realImage, realGitImage, home, port)
}

// zipFile is the content of name in the archive data, false when missing.
func zipFile(t *testing.T, data []byte, name string) (string, bool) {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range archive.File {
		if f.Name != name {
			continue
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		content, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(content), true
	}
	return "", false
}

func TestRealDeviceJobsRunInMicroVMsWithoutNetworkOrHostFiles(t *testing.T) {
	if os.Getenv("GUILDBOTICS_REAL_DEVICE") != "1" {
		t.Skip("real_device: owner approval required; set GUILDBOTICS_REAL_DEVICE=1")
	}
	if _, ci := os.LookupEnv("CI"); ci {
		t.Fatal("real_device requires an attending owner")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the real-device executor tests run on Unix")
	}
	data := os.Getenv("GUILDBOTICS_REAL_EXECUTOR_DATA")
	if !filepath.IsAbs(data) {
		t.Fatal("disposable test data required: GUILDBOTICS_REAL_EXECUTOR_DATA, absolute")
	}
	hostHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	w := bt.NewWorld(t, nil)
	name := fmt.Sprintf("real-%d", os.Getpid())
	token := w.Member(w.Owner, name, "runner")

	// The pipeline lands on main through a merged pull request; main's new
	// tip (also the tip of setup) gets the run.
	port := w.URL[strings.LastIndex(w.URL, ":")+1:]
	head := w.PushChange("setup", ".guildbotics-ci.toml", realPipeline(hostHome, port))
	w.Git("tag", "v-real", head)
	w.PushTo(bt.Repo, "refs/tags/v-real")
	pull := w.OpenPull("setup", []any{})
	n := uint64(pull.N("number"))
	w.Want(200, "POST", w.PullPath(n)+"/merge", w.Owner, map[string]any{"expected_head": head, "expected_base": pull.S("base_sha")})

	dir := t.TempDir()
	config := filepath.Join(dir, "runner.toml")
	// 1 vCPU and 512 MiB per job.
	if err := os.WriteFile(config, []byte(fmt.Sprintf("[ci.executor]\nmax_cpus = 1\nmax_memory_mib = 512\n\n[ci.microsandbox]\nhome = '%s'\n",
		filepath.Join(data, "msb"))), 0o600); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "runner.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() {
		_, err := runner.Run(ctx, runner.Options{Command: runner.Command{Kind: runner.Serve}, URL: w.URL, Token: token,
			WorkDir: filepath.Join(dir, "work"), Config: config, RunnerHome: filepath.Join(dir, "runner"), Dir: dir,
			Git: bt.GitPath(t), Log: slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Stdout: logFile, Stderr: logFile}, w.URL, dir, nil)
		served <- err
	}()
	runnerLog := func() string {
		text, _ := os.ReadFile(logFile.Name())
		return string(text)
	}
	checks := func() bt.J { return w.Checks(n).At("post_merge_checks") }
	jobLog := func(c bt.J) string {
		return w.OK(fmt.Sprintf("%s/jobs/%s/log?tail_bytes=1000000", w.RepoPath(), c.S("attempt_id")), w.Rowan).S("log")
	}
	var done bt.J
	seenRunning := false
	for deadline := time.Now().Add(300 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		v := checks()
		list := v.Items("checks")
		for _, c := range list {
			// The log of a running job is readable while it runs.
			if c.S("name") == "slow" && c.S("status") == "in_progress" && strings.Contains(jobLog(c), "before-timeout") {
				seenRunning = true
			}
		}
		if len(list) == 4 && !slices.ContainsFunc(list, func(c bt.J) bool { return c.S("status") != "completed" }) {
			done = v
			break
		}
	}
	// The workspace job again: its second attempt gets the cache the first
	// saved.
	var cached bt.J
	if done.V != nil {
		w.Want(200, "POST", w.RepoPath()+"/jobs/"+bt.Check(t, done, "workspace").S("attempt_id")+"/retry", w.Owner, map[string]any{})
		for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			if c := bt.Check(t, checks(), "workspace"); c.N("attempt") == 2 && c.S("status") == "completed" {
				cached = c
				break
			}
		}
	}
	stop()
	if err := <-served; err != nil && ctx.Err() == nil {
		t.Errorf("the runner: %v", err)
	}
	if done.V == nil || cached.V == nil {
		t.Fatalf("jobs did not finish; runner log:\n%s", runnerLog())
	}

	probe := bt.Check(t, done, "probe")
	probeLog := jobLog(probe)
	t.Logf("probe log:\n%s", probeLog)
	if probe.S("conclusion") != "success" {
		t.Fatalf("probe: %v\n%s\n%s", probe, probeLog, runnerLog())
	}
	lines := strings.Split(probeLog, "\n")
	switch {
	case !strings.Contains(probeLog, "stdout-line") || !strings.Contains(probeLog, "stderr-line"):
		t.Error("the job's output is missing")
	case slices.Contains(lines, "NETWORK-OPEN") || slices.Contains(lines, "HOST-OPEN"):
		t.Error("the job reached a network")
	case !strings.Contains(probeLog, "bad address 'example.com'"):
		t.Error("the job resolved a name")
	case !strings.Contains(probeLog, "GB_CI_SHA="):
		t.Error("the job's metadata is not in its environment")
	case strings.Contains(probeLog, token) || strings.Contains(probeLog, "GUILDBOTICS_RUNNER_TOKEN"):
		t.Error("the runner's token is in the job's environment")
	case !strings.Contains(probeLog, "[guildbotics] sandbox started in "):
		t.Error("no startup time")
	}
	if names := probe.At("artifact_names").V; fmt.Sprint(names) != "[report]" {
		t.Errorf("probe artifacts: %v", names)
	}
	status, report := w.Artifact(head, "report", w.Rowan)
	if _, ok := zipFile(t, report, "out/report.txt"); status != 200 || !ok {
		t.Errorf("report artifact: %d", status)
	}

	// The workspace is a checkout of the commit, the job runs as a user that
	// cannot read a file of mode 0, its /tmp is on a disk, and the cache
	// comes back, writable, in the next attempt; the one microVM that
	// collects its disk-backed /work keeps both the cache and the artifacts.
	workspace := bt.Check(t, done, "workspace")
	workspaceLog := jobLog(workspace)
	if workspace.S("conclusion") != "success" || !strings.Contains(workspaceLog, "[guildbotics] cache staged in ") ||
		fmt.Sprint(workspace.At("artifact_names").V) != "[kept]" {
		t.Errorf("workspace: %v\n%s\n%s", workspace, workspaceLog, runnerLog())
	}
	if cachedLog := jobLog(cached); cached.S("conclusion") != "success" ||
		!strings.Contains(cachedLog, "[guildbotics] cache restored in ") || !strings.Contains(cachedLog, "cached 1 2\n") {
		t.Errorf("cached workspace: %v\n%s", cached, cachedLog)
	}

	exit3 := bt.Check(t, done, "exit3")
	if exit3Log := jobLog(exit3); exit3.S("conclusion") != "failure" || !strings.Contains(exit3.S("details"), "code 3") ||
		!strings.Contains(exit3Log, "before") || strings.Contains(exit3Log, "never\n") {
		t.Errorf("exit3: %v\n%s", exit3, exit3Log)
	}

	// The timeout stops the job; what it wrote before is kept, was shown
	// live, and is collected though the job's own flush never ran.
	slow := bt.Check(t, done, "slow")
	if slow.S("conclusion") != "timed_out" || !strings.Contains(jobLog(slow), "before-timeout") || !seenRunning {
		t.Errorf("slow: %v, seen running %v", slow, seenRunning)
	}
	job := w.Job(slow.S("attempt_id"))
	started, err1 := time.Parse(time.RFC3339Nano, job.S("started_at"))
	finished, err2 := time.Parse(time.RFC3339Nano, job.S("finished_at"))
	if err1 != nil || err2 != nil || finished.Sub(started) >= 30*time.Second {
		t.Errorf("the timeout did not stop the job: %v", job)
	}
	status, late := w.Artifact(head, "late", w.Rowan)
	if content, _ := zipFile(t, late, "out/late.txt"); status != 200 || content != "late\n" ||
		fmt.Sprint(slow.At("artifact_names").V) != "[late]" {
		t.Errorf("late artifact: %d %q", status, content)
	}

	// Nothing is left behind: no microVM of the runner, no volume of its
	// jobs. The runner bound this process to the runtime home.
	time.Sleep(time.Second)
	if left, err := vmtest.RunnerLeftovers(t.Context(), name); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
}
