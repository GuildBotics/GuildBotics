package vm

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// JobMountKind is what a job's microVM finds at a mount.
type JobMountKind uint8

const (
	// MountVolume is an existing named disk.
	MountVolume JobMountKind = iota + 1
	// MountOverlay is a qcow2 disk image that holds ext4.
	MountOverlay
	// MountBind is a host directory, with a write budget.
	MountBind
	// MountMemory is an empty directory in memory.
	MountMemory
	// MountNewDisk is a named disk created as the microVM is.
	MountNewDisk
)

// JobMount is what a job's microVM finds at Guest.
type JobMount struct {
	Guest string
	Kind  JobMountKind
	// Source names the volume, the disk image or the host directory.
	Source string
	// MiB is a bind's write budget, or the size of a new disk or of memory.
	MiB uint32
	// RootOwned binds the host directory as root's.
	RootOwned bool
}

// config is the mount as the runtime takes it. A directory in memory stays
// executable: the runtime's /tmp in memory is mode 1777.
func (m JobMount) config() msb.MountConfig {
	switch m.Kind {
	case MountVolume:
		return msb.Mount.Named(m.Source, msb.MountOptions{})
	case MountOverlay:
		return msb.Mount.Disk(m.Source, msb.DiskOptions{Format: "qcow2", Fstype: "ext4"})
	case MountBind:
		options := msb.MountOptions{QuotaMiB: m.MiB}
		if m.RootOwned {
			options.Owner = &msb.MountOwner{}
		}
		return msb.Mount.Bind(m.Source, options)
	case MountMemory:
		return msb.Mount.Tmpfs(msb.TmpfsOptions{SizeMiB: m.MiB})
	}
	return msb.Mount.NamedWith(m.Source, msb.MountOptions{},
		msb.NamedVolumeOptions{Mode: "create", Kind: "disk", SizeMiB: m.MiB})
}

// Job is a microVM a CI job runs in, or one that prepares or collects its
// work disk: on an image this device holds, which it never pulls, with the
// public internet at most.
type Job struct {
	Name   string
	Image  string
	Labels map[string]string
	User   string
	// CPUs and MemoryMiB are the runtime's defaults when zero.
	CPUs        uint8
	MemoryMiB   uint32
	Workdir     string
	MaxDuration time.Duration
	// PublicNetwork lets the microVM reach public destinations, and never
	// the host or private networks; without it, it reaches nothing.
	PublicNetwork bool
	Mounts        []JobMount
	// Booted, if set, is called once the boot has ended, booted or not:
	// what the caller holds until the microVM holds its image.
	Booted func()
	Log    *slog.Logger
}

func (j Job) volumes() map[string]msb.MountConfig {
	volumes := make(map[string]msb.MountConfig, len(j.Mounts))
	for _, m := range j.Mounts {
		volumes[m.Guest] = m.config()
	}
	return volumes
}

// options configure j's microVM apart from its preprovisioned storage.
func (j Job) options() []msb.SandboxOption {
	network := msb.NetworkPolicy.None()
	if j.PublicNetwork {
		network = msb.NetworkPolicy.FromProfiles(msb.NetworkProfilePublic)
	}
	options := []msb.SandboxOption{
		msb.WithImage(j.Image), msb.WithPullPolicy(msb.PullPolicyNever), msb.WithRegistryAnonymous(),
		msb.WithLabels(j.Labels), msb.WithUser(j.User),
		msb.WithMaxDuration(j.MaxDuration), msb.WithNetwork(network),
	}
	if j.CPUs != 0 {
		options = append(options, msb.WithCPUs(j.CPUs))
	}
	if j.MemoryMiB != 0 {
		options = append(options, msb.WithMemory(j.MemoryMiB))
	}
	if j.Workdir != "" {
		options = append(options, msb.WithWorkdir(j.Workdir))
	}
	return options
}

// StartJob boots j's microVM. The boot outlives ctx: a microVM that boots
// after ctx is done is removed, and Drain waits for it. The caller holds
// ImageLock, shared, until j.Booted.
func (r *Runtime) StartJob(ctx context.Context, j Job) (*Machine, error) {
	m := r.machine(j.Name, j.Log)
	m.stop = m.remove
	return r.boot(ctx, m, func(ctx context.Context) error {
		if j.Booted != nil {
			defer j.Booted()
		}
		sandbox, err := m.createSandbox(ctx, j.volumes(), j.options()...)
		if err != nil {
			return err
		}
		m.sandbox = sandbox
		return nil
	})
}

// Run runs argv in the microVM to its end: its exit code and what it wrote
// to standard error.
func (m *Machine) Run(ctx context.Context, argv []string) (int, string, error) {
	out, err := m.sandbox.Exec(ctx, argv[0], argv[1:])
	if err != nil {
		return 0, "", err
	}
	return out.ExitCode(), out.Stderr(), nil
}

// EventKind is what an event of a running process tells.
type EventKind uint8

const (
	// EventStarted is the process's start.
	EventStarted EventKind = iota + 1
	// EventOutput is a piece of its standard output or error.
	EventOutput
	// EventExited is its exit, with its code.
	EventExited
	// EventFailed is a failure to run it, with its message.
	EventFailed
	// EventEnd is the end of the events without an exit.
	EventEnd
	// EventOther tells nothing of the above.
	EventOther
)

// Event is an event of a process a Stream runs.
type Event struct {
	Kind    EventKind
	Data    []byte
	Code    int
	Message string
}

// Stream is a process running in a microVM, whose events are read in turn.
type Stream struct{ handle *msb.ExecHandle }

// Stream starts argv in the microVM with env set over the image's.
func (m *Machine) Stream(ctx context.Context, argv []string, env map[string]string) (*Stream, error) {
	handle, err := m.sandbox.ExecStream(ctx, argv[0], argv[1:], msb.WithExecEnv(env))
	if err != nil {
		return nil, err
	}
	return &Stream{handle}, nil
}

// Recv is the process's next event; an error once none can be read.
func (s *Stream) Recv(ctx context.Context) (Event, error) {
	event, err := s.handle.Recv(ctx)
	if err != nil {
		return Event{}, err
	}
	switch event.Kind {
	case msb.ExecEventStarted:
		return Event{Kind: EventStarted}, nil
	case msb.ExecEventStdout, msb.ExecEventStderr:
		return Event{Kind: EventOutput, Data: event.Data}, nil
	case msb.ExecEventExited:
		return Event{Kind: EventExited, Code: event.ExitCode}, nil
	case msb.ExecEventFailed:
		message := ""
		if event.Failure != nil {
			message = event.Failure.Message
		}
		return Event{Kind: EventFailed, Message: message}, nil
	case msb.ExecEventDone:
		return Event{Kind: EventEnd}, nil
	}
	return Event{Kind: EventOther}, nil
}

// Close releases the stream; it does not stop the process.
func (s *Stream) Close() { _ = s.handle.Close() }

// Metrics is a sample of a microVM's memory: what the guest uses, whether
// the guest tells what it has available (without it, what it uses is not
// its own count), and what the microVM holds of the host's memory, nil
// when unknown.
type Metrics struct {
	GuestBytes        uint64
	GuestReports      bool
	HostResidentBytes *uint64
	// VCPUTimeNs and DiskWriteBytes are the microVM's cumulative vCPU time
	// and disk writes.
	VCPUTimeNs     uint64
	DiskWriteBytes uint64
}

// CPUMs is cumulative vCPU time in milliseconds.
func (m Metrics) CPUMs() uint64 { return m.VCPUTimeNs / 1_000_000 }

// GuestMiB rounds guest-reported usage up to whole MiB.
func (m Metrics) GuestMiB() *uint64 {
	if !m.GuestReports || m.GuestBytes == 0 {
		return nil
	}
	return new(1 + (m.GuestBytes-1)/(1<<20))
}

// Metrics samples the microVM's memory.
func (m *Machine) Metrics(ctx context.Context) (Metrics, error) {
	sample, err := m.sandbox.Metrics(ctx)
	if err != nil {
		return Metrics{}, err
	}
	return Metrics{sample.MemoryBytes, sample.MemoryAvailableBytes != nil, sample.MemoryHostResidentBytes,
		sample.VCPUTimeNs, sample.DiskWriteBytes}, nil
}

// RemoveLabeledSandboxes removes, on every page, the microVMs labelled
// with labels, which a process that ended left; what cannot be removed
// is logged.
func (r *Runtime) RemoveLabeledSandboxes(ctx context.Context, labels map[string]string, log *slog.Logger) error {
	for cursor := ""; ; {
		options := []msb.SandboxListOption{msb.WithListLabels(labels)}
		if cursor != "" {
			options = append(options, msb.WithListCursor(cursor))
		}
		page, err := msb.ListSandboxesWith(ctx, options...)
		if err != nil {
			return err
		}
		for _, handle := range page.Sandboxes {
			if err := handle.Destroy(ctx); err != nil {
				log.Warn("removing leftover sandbox " + handle.Name() + " failed: " + err.Error())
			}
		}
		if page.NextCursor == nil {
			return nil
		}
		cursor = *page.NextCursor
	}
}

// CreateDisk creates the named disk of mib and returns its image file.
func (r *Runtime) CreateDisk(ctx context.Context, name string, mib uint32) (string, error) {
	return createDisk(ctx, name, mib)
}

func createDisk(ctx context.Context, name string, mib uint32) (string, error) {
	volume, err := msb.CreateVolume(ctx, name, msb.WithVolumeKind(msb.VolumeKindDisk), msb.WithVolumeSize(mib))
	if err != nil {
		return "", err
	}
	return filepath.Join(volume.Path(), "disk.raw"), nil
}

// VolumeLockNames are the names of the volumes the runtime keeps a name
// lock of, a volume or not.
func (r *Runtime) VolumeLockNames() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(r.volumes(), ".locks"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ".lock"); ok {
			names = append(names, name)
		}
	}
	return names, err
}

// RemoveRetiredVolume removes the named volume of a job or a microVM that
// ended, whose name is never used again, then its name lock, even when the
// volume was already gone: the runtime can leave the lock of a volume a
// concurrent cleanup removed. The error is the runtime's, VolumeGone when
// the volume was, else the lock's.
func (r *Runtime) RemoveRetiredVolume(ctx context.Context, name string) error {
	err := msb.RemoveVolume(ctx, name)
	if err != nil && !VolumeGone(err) {
		return err
	}
	if lockErr := r.RemoveVolumeLock(name); lockErr != nil && !errors.Is(lockErr, fs.ErrNotExist) && err == nil {
		err = lockErr
	}
	return err
}

// RemoveVolumeLock removes the name lock of the volume name, which is never
// used again, unless the lock is held or storage of the volume remains.
func (r *Runtime) RemoveVolumeLock(name string) error {
	if filepath.Base(name) != name || name == "." || name == ".." {
		return errors.New("invalid volume name")
	}
	return removeVolumeLock(r.volumes(), name)
}

// VolumeGone is whether err is a failure on a volume that is not there.
func VolumeGone(err error) bool { return msb.IsKind(err, msb.ErrVolumeNotFound) }
