package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/runner"
)

// Options are the parsed runner options with the environment defaults.
func (a RunnerArgs) Options(path string, env base.LookupEnv) runner.Options {
	options := runner.Options{WorkDir: a.WorkDir, URL: a.URL, Token: a.Token, Config: a.Config, DataDir: a.DataDir}
	switch path {
	case "runner pull":
		options.Command = runner.Command{Kind: runner.Pull, Image: a.Pull.Image}
	case "runner doctor":
		options.Command.Kind = runner.Doctor
	}
	for _, entry := range []struct {
		Name string
		Flag *string
	}{
		{"GUILDBOTICS_RUNNER_URL", &options.URL},
		{"GUILDBOTICS_RUNNER_TOKEN", &options.Token},
		{"GUILDBOTICS_CODE_HOST_DATA_DIR", &options.DataDir},
	} {
		if *entry.Flag == "" {
			*entry.Flag, _ = env(entry.Name)
		}
	}
	return options
}

// HCS stages upper layers in the process temporary directory. Only the
// windows-image command changes TMP, after the client validates the ACL.
func windowsImportTemp(dir string) (string, error) {
	if err := os.Setenv("TMP", dir); err != nil {
		return "", err
	}
	return os.TempDir(), nil
}

// runRunner runs `guildbotics runner`: join enrolls this machine, the rest
// run against the forwarded Hub once this build is the Hub's.
func runRunner(ctx context.Context, args []string, model RunnerArgs, command string, env client.Environment, stdout, stderr io.Writer) int {
	options := model.Options(command, env.Lookup)
	m := machine(env, stdout, stderr)
	if command == "runner windows-image" {
		image := model.WindowsImage
		return outcome(stderr, client.RegisterWindowsImage(ctx, m, image.Reference, image.Digest, image.Source, windowsImportTemp))
	}
	if command == "runner windows-setup" {
		return outcome(stderr, client.InstallWindowsRunner(ctx, m, model.WindowsSetup.SHA256, model.WindowsSetup.ReleaseKey, model.WindowsSetup.Subnet, model.WindowsSetup.DNS))
	}
	if options.Command.Kind == runner.Serve || !client.ProtectedRunner() {
		var prepare func(executable string) (string, error)
		if options.Command.Kind == runner.Serve {
			prepare = func(executable string) (string, error) {
				server, token, err := client.RunnerUpdateServer(ctx, options, m)
				if err != nil {
					return "", err
				}
				return client.PrepareRunnerUpdate(ctx, env, executable, server, token, stderr)
			}
		}
		if code, resumed := update(ctx, args, nil, env, stdout, stderr, prepare); resumed {
			return code
		}
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := client.ServeRunner(ctx, options, m)
	if err != nil {
		fmt.Fprintln(stderr, "Error: "+err.Error())
		return max(code, 1)
	}
	return code
}
