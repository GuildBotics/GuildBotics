package environment

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// RunFilesRetention is how long a run's files are kept after it ended.
const RunFilesRetention = 7 * 24 * time.Hour

var (
	errInvalidRun  = errors.New("invalid run ID")
	ErrRunActive   = errors.New("the run is active")
	errNotRegular  = errors.New("not a regular file")
	errInvalidPath = errors.New("invalid artifact path")
)

// RunFilesDir is the directory of the run id's files: the only part of its
// run directory a guest sees.
func RunFilesDir(data, id string) (string, error) {
	if len(id) != 32 || strings.Trim(id, "0123456789abcdefABCDEF") != "" {
		return "", errInvalidRun
	}
	return filepath.Join(data, "run", "files", id, "work"), nil
}

// RunLease holds a run's files for the run that writes them.
type RunLease struct {
	Path string
	lock *base.FileLock
	dir  *base.Dir
}

// Release lets readers have the run's files, its retention starting now.
func (l *RunLease) Release() {
	// The time is the host's, set before the lock goes.
	_ = base.Touch(l.lock.File(), time.Now())
	l.lock.Release()
	l.dir.Close()
}

// lease locks the run directory dir's lease file, made with create; nil
// when another holds it.
func lease(dir *base.Dir, create, shared bool) (*base.FileLock, error) {
	flag := os.O_RDWR
	if create {
		flag |= os.O_CREATE
	}
	file, err := dir.OpenFile("lease", flag, 0o600)
	if err != nil {
		return nil, err
	}
	held, err := base.TryLockWholeFile(file, shared)
	if held == nil {
		file.Close()
	}
	return held, err
}

// PrepareRunFiles holds the run id's files for writing, keeping what an
// earlier attempt of it left once that attempt has let go of them, and
// prunes the runs past their retention.
func PrepareRunFiles(data, id string) (*RunLease, error) {
	if err := PruneRunFiles(data); err != nil {
		return nil, err
	}
	path, err := RunFilesDir(data, id)
	if err != nil {
		return nil, err
	}
	parent, err := base.OpenHostDirectory(filepath.Dir(path), true)
	if err != nil {
		return nil, err
	}
	held, err := lease(parent, true, false)
	if held == nil {
		parent.Close()
		if err == nil {
			err = ErrRunActive
		}
		return nil, err
	}
	failed := func(err error) (*RunLease, error) {
		held.Release()
		parent.Close()
		return nil, err
	}
	// A crash between the two renames in replaceWork leaves the last
	// complete attempt beside the missing work directory.
	if _, err := parent.Lstat("work"); errors.Is(err, fs.ErrNotExist) {
		if err := parent.Rename("work.previous", "work"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return failed(err)
		}
	}
	if err := parent.Mkdir("work", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return failed(err)
	}
	work, err := parent.OpenDir("work")
	if err != nil {
		return failed(err)
	}
	work.Close()
	return &RunLease{Path: path, lock: held, dir: parent}, nil
}

// RunFiles are a finished run's files, held for reading.
type RunFiles struct {
	dir  *base.Dir
	lock *base.FileLock
	run  *base.Dir
}

// Close lets go of the run's files.
func (r *RunFiles) Close() {
	r.dir.Close()
	r.lock.Release()
	r.run.Close()
}

// CompletedRunFiles holds the files of the run id for reading, once its run
// has let go of them and while they are kept.
func CompletedRunFiles(data, id string) (*RunFiles, error) {
	path, err := RunFilesDir(data, id)
	if err != nil {
		return nil, err
	}
	parent, err := base.OpenHostDirectory(filepath.Dir(path), false)
	if err != nil {
		return nil, err
	}
	held, err := lease(parent, false, true)
	if held == nil {
		parent.Close()
		if err == nil {
			err = ErrRunActive
		}
		return nil, err
	}
	failed := func(err error) (*RunFiles, error) {
		held.Release()
		parent.Close()
		return nil, err
	}
	info, err := held.File().Stat()
	if err != nil {
		return failed(err)
	}
	if time.Since(info.ModTime()) >= RunFilesRetention {
		return failed(fs.ErrNotExist)
	}
	work, err := parent.OpenDir("work")
	if err != nil {
		return failed(err)
	}
	return &RunFiles{dir: work, lock: held, run: parent}, nil
}

// PruneRunFiles removes the runs whose files are past their retention and
// held by no one. A run directory without a lease file, left by a process
// that crashed before making it, is as old as the directory.
func PruneRunFiles(data string) error {
	path := filepath.Join(data, "run", "files")
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	root, err := base.OpenHostDirectory(path, false)
	if err != nil {
		return err
	}
	defer root.Close()
	cleanup, err := root.OpenFile(".cleanup", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	pruning, err := base.TryLockFile(cleanup)
	if pruning == nil {
		cleanup.Close()
		return err
	}
	defer pruning.Release()
	entries, err := root.File().ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".cleanup" {
			continue
		}
		if err := pruneRun(root, entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

func pruneRun(root *base.Dir, name string) error {
	dir, err := root.OpenDir(name)
	if err != nil {
		return nil
	}
	defer dir.Close()
	var orphaned time.Time
	if _, err := dir.Lstat("lease"); err != nil {
		info, err := dir.File().Stat()
		if err != nil {
			return err
		}
		orphaned = info.ModTime()
	}
	held, err := lease(dir, true, false)
	if held == nil {
		return err
	}
	defer held.Release()
	if !orphaned.IsZero() {
		if err := base.Touch(held.File(), orphaned); err != nil {
			return err
		}
	}
	info, err := held.File().Stat()
	if err != nil {
		return err
	}
	if time.Since(info.ModTime()) >= RunFilesRetention {
		// Windows removes no directory a handle holds; the lease stays held.
		dir.Close()
		return os.RemoveAll(filepath.Join(root.Path(), name))
	}
	return nil
}

// Regular opens the regular file at the relative path name among the run's
// files, through no link and without blocking on what is not a file.
func (r *RunFiles) Regular(name string) (*os.File, error) {
	parts := strings.Split(name, "/")
	// As Rust's Path::components read it: a "." between names is no part.
	if name == "" || strings.ContainsAny(name, "\\\x00") || parts[0] == "" || parts[0] == "." {
		return nil, errInvalidPath
	}
	var kept []string
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			return nil, errInvalidPath
		}
		kept = append(kept, part)
	}
	if len(kept) == 0 {
		return nil, errInvalidPath
	}
	dir := r.dir
	for _, part := range kept[:len(kept)-1] {
		next, err := dir.OpenDir(part)
		if dir != r.dir {
			dir.Close()
		}
		if err != nil {
			return nil, err
		}
		dir = next
	}
	if dir != r.dir {
		defer dir.Close()
	}
	file, err := dir.OpenRegular(kept[len(kept)-1])
	if err != nil {
		return nil, errors.Join(errNotRegular, err)
	}
	return file, nil
}

// List indexes regular artifacts without following links. Large files are
// listed separately so the client can explain why they cannot be downloaded.
func (r *RunFiles) List(limit int64) (files, oversized []string, err error) {
	files, oversized = []string{}, []string{}
	var walk func(*base.Dir, string, int) error
	walk = func(dir *base.Dir, prefix string, depth int) error {
		if depth > 32 {
			return nil
		}
		for len(files)+len(oversized) < 1000 {
			entries, err := dir.File().ReadDir(1)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			entry := entries[0]
			name := entry.Name()
			switch {
			case entry.Type().IsRegular():
				file, err := dir.OpenRegular(name)
				if err != nil {
					continue
				}
				info, err := file.Stat()
				_ = file.Close()
				if err != nil {
					return err
				}
				if info.Size() > limit {
					oversized = append(oversized, prefix+name)
				} else {
					files = append(files, prefix+name)
				}
			case entry.IsDir():
				if child, err := dir.OpenDir(name); err == nil {
					err := walk(child, prefix+name+"/", depth+1)
					child.Close()
					if err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	err = walk(r.dir, "", 0)
	slices.Sort(files)
	return
}

// RunFileLimit applies to both listed and downloaded artifacts.
const RunFileLimit = 64 << 20

func ReadRunFile(data, id, path string) ([]byte, error) {
	run, err := CompletedRunFiles(data, id)
	if err != nil {
		return nil, err
	}
	defer run.Close()
	file, err := run.Regular(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, RunFileLimit+1))
	if len(content) > RunFileLimit {
		return nil, fs.ErrInvalid
	}
	return content, err
}
