package branvil

import "guildbotics/go/internal/branvil/store"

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
