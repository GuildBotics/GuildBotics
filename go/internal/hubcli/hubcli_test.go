package hubcli

import (
	"os"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/cli"
)

func TestMain(m *testing.M) {
	basetest.Main(m, map[string]func() int{
		"guildbotics": func() int { return Run(os.Args[1:], os.Stdout, os.Stderr) },
		"client":      func() int { return cli.RunClient(os.Args[1:], os.Stdin, os.Stdout, os.Stderr) },
	})
}

// Reexecuted CLI fixtures run one command each. Avoid the race runtime's
// fixed post-main delay in each child while keeping race reporting enabled.
func cliTestEnv(t *testing.T) basetest.Env {
	return basetest.NewEnv(t).With("GORACE", "atexit_sleep_ms=0")
}

func TestTheLanguageIsTheFirstGettextVariableNamingOne(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"LANGUAGE": "ja:en", "LANG": "en_US.UTF-8"}, "ja"},
		{map[string]string{"LANGUAGE": "", "LC_ALL": "C", "LANG": "ja_JP.UTF-8"}, "en"},
		{map[string]string{"LC_MESSAGES": "ja_JP.UTF-8"}, "ja"},
		{map[string]string{}, "en"},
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
