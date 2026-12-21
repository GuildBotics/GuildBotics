package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/vm"
)

var errCommit = errors.New("insufficient commit before VM boot")

func beforeCommands(err error) Outcome {
	if errors.Is(err, errCommit) {
		return Outcome{Kind: CommitDeferred, Reason: err.Error()}
	}
	return FailedToStart(err.Error())
}

func memorySnapshot(machine *ci.Machine) string {
	physical, commit := "unknown", "unknown"
	if machine != nil {
		physical = fmt.Sprint(machine.AvailableMemoryMiB)
		if machine.Commit != nil {
			commit = fmt.Sprint(machine.Commit.AvailableMiB)
		}
	}
	return "physical_available_mib=" + physical + " commit_available_mib=" + commit
}

// Serialize the check and boot on commit-reporting hosts so two starts
// cannot spend the same sample. Running VMs need no local reservation.
func (m *Microsandbox) startVM(ctx context.Context, job *JobRun, spec vm.Job, start func(context.Context, vm.Job) (*vm.Machine, error), log chan<- []byte) (*vm.Machine, error) {
	before := m.Machine()
	if before != nil && before.Commit != nil {
		select {
		case m.boot <- struct{}{}:
			defer func() { <-m.boot }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		// Allow transient pressure to clear, but bound the wait if the host
		// stays busy so the Hub can retry elsewhere.
		deadline := time.NewTimer(30 * time.Second)
		defer deadline.Stop()
		for waiting := false; ; waiting = true {
			before = m.Machine()
			if before == nil || before.Commit == nil {
				break
			}
			need := ci.PendingCommitMiB(job.MemoryMiB)
			if job.RAMLimits != nil {
				need += job.RAMLimits.MemoryReserveMiB(before.TotalMemoryMiB)
			}
			if before.Commit.AvailableMiB >= need {
				break
			}
			if !waiting {
				say(log, fmt.Sprintf("waiting for commit_required_mib=%d %s", need, memorySnapshot(before)))
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-deadline.C:
				return nil, fmt.Errorf("%w: commit_required_mib=%d %s", errCommit, need, memorySnapshot(before))
			case <-time.After(time.Second):
			}
		}
	}
	machine, err := start(ctx, spec)
	if err != nil {
		say(log, "VM boot failed: before "+memorySnapshot(before)+"; after "+memorySnapshot(m.Machine()))
	}
	return machine, err
}
