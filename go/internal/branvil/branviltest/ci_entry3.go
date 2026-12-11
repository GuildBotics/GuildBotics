package branviltest

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/runner"
)

// The Hub's own runner as a child process of the test binary, the owner's
// CI settings, and JSON comparisons of the CI entry tests of settings, the
// runner loop and the fixtures.

// hubRunnerVariable makes the test binary, started as `<binary> runner …`,
// the real runner process (guildbotics runner) instead of the tests; its
// value is the git the runner checks sources out with.
const hubRunnerVariable = "GB_TEST_HUB_RUNNER_GIT"

// HubRunnerChild is the Hub runner a supervisor starts in tests: the test
// binary serving claims as `guildbotics runner` does, with the runtime home
// of the service's configuration (`[ci.microsandbox] home`).
func HubRunnerChild(t testing.TB) branvil.HubRunner {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return branvil.HubRunner{Program: binary, Env: []string{hubRunnerVariable + "=" + GitPath(t)}}
}

// IsolatedRuntime is the `[ci.microsandbox]` table that gives the Hub's
// runner a runtime home of its own under dir, where no runtime is
// installed.
func IsolatedRuntime(dir string) string {
	return "\n[ci.microsandbox]\nhome = " + strconv.Quote(filepath.Join(dir, "msb-home")) + "\n"
}

// CISettings are the owner's CI settings.
func (w *World) CISettings() J {
	w.T.Helper()
	return w.OK("/admin/ci", w.Owner)
}

// RunnerRow is the row of runner name in view (the CI settings or the
// diagnostics).
func RunnerRow(t testing.TB, view J, name string) J {
	t.Helper()
	for _, row := range view.Items("runner", "runners") {
		if row.S("name") == name {
			return row
		}
	}
	t.Fatalf("no runner %s in %v", name, view)
	return J{}
}

// Same reports whether got is the JSON text want, as a value.
func Same(got J, want string) bool {
	var v any
	if err := json.Unmarshal([]byte(want), &v); err != nil {
		panic(err)
	}
	return reflect.DeepEqual(got.V, v)
}

// serveAsHubRunner runs the real runner process when the supervisor
// started the test binary as its runner child.
func init() {
	git := os.Getenv(hubRunnerVariable)
	if git == "" || len(os.Args) < 2 || os.Args[1] != "runner" {
		return
	}
	flags := flag.NewFlagSet("runner", flag.ContinueOnError)
	url := flags.String("url", "", "")
	data := flags.String("data-dir", "", "")
	config := flags.String("config", "", "")
	if err := flags.Parse(os.Args[2:]); err != nil {
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := filepath.Dir(*data)
	code, err := runner.Run(ctx, runner.Options{
		Command: runner.Command{Kind: runner.Serve}, URL: *url, Token: os.Getenv("GUILDBOTICS_RUNNER_TOKEN"),
		Config: *config, DataDir: *data, RunnerHome: filepath.Join(root, "hub-runner"), Dir: root, Git: git,
	}, *url, *data, nil)
	if err != nil {
		os.Stderr.WriteString("runner: " + err.Error() + "\n")
	}
	os.Exit(code)
}
