package environment

import (
	"context"
	"encoding/json/v2"
	"log/slog"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// Host is where the host keeps what a command's microVM is made of.
type Host struct {
	// Data is the machine's data directory; the files a command's microVM
	// is given are made under its run directory.
	Data string
	// Home is the host user home. The guest uses GuestHome.
	Home string
	// Package is the Python package the microVM runs, at CodeRoot.
	Package string
	// IdentityRoot is the root of the members' identities.
	IdentityRoot string
	// Registered lists workspaces whose state must stay private.
	Registered []string
	// Inherited is the entry's environment, which the workspace's debug
	// settings fall back to; nil for none.
	Inherited base.LookupEnv
	// Resolvers are the device's IPv4 nameservers, read when the workspace
	// declares the host's.
	Resolvers func() []string
	// LocalAppData is Windows' %LOCALAPPDATA%, whose temporary directories
	// are never mounted; "" elsewhere.
	LocalAppData string
}

// Command is one command to run: who runs it as which run and work, the
// file the host resolved for it in the run's copy of the configuration,
// what it declared, and its arguments, working directory (as the host
// spells it) and input.
type Command struct {
	Resources config.Resources
	Workspace string
	// Config is the configuration the run reads, once: its file is in it.
	Config      *Configuration
	WantsResult bool
	Invocation  *wire.CommandRequestJsonInvocation
	Name        string
	// Tools are the AI CLI tools the command needs.
	Tools []string
	// Claude is set for a command that runs Claude Code, whose environment
	// nothing else runs in.
	Claude *Claude
	// Elsewhere is a command placed on another machine, which has the
	// snapshot.
	Elsewhere bool
	// Path is the command's file.
	Path         string
	Args         []string
	Cwd          string
	Pipe         string
	Access       wire.CommandAccess
	PersonID     string
	RunID        string
	TraceID      string
	WorkKind     string
	WorkIdentity string
	// Language is the host's UI language, empty when it names none.
	Language string
	// TimeZone is the host's IANA time zone.
	TimeZone string
	Stop     vm.Stop
}

// AreaSize is the capacity of the shared boot selected by placement.
type AreaSize struct{ Slots, LogicalCPUs uint32 }

// Session owns the command's host windows and non-secret data until the area closes.
type Session struct {
	AreaSize
	Resources *sampling.Resources
	// CloneSlot holds clones that outlive this session.
	CloneSlot string
	// Processes are the host's processes the microVM runs for the member
	// window; nil for none.
	Processes *GuestProcesses
	// Settle takes the reply once the entry ends, before the microVM stops:
	// the member window's accepted writes settle; nil answers it.
	Settle Settle
	// ArtifactsUnsaved is told when the run's artifacts could not be kept.
	ArtifactsUnsaved func(UnsavedArtifacts)
	Window           Window
	// Resolved is what the host resolved for the guest.
	Resolved wire.ResolvedGuestJson
	Mounts   []vm.Mount
	Inputs   []vm.Mount
	Env      map[string]string
	Ports    []uint16
	// Prepared receives the final mount policy before the guest starts.
	Prepared func(*Shape)
}

// Window is the host window the guest calls the host through.
type Window struct {
	// URL is the window as the guest reaches it.
	URL   string
	Token string
	// Port is the window's port on the host, which the network reaches.
	Port uint16
}

// UnsavedArtifacts is the size of a run's returned files, its artifacts and
// sessions together, that kept its artifacts from being saved, and the limits.
type UnsavedArtifacts struct{ Bytes, Entries, MaxBytes, MaxEntries uint64 }

// Entry is the guest entry to run: the microVM it runs in, and the process.
type Entry struct {
	// Started runs after joining a live microVM.
	Started func()
	AreaSize
	WorkspaceKey string
	LiveMount    func(original, live string)
	// Claude makes the microVM Claude Code's own on the machine that boots it.
	Claude   *Claude
	Usage    *sampling.Usage
	ReadOnly bool
	Boot     vm.Boot
	Process  vm.Process
	Stop     vm.Stop
	// Processes are the host's processes the microVM runs while the entry
	// runs and its reply settles, nil for none.
	Processes *GuestProcesses
	// Settle takes the reply before the microVM stops; nil answers it.
	Settle Settle
	// ArtifactsUnsaved is the session's; nil tells no one.
	ArtifactsUnsaved func(UnsavedArtifacts)
	// Lent is what the host session lends the microVM, which a guest on
	// another machine reaches only through the host: its ports and the
	// guest paths of its mounts. Shareable are the guest paths of the
	// read-only mounts another machine may be given a copy of.
	// RelayPorts are the runner-local listeners for the Hub ports, in order.
	RelayPorts []uint16
	LentPorts  []uint16
	LentMounts []string
	Shareable  []string
}

func (e Entry) settle() Settle {
	if e.Settle == nil {
		return func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) { return reply, err }
	}
	return e.Settle
}

// Guest runs the guest entry: in a microVM, or a test's stand-in for one.
type Guest interface {
	Run(ctx context.Context, entry Entry) (wire.CommandReplyJson, error)
	// Machine is the runtime as the preflight reads it.
	Machine() Machine
}

// RunningVM is one boot, shared until its last command ends.
type RunningVM interface {
	execution
	Close()
}

// GuestRuntime opens the machine that runs a guest entry.
type GuestRuntime interface {
	ImageStore
	Home() string
	VolumeKeys(context.Context, string) ([]string, error)
	RemoveDisk(context.Context, string) error
	Boot(context.Context, vm.Boot) (RunningVM, error)
}

// LocalRuntime boots entries on the local microVM runtime.
type LocalRuntime struct{ *vm.Runtime }

func (r LocalRuntime) Boot(ctx context.Context, b vm.Boot) (RunningVM, error) {
	return r.Start(ctx, b)
}

// MicroVM runs the guest entry in an area of a shared microVM, gone once it ends.
type MicroVM struct {
	// Runtime is the microVM runtime, nil when Unavailable says why it
	// cannot run here.
	Runtime     GuestRuntime
	Unavailable error
	Log         *slog.Logger
}

// Run runs command c of host in an area of a shared microVM with session s, which
// is gone when this returns. A
// command refused by the device's preflight does not start; warn, when
// given, is told what it runs on that the workspace does not declare.
func Run(ctx context.Context, guest Guest, host Host, c Command, s Session, warn func(error)) (wire.CommandReplyJson, error) {
	device := ReadDevice(ctx, host, c.Workspace, guest.Machine())
	var snapshot string
	var err error
	if c.Elsewhere {
		err = device.Elsewhere(c.Tools)
	} else {
		snapshot, err = device.Boot(c.Tools)
	}
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	if device.Warning != nil && warn != nil {
		warn(device.Warning)
	}
	resources := c.Resources
	if resources.CPUs == 0 {
		resources = config.DefaultResources()
	}
	l, err := launch(host, c, s)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	defer l.Close()
	if s.Prepared != nil {
		s.Prepared(l.Shape)
	}
	stdin, err := json.Marshal(l.Shape.Request)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	var usage *sampling.Usage
	if s.Resources != nil {
		s.Resources.CPUs, s.Resources.MemoryMiB = resources.CPUs, resources.MemoryMiB
		usage = &s.Resources.Usage
	}
	if c.Claude != nil {
		copy := *c.Claude
		copy.ReadOnly = c.Access.ReadOnly
		c.Claude = &copy
	}
	return guest.Run(ctx, Entry{
		AreaSize: s.AreaSize, WorkspaceKey: VolumeKey(c.Workspace), Claude: c.Claude,
		Usage:    usage,
		ReadOnly: c.Access.ReadOnly,
		Boot: vm.Boot{
			Snapshot: snapshot, MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs,
			Mounts: l.Shape.Mounts, Network: l.Network,
		},
		Process:   vm.Process{Argv: EntryArgv, Cwd: l.Shape.Cwd, Env: l.Shape.Env, Stdin: stdin},
		Stop:      c.Stop,
		Processes: s.Processes,
		// The microVM goes on running the member window's processes until
		// the writes it accepted before the entry ended have settled.
		Settle:           s.Settle,
		ArtifactsUnsaved: s.ArtifactsUnsaved,
		LentPorts:        s.Ports,
		LentMounts:       lentMounts(s.Mounts),
		Shareable:        l.ShareableReadonly,
	})
}

func lentMounts(mounts []vm.Mount) []string {
	guests := make([]string, len(mounts))
	for i, m := range mounts {
		guests[i] = m.Guest
	}
	return guests
}

// Machine is m's runtime as the preflight reads it.
func (m MicroVM) Machine() Machine {
	return Machine{Version: vm.Version(), Open: func(context.Context) (ImageStore, error) {
		if m.Runtime == nil {
			return nil, m.Unavailable
		}
		return m.Runtime, nil
	}}
}

// resolvers are the device's nameservers as h reads them, none without a
// reader.
func (h Host) resolvers() func() []string {
	if h.Resolvers == nil {
		return func() []string { return nil }
	}
	return h.Resolvers
}
