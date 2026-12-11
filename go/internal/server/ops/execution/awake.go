package execution

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"guildbotics/go/internal/base"
)

var awakeWarning sync.Once

// HoldAwake inhibits idle sleep until the command or service releases it.
// The entry resolves the platform program; it inherits no host variables.
func HoldAwake(program, directory string, log *slog.Logger) func() {
	warn := func() {
		awakeWarning.Do(func() {
			log.Warn(base.T("en", "app_api.errors.keep_awake_unavailable"))
		})
	}
	if program == "" {
		warn()
		return func() {}
	}
	args := []string{"-i"}
	linux := runtime.GOOS == "linux"
	if linux {
		args = []string{"--what=idle:sleep", "--who=GuildBotics", "--why=GuildBotics is running", "--mode=block", "/bin/cat"}
	}
	cmd := base.Command(context.Background(), program, args, []string{}, directory)
	var pipe io.WriteCloser
	if linux {
		var err error
		pipe, err = cmd.StdinPipe()
		if err != nil {
			warn()
			return func() {}
		}
	}
	if err := cmd.Start(); err != nil {
		if pipe != nil {
			_ = pipe.Close()
		}
		warn()
		return func() {}
	}
	done := make(chan struct{})
	var releasing atomic.Bool
	go func() {
		defer close(done)
		if cmd.Wait() != nil && linux && !releasing.Load() {
			warn()
		}
	}()
	return func() {
		releasing.Store(true)
		if pipe != nil {
			_ = pipe.Close()
		} else {
			_ = cmd.Process.Kill()
		}
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			_ = cmd.Process.Kill()
			<-done
		}
	}
}
