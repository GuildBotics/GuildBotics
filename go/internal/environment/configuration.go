package environment

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
)

// The workspace's configuration as one run's command reads it: a copy the
// host takes once, as it prepares the run. The host decides the command from
// the copy, and the microVM is given the copy at the configuration's own
// path, so a save made while the run starts or goes on reaches neither the
// command nor what it reads of the configuration. The isolated environment's
// own declaration and the host's services read the workspace's.

// Configuration is a run's copy of <workspace>/.guildbotics/config, which
// Close removes.
type Configuration struct {
	dir, root, source string
}

// CopyConfiguration copies the configuration of workspace, as the host
// spells it, into the device's data, where no grant reaches. It copies under
// the workspace's shared write lock, so no save is half made in it, and
// reaches the configuration without following a link. Directories and files
// are copied with their modes, and links as links: one naming a place in the
// configuration by its absolute path is made relative, so that it names the
// copy's, and one the OS cannot make fails the copy. A workspace without a
// configuration gives an empty copy. It waits for the lock as long as a save
// holds it, and answers a held lock with base.SharedWriteBusyError.
func CopyConfiguration(host Host, workspace string) (*Configuration, error) {
	source, err := base.NormalizePath(filepath.Join(workspace, ".guildbotics", "config"), "")
	if err != nil {
		return nil, err
	}
	place := filepath.Join(host.Data, "run", "configurations")
	if err := os.MkdirAll(place, 0o777); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(place, ".tmp")
	if err != nil {
		return nil, err
	}
	c := &Configuration{dir: dir, source: source}
	if c.root, err = base.NormalizePath(filepath.Join(dir, "config"), ""); err == nil {
		err = base.NewSharedWrites(host.IdentityRoot, workspace).Transaction(func(*base.Writer) error {
			return c.copySource()
		})
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// Close removes the copy.
func (c *Configuration) Close() error { return os.RemoveAll(c.dir) }

// Path is the copy, read in place of the configuration, as the host spells it.
func (c *Configuration) Path() string { return c.root }

// Source is the configuration it was copied from, as the host spells it.
func (c *Configuration) Source() string { return c.source }

// Original is where path, a file of the copy, is in the configuration.
func (c *Configuration) Original(path string) (string, bool) {
	inner, ok := below(path, c.root)
	if !ok {
		return "", false
	}
	return filepath.Join(append([]string{c.source}, inner...)...), true
}

// Spoken is text, said of the copy, as said of the configuration: a file of
// the copy is named as the configuration's, which is what a person edits.
func (c *Configuration) Spoken(text string) string {
	return strings.ReplaceAll(text, c.root, c.source)
}

func (c *Configuration) copySource() error {
	_, err := base.HostDirectory(c.source, false)
	if problem, ok := errors.AsType[*base.PathProblem](err); ok && problem.Kind == base.PathMissing {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Mkdir(c.root, 0o777); err != nil {
		return err
	}
	return c.copyDirectory(c.source, c.root)
}

// copyDirectory copies each entry of from into to; what cannot be read is
// named. What is neither a directory, a file nor a link is left out.
func (c *Configuration) copyDirectory(from, to string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())
		switch kind := entry.Type(); {
		case kind.IsDir():
			if err := os.Mkdir(to, 0o777); err != nil {
				return err
			}
			if err := c.copyDirectory(from, to); err != nil {
				return err
			}
		case kind.IsRegular():
			if err := copyFile(from, to); err != nil {
				return err
			}
		case kind&os.ModeSymlink != 0:
			if err := c.copyLink(from, to); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyFile copies the regular file from to to, with its permissions.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(info.Mode().Perm())
	}
	if closed := out.Close(); err == nil {
		err = closed
	}
	return err
}

func (c *Configuration) copyLink(from, to string) error {
	target, err := os.Readlink(from)
	if err != nil {
		return err
	}
	if filepath.IsAbs(target) {
		if spelled, err := base.NormalizePath(lexical(target), ""); err == nil {
			if inside, ok := below(spelled, c.source); ok {
				parent, _ := below(filepath.Dir(from), c.source)
				parts := make([]string, len(parent), len(parent)+len(inside))
				for i := range parts {
					parts[i] = ".."
				}
				if target = filepath.Join(append(parts, inside...)...); target == "" {
					target = "."
				}
			}
		}
	}
	// A link the copy cannot hold fails the copy rather than leave the
	// command it names out of it.
	info, err := os.Stat(from)
	return symlink(target, to, err == nil && info.IsDir())
}

// lexical is path with its "." and ".." taken by their spelling, as a link's
// target names a place.
func lexical(path string) string {
	root, names := pathParts(path)
	var plain []string
	for _, name := range names {
		if name == ".." {
			plain = plain[:max(len(plain)-1, 0)]
		} else {
			plain = append(plain, name)
		}
	}
	return spell(root, plain)
}
