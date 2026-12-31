package api

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/relocation"
	"guildbotics/go/internal/workspace"
)

// Both registrations stay in place until the copy is either discarded or
// committed. The namespace transaction is the commit point. Never infer
// ownership of a directory from a path in the journal alone.
type storageMove struct {
	Name, From, To, Marker string
	Selected               bool
}

var managedParts = []string{"config", "state", "local"}

func (a *API) moveJournal() string { return filepath.Join(a.data, "workspace-move.json") }

func (m storageMove) marker(root string) string { return filepath.Join(root, ".guildbotics", m.Marker) }

func (m storageMove) mark(root string) error {
	f, err := os.OpenFile(m.marker(root), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

func (a *API) beginMove(name, from, to string) (storageMove, error) {
	m := storageMove{name, from, to, ".move-" + rand.Text(), a.Selected().Workspace == from}
	data, err := json.Marshal(m)
	if err == nil {
		err = m.mark(from)
	}
	if err == nil {
		err = m.mark(to)
	}
	if err == nil {
		err = base.AtomicWrite(a.moveJournal(), data)
	}
	if err != nil {
		_ = os.Remove(m.marker(from))
		_ = os.Remove(m.marker(to))
	}
	return m, err
}

func (a *API) finishMove(m storageMove, committed bool) error {
	keep, discard := m.From, m.To
	if committed {
		keep, discard = m.To, m.From
	}
	for _, root := range []string{keep, discard} {
		if _, err := base.HostDirectory(filepath.Join(root, ".guildbotics"), false); err != nil {
			return err
		}
		if _, found, err := base.ReadHostFileIfPresent(m.marker(root)); err != nil || !found {
			return fs.ErrInvalid
		}
	}
	if committed && m.Selected && a.Selected().Workspace == m.From {
		if err := workspace.WriteActive(a.data, m.To); err != nil {
			return err
		}
		a.selection.Store(&Selected{Workspace: m.To})
	}
	dir, err := os.OpenRoot(filepath.Join(discard, ".guildbotics"))
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, part := range managedParts {
		allowRemoval(dir, part)
		if err = dir.RemoveAll(part); err != nil {
			return err
		}
	}
	if _, err = workspace.Unregister(a.data, discard); err != nil {
		return err
	}
	if err = os.Remove(a.moveJournal()); err != nil {
		return err
	}
	_ = os.Remove(m.marker(keep))
	_ = os.Remove(m.marker(discard))
	// Windows keeps a directory that is still open.
	_ = dir.Close()
	_ = os.Remove(filepath.Join(discard, ".guildbotics"))
	return nil
}

// allowRemoval makes the directories of part writable where it can: a clone
// may hold ones that are not, such as Go's module cache. Whether part can be
// removed is for its removal to say.
func allowRemoval(dir *os.Root, part string) {
	_ = filepath.WalkDir(filepath.Join(dir.Name(), part), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if rel, err := filepath.Rel(dir.Name(), path); err == nil {
				_ = dir.Chmod(rel, 0700)
			}
		}
		return nil
	})
}

// RecoverStorage runs under the selection lock before services start.
func (a *API) RecoverStorage() error {
	raw, found, err := base.ReadHostFileIfPresent(a.moveJournal())
	if err != nil || !found {
		return err
	}
	var m storageMove
	if err = json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if !strings.HasPrefix(m.Marker, ".move-") || filepath.Base(m.Marker) != m.Marker || !filepath.IsAbs(m.From) || !filepath.IsAbs(m.To) || base.PathWithin(m.To, m.From) || base.PathWithin(m.From, m.To) {
		return fs.ErrInvalid
	}
	roots, err := workspace.Registered(a.data)
	if err != nil {
		return err
	}
	app := a.memberApp()
	if app == nil {
		return fs.ErrInvalid
	}
	root, err := app.ExecutionRoot(m.Name)
	if err != nil {
		return err
	}
	if (root != m.From && root != m.To) || !slices.Contains(roots, root) {
		return fs.ErrInvalid
	}
	discard := m.To
	if root == m.To {
		discard = m.From
	}
	if other, err := app.AgentWorkspace(discard); err != nil || other != "" {
		return errors.Join(err, fs.ErrExist)
	}
	if root == m.To {
		var runtime relocation.RuntimeMove
		defer runtime.Close()
		if err = m.snapshots(a.data, m.To, &runtime); err != nil {
			return err
		}
		if err = runtime.Apply(); err != nil {
			return err
		}
	}
	return a.finishMove(m, root == m.To)
}

// The runtime is optional. A workspace without snapshots can move even
// when the runtime has never been provisioned on this Hub.
func (m storageMove) snapshots(data, root string, plan *relocation.RuntimeMove) error {
	if _, err := os.Lstat(environment.SnapshotsDir(root)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	home := filepath.Join(data, "msb")
	return plan.Snapshots(home, home, map[string]string{m.From: m.To}, false, fs.ErrExist)
}
