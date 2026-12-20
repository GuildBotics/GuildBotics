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
	"unsafe"

	"golang.org/x/sys/windows"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/runner/native"
)

// A protected copy must never run the user's CLI installation or use an
// unpinned executable from the forwarded server as a privileged update.
func ProtectedRunner() bool {
	root, err := native.ProtectedRoot()
	if err != nil {
		return windows.GetCurrentProcessToken().IsElevated()
	}
	exe, err := os.Executable()
	return err == nil && strings.EqualFold(exe, filepath.Join(root, "bin", "guildbotics.exe"))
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
	for _, path := range []string{"temp", "bin", "runner", "runner/native"} {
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
	if err := windowsTasks(ctx, m, root, port, "preflight"); err != nil {
		return err
	}
	// A manual verified setup supersedes any pending automatic update.
	for _, suffix := range []string{".previous", ".next.exe"} {
		if err := os.Remove(filepath.Join(root, "bin", "guildbotics.exe"+suffix)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := native.PrepareNetwork(ctx, filepath.Join(root, "runner", "native"), language, subnet, dns); err != nil {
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

// Reject user-owned or user-writable installation trees. An owner could
// restore write access even without a grant in the current DACL.
func checkAdminDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return windows.ERROR_ACCESS_DENIED
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if !adminOnly(sd) {
		return &os.PathError{Op: "ACL", Path: path, Err: windows.ERROR_ACCESS_DENIED}
	}
	return nil
}

func adminOnly(sd *windows.SECURITY_DESCRIPTOR) bool {
	trusted := func(sid *windows.SID) bool {
		return sid != nil && (sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.IsWellKnown(windows.WinLocalSystemSid))
	}
	owner, _, err := sd.Owner()
	if err != nil || !trusted(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	const propagate = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	inherited := false
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !trusted(sid) {
			return false
		}
		if sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) && ace.Header.AceFlags&propagate == propagate {
			inherited = true
		}
	}
	return inherited
}

// RegisterWindowsImage is only available from the installed, protected copy.
func RegisterWindowsImage(ctx context.Context, m Machine, ref, digest, source string) error {
	lang := language(ctx, m.Env.Lookup)
	root, err := native.ProtectedRoot()
	if err != nil {
		return err
	}
	if !ProtectedRunner() || !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New(base.T(lang, "cli.server.runner_windows_setup"))
	}
	home := filepath.Join(root, "runner", "native")
	temp := filepath.Join(root, "temp")
	for _, p := range []string{root, filepath.Join(root, "bin"), temp, filepath.Dir(home), home} {
		if err := checkAdminDirectory(p); err != nil {
			return err
		}
	}
	lock, err := base.HoldLock(filepath.Join(root, "setup.lock"), base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	// HCS stages upper layers using the process temporary directory.
	if err := os.Setenv("TMP", temp); err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(os.TempDir()), temp) {
		return windows.ERROR_ACCESS_DENIED
	}
	if err := native.ImportWindowsImage(ctx, home, ref, digest, source); err != nil {
		return fmt.Errorf("%s: %w", base.T(lang, "cli.server.runner_windows_image", "image", ref, "path", home), withoutURL(err))
	}
	return nil
}
