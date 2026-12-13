package environment

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// sensitive are the host's credential stores, protected whichever tools
// GuildBotics supports.
var sensitive = []string{
	".ssh", ".gnupg", ".aws", ".kube", ".docker", ".config/gh", ".local/share/keyrings",
	".guildbotics", ".codex", ".claude", ".grok", ".copilot", ".gemini", ".agents",
}

const (
	filesystemKeys = "intelligences.agent_environment.filesystem."
)

func refusal(key string, params ...string) error {
	return &vm.Failure{Key: key, Params: params}
}

// WorkspaceLocation validates a workspace directory.
func WorkspaceLocation(path, home string) (string, error) {
	return location(path, home, false)
}

// NewWorkspaceLocation is WorkspaceLocation for a workspace about to be
// created: its name may end in directories that do not exist yet.
func NewWorkspaceLocation(path, home string) (string, error) {
	return location(path, home, true)
}

func location(path, home string, missing bool) (string, error) {
	home, err := base.NormalizePath(home, "")
	if err != nil {
		return "", err
	}
	workspace, err := base.HostDirectory(path, missing)
	if problem, ok := errors.AsType[*base.PathProblem](err); ok && errors.Is(problem.Err, fs.ErrPermission) {
		if runtime.GOOS == "darwin" && within(problem.Path, filepath.Join(home, "Documents")) {
			return "", refusal(filesystemKeys+"macos_documents", "path", problem.Path, "app", "")
		}
		return "", refusal(filesystemKeys+"permission_denied", "path", problem.Path)
	}
	if err != nil {
		return "", err
	}
	return workspace, nil
}
func exposes(source, protected string) error {
	return refusal("safe_paths.protected", "path", source, "protected", protected)
}

// ValidateMountSource checks that the runtime source can be
// reached through directories without following a link. It may be under a
// protected directory, as a precise piece of state the runtime mounts, but
// may contain none.
func ValidateMountSource(path string, denied []string) (string, error) {
	source, err := base.NormalizePath(path, "")
	if err != nil {
		return "", err
	}
	for _, protected := range denied {
		if within(protected, source) {
			return "", exposes(source, protected)
		}
	}
	parent, leaf := filepath.Dir(source), filepath.Base(source)
	if parent == source {
		return "", refusal(runtimeKeys+"root_mount", "path", source)
	}
	unavailable := func(err error) error {
		return refusal("safe_paths.unavailable", "path", source, "reason", err.Error())
	}
	dir, err := base.OpenHostDirectory(parent, false)
	if err != nil {
		return "", unavailable(err)
	}
	defer dir.Close()
	mode, err := dir.Lstat(leaf)
	if err != nil {
		return "", unavailable(err)
	}
	switch {
	case mode.IsDir():
		opened, err := dir.OpenDir(leaf)
		if err != nil {
			return "", unavailable(err)
		}
		_ = opened.Close()
	case mode.IsRegular():
		file, err := dir.OpenFile(leaf, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", unavailable(err)
		}
		info, err := file.Stat()
		_ = file.Close()
		if err != nil {
			return "", unavailable(err)
		}
		if !info.Mode().IsRegular() {
			return "", refusal(runtimeKeys+"not_file_or_directory", "path", source)
		}
	default:
		return "", refusal(runtimeKeys+"not_file_or_directory", "path", source)
	}
	return source, nil
}

// protectedDirectories includes credential stores and every registered workspace's state.
func protectedDirectories(home, workspace string, registered []string) []string {
	var denied []string
	for _, name := range sensitive {
		denied = append(denied, protectedNames(filepath.Join(home, name))...)
	}
	for _, root := range append([]string{workspace}, registered...) {
		denied = append(denied, protectedNames(filepath.Join(root, ".guildbotics"))...)
	}
	return denied
}
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
