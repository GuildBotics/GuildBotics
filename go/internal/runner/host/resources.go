package host

import (
	"math/big"
	"math/bits"
	"runtime"

	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/runner/ci"
)

// Process is one sample of a process's cumulative counters. A nil value
// could not be read, which is not zero. Callers may fill it from elsewhere
// than SampleProcess, such as a microVM's own metrics.
type Process struct {
	WriteBytes *uint64
	CPUMs      *uint64
	RSSKiB     *uint64
}

// cpuTicks are the host's cumulative busy and total CPU ticks.
type cpuTicks struct{ busy, total uint64 }

// cpuReader reads the host's CPU ticks; false is unknown.
type cpuReader func() (cpuTicks, bool)

// Meter keeps the largest process counters of a phase and the host's CPU
// load while it runs.
type Meter struct {
	read     cpuReader
	previous *cpuTicks
	busy     uint64
	total    uint64
	peak     *uint32
	process  Process
}

// StartMeter starts measuring the host's CPU load from now.
func StartMeter() *Meter { return startMeter(hostCPU) }

func startMeter(read cpuReader) *Meter {
	m := &Meter{read: read}
	if current, ok := read(); ok {
		m.previous = &current
	}
	return m
}

// Sample records process and the host's CPU load since the last sample.
func (m *Meter) Sample(process Process) {
	m.process.WriteBytes = sampling.MaxKnown(m.process.WriteBytes, process.WriteBytes)
	m.process.CPUMs = sampling.MaxKnown(m.process.CPUMs, process.CPUMs)
	m.process.RSSKiB = sampling.MaxKnown(m.process.RSSKiB, process.RSSKiB)
	current, ok := m.read()
	if !ok {
		return
	}
	previous := m.previous
	m.previous = &current
	if previous == nil || current.busy < previous.busy || current.total < previous.total {
		return
	}
	busy, total := current.busy-previous.busy, current.total-previous.total
	if total > 0 && busy <= total {
		m.busy += busy
		m.total += total
		m.peak = sampling.MaxKnown(m.peak, new(basisPoints(busy, total)))
	}
}

// Finish adds the phase's usage and CPU load to result and returns the
// largest resident memory sampled, in KiB.
func (m *Meter) Finish(result *ci.PhaseResources) *uint64 {
	result.AddUsage(m.process.WriteBytes, m.process.CPUMs)
	if m.total > 0 {
		result.HostCPUBusyTicks += m.busy
		result.HostCPUTotalTicks += m.total
		result.HostCPUAverageBps = new(basisPoints(result.HostCPUBusyTicks, result.HostCPUTotalTicks))
		result.HostCPUPeakBps = sampling.MaxKnown(result.HostCPUPeakBps, m.peak)
	}
	return m.process.RSSKiB
}

// CommandMeter measures a job's commands, then what the RAM workspace saves
// after them: the RAM workspace collects results in the command VM after it
// marks command exit, so cumulative counters are split at the first sample
// that sees the boundary.
type CommandMeter struct {
	meter    *Meter
	commands *Meter
	baseline Process
}

// StartCommandMeter starts measuring a job's commands from now.
func StartCommandMeter() *CommandMeter { return startCommandMeter(hostCPU) }

func startCommandMeter(read cpuReader) *CommandMeter {
	return &CommandMeter{meter: startMeter(read)}
}

// Sample records process; collecting is whether the commands have exited
// and results are being collected.
func (m *CommandMeter) Sample(process Process, collecting bool) {
	if m.commands != nil {
		m.meter.Sample(Process{
			WriteBytes: since(process.WriteBytes, m.baseline.WriteBytes),
			CPUMs:      since(process.CPUMs, m.baseline.CPUMs),
			RSSKiB:     process.RSSKiB,
		})
		return
	}
	m.meter.Sample(process)
	if collecting {
		m.baseline = process
		m.commands = m.meter
		m.meter = &Meter{read: m.meter.read, previous: m.meter.previous}
	}
}

// Finish adds the commands' usage, and what was saved after them, to
// result and returns the largest resident memory sampled, in KiB.
func (m *CommandMeter) Finish(result *ci.AttemptResources) *uint64 {
	m.meter.Sample(Process{})
	if m.commands == nil {
		return m.meter.Finish(&result.Commands)
	}
	return sampling.MaxKnown(m.commands.Finish(&result.Commands), m.meter.Finish(&result.Save))
}

// basisPoints is busy/total in hundredths of a percent; busy <= total > 0.
func basisPoints(busy, total uint64) uint32 {
	hi, lo := bits.Mul64(busy, 10_000)
	points, _ := bits.Div64(hi, lo, total)
	return uint32(points)
}

// machCPUMs is the milliseconds of proc_pid_rusage's user and system Mach
// absolute ticks in the host's timebase; nil when it cannot be computed.
func machCPUMs(user, system uint64, numer, denom uint32) *uint64 {
	if denom == 0 {
		return nil
	}
	ns := new(big.Int).Add(new(big.Int).SetUint64(user), new(big.Int).SetUint64(system))
	ns.Mul(ns, big.NewInt(int64(numer)))
	ns.Quo(ns, big.NewInt(int64(denom)))
	ms := ns.Quo(ns, big.NewInt(1_000_000))
	if !ms.IsUint64() {
		return nil
	}
	return new(ms.Uint64())
}

// since is current less baseline, unknown when either is or it would be
// negative.
func since(current, baseline *uint64) *uint64 {
	if current == nil || baseline == nil || *current < *baseline {
		return nil
	}
	return new(*current - *baseline)
}

// ObservePhase runs operation, sampling it and the host's CPU load into
// resources.
func ObservePhase[T any](operation func() T, sample func() Process, resources *ci.PhaseResources) T {
	meter := StartMeter()
	value := sampling.Observe(operation, sample, meter.Sample)
	meter.Sample(Process{})
	meter.Finish(resources)
	return value
}

// ObserveHost runs operation, sampling the host's CPU load into phase.
func ObserveHost[T any](operation func() T, phase *ci.PhaseResources) T {
	return ObservePhase(operation, func() Process { return Process{} }, phase)
}

// MeasureFilesystem runs operation, which returns its value and the bytes
// it wrote, on one OS thread and adds its usage to phase. The bytes stand
// for the writes when the thread's I/O counter is unknown.
func MeasureFilesystem[T any](operation func() (T, uint64, error), phase *ci.PhaseResources) (T, error) {
	type outcome struct {
		value T
		bytes uint64
		err   error
	}
	var usage Process
	result := ObserveHost(func() outcome {
		var result outcome
		result, usage = CacheOperation(func() outcome {
			value, bytes, err := operation()
			return outcome{value, bytes, err}
		})
		return result
	}, phase)
	writes := usage.WriteBytes
	if writes == nil && result.err == nil {
		writes = &result.bytes
	}
	phase.AddUsage(writes, usage.CPUMs)
	return result.value, result.err
}

// CacheOperation runs operation locked to one OS thread and returns the
// thread's CPU time and, where the host counts it per thread (Linux), its
// writes, independent of other attempts. Work operation hands to other
// goroutines is not counted.
func CacheOperation[T any](operation func() T) (T, Process) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	writesBefore, cpuBefore := threadWrites(), threadCPUMs()
	result := operation()
	return result, Process{
		WriteBytes: since(threadWrites(), writesBefore),
		CPUMs:      since(threadCPUMs(), cpuBefore),
	}
}
