// Package host samples the runner's machine for the Hub and the host's CPU,
// I/O and memory used by each attempt and phase. A value that could not be
// read stays unknown (nil), never zero.
package host

import (
	"math"

	"guildbotics/go/internal/runner/ci"
)

// memory is the machine's memory in MiB; commit is the memory it can still
// commit, where the host limits that (Windows).
type memory struct {
	total, available uint64
	commit           *uint64
}

// SampleDisk returns the most constrained VM filesystem.
func SampleDisk(homes ...string) *ci.Disk {
	var disk *ci.Disk
	for _, home := range homes {
		if home == "" {
			continue
		}
		if d := sampleDisk(home); d != nil && (disk == nil || d.Available < disk.Available) {
			disk = d
		}
	}
	return disk
}

// SampleMachine is the machine's logical CPUs and memory, or nil when they
// cannot be read. startedAttempts, called only when the host reports commit
// memory, lists the attempts whose microVMs that sample already includes;
// nil is none.
func SampleMachine(startedAttempts func() []string) *ci.Machine {
	mem, ok := memoryMiB()
	if !ok {
		return nil
	}
	cpus, ok := logicalCPUs()
	if !ok || cpus > math.MaxUint32 || mem.total == 0 || mem.available > mem.total {
		return nil
	}
	machine := &ci.Machine{
		LogicalCPUs:        uint32(cpus),
		TotalMemoryMiB:     mem.total,
		AvailableMemoryMiB: mem.available,
	}
	if mem.commit != nil {
		started := []string{}
		if startedAttempts != nil {
			started = startedAttempts()
		}
		machine.Commit = &ci.CommitMemory{AvailableMiB: *mem.commit, StartedAttempts: started}
	}
	return machine
}
