// Package workspace holds the per-job directories on the runner's machine:
// checking out the source, collecting artifacts, and the dependency cache.
// What comes back from a VM was written by the job, so nothing here follows
// a symbolic link: links are skipped (artifacts), and the cache is an
// archive the host never unpacks.
package workspace

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

// vmGitConfig is what the VM's Git needs whatever the runner's machine is:
// a clone records what Git found there (no exec bits or links on Windows, a
// case-insensitive or normalizing file system on macOS), while the VM's
// /work has all of them. Inside the VM the files also have another owner,
// other inodes, and other change times than the index records: comparing
// only modification times, sizes, and modes keeps the index clean there
// (git diff-index --quiet HEAD).
const vmGitConfig = "[core]\n\tfilemode = true\n\tsymlinks = true\n\tignorecase = false\n\tprecomposeunicode = false\n\tcheckStat = minimal\n\ttrustCtime = false\n"

// Checkout checks the commit out of its Git bundle (GET …/source) into the
// empty directory work, a clone detached at the bundle's HEAD with its
// history and tags and without the remote that names the bundle, and packs
// it into the archive into for the VM. git is the absolute path of the Git
// program, and env the whole environment of its children, built with
// runner.GitEnv(globalConfig, nil); globalConfig is written empty. Git
// writes no reflog, so nothing of this machine (a path, its user) reaches
// the job. Git never runs in the work directory once the job has had it.
// Returns the archive's size and what the commit tracks.
func Checkout(ctx context.Context, git string, env []string, globalConfig, bundle, work, into string) (uint64, *Tree, error) {
	if err := os.WriteFile(globalConfig, nil, 0o666); err != nil {
		return 0, nil, err
	}
	var index []byte
	for _, args := range [][]string{
		{"-c", "core.logAllRefUpdates=false", "clone", "--quiet", "--", bundle, work},
		{"-C", work, "remote", "remove", "origin"},
		{"-C", work, "ls-files", "-s", "-z"},
	} {
		out, err := runGit(ctx, git, env, filepath.Dir(work), args)
		if err != nil {
			return 0, nil, err
		}
		index = out
	}
	// Later keys win: the settings the clone recorded are overridden.
	config, err := os.OpenFile(filepath.Join(work, ".git", "config"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return 0, nil, err
	}
	_, err = config.WriteString(vmGitConfig)
	if closed := config.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return 0, nil, err
	}
	tree, err := TreeFromIndex(index)
	if err != nil {
		return 0, nil, err
	}
	size, err := packCheckout(work, index, into)
	if err != nil {
		return 0, nil, err
	}
	return size, tree, nil
}

// runGit runs git with args in its own process group, which a cancelled
// ctx kills, and returns what it wrote to its standard output.
func runGit(ctx context.Context, git string, env []string, dir string, args []string) ([]byte, error) {
	cmd := base.Command(ctx, git, args, env, dir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = groupAttr()
	cmd.Cancel = func() error { return killGroup(cmd.Process) }
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("cannot run git: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if cmd.ProcessState == nil || cmd.ProcessState.Success() {
			return nil, fmt.Errorf("cannot run git: %w", err)
		}
		return nil, fmt.Errorf("git: %s", strings.TrimSpace(base.UTF8Lossy(stderr.Bytes())))
	}
	return stdout.Bytes(), nil
}

// ListMembers writes the names of the members of the archive tarPath to
// into, one per line, as the bytes of their headers (tar -t escapes some):
// what unpacking it creates. A name that holds a newline, which a line
// cannot carry, fails it.
func ListMembers(tarPath, into string) error {
	in, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer in.Close()
	file, err := os.Create(into)
	if err != nil {
		return err
	}
	defer file.Close()
	out := bufio.NewWriter(file)
	archive := tar.NewReader(bufio.NewReader(in))
	for {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if strings.IndexByte(h.Name, '\n') >= 0 {
			return errors.New("a name in the checkout holds a newline, which the list of its members cannot carry")
		}
		if _, err := out.WriteString(h.Name + "\n"); err != nil {
			return err
		}
	}
	if err := out.Flush(); err != nil {
		return err
	}
	return file.Close()
}

// Tree is what a commit tracks, as its index records it (whatever the
// machine's file system could make of it, and byte for byte): the paths of
// its symbolic links.
type Tree struct {
	links map[string]struct{}
}

// indexEntries are the (mode, path) pairs of the output of
// git ls-files -s -z.
func indexEntries(index []byte) ([][2]string, error) {
	var entries [][2]string
	for _, record := range bytes.Split(index, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		if !utf8.Valid(record) {
			return nil, errors.New("a tracked path is not valid UTF-8")
		}
		meta, path, ok := strings.Cut(string(record), "\t")
		if !ok {
			return nil, fmt.Errorf("unexpected index entry %q", record)
		}
		mode, _, _ := strings.Cut(meta, " ")
		entries = append(entries, [2]string{mode, path})
	}
	return entries, nil
}

// TreeFromIndex reads the output of git ls-files -s -z.
func TreeFromIndex(index []byte) (*Tree, error) {
	entries, err := indexEntries(index)
	if err != nil {
		return nil, err
	}
	tree := &Tree{links: map[string]struct{}{}}
	for _, entry := range entries {
		if entry[0] == "120000" {
			tree.links[entry[1]] = struct{}{}
		}
	}
	return tree, nil
}

// LinkOn is the first of cached that goes through a symbolic link of the
// commit, the last component included.
func (t *Tree) LinkOn(cached []string) (string, bool) {
	for _, original := range cached {
		p := strings.TrimRight(original, "/")
		for at := range len(p) + 1 {
			if at < len(p) && p[at] != '/' {
				continue
			}
			if _, ok := t.links[p[:at]]; ok {
				return original, true
			}
		}
	}
	return "", false
}

// packCheckout packs the checkout in work into one tar archive: each file
// Git tracks (index, the output of git ls-files -s -z) with the mode and the
// kind the index records, rather than what the machine's file system can
// tell, and .git as it is. Returns the archive's size.
func packCheckout(work string, index []byte, into string) (uint64, error) {
	entries, err := indexEntries(index)
	if err != nil {
		return 0, err
	}
	file, err := os.Create(into)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	buffered := bufio.NewWriter(file)
	archive := tar.NewWriter(buffered)
	for _, entry := range entries {
		if err := packTracked(archive, work, entry[0], entry[1]); err != nil {
			return 0, err
		}
	}
	if err := packDirectory(archive, work, ".git"); err != nil {
		return 0, err
	}
	if err := archive.Close(); err != nil {
		return 0, err
	}
	if err := buffered.Flush(); err != nil {
		return 0, err
	}
	if err := file.Close(); err != nil {
		return 0, err
	}
	info, err := os.Stat(into)
	if err != nil {
		return 0, err
	}
	return uint64(info.Size()), nil
}

// header is a GNU header for name, modified when info was (in whole
// seconds, none before 1970).
func header(name string, info fs.FileInfo) *tar.Header {
	return &tar.Header{Name: name, ModTime: time.Unix(max(info.ModTime().Unix(), 0), 0), Format: tar.FormatGNU}
}

// packTracked adds the tracked path of the index mode to archive.
func packTracked(archive *tar.Writer, work, mode, path string) error {
	full := filepath.Join(work, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if err != nil {
		return err
	}
	h := header(path, info)
	switch mode {
	case "120000":
		// A link the machine could not make is a file holding its target.
		// The target goes as it is (the blob's bytes): no normalizing.
		var target string
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err = os.Readlink(full)
		} else {
			var content []byte
			content, err = os.ReadFile(full)
			target = string(content)
		}
		if err != nil {
			return err
		}
		h.Typeflag, h.Linkname, h.Mode = tar.TypeSymlink, target, 0o777
		return archive.WriteHeader(h)
	case "160000":
		// A submodule's commit: an empty directory, as a clone leaves it.
		h.Typeflag, h.Mode = tar.TypeDir, 0o755
		return archive.WriteHeader(h)
	}
	h.Typeflag, h.Mode, h.Size = tar.TypeReg, 0o644, info.Size()
	if mode == "100755" {
		h.Mode = 0o755
	}
	return writeFile(archive, h, full)
}

// packDirectory adds the directory name under work, and everything in it,
// to archive as the file system has it, without following links.
func packDirectory(archive *tar.Writer, work, name string) error {
	return filepath.WalkDir(filepath.Join(work, name), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(work, path)
		if err != nil {
			return err
		}
		h := header(filepath.ToSlash(rel), info)
		// Write bits for the group and others never matter to the VM's Git.
		h.Mode = int64(info.Mode().Perm() &^ 0o022)
		switch {
		case info.IsDir():
			h.Typeflag = tar.TypeDir
			return archive.WriteHeader(h)
		case info.Mode()&fs.ModeSymlink != 0:
			h.Typeflag = tar.TypeSymlink
			if h.Linkname, err = os.Readlink(path); err != nil {
				return err
			}
			return archive.WriteHeader(h)
		case info.Mode().IsRegular():
			h.Typeflag, h.Size = tar.TypeReg, info.Size()
			return writeFile(archive, h, path)
		}
		return fmt.Errorf("%s has an unknown file type", path)
	})
}

// writeFile adds the regular file at path, of the size h gives, to archive.
func writeFile(archive *tar.Writer, h *tar.Header, path string) error {
	if err := archive.WriteHeader(h); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.CopyN(archive, file, h.Size)
	return err
}
