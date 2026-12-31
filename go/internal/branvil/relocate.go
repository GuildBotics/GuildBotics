package branvil

import (
	"io"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// Relocate validates the resulting assignments before moving the vault names.
// The old path is already canonical and may not exist on this machine.
func Relocate(dir, from, target string, roots map[string]string, rename func(map[string]string, string) error, conflict error) error {
	old, next := Secrets{place: from}, NewSecrets(nil, target)
	names := map[string]string{old.Webhook(): next.Webhook()}
	db, ok, err := openOffline(dir, io.Discard, store.OpenExisting)
	if err != nil {
		return err
	}
	if !ok {
		return rename(names, old.Webhook())
	}
	defer db.Close()
	return db.Write(func(w *store.Writer) error {
		members, err := store.PrefixAll[Member](&w.Reader, store.Members, nil)
		if err != nil {
			return err
		}
		for _, m := range members {
			for _, a := range m.Accounts {
				names[old.Account(m.Name, a.Provider)] = next.Account(m.Name, a.Provider)
			}
		}
		rows, err := store.PrefixAll[Workspace](&w.Reader, store.Workspaces, nil)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, row := range rows {
			if row.ExecutionRoot == nil {
				continue
			}
			root := *row.ExecutionRoot
			to := base.MovedPath(roots, root)
			if dir != target && to == "" {
				return conflict
			}
			if to != "" {
				root = to
				row.ExecutionRoot = &root
				if err := w.Put(store.Workspaces, idKey(row.ID), &row); err != nil {
					return err
				}
			}
			if seen[root] {
				return conflict
			}
			seen[root] = true
		}
		return rename(names, old.Webhook())
	})
}
