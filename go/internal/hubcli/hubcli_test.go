package hubcli

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/cli"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/vm/vmtest"
)

func TestMain(m *testing.M) {
	if root := os.Getenv("GB_TEST_RELEASES"); root != "" {
		http.DefaultTransport = http.NewFileTransportFS(os.DirFS(root))
	}
	basetest.Main(m, map[string]func() int{
		"relocation-runtime": func() int { return vmtest.Checked(relocationRuntime) },
		"upgrade-fixture":    fixtureUpgrade,
		"guildbotics":        func() int { return Run(os.Args[1:], os.Stdout, os.Stderr) },
		"blocked-build": func() int {
			f, err := os.Create(os.Getenv("GB_TEST_BLOCK_BUILD"))
			if err != nil {
				panic(err)
			}
			defer f.Close()
			time.Sleep(time.Minute)
			return 1
		},
		"client-build": func() int {
			buildClient = fixtureClientBuild
			return Run(os.Args[1:], os.Stdout, os.Stderr)
		},
		"client": func() int { return cli.RunClient(os.Args[1:], os.Stdin, os.Stdout, os.Stderr) },
	})
}

func TestServerStartRefusesAnExplicitlyEmptyCodeHostDirectory(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t)
	work := t.TempDir()
	port := strconv.Itoa(freePort(t))
	cmd := basetest.Command(t, "guildbotics", env.With(
		"GUILDBOTICS_HOME", filepath.Join(env.Home, "machine"),
		"GUILDBOTICS_CODE_HOST_DATA_DIR", "", protocol.PortEnv, port, "LANGUAGE", "en"), "server", "start")
	cmd.Dir = work
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	var err error
	select {
	case err = <-exited:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
		t.Fatalf("server did not reject the empty data directory: %s", &stderr)
	}
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 ||
		!strings.Contains(stderr.String(), "GUILDBOTICS_CODE_HOST_DATA_DIR is empty") {
		t.Fatalf("server start: %v\nstderr: %s", err, &stderr)
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("working directory was touched: %v, %v", entries, err)
	}
}

// Reexecuted CLI fixtures run one command each. Avoid the race runtime's
// fixed post-main delay in each child while keeping race reporting enabled.
func cliTestEnv(t *testing.T) basetest.Env {
	return basetest.NewEnv(t).With("GORACE", "atexit_sleep_ms=0")
}

// freePort is a loopback port nothing listens on, so a server a test starts
// never meets one this machine already uses, such as a client's forward.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// realTempDir is t.TempDir as the product resolves it: macOS reaches the
// temporary directory through /var, a link to /private/var.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// With no variable naming one, the OS setting decides, which a test leaves
// unread; base tests how a macOS setting is read.
func TestTheLanguageIsTheFirstGettextVariableNamingOne(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"LANGUAGE": "ja:en", "LANG": "en_US.UTF-8"}, "ja"},
		{map[string]string{"LANGUAGE": "", "LC_ALL": "C", "LANG": "ja_JP.UTF-8"}, "en"},
		{map[string]string{"LC_MESSAGES": "ja_JP.UTF-8"}, "ja"},
	} {
		if got := Language(func(name string) (string, bool) { v, ok := c.env[name]; return v, ok }); got != c.want {
			t.Errorf("%v: %s", c.env, got)
		}
	}
}

func TestServerStartRefusesAPortThatIsNoTCPPort(t *testing.T) {
	t.Parallel()
	env := basetest.NewEnv(t)
	cmd := basetest.Command(t, "guildbotics", env.With("GUILDBOTICS_HOME", env.Home+"/root", "GUILDBOTICS_SERVER_PORT", "http", "LANG", "ja_JP.UTF-8"), "server", "start")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	want := base.T("ja", "runtime.service_lock.invalid_port", "variable", "GUILDBOTICS_SERVER_PORT", "value", `"http"`)
	if cmd.ProcessState.ExitCode() != 1 || strings.TrimSpace(stderr.String()) != "Error: "+want {
		t.Errorf("%v: %q", err, stderr.String())
	}
	if _, err := os.Stat(env.Home + "/root"); err == nil {
		t.Error("the machine's records were touched")
	}
	cmd = basetest.Command(t, "guildbotics", env, "server", "start", "--other")
	if err := cmd.Run(); cmd.ProcessState.ExitCode() != 2 {
		t.Errorf("an unknown option: %v", err)
	}
}

func TestServerRejectsRetiredRunnerPaths(t *testing.T) {
	for _, key := range []string{"[ci.executor]\nwork_dir", "[ci.microsandbox]\nhome"} {
		env := cliTestEnv(t)
		host := t.TempDir()
		writeFixture(t, filepath.Join(host, "config.toml"), key+" = 'old'\n", 0600)
		cmd := basetest.Command(t, "guildbotics", env.With(base.HomeEnv, env.Home, "GUILDBOTICS_CODE_HOST_DATA_DIR", host,
			protocol.PortEnv, strconv.Itoa(freePort(t))), "server", "start")
		timer := time.AfterFunc(15*time.Second, func() { cmd.Cancel() })
		out, err := cmd.CombinedOutput()
		timer.Stop()
		if err == nil || !strings.Contains(string(out), "[runner] data_dir") {
			t.Fatalf("%s: %v %s", key, err, out)
		}
	}
}
