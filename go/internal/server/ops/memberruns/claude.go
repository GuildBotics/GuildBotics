package memberruns

import (
	"encoding/json/v2"
	"math"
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
	declaration         string
	target              *environment.Claude
	size                claudeSize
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
	view := device.View("")
	declaration, _ := json.Marshal([]any{device.Image, view.Network, view.DNS}, json.Deterministic(true))
	return &claudeWork{data: run.Host.Data, pkg: run.Host.Package, contract: run.Command.Claude.Contract, declaration: string(declaration), target: run.Command.Claude, built: func() error {
		_, err := device.Boot(run.Command.Tools)
		return err
	}}
}

// allowed is whether the person lets the machine do the work.
func (w *claudeWork) allowed(machine string) bool {
	choices, err := environment.ReadChoices(w.data, w.pkg)
	return err == nil && choices.Allowed(machine, environment.ClaudeTool, "") == nil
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
		login := h.claudeState(data, contract, machine)
		row := environment.ClaudeMachine{Machine: machine, State: login.State}
		if login.State == environment.ClaudeReady {
			if machine == HubRunner {
				row.Usage = environment.ClaudeReading(filepath.Join(data, "msb"), login)
			} else {
				row.Usage = h.claude[machine].report.MemberRuns.Claude.Usage
			}
		}
		if machine != HubRunner && h.clock().Now().Sub(h.runnerSeen[machine]) >= ci.MemberLeaseSecs*time.Second {
			// A disconnected machine has only a dated reading, no current state.
			row.State = ""
		}
		machines = append(machines, row)
	}
	return machines, nil
}

// claudeState is how the login of contract stands on machine, "" when it has
// not said; h.mu is held.
func (h *Hub) claudeState(data, contract, machine string) environment.ClaudeLogin {
	login, told, err := h.claudeLogin(data, contract, machine)
	switch {
	case err != nil:
		login.State = environment.ClaudeCheckFailed
	case !told:
		login.State = ""
	case login.Contract != contract:
		login.State = environment.ClaudeNotSetUp
	case (login.State == environment.ClaudeReady || login.State == environment.ClaudePreparing) && h.claudeRefused[machine] == login.ID:
		login.State = environment.ClaudeRefused
	}
	return login
}

// claudeStands is how Claude Code stands on machine for the work w: whether the
// machine can run it, and whether the environment that w needs is built there,
// whatever became of the others. h.mu is held.
func (h *Hub) claudeStands(w *Work, machine string) environment.ClaudeState {
	state := h.claudeState(w.claude.data, w.claude.contract, machine).State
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

type claudeSize struct {
	cpus                             uint8
	memory, parallel, reserve, slots uint32
}

func (c *candidate) size() claudeSize {
	l := c.limits
	memory := ci.Capacity(c.machine, l).MemoryMiB
	if c.machine.Commit != nil {
		memory = min(memory, subSaturating(c.machine.Commit.AvailableMiB, c.usage.MemoryMiB), subSaturating(c.machine.AvailableMemoryMiB, l.MemoryReserveMiB(c.machine.TotalMemoryMiB)))
	}
	slots := min(uint64(l.MaxMemberRuns), min(memory, math.MaxUint32)/uint64(max(1, l.MemberMemoryMiB)))
	return claudeSize{l.MemberCPUs, l.MemberMemoryMiB, l.MaxMemberRuns, l.MemoryReservePercent, uint32(slots)}
}

// Reserve the next boot for the oldest eligible request. Once a different
// declaration is waiting, later arrivals cannot prolong the current boot.
func (h *Hub) planClaude(c *candidate) {
	for _, a := range h.active {
		if w := a.work.claude; w != nil && a.place.Runner() == c.name {
			c.current = w
			c.committedClaude = addSaturating(c.committedClaude, a.work.allocation.MemoryMiB)
			c.running++
		}
	}
	size := c.size()
	if c.current != nil {
		old := c.current.size
		size.slots = old.slots
		if old != size {
			return
		}
	}
	c.boot = size
	for _, wait := range h.waiting {
		w := wait.work
		if w.claude == nil || !c.runs(w, h) {
			continue
		}
		if c.current == nil {
			c.current = w.claude
		}
		if c.current.contract != w.claude.contract || c.current.declaration != w.claude.declaration {
			break
		}
		if c.eligible == nil {
			c.eligible = map[*Work]bool{}
		}
		c.eligible[w] = true
	}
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
	}, "areas-" + login.Disk
}
