// Package backup streams a Hub archive into immutable local generations.
package backup

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

var errInvalidStream = errors.New("invalid backup stream")

func digest(r io.Reader) (string, error) {
	h := sha256.New()
	_, err := io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), err
}

func Send(w io.Writer, dir string) error {
	t := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if d.IsDir() {
			return t.WriteHeader(h)
		}
		if !info.Mode().IsRegular() {
			return errInvalidStream
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		hash, err := digest(f)
		if err != nil {
			return err
		}
		h.PAXRecords = map[string]string{"GB.sha256": hash}
		if _, err = f.Seek(0, 0); err != nil {
			return err
		}
		if err = t.WriteHeader(h); err != nil {
			return err
		}
		_, err = io.Copy(t, f)
		return err
	})
	if err != nil {
		return err
	}
	if err = t.WriteHeader(&tar.Header{Name: ".complete", Mode: 0600}); err != nil {
		return err
	}
	return t.Close()
}

func receiveFile(r io.Reader, h *tar.Header, path, prev string) error {
	want := h.PAXRecords["GB.sha256"]
	if len(want) != 64 {
		return errInvalidStream
	}
	if prev != "" {
		if _, err := base.HostDirectory(filepath.Dir(prev), true); err != nil {
			return err
		}
		if info, err := os.Lstat(prev); err == nil && !info.Mode().IsRegular() {
			return errInvalidStream
		}
		if f, err := os.Open(prev); err == nil {
			hash, err := digest(f)
			f.Close()
			if err == nil && hash == want {
				if err = os.Link(prev, path); err != nil {
					return err
				}
				got, err := digest(r)
				if err != nil || got != want {
					return errInvalidStream
				}
				return nil
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, h.FileInfo().Mode().Perm())
	if err != nil {
		return err
	}
	got, err := digest(io.TeeReader(r, f))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if got != want {
		return errInvalidStream
	}
	return nil
}

const layout = "20060102T150405.000000000Z"

func Receive(r io.Reader, root, kind string, keep int) error {
	if (kind != "full" && kind != "light") || keep < 1 {
		return errInvalidStream
	}
	dir := filepath.Join(root, "guildbotics-"+kind)
	if _, err := base.HostDirectory(dir, true); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var generations []string
	var latest time.Time
	for _, e := range entries {
		if stamp, err := time.Parse(layout, e.Name()); err == nil && e.IsDir() {
			latest = stamp
			generations = append(generations, filepath.Join(dir, e.Name()))
		}
	}
	stage, err := os.MkdirTemp(dir, ".receiving-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if err != nil {
			return errInvalidStream
		}
		if h.Name == ".complete" && h.Typeflag == tar.TypeReg && h.Size == 0 {
			break
		}
		if !fs.ValidPath(h.Name) || strings.Contains(h.Name, "\\") || h.Name == "." {
			return errInvalidStream
		}
		rel, err := filepath.Localize(h.Name)
		if err != nil {
			return errInvalidStream
		}
		path := filepath.Join(stage, rel)
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.Mkdir(path, 0700)
		case tar.TypeReg:
			prev := ""
			if len(generations) > 0 {
				prev = filepath.Join(generations[len(generations)-1], rel)
			}
			err = receiveFile(t, h, path, prev)
		default:
			return errInvalidStream
		}
		if err != nil {
			return err
		}
	}
	// Require both end blocks and a clean HTTP end before committing.
	var end [1024]byte
	if _, err := io.ReadFull(r, end[:]); err != nil || end != [1024]byte{} {
		return errInvalidStream
	}
	if n, err := io.Copy(io.Discard, r); n != 0 || err != nil {
		return errInvalidStream
	}
	for _, name := range []string{"manifest.json", "code-host/manifest.json"} {
		if info, err := os.Stat(filepath.Join(stage, name)); err != nil || !info.Mode().IsRegular() {
			return errInvalidStream
		}
	}
	// ReadDir sorts the fixed-width UTC names. Keep their order even when
	// the wall clock repeats a tick or moves backwards.
	stamp := time.Now().UTC()
	if !stamp.After(latest) {
		stamp = latest.Add(time.Nanosecond)
		if stamp.Year() > 9999 {
			return &os.PathError{Op: "rename", Path: dir, Err: fs.ErrExist}
		}
	}
	final := filepath.Join(dir, stamp.Format(layout))
	// On Windows renaming a directory can replace an existing regular file.
	if _, err := os.Lstat(final); err == nil {
		return &os.LinkError{Op: "rename", Old: stage, New: final, Err: fs.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = os.Rename(stage, final); err != nil {
		return err
	}
	for len(generations) >= keep {
		if err = os.RemoveAll(generations[0]); err != nil {
			return err
		}
		generations = generations[1:]
	}
	return nil
}
