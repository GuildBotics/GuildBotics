package environment

import (
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

// Shape is what a command's microVM is made of, and what its entry is given.
type Shape struct {
	// Copy is the working directory copied in, nil for none.
	Copy    *WorktreeCopy
	Mounts  []vm.Mount
	Links   []Link
	Cwd     string
	Env     map[string]string
	Request wire.CommandRequestJson
	// WorkMounts marks which guest mounts admit a working directory.
	WorkMounts map[string]bool
}

// shape is the microVM c runs in, and what its entry is given. Every host
// path is taken as the host spells it (macOS's /tmp is /private/tmp), and so
// is it inside the microVM.
func shape(host Host, c Command) (*Shape, error) {
	var err error
	for _, path := range []*string{&host.Home, &host.Package, &host.IdentityRoot, &c.Workspace} {
		if *path, err = base.NormalizePath(*path, ""); err != nil {
			return nil, err
		}
	}
	workspace, readOnly := c.Workspace, c.Access.ReadOnly
	var cwd string
	if c.RemoteCopy {
		cwd, err = GuestPath(c.Cwd)
	} else if cwd, err = base.NormalizePath(c.Cwd, ""); err == nil {
		cwd, err = GuestPath(cwd)
	}
	if err != nil {
		return nil, err
	}
	// The working directory is the microVM's own, and work happens only
	// there. The command reads the workspace's configuration, as it would on
	// the host; it is told of it only when it inspects it.
	code, err := base.HostDirectory(host.Package, false)
	if err != nil {
		return nil, err
	}
	mounts := []vm.Mount{{Guest: CodeRoot, Host: code, Readonly: true}}
	if readOnly {
		mounts = append(mounts, vm.Mount{Guest: cwd})
	}
	access, err := Resolve(Exposure{Workspace: workspace, Home: host.Home, Registered: host.Registered, ReadOnly: readOnly, Create: true})
	if err != nil {
		return nil, err
	}
	if files, err := RunFilesDir(host.Data, c.RunID); !readOnly && err == nil && c.Cwd == files {
		source, err := base.NormalizePath(c.Cwd, "")
		if err != nil {
			return nil, err
		}
		access.Grants = append(access.Grants, vm.Mount{Guest: cwd, Host: source})
	}
	mounts = append(mounts, access.Grants...)
	// A writable command's builds keep their compilation results for the
	// member's later commands; a read-only one's stay on the microVM's disk.
	goCache := ""
	if !readOnly {
		dir := BuildCacheDir(workspace, c.PersonID)
		if goCache, err = GuestPath(dir); err != nil {
			return nil, err
		}
		mounts = append(mounts, vm.Mount{Guest: goCache, QuotaMiB: BuildCacheQuotaMiB, Volume: BuildCacheVolume(VolumeKey(dir))})
	}
	read, err := inspectedMounts(host, workspace, c.Config, append([]wire.CommandAccessInspectsElem{wire.CommandAccessInspectsElemConfig}, c.Access.Inspects...))
	if err != nil {
		return nil, err
	}
	for _, inspected := range read {
		// What GuildBotics binds over the working directory is what is there.
		if i := slices.IndexFunc(mounts, func(m vm.Mount) bool { return m.Guest == inspected.mount.Guest }); i >= 0 {
			mounts[i] = inspected.mount
		} else {
			mounts = append(mounts, inspected.mount)
		}
	}
	told, err := inspectedMounts(host, workspace, c.Config, c.Access.Inspects)
	if err != nil {
		return nil, err
	}
	inspected := wire.CommandFactsJsonInspected{}
	for _, m := range told {
		inspected[m.name] = m.mount.Guest
	}
	if slices.Contains(c.Access.Inspects, wire.CommandAccessInspectsElemConfig) {
		inspected["templates"] = CodeRoot + "/templates"
	}
	var plan *Plan
	if c.ClientCopy {
		plan, err = ReceivedPlan(workspace, c.PersonID, c.Cwd, access, mounts, readOnly, c.RemoteCopy, c.Upload, c.Returned)
	} else {
		plan, err = LocalPlan(workspace, c.PersonID, c.Cwd, access, mounts, filepath.Join(host.Data, "run", "worktree-write-back.lock"), readOnly)
	}
	if err != nil {
		return nil, err
	}
	mounts, cwd = plan.Mounts, plan.Cwd
	cloneParent, err := GuestPath(clonesDir(workspace, c.PersonID))
	if err != nil {
		return nil, err
	}
	open := wire.CommandFactsJsonMounts{}
	for _, m := range mounts {
		open[m.Guest] = m.Host == "" && m.Guest == cwd || m.Guest == cloneParent ||
			slices.ContainsFunc(access.Grants, func(g vm.Mount) bool { return g.Guest == m.Guest })
	}
	facts, err := json.Marshal(wire.CommandFactsJson{
		Access: c.Access, Inspected: inspected, Mounts: open, PersonID: c.PersonID, RunID: c.RunID,
		TraceID: c.TraceID, WorkIdentity: c.WorkIdentity, WorkKind: c.WorkKind,
	}, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	inherited := host.Inherited
	if inherited == nil {
		inherited = func(string) (string, bool) { return "", false }
	}
	debug := config.ReadDebug(workspace, inherited)
	env := map[string]string{
		"HOME": GuestHome, "TZ": c.TimeZone, "AGNO_TELEMETRY": "false",
		"LOG_LEVEL": debug.GuestLogLevel(), "AGNO_DEBUG": strconv.FormatBool(debug.AgnoDebug),
		"GUILDBOTICS_COMMAND": string(facts),
	}
	if c.Language != "" {
		env["LANGUAGE"] = c.Language
	}
	if goCache != "" {
		env["GOCACHE"] = goCache
	}
	for _, told := range [][2]string{
		{"GUILDBOTICS_WORKSPACE_ROOT", workspace}, {"GUILDBOTICS_CONFIG_DIR", c.Config.Source()},
		{"GUILDBOTICS_IDENTITY_ROOT", host.IdentityRoot},
	} {
		if env[told[0]], err = GuestPath(told[1]); err != nil {
			return nil, err
		}
	}
	path, err := base.NormalizePath(c.Path, "")
	if err == nil {
		path, err = commandPath(host, c.Config, path)
	}
	if err != nil {
		return nil, err
	}
	return &Shape{
		Copy: plan.Copy, Mounts: mounts, Links: access.Links, Cwd: cwd, Env: env, WorkMounts: open,
		Request: wire.CommandRequestJson{
			Args: c.Args, Cwd: cwd, Invocation: c.Invocation, Name: c.Name, Path: path, Pipe: c.Pipe,
			WantsResult: c.WantsResult,
		},
	}, nil
}

// Launch is a command's shape with its session's windows and data: what
// its microVM boots with.
type Launch struct {
	Shape   *Shape
	Network vm.Network
	// ShareableReadonly are the guest paths of the read-only mounts the
	// configuration and the command's inspections give.
	ShareableReadonly []string
	resolved          string
}

// Close removes what the launch wrote for the guest.
func (l *Launch) Close() { _ = os.RemoveAll(l.resolved) }

// launch is c's shape with session s: its resolved guest, mounts,
// variables and ports, and the network the workspace declares. Every host
// source is checked against the grants as they are now.
func launch(host Host, c Command, s Session) (*Launch, error) {
	made, err := shape(host, c)
	if err != nil {
		return nil, err
	}
	// A checkout the Hub took over from a runner keeps its clones on a disk
	// of its own, which goes away with the checkout.
	if s.Processes != nil {
		if _, slot, ok := s.Processes.Location(); ok {
			for i, m := range made.Mounts {
				if strings.HasPrefix(m.Volume, CloneVolumePrefix) {
					made.Mounts[i].Volume = CloneVolume(slot)
				}
			}
		}
	}
	run := filepath.Join(host.Data, "run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		return nil, unwritable(run, err)
	}
	resolved, err := os.MkdirTemp(run, "resolved-")
	if err != nil {
		return nil, unwritable(run, err)
	}
	l := &Launch{Shape: made, resolved: resolved}
	if err := l.complete(host, c, s); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func (l *Launch) complete(host Host, c Command, s Session) error {
	made := l.Shape
	data, err := json.Marshal(s.Resolved)
	if err == nil {
		err = os.WriteFile(filepath.Join(l.resolved, "resolved.json"), data, 0o600)
	}
	if err != nil {
		return unwritable(l.resolved, err)
	}
	made.Mounts = append(made.Mounts, vm.Mount{Guest: resolvedDir, Host: l.resolved, Readonly: true})
	made.Mounts = append(made.Mounts, s.Mounts...)
	maps.Copy(made.Env, s.Env)
	maps.Copy(made.Env, map[string]string{
		"GUILDBOTICS_HOST_URL": s.Window.URL, "GUILDBOTICS_HOST_TOKEN": s.Window.Token,
		"GUILDBOTICS_RESOLVED_GUEST": resolvedDir + "/resolved.json", "AGNO_TELEMETRY": "false",
	})
	if l.Network, _, err = ReadNetwork(c.Config.Source(), filepath.Join(host.Package, "templates"), c.Access.ReadOnly, host.resolvers()); err != nil {
		return err
	}
	l.Network.HostPorts = append(slices.Clip(l.Network.HostPorts), s.Ports...)
	home, err := base.NormalizePath(host.Home, "")
	if err != nil {
		return err
	}
	workspace, err := base.NormalizePath(c.Workspace, "")
	if err != nil {
		return err
	}
	access, err := Resolve(Exposure{Workspace: workspace, Home: home, Registered: host.Registered, ReadOnly: c.Access.ReadOnly})
	if err != nil {
		return err
	}
	if err := RejectWindowsTempMounts(made.Mounts, runtime.GOOS == "windows", host.LocalAppData); err != nil {
		return err
	}
	for i, m := range made.Mounts {
		if m.Host != "" {
			if made.Mounts[i].Host, err = ValidateMountSource(m.Host, access); err != nil {
				return err
			}
		}
	}
	host.IdentityRoot, err = base.NormalizePath(host.IdentityRoot, "")
	if err != nil {
		return err
	}
	shared, err := inspectedMounts(host, workspace, c.Config, append([]wire.CommandAccessInspectsElem{wire.CommandAccessInspectsElemConfig}, c.Access.Inspects...))
	if err != nil {
		return err
	}
	for _, m := range shared {
		l.ShareableReadonly = append(l.ShareableReadonly, m.mount.Guest)
	}
	l.ShareableReadonly = append(l.ShareableReadonly, resolvedDir)
	return nil
}

type namedMount struct {
	name  string
	mount vm.Mount
}

// inspectedMounts are the workspace's own directories a command inspecting
// scopes mounts, read-only at their own paths, by name: those that exist.
// The configuration is the run's copy of it.
func inspectedMounts(host Host, workspace string, config *Configuration, scopes []wire.CommandAccessInspectsElem) ([]namedMount, error) {
	sorted := slices.Clone(scopes)
	slices.Sort(sorted)
	var mounts []namedMount
	for _, scope := range slices.Compact(sorted) {
		var dirs []namedMount
		switch scope {
		case wire.CommandAccessInspectsElemConfig:
			dirs = []namedMount{
				{"config", vm.Mount{Host: config.Path()}},
				// The members' identities, which every workspace shares:
				// only their directory, not the identities' Secrets index.
				{"identities", vm.Mount{Host: filepath.Join(host.IdentityRoot, ".guildbotics", "config", "team", "members")}},
			}
		case wire.CommandAccessInspectsElemDiagnostics:
			dirs = []namedMount{{"diagnostics", vm.Mount{Host: filepath.Join(workspace, ".guildbotics", "local", "run")}}}
		}
		for _, dir := range dirs {
			// What cannot be read as there is not there.
			if _, err := os.Stat(dir.mount.Host); err != nil {
				continue
			}
			checked, err := base.HostDirectory(dir.mount.Host, false)
			if err != nil {
				return nil, err
			}
			at, ok := config.Original(checked)
			if !ok {
				at = checked
			}
			guest, err := GuestPath(at)
			if err != nil {
				return nil, err
			}
			mounts = append(mounts, namedMount{dir.name, vm.Mount{Guest: guest, Host: checked, Readonly: true}})
		}
	}
	return mounts, nil
}

// commandPath is where a command file is inside the microVM: a packaged one
// in the code every microVM mounts, one of the run's copy of the
// configuration at the configuration's own path, any other at its own path.
func commandPath(host Host, config *Configuration, path string) (string, error) {
	if relative, err := filepath.Rel(host.Package, path); err == nil && filepath.IsLocal(relative) {
		return CodeRoot + "/" + filepath.ToSlash(relative), nil
	}
	if original, ok := config.Original(path); ok {
		path = original
	}
	return GuestPath(path)
}

// unwritable is a failure of the runtime to write what the host gives the
// guest under dir.
func unwritable(dir string, err error) error {
	return &vm.Failure{Key: "intelligences.agent_environment.filesystem.unavailable", Params: []string{"path", dir}, Cause: err, Runtime: true}
}
