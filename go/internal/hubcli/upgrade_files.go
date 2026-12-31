package hubcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
)

type upgradeStep struct {
	format  string
	version uint64
	convert func(dataRoots, string, func(string) (string, error)) error
}

type stagedUpgrade struct {
	path, dir string
	installed bool
}

type upgradeFiles []*stagedUpgrade

// Keep each copy on the original filesystem. A later step sees earlier
// edits, while no live file changes until the last converter succeeds.
func (files *upgradeFiles) stagedFile(path string) (string, error) {
	for _, f := range *files {
		if f.path == path {
			return filepath.Join(f.dir, "new.tmp"), nil
		}
	}
	if !filepath.IsAbs(path) || strings.Contains(path, "\n") {
		return "", fmt.Errorf("invalid upgrade path %q", path)
	}
	parent, err := base.OpenHostDirectory(filepath.Dir(path), false)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	src, err := parent.OpenRegular(filepath.Base(path))
	if err != nil {
		return "", err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected regular file: %s", path)
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), ".hub-upgrade-")
	if err != nil {
		return "", err
	}
	*files = append(*files, &stagedUpgrade{path: path, dir: dir})
	name := filepath.Join(dir, "new.tmp")
	out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, src)
	return name, errors.Join(err, out.Close())
}

func (files *upgradeFiles) upgrade(roots dataRoots, host string) error {
	identity, err := base.AcquireIdentityLock(roots.Files[0], base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer identity.Release()
	for _, root := range roots.Files[1:] {
		lock, err := identity.Workspace(root, base.SharedWriteTimeout)
		if err != nil {
			return err
		}
		defer lock.Release()
	}
	return files.apply(roots, host, os.Getenv("GUILDBOTICS_HUB_UPGRADE_JOURNAL"))
}

// Restore and transfer own private copies. Their callers discard the entire
// staging tree on failure, so never enlist these files in the live journal.
func checkCopiedRecords(language string, roots dataRoots, upgradeLocal bool) ([]recordEdit, error) {
	var files upgradeFiles
	err := files.apply(roots, "", "")
	if err = errors.Join(err, files.finish(false)); err != nil {
		return nil, err
	}
	edits, err := checkRecords(language, roots.Files, upgradeLocal)
	if err != nil || len(files) == 0 {
		return edits, err
	}
	identity := roots.Files[0]
	err = base.NewSharedWrites(identity, "").Transaction(func(writer *base.Writer) error {
		return writeSharedSchema(writer, identity)
	})
	return edits, err
}

func (files *upgradeFiles) apply(roots dataRoots, host, journal string) error {
	for _, step := range upgradePath {
		// Before code host restoration only shared records are available.
		if host == "" && step.format != "shared" {
			continue
		}
		if err := step.convert(roots, host, files.stagedFile); err != nil {
			return fmt.Errorf("%s %d: %w", step.format, step.version, err)
		}
	}
	// Hand ownership to the service script before the first replacement.
	// Its rollback also handles a killed upgrade with only some files installed.
	pending := *files
	if journal != "" && len(*files) > 0 {
		var entries strings.Builder
		for _, f := range *files {
			fmt.Fprintln(&entries, base.GitPath(f.dir))
			fmt.Fprintln(&entries, filepath.Base(f.path))
		}
		if err := base.AtomicWriteMode(journal, []byte(entries.String()), 0600); err != nil {
			return err
		}
		*files = nil
	}
	for _, f := range pending {
		if host != "" {
			if err := os.Link(f.path, filepath.Join(f.dir, "old.tmp")); err != nil {
				return err
			}
		}
		if err := os.Rename(filepath.Join(f.dir, "new.tmp"), f.path); err != nil {
			return err
		}
		f.installed = true
	}
	return nil
}

func (files upgradeFiles) finish(rollback bool) error {
	var result error
	for _, f := range files {
		if rollback && f.installed {
			if err := os.Rename(filepath.Join(f.dir, "old.tmp"), f.path); err != nil {
				result = errors.Join(result, err)
				continue
			}
		}
		result = errors.Join(result, os.RemoveAll(f.dir))
	}
	return result
}
