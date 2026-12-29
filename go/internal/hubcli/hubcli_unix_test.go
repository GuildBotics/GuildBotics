//go:build unix

package hubcli

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/workspace"
)

func TestServerStartReportsDrainAndCancellation(t *testing.T) {
	t.Run("workspace", func(t *testing.T) { checkStartupInterrupt(t, false) })
	t.Run("git", func(t *testing.T) { checkStartupInterrupt(t, true) })
}

func checkStartupInterrupt(t *testing.T, git bool) {
	env := cliTestEnv(t)
	machine := filepath.Join(env.Home, "machine")
	data := filepath.Join(machine, "data")
	path := filepath.Join(data, "workspaces.lock")
	if git {
		path = filepath.Join(data, "code-host", "git", "service.lock")
	}
	lock, err := base.TryLock(path)
	if err != nil || lock == nil {
		t.Fatalf("reserve startup lock: %v", err)
	}
	releaseLock := sync.OnceFunc(lock.Release)
	defer releaseLock()
	port := freePort(t)
	cmd := basetest.Command(t, "guildbotics", env.With("GUILDBOTICS_HOME", machine, protocol.PortEnv,
		strconv.Itoa(port), workspace.RootEnv, t.TempDir(), "LANGUAGE", "en"), "server", "start")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	lines := func(pipe io.Reader) <-chan string {
		lines := make(chan string)
		go func() {
			defer close(lines)
			scanner := bufio.NewScanner(pipe)
			for scanner.Scan() {
				select {
				case lines <- scanner.Text():
				case <-ctx.Done():
					return
				}
			}
		}()
		return lines
	}
	notices, diagnostics := lines(stdout), lines(stderr)
	waitFor := func(lines <-chan string, want string) {
		t.Helper()
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("server exited before %q", want)
				}
				if line == want || git && strings.Contains(line, `msg="`+want+`"`) {
					return
				}
			case <-ctx.Done():
				t.Fatalf("waiting for %q: %v", want, ctx.Err())
			}
		}
	}
	waitFor(notices, protocol.PortNoticePrefix+strconv.Itoa(port))
	keys := []string{"runtime.service_lock.stopping_after_work", "runtime.service_lock.cancelling"}
	if git {
		waitFor(diagnostics, "waiting for Git from the previous Hub")
		keys = keys[:1]
	}
	for _, key := range keys {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		waitFor(diagnostics, base.T("en", key))
	}
	if !git {
		releaseLock()
	}
	exited := make(chan error, 1)
	go func() {
		for range diagnostics {
		}
		exited <- cmd.Wait()
	}()
	waited = true
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-exited
		t.Fatal("startup cancellation did not stop the Hub")
	}
	if active, err := protocol.Running(data, "en"); active != nil || err != nil {
		t.Fatalf("the server lock remains held: %v, %v", active, err)
	}
}

// The server starts from the environment, says it listens once its owner
// token is kept, answers its owner, and stops on the signals a person and a
// service manager send. A second SIGINT needs work in flight to arrive
// before the server stops; no route starts work yet.
func TestServerStartServesUntilASignalStopsIt(t *testing.T) {
	t.Parallel()
	for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			serveUntil(t, signal)
		})
	}
}

func serveUntil(t *testing.T, signal syscall.Signal) {
	t.Helper()
	port := freePort(t)
	env := basetest.NewEnv(t)
	root := filepath.Join(env.Home, "root")
	env = env.With("GUILDBOTICS_HOME", root, protocol.PortEnv, strconv.Itoa(port), "LANG", "en_US.UTF-8")
	runnerRoot := filepath.Join(root, "runner")
	if signal == syscall.SIGTERM {
		runnerRoot = t.TempDir()
		writeFixture(t, filepath.Join(root, "data", "code-host", "config.toml"), "[runner]\ndata_dir = "+strconv.Quote(runnerRoot)+"\n", 0600)
		old := filepath.Join(env.Home, "gone")
		next := t.TempDir()
		for _, dir := range []string{"identity", "data/code-host"} {
			if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := workspace.WriteActive(filepath.Join(root, "data"), old); err != nil {
			t.Fatal(err)
		}
		out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", "relocate", "--from-home", old, "--from-code-host", filepath.Join(old, "code-host"), "--workspace", old+"="+next).CombinedOutput()
		if err != nil {
			t.Fatalf("relocate: %v %s", err, out)
		}
	}
	cmd := basetest.Command(t, "guildbotics", env, "server", "start")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	notices := make(chan string, 1)
	go func() {
		text, _ := io.ReadAll(bufio.NewReader(stdout))
		notices <- string(text)
	}()
	data := filepath.Join(root, "data")
	token, err := os.ReadFile(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile))
	for deadline := time.Now().Add(10 * time.Second); err != nil && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		token, err = os.ReadFile(filepath.Join(protocol.CredentialsDir(data, port), protocol.OwnerTokenFile))
	}
	if err != nil {
		t.Fatal(err, stderr.String())
	}
	request, _ := http.NewRequestWithContext(t.Context(), "GET", "http://127.0.0.1:"+strconv.Itoa(port)+"/-/guildbotics/api/health", nil)
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	var response *http.Response
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		response, err = (&http.Client{Transport: &http.Transport{}}).Do(request)
		if err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatal(err, stderr.String())
	}
	_ = response.Body.Close()
	// The server runs the Hub's own CI runner, with its own runtime home.
	type runner struct {
		Name       string `json:"name"`
		Connection string `json:"connection"`
	}
	var settings struct {
		Executor struct {
			Home string `json:"home"`
		} `json:"executor"`
		Runner struct {
			Runners []runner `json:"runners"`
		} `json:"runner"`
	}
	online := func() bool {
		request, _ := http.NewRequestWithContext(t.Context(), "GET", "http://127.0.0.1:"+strconv.Itoa(port)+"/api/v1/admin/ci", nil)
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		response, err := (&http.Client{Transport: &http.Transport{}}).Do(request)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK || json.UnmarshalRead(response.Body, &settings) != nil {
			return false
		}
		return slices.ContainsFunc(settings.Runner.Runners, func(r runner) bool {
			return r.Name == "hub-runner" && r.Connection == "online"
		})
	}
	for deadline := time.Now().Add(30 * time.Second); !online(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the Hub's runner is not online: %+v %s", settings, stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join(runnerRoot, "work", "runner.lock")); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(runnerRoot, "msb-home"); settings.Executor.Home != want {
		t.Errorf("the Hub runner's runtime home is %q, not %q", settings.Executor.Home, want)
	}
	if err := cmd.Process.Signal(signal); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("%v: %v %s", signal, err, stderr.String())
	}
	if notice := <-notices; notice != "\n"+protocol.PortNoticePrefix+strconv.Itoa(port)+"\n" {
		t.Errorf("stdout %q", notice)
	}
	var said []string
	if signal == syscall.SIGINT {
		said = append(said, base.T("en", "runtime.service_lock.stopping_after_work"))
	}
	if signal == syscall.SIGTERM {
		said = append(said, base.T("en", "runtime.service_lock.cancelling"))
	}
	for _, sentence := range said {
		if !strings.Contains(stderr.String(), sentence) {
			t.Errorf("%v: stderr %q", signal, stderr.String())
		}
	}
	if running, err := protocol.Running(data, "en"); running != nil || err != nil {
		t.Errorf("the lock is held: %v %v", running, err)
	}
}

// Listing the identities' secrets stops where the identity root leads to a
// disk that is not there, and does not make a directory in its place.
func TestSecretsStopWhereTheIdentityRootLeadsNowhere(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	identity, disk := filepath.Join(root, "identity"), filepath.Join(root, "disk")
	if err := os.Symlink(disk, identity); err != nil {
		t.Fatal(err)
	}
	env := cliTestEnv(t).With(base.HomeEnv, root, base.IdentityRootEnv, identity, "LANGUAGE", "en")
	list := func() ([]byte, error) {
		return basetest.Command(t, "guildbotics", env, "secrets", "--identities", "list").CombinedOutput()
	}
	out, err := list()
	if _, made := os.Lstat(disk); err == nil || !strings.Contains(string(out), identity) || !os.IsNotExist(made) {
		t.Errorf("without the disk: %v, %v: %s", err, made, out)
	}
	if err := os.Mkdir(disk, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := list(); err != nil {
		t.Errorf("with the disk: %v: %s", err, out)
	}
}
