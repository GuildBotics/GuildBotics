package hubcli

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics"
	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
)

func TestRustCLIOutput(t *testing.T) {
	t.Parallel()
	for _, build := range []struct{ fixture, role string }{{"hub", "guildbotics"}, {"client", "client"}} {
		t.Run(build.fixture, func(t *testing.T) {
			t.Parallel()
			env := basetest.NewEnv(t).With("LANGUAGE", "en")
			payload, err := os.ReadFile(filepath.Join("..", "cli", "testdata", build.fixture+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var rows []struct {
				Args           []string `json:"args"`
				Code           int      `json:"code"`
				Stdout, Stderr string
			}
			if err := json.Unmarshal(payload, &rows, json.MatchCaseInsensitiveNames(true)); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				path := row.Args[:len(row.Args)-1]
				forms := [][]string{row.Args}
				if row.Args[len(row.Args)-1] == "-h" {
					forms = append(forms, append(slices.Clone(path), "--help"), append([]string{"help"}, path...))
				}
				for _, args := range forms {
					t.Run(strings.Join(args, " "), func(t *testing.T) {
						cmd := basetest.Command(t, build.role, env, args...)
						cmd.Args[0] = "guildbotics"
						var stdout, stderr bytes.Buffer
						cmd.Stdout, cmd.Stderr = &stdout, &stderr
						err := cmd.Run()
						code := 0
						if exit, ok := errors.AsType[*exec.ExitError](err); ok {
							code = exit.ExitCode()
						} else if err != nil {
							t.Fatal(err)
						}
						want := strings.ReplaceAll(row.Stdout, "0.1.0+<commit>", base.BuildVersion())
						if stdout.String() != want || stderr.String() != row.Stderr || code != row.Code {
							t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q, stderr %q", code, &stdout, &stderr, row.Code, want, row.Stderr)
						}
					})
				}
			}
		})
	}
}

func TestRunnerHelpShowsEndpointsButHidesCredentials(t *testing.T) {
	t.Parallel()
	env := basetest.NewEnv(t).With("GUILDBOTICS_RUNNER_URL", "http://127.0.0.1:8932",
		"GUILDBOTICS_RUNNER_TOKEN", "synthetic-token", "GUILDBOTICS_CODE_HOST_DATA_DIR", "/fixture/code")
	cmd := basetest.Command(t, "guildbotics", env, "runner", "--help")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if !bytes.Contains(output, []byte("[env: GUILDBOTICS_RUNNER_URL=http://127.0.0.1:8932]")) ||
		!bytes.Contains(output, []byte("[env: GUILDBOTICS_CODE_HOST_DATA_DIR=/fixture/code]")) ||
		!bytes.Contains(output, []byte("[env: GUILDBOTICS_RUNNER_TOKEN]")) ||
		bytes.Contains(output, []byte("synthetic-token")) {
		t.Fatalf("runner help does not preserve environment display: %s", output)
	}
}

func TestRunOptionsAndMemberGrammarMatchTheCatalog(t *testing.T) {
	t.Parallel()
	raw, err := guildbotics.Assets.ReadFile("guildbotics/templates/member/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Options []string `json:"options"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	help, err := basetest.Command(t, "guildbotics", basetest.NewEnv(t), "run", "--help").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--person", "--cwd", "--resume", "--cancel", "--help"}
	for _, flag := range want {
		if !bytes.Contains(help, []byte(flag)) || !slices.Contains(catalog.Options, flag) {
			t.Errorf("run option %s missing from help or catalog", flag)
		}
	}
}
