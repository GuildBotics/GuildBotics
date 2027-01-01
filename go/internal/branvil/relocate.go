package branvil

import (
	"io"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// placeFile holds the place that the secrets of the data directory are named
// by. The names are hashes, so they cannot tell a wrong old path from a code
// host without secrets. Backups leave it out: it is this machine's.
const placeFile = "place"

// PlaceError refuses an old path that the data directory was not at.
type PlaceError struct{ Place string }

func (e *PlaceError) Error() string { return "the data directory was at " + e.Place }

func (s Secrets) recordPlace(dir Layout) error {
	return base.AtomicWrite(dir.path(placeFile), []byte(s.place))
}

// Relocate validates the old path and the resulting assignments before moving
// the vault names. The old path is already canonical and may not exist on this
// machine. A retry can find the target recorded already.
func Relocate(dir, from, target string, roots map[string]string, rename func(map[string]string, string) error, conflict error) error {
	old, next := Secrets{place: from}, NewSecrets(nil, target)
	recorded, found, err := base.ReadIfPresent(Layout(dir).path(placeFile))
	if err != nil {
		return err
	}
	if place := string(recorded); found && place != old.place && place != next.place {
		return &PlaceError{place}
	}
	if err := relocate(dir, target, old, next, roots, rename, conflict); err != nil {
		return err
	}
	return next.recordPlace(Layout(dir))
}

func relocate(dir, target string, old, next Secrets, roots map[string]string, rename func(map[string]string, string) error, conflict error) error {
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
