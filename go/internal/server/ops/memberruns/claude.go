package memberruns

import (
	"path/filepath"
	"time"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/server/ops/commands"
)

// claudeWork is what a run of Claude Code asks of the machine that takes it.
// Read as each machine asks: a waiting run follows a changed choice or login.
type claudeWork struct {
	data, pkg, contract string
	uses                []string
	// built is why the Hub's own machine has no environment of the tool yet.
	built func() error
}

// runnerClaude is what a runner told of Claude Code there, with the report that
// says which environments it holds.
type runnerClaude struct {
	environment.ClaudeLogin
	report ci.RunnerReport
	// underway is whether an environment not built yet is still to come: the
	// runner has not told that its preparation failed.
	underway bool
}

// claudeRun is what run asks of its machine; nil when it runs no Claude Code.
func claudeRun(run commands.Placing, device *environment.Device) *claudeWork {
	if run.Command.Claude == nil {
		return nil
	}
	return &claudeWork{run.Host.Data, run.Host.Package, run.Command.Claude.Contract, run.Uses, func() error {
		_, err := device.Boot(run.Command.Tools)
		return err
	}}
}

// allowed is whether the person lets the machine do the work.
func (w *claudeWork) allowed(machine string) bool {
	choices, err := environment.ReadChoices(w.data, w.pkg)
	return err == nil && choices.Allowed(machine, environment.ClaudeTool, "", w.uses...) == nil
}

// ClaudeMachines are how Claude Code stands on the machines the person chose
// for it.
func (h *Hub) ClaudeMachines(data, pkg string) ([]environment.ClaudeMachine, error) {
	choices, err := environment.ReadChoices(data, pkg)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	machines := []environment.ClaudeMachine{}
	for _, machine := range choices.ClaudeMachines() {
		contract, _, _ := choices.Claude(machine)
		state := h.claudeState(data, contract, machine)
		if machine != HubRunner && h.clock().Now().Sub(h.runnerSeen[machine]) >= ci.MemberLeaseSecs*time.Second {
			// What a machine told before it went away may have changed there.
			state = ""
		}
		machines = append(machines, environment.ClaudeMachine{Machine: machine, State: state})
	}
	return machines, nil
}

// claudeState is how the login of contract stands on machine, "" when it has
// not said; h.mu is held.
func (h *Hub) claudeState(data, contract, machine string) environment.ClaudeState {
	login, told, err := h.claudeLogin(data, contract, machine)
	switch {
	case err != nil:
		return environment.ClaudeCheckFailed
	case !told:
		return ""
	case login.Contract != contract:
		return environment.ClaudeNotSetUp
	case (login.State == environment.ClaudeReady || login.State == environment.ClaudePreparing) && h.claudeRefused[machine] == login.ID:
		return environment.ClaudeRefused
	}
	return login.State
}

// claudeStands is how Claude Code stands on machine for the work w: whether the
// machine can run it, and whether the environment that w needs is built there,
// whatever became of the others. h.mu is held.
func (h *Hub) claudeStands(w *Work, machine string) environment.ClaudeState {
	state := h.claudeState(w.claude.data, w.claude.contract, machine)
	built := machine == HubRunner && w.claude.built() == nil
	if machine != HubRunner && state != "" {
		report := h.claude[machine].report
		if _, declared := w.checkout.Snapshot.digest(report.Architecture); !declared {
			return environment.ClaudeOtherCPU
		}
		_, built = w.checkout.Snapshot.on(machine, &report)
	}
	switch {
	case state != environment.ClaudeReady && state != environment.ClaudePreparing:
		return state
	case built:
		return environment.ClaudeReady
	}
	return environment.ClaudePreparing
}

// claudeBusy is whether Claude Code works on machine: its login serves one run
// at a time. h.mu is held.
func (h *Hub) claudeBusy(machine string) bool {
	for _, run := range h.active {
		if run.work.claude != nil && run.place.Runner() == machine {
			return true
		}
	}
	return false
}

// claudeLogin is what machine told of its login of contract; h.mu is held.
func (h *Hub) claudeLogin(data, contract, machine string) (login environment.ClaudeLogin, told bool, err error) {
	if machine == HubRunner {
		login, err = environment.ReadClaudeLogin(filepath.Join(data, "msb"), contract)
		return login, true, err
	}
	runner, told := h.claude[machine]
	return runner.ClaudeLogin, told, nil
}

// claudeHere is why the Hub's own machine does not take the work now, where
// there is no other.
func (h *Hub) claudeHere(w *claudeWork) environment.ClaudeUnready {
	h.mu.Lock()
	defer h.mu.Unlock()
	if state := h.claudeStands(&Work{claude: w}, HubRunner); state != environment.ClaudeReady {
		return environment.ClaudeUnready{{Machine: HubRunner, State: state}}
	}
	return nil
}

// claudeOn is the login the work w, placed on machine, has there: the disk it
// is on, and refused, which keeps such work away from the machine until the
// person checks the login or signs in again. Nothing for other work.
func (h *Hub) claudeOn(w *claudeWork, machine string) (refused func(), disk string) {
	if w == nil {
		return nil, ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	login, _, _ := h.claudeLogin(w.data, w.contract, machine)
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.claudeRefused[machine] = login.ID
	}, login.Disk
}
