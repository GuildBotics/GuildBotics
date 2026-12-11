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
func responderFor(r *store.Reader, repo *Repo, active []string) (Responder, error) {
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
	pulls, err := store.PrefixAll[Pull](r, store.Pulls, store.Key{}.S(repo.ID))
	if err != nil {
		return Responder{}, err
	}
	var latest *Pull
	var by *Member
	for i := range pulls {
		p := &pulls[i]
		if m := agent(p.Author); p.Merged && p.MergedAt != nil && m != nil &&
			(latest == nil || *p.MergedAt > *latest.MergedAt || *p.MergedAt == *latest.MergedAt && p.Number > latest.Number) {
			latest, by = p, m
		}
	}
	out := Responder{fromMerge: latest != nil}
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
