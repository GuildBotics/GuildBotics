package environment

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// Host is where the host keeps what a command's microVM is made of.
type Host struct {
	// Data is the machine's data directory; the files a command's microVM
	// is given are made under its run directory.
	Data string
	// Package is the Python package the microVM runs, at CodeRoot.
	Package string
	// IdentityRoot is the root of the members' identities.
	IdentityRoot string
}

// Command is one command to run: who runs it as which run and work, the
// command's file, what it declared, its arguments, working directory (as
// the host spells it) and input, and what its guest is told.
type Command struct {
	Workspace string
	// ConfigDir is the configuration the run reads.
	ConfigDir string
	Name      string
	// Path is the command's file.
	Path         string
	Args         []string
	Cwd          string
	Pipe         string
	WantsResult  bool
	Access       wire.CommandAccess
	PersonID     string
	RunID        string
	TraceID      string
	WorkKind     string
	WorkIdentity string
	// Resolved is what the host resolved for the guest.
	Resolved wire.ResolvedGuestJson
	// Language is the host's UI language, empty when it names none.
	Language string
	// TimeZone is the host's IANA time zone.
	TimeZone string
	// LogLevel is the guest's log level: DEBUG, INFO, WARNING, ERROR or CRITICAL.
	LogLevel  string
	AgnoDebug bool
	// Network is what the workspace declares the command may reach; the
	// window's port is added.
	Network vm.Network
	// MemoryMiB and CPUs are the microVM's resources.
	MemoryMiB uint32
	CPUs      uint8
	Window    Window
	Stop      vm.Stop
}

// Window is the host window the guest calls the host through.
type Window struct {
	// URL is the window as the guest reaches it.
	URL   string
	Token string
	Port  uint16
}

// Entry is the guest entry to run: the microVM it runs in, and the process.
type Entry struct {
	Boot    vm.Boot
	Process vm.Process
	Stop    vm.Stop
}

// Guest runs the guest entry: in a microVM, or a test's stand-in for one.
type Guest interface {
	Run(ctx context.Context, entry Entry) (wire.CommandReplyJson, error)
}

// MicroVM runs the guest entry in a microVM of its own, gone once it ends.
type MicroVM struct {
	Runtime *vm.Runtime
	Log     *slog.Logger
}

// Run boots the microVM, runs the entry and reads its reply.
func (g MicroVM) Run(ctx context.Context, entry Entry) (wire.CommandReplyJson, error) {
	entry.Boot.Log = g.Log
	machine, err := g.Runtime.Start(ctx, entry.Boot)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	defer machine.Close()
	ended, err := machine.Exec(ctx, entry.Process, entry.Stop)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	var reply wire.CommandReplyJson
	if wire.Read(ended.Reply, &reply) != nil {
		return wire.CommandReplyJson{}, &vm.Failure{
			Key: "intelligences.agent_environment.runtime.no_reply", Params: []string{"code", strconv.Itoa(ended.Code)},
		}
	}
	return reply, nil
}

// Run runs the read-only command c through guest, in a microVM of its own
// booted from the workspace's current snapshot, and returns its reply.
func Run(ctx context.Context, guest Guest, host Host, c Command) (wire.CommandReplyJson, error) {
	recipe, err := LoadRecipe(filepath.Join(host.Package, "templates"))
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	snapshot, err := ReadySnapshot(c.Workspace, recipe.Name(""))
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	run := filepath.Join(host.Data, "run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		return wire.CommandReplyJson{}, unwritable(run, err)
	}
	resolved, err := os.MkdirTemp(run, "resolved-")
	if err != nil {
		return wire.CommandReplyJson{}, unwritable(run, err)
	}
	defer os.RemoveAll(resolved)
	entry, err := shape(host, c, resolved)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	entry.Boot.Snapshot = snapshot
	return guest.Run(ctx, entry)
}

// shape is the microVM c runs in and what its entry is given, the resolved
// guest written into the host directory resolved. Every host path is taken
// as the host spells it (macOS's /tmp is /private/tmp), and so is it inside
// the microVM.
func shape(host Host, c Command, resolved string) (Entry, error) {
	pkg, err := base.HostDirectory(host.Package, false)
	if err != nil {
		return Entry{}, err
	}
	// Each path as the host spells it, and where it is in the microVM.
	guest := map[*string]string{}
	for _, path := range []*string{&c.Workspace, &c.Cwd, &c.ConfigDir, &c.Path, &host.IdentityRoot} {
		if *path, err = base.NormalizePath(*path, ""); err != nil {
			return Entry{}, err
		}
		if guest[path], err = GuestPath(*path); err != nil {
			return Entry{}, err
		}
	}
	cwd := guest[&c.Cwd]
	// The working directory is the microVM's own; the command reads the
	// configuration, as it would on the host, and is told of it only when
	// it inspects it.
	mounts := []vm.Mount{{Guest: CodeRoot, Host: pkg, Readonly: true}}
	if c.Access.ReadOnly {
		mounts = append(mounts, vm.Mount{Guest: cwd})
	}
	read := append([]wire.CommandAccessInspectsElem{wire.CommandAccessInspectsElemConfig}, c.Access.Inspects...)
	readMounts, err := inspectedMounts(host, c, read)
	if err != nil {
		return Entry{}, err
	}
	for _, inspected := range readMounts {
		// What GuildBotics binds over the working directory is what is there.
		if i := slices.IndexFunc(mounts, func(m vm.Mount) bool { return m.Guest == inspected.mount.Guest }); i >= 0 {
			mounts[i] = inspected.mount
		} else {
			mounts = append(mounts, inspected.mount)
		}
	}
	inspectedOnly, err := inspectedMounts(host, c, c.Access.Inspects)
	if err != nil {
		return Entry{}, err
	}
	inspected := wire.CommandFactsJsonInspected{}
	for _, m := range inspectedOnly {
		inspected[m.name] = m.mount.Guest
	}
	if slices.Contains(c.Access.Inspects, wire.CommandAccessInspectsElemConfig) {
		inspected["templates"] = CodeRoot + "/templates"
	}
	data, err := json.Marshal(c.Resolved)
	if err == nil {
		err = os.WriteFile(filepath.Join(resolved, "resolved.json"), data, 0o600)
	}
	if err != nil {
		return Entry{}, unwritable(resolved, err)
	}
	if resolved, err = base.HostDirectory(resolved, false); err != nil {
		return Entry{}, err
	}
	mounts = append(mounts, vm.Mount{Guest: resolvedDir, Host: resolved, Readonly: true})
	open := wire.CommandFactsJsonMounts{}
	for _, m := range mounts {
		open[m.Guest] = m.Host == "" && m.Guest == cwd
	}
	facts, err := json.Marshal(wire.CommandFactsJson{
		Access: c.Access, Inspected: inspected, Mounts: open, PersonID: c.PersonID, RunID: c.RunID,
		TraceID: c.TraceID, WorkIdentity: c.WorkIdentity, WorkKind: c.WorkKind,
	}, json.Deterministic(true))
	if err != nil {
		return Entry{}, err
	}
	env := map[string]string{
		"HOME": GuestHome, "TZ": c.TimeZone, "AGNO_TELEMETRY": "false",
		"LOG_LEVEL": c.LogLevel, "AGNO_DEBUG": strconv.FormatBool(c.AgnoDebug),
		"GUILDBOTICS_COMMAND":        string(facts),
		"GUILDBOTICS_WORKSPACE_ROOT": guest[&c.Workspace],
		"GUILDBOTICS_CONFIG_DIR":     guest[&c.ConfigDir],
		"GUILDBOTICS_IDENTITY_ROOT":  guest[&host.IdentityRoot],
		"GUILDBOTICS_HOST_URL":       c.Window.URL,
		"GUILDBOTICS_HOST_TOKEN":     c.Window.Token,
		"GUILDBOTICS_RESOLVED_GUEST": resolvedDir + "/resolved.json",
	}
	if c.Language != "" {
		env["LANGUAGE"] = c.Language
	}
	path := guest[&c.Path]
	if rel, ok := strings.CutPrefix(c.Path, pkg+string(filepath.Separator)); ok {
		path = CodeRoot + "/" + filepath.ToSlash(rel)
	}
	stdin, err := json.Marshal(wire.CommandRequestJson{
		Args: c.Args, Cwd: cwd, Name: c.Name, Path: path, Pipe: c.Pipe, WantsResult: c.WantsResult,
	})
	if err != nil {
		return Entry{}, err
	}
	network := c.Network
	network.HostPorts = append(slices.Clip(network.HostPorts), c.Window.Port)
	return Entry{
		Boot:    vm.Boot{MemoryMiB: c.MemoryMiB, CPUs: c.CPUs, Mounts: mounts, Network: network},
		Process: vm.Process{Argv: EntryArgv, Cwd: cwd, Env: env, Stdin: stdin},
		Stop:    c.Stop,
	}, nil
}

type namedMount struct {
	name  string
	mount vm.Mount
}

// inspectedMounts are the directories a command inspecting scopes mounts
// read-only at their own paths, by name: those that exist.
func inspectedMounts(host Host, c Command, scopes []wire.CommandAccessInspectsElem) ([]namedMount, error) {
	sorted := slices.Clone(scopes)
	slices.Sort(sorted)
	var mounts []namedMount
	for _, scope := range slices.Compact(sorted) {
		var dirs []namedMount
		switch scope {
		case wire.CommandAccessInspectsElemConfig:
			dirs = []namedMount{
				{"config", vm.Mount{Host: c.ConfigDir}},
				// The members' identities, which every workspace shares:
				// their directory, not the identities' Secrets index.
				{"identities", vm.Mount{Host: filepath.Join(host.IdentityRoot, ".guildbotics", "config", "team", "members")}},
			}
		case wire.CommandAccessInspectsElemDiagnostics:
			dirs = []namedMount{{"diagnostics", vm.Mount{Host: filepath.Join(c.Workspace, ".guildbotics", "local", "run")}}}
		}
		for _, dir := range dirs {
			if _, err := os.Stat(dir.mount.Host); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			checked, err := base.HostDirectory(dir.mount.Host, false)
			if err != nil {
				return nil, err
			}
			guest, err := GuestPath(checked)
			if err != nil {
				return nil, err
			}
			mounts = append(mounts, namedMount{dir.name, vm.Mount{Guest: guest, Host: checked, Readonly: true}})
		}
	}
	return mounts, nil
}

// unwritable is a failure of the runtime to write what the host gives the
// guest under dir.
func unwritable(dir string, err error) error {
	return &vm.Failure{Key: "intelligences.agent_environment.filesystem.unavailable", Params: []string{"path", dir}, Cause: err, Runtime: true}
}
