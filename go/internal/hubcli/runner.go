package hubcli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/cli"
	"guildbotics/go/internal/client"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

func (e cliEntry) localRunner(ctx context.Context, path string, args cli.RunnerArgs) (int, bool) {
	options := args.Options(path, os.LookupEnv)
	data, running, err := e.running()
	if err != nil {
		return e.outcome(err), true
	}
	if running == nil {
		return 0, false
	}
	dir, err := codeHostDirectory(os.LookupEnv, data)
	if err != nil {
		return e.outcome(err), true
	}
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return e.outcome(err), true
	}
	options.RuntimeFiles = host.RuntimeFiles()
	options.RunnerHome = filepath.Join(filepath.Dir(data), "runner")
	options.Git, _ = exec.LookPath("git")
	options.UserHome, options.Language = base.UserHome(os.LookupEnv), e.language
	options.Stdout, options.Stderr = e.stdout, e.stderr
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := runner.Configured(ctx, options, "http://127.0.0.1:"+strconv.Itoa(port), dir, func(_ context.Context, s *runner.Settings) error {
		s.MemberSnapshots = []string{environment.SnapshotsDir(s.MsbHome)}
		return client.ProtectRunnerStorage(s.RunnerHome, filepath.Dir(data), e.language, "work", "msb-home")
	})
	if errors.Is(err, runner.ErrVersionChanged) {
		err = errors.New(base.T(e.language, "cli.server.runner_version_changed"))
	}
	if err != nil {
		fmt.Fprintln(e.stderr, "Error: "+ci.RunnerError(err, e.language).Error())
		return max(code, 1), true
	}
	return code, true
}

// The SDK binds one home per process. Keep the Hub's own data/msb separate
// from the supervised runner's images, including while the runner is off.
func executeRunner(ctx context.Context, program string, op branvil.RunnerOperation) (result branvil.RunnerResult, err error) {
	raw, err := json.Marshal(op)
	if err != nil {
		return result, err
	}
	cmd := exec.CommandContext(ctx, program, "__runner-executor")
	cmd.Stdin = bytes.NewReader(raw)
	var message bytes.Buffer
	cmd.Stderr = &message
	out, err := cmd.Output()
	if err != nil {
		return result, fmt.Errorf("%w: %s", err, message.String())
	}
	err = json.Unmarshal(out, &result)
	return
}

func runnerExecutor(stdout, stderr io.Writer) int {
	var op branvil.RunnerOperation
	err := json.UnmarshalRead(os.Stdin, &op)
	if err == nil {
		ctx := context.Background()
		runtime, problem := (&microVMs{home: op.Home}).open(ctx)
		ms := executor.NewMicrosandbox(executor.Options{
			Home: op.Home, Snapshots: []string{environment.SnapshotsDir(op.Home)},
			Runner: branvil.HubRunnerName, Runtime: runtime, RuntimeError: problem,
		})
		var result branvil.RunnerResult
		result, err = op.Run(ctx, ms)
		if err == nil {
			err = json.MarshalWrite(stdout, result)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
