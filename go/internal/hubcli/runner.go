package hubcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/cli"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
)

func (e cliEntry) localRunner(ctx context.Context, path string, args cli.RunnerArgs) (int, bool) {
	options := args.Options(path, os.LookupEnv)
	if options.Command.Kind == runner.Join {
		return 0, false
	}
	data, running, err := e.running()
	if err != nil {
		return e.outcome(err), true
	}
	if running == nil {
		return 0, false
	}
	dir, err := codeHostDirectory(data)
	if err != nil {
		return e.outcome(err), true
	}
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return e.outcome(err), true
	}
	options.VMHome, options.RuntimeFiles = filepath.Join(data, "msb"), host.RuntimeFiles()
	options.RunnerHome = filepath.Join(filepath.Dir(data), "runner")
	options.Dir, _ = os.Getwd()
	options.Git, _ = exec.LookPath("git")
	options.Stdout, options.Stderr = e.stdout, e.stderr
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := runner.Run(ctx, options, "http://127.0.0.1:"+strconv.Itoa(port), dir, func(ctx context.Context) (string, error) {
		_, token, err := e.localOwner(ctx, data)
		return token, err
	})
	if errors.Is(err, runner.ErrVersionChanged) {
		err = errors.New(base.T(e.language, "cli.server.runner_version_changed"))
	}
	if err != nil {
		fmt.Fprintln(e.stderr, "Error: "+err.Error())
		return max(code, 1), true
	}
	return code, true
}
