package base

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// OpenRead opens name under d to read, refusing a link, and without
// blocking on what turns out not to be a regular file.
func (d *Dir) OpenRead(name string) (*os.File, error) {
	return d.OpenFile(name, os.O_RDONLY|readFlags, 0)
}

// ReadDir lists d's entries by name, in byte order, as they are: a link is
// reported as a link.
func (d *Dir) ReadDir() ([]os.DirEntry, error) {
	entries, err := d.file.ReadDir(-1)
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, err
}

// Rename renames from to to, both names under d, replacing what to names.
func (d *Dir) Rename(from, to string) error { return d.renameTo(from, d, to) }

// DiscardTree removes name if present, making read-only directories in
// discarded copies (such as a clone's Go module cache) writable as needed.
func (d *Dir) DiscardTree(name string) error {
	err := d.removeTree(name, true)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// randomName tells a temporary file from another writer's.
func randomName() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
