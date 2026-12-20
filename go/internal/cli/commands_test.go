package cli

import (
	"io"
	"testing"
)

func TestRunnerFlagsOverrideTheServiceEnvironment(t *testing.T) {
	t.Parallel()
	var grammar Commands
	env := func(name string) (string, bool) {
		value, found := map[string]string{"GUILDBOTICS_RUNNER_TOKEN": "fixture-token", "GUILDBOTICS_RUNNER_URL": "http://127.0.0.1:8972", "GUILDBOTICS_CODE_HOST_DATA_DIR": "/fixture/data"}[name]
		return value, found
	}
	path, code := Parse(&grammar, []string{"runner", "--url", "http://127.0.0.1:8973", "--work-dir", "/fixture/work"}, io.Discard, io.Discard, false)
	opts := grammar.Runner.Options(path, env)
	if code != 0 || opts.NeedsToken() || opts.URL != "http://127.0.0.1:8973" || opts.WorkDir != "/fixture/work" || opts.DataDir != "/fixture/data" || opts.Token != "fixture-token" {
		t.Fatalf("runner's explicit arguments and service environment did not combine")
	}
}

func TestWindowsImageRegistration(t *testing.T) {
	var grammar Commands
	path, code := Parse(&grammar, []string{"runner", "windows-image", "ci/windows:dev", "sha256:abc"}, io.Discard, io.Discard, false)
	if code != 0 || path != "runner windows-image" {
		t.Fatal(path, code)
	}
}

func TestWindowsSetupKeepsNetworkPreparationExplicit(t *testing.T) {
	t.Parallel()
	for _, withNetwork := range []bool{false, true} {
		args := []string{"runner", "windows-setup", "fixture-digest", "fixture-key"}
		if withNetwork {
			args = append(args, "--subnet", "10.20.30.0/24", "--dns", "1.1.1.1")
		}
		var grammar Commands
		path, code := Parse(&grammar, args, io.Discard, io.Discard, false)
		opt := grammar.Runner.WindowsSetup
		if code != 0 || path != "runner windows-setup" || opt == nil || opt.SHA256 != "fixture-digest" || opt.ReleaseKey != "fixture-key" || (opt.Subnet != "") != withNetwork || (opt.DNS != "") != withNetwork {
			t.Fatal(path, code, opt)
		}
	}
}
