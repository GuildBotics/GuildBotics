//go:build !darwin || cgo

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
