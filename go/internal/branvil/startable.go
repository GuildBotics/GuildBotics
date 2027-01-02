package branvil

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// startable is an open interactive ticket whose last open dependencies were
// just closed: patrol does not continue it, so a person has to.
type startable struct {
	ticket TicketRef
	// closed are the dependencies closed just now.
	closed []TicketRef
	// waiting is the work in progress that waits for the ticket.
	waiting []TicketRef
}

// startableAfter are the tickets that closing closed made startable, read in
// the transaction that closed them, so each is found by one closing only.
func startableAfter(r *store.Reader, baseURL string, closed ...ItemID) ([]startable, error) {
	var blocked []ItemID
	for _, id := range closed {
		ids, err := referrers(r, id, "blocked_by")
		if err != nil {
			return nil, err
		}
		blocked = appendNew(blocked, ids...)
	}
	var out []startable
	for _, id := range blocked {
		t, err := ticketByID(r, id)
		if err != nil {
			return nil, err
		}
		waits, err := anyOpen(r, t.BlockedBy)
		if err != nil {
			return nil, err
		}
		if t.State != "open" || waits {
			continue
		}
		if !t.Interactive {
			ancestor, err := interactiveAncestor(r, t)
			if err != nil {
				return nil, err
			}
			if ancestor == nil {
				continue
			}
		}
		var s startable
		if s.ticket, err = ticketRef(r, baseURL, id); err != nil {
			return nil, err
		}
		justClosed := slices.DeleteFunc(slices.Clone(t.BlockedBy), func(b ItemID) bool { return !slices.Contains(closed, b) })
		if s.closed, err = ticketRefs(r, baseURL, justClosed); err != nil {
			return nil, err
		}
		work, err := waitingWork(r, id)
		if err != nil {
			return nil, err
		}
		if s.waiting, err = ticketRefs(r, baseURL, work); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// notifyStartable tells the owner of the tickets in one notice, without
// making whoever closed the dependencies wait for the webhook. It is not sent
// again after a failure.
func (a *App) notifyStartable(tickets []startable) {
	if len(tickets) == 0 || !a.operations.TryRLock() {
		return
	}
	go func() {
		defer a.operations.RUnlock()
		lang, err := a.Layout.OwnerLanguage()
		if err == nil {
			err = a.Notify(context.Background(), startableNotice(lang, tickets))
		}
		if err != nil {
			slog.Warn("startable ticket notification failed", "error", err)
		}
	}()
}

// startableNotice is about the ticket, or about none when it lists several.
func startableNotice(language string, tickets []startable) OwnerNotice {
	name := func(t TicketRef) string { return t.Repository + "#" + t.Key + " " + t.Title }
	first, several := tickets[0].ticket, len(tickets) > 1
	// Dependencies are of the same workspace.
	n := OwnerNotice{Kind: NoticeStartable, Workspace: workspaceOf(first.Repository), URL: first.URL,
		Title: base.T(language, "integrations.branvil.api.startable_one", "ticket", name(first))}
	if several {
		n.URL, n.Title = "", base.T(language, "integrations.branvil.api.startable_many", "count", strconv.Itoa(len(tickets)))
	}
	lines := []string{base.T(language, "integrations.branvil.api.startable_next")}
	for _, s := range tickets {
		if several {
			lines = append(lines, "", name(s.ticket), s.ticket.URL)
		}
		for _, group := range []struct {
			heading string
			tickets []TicketRef
		}{
			{base.T(language, "integrations.branvil.api.startable_closed"), s.closed},
			{base.T(language, "integrations.branvil.api.startable_waiting"), s.waiting},
		} {
			if len(group.tickets) == 0 {
				continue
			}
			lines = append(lines, group.heading)
			for _, t := range group.tickets {
				lines = append(lines, "- "+name(t))
			}
		}
	}
	n.Body = strings.Join(lines, "\n")
	return n
}
