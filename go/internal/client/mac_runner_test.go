package client

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/vm"
)

func macFixture() (runnerTarget, [2]string) {
	target := targetFor("darwin/arm64")
	data := [2]string{"#!/bin/sh\necho msb " + vm.Version() + "\n", "fixture firmware"}
	for i, body := range data {
		target.files[i].hash = protocol.ClientDigest([]byte(body))
	}
	return target, data
}

type macRelease [2]string

func (data macRelease) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == "127.0.0.1" {
		return http.DefaultTransport.RoundTrip(r)
	}
	for i, file := range macRuntime {
		if r.URL.String() == runtimeReleases+"/v"+vm.Version()+"/"+file.asset {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(data[i]))}, nil
		}
	}
	return nil, fmt.Errorf("unexpected runtime asset %s", r.URL.Path)
}

func TestMacRunnerEnrollmentAndRemoval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix service fixture")
	}
	for _, leave := range []bool{false, true} {
		t.Run(fmt.Sprintf("leave=%t", leave), func(t *testing.T) {
			responses := make(chan string, 2)
			responses <- `{"token":"gbt_0123456789abcdef_fixture","roles":["runner"],"runner":"bvt_fixture"}`
			responses <- `{"token":"gbt_0123456789abcdef_fixture","roles":["member"]}`
			close(responses)
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/runner/member-runs/preparation" && r.Header.Get("Authorization") == "Bearer bvt_fixture" {
					io.WriteString(w, `{"version":"1","enabled":false,"snapshot":null,"tools":[],"images":[],"claude":{"contract":"claude-ai","chosen":true,"here":false},"build_caches":null}`)
					return
				}
				io.WriteString(w, <-responses)
			}))
			defer hub.Close()
			_, port, _ := strings.Cut(hub.URL, "127.0.0.1:")
			m, items := enrollmentMachine(t, port)
			home := m.Env.Cwd
			tool := filepath.Join(home, "launchctl")
			if err := os.WriteFile(tool, []byte("#!/bin/sh\necho \"$@\" >> calls\n"), 0700); err != nil {
				t.Fatal(err)
			}
			lookup := m.LookPath
			m.LookPath = func(name string) (string, error) {
				if name == "launchctl" {
					return tool, nil
				}
				return lookup(name)
			}
			storage := t.TempDir()
			root := filepath.Join(home, ".guildbotics", "runner")
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(fmt.Sprintf("[runner]\ndata_dir = %q\n", storage)), 0600); err != nil {
				t.Fatal(err)
			}
			target, data := macFixture()
			m.runnerTarget = &target
			m.Transport = macRelease(data)
			enroll := func() error { return Enroll(t.Context(), m, strings.NewReader(strings.Repeat("x", 43))) }
			if err := enroll(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(storage, "runtime", target.files[0].path)); err != nil {
				t.Fatal(err)
			}
			// The join can already offer the login of the tool the person chose.
			choice := func() ci.ClaudeChoice {
				here, err := OpenClaudeHere(t.Context(), m)
				if err != nil {
					t.Fatal(err)
				}
				choice, err := here.Choice()
				if err != nil {
					t.Fatal(err)
				}
				return choice
			}
			if told := choice(); told != (ci.ClaudeChoice{Contract: "claude-ai", Chosen: true}) {
				t.Fatalf("the machine was told %+v", told)
			}
			name := "guildbotics-runner-" + port
			path := filepath.Join(home, "Library", "LaunchAgents", name+".plist")
			plist, err := os.ReadFile(path)
			if err != nil ||
				!strings.Contains(string(plist), "<string>runner</string>") ||
				!strings.Contains(string(plist), "<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>") ||
				!strings.Contains(string(plist), base.ManagedCLI(filepath.Join(home, ".guildbotics"))) ||
				strings.Contains(string(plist), "bvt_") || items[runnerService] == nil || *items[runnerService] != "bvt_fixture" {
				t.Fatal("runner service or credential missing or unsafe", err)
			}
			if !leave {
				checkRunnerExits(t, plist, base.ManagedCLI(filepath.Join(home, ".guildbotics")), filepath.Join(home, ".guildbotics", name+".log"))
			}
			if leave {
				var said strings.Builder
				m.Stdout = &said
				err = Leave(t.Context(), m)
				if !strings.Contains(said.String(), "claude.ai") {
					t.Errorf("leaving deletes the login without a word: %s", said.String())
				}
			} else {
				err = enroll()
			}
			if err != nil {
				t.Fatal(err)
			}
			if !leave && choice() != (ci.ClaudeChoice{}) {
				t.Fatal("a machine that runs nothing is still told the choice")
			}
			if _, err = os.Stat(path); !os.IsNotExist(err) || *items[runnerService] != "" {
				t.Fatal("service or credential retained")
			}
			calls, err := os.ReadFile(filepath.Join(home, "calls"))
			domain := fmt.Sprintf("gui/%d", os.Getuid())
			if err != nil || !strings.Contains(string(calls), "bootstrap "+domain+" "+path+"\nprint "+domain+"/"+name+"\nbootout "+domain+"/"+name) {
				t.Fatalf("launchctl %s %v", calls, err)
			}
		})
	}
}

func TestMacRunnerAcceptsMemberRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix runtime fixture")
	}
	t.Run("default", func(t *testing.T) { checkMemberClaim(t, "") })
	t.Run("configured", func(t *testing.T) { checkMemberClaim(t, t.TempDir()) })
}

func checkMemberClaim(t *testing.T, work string) {
	env := basetest.NewEnv(t)
	root := filepath.Join(env.Home, "runner")
	if work == "" {
		work = root
	} else {
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		config := fmt.Sprintf("[runner]\ndata_dir = %q\n", work)
		if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// First inventory removes abandoned run files from the active worker only.
	active := filepath.Join(work, "member-runs", "runs")
	if err := os.MkdirAll(active, 0700); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/me", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"kind":"runner"}`) })
	mux.HandleFunc("/api/v1/runner/health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":%q,"max_jobs":1}`, base.BuildVersion())
	})
	var claimed atomic.Bool
	mux.HandleFunc("/api/v1/runner/claim", func(w http.ResponseWriter, r *http.Request) {
		var report ci.RunnerReport
		if json.UnmarshalRead(r.Body, &report) == nil && report.MemberRuns != nil && report.Accept && report.RunningJobs == 0 {
			if claimed.CompareAndSwap(false, true) {
				io.WriteString(w, `{"work":"member","claim":{"id":"run-1","lease":"fixture","lease_secs":60},"keep":[]}`)
				return
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	stream := make(chan bool, 1)
	mux.HandleFunc("/api/v1/runner/member-runs/run-1/stream", func(w http.ResponseWriter, r *http.Request) {
		stream <- r.Header.Get(ci.LeaseHeader) == "fixture" && r.Header.Get("Authorization") == "Bearer bvt_fixture"
		w.WriteHeader(http.StatusUnauthorized)
	})
	hub := httptest.NewServer(mux)
	defer hub.Close()
	cmd := basetest.Command(t, "mac-claims", env.With(base.HomeEnv, env.Home), hub.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	select {
	case ok := <-stream:
		if !ok {
			t.Fatal("missing member lease or credential")
		}
	default:
		t.Fatal("member assignment was not received")
	}
	if _, err := os.Stat(active); !os.IsNotExist(err) {
		t.Fatalf("abandoned runs at %s: %v", active, err)
	}
	for _, name := range []string{"work/runner.lock", "runtime/install.lock", "msb-home/version"} {
		if _, err := os.Stat(filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	if root != work {
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 1 || entries[0].Name() != "config.toml" {
			t.Fatalf("unexpected files at %s: %v %v", root, entries, err)
		}
	}
}

func macClaims() int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	target, files := macFixture()
	value := "bvt_fixture"
	m := Machine{
		runnerTarget: &target, Transport: macRelease(files), Env: Environment{Lookup: os.LookupEnv, Cwd: os.Getenv("HOME")},
		Stdout: io.Discard, Stderr: os.Stderr,
		Keychain: func(service, account string) keychain.Item { return memoryItem{&value} },
	}
	code, err := ServeRunner(ctx, runner.Options{URL: os.Args[1]}, m)
	if code != 77 {
		fmt.Fprintln(os.Stderr, code, err)
		return 1
	}
	return 0
}

// Run the actual LaunchAgent arguments against a stand-in managed client.
// Only revocation should look like a successful exit to launchd.
func checkRunnerExits(t *testing.T, plist []byte, executable, log string) {
	t.Helper()
	var agent struct {
		Args []string `xml:"dict>array>string"`
	}
	if err := xml.Unmarshal(plist, &agent); err != nil || len(agent.Args) == 0 {
		t.Fatalf("LaunchAgent arguments: %v", err)
	}
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n[ \"$1\" = runner ] || exit 2\necho failed-$STATUS >&2\nexit \"$STATUS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{77, 0, 1} {
		cmd := exec.CommandContext(t.Context(), agent.Args[0], agent.Args[1:]...)
		cmd.Env = []string{fmt.Sprintf("STATUS=%d", code)}
		err := cmd.Run()
		if data, readErr := os.ReadFile(log); readErr != nil || string(data) != fmt.Sprintf("failed-%d\n", code) {
			t.Fatalf("latest stderr %q: %v", data, readErr)
		}
		if cmd.ProcessState == nil || (err == nil) != (code == 77) {
			t.Errorf("runner exit %d: launchd received %v", code, err)
		}
	}

	// A job-directed stop must reach the worker before the supervisor exits,
	// even right after the launch and when the first signal is lost.
	const worker = `#!/bin/sh
trap 'trap "echo stopped; exit 0" TERM' TERM
echo ready
for i in 1 2 3 4 5; do /bin/sleep 1; done
`
	if err := os.WriteFile(executable, []byte(worker), 0700); err != nil {
		t.Fatal(err)
	}
	// Tracing expands PS4 before each step. $! is set only after the launch and
	// only in the supervisor, so this holds it there while the worker gets ready.
	cmd := exec.CommandContext(t.Context(), agent.Args[0], append([]string{"-x"}, agent.Args[1:]...)...)
	cmd.Env = []string{`PS4=$(test -z "$!" || /bin/sleep 0.3)`}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(pipe)
	if !lines.Scan() || lines.Text() != "ready" || cmd.Process.Signal(syscall.SIGTERM) != nil || !lines.Scan() || lines.Text() != "stopped" {
		t.Error("runner missed SIGTERM")
	}
	if err := cmd.Wait(); err == nil {
		t.Error("stop reported as revocation")
	}
}
