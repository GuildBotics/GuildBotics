package workspace

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
)

// returnedFile is a file a VM wrote, read no further than the size it had
// when opened.
type returnedFile struct {
	io.Reader
	file *os.File
}

func (r *returnedFile) Close() error { return r.file.Close() }

// errText is err without the operation and path a *fs.PathError repeats.
func errText(err error) string {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err.Error()
	}
	return err.Error()
}

// OpenReturned opens path, which a VM could write, for reading: the file
// itself, never a symbolic link's target (nor one above it), without waiting
// for a writer when it is a FIFO, and only when it is a regular file of at
// most max bytes; no more than the size it had when opened is read. Returns
// nil, and no error, when there is no such file.
func OpenReturned(path string, max uint64) (io.ReadCloser, error) {
	dir, err := base.OpenHostDirectory(filepath.Dir(path), false)
	var file *os.File
	if err == nil {
		file, err = dir.OpenFile(filepath.Base(path), os.O_RDONLY|nonblock, 0)
		dir.Close()
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: %s", path, errText(err))
	}
	info, err := file.Stat()
	switch {
	case err != nil:
		file.Close()
		return nil, err
	case !info.Mode().IsRegular():
		file.Close()
		return nil, fmt.Errorf("%s is not a regular file", path)
	case uint64(info.Size()) > max:
		file.Close()
		return nil, fmt.Errorf("%s has %d bytes, more than %d", path, info.Size(), max)
	}
	return &returnedFile{io.LimitReader(file, info.Size()), file}, nil
}

// UnpackReturned unpacks the archive of what a VM returned (tarPath,
// written by the job's image, read as OpenReturned reads it, nothing when
// there is none) into the empty directory into: directories, regular files,
// and hard links between them, each of which stays inside into, and nothing
// else: a symbolic link is reported (an artifact never takes one), so none
// is there for a later entry to go through. The job's modes are not kept (an
// artifact is zipped as a readable file): directories get 0755 and files
// 0644, so that nothing stops their unpacking, reading, or removal. Returns
// the notes for the log and the bytes written to regular files.
func UnpackReturned(tarPath string, max uint64, into string) ([]string, uint64, error) {
	notes := []string{}
	var written uint64
	file, err := OpenReturned(tarPath, max)
	if err != nil || file == nil {
		return notes, written, err
	}
	defer file.Close()
	archive := tar.NewReader(bufio.NewReader(file))
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return notes, written, nil
		}
		if err != nil {
			return notes, written, err
		}
		name := base.UTF8Lossy([]byte(h.Name))
		switch {
		case h.Typeflag == tar.TypeSymlink:
			notes = append(notes, name+" is a symbolic link; skipped")
			continue
		case h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeLink || sparse(h):
			notes = append(notes, name+" is not a file, a directory, or a hard link; skipped")
			continue
		}
		inside, err := unpackIn(archive, h, into)
		switch {
		case err != nil:
			notes = append(notes, fmt.Sprintf("%s: %v; skipped", name, err))
		case !inside:
			notes = append(notes, name+" is outside the work directory; skipped")
		case h.Typeflag == tar.TypeReg:
			written += uint64(h.Size)
		}
	}
}

// sparse is whether h is a GNU sparse file in a PAX form, whose logical size
// the archive does not hold.
func sparse(h *tar.Header) bool {
	for key := range h.PAXRecords {
		if strings.HasPrefix(key, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// nameParts are the plain components of a member's name: a volume, a root
// and . are dropped; false when one is .., which would climb out.
func nameParts(name string) ([]string, bool) {
	name = name[len(filepath.VolumeName(name)):]
	var parts []string
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r < 0x80 && os.IsPathSeparator(uint8(r)) }) {
		switch part {
		case ".":
		case "..":
			return nil, false
		default:
			parts = append(parts, part)
		}
	}
	return parts, true
}

// unpackIn unpacks the directory, regular file or hard link h of archive
// below into; false when its name climbs out. A name of nothing but a root
// or . is into itself, which it leaves alone.
func unpackIn(archive io.Reader, h *tar.Header, into string) (bool, error) {
	parts, ok := nameParts(h.Name)
	if !ok {
		return false, nil
	}
	if len(parts) == 0 {
		return true, nil
	}
	dst := filepath.Join(append([]string{into}, parts...)...)
	if err := os.MkdirAll(filepath.Dir(dst), 0o777); err != nil {
		return true, err
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if err := os.Mkdir(dst, 0o755); err != nil {
			if info, statErr := os.Lstat(dst); statErr != nil || !info.IsDir() {
				return true, err
			}
		}
		return true, os.Chmod(dst, 0o755)
	case tar.TypeLink:
		if h.Linkname == "" {
			return true, errors.New("hard link without a link name")
		}
		src := h.Linkname
		if !filepath.IsAbs(src) {
			src = filepath.Join(into, src)
		}
		if rel, err := filepath.Rel(into, src); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true, errors.New("trying to unpack outside of destination path")
		}
		return true, os.Link(src, dst)
	}
	// A new file rather than one overwritten in place.
	file, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if info, statErr := os.Lstat(dst); errors.Is(err, fs.ErrExist) && statErr == nil && !info.IsDir() {
		if err = os.Remove(dst); err == nil {
			file, err = os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		}
	}
	if err != nil {
		return true, err
	}
	_, err = io.Copy(file, archive)
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Chmod(dst, 0o644)
	}
	return true, err
}

// NoLinksBelow is root joined with rel; it fails when any component of
// rel is a symbolic link or is missing.
func NoLinksBelow(root, rel string) (string, error) {
	p := root
	for _, c := range strings.Split(strings.TrimRight(rel, "/"), "/") {
		p = filepath.Join(p, c)
		info, err := os.Lstat(p)
		if err != nil {
			return "", errors.New(errText(err))
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("%s goes through a symbolic link", rel)
		}
	}
	return p, nil
}

// regularFile is a file to zip: its name in the archive and on the host.
type regularFile struct{ rel, path string }

// filesUnder appends every regular file under path (itself when it is a
// file) to out, relative to root and /-separated. Symbolic links are
// skipped and reported.
func filesUnder(root, path string, out *[]regularFile, skipped *[]string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = ""
	}
	// The name goes into the zip, whose names are marked UTF-8, and into
	// the notes; the path still opens the file.
	rel = strings.ReplaceAll(base.UTF8Lossy([]byte(rel)), `\`, "/")
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		*skipped = append(*skipped, rel)
	case info.IsDir():
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := filesUnder(root, filepath.Join(path, e.Name()), out, skipped); err != nil {
				return err
			}
		}
	case info.Mode().IsRegular():
		*out = append(*out, regularFile{rel, path})
	}
	return nil
}

// Packed is a zipped artifact ready for upload.
type Packed struct {
	Name  string
	Data  []byte
	Files int
}

// Pack zips one artifact's paths. budget is what is left of the attempt's
// artifact allowance; it shrinks by what this artifact takes. Notes for the
// log go to notes. Returns nil when nothing is uploaded.
func Pack(work string, a *ci.ArtifactDef, budget *uint64, notes *[]string) (*Packed, error) {
	var files []regularFile
	var skipped []string
	for _, p := range a.Paths {
		if ci.CheckRelative(p) != nil {
			*notes = append(*notes, fmt.Sprintf("artifact %s: %s is not a relative path; skipped", a.Name, p))
			continue
		}
		full, err := NoLinksBelow(work, p)
		if err != nil {
			*notes = append(*notes, fmt.Sprintf("artifact %s: %s: %v; skipped", a.Name, p, err))
			continue
		}
		if err := filesUnder(work, full, &files, &skipped); err != nil {
			return nil, err
		}
	}
	for _, s := range skipped {
		*notes = append(*notes, fmt.Sprintf("artifact %s: %s is a symbolic link; skipped", a.Name, s))
	}
	if len(files) == 0 {
		*notes = append(*notes, fmt.Sprintf("artifact %s: no files found", a.Name))
		return nil, nil
	}
	var total uint64
	for _, f := range files {
		if info, err := os.Lstat(f.path); err == nil {
			total += uint64(info.Size())
		}
	}
	if total > *budget {
		*notes = append(*notes, fmt.Sprintf(
			"artifact %s: %d bytes exceed the remaining artifact allowance of %d bytes; not uploaded",
			a.Name, total, *budget))
		return nil, nil
	}
	*budget -= total
	var data bytes.Buffer
	z := newZipWriter(&data)
	for _, f := range files {
		// Opened without following a link that replaced the file meanwhile
		// is not expressible portably; the job has ended, so nothing writes
		// the directory any more.
		if err := addFile(z, f); err != nil {
			return nil, err
		}
	}
	if err := z.finish(); err != nil {
		return nil, err
	}
	return &Packed{Name: a.Name, Data: data.Bytes(), Files: len(files)}, nil
}

func addFile(z *zipWriter, f regularFile) error {
	file, err := os.Open(f.path)
	if err != nil {
		return err
	}
	defer file.Close()
	return z.add(f.rel, file)
}
