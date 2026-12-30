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
// for it. Login status follows the install choice. Usage follows the saved
// readers, including those waiting for renewed consent.
func (h *Hub) ClaudeMachines(data, pkg string, readers bool) ([]environment.ClaudeMachine, error) {
	choices, err := environment.ReadChoices(data, pkg)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	machines := []environment.ClaudeMachine{}
	selection := choices.View(environment.ClaudeTool)
	for _, machine := range selection.Machines {
		contract, _, here := choices.Claude(machine)
		if readers && !choices.ClaudeUsageSelected(machine) || !readers && !here {
			continue
		}
		row := environment.ClaudeMachine{Machine: machine}
		if readers && (selection.Outdated || !here) {
			row.Outdated = true
			machines = append(machines, row)
			continue
		}
		login := h.claudeState(data, contract, machine)
		row.State = login.State
		if readers && login.State == environment.ClaudeReady {
			if machine == HubRunner {
				row.Usage, row.FailedAt = environment.ClaudeReading(filepath.Join(data, "msb"), login)
			} else {
				remote := h.claude[machine].report.MemberRuns.Claude
				row.Usage, row.FailedAt = remote.Usage, remote.UsageFailedAt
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

type bootSize struct {
	cpus                             uint8
	memory, parallel, reserve, slots uint32
}

func (s bootSize) charge() uint64 { return uint64(s.slots) * uint64(s.memory) }

// Limit by both the latest sample and the budget before the first
// shared boot. A sample can already reflect some or all of those VMs.
func (c *candidate) freeCommit() uint64 {
	available := subSaturating(c.commitBudget, c.reserved)
	return subSaturating(available, subSaturating(c.usage.MemoryMiB, c.shared))
}

func (c *candidate) size() bootSize {
	l := c.limits
	memory := ci.Capacity(c.machine, l).MemoryMiB
	if c.machine.Commit != nil {
		memory = min(memory, c.freeCommit(), subSaturating(c.machine.AvailableMemoryMiB, l.MemoryReserveMiB(c.machine.TotalMemoryMiB)))
	}
	slots := min(uint64(l.MaxMemberRuns), min(memory, math.MaxUint32)/uint64(max(1, l.MemberMemoryMiB)))
	return bootSize{l.MemberCPUs, l.MemberMemoryMiB, l.MaxMemberRuns, l.MemoryReservePercent, uint32(slots)}
}

type bootPlan struct {
	size         bootSize
	commitBudget uint64
	declaration  string
	running      uint32
	eligible     map[*Work]bool
	blocked      bool
}

func (w *Work) group() string {
	if w.claude != nil {
		return "claude"
	}
	return w.workspace
}

func (w *Work) configKey() string {
	if w.claude != nil {
		return w.claude.contract + "\x00" + w.claude.declaration
	}
	return w.declaration
}

// Queue a changed declaration behind active work in its own VM only.
func (h *Hub) planBoots(c *candidate) {
	c.boots = map[string]*bootPlan{}
	c.commitBudget = math.MaxUint64
	for _, a := range h.active {
		w := a.work
		if a.place.Runner() != c.name || w.group() == "" {
			continue
		}
		b := c.boots[w.group()]
		if b == nil {
			c.commitBudget = min(c.commitBudget, w.commitBudget)
			c.reserved += w.size.charge()
			size := c.size()
			size.slots = w.size.slots
			b = &bootPlan{size: w.size, commitBudget: w.commitBudget, blocked: size != w.size, declaration: w.configKey(), eligible: map[*Work]bool{}}
			c.boots[w.group()] = b
		}
		b.running++
		c.shared += w.allocation.MemoryMiB
	}
	if c.machine.Commit != nil {
		// Each new boot records the tighter ceiling. Charge earlier VMs
		// once, even when the current sample already accounts for them.
		c.commitBudget = min(c.commitBudget, addSaturating(c.machine.Commit.AvailableMiB, c.reserved))
	}
	for _, wait := range h.waiting {
		w := wait.work
		if w.group() == "" || !c.runs(w, h) {
			continue
		}
		b := c.boots[w.group()]
		if b == nil {
			b = &bootPlan{size: c.size(), declaration: w.configKey(), eligible: map[*Work]bool{}}
			c.boots[w.group()] = b
		}
		if b.declaration != w.configKey() {
			b.blocked = true
		}
		if !b.blocked {
			b.eligible[w] = true
		}
	}
}

// Size the VM at selection, after earlier provisional assignments.
func (c *candidate) prepareBoot(w *Work) *bootPlan {
	b := c.boots[w.group()]
	if b != nil && b.running == 0 {
		size := c.size()
		// Leave room for another workspace when the first VM would
		// consume the entire Windows commit allowance.
		if c.machine.Commit != nil && w.claude == nil && c.reserved == 0 && size.slots > 1 && c.freeCommit()-size.charge() < uint64(size.memory) {
			size.slots--
		}

		b.size, b.commitBudget = size, c.commitBudget
	}
	return b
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

// RequestClaudeUsage leaves one request for the next 20-second poll.
func (h *Hub) RequestClaudeUsage(machine string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.usageRequests[machine] = h.clock().Now().Add(25 * time.Second)
}
