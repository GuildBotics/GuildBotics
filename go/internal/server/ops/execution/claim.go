package execution

import (
	"context"
	"errors"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
)

var ErrAmbiguous = errors.New("multiple assigned tickets")

func AuthorTicket(ctx context.Context, tickets branvil.PatrolSource, author string, urls []string) (string, error) {
	var matched string
	ambiguous := false
	for _, url := range urls {
		t, err := tickets.TicketView(ctx, url)
		if err != nil {
			return "", err
		}
		if t == nil {
			return "", base.ErrServiceInvalidResult
		}
		if t.State == "open" && t.Assignee != nil && strings.EqualFold(t.Assignee.Name, author) {
			if matched != "" && matched != t.URL {
				ambiguous = true
			}
			matched = t.URL
		}
	}
	if ambiguous {
		return "", ErrAmbiguous
	}
	return matched, nil
}

func PullWork(ctx context.Context, code, tickets branvil.PatrolSource, url, author string) (string, string, error) {
	links, err := code.LinkedTickets(ctx, url)
	if err != nil {
		return "", "", err
	}
	var urls []string
	for _, link := range links {
		urls = append(urls, link.URL)
	}
	ticket, err := AuthorTicket(ctx, tickets, author, urls)
	if err != nil {
		return "", "", err
	}
	if ticket != "" {
		return "ticket", ticket, nil
	}
	return "pull_request", url, nil
}

// Claim extends an admitted run, or reserves work for one interactive command.
func (b *Boundary) Claim(id string, key WorkKey) (fresh, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if holder, busy := b.work[key]; busy {
		return false, holder == id
	}
	if b.work == nil {
		b.work = make(map[WorkKey]string)
	}
	b.work[key] = id
	return true, true
}

func (b *Boundary) Release(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.release(id)
}

func (b *Boundary) release(id string) {
	delete(b.handoffs, id)
	for key, owner := range b.work {
		if owner == id {
			delete(b.work, key)
		}
	}
}

func (b *Boundary) Drop(id string, key WorkKey) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.work[key] == id {
		delete(b.work, key)
	}
}

func (b *Boundary) Handoff(id string, work [2]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.handoffs == nil {
		b.handoffs = map[string][][2]string{}
	}
	b.handoffs[id] = append(b.handoffs[id], work)
}

func (b *Boundary) Destinations(id string) [][2]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.handoffs[id]
}

func (b *Boundary) Owns(id string, key WorkKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.work[key] == id
}
