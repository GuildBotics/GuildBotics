package client

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"guildbotics/go/internal/base"
)

// unsafeAncestor is a directory leading to the storage that another
// account could use to substitute a path, and that is not GuildBotics's to
// fix.
type unsafeAncestor string

func (u unsafeAncestor) Error() string { return string(u) }

// protectStorage creates storage and secures the directories leading to
// it as the runtime's catalog requires, as the runtime would otherwise run
// without its volumes and caches. Every way it fails tells how to fix it.
func protectStorage(storage, managed, language string) error {
	err := secureStorage(storage, managed)
	if unsafe, ok := errors.AsType[unsafeAncestor](err); ok {
		return errors.New(base.T(language, "cli.server.runner_storage_unprotected", "path", string(unsafe)))
	}
	if failure, ok := errors.AsType[*fs.PathError](err); ok {
		return errors.New(base.T(language, "cli.server.runner_storage_failed", "path", failure.Path, "reason", failure.Err.Error()))
	}
	return err
}

// secureStorage applies the catalog's rule: every directory down to
// storage is owned by this account or root and, above the first directory
// private to this account, not writable by group or others unless sticky.
// Directories at or under managed, GuildBotics's own, lose group and other
// write; another unsafe one is an unsafeAncestor.
func secureStorage(storage, managed string) error {
	if err := os.MkdirAll(storage, 0o700); err != nil {
		return err
	}
	storage, err := filepath.EvalSymlinks(storage)
	if err != nil {
		return err
	}
	if managed, err = filepath.EvalSymlinks(managed); err != nil {
		return err
	}
	var dirs []string
	for dir := storage; ; dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
		if filepath.Dir(dir) == dir {
			break
		}
	}
	uid, private := uint32(os.Geteuid()), false
	for _, dir := range slices.Backward(dirs) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		mode, owner := info.Mode(), info.Sys().(*syscall.Stat_t).Uid
		if mode&0o022 != 0 && owner == uid && (dir == managed || strings.HasPrefix(dir, managed+"/")) {
			mode &^= 0o022
			if err := os.Chmod(dir, mode); err != nil {
				return err
			}
		}
		if owner != uid && owner != 0 || !private && mode&0o022 != 0 && mode&fs.ModeSticky == 0 {
			return unsafeAncestor(dir)
		}
		private = private || owner == uid && mode&0o077 == 0
	}
	return nil
}
