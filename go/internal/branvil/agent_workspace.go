package branvil

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"

	"guildbotics/go/internal/branvil/store"
)

// AgentWorkspace looks up the code host namespace registered for root.
func (a *App) AgentWorkspace(root string) (string, error) {
	return read(a.Store, func(r *store.Reader) (string, error) {
		workspaces, err := store.PrefixAll[Workspace](r, store.Workspaces, nil)
		if err != nil {
			return "", err
		}
		for _, workspace := range workspaces {
			if workspace.ExecutionRoot != nil && *workspace.ExecutionRoot == root {
				return workspace.Name, nil
			}
		}
		return "", nil
	})
}

// OwnerName is the owner's public account name in the roster.
func (a *App) OwnerName() (string, error) {
	owner, err := a.readOwner()
	if err != nil {
		return "", err
	}
	return owner.Name, nil
}

// ExecutionRoot returns the directory assigned to the named workspace.
func (a *App) ExecutionRoot(name string) (string, error) {
	workspace, err := read(a.Store, func(r *store.Reader) (*Workspace, error) { return workspaceByName(r, name) })
	if err != nil || workspace.ExecutionRoot == nil {
		return "", err
	}
	return *workspace.ExecutionRoot, nil
}

// ExecutionRoots are the assigned directories in path order.
func (a *App) ExecutionRoots() ([]string, error) {
	return read(a.Store, func(r *store.Reader) ([]string, error) {
		rows, err := store.PrefixAll[Workspace](r, store.Workspaces, nil)
		roots := []string{}
		for _, row := range rows {
			if row.ExecutionRoot != nil {
				roots = append(roots, *row.ExecutionRoot)
			}
		}
		slices.Sort(roots)
		return roots, err
	})
}

// RegisterExecutionRoot sets up a workspace or attaches its execution
// settings to an existing workspace, with one name per root and vice versa.
func (a *App) RegisterExecutionRoot(root, name string) error {
	explicit := name != ""
	if !explicit {
		name = filepath.Base(root)
		if !validName(name) {
			hash := sha256.Sum256([]byte(root))
			name = "workspace-" + hex.EncodeToString(hash[:8])
		}
	}
	if !validName(name) {
		return errInvalid("'%s' is not a valid workspace name.", name)
	}
	return a.Store.Write(func(w *store.Writer) error {
		return registerExecutionRoot(w, root, name, explicit)
	})
}

func registerExecutionRoot(w *store.Writer, root, name string, explicit bool) error {
	rows, err := store.PrefixAll[Workspace](&w.Reader, store.Workspaces, nil)
	if err != nil {
		return err
	}
	var target *Workspace
	for _, row := range rows {
		if row.ExecutionRoot != nil && *row.ExecutionRoot == root {
			if !explicit || fold(row.Name) == fold(name) {
				return nil
			}
			return errConflict("This directory is already registered as %s.", row.Name)
		}
		if fold(row.Name) == fold(name) {
			target = &row
		}
	}
	if target == nil {
		_, err := InsertWorkspace(w, name, &root)
		return err
	}
	if target.ExecutionRoot != nil {
		return errConflict("Workspace %s already has execution settings.", target.Name)
	}
	target.ExecutionRoot = &root
	return w.Put(store.Workspaces, idKey(target.ID), target)
}

// ForgetExecutionRoot removes the assignment, keeping the workspace and its repositories.
func (a *App) ForgetExecutionRoot(root string) error {
	return a.Store.Write(func(w *store.Writer) error {
		rows, err := store.PrefixAll[Workspace](&w.Reader, store.Workspaces, nil)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.ExecutionRoot != nil && *row.ExecutionRoot == root {
				row.ExecutionRoot = nil
				return w.Put(store.Workspaces, idKey(row.ID), &row)
			}
		}
		return nil
	})
}

// SetupWorkspaces lists workspace names in the code host's normal order.
func (a *App) SetupWorkspaces() ([]string, error) {
	owner, err := a.readOwner()
	if err != nil {
		return nil, err
	}
	c := &caller{member: owner}
	views, err := agentPages(&Agent{app: a}, c, "setup-workspaces", func(page *pageReq) (Page[WorkspaceView], error) { return a.listWorkspaces(c, page) })
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(views))
	for _, view := range views {
		names = append(names, view.Name)
	}
	return names, nil
}

// SetupCreateWorkspace creates a namespace using the embedded host's owner.
func (a *App) SetupCreateWorkspace(name string) error {
	owner, err := a.readOwner()
	if err != nil {
		return err
	}
	_, err = a.createWorkspace(&caller{member: owner}, NewWorkspace{Name: name})
	return err
}

// ShowIdentity updates the public profile from a saved workspace member.
func (a *App) ShowIdentity(account, name string, avatar []byte) error {
	owner, err := a.readOwner()
	if err != nil {
		return err
	}
	c := &caller{member: owner}
	if _, err := a.updateMember(c, account, MemberPatch{DisplayName: name}); err != nil {
		return err
	}
	if avatar != nil {
		_, err = a.setAvatar(c, account, avatar)
	}
	return err
}

// SetupError translates a refused embedded owner operation the same way as
// the agent API.
func SetupError(err error, operation string) error { return agentError(err, operation) }

// ChangeExecutionRoot compares the assignment inside the same transaction as
// the update. A namespace can only be removed while it has no repositories.
func (a *App) ChangeExecutionRoot(name, from, to string, remove bool) error {
	return a.Store.Write(func(w *store.Writer) error {
		ws, err := workspaceByName(&w.Reader, name)
		if err != nil {
			return err
		}
		root := ""
		if ws.ExecutionRoot != nil {
			root = *ws.ExecutionRoot
		}
		if root != from {
			return errConflict("Workspace %s changed.", name)
		}
		if remove {
			repos, err := store.PrefixAll[Repo](&w.Reader, store.Repos, nil)
			if err != nil {
				return err
			}
			for _, repo := range repos {
				if repo.Workspace == ws.ID {
					return errConflict("Workspace %s contains repositories.", name)
				}
			}
			if _, err = w.Del(store.Workspaces, idKey(ws.ID)); err != nil {
				return err
			}
			return reindex(w, workspaceIndex(ws), nil)
		}
		ws.ExecutionRoot = nil
		if err = w.Put(store.Workspaces, idKey(ws.ID), ws); err != nil {
			return err
		}
		return registerExecutionRoot(w, to, name, true)
	})
}

// CreateWithRoot creates the namespace and assignment together.
func (a *App) CreateWithRoot(name, root string) error {
	return a.Store.Write(func(w *store.Writer) error {
		if _, taken, err := pathID(&w.Reader, "workspace", name); err != nil || taken {
			return cmpErr(err, errConflict("Workspace %s already exists.", name))
		}
		_, err := InsertWorkspace(w, name, &root)
		return err
	})
}
