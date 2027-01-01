package api

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/relocation"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/workspace"
)

func (a *API) registrationProtection(path string) string {
	if path == "" {
		return ""
	}
	if path == a.identityRoot || sameDirectory(path, a.identityRoot) {
		return "identity"
	}
	// An earlier version could register the selected directory in a second case
	// on Windows, which can be forgotten.
	if current := a.Selected().Workspace; path == current || !base.SamePath(path, current) && sameDirectory(path, current) {
		return "active"
	}
	return ""
}

func (a *API) refuseProtected(w http.ResponseWriter, r *http.Request, path string) bool {
	reason := a.registrationProtection(path)
	if reason == "" {
		return false
	}
	key := "safe_paths.active_workspace"
	if reason == "identity" {
		key = "safe_paths.identity"
	}
	refuse(w, r, &commands.Refusal{Status: 400, Code: "unsafe_host_path", Key: key})
	return true
}

func (a *API) registrationDetails(w http.ResponseWriter, r *http.Request) {
	roots, err := workspace.Registered(a.data)
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	rows := map[string]any{}
	for _, path := range roots {
		name := ""
		if app := a.memberApp(); app != nil {
			name, err = app.AgentWorkspace(path)
			if err != nil {
				a.setupError(w, r, err)
				return
			}
		}
		dir, e := base.OpenHostDirectory(path, false)
		if e == nil {
			dir.Close()
		}
		rows[path] = map[string]any{"name": name, "available": e == nil, "protected": a.registrationProtection(path)}
	}
	reply(w, 200, rows)
}

func (a *API) storage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		Name   string `json:"name"`
		From   string `json:"from,omitzero"`
		To     string `json:"to,omitzero"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !branvil.ValidAgentRepository(req.Name + "/repo") {
		fail(w, r, 400, "validation_error", nil)
		return
	}
	if !a.storageAccess.TryLock() {
		fail(w, r, 503, "config_busy", nil)
		return
	}
	defer a.storageAccess.Unlock()
	if !a.backupLock.TryLock() {
		fail(w, r, 503, "config_busy", nil)
		return
	}
	defer a.backupLock.Unlock()
	if !a.switching.TryLock() {
		refuse(w, r, a.activeSwitchRefusal(true))
		return
	}
	defer a.switching.Unlock()
	if _, found, err := base.ReadHostFileIfPresent(a.moveJournal()); err != nil || found {
		if refused := a.activeSwitchRefusal(false); refused != nil {
			refuse(w, r, refused)
			return
		}
	}
	if err := a.RecoverStorage(); err != nil {
		a.setupError(w, r, err)
		return
	}
	app := a.memberApp()
	if app == nil {
		fail(w, r, 503, "config_not_found", nil)
		return
	}
	root, err := app.ExecutionRoot(req.Name)
	if err != nil && req.Action != "create" {
		a.branvilSetupError(w, r, err, "repos_list_workspaces")
		return
	}
	if req.Action == "delete" || req.Action == "move" {
		if refused := a.activeSwitchRefusal(false); refused != nil {
			refuse(w, r, refused)
			return
		}
		if root != req.From {
			fail(w, r, 409, "command_workspace_changing", nil)
			return
		}
	}
	switch req.Action {
	case "create", "init":
		if req.Action == "create" || root == "" {
			parent, err := base.OpenHostDirectory(filepath.Join(filepath.Dir(a.data), "workspaces"), true)
			if err != nil {
				a.setupError(w, r, err)
				return
			}
			defer parent.Close()
			root, err = os.MkdirTemp(parent.Path(), "workspace-")
			if err == nil {
				err = workspace.Register(a.data, root)
				if err != nil {
					_ = os.Remove(root)
				}
			}
			if err == nil {
				if req.Action == "create" {
					err = app.CreateWithRoot(req.Name, root)
				} else {
					err = app.ChangeExecutionRoot(req.Name, "", root, false)
				}
				if err != nil {
					_, _ = workspace.Unregister(a.data, root)
					_ = os.Remove(root)
				}
			}
			if err != nil {
				a.branvilSetupError(w, r, err, "repos_create_workspace")
				return
			}
		}
	case "delete":
		if a.refuseProtected(w, r, root) {
			return
		}
		if _, err = workspace.Registered(a.data); err == nil {
			err = app.ChangeExecutionRoot(req.Name, root, "", true)
		}
		if err != nil {
			a.branvilSetupError(w, r, err, "repos_list_workspaces")
			return
		}
		if root != "" {
			_, err = workspace.Unregister(a.data, root)
		}
		a.setupReply(w, r, map[string]string{"name": req.Name}, err)
		return
	case "move":
		if root == "" || !filepath.IsAbs(req.To) {
			fail(w, r, 400, "validation_error", nil)
			return
		}
		next, e := environment.NewWorkspaceLocation(req.To, a.intelligenceHome())
		if e == nil {
			next, e = workspace.Spelled(a.data, next)
		}
		if e == nil {
			e = a.moveStorage(app, req.Name, root, next)
		}
		if e != nil {
			refuse(w, r, &commands.Refusal{Status: 409, Code: "unsafe_host_path", Reason: environment.Spoken(e, language(r))})
			return
		}
		root = next
	default:
		fail(w, r, 400, "validation_error", nil)
		return
	}
	reply(w, 200, a.status(root, language(r)))
}

func (a *API) moveStorage(app *branvil.App, name, from, to string) error {
	roots, err := workspace.Registered(a.data)
	if err != nil {
		return err
	}
	// A .guildbotics may itself be a link to another disk.
	source, identity := filepath.Join(from, ".guildbotics"), filepath.Join(a.identityRoot, ".guildbotics")
	if base.PathWithin(a.data, source) || base.PathWithin(identity, source) {
		return fs.ErrInvalid
	}
	if !slices.Contains(roots, from) || sameDirectory(from, a.identityRoot) || base.PathWithin(to, from) || base.PathWithin(from, to) || base.PathWithin(to, a.data) || base.PathWithin(to, a.identityRoot) || base.PathWithin(to, identity) {
		return fs.ErrInvalid
	}
	for _, root := range roots {
		kept := filepath.Join(root, ".guildbotics")
		if root != from && base.PathWithin(kept, source) {
			return fs.ErrInvalid
		}
		if base.PathWithin(to, root) || base.PathWithin(to, kept) || base.PathWithin(kept, to) {
			return fs.ErrExist
		}
	}
	if _, err = base.HostDirectory(from, false); err != nil {
		return err
	}
	// A workspace that was never set up has no .guildbotics to move yet. It is
	// not kept open, for Windows would not remove it after the move.
	srcDir, err := base.OpenHostDirectory(source, true)
	if err != nil {
		return err
	}
	_ = srcDir.Close()
	dir, err := base.OpenHostDirectory(to, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	dest := filepath.Join(to, ".guildbotics")
	if _, err = os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		return fs.ErrExist
	}
	if err = os.Mkdir(dest, 0700); err != nil {
		return err
	}
	added, err := workspace.Add(a.data, to)
	if err != nil || !added {
		_ = os.Remove(dest)
		return errors.Join(err, fs.ErrExist)
	}
	m, err := a.beginMove(name, from, to)
	if err != nil {
		_, _ = workspace.Unregister(a.data, to)
		_ = os.Remove(dest)
		return err
	}
	committed := false
	defer func() {
		if !committed {
			if err := a.finishMove(m, false); err != nil {
				a.log.Error("cannot discard incomplete copy", "error", err)
			}
		}
	}()
	if m.Selected {
		a.FinishSystemSession()
		defer a.StartSystemSession()
	}
	var plan relocation.RuntimeMove
	defer plan.Close()

	err = base.NewSharedWrites(a.identityRoot, from).Transaction(func(_ *base.Writer) error {
		for _, part := range managedParts {
			if err := copyStorage(source, dest, part); err != nil {
				return err
			}
		}
		// The index validates each destination directory before rewriting it.
		if err := m.snapshots(a.data, to, &plan); err != nil {
			return err
		}
		if err := app.ChangeExecutionRoot(name, from, to, false); err != nil {
			return err
		}
		committed = true
		if err := plan.Apply(); err != nil {
			return err
		}
		return a.finishMove(m, true)
	})
	return err
}

func copyStorage(src, dest, part string) error {
	start := filepath.Join(src, part)
	return filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if path == start && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		// The move holds it, and Windows refuses to read a locked file.
		if rel == base.SharedWriteLock {
			return nil
		}
		target := filepath.Join(dest, rel)
		if d.IsDir() {
			return os.Mkdir(target, 0700)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(filepath.ToSlash(rel), "local/clones/") {
				return fs.ErrInvalid
			}
			return os.Symlink(link, target)
		}
		if !d.Type().IsRegular() {
			return fs.ErrInvalid
		}
		parent, err := base.OpenHostDirectory(filepath.Dir(path), false)
		if err != nil {
			return err
		}
		defer parent.Close()
		in, err := parent.OpenRegular(d.Name())
		if err != nil {
			return err
		}
		defer in.Close()
		st, err := in.Stat()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, st.Mode().Perm())
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		return errors.Join(err, out.Sync(), out.Close())
	})
}
