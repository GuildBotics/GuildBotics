package environment

import (
	"context"
	"encoding/json/v2"
	"log/slog"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// Host is where the host keeps what a command's microVM is made of.
type Host struct {
	// Data is the machine's data directory; the files a command's microVM
	// is given are made under its run directory.
	Data string
	// Home is the person's home directory on the host, which grants are
	// relative to. The microVM's home is GuestHome.
	Home string
	// Package is the Python package the microVM runs, at CodeRoot.
	Package string
	// IdentityRoot is the root of the members' identities.
	IdentityRoot string
	// Registered are the device's registered workspaces, whose state no
	// grant reaches.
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
	Workspace string
	// Config is the configuration the run reads, once: its file is in it.
	Config *Configuration
	// ClientCopy is a working directory a client sends a copy of, and
	// RemoteCopy one whose guest names are the client's own.
	ClientCopy, RemoteCopy bool
	Upload                 *WorktreeUpload
	Returned               *WorktreeReturned
	WantsResult            bool
	Invocation             *wire.CommandRequestJsonInvocation
	Name                   string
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

// Session is a command's host windows and non-secret data, owned until its
// microVM stops.
type Session struct {
	// Processes are the host's processes the microVM runs for the member
	// window; nil for none.
	Processes *GuestProcesses
	// Settle takes the reply once the entry ends, before the microVM stops:
	// the member window's accepted writes settle; nil answers it.
	Settle Settle
	Window Window
	// Resolved is what the host resolved for the guest.
	Resolved wire.ResolvedGuestJson
	Mounts   []vm.Mount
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

// Entry is the guest entry to run: the microVM it runs in, and the process.
type Entry struct {
	Boot    vm.Boot
	Process vm.Process
	Stop    vm.Stop
	// Links are made in the microVM's home before the entry runs.
	Links []Link
	// Worktree is the working directory copied in, nil for none.
	Worktree *WorktreeCopy
	// Processes are the host's processes the microVM runs while the entry
	// runs and its reply settles, nil for none.
	Processes *GuestProcesses
	// BeginWriteBack says whether the worktree may still be returned:
	// false once the run was cancelled. Nil always returns it.
	BeginWriteBack func() bool
	// Settle takes the reply before the microVM stops; nil answers it.
	Settle Settle
	// Lent is what the host session lends the microVM, which a guest on
	// another machine reaches only through the host: its ports and the
	// guest paths of its mounts. Shareable are the guest paths of the
	// read-only mounts another machine may be given a copy of.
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

// MicroVM runs the guest entry in a microVM of its own, gone once it ends.
type MicroVM struct {
	// Runtime is the microVM runtime, nil when Unavailable says why it
	// cannot run here.
	Runtime     *vm.Runtime
	Unavailable error
	// Git lists the host's worktree for a copy.
	Git base.IsolatedGit
	Log *slog.Logger
}

// Run runs command c of host in a microVM of its own with session s, which
// is gone when this returns, and says how the command ended. A
// cancellation, when given, decides against the worktree's write-back. A
// command refused by the device's preflight does not start; warn, when
// given, is told what it runs on that the workspace does not declare.
func Run(ctx context.Context, guest Guest, host Host, c Command, s Session, warn func(error), cancellation *RunCancellation) (wire.CommandReplyJson, error) {
	device := ReadDevice(ctx, host, c.Workspace, guest.Machine())
	if device.Refusal != nil {
		return wire.CommandReplyJson{}, device.Refusal
	}
	if device.Warning != nil && warn != nil {
		warn(device.Warning)
	}
	resources := device.Resources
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
	return guest.Run(ctx, Entry{
		Boot: vm.Boot{
			Snapshot: device.Snapshot, MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs,
			Mounts: l.Shape.Mounts, Network: l.Network,
		},
		Process:   vm.Process{Argv: EntryArgv, Cwd: l.Shape.Cwd, Env: l.Shape.Env, Stdin: stdin},
		Stop:      c.Stop,
		Links:     l.Shape.Links,
		Worktree:  l.Shape.Copy,
		Processes: s.Processes,
		BeginWriteBack: func() bool {
			return cancellation == nil || cancellation.Finish()
		},
		// The microVM goes on running the member window's processes until
		// the writes it accepted before the entry ended have settled.
		Settle:     s.Settle,
		LentPorts:  s.Ports,
		LentMounts: lentMounts(s.Mounts),
		Shareable:  l.ShareableReadonly,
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
