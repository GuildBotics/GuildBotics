package memberrun

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

// ReturnedLimit is the most a runner's returned files unpack to.
const ReturnedLimit = 256 << 20

// MaxArchiveEntries is the most entries Unpack takes.
const MaxArchiveEntries = 200_000

// Pack is the gzipped tar of the directory path's regular files and
// directories, reached without following links; anything else is left out.
func Pack(path string) ([]byte, error) { return packWithout(path, "") }

// PackReturned is Pack of a run's returned files. Files over what the Hub
// takes are packed without the directory artifacts (none when empty), and
// their size is answered.
func PackReturned(path, artifacts string) ([]byte, *Returned, error) {
	dir, err := base.OpenHostDirectory(path, false)
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	size := &Returned{}
	if err := size.add(dir); err != nil {
		return nil, nil, err
	}
	if artifacts == "" || size.Bytes <= ReturnedLimit && size.Entries <= MaxArchiveEntries {
		artifacts, size = "", nil
	}
	archive, err := packWithout(path, artifacts)
	return archive, size, err
}

// add counts what Pack takes of dir.
func (r *Returned) add(dir *base.Dir) error {
	_, err := walk(dir, func(sub *base.Dir, name string) (bool, error) {
		r.Entries++
		if sub != nil {
			return false, r.add(sub)
		}
		file, err := dir.OpenRegular(name)
		if err != nil {
			return false, err
		}
		defer file.Close()
		info, err := file.Stat()
		if err == nil {
			r.Bytes += uint64(info.Size())
		}
		return false, err
	})
	return err
}

// packWithout is Pack without the directory's entry skip.
func packWithout(path, skip string) ([]byte, error) {
	dir, err := base.OpenHostDirectory(path, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	var out bytes.Buffer
	zipped, err := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	archive := tar.NewWriter(zipped)
	if err := pack(archive, dir, "", skip); err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := zipped.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func pack(archive *tar.Writer, dir *base.Dir, prefix, skip string) error {
	entries, err := dir.ReadDir()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := prefix + entry.Name()
		switch {
		case name == skip:
		case entry.IsDir():
			sub, err := dir.OpenDir(entry.Name())
			if err != nil {
				return err
			}
			err = archive.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755,
				ModTime: time.Unix(0, 0), Format: tar.FormatGNU})
			if err == nil {
				err = pack(archive, sub, name+"/", skip)
			}
			sub.Close()
			if err != nil {
				return err
			}
		case entry.Type().IsRegular():
			if err := packFile(archive, dir, entry.Name(), name); err != nil {
				return err
			}
		}
	}
	return nil
}

func packFile(archive *tar.Writer, dir *base.Dir, leaf, name string) error {
	file, err := dir.OpenRegular(leaf)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	if runtime.GOOS == "windows" {
		// As Rust's tar writes a Windows file: 0644, or 0444 when read-only.
		mode &^= 0o022
	}
	err = archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: int64(mode),
		Size: info.Size(), ModTime: time.Unix(max(info.ModTime().Unix(), 0), 0), Format: tar.FormatGNU})
	if err == nil {
		_, err = io.CopyN(archive, file, info.Size())
	}
	return err
}

// archivePath is the name of an archive entry below the root; false unless
// its components are plain names on the receiving OS.
func archivePath(name string) (string, bool) {
	if name == "" || strings.HasPrefix(name, "/") || name == "." || strings.HasPrefix(name, "./") ||
		(filepath.Separator == '\\' && strings.ContainsAny(name, `\:`)) {
		return "", false
	}
	var parts []string
	for part := range strings.SplitSeq(name, "/") {
		switch part {
		case "", ".":
		case "..":
			return "", false
		default:
			parts = append(parts, part)
		}
	}
	return filepath.Join(parts...), len(parts) > 0
}

// Unpack writes the regular files and directories of the gzipped tar
// encoded under root: at most 200,000 entries of at most maxBytes together,
// every name plain components below root, every file a new one. Anything
// else fails it.
func Unpack(encoded []byte, root string, maxBytes uint64) error {
	zipped, err := gzip.NewReader(bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	archive := tar.NewReader(zipped)
	remaining := maxBytes
	for count := 1; ; count++ {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name, ok := archivePath(h.Name)
		if count > MaxArchiveEntries || !ok {
			return errors.New("invalid member archive path")
		}
		if h.Size < 0 || uint64(h.Size) > remaining {
			return errors.New("member archive exceeds size limit")
		}
		remaining -= uint64(h.Size)
		target := filepath.Join(root, name)
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o777)
		case tar.TypeReg:
			err = unpackFile(archive, target, fs.FileMode(h.Mode)&0o777)
		default:
			return errors.New("invalid member archive entry")
		}
		if err != nil {
			return err
		}
	}
}

func unpackFile(archive io.Reader, target string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return err
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, archive)
	if err == nil && runtime.GOOS != "windows" {
		err = file.Chmod(mode)
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

// copyFile copies the regular file name under dir to the new file target,
// with its permissions, making target's directories; whether it copied a
// byte.
func copyFile(dir *base.Dir, name, target string) (bool, error) {
	source, err := dir.OpenRegular(name)
	if err != nil {
		return false, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return false, err
	}
	output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return false, err
	}
	copied, err := io.Copy(output, source)
	if err == nil {
		err = output.Chmod(info.Mode().Perm())
	}
	if closed := output.Close(); err == nil {
		err = closed
	}
	return copied > 0, err
}

// walk calls each for the directories and regular files of dir, reached
// without following links; whether any call copied a byte.
func walk(dir *base.Dir, each func(sub *base.Dir, name string) (bool, error)) (bool, error) {
	entries, err := dir.ReadDir()
	if err != nil {
		return false, err
	}
	copied := false
	for _, entry := range entries {
		var sub *base.Dir
		switch {
		case entry.IsDir():
			if sub, err = dir.OpenDir(entry.Name()); err != nil {
				return copied, err
			}
		case !entry.Type().IsRegular():
			continue
		}
		did, err := each(sub, entry.Name())
		if sub != nil {
			sub.Close()
		}
		copied = copied || did
		if err != nil {
			return copied, err
		}
	}
	return copied, nil
}

// copyDirectory copies dir's directories and regular files into target.
func copyDirectory(dir *base.Dir, target string) (bool, error) {
	if err := os.MkdirAll(target, 0o777); err != nil {
		return false, err
	}
	return walk(dir, func(sub *base.Dir, name string) (bool, error) {
		if sub != nil {
			return copyDirectory(sub, filepath.Join(target, name))
		}
		return copyFile(dir, name, filepath.Join(target, name))
	})
}

// Copy copies the directory or regular file source to target, its
// directories and regular files only and without following links below
// source. Anything else at source is left alone.
func Copy(source, target string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		dir, err := base.OpenHostDirectory(source, false)
		if err != nil {
			return err
		}
		defer dir.Close()
		_, err = copyDirectory(dir, target)
		return err
	case info.Mode().IsRegular():
		dir, err := base.OpenHostDirectory(filepath.Dir(source), false)
		if err != nil {
			return err
		}
		defer dir.Close()
		_, err = copyFile(dir, filepath.Base(source), target)
		return err
	}
	return nil
}

// CopySession copies, from the directory source into target, the files and
// directories of session id that match patterns (SessionPathMatches), at any
// depth; whether it copied a byte.
func CopySession(source, target string, patterns []string, id string) (bool, error) {
	dir, err := base.OpenHostDirectory(source, false)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	return copySelected(dir, target, patterns, id)
}

func copySelected(dir *base.Dir, target string, patterns []string, id string) (bool, error) {
	return walk(dir, func(sub *base.Dir, name string) (bool, error) {
		dest := filepath.Join(target, name)
		matches := false
		for _, pattern := range patterns {
			matches = matches || SessionPathMatches(pattern, base.UTF8Lossy([]byte(name)), id, sub != nil)
		}
		switch {
		case sub != nil && matches:
			return copyDirectory(sub, dest)
		case sub != nil:
			return copySelected(sub, dest, patterns, id)
		case matches:
			return copyFile(dir, name, dest)
		}
		return false, nil
	})
}

// SessionPathMatches is whether name matches pattern for session id: a
// pattern ending in / matches only a directory, others only a file; {id} is
// id, and one * any run of characters.
func SessionPathMatches(pattern, name, id string, directory bool) bool {
	if directory != strings.HasSuffix(pattern, "/") {
		return false
	}
	pattern = strings.ReplaceAll(strings.TrimRight(pattern, "/"), "{id}", id)
	prefix, suffix, wild := strings.Cut(pattern, "*")
	if !wild {
		return name == pattern
	}
	rest, ok := strings.CutPrefix(name, prefix)
	return ok && strings.HasSuffix(rest, suffix)
}

// CopyStateFile copies the regular file source to the new file target;
// nothing when source is missing or not a regular file (a link is not
// followed).
func CopyStateFile(source, target string) error {
	dir, err := base.OpenHostDirectory(filepath.Dir(source), false)
	if err != nil {
		return err
	}
	defer dir.Close()
	err = func() error {
		mode, err := dir.Lstat(filepath.Base(source))
		if err != nil || !mode.IsRegular() {
			return err
		}
		file, err := dir.OpenRegular(filepath.Base(source))
		if err != nil {
			return err
		}
		defer file.Close()
		output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err != nil {
			return err
		}
		_, err = io.Copy(output, file)
		if closed := output.Close(); err == nil {
			err = closed
		}
		return err
	}()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
