package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/host"
	"guildbotics/go/internal/vm"
)

const (
	// tmpDiskMiB is the size of the disk a job's /tmp is on: the size of the
	// root disk msb gives a microVM by default, which Branvil keeps.
	tmpDiskMiB = 4096
	// helperSecs is the time limit of a microVM that prepares or collects
	// /work.
	helperSecs = 3600
	// timeoutFlush is how long a job stopped at its timeout may take to
	// flush its disks.
	timeoutFlush = 30 * time.Second
)

// errStopped is a helper microVM stopped on request.
var errStopped = errors.New("stopped on request")

// jobDisk is a named disk of a job and the host file of its image.
type jobDisk struct{ name, path string }

// diskMount is /work: a named disk, or the qcow2 overlay over a cache
// entry's image when overlay is set.
type diskMount struct{ name, overlay string }

func (d diskMount) mount(at string) vm.JobMount {
	if d.overlay != "" {
		return vm.JobMount{Guest: at, Kind: vm.MountOverlay, Source: d.overlay}
	}
	return vm.JobMount{Guest: at, Kind: vm.MountVolume, Source: d.name}
}

// helperDisks are the disks of a microVM that prepares or collects /work:
// the same /work the job has, and the new cache disk when collecting one.
type helperDisks struct {
	work  diskMount
	cache *jobDisk
}

func (h helperDisks) mounts() []vm.JobMount {
	mounts := []vm.JobMount{h.work.mount("/work")}
	if h.cache != nil {
		mounts = append(mounts, diskMount{name: h.cache.name}.mount(cacheMount))
	}
	return mounts
}

// jobTmp is a job's /tmp: in memory when the job asks for it, which the
// runtime makes mode 1777, else a disk of its own.
func (m *Microsandbox) jobTmp(id string, tmpfsMiB *uint32) vm.JobMount {
	if tmpfsMiB != nil {
		return vm.JobMount{Guest: "/tmp", Kind: vm.MountMemory, MiB: *tmpfsMiB}
	}
	return vm.JobMount{Guest: "/tmp", Kind: vm.MountNewDisk, Source: m.tmpVolume(id), MiB: tmpDiskMiB}
}

// vmJob is a microVM of job named name, labelled as this runner's.
func (m *Microsandbox) vmJob(job *JobRun, name string) vm.Job {
	return vm.Job{
		Name: name, Image: job.Job.Image, Log: m.log,
		Labels: map[string]string{"branvil.runner": m.runner, "branvil.job": job.AttemptID},
	}
}

// helperPhase is the phase a helper's usage counts in.
func helperPhase(resources *ci.AttemptResources, what string) *ci.PhaseResources {
	if what == "collect" {
		return &resources.Save
	}
	return &resources.Restore
}

// hostProcess is what machine uses of the host: its CPU time and disk
// writes so far, and the memory it holds. The SDK gives no process of the
// microVM to sample, so its metrics stand in for one.
func hostProcess(machine *vm.Machine) host.Process {
	sample, err := machine.Metrics(context.Background())
	if err != nil {
		return host.Process{}
	}
	return processOf(sample)
}

// processOf is the host usage a metrics sample shows.
func processOf(sample vm.Metrics) host.Process {
	process := host.Process{CPUMs: new(sample.CPUMs()), WriteBytes: new(sample.DiskWriteBytes)}
	if sample.HostResidentBytes != nil {
		process.RSSKiB = new(divCeil(*sample.HostResidentBytes, 1024))
	}
	return process
}

// helper runs script as root in a microVM of the job's image, without a
// network, with io mounted (quotaMiB of writes) and disks. errStopped is a
// stop on request.
func (m *Microsandbox) helper(ctx context.Context, job *JobRun, what string, quotaMiB uint64, disks helperDisks, script string, log chan<- []byte) error {
	r, err := m.backend()
	if err != nil {
		return err
	}
	spec := m.vmJob(job, "bv-"+what+"-"+strings.ToLower(job.AttemptID))
	spec.User = "0:0"
	spec.MaxDuration = helperSecs * time.Second
	spec.Mounts = append([]vm.JobMount{{Guest: IOMount, Kind: vm.MountBind, Source: job.IO, MiB: uint32(quotaMiB)}},
		disks.mounts()...)
	machine, err := m.startVM(ctx, job, spec, r.StartJob, log)
	if err != nil {
		if ctx.Err() != nil {
			return errStopped
		}
		recordBootLogs(log, err)
		return err
	}
	defer machine.Close()
	sample := func() host.Process { return hostProcess(machine) }
	meter := host.StartMeter()
	err = sampling.Observe(func() error {
		done := make(chan error, 1)
		go func() {
			code, stderr, err := machine.Run(ctx, []string{"/bin/sh", "-c", script})
			if err == nil && code != 0 {
				err = fmt.Errorf("%d: %s", code, stderr)
			}
			done <- err
		}()
		select {
		case <-ctx.Done():
			return errStopped
		case err := <-done:
			if ctx.Err() != nil {
				return errStopped
			}
			return err
		}
	}, sample, meter.Sample)
	meter.Sample(sample())
	meter.Finish(helperPhase(&job.Resources, what))
	return err
}

// runJob runs the job's commands in its microVM on disk, in the RAM
// workspace ram if set. lock is released once the microVM holds its image.
func (m *Microsandbox) runJob(ctx context.Context, job *JobRun, disk diskMount, ram *ramWorkspace, lock *ImageLock, log chan<- []byte) Outcome {
	defer lock.Release()
	var started time.Time
	r, err := m.backend()
	if err != nil {
		return FailedToStart(err.Error())
	}
	spec := m.vmJob(job, sandboxName(job.AttemptID))
	spec.Mounts = []vm.JobMount{disk.mount("/work"), m.jobTmp(job.AttemptID, job.Job.TmpfsMiB)}
	spec.CPUs, spec.MemoryMiB = uint8(job.CPUs), uint32(job.MemoryMiB)
	spec.Workdir = "/work"
	spec.MaxDuration = time.Duration(vmTimeoutSecs(job.TimeoutSecs, ram)) * time.Second
	if ram != nil {
		spec.User = "0:0"
		spec.Mounts = append(spec.Mounts, vm.JobMount{
			Guest: returnMount, Kind: vm.MountBind, Source: ram.returned, MiB: uint32(ram.quotaMiB), RootOwned: true,
		})
	} else {
		id := strconv.FormatUint(uint64(ci.JobUserID), 10)
		spec.User = id + ":" + id
	}
	// Public destinations only; the host and private networks stay blocked.
	spec.PublicNetwork = job.Network
	spec.Booted = lock.Release
	machine, err := m.startVM(ctx, job, spec, func(ctx context.Context, spec vm.Job) (*vm.Machine, error) {
		started = time.Now()
		return r.StartJob(ctx, spec)
	}, log)
	if err != nil {
		if ctx.Err() != nil {
			return Outcome{Kind: Cancelled}
		}
		recordBootLogs(log, err)
		return FailedToStart(err.Error())
	}
	deadline := time.NewTimer(time.Duration(job.TimeoutSecs)*time.Second - time.Since(started))
	defer deadline.Stop()
	if runtime.GOOS == "windows" {
		m.started.Lock()
		m.started.ids[job.AttemptID] = true
		m.started.Unlock()
	}
	var spaces spaceMeter
	spaces.observe(diskSample(ctx, machine), job.WorkQuotaMiB, true)
	meter := host.StartCommandMeter()
	type sampled struct {
		disks      string
		process    host.Process
		collecting bool
	}
	sample := func() sampled {
		return sampled{diskSample(ctx, machine), hostProcess(machine), ram != nil && ram.exitCode() != nil}
	}
	outcome := sampling.Observe(func() Outcome {
		return settleCommands(ctx,
			func(ctx context.Context) Outcome { return streamJob(ctx, machine, job, ram, log, started) },
			func(ctx context.Context) bool {
				argv := []string{"sync"}
				if ram != nil {
					argv = []string{"/bin/sh", "-c", flushScript()}
				}
				code, _, err := machine.Run(ctx, argv)
				return err == nil && code == 0
			},
			deadline.C, ram, len(job.Job.Artifacts) > 0, log)
	}, sample, func(s sampled) {
		spaces.observe(s.disks, job.WorkQuotaMiB, false)
		meter.Sample(s.process, s.collecting)
	})
	last := sample()
	spaces.observe(last.disks, job.WorkQuotaMiB, false)
	if ram != nil {
		spaces.spaces.RAM = ram.usage()
	}
	if spaces.spaces != (ci.Workspaces{}) {
		job.Resources.Spaces = &spaces.spaces
	}
	meter.Sample(last.process, last.collecting)
	if kib := meter.Finish(&job.Resources); kib != nil {
		job.PeakMemoryMiB = sampling.MaxKnown(job.PeakMemoryMiB, new(divCeil(*kib, 1024)))
	}
	sampleGuest(machine, job)
	if runtime.GOOS == "windows" {
		m.started.Lock()
		delete(m.started.ids, job.AttemptID)
		m.started.Unlock()
	}
	machine.Close()
	var peak uint64
	if job.PeakMemoryMiB != nil {
		peak = *job.PeakMemoryMiB
	}
	job.PeakMemoryMiB = logPeakMemory(log, peak)
	return outcome
}

// Boot logs are already bounded by vm and use the job log's usual size limit.
func recordBootLogs(log chan<- []byte, err error) {
	if text := vm.BootLogText(err, nil); text != "" {
		say(log, "microVM boot diagnostics"+text)
	}
}

// settleCommands is how the job's commands end: a stop on request first,
// then their own end, then the deadline. At the deadline the job's disks
// are flushed, for the time timeoutFlush gives, unless a stop comes first;
// a RAM workspace whose commands already exited ends as they did. commands
// and flush have ended when it returns.
func settleCommands(ctx context.Context, commands func(context.Context) Outcome, flush func(context.Context) bool,
	deadline <-chan time.Time, ram *ramWorkspace, hasArtifacts bool, log chan<- []byte) Outcome {
	work, stop := context.WithCancel(ctx)
	var running sync.WaitGroup
	defer func() {
		stop()
		running.Wait()
	}()
	cancelled := func() Outcome { return cancelledOutcome(ram, hasArtifacts) }
	done := make(chan Outcome, 1)
	running.Go(func() { done <- commands(work) })
	var outcome Outcome
	select {
	case <-ctx.Done():
	case outcome = <-done:
	case <-deadline:
		outcome = Outcome{Kind: TimedOut}
		select {
		case outcome = <-done:
		default:
		}
	}
	if ctx.Err() != nil {
		return cancelled()
	}
	if timeout, ok := flushTime(ram, hasArtifacts); ok && outcome.Kind == TimedOut {
		flushing, cancelFlush := context.WithTimeout(work, timeout)
		defer cancelFlush()
		flushed := make(chan bool, 1)
		running.Go(func() { flushed <- flush(flushing) })
		success := false
		select {
		case <-ctx.Done():
		case success = <-flushed:
		case <-flushing.Done():
		}
		if ctx.Err() != nil {
			return cancelled()
		}
		if !success {
			log <- []byte("[guildbotics] flushing the job at its timeout failed: returned files may be incomplete\n")
		}
	}
	if code := ram.exitCode(); outcome.Kind == TimedOut && code != nil {
		outcome = ExitedWith(*code)
	}
	return outcome
}

// sampleGuest records the microVM's memory: what it holds of the host's,
// and what the guest uses when it tells it.
func sampleGuest(machine *vm.Machine, job *JobRun) {
	sample, err := machine.Metrics(context.Background())
	if err != nil {
		return
	}
	if sample.HostResidentBytes != nil {
		job.PeakMemoryMiB = sampling.MaxKnown(job.PeakMemoryMiB, new(divCeil(*sample.HostResidentBytes, 1<<20)))
	}
	job.Resources.GuestPeakMemoryMiB = sampling.MaxKnown(job.Resources.GuestPeakMemoryMiB, sample.GuestMiB())
}

// streamJob runs the job's script in machine, its output to log, sampling
// the microVM's memory meanwhile.
func streamJob(ctx context.Context, machine *vm.Machine, job *JobRun, ram *ramWorkspace, log chan<- []byte, bootStarted time.Time) Outcome {
	script := JobScript(job.Job.Commands)
	if ram != nil {
		script = ram.script(job.Job)
	}
	stream, err := machine.Stream(ctx, []string{"/bin/sh", "-c", script}, job.Env)
	if err != nil {
		return FailedToStart(err.Error())
	}
	return relayJob(ctx, stream, func() { sampleGuest(machine, job) }, log, bootStarted)
}

// jobStream is the running script's events, as vm.Stream gives them.
type jobStream interface {
	Recv(ctx context.Context) (vm.Event, error)
	Close()
}

// relayJob relays stream's output to log until the script exits, calling
// sample on every tick. When ctx ends first, the job is Cancelled: the
// stream is no longer read, and the script's run time is not logged.
func relayJob(ctx context.Context, stream jobStream, sample func(), log chan<- []byte, bootStarted time.Time) Outcome {
	type received struct {
		event vm.Event
		err   error
	}
	reading, stop := context.WithCancel(ctx)
	events := make(chan received)
	var reader sync.WaitGroup
	defer func() {
		stop()
		reader.Wait()
		stream.Close()
	}()
	reader.Go(func() {
		for {
			event, err := stream.Recv(reading)
			select {
			case events <- received{event, err}:
			case <-reading.Done():
				return
			}
			if err != nil || event.Kind == vm.EventEnd {
				return
			}
		}
	})
	memory := time.NewTicker(sampling.Interval)
	defer memory.Stop()
	var started time.Time
	for {
		select {
		case <-ctx.Done():
			return Outcome{Kind: Cancelled}
		case <-memory.C:
			sample()
		case r := <-events:
			switch {
			case r.err != nil || r.event.Kind == vm.EventEnd:
				if ctx.Err() != nil {
					return Outcome{Kind: Cancelled}
				}
				ranFor(log, started)
				return FailedToStart("The microVM disconnected before reporting an exit status")
			case r.event.Kind == vm.EventStarted:
				started = time.Now()
				say(log, "sandbox started in "+strconv.FormatInt(time.Since(bootStarted).Milliseconds(), 10)+" ms")
			case r.event.Kind == vm.EventOutput:
				log <- r.event.Data
			case r.event.Kind == vm.EventExited:
				ranFor(log, started)
				return ExitedWith(r.event.Code)
			case r.event.Kind == vm.EventFailed:
				ranFor(log, started)
				return FailedToStart(r.event.Message)
			}
		}
	}
}

// ranFor logs how long the script ran, when it started.
func ranFor(log chan<- []byte, started time.Time) {
	if !started.IsZero() {
		say(log, "commands ran for "+strconv.FormatInt(time.Since(started).Milliseconds(), 10)+" ms")
	}
}

// sweepSandboxes removes the microVMs this runner left.
func (m *Microsandbox) sweepSandboxes(ctx context.Context) error {
	r, err := m.backend()
	if err != nil {
		return err
	}
	return r.RemoveLabeledSandboxes(ctx, map[string]string{"branvil.runner": m.runner}, m.log)
}

// removeVolumes removes the volumes of an ended attempt, ended, or, when
// nil, sweeps this runner's leftovers before it claims work.
func (m *Microsandbox) removeVolumes(ctx context.Context, ended []string) {
	r, err := m.backend()
	if err == nil {
		err = m.removeLocalVolumes(ctx, r, ended)
	}
	if err != nil {
		m.log.Warn("cleaning up volumes failed: " + err.Error())
	}
}

// ownVolume is whether name is the volume of a job of this runner.
func (m *Microsandbox) ownVolume(name string) bool {
	for _, prefix := range []struct {
		name  string
		fresh bool
	}{{m.tmpVolume(""), false}, {m.workVolume(""), true}, {m.cacheVolume(""), false}} {
		if id, ok := strings.CutPrefix(name, prefix.name); ok {
			if prefix.fresh {
				id = strings.TrimSuffix(id, fresh)
			}
			if ci.ValidAttemptID(id) {
				return true
			}
		}
	}
	return false
}

func (m *Microsandbox) removeLocalVolumes(ctx context.Context, r *vm.Runtime, ended []string) error {
	volumes, err := r.VolumeKeys(ctx, "")
	if err != nil {
		return err
	}
	pick := m.ownVolume
	if ended != nil {
		pick = func(name string) bool { return slices.Contains(ended, name) }
	}
	orphans := map[string]bool{}
	if ended != nil {
		for _, name := range ended {
			orphans[name] = true
		}
	} else if names, err := r.VolumeLockNames(); err != nil {
		m.log.Warn("listing volume locks failed: " + err.Error())
	} else {
		for _, name := range names {
			if pick(name) {
				orphans[name] = true
			}
		}
	}
	for _, name := range volumes {
		if !pick(name) {
			continue
		}
		delete(orphans, name)
		if err := r.RemoveRetiredVolume(ctx, name); err != nil {
			m.log.Warn("removing volume " + name + " failed: " + err.Error())
		}
	}
	for name := range orphans {
		if err := r.RemoveVolumeLock(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("removing volume lock " + name + " failed: " + err.Error())
		}
	}
	return nil
}
