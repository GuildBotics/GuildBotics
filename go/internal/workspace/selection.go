package workspace

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"guildbotics/go/internal/base"
)

// Which workspace the server opens: the one named explicitly, else the one
// last selected on this machine. Every workspace opened is remembered in the
// machine's registry, which protects the .guildbotics of the ones not
// selected too.

const (
	// RootEnv names the workspace explicitly, over the one selected on the
	// machine.
	RootEnv = "GUILDBOTICS_WORKSPACE_ROOT"
	// ConfigDirEnv names the workspace by its <workspace>/.guildbotics/config.
	ConfigDirEnv = "GUILDBOTICS_CONFIG_DIR"
	// ActiveFile, under the machine's data, names the selected workspace.
	ActiveFile = "active-workspace.json"

	registryFile    = "workspaces.json"
	registryLock    = "workspaces.lock"
	registryTimeout = 30 * time.Second
)

// Restore is the workspace the server opens on this machine (data is
// <machine root>/data), if any, as Resolve chooses it. It is registered.
func Restore(data, root, configDir string) (string, error) {
	workspace, err := Resolve(data, root, configDir)
	if err != nil || workspace == "" {
		return "", err
	}
	if workspace, err = Spelled(data, workspace); err != nil {
		return "", err
	}
	return workspace, Register(data, workspace)
}

// Resolve is the workspace root (RootEnv) names, else the one whose
// .guildbotics/config configDir (ConfigDirEnv) is, else the one last
// selected, read without changing the registry; "" for none.
func Resolve(data, root, configDir string) (string, error) {
	if root = strings.TrimFunc(root, unicode.IsSpace); root != "" {
		return base.HostDirectory(root, true)
	}
	if configDir = strings.TrimFunc(configDir, unicode.IsSpace); configDir != "" {
		config, err := base.HostDirectory(configDir, true)
		if err != nil {
			return "", err
		}
		if filepath.Base(config) == "config" && filepath.Base(filepath.Dir(config)) == ".guildbotics" {
			return filepath.Dir(filepath.Dir(config)), nil
		}
	}
	return ReadActive(data)
}

// ReadActive is the workspace last selected on this machine, when it still
// is a directory; "" for none.
func ReadActive(data string) (string, error) {
	text, err := os.ReadFile(filepath.Join(data, ActiveFile))
	if err != nil {
		return "", nil
	}
	var state map[string]any
	if json.Unmarshal(text, &state) != nil {
		return "", nil
	}
	named, _ := state["workspace"].(string)
	if strings.TrimFunc(named, unicode.IsSpace) == "" {
		return "", nil
	}
	workspace, err := base.HostDirectory(named, true)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(workspace); err != nil || !info.IsDir() {
		return "", nil
	}
	return workspace, nil
}

// WriteActive selects workspace on this machine, registering it first.
func WriteActive(data, workspace string) error {
	if err := Register(data, workspace); err != nil {
		return err
	}
	text, err := base.DumpSharedJSON(map[string]any{
		"workspace":  workspace,
		"config_dir": filepath.Join(workspace, ".guildbotics", "config"),
	})
	if err != nil {
		return err
	}
	return base.AtomicWrite(filepath.Join(data, ActiveFile), []byte(text))
}

// RegistryError is why the registry at Path cannot be read.
type RegistryError struct {
	Path string
	Err  error
}

func (e *RegistryError) Error() string { return e.Path + ": " + e.Err.Error() }

func (e *RegistryError) Unwrap() error { return e.Err }

// Registered are the workspaces this machine has opened, in the order it
// opened them.
func Registered(data string) ([]string, error) {
	path := filepath.Join(data, registryFile)
	text, found, err := base.ReadHostFileIfPresent(path)
	if err != nil || !found {
		return nil, registryError(path, err)
	}
	var named []string
	if err := base.DecodeJSON(text, &named); err != nil {
		return nil, registryError(path, err)
	}
	locations := make([]string, 0, len(named))
	for _, name := range named {
		location, err := base.NormalizePath(name, "")
		if err != nil {
			return nil, registryError(path, err)
		}
		locations = append(locations, location)
	}
	return locations, nil
}

func registryError(path string, err error) error {
	if err == nil {
		return nil
	}
	return &RegistryError{path, err}
}

// Spelled is the plain path workspace as the registry spells it, else as the
// disk does. Other records name a workspace by its registered spelling, so
// selecting it in another case must not change that.
func Spelled(data, workspace string) (string, error) {
	locations, err := Registered(data)
	if err != nil {
		return "", err
	}
	// An earlier version could register one directory in two cases.
	if slices.Contains(locations, workspace) {
		return workspace, nil
	}
	named := base.DiskName(workspace)
	for _, location := range locations {
		if base.SamePath(location, named) {
			return location, nil
		}
	}
	return named, nil
}

// Register remembers workspace in the machine's registry.
func Register(data, workspace string) error {
	_, err := Add(data, workspace)
	return err
}

// Add is Register answering whether workspace was not registered before.
func Add(data, workspace string) (bool, error) {
	workspace, err := base.HostDirectory(workspace, true)
	if err != nil {
		return false, err
	}
	added := false
	_, err = updateRegistry(data, func(locations []string) ([]string, bool) {
		if slices.ContainsFunc(locations, func(l string) bool { return base.SamePath(l, workspace) }) {
			return locations, false
		}
		added = true
		return append(locations, workspace), true
	})
	return added && err == nil, err
}

// Unregister forgets workspace, named as it was registered, without
// reaching it: a registration may name a path that no longer opens. Nothing
// on disk but the registry changes. The workspaces left are answered.
func Unregister(data, workspace string) ([]string, error) {
	workspace, err := base.NormalizePath(workspace, "")
	if err != nil {
		return nil, err
	}
	return updateRegistry(data, func(locations []string) ([]string, bool) {
		return slices.DeleteFunc(locations, func(l string) bool { return l == workspace }), true
	})
}

// updateRegistry changes the registry under its lock; apply says whether
// to write it.
func updateRegistry(data string, apply func([]string) ([]string, bool)) ([]string, error) {
	data, err := base.HostDirectory(data, true)
	if err != nil {
		return nil, err
	}
	lock, err := base.HoldLock(filepath.Join(data, registryLock), registryTimeout)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	locations, err := Registered(data)
	if err != nil {
		return nil, err
	}
	locations, changed := apply(locations)
	if !changed {
		return locations, nil
	}
	// As Python's json.dumps writes a list: one space after each comma.
	quoted := make([]string, len(locations))
	for i, location := range locations {
		if quoted[i], err = base.CompactJSON(location); err != nil {
			return nil, err
		}
	}
	return locations, base.AtomicWrite(filepath.Join(data, registryFile), []byte("["+strings.Join(quoted, ", ")+"]\n"))
}

// RelocateSelection reads the stored selection without resolving the old path.
// Its returned operation can resume between the registry and selection writes.
func RelocateSelection(data, language string, moves map[string]string, invalid error) (func() error, error) {
	roots, err := Registered(data)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(data, ActiveFile)
	raw, found, err := base.ReadHostFileIfPresent(path)
	if err != nil {
		return nil, err
	}
	var active struct {
		Workspace string `json:"workspace"`
	}
	if found {
		if err := base.DecodeJSON(raw, &active); err != nil {
			return nil, base.RecordDecodeError(language, path, err)
		}
		if !filepath.IsAbs(active.Workspace) {
			return nil, fmt.Errorf("%s: %w", path, invalid)
		}
	}
	seen := map[string]bool{}
	var updated []string
	for _, root := range roots {
		if to := base.MovedPath(moves, root); to != "" {
			root = to
		}
		if !seen[root] {
			updated = append(updated, root)
			seen[root] = true
		}
	}
	to := base.MovedPath(moves, active.Workspace)
	return func() error {
		if !slices.Equal(roots, updated) {
			_, err := updateRegistry(data, func([]string) ([]string, bool) { return updated, true })
			if err != nil {
				return err
			}
		}
		if to != "" {
			return WriteActive(data, to)
		}
		return nil
	}, nil
}
