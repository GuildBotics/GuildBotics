package branvil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// The Hub supervises one runner child. Its CI switch is enforced by the
// claim endpoint, so it keeps reporting and finishing work when disabled.

// autoRunnerDisplayName is the supervised runner member's display name.
const autoRunnerDisplayName = "GuildBotics runner (automatic)"

// Restarts back off from supervisorBackoff to supervisorBackoffMax; a
// child that ran longer than supervisorSteady starts the backoff over.
const (
	supervisorBackoff    = 2 * time.Second
	supervisorBackoffMax = 120 * time.Second
	supervisorSteady     = 300 * time.Second
)

// mintRunnerToken mints the token of the next child. The previous child is
// gone (it ends with its service, or before the next start): the jobs it
// held are interrupted now, and queued again in their place ahead of the
// others, rather than when their leases run out, after the next child took
// others.
func (a *App) mintRunnerToken() (string, error) {
	at := now()
	type minted struct {
		token   string
		changed [][2]string
	}
	m, err := write(a.Store, func(w *store.Writer) (minted, error) {
		var member Member
		found, err := w.Get(store.Members, memberKey(HubRunnerName), &member)
		switch {
		case err != nil:
			return minted{}, err
		case found && member.Kind != MemberRunner:
			return minted{}, errConflict("The member %s exists and is not a runner; the automatic runner cannot use it.", HubRunnerName)
		case !found:
			if _, err := InsertMember(w, NewMember{Name: HubRunnerName, DisplayName: ptr(autoRunnerDisplayName), Kind: MemberRunner}); err != nil {
				return minted{}, err
			}
		}
		changed, err := InterruptRunning(w, ptr(HubRunnerName),
			"the automatic runner stopped before it finished (GuildBotics stopped, or the runner exited)", at)
		if err != nil {
			return minted{}, err
		}
		label := autoLabel
		if err := revokeAll(w, HubRunnerName, &label); err != nil {
			return minted{}, err
		}
		_, token, err := issueScopedToken(w, HubRunnerName, autoLabel, runnerScope)
		return minted{token, changed}, err
	})
	if err != nil {
		return "", err
	}
	a.publishChecks(m.changed)
	return m.token, nil
}

// nextBackoff is the wait after a child that ran for ran, the previous wait
// being backoff, and the wait after that.
func nextBackoff(backoff, ran time.Duration) (wait, next time.Duration) {
	if ran > supervisorSteady {
		backoff = supervisorBackoff
	}
	return backoff, min(backoff*2, supervisorBackoffMax)
}

// superviseHubRunner runs the Hub's runner child against the service at
// url, restarting it whenever it exits (CI disabled included), until ctx
// ends; sleep waits between starts, false when ctx ended.
func (a *App) superviseHubRunner(ctx context.Context, url string, sleep func(context.Context, time.Duration) bool) {
	log := a.ci.log
	backoff := supervisorBackoff
	for ctx.Err() == nil {
		started := time.Now()
		if err := a.runHubRunner(ctx, url); err != nil {
			log.Error("CI: cannot start the automatic runner: " + err.Error())
		}
		if ctx.Err() != nil {
			return
		}
		var wait time.Duration
		wait, backoff = nextBackoff(backoff, time.Since(started))
		if !sleep(ctx, wait) {
			return
		}
	}
}

// runHubRunner starts one child with a new token and waits for it to exit;
// the error is why it could not start.
func (a *App) runHubRunner(ctx context.Context, url string) error {
	token, err := a.mintRunnerToken()
	if err != nil {
		return errors.New(appError(err).Message)
	}
	hub := a.hubRunner()
	program, dir := hub.Program, a.Config.DataDir
	switch {
	case !filepath.IsAbs(program):
		return fmt.Errorf("the runner program %q is not an absolute path", program)
	case !filepath.IsAbs(dir):
		return fmt.Errorf("the data directory %q is not an absolute path", dir)
	}
	// The token goes in the child's environment, never its arguments, and
	// no failpoint reaches it.
	env := slices.DeleteFunc(slices.Clone(hub.Env), func(v string) bool {
		return strings.HasPrefix(v, "GUILDBOTICS_FAILPOINT=") || strings.HasPrefix(v, "GUILDBOTICS_RUNNER_TOKEN=")
	})
	cmd := base.Command(ctx, program,
		[]string{"runner", "--url", url, "--data-dir", dir},
		append(env, "GUILDBOTICS_RUNNER_TOKEN="+token), dir)
	// The service's stdout carries only its own notices. In a group of its
	// own, the child stops when the service stops it, not at a terminal's
	// Ctrl-C, which the service answers by draining.
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = groupAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	a.ci.log.Info(fmt.Sprintf("CI: started the automatic runner (pid %d)", cmd.Process.Pid))
	status := cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	a.ci.log.Warn(fmt.Sprintf("CI: the automatic runner exited (%v); restarting", status))
	// A dead child could not remove its microVMs.
	a.runnerStopped(HubRunnerName)
	if _, err := a.runExecutor(ctx, RunnerOperation{Action: "sweep"}); err != nil {
		a.ci.log.Warn("sweeping runner: " + err.Error())
	}
	return nil
}

// sleepFor waits d, false when ctx ended first.
func sleepFor(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
