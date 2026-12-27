//go:build windows && amd64

package client

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner/native"
)

// A protected copy must never run the user's CLI installation or use an
// unpinned executable from the forwarded server as a privileged update.
var windowsIdentity = native.WindowsIdentity

func ProtectedRunner() bool {
	_, installed, elevated, err := windowsIdentity()
	return installed || err != nil && elevated
}

func protectedMachineRoot(language string) (string, error) {
	root, installed, elevated, err := windowsIdentity()
	if err != nil && elevated {
		return "", err
	}
	if !installed {
		return "", nil
	}
	if !elevated {
		return "", errors.New(base.T(language, "cli.server.runner_windows_setup"))
	}
	for _, dir := range []string{root, filepath.Join(root, "bin"), filepath.Join(root, "runner")} {
		if err := checkAdminDirectory(dir); err != nil {
			return "", storageProblem(language, dir, err)
		}
	}
	return root, nil
}

// protectedCommand is the command of the protected runner of this machine, ""
// without one.
func protectedCommand() string {
	root, err := native.ProtectedRoot()
	if err != nil {
		return ""
	}
	command := filepath.Join(root, "bin", "guildbotics.exe")
	if _, err := os.Stat(command); err != nil {
		return ""
	}
	return command
}

// InstallWindowsRunner is invoked from an administrator-staged, verified
// release. The trusted hash comes from the Hub over an independent channel.
func InstallWindowsRunner(ctx context.Context, m Machine, digest, pin, subnet, dns string) error {
	language := language(ctx, m.Env.Lookup)
	root, err := native.ProtectedRoot()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !windows.GetCurrentProcessToken().IsElevated() || !strings.EqualFold(exe, filepath.Join(root, "setup", "guildbotics.exe")) || len(supervisorImage) == 0 {
		return errors.New(base.T(language, "cli.server.runner_windows_setup"))
	}
	for _, path := range []string{root, filepath.Dir(exe)} {
		if err := checkAdminDirectory(path); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	if !strings.EqualFold(protocol.ClientDigest(data), digest) {
		return errors.New(base.T(language, "cli.server.update_hash_mismatch"))
	}
	publicKey, err := hex.DecodeString(pin)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		return errors.New(base.T(language, "cli.server.runner_windows_key"))
	}
	port, err := protocol.ParsePort(m.Env.get(protocol.PortEnv), language)
	if err != nil {
		return err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	computer, err := os.Hostname()
	if err != nil {
		return err
	}
	ps := filepath.Join(system, "WindowsPowerShell", "v1.0")
	env := map[string]string{
		"COMPUTERNAME": computer, "SystemDrive": filepath.VolumeName(system), "SystemRoot": filepath.Dir(system), "windir": filepath.Dir(system), "PATH": system + ";" + ps,
		"PSModulePath": filepath.Join(ps, "Modules"), "TEMP": filepath.Join(root, "temp"), "TMP": filepath.Join(root, "temp"),
		"LOCALAPPDATA": root, "USERPROFILE": root, "ProgramFiles": filepath.Dir(filepath.Dir(root)),
	}
	m.Env.Lookup = func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	m.LookPath = func(string) (string, error) { return filepath.Join(ps, "powershell.exe"), nil }
	for _, path := range []string{"temp", "bin", "runner"} {
		dir := filepath.Join(root, path)
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		if err := checkAdminDirectory(dir); err != nil {
			return err
		}
	}
	lock, err := base.HoldLock(filepath.Join(root, "setup.lock"), base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	home, err := prepareWindowsStorage(root, language)
	if err != nil {
		return err
	}
	if err := windowsTasks(ctx, m, root, port, "preflight"); err != nil {
		return err
	}
	// A manual verified setup supersedes any pending automatic update.
	for _, suffix := range []string{".previous", ".next.exe"} {
		if err := os.Remove(filepath.Join(root, "bin", "guildbotics.exe"+suffix)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := native.PrepareNetwork(ctx, home, language, subnet, dns); err != nil {
		return err
	}
	return installProtected(filepath.Join(root, "bin"), data, supervisorImage, publicKey, func() error {
		return windowsTasks(ctx, m, root, port, "protected")
	})
}

// Roll back the binaries and trust anchor on a partial update. The task must be stopped and
// disabled before installation; the existing CLI and tunnel are independent.
func installProtected(bin string, worker, supervisor, key []byte, register func() error) (err error) {
	for _, item := range []struct {
		name string
		data []byte
	}{{"guildbotics.exe", worker}, {"guildbotics-runner.exe", supervisor}, {"release.pub", key}} {
		path := filepath.Join(bin, item.name)
		old, readErr := os.ReadFile(path)
		if readErr != nil && !os.IsNotExist(readErr) {
			return readErr
		}
		if err := base.AtomicWriteMode(path, item.data, 0755); err != nil {
			return err
		}
		defer func() {
			if err == nil {
				return
			}
			if os.IsNotExist(readErr) {
				err = errors.Join(err, os.Remove(path))
			} else {
				err = errors.Join(err, base.AtomicWriteMode(path, old, 0755))
			}
		}()
	}
	return register()
}

var importImage = native.ImportWindowsImage

// RegisterWindowsImage is only available from the installed, protected copy.
func RegisterWindowsImage(ctx context.Context, m Machine, ref, digest, source string, useTemp func(string) (string, error)) error {
	lang := language(ctx, m.Env.Lookup)
	root, err := protectedMachineRoot(lang)
	if err != nil {
		return err
	}
	if root == "" {
		return errors.New(base.T(lang, "cli.server.runner_windows_setup"))
	}
	home, err := prepareWindowsStorage(root, lang)
	if err != nil {
		return err
	}
	temp := filepath.Join(root, "temp")
	if err := checkAdminDirectory(temp); err != nil {
		return err
	}
	lock, err := base.HoldLock(filepath.Join(root, "setup.lock"), base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	actual, err := useTemp(temp)
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(actual), temp) {
		return windows.ERROR_ACCESS_DENIED
	}
	if err := importImage(ctx, home, ref, digest, source); err != nil {
		return fmt.Errorf("%s: %w", base.T(lang, "cli.server.runner_windows_image", "image", ref, "path", home), withoutURL(err))
	}
	return nil
}
