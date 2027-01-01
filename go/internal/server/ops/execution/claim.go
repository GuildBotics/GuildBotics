package execution

import (
	"context"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
)

func authorTickets(ctx context.Context, tickets branvil.PatrolSource, author string, urls []string) ([]*branvil.TicketView, error) {
	var matched []*branvil.TicketView
	seen := map[string]bool{}
	for _, url := range urls {
		t, err := tickets.TicketView(ctx, url)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, base.ErrServiceInvalidResult
		}
		if t.State == "open" && t.Assignee != nil && strings.EqualFold(t.Assignee.Name, author) && !seen[t.URL] {
			seen[t.URL] = true
			matched = append(matched, t)
		}
	}
	return matched, nil
}

func AuthorTicket(ctx context.Context, tickets branvil.PatrolSource, author string, urls []string) (string, error) {
	matched, err := authorTickets(ctx, tickets, author, urls)
	if err != nil || len(matched) != 1 {
		return "", err
	}
	return matched[0].URL, nil
}

func PullAuthorTickets(ctx context.Context, code, tickets branvil.PatrolSource, url, author string) ([]*branvil.TicketView, error) {
	links, err := code.LinkedTickets(ctx, url)
	if err != nil {
		return nil, err
	}
	var urls []string
	for _, link := range links {
		urls = append(urls, link.URL)
	}
	return authorTickets(ctx, tickets, author, urls)
}

func PullWork(ctx context.Context, code, tickets branvil.PatrolSource, url, author string) (string, string, error) {
	matched, err := PullAuthorTickets(ctx, code, tickets, url, author)
	if err != nil {
		return "", "", err
	}
	if len(matched) == 1 {
		return "ticket", matched[0].URL, nil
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
