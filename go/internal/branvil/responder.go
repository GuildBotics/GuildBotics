package branvil

import (
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
)

// Responder is the effective repair assignee of a repository and the current
// automatic candidate.
type Responder struct {
	Member    string `json:"member"`
	Chosen    bool   `json:"chosen"`
	Automatic string `json:"automatic"`
	fromMerge bool
}

// responderFor resolves the assignment from the agents (only the active ones
// when active is given), never from a human fallback: the author of the
// latest merge among them, else the first by name.
func (a *App) responderFor(r *store.Reader, repo *Repo, active []string) (Responder, error) {
	members, err := store.PrefixAll[Member](r, store.Members, nil)
	if err != nil {
		return Responder{}, err
	}
	agent := func(name string) *Member {
		for i := range members {
			if fold(members[i].Name) == fold(name) {
				return &members[i]
			}
		}
		return nil
	}
	members = slices.DeleteFunc(members, func(m Member) bool {
		return m.Kind != MemberAgent || active != nil && !slices.ContainsFunc(active, func(n string) bool { return fold(n) == fold(m.Name) })
	})
	slices.SortStableFunc(members, func(x, y Member) int { return strings.Compare(fold(x.Name), fold(y.Name)) })
	var latest mergePosition
	var by *Member
	a.merges.mu.RLock()
	for i := range members {
		pos := a.merges.latest[[2]string{repo.ID, fold(members[i].Name)}]
		if pos.after(latest) {
			latest, by = pos, &members[i]
		}
	}
	a.merges.mu.RUnlock()
	out := Responder{fromMerge: by != nil}
	if by == nil && len(members) > 0 {
		by = &members[0]
	}
	if by != nil {
		out.Automatic = by.Name
	}
	out.Member = out.Automatic
	if repo.Responder != nil && agent(*repo.Responder) != nil {
		out.Member, out.Chosen = *repo.Responder, true
	}
	return out, nil
}
