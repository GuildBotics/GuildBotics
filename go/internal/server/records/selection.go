package records

import (
	"encoding/json/v2"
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
	activeFile      = "active-workspace.json"
	registryFile    = "workspaces.json"
	registryLock    = "workspaces.lock"
	registryTimeout = 30 * time.Second
)

// RestoreWorkspace is the workspace the server opens on this machine (data
// is <machine root>/data), if any: root (GUILDBOTICS_WORKSPACE_ROOT), else
// the workspace whose .guildbotics/config configDir
// (GUILDBOTICS_CONFIG_DIR) is, else the one last selected. It is
// registered.
func RestoreWorkspace(data, root, configDir string) (string, error) {
	workspace, err := resolve(data, root, configDir)
	if err != nil || workspace == "" {
		return "", err
	}
	return workspace, register(data, workspace)
}

func resolve(data, root, configDir string) (string, error) {
	if root = strings.TrimFunc(root, unicode.IsSpace); root != "" {
		return base.HostDirectory(root, true)
	}
	if configDir = strings.TrimFunc(configDir, unicode.IsSpace); configDir != "" {
		config, err := base.HostDirectory(configDir, true)
		if err != nil || filepath.Base(config) != "config" || filepath.Base(filepath.Dir(config)) != ".guildbotics" {
			return "", err
		}
		return filepath.Dir(filepath.Dir(config)), nil
	}
	return readActive(data)
}

// readActive is the workspace last selected on this machine, when it still
// is a directory.
func readActive(data string) (string, error) {
	text, err := os.ReadFile(filepath.Join(data, activeFile))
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

// register remembers workspace in the machine's registry, in the order the
// workspaces were opened.
func register(data, workspace string) error {
	workspace, err := base.HostDirectory(workspace, true)
	if err != nil {
		return err
	}
	if data, err = base.HostDirectory(data, true); err != nil {
		return err
	}
	lock, err := base.HoldLock(filepath.Join(data, registryLock), registryTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	path := filepath.Join(data, registryFile)
	text, found, err := base.ReadHostFileIfPresent(path)
	if err != nil {
		return err
	}
	var named []string
	if found {
		if err := json.Unmarshal(text, &named); err != nil {
			return &os.PathError{Op: "read", Path: path, Err: err}
		}
	}
	locations := make([]string, 0, len(named)+1)
	for _, name := range named {
		location, err := base.NormalizePath(name, "")
		if err != nil {
			return &os.PathError{Op: "read", Path: path, Err: err}
		}
		locations = append(locations, location)
	}
	if slices.Contains(locations, workspace) {
		return nil
	}
	// As Python's json.dumps writes a list: one space after each comma.
	quoted := make([]string, 0, len(locations)+1)
	for _, location := range append(locations, workspace) {
		text, err := base.CompactJSON(location)
		if err != nil {
			return err
		}
		quoted = append(quoted, text)
	}
	return base.AtomicWrite(path, []byte("["+strings.Join(quoted, ", ")+"]\n"))
}
