package base

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// HomeEnv names another machine root than ~/.guildbotics, so a version
// under development never touches the machine's own records.
const HomeEnv = "GUILDBOTICS_HOME"

// IdentityRootEnv names the root of the members' identities, as the Python
// version reads it.
const IdentityRootEnv = "GUILDBOTICS_IDENTITY_ROOT"

// LookupEnv reads one variable of the environment the entry was started
// with, as os.LookupEnv does; it is how the entry passes it down.
type LookupEnv func(name string) (string, bool)

// UserHomeEnv is the OS-owned home variable, independent of shell-specific
// overrides.
func UserHomeEnv() string {
	if runtime.GOOS == "windows" {
		return "USERPROFILE"
	}
	return "HOME"
}

// UserHome is the user's home directory, or "" when it is not set.
func UserHome(env LookupEnv) string {
	home, _ := env(UserHomeEnv())
	return home
}

// ManagedCLI is the managed executable installed under the machine root.
func ManagedCLI(root string) string {
	name := "guildbotics"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(root, "bin", name)
}

// managedCLIMark marks the installed binary's directory, so a standalone
// copy cannot select a machine root merely by being named bin/guildbotics.
const managedCLIMark = ".guildbotics-installed"

// MarkManagedCLI marks binary as the installed one.
func MarkManagedCLI(binary string) error {
	return AtomicWrite(filepath.Join(filepath.Dir(binary), managedCLIMark), nil)
}

// installedRoot is the root of the managed Unix executable this process
// runs, or "". Replacing the binary during an update does not change it.
var installedRoot = sync.OnceValue(func() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	executable, err := os.Executable()
	if err != nil {
		return ""
	}
	if executable, err = Canonicalize(executable); err != nil {
		return ""
	}
	root := filepath.Dir(filepath.Dir(executable))
	info, err := os.Lstat(filepath.Join(filepath.Dir(executable), managedCLIMark))
	if executable != ManagedCLI(root) || err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return root
})

// MachineRoot is where the machine's own records are: GUILDBOTICS_HOME,
// else the managed Unix executable's root, else ~/.guildbotics.
func MachineRoot(env LookupEnv) (string, error) {
	configured, set := env(HomeEnv)
	return rootFrom(configured, set, UserHome(env), installedRoot)
}

func rootFrom(configured string, set bool, home string, installed func() string) (string, error) {
	switch {
	case set && configured == "":
		return "", errors.New(HomeEnv + " is empty")
	case set:
		return configured, nil
	}
	if root := installed(); root != "" {
		return root, nil
	}
	if home == "" {
		return "", errors.New(UserHomeEnv() + " is not set; set " + HomeEnv)
	}
	return filepath.Join(home, ".guildbotics"), nil
}

// DataDir is the machine's own state: <machine root>/data.
func DataDir(env LookupEnv) (string, error) {
	root, err := MachineRoot(env)
	return filepath.Join(root, "data"), err
}

// IdentityRoot is the root of the members' identities, which every
// workspace of the machine shares: GUILDBOTICS_IDENTITY_ROOT, else
// <machine root>/identity.
func IdentityRoot(env LookupEnv) (string, error) {
	if root, _ := env(IdentityRootEnv); strings.TrimSpace(root) != "" {
		return strings.TrimSpace(root), nil
	}
	root, err := MachineRoot(env)
	return filepath.Join(root, "identity"), err
}

// PythonPackage is the Python package of the source tree this executable
// was built from: its bundled templates, and the code a command's isolated
// environment runs. It is "" in test binaries, which have no source tree.
func PythonPackage() string {
	if SourceRoot() == "" {
		return ""
	}
	return filepath.Join(SourceRoot(), "guildbotics")
}

// sourceMarks are the files of a source tree that a process using the tree
// holds shared: go.mod for Go builds, Cargo.toml for the Rust builds still
// running beside them.
var sourceMarks = []string{"go.mod", "Cargo.toml"}

// HoldSourceTree marks this executable's source tree in use until the
// process exits: the Hub update removes a build's tree only when no process
// holds it. Only advisory locks leave the tree's files writable, so Windows
// holds none.
func HoldSourceTree() { _ = sourceTreeHold() }

// sourceTreeHold keeps the shared-locked file open for the process's life.
var sourceTreeHold = sync.OnceValue(func() *os.File {
	if runtime.GOOS == "windows" || SourceRoot() == "" {
		return nil
	}
	file, err := os.Open(filepath.Join(SourceRoot(), sourceMarks[0]))
	if err != nil {
		return nil
	}
	// Waits only while an update removes this very tree, which then fails anyway.
	if lockShared(file) != nil {
		_ = file.Close()
		return nil
	}
	return file
})

// RemoveUnusedTree removes the source tree unless a process holds it, and
// says whether it did. A tree without its marks is an interrupted build
// that never ran.
func RemoveUnusedTree(tree string) (bool, error) {
	for _, mark := range sourceMarks {
		// The marks stay locked while the tree goes, so no process starts
		// holding it meanwhile.
		file, err := OpenDeletable(filepath.Join(tree, mark))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		lock, err := TryLockWholeFile(file, false)
		if lock == nil {
			_ = file.Close()
			return false, err
		}
		defer lock.Release()
	}
	if err := os.RemoveAll(tree); err != nil {
		return false, err
	}
	return true, nil
}
