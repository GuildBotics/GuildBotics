package api

import (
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
	source, target         moveFolder
}

const moveDirectory = ".guildbotics"

var managedParts = []string{"config", "state", "local"}

func (a *API) moveJournal() string { return filepath.Join(a.data, "workspace-move.json") }

// Hold each directory and its marker across waits for locks and registry
// writes. Only the journal fields of storageMove survive a restart.
type moveFolder struct {
	parent, dir *base.Dir
	marker      *os.File
}

func (d *moveFolder) close() {
	if d.marker != nil {
		_ = d.marker.Close()
	}
	if d.dir != nil {
		_ = d.dir.Close()
	}
	if d.parent != nil {
		_ = d.parent.Close()
	}
}

func sameOpenFile(a, b *os.File) bool {
	x, err := a.Stat()
	y, other := b.Stat()
	return err == nil && other == nil && os.SameFile(x, y)
}

func (d *moveFolder) marked(name string) bool {
	file, err := d.dir.OpenRegular(name)
	if err != nil {
		return false
	}
	defer file.Close()
	return sameOpenFile(d.marker, file)
}

func (d *moveFolder) current() bool {
	current, err := base.OpenHostDirectory(d.dir.Path(), false)
	if err != nil {
		return false
	}
	defer current.Close()
	return sameOpenFile(d.dir.File(), current.File())
}

func (m *storageMove) cleanup(discard *moveFolder) {
	for _, d := range []*moveFolder{&m.source, &m.target} {
		if d.marker != nil && d.marked(m.Marker) {
			_ = d.dir.Remove(m.Marker)
		}
	}
	if discard.dir != nil && discard.current() {
		// Windows keeps a directory while it or its deleted marker is open.
		if discard.marker != nil {
			_ = discard.marker.Close()
		}
		_ = discard.dir.Close()
		_ = discard.parent.RemoveDir(moveDirectory)
	}
}

func (m *storageMove) open(start bool) error {
	open := func(d *moveFolder, root string, destination bool) error {
		var err error
		d.parent, err = base.OpenHostDirectory(root, start && destination)
		if err != nil {
			return err
		}
		if start {
			// Only the source may already have a managed directory.
			err = d.parent.Mkdir(moveDirectory, 0700)
			if err != nil && (destination || !errors.Is(err, fs.ErrExist)) {
				return err
			}
		}
		d.dir, err = d.parent.OpenDir(moveDirectory)
		if err != nil {
			return err
		}
		if start {
			d.marker, err = d.dir.OpenFile(m.Marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		} else {
			d.marker, err = d.dir.OpenRegular(m.Marker)
		}
		return err
	}
	if err := open(&m.source, m.From, false); err != nil {
		return err
	}
	return open(&m.target, m.To, true)
}

func (a *API) beginMove(m *storageMove) error {
	if err := m.open(true); err != nil {
		return err
	}
	added, err := workspace.Add(a.data, m.To)
	if err != nil || !added {
		return errors.Join(err, fs.ErrExist)
	}
	data, err := json.Marshal(m)
	if err == nil {
		err = base.AtomicWrite(a.moveJournal(), data)
	}
	if err != nil {
		_, _ = workspace.Unregister(a.data, m.To)
	}
	return err
}

func (a *API) finishMove(m *storageMove, committed bool) error {
	discard := &m.target
	if committed {
		discard = &m.source
	}
	if !m.source.marked(m.Marker) || !m.target.marked(m.Marker) || committed && !m.target.current() {
		return fs.ErrInvalid
	}
	if committed && m.Selected && a.Selected().Workspace == m.From {
		if err := workspace.WriteActive(a.data, m.To); err != nil {
			return err
		}
		a.selection.Store(&Selected{Workspace: m.To})
	}
	for _, part := range managedParts {
		if err := discard.dir.DiscardTree(part); err != nil {
			return err
		}
	}
	if _, err := workspace.Unregister(a.data, discard.parent.Path()); err != nil {
		return err
	}
	if err := os.Remove(a.moveJournal()); err != nil {
		return err
	}
	m.cleanup(discard)
	return nil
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
	defer m.source.close()
	defer m.target.close()
	if err = m.open(false); err != nil {
		return err
	}
	return a.finishMove(&m, root == m.To)
}

// The runtime is optional. A workspace without snapshots can move even
// when the runtime has never been provisioned on this Hub.
func (m *storageMove) snapshots(data, root string, plan *relocation.RuntimeMove) error {
	if _, err := os.Lstat(environment.SnapshotsDir(root)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	home := filepath.Join(data, "msb")
	return plan.Snapshots(home, home, map[string]string{m.From: m.To}, false, fs.ErrExist)
}
