package branvil

import (
	"slices"
	"testing"

	"guildbotics/go/internal/branvil/store"
)

const testBoard = "ws_1"

// placements is a store with one repository, acme/t, on board testBoard.
type placements struct {
	t     *testing.T
	store *store.Store
}

func newPlacements(t *testing.T) *placements {
	s := openStore(t)
	repo := &Repo{ID: "repo_1", Path: "acme/t", Workspace: testBoard, DefaultBranch: "main", RequiredApprovals: 1,
		ReviewRounds: 3, Revision: 1, CreatedAt: now()}
	if err := s.Write(func(w *store.Writer) error {
		return putIndexed(w, store.Repos, idKey(repo.ID), nil, repo, repoIndex(repo))
	}); err != nil {
		t.Fatal(err)
	}
	return &placements{t, s}
}

func placedTicket(n uint64) *Ticket {
	return &Ticket{Repo: "repo_1", Workspace: testBoard, Number: n, Title: "t", State: "open", Author: "a",
		Lane: "new", Rank: rankBetween("", ""), CreatedAt: now(), UpdatedAt: now(), Revision: 1}
}

// put places ticket n (created when missing) and writes it; "" is no card.
func (p *placements) put(n uint64, lane, before, after string) {
	p.t.Helper()
	opt := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	err := p.store.Write(func(w *store.Writer) error {
		var old Ticket
		found, err := w.Get(store.Tickets, itemKey("repo_1", n), &old)
		if err != nil {
			return err
		}
		base, prior := placedTicket(n), (*Ticket)(nil)
		if found {
			base, prior = &old, &old
		}
		t, err := place(&w.Reader, base, lane, opt(before), opt(after))
		if err != nil {
			return err
		}
		return writeTicket(w, prior, t)
	})
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *placements) lane(lane string) []uint64 {
	p.t.Helper()
	keys, err := read(p.store, func(r *store.Reader) ([][]byte, error) {
		return r.PrefixKeys(store.IxCards, lanePrefix(testBoard, lane))
	})
	if err != nil {
		p.t.Fatal(err)
	}
	out := make([]uint64, len(keys))
	for i, k := range keys {
		parts, _ := store.DecodeKey(k, "sussu")
		out[i] = parts[4].Num
	}
	return out
}

func (p *placements) want(lane string, numbers ...uint64) {
	p.t.Helper()
	if got := p.lane(lane); !slices.Equal(got, numbers) {
		p.t.Errorf("lane %s is %v, not %v", lane, got, numbers)
	}
}

func TestFirstRankPrecedesExistingCardsWithoutReorderingThem(t *testing.T) {
	t.Parallel()
	p := newPlacements(t)
	for n := range uint64(3) {
		p.put(n+1, "ready", "", "")
	}
	err := p.store.Write(func(w *store.Writer) (err error) {
		ticket := placedTicket(4)
		ticket.Lane = "ready"
		if ticket.Rank, err = rankFirst(&w.Reader, testBoard, "ready"); err != nil {
			return err
		}
		return writeTicket(w, nil, ticket)
	})
	if err != nil {
		t.Fatal(err)
	}
	p.want("ready", 4, 1, 2, 3)
}

func TestPlacementReadsNeighboursOnlyAndKeepsTheOrder(t *testing.T) {
	t.Parallel()
	p := newPlacements(t)
	for n := range uint64(5) {
		p.put(n+1, "ready", "", "")
	}
	p.want("ready", 1, 2, 3, 4, 5)
	// Without neighbours a card goes last, also when it is already last.
	p.put(5, "ready", "", "")
	p.want("ready", 1, 2, 3, 4, 5)
	p.put(1, "ready", "", "")
	p.want("ready", 2, 3, 4, 5, 1)
	// Before / after a card, skipping the moved card itself.
	p.put(1, "ready", "acme/t#2", "")
	p.want("ready", 1, 2, 3, 4, 5)
	p.put(1, "ready", "", "acme/t#2")
	p.want("ready", 2, 1, 3, 4, 5)
	p.put(3, "ready", "acme/t#1", "")
	p.want("ready", 2, 3, 1, 4, 5)
	p.put(5, "ready", "acme/t#4", "acme/t#1")
	p.want("ready", 2, 3, 1, 5, 4)
	// Between a card and its neighbour once the moved card is skipped.
	p.put(1, "ready", "acme/t#5", "acme/t#3")
	p.want("ready", 2, 3, 1, 5, 4)
	// Into another lane, next to a card there.
	p.put(6, "done", "", "")
	p.put(4, "done", "acme/t#6", "")
	p.want("done", 4, 6)
	p.want("ready", 2, 3, 1, 5)
}
