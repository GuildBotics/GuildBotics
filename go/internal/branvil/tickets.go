package branvil

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// Tickets of a repository, ticket comments and reactions, and the board of a
// workspace with its cards.

// TicketView is a ticket as the API shows it.
type TicketView struct {
	Repair       bool      `json:"repair"`
	RepairBranch *string   `json:"repair_branch,omitzero"`
	URL          string    `json:"url"`
	Repository   string    `json:"repository"`
	Key          string    `json:"key"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	Mentions     []string  `json:"mentions"`
	State        string    `json:"state"`
	StateReason  *string   `json:"state_reason"`
	Author       string    `json:"author"`
	Assignee     *Assignee `json:"assignee"`
	Labels       []string  `json:"labels"`
	Interactive  bool      `json:"interactive"`
	// InteractiveAncestor is the nearest ancestor a person works on
	// interactively: the ticket is a part of that work too.
	InteractiveAncestor *TicketRef  `json:"interactive_ancestor"`
	UpstreamIssue       *string     `json:"upstream_issue"`
	Lane                string      `json:"lane"`
	Rank                string      `json:"rank"`
	Parent              *TicketRef  `json:"parent"`
	Children            []TicketRef `json:"children"`
	BlockedBy           []TicketRef `json:"blocked_by"`
	// Blocks are the tickets this one must be closed before.
	Blocks    []TicketRef `json:"blocks"`
	CreatedAt string      `json:"created_at"`
	UpdatedAt string      `json:"updated_at"`
	ClosedAt  *string     `json:"closed_at"`
	StartedAt *string     `json:"started_at"`
	Revision  uint64      `json:"revision"`
}

// related are the tickets whose views show this one.
func (v *TicketView) related() []TicketRef {
	var out []TicketRef
	if v.Parent != nil {
		out = append(out, *v.Parent)
	}
	return slices.Concat(out, v.Children, v.BlockedBy, v.Blocks)
}

// TicketRef is a ticket another ticket is related to.
type TicketRef struct {
	closedAt    *string
	URL         string  `json:"url"`
	Repository  string  `json:"repository"`
	Key         string  `json:"key"`
	Title       string  `json:"title"`
	State       string  `json:"state"`
	StateReason *string `json:"state_reason"`
}

func idOf(t *Ticket) ItemID { return ItemID{t.Repo, t.Number} }

func ticketByID(r *store.Reader, id ItemID) (*Ticket, error) {
	var t Ticket
	found, err := r.Get(store.Tickets, itemKey(id.Repo, id.Number), &t)
	if err != nil || !found {
		return nil, cmpErr(err, errInternal("a relation names a missing ticket"))
	}
	return &t, nil
}

// referrers are the tickets that name id as their kind: its children
// (`parent`), or the tickets it blocks (`blocked_by`).
func referrers(r *store.Reader, id ItemID, kind string) ([]ItemID, error) {
	keys, err := r.PrefixKeys(store.IxTicketRefs, ticketRefsPrefix(id, kind))
	if err != nil {
		return nil, err
	}
	out := make([]ItemID, len(keys))
	for i, k := range keys {
		parts, ok := store.DecodeKey(k, "sussu")
		if !ok {
			return nil, errInternal("bad relation index")
		}
		out[i] = ItemID{parts[3].Str, parts[4].Num}
	}
	return out, nil
}

// descendants are the tickets that are a part of id, at any depth.
func descendants(r *store.Reader, id ItemID) ([]ItemID, error) {
	var found []ItemID
	for next := []ItemID{id}; len(next) > 0; {
		children, err := referrers(r, next[len(next)-1], "parent")
		if err != nil {
			return nil, err
		}
		next = append(next[:len(next)-1], children...)
		found = append(found, children...)
	}
	return found, nil
}

// interactiveAncestor is the nearest of t's ancestors a person works on
// interactively.
func interactiveAncestor(r *store.Reader, t *Ticket) (*ItemID, error) {
	for next := t.Parent; next != nil; {
		ancestor, err := ticketByID(r, *next)
		if err != nil {
			return nil, err
		}
		if ancestor.Interactive {
			return next, nil
		}
		next = ancestor.Parent
	}
	return nil, nil
}

func ticketRef(r *store.Reader, baseURL string, id ItemID) (TicketRef, error) {
	t, err := ticketByID(r, id)
	if err != nil {
		return TicketRef{}, err
	}
	repo, err := repoByID(r, t.Repo)
	if err != nil {
		return TicketRef{}, err
	}
	return TicketRef{URL: ticketURL(baseURL, repo, t.Number), Repository: repo.Path, Key: strconv.FormatUint(t.Number, 10),
		Title: t.Title, State: t.State, StateReason: t.StateReason, closedAt: t.ClosedAt}, nil
}

func ticketRefs(r *store.Reader, baseURL string, ids []ItemID) ([]TicketRef, error) {
	out := make([]TicketRef, len(ids))
	for i, id := range ids {
		var err error
		if out[i], err = ticketRef(r, baseURL, id); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// anyOpen is whether one of ids is an open ticket.
func anyOpen(r *store.Reader, ids []ItemID) (bool, error) {
	for _, id := range ids {
		t, err := ticketByID(r, id)
		if err != nil || t.State == "open" {
			return err == nil, err
		}
	}
	return false, nil
}

func hasOpenChildren(r *store.Reader, id ItemID) (bool, error) {
	children, err := referrers(r, id, "parent")
	if err != nil {
		return false, err
	}
	return anyOpen(r, children)
}

// checkChildrenClosed refuses to complete t while one of its children is
// open.
func checkChildrenClosed(r *store.Reader, t *Ticket) error {
	open, err := hasOpenChildren(r, idOf(t))
	if err != nil {
		return err
	}
	if open {
		return newError(http.StatusConflict, "children_open",
			fmt.Sprintf("Ticket %d has open child tickets; close them before completing it.", t.Number))
	}
	return nil
}

// reaches is whether ticket from reaches to over the edges "must be closed
// before the other proceeds": from a child to its parent, from a blocker to
// the tickets it blocks. A relation closing such a path would make tickets
// wait on each other forever.
func reaches(r *store.Reader, from, to ItemID) (bool, error) {
	seen := map[ItemID]bool{}
	for next := []ItemID{from}; len(next) > 0; {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		if id == to {
			return true, nil
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		t, err := ticketByID(r, id)
		if err != nil {
			return false, err
		}
		if t.Parent != nil {
			next = append(next, *t.Parent)
		}
		blocked, err := referrers(r, id, "blocked_by")
		if err != nil {
			return false, err
		}
		next = append(next, blocked...)
	}
	return false, nil
}

// publishTickets tells the GUI that the tickets of views changed, and so did
// the views of the tickets related to them.
func (a *App) publishTickets(actor *MemberKind, views ...*TicketView) {
	seen := map[[2]string]bool{}
	for _, v := range views {
		for _, r := range append([]TicketRef{{Repository: v.Repository, Key: v.Key}}, v.related()...) {
			if id := [2]string{r.Repository, r.Key}; !seen[id] {
				seen[id] = true
				a.Events.PublishAs("ticket", r.Repository, r.Key, actor)
			}
		}
	}
}

func ticketURL(baseURL string, repo *Repo, number uint64) string {
	return itemURL(baseURL, repo.Path, "tickets", number)
}

func ticketView(r *store.Reader, baseURL string, repo *Repo, t *Ticket) (*TicketView, error) {
	id := idOf(t)
	v := &TicketView{
		Repair: t.Repair != nil, URL: ticketURL(baseURL, repo, t.Number), Repository: repo.Path,
		Key: strconv.FormatUint(t.Number, 10), Title: t.Title, Body: t.Body, Mentions: t.Mentions, State: t.State,
		StateReason: t.StateReason, Author: t.Author, Assignee: t.Assignee, Labels: t.Labels,
		Interactive: t.Interactive, UpstreamIssue: t.UpstreamIssue, Lane: t.Lane, Rank: t.Rank,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, ClosedAt: t.ClosedAt, StartedAt: t.StartedAt, Revision: t.Revision,
	}
	if t.Repair != nil {
		v.RepairBranch = t.Repair.Branch
	}
	ref := func(id *ItemID) (*TicketRef, error) {
		if id == nil {
			return nil, nil
		}
		r, err := ticketRef(r, baseURL, *id)
		return &r, err
	}
	ancestor, err := interactiveAncestor(r, t)
	if err == nil {
		v.InteractiveAncestor, err = ref(ancestor)
	}
	if err == nil {
		v.Parent, err = ref(t.Parent)
	}
	for _, rel := range []struct {
		out  *[]TicketRef
		kind string
	}{{&v.Children, "parent"}, {&v.Blocks, "blocked_by"}} {
		var ids []ItemID
		if err == nil {
			ids, err = referrers(r, id, rel.kind)
		}
		if err == nil {
			*rel.out, err = ticketRefs(r, baseURL, ids)
		}
	}
	if err == nil {
		v.BlockedBy, err = ticketRefs(r, baseURL, t.BlockedBy)
	}
	return v, err
}

// parseNumber parses a ticket number as it appears in paths and URLs:
// decimal, from 1, without leading zeros.
func parseNumber(key string) (uint64, bool) {
	if key == "" || key[0] == '0' || strings.Trim(key, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseUint(key, 10, 64)
	return n, err == nil
}

// ticketByKey is the ticket key of repo with the repository it is in now: a
// ticket moved to another repository is found by its old number too, through
// each of its moves. Numbers are never reused, so a move never points back.
func ticketByKey(r *store.Reader, repo *Repo, key string) (*Repo, *Ticket, error) {
	notFound := errNotFound("Ticket %s was not found in %s.", key, repo.Path)
	number, ok := parseNumber(key)
	if !ok {
		return nil, nil, notFound
	}
	id := ItemID{repo.ID, number}
	for {
		at := itemKey(id.Repo, id.Number)
		var t Ticket
		found, err := r.Get(store.Tickets, at, &t)
		if err != nil {
			return nil, nil, err
		}
		if found {
			if t.Repo == repo.ID {
				return repo, &t, nil
			}
			now, err := repoByID(r, t.Repo)
			return now, &t, err
		}
		if found, err = r.Get(store.TicketMoves, at, &id); err != nil || !found {
			return nil, nil, cmpErr(err, notFound)
		}
	}
}

// writableTicket is ticketByKey for a change: refused when the repository
// the ticket is in now is archived (the old address of a moved ticket still
// changes it).
func writableTicket(r *store.Reader, repo *Repo, key string) (*Repo, *Ticket, error) {
	repo, t, err := ticketByKey(r, repo, key)
	if err == nil {
		err = writable(repo)
	}
	return repo, t, err
}

// resolveTicketURL resolves a ticket URL of this Branvil; ours is false when
// the URL is not one.
func resolveTicketURL(r *store.Reader, baseURL, url string) (repo *Repo, t *Ticket, ours bool, err error) {
	rest, found := strings.CutPrefix(url, baseURL)
	if !found || !strings.HasPrefix(rest, "/") {
		return nil, nil, false, nil
	}
	repoPath, key, ok := parseItemURL(baseURL, url, "tickets")
	if !ok {
		return nil, nil, true, errNotFound("%s is not a ticket URL of this server.", url)
	}
	in, err := repoByPath(r, repoPath)
	if err != nil {
		return nil, nil, true, err
	}
	repo, t, err = ticketByKey(r, in, key)
	return repo, t, true, err
}

// hasRelations is whether t has a parent, a child, a blocker or a ticket it
// blocks, open or closed.
func hasRelations(r *store.Reader, t *Ticket) (bool, error) {
	if t.Parent != nil || len(t.BlockedBy) > 0 {
		return true, nil
	}
	children, err1 := referrers(r, idOf(t), "parent")
	blocks, err2 := referrers(r, idOf(t), "blocked_by")
	return len(children)+len(blocks) > 0, errors.Join(err1, err2)
}

// named are the tickets t itself names: its blockers and its parent.
func named(t *Ticket) []ItemID {
	ids := slices.Clone(t.BlockedBy)
	if t.Parent != nil {
		ids = append(ids, *t.Parent)
	}
	return ids
}

// writeTicket writes t over old (nil: a new ticket). An open ticket with
// relations is never new: t and the tickets it newly names become ready.
// The write is refused when one of those is in an archived repository.
func writeTicket(w *store.Writer, old, t *Ticket) error {
	r := &w.Reader
	if t.State == "open" && t.Lane == "new" {
		related, err := hasRelations(r, t)
		if err != nil {
			return err
		}
		if related {
			placed, err := place(r, t, "ready", nil, nil)
			if err != nil {
				return err
			}
			*t = *placed
		}
	}
	var oldIndex []ixEntry
	var known []ItemID
	if old != nil {
		oldIndex, known = ticketIndex(old), named(old)
	}
	if err := putIndexed(w, store.Tickets, itemKey(t.Repo, t.Number), oldIndex, t, ticketIndex(t)); err != nil {
		return err
	}
	for _, id := range named(t) {
		if slices.Contains(known, id) {
			continue
		}
		other, err := ticketByID(r, id)
		if err != nil {
			return err
		}
		if other.State != "open" || other.Lane != "new" {
			continue
		}
		if _, err := writableByID(r, other.Repo); err != nil {
			return err
		}
		next := cloneTicket(other)
		next.Revision++
		next.UpdatedAt = t.UpdatedAt
		if err := writeTicket(w, other, next); err != nil {
			return err
		}
	}
	return nil
}

// NewTicket is a ticket to create.
type NewTicket struct {
	Title        string   `json:"title"`
	Body         string   `json:"body,omitzero"`
	Labels       []string `json:"labels,omitzero"`
	DefineLabels []string `json:"define_labels,omitzero"`
	// Lane is the open lane of its workspace's board the ticket goes to the
	// start of: new (the default), ready or in_progress. New becomes ready
	// with a parent or blockers.
	Lane        *string  `json:"lane"`
	Interactive bool     `json:"interactive,omitzero"`
	Assignee    *string  `json:"assignee"`
	Parent      *string  `json:"parent"`
	BlockedBy   []string `json:"blocked_by,omitzero"`
	// UpstreamIssue is the issue it stands for on the repository's upstream.
	UpstreamIssue *string `json:"upstream_issue"`
}

// Only the owner can define selected labels, in the same transaction as the ticket.
func applyTicketLabels(w *store.Writer, c *caller, repo *Repo, labels, define []string) error {
	if len(define) > 0 {
		if err := c.requireOwner(); err != nil {
			return err
		}
		if err := checkLabels(define); err != nil {
			return err
		}
		for _, name := range define {
			if !slices.Contains(labels, name) {
				return errInvalid("Label '%s' is not selected.", name)
			}
		}
		if next := appendNew(repo.Labels, define...); len(next) != len(repo.Labels) {
			repo.Labels = next
			repo.Revision++
			if err := w.Put(store.Repos, idKey(repo.ID), repo); err != nil {
				return err
			}
		}
	}
	var missing []string
	for _, l := range labels {
		if !slices.Contains(repo.Labels, l) {
			missing = append(missing, l)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	defined := "(none)"
	if len(repo.Labels) > 0 {
		defined = strings.Join(repo.Labels, ", ")
	}
	return newError(http.StatusBadRequest, "label_undefined", fmt.Sprintf("Label %s is not defined by %s; defined labels: %s.",
		strings.Join(missing, ", "), repo.Path, defined))
}

func appendNew[T comparable](list []T, items ...T) []T {
	for _, item := range items {
		if !slices.Contains(list, item) {
			list = append(list, item)
		}
	}
	return list
}

func (a *App) createTicket(c *caller, repoPath string, input NewTicket) (*TicketView, error) {
	actor := &c.member.Kind
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	if err := checkTitle(input.Title); err != nil {
		return nil, err
	}
	if err := checkText("body", input.Body, maxText); err != nil {
		return nil, err
	}
	lane := "new"
	if input.Lane != nil {
		if !slices.Contains([]string{"new", "ready", "in_progress"}, *input.Lane) {
			return nil, errInvalid("unknown variant `%s`, expected one of `new`, `ready`, `in_progress`", *input.Lane)
		}
		lane = *input.Lane
	}
	var upstreamIssue *string
	if input.UpstreamIssue != nil {
		issue, err := a.upstream.github.checkIssue(repo, *input.UpstreamIssue)
		if err != nil {
			return nil, err
		}
		upstreamIssue = &issue
	}
	view, err := write(a.Store, func(w *store.Writer) (*TicketView, error) {
		r := &w.Reader
		repo, err := repoByID(r, repo.ID)
		if err != nil {
			return nil, err
		}
		if err := writable(repo); err != nil {
			return nil, err
		}
		if err := applyTicketLabels(w, c, repo, input.Labels, input.DefineLabels); err != nil {
			return nil, err
		}
		number, err := w.Next("ticket:" + repo.ID)
		if err != nil {
			return nil, err
		}
		at := now()
		var parent *ItemID
		if input.Parent != nil {
			id, err := relatedTicket(r, a.BaseURL, repo, *input.Parent)
			if err != nil {
				return nil, err
			}
			parent = &id
		}
		blockedBy := []ItemID{}
		for _, url := range input.BlockedBy {
			id, err := relatedTicket(r, a.BaseURL, repo, url)
			if err != nil {
				return nil, err
			}
			blockedBy = appendNew(blockedBy, id)
		}
		if lane == "in_progress" {
			if open, err := anyOpen(r, blockedBy); err != nil || open {
				return nil, cmpErr(err, newError(http.StatusConflict, "blocked", "Close blocking tickets before starting this ticket."))
			}
		}
		var assignee *Assignee
		if input.Assignee != nil {
			m, err := memberByName(r, *input.Assignee)
			if err != nil {
				return nil, err
			}
			assignee = &Assignee{Name: m.Name, AssignedAt: at}
		}
		mentioned, err := mentions(r, input.Body)
		if err != nil {
			return nil, err
		}
		rank, err := rankIn(r, repo.Workspace, ItemID{repo.ID, number}, lane, nil, nil)
		if err != nil {
			return nil, err
		}
		t := &Ticket{
			Repo: repo.ID, Workspace: repo.Workspace, Number: number, Title: input.Title, Body: input.Body,
			Mentions: mentioned, State: "open", Author: c.name(), Assignee: assignee,
			Labels: appendNew([]string{}, input.Labels...), Interactive: input.Interactive, UpstreamIssue: upstreamIssue,
			Lane: lane, Rank: rank, Parent: parent, BlockedBy: blockedBy, CreatedAt: at, UpdatedAt: at, Revision: 1,
		}
		// Created to be worked on now, in the conversation.
		if lane == "in_progress" {
			t.StartedAt = &at
		}
		if err := writeTicket(w, nil, t); err != nil {
			return nil, err
		}
		// Check the combined relation graph, as updates do. A parent that
		// also waits on this ticket would otherwise create a cycle.
		id := idOf(t)
		var edges [][2]ItemID
		if parent != nil {
			edges = append(edges, [2]ItemID{*parent, id})
		}
		for _, b := range blockedBy {
			edges = append(edges, [2]ItemID{id, b})
		}
		for _, e := range edges {
			if cycle, err := reaches(r, e[0], e[1]); err != nil || cycle {
				return nil, cmpErr(err, errInvalid("These relations make tickets wait on each other."))
			}
		}
		return ticketView(r, a.BaseURL, repo, t)
	})
	if err != nil {
		return nil, err
	}
	a.publishTickets(actor, view)
	if len(input.DefineLabels) > 0 {
		a.Events.PublishAs("repo", view.Repository, "", actor)
	}
	a.Events.PublishAs("board", workspaceOf(view.Repository), "", actor)
	return view, nil
}

// relatedTicket resolves a relation within the ticket's workspace before
// writing it.
func relatedTicket(r *store.Reader, baseURL string, repo *Repo, url string) (ItemID, error) {
	_, other, ours, err := resolveTicketURL(r, baseURL, url)
	if err != nil && appError(err).Code != "not_found" {
		return ItemID{}, err
	}
	if !ours || err != nil {
		return ItemID{}, errInvalid("%s is not a ticket of this server.", url)
	}
	if other.Workspace != repo.Workspace {
		return ItemID{}, errInvalid("%s is not a ticket of workspace %s.", url, workspaceOf(repo.Path))
	}
	return idOf(other), nil
}

// workspaceOf is the workspace name of a repository path.
func workspaceOf(repoPath string) string {
	ws, _, _ := strings.Cut(repoPath, "/")
	return ws
}

func checkLane(lane string) error {
	if _, ok := laneIndex(lane); !ok {
		return errInvalid("lane must be one of %s.", strings.Join(lanes, ", "))
	}
	return nil
}

// TicketQuery filters a repository's tickets.
type TicketQuery struct {
	Q, State, Lane, Assignee, Label *string
}

func matches(t *Ticket, q *TicketQuery, me string) bool {
	state := "open"
	if q.State != nil {
		state = *q.State
	}
	if state != "all" && t.State != state || q.Lane != nil && t.Lane != *q.Lane {
		return false
	}
	if q.Assignee != nil {
		a := *q.Assignee
		if a == "me" {
			a = me
		}
		if t.Assignee == nil || fold(t.Assignee.Name) != fold(a) {
			return false
		}
	}
	if q.Q != nil {
		title, body := strings.ToLower(t.Title), strings.ToLower(t.Body)
		for _, word := range strings.Fields(*q.Q) {
			word = strings.ToLower(word)
			if !strings.Contains(title, word) && !strings.Contains(body, word) {
				return false
			}
		}
	}
	return true
}

func checkStateFilter(state *string) error {
	if state != nil && !slices.Contains([]string{"open", "closed", "all"}, *state) {
		return errInvalid("state must be open, closed, or all.")
	}
	return nil
}

func (a *App) listTickets(c *caller, repoPath string, q TicketQuery, page *pageReq) (Page[TicketView], error) {
	if err := checkStateFilter(q.State); err != nil {
		return Page[TicketView]{}, err
	}
	if q.Lane != nil {
		if err := checkLane(*q.Lane); err != nil {
			return Page[TicketView]{}, err
		}
	}
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return Page[TicketView]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[TicketView], error) {
		view := func(t *Ticket) (*TicketView, error) {
			if !matches(t, &q, c.name()) {
				return nil, nil
			}
			return ticketView(r, a.BaseURL, repo, t)
		}
		// The label index gives the tickets carrying a label in number order.
		if q.Label != nil {
			return scanPrefixes(page, r, store.IxTicketLabels, [][]byte{store.Key{}.S(repo.ID).S(*q.Label)},
				func(k, _ []byte) (*TicketView, error) {
					parts, ok := store.DecodeKey(k, "ssu")
					if !ok {
						return nil, errInternal("bad label index")
					}
					var t Ticket
					found, err := r.Get(store.Tickets, itemKey(repo.ID, parts[2].Num), &t)
					if err != nil || !found {
						return nil, cmpErr(err, errInternal("label index names a missing ticket"))
					}
					return view(&t)
				})
		}
		return scanPrefixes(page, r, store.Tickets, [][]byte{store.Key{}.S(repo.ID)}, func(_, v []byte) (*TicketView, error) {
			var t Ticket
			if err := store.Decode(v, &t); err != nil {
				return nil, err
			}
			return view(&t)
		})
	})
}

func (a *App) getTicket(c *caller, repoPath, key string) (*TicketView, error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	return read(a.Store, func(r *store.Reader) (*TicketView, error) {
		repo, t, err := ticketByKey(r, repo, key)
		if err != nil {
			return nil, err
		}
		return ticketView(r, a.BaseURL, repo, t)
	})
}

// deleteTicket deletes only an unreferenced ticket. Checking references and
// removing all source records and their indexes share the single writer
// transaction.
func (a *App) deleteTicket(c *caller, repoPath, key string) error {
	actor := &c.member.Kind
	if err := c.requireOwner(); err != nil {
		return err
	}
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return err
	}
	view, err := write(a.Store, func(w *store.Writer) (*TicketView, error) {
		r := &w.Reader
		repo, t, err := writableTicket(r, repo, key)
		if err != nil {
			return nil, err
		}
		id := idOf(t)
		children, err1 := referrers(r, id, "parent")
		blocked, err2 := referrers(r, id, "blocked_by")
		pulls, err3 := r.PrefixKeys(store.IxTicketPulls, itemKey(t.Repo, t.Number))
		if err := errors.Join(err1, err2, err3); err != nil {
			return nil, err
		}
		for _, refusal := range []struct {
			present      bool
			code, reason string
		}{
			{len(children) > 0, "delete_has_children", "it has child tickets"},
			{len(blocked) > 0, "delete_blocks_tickets", "other tickets are blocked by it"},
			{len(pulls) > 0, "delete_linked_pull", "it is linked to a pull request"},
			{t.UpstreamIssue != nil, "delete_upstream_issue", "it is linked to an upstream issue"},
		} {
			if refusal.present {
				return nil, newError(http.StatusConflict, refusal.code,
					fmt.Sprintf("Ticket %s cannot be deleted because %s.", key, refusal.reason))
			}
		}
		// Capture related tickets for event invalidation before deleting.
		view, err := ticketView(r, a.BaseURL, repo, t)
		if err != nil {
			return nil, err
		}
		target := ticketTarget(t)
		comments, err := commentsOf(r, target)
		if err != nil {
			return nil, err
		}
		for i := range comments {
			if err := deleteComment(w, &comments[i], target.commentKey(comments[i].Seq)); err != nil {
				return nil, err
			}
		}
		if _, err := w.Del(store.Tickets, itemKey(t.Repo, t.Number)); err != nil {
			return nil, err
		}
		// Keep the repository's ticket counter: numbers are never reused.
		return view, reindex(w, ticketIndex(t), nil)
	})
	if err != nil {
		return err
	}
	a.publishTickets(actor, view)
	a.Events.PublishAs("board", workspaceOf(view.Repository), "", actor)
	return nil
}

func deleteComment(w *store.Writer, c *Comment, key []byte) error {
	if _, err := w.Del(store.Comments, key); err != nil {
		return err
	}
	return reindex(w, commentIndex(c, key), nil)
}

// TicketPatch changes a ticket.
type TicketPatch struct {
	Title        *string            `json:"title"`
	Body         *string            `json:"body"`
	AddLabels    []string           `json:"add_labels,omitzero"`
	DefineLabels []string           `json:"define_labels,omitzero"`
	RemoveLabels []string           `json:"remove_labels,omitzero"`
	Interactive  *bool              `json:"interactive"`
	State        *string            `json:"state"`
	StateReason  base.Maybe[string] `json:"state_reason,omitzero"`
	// UpstreamIssue is the issue it stands for on the upstream host, or null
	// for none.
	UpstreamIssue base.Maybe[string] `json:"upstream_issue,omitzero"`
	// Parent is the URL of the ticket this one is a part of, or null for none.
	Parent base.Maybe[string] `json:"parent,omitzero"`
	// AddBlockedBy are URLs of tickets that must be closed before this one
	// is started.
	AddBlockedBy    []string `json:"add_blocked_by,omitzero"`
	RemoveBlockedBy []string `json:"remove_blocked_by,omitzero"`
	Revision        *uint64  `json:"revision"`
	// ready is the member command's ready move, which shares the ticket
	// patch transaction.
	ready *readyUpdate
}

type readyUpdate struct {
	assignee      *string
	currentTicket *string
	placement     *Placement
}

// TicketUpdated is a changed ticket and whether its state changed.
type TicketUpdated struct {
	Ticket       *TicketView `json:"ticket"`
	StateChanged bool        `json:"state_changed"`
}

// setState applies a ticket state and its board placement in the caller's
// transaction, and reports whether the state changed.
func setState(r *store.Reader, t *Ticket, state string, reason *string, at string) (bool, error) {
	lane := t.Lane
	switch {
	case state == "closed":
		lane = "done"
	case t.Lane == "done" && t.Assignee != nil:
		lane = "in_progress"
	case t.Lane == "done":
		lane = "new"
	}
	if lane != t.Lane {
		placed, err := place(r, t, lane, nil, nil)
		if err != nil {
			return false, err
		}
		*t = *placed
	}
	changed := t.State != state
	t.State = state
	if state == "closed" {
		completed := "completed"
		if reason == nil {
			reason = &completed
		}
		t.StateReason = reason
		if changed || t.ClosedAt == nil {
			t.ClosedAt = &at
		}
	} else {
		t.StateReason, t.ClosedAt = nil, nil
	}
	return changed, nil
}

func (a *App) updateTicket(c *caller, repoPath, key string, patch TicketPatch) (*TicketUpdated, error) {
	actor := &c.member.Kind
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	if patch.Title != nil {
		if err := checkTitle(*patch.Title); err != nil {
			return nil, err
		}
	}
	if patch.Body != nil {
		if err := checkText("body", *patch.Body, maxText); err != nil {
			return nil, err
		}
	}
	if patch.State != nil && *patch.State != "open" && *patch.State != "closed" {
		return nil, errInvalid("state must be open or closed.")
	}
	if r := patch.StateReason.Value; r != nil && *r != "completed" && *r != "not_planned" {
		return nil, errInvalid("state_reason must be completed, not_planned, or null.")
	}
	// The issue is of the repository the ticket is in now, which the old
	// address of a moved ticket does not name.
	var issue *string
	var issueRepo string
	if patch.UpstreamIssue.Value != nil {
		nowIn, _, err := readTicket(a, repo, key)
		if err != nil {
			return nil, err
		}
		checked, err := a.upstream.github.checkIssue(nowIn, *patch.UpstreamIssue.Value)
		if err != nil {
			return nil, err
		}
		issue, issueRepo = &checked, nowIn.ID
	}
	type outcome struct {
		result      *TicketUpdated
		before      *TicketView
		descendants []TicketRef
		ready       []startable
	}
	out, err := write(a.Store, func(w *store.Writer) (*outcome, error) {
		r := &w.Reader
		repo, err := repoByID(r, repo.ID)
		if err != nil {
			return nil, err
		}
		repo, old, err := writableTicket(r, repo, key)
		if err != nil {
			return nil, err
		}
		if patch.ready != nil && patch.ready.currentTicket != nil {
			_, current, ours, err := resolveTicketURL(r, a.BaseURL, *patch.ready.currentTicket)
			if ours && err == nil && idOf(current) == idOf(old) {
				return nil, errConflictCode("ticket_ready_current", "A run cannot move its own ticket to ready.")
			}
		}
		before, err := ticketView(r, a.BaseURL, repo, old)
		if err != nil {
			return nil, err
		}
		if patch.Revision != nil && *patch.Revision != old.Revision {
			return nil, errConflict("Ticket %s is at revision %d, not %d.", key, old.Revision, *patch.Revision)
		}
		if err := applyTicketLabels(w, c, repo, patch.AddLabels, patch.DefineLabels); err != nil {
			return nil, err
		}
		t := cloneTicket(old)
		if patch.Title != nil {
			t.Title = *patch.Title
		}
		if patch.Body != nil {
			if t.Mentions, err = mentions(r, *patch.Body); err != nil {
				return nil, err
			}
			t.Body = *patch.Body
		}
		if patch.Interactive != nil {
			t.Interactive = *patch.Interactive
		}
		if patch.UpstreamIssue.Set {
			// Checked against the repository it was in before it moved.
			if issue != nil && issueRepo != repo.ID {
				return nil, errConflict("Ticket %s moved to another repository meanwhile.", key)
			}
			t.UpstreamIssue = issue
		}
		// Related tickets are of the same workspace, as its board is.
		related := func(url string) (ItemID, error) { return relatedTicket(r, a.BaseURL, repo, url) }
		if patch.Parent.Set {
			t.Parent = nil
			if patch.Parent.Value != nil {
				id, err := related(*patch.Parent.Value)
				if err != nil {
					return nil, err
				}
				t.Parent = &id
			}
		}
		for _, url := range patch.AddBlockedBy {
			id, err := related(url)
			if err != nil {
				return nil, err
			}
			t.BlockedBy = appendNew(t.BlockedBy, id)
		}
		for _, url := range patch.RemoveBlockedBy {
			id, err := related(url)
			if err != nil {
				return nil, err
			}
			t.BlockedBy = slices.DeleteFunc(t.BlockedBy, func(b ItemID) bool { return b == id })
		}
		// Labels change against the stored set, so concurrent changes of
		// other labels are kept.
		t.Labels = appendNew(t.Labels, patch.AddLabels...)
		t.Labels = slices.DeleteFunc(t.Labels, func(l string) bool { return slices.Contains(patch.RemoveLabels, l) })
		at := now()
		stateChanged := false
		switch {
		case patch.State != nil:
			reason := patch.StateReason.Value
			if reason == nil && *patch.State == old.State {
				reason = old.StateReason
			}
			if stateChanged, err = setState(r, t, *patch.State, reason, at); err != nil {
				return nil, err
			}
		case patch.StateReason.Set && t.State == "closed":
			completed := "completed"
			t.StateReason = patch.StateReason.Value
			if t.StateReason == nil {
				t.StateReason = &completed
			}
		case patch.StateReason.Value != nil:
			return nil, errInvalid("state_reason applies to a closed ticket.")
		}
		completed := func(x *Ticket) bool {
			return x.State == "closed" && x.StateReason != nil && *x.StateReason == "completed"
		}
		if completed(t) && !completed(old) {
			if err := checkChildrenClosed(r, t); err != nil {
				return nil, err
			}
		}
		if ready := patch.ready; ready != nil {
			if old.State == "closed" || t.State == "closed" {
				return nil, errConflictCode("ticket_ready_closed", "A closed ticket cannot move to ready.")
			}
			if ready.assignee != nil {
				m, err := memberByName(r, *ready.assignee)
				if err != nil {
					return nil, err
				}
				if t.Assignee == nil || fold(t.Assignee.Name) != fold(m.Name) {
					t.Assignee = &Assignee{Name: m.Name, AssignedAt: at}
				}
			}
			var placed *Ticket
			switch {
			case ready.placement != nil && old.Lane != "ready":
				return nil, errConflictCode("ticket_placement", "The ticket must be in the same lane as the anchor.")
			case ready.placement != nil:
				placed, err = place(r, t, "ready", ready.placement.Before, ready.placement.After)
			case t.Lane != "ready":
				placed, err = place(r, t, "ready", nil, nil)
			}
			if err != nil {
				return nil, err
			}
			if placed != nil {
				t = placed
			}
		}
		newRaw, err1 := store.Encode(t)
		oldRaw, err2 := store.Encode(old)
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		if !bytes.Equal(newRaw, oldRaw) {
			t.Revision++
			t.UpdatedAt = at
			if err := writeTicket(w, old, t); err != nil {
				return nil, err
			}
			// Checked on the written relations, so that the new ones are
			// checked together.
			id := idOf(t)
			var edges [][2]ItemID
			if t.Parent != nil && !equalPtr(t.Parent, old.Parent) {
				edges = append(edges, [2]ItemID{*t.Parent, id})
			}
			for _, b := range t.BlockedBy {
				if !slices.Contains(old.BlockedBy, b) {
					edges = append(edges, [2]ItemID{id, b})
				}
			}
			for _, e := range edges {
				if cycle, err := reaches(r, e[0], e[1]); err != nil || cycle {
					return nil, cmpErr(err, errInvalid("Ticket %s cannot have that relation: the tickets would wait on each other.", key))
				}
			}
		}
		// Its descendants show the interactive ancestor they inherit, by its
		// title.
		var refs []TicketRef
		if t.Interactive != old.Interactive || !equalPtr(t.Parent, old.Parent) || t.Title != old.Title {
			ids, err := descendants(r, idOf(t))
			if err == nil {
				refs, err = ticketRefs(r, a.BaseURL, ids)
			}
			if err != nil {
				return nil, err
			}
		}
		view, err := ticketView(r, a.BaseURL, repo, t)
		if err != nil {
			return nil, err
		}
		var ready []startable
		if stateChanged && t.State == "closed" {
			if ready, err = startableAfter(r, a.BaseURL, idOf(t)); err != nil {
				return nil, err
			}
		}
		return &outcome{&TicketUpdated{view, stateChanged}, before, refs, ready}, nil
	})
	if err != nil {
		return nil, err
	}
	a.notifyStartable(out.ready)
	after := out.result.Ticket
	a.publishTickets(actor, out.before, after)
	if len(patch.DefineLabels) > 0 {
		a.Events.PublishAs("repo", after.Repository, "", actor)
	}
	// A new relation can move the other ticket on the board too.
	if patch.Parent.Value != nil || len(patch.AddBlockedBy) > 0 ||
		after.Lane == "ready" && (after.Lane != out.before.Lane || after.Rank != out.before.Rank) {
		a.Events.PublishAs("board", workspaceOf(after.Repository), "", actor)
	}
	if after.Repair && out.result.StateChanged {
		a.Events.PublishAs("verification", after.Repository, "", actor)
	}
	for _, d := range out.descendants {
		a.Events.PublishAs("ticket", d.Repository, d.Key, actor)
	}
	return out.result, nil
}

func readTicket(a *App, repo *Repo, key string) (*Repo, *Ticket, error) {
	type found struct {
		repo   *Repo
		ticket *Ticket
	}
	f, err := read(a.Store, func(r *store.Reader) (found, error) {
		repo, t, err := ticketByKey(r, repo, key)
		return found{repo, t}, err
	})
	return f.repo, f.ticket, err
}

// cloneTicket is a copy of t that shares nothing it may change.
func cloneTicket(t *Ticket) *Ticket {
	c := *t
	c.Labels = slices.Clone(t.Labels)
	c.BlockedBy = slices.Clone(t.BlockedBy)
	return &c
}

// TicketMove is where a ticket moves.
type TicketMove struct {
	// Repository is the path of the repository of the same workspace the
	// ticket goes to.
	Repository string  `json:"repository"`
	Revision   *uint64 `json:"revision"`
}

// TicketMoved is a moved ticket.
type TicketMoved struct {
	Ticket *TicketView `json:"ticket"`
	// RemovedLabels are the labels it carried that the repository it went to
	// does not define: it no longer carries them.
	RemovedLabels []string `json:"removed_labels"`
}

// moveTicket moves a ticket to another repository of its workspace, with the
// next number there. Its comments, the tickets related to it and the pull
// requests that link it follow it, and its old number keeps leading to it
// (ticketByKey). It stays where it is on the workspace's board.
func (a *App) moveTicket(c *caller, repoPath, key string, input TicketMove) (*TicketMoved, error) {
	actor := &c.member.Kind
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	to, err := a.visible(c, input.Repository)
	if err != nil {
		return nil, err
	}
	type outcome struct {
		moved       *TicketMoved
		before      *TicketView
		pulls       [][2]string
		descendants []TicketRef
	}
	out, err := write(a.Store, func(w *store.Writer) (*outcome, error) {
		r := &w.Reader
		from, old, err := writableTicket(r, repo, key)
		if err != nil {
			return nil, err
		}
		to, err := repoByID(r, to.ID)
		if err == nil {
			err = writable(to)
		}
		switch {
		case err != nil:
			return nil, err
		case input.Revision != nil && *input.Revision != old.Revision:
			return nil, errConflict("Ticket %s is at revision %d, not %d.", key, old.Revision, *input.Revision)
		case to.ID == from.ID:
			return nil, errInvalid("Ticket %s is already in %s.", key, to.Path)
		case to.Workspace != from.Workspace:
			// Its board and its relations are those of the workspace.
			return nil, errInvalid("%s is not a repository of workspace %s.", to.Path, workspaceOf(from.Path))
		}
		refuse := func(code, reason string) error {
			return newError(http.StatusConflict, code, fmt.Sprintf("Ticket %s cannot be moved because %s.", key, reason))
		}
		oldID := idOf(old)
		pulls, err := pullsLinking(r, oldID)
		switch {
		case err != nil:
			return nil, err
		case old.UpstreamIssue != nil:
			// The issue is one of the repository's upstream host.
			return nil, refuse("move_upstream_issue", "it is linked to an upstream issue")
		case old.Repair != nil:
			// It repairs a branch in its own repository.
			return nil, refuse("move_repair", "it repairs its repository's failing checks")
		}
		// A merge closes only the tickets of the pull request's repository.
		for _, p := range pulls {
			if p.State == "open" && slices.ContainsFunc(p.Tickets, func(l TicketLink) bool {
				return l.Closes && l.Local != nil && *l.Local == oldID
			}) {
				return nil, refuse("move_closing_pull", "an open pull request closes it")
			}
		}
		before, err := ticketView(r, a.BaseURL, from, old)
		if err != nil {
			return nil, err
		}
		number, err := w.Next("ticket:" + to.ID)
		if err != nil {
			return nil, err
		}
		newID := ItemID{to.ID, number}
		t := cloneTicket(old)
		t.Labels, t.Repo, t.Number = []string{}, to.ID, number
		removed := []string{}
		for _, l := range old.Labels {
			if slices.Contains(to.Labels, l) {
				t.Labels = append(t.Labels, l)
			} else {
				removed = append(removed, l)
			}
		}
		t.Revision++
		t.UpdatedAt = now()
		// The tickets that name it as their parent or blocker name it anew.
		// Their own content stays, and so do their revisions and lanes.
		for _, kind := range []string{"parent", "blocked_by"} {
			ids, err := referrers(r, oldID, kind)
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				other, err := ticketByID(r, id)
				if err != nil {
					return nil, err
				}
				renamed := cloneTicket(other)
				if renamed.Parent != nil && *renamed.Parent == oldID {
					renamed.Parent = &newID
				}
				for i, b := range renamed.BlockedBy {
					if b == oldID {
						renamed.BlockedBy[i] = newID
					}
				}
				if err := putIndexed(w, store.Tickets, itemKey(id.Repo, id.Number), ticketIndex(other), renamed, ticketIndex(renamed)); err != nil {
					return nil, err
				}
			}
		}
		if _, err := w.Del(store.Tickets, itemKey(old.Repo, old.Number)); err != nil {
			return nil, err
		}
		if err := writeTicket(w, old, t); err != nil {
			return nil, err
		}
		if err := w.Put(store.TicketMoves, itemKey(old.Repo, old.Number), newID); err != nil {
			return nil, err
		}
		oldTarget, target := ticketTarget(old), ticketTarget(t)
		comments, err := commentsOf(r, oldTarget)
		if err != nil {
			return nil, err
		}
		for i := range comments {
			c := &comments[i]
			if err := deleteComment(w, c, oldTarget.commentKey(c.Seq)); err != nil {
				return nil, err
			}
			key := target.commentKey(c.Seq)
			if err := putIndexed(w, store.Comments, key, nil, c, commentIndex(c, key)); err != nil {
				return nil, err
			}
		}
		var pullPaths [][2]string
		for i := range pulls {
			p := &pulls[i]
			linked := *p
			linked.Tickets = slices.Clone(p.Tickets)
			for j, l := range linked.Tickets {
				if l.Local != nil && *l.Local == oldID {
					l.URL = ticketURL(a.BaseURL, to, number)
					l.Local = &newID
					// A merge closes only the tickets of its pull request's
					// repository, even of one reopened later; a merged one
					// keeps what it closed.
					l.Closes = l.Closes && (p.Merged || p.Repo == to.ID)
					linked.Tickets[j] = l
				}
			}
			if err := putIndexed(w, store.Pulls, itemKey(p.Repo, p.Number), pullIndex(p), &linked, pullIndex(&linked)); err != nil {
				return nil, err
			}
			in, err := repoByID(r, p.Repo)
			if err != nil {
				return nil, err
			}
			pullPaths = append(pullPaths, [2]string{in.Path, strconv.FormatUint(p.Number, 10)})
		}
		// Its descendants show it as their interactive ancestor, by its URL.
		ids, err := descendants(r, newID)
		if err != nil {
			return nil, err
		}
		refs, err := ticketRefs(r, a.BaseURL, ids)
		if err != nil {
			return nil, err
		}
		view, err := ticketView(r, a.BaseURL, to, t)
		if err != nil {
			return nil, err
		}
		return &outcome{&TicketMoved{view, removed}, before, pullPaths, refs}, nil
	})
	if err != nil {
		return nil, err
	}
	a.publishTickets(actor, out.before, out.moved.Ticket)
	for _, d := range out.descendants {
		a.Events.PublishAs("ticket", d.Repository, d.Key, actor)
	}
	for _, p := range out.pulls {
		a.Events.PublishAs("pull", p[0], p[1], actor)
	}
	a.Events.PublishAs("board", workspaceOf(out.moved.Ticket.Repository), "", actor)
	return out.moved, nil
}

// NewAssignee is a ticket's new assignee.
type NewAssignee struct {
	Name string `json:"name"`
}

// setAssignee sets the ticket's one assignee (name not nil) or clears it.
// Setting the current assignee again keeps its assigned_at.
func (a *App) setAssignee(c *caller, repoPath, key string, name *string) (*TicketView, error) {
	actor := &c.member.Kind
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	changed := false
	view, err := write(a.Store, func(w *store.Writer) (*TicketView, error) {
		r := &w.Reader
		var assignee *string
		if name != nil {
			m, err := memberByName(r, *name)
			if err != nil {
				return nil, err
			}
			assignee = &m.Name
		}
		repo, old, err := writableTicket(r, repo, key)
		if err != nil {
			return nil, err
		}
		current := ""
		if old.Assignee != nil {
			current = fold(old.Assignee.Name)
		}
		if assignee == nil && old.Assignee == nil || assignee != nil && old.Assignee != nil && fold(*assignee) == current {
			return ticketView(r, a.BaseURL, repo, old)
		}
		t := cloneTicket(old)
		at := now()
		t.Assignee = nil
		if assignee != nil {
			t.Assignee = &Assignee{Name: *assignee, AssignedAt: at}
		}
		t.Revision++
		t.UpdatedAt = at
		if err := writeTicket(w, old, t); err != nil {
			return nil, err
		}
		changed = true
		return ticketView(r, a.BaseURL, repo, t)
	})
	if err == nil && changed {
		a.Events.PublishAs("ticket", view.Repository, view.Key, actor)
	}
	return view, err
}

// Placement is where a ticket goes on its workspace's board.
type Placement struct {
	Lane   string  `json:"lane"`
	Before *string `json:"before"`
	After  *string `json:"after"`
}

// laneCard is the card key of the ticket named card (`<repository
// path>#<number>`) when it is a card of lane on the board of workspace other
// than exclude.
func laneCard(r *store.Reader, workspace, lane, card string, exclude ItemID) ([]byte, error) {
	notFound := errNotFound("Card %s is not in lane %s of the board.", card, lane)
	at := strings.LastIndexByte(card, '#')
	if at < 0 {
		return nil, notFound
	}
	repoID, found, err := pathID(r, "repo", card[:at])
	number, ok := parseNumber(card[at+1:])
	if err != nil || !found || !ok || (ItemID{repoID, number}) == exclude {
		return nil, cmpErr(err, notFound)
	}
	var t Ticket
	found, err = r.Get(store.Tickets, itemKey(repoID, number), &t)
	if err != nil || !found || t.Workspace != workspace || t.Lane != lane {
		return nil, cmpErr(err, notFound)
	}
	return cardKey(workspace, lane, t.Rank, repoID, number), nil
}

// neighbour is the card key and rank next to from (exclusive; the lane's start
// when nil) in the given direction, skipping exclude. Reads at most two index
// entries, whatever the lane holds.
func neighbour(r *store.Reader, lanePrefix, from []byte, forward bool, exclude ItemID) ([]byte, string, error) {
	laneEnd := store.Excluded(store.PrefixEnd(lanePrefix))
	var entries []store.Raw
	var err error
	if forward {
		start := store.Included(lanePrefix)
		if from != nil {
			start = store.Excluded(from)
		}
		entries, err = r.Range(store.IxCards, start, laneEnd, 2, false)
	} else {
		entries, err = r.Range(store.IxCards, store.Included(lanePrefix), store.Excluded(from), 2, true)
	}
	if err != nil {
		return nil, "", err
	}
	for _, e := range entries {
		parts, ok := store.DecodeKey(e.Key, "sussu")
		if !ok {
			return nil, "", errInternal("bad card key")
		}
		if (ItemID{parts[3].Str, parts[4].Num}) != exclude {
			return e.Key, parts[2].Str, nil
		}
	}
	return nil, "", nil
}

func cardRank(key []byte) (string, error) {
	parts, ok := store.DecodeKey(key, "sussu")
	if !ok {
		return "", errInternal("bad card key")
	}
	return parts[2].Str, nil
}

func lanePrefix(board, lane string) store.Key {
	i, _ := laneIndex(lane)
	return store.Key{}.S(board).U(i)
}

// rankIn is the rank of ticket own's card placed in lane of the board of
// workspace board: before the card before, after the card after, or at the
// lane's start. Only the neighbours of the new position are read, so the cost
// does not grow with the lane (the done lane keeps every finished ticket).
func rankIn(r *store.Reader, board string, own ItemID, lane string, before, after *string) (string, error) {
	prefix := lanePrefix(board, lane)
	card := func(name *string) ([]byte, string, error) {
		key, err := laneCard(r, board, lane, *name, own)
		if err != nil {
			return nil, "", err
		}
		rank, err := cardRank(key)
		return key, rank, err
	}
	switch {
	case before != nil && after == nil:
		key, rank, err := card(before)
		if err != nil {
			return "", err
		}
		_, prev, err := neighbour(r, prefix, key, false, own)
		return rankBetween(prev, rank), err
	case before == nil && after != nil:
		key, rank, err := card(after)
		if err != nil {
			return "", err
		}
		_, next, err := neighbour(r, prefix, key, true, own)
		return rankBetween(rank, next), err
	case before != nil:
		cb, rb, err := card(before)
		if err != nil {
			return "", err
		}
		ca, ra, err := card(after)
		if err != nil {
			return "", err
		}
		next, _, err := neighbour(r, prefix, ca, true, own)
		if err != nil {
			return "", err
		}
		if !bytes.Equal(next, cb) {
			return "", errInvalid("before and after must name adjacent cards.")
		}
		return rankBetween(ra, rb), nil
	}
	_, first, err := neighbour(r, prefix, nil, true, own)
	return rankBetween("", first), err
}

// place moves a ticket to a lane of its workspace's board (see rankIn). The
// first move into in_progress records when its work started.
func place(r *store.Reader, t *Ticket, lane string, before, after *string) (*Ticket, error) {
	rank, err := rankIn(r, t.Workspace, idOf(t), lane, before, after)
	if err != nil {
		return nil, err
	}
	placed := cloneTicket(t)
	placed.Rank, placed.Lane = rank, lane
	if lane == "in_progress" && t.StartedAt == nil {
		at := now()
		placed.StartedAt = &at
	}
	return placed, nil
}

// putOnBoard moves a ticket on its workspace's board, closing it into done
// and reopening it into the requested lane when it leaves done.
func (a *App) putOnBoard(c *caller, repoPath, key string, p Placement) (*TicketView, error) {
	actor := &c.member.Kind
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	if err := checkLane(p.Lane); err != nil {
		return nil, err
	}
	var ready []startable
	view, err := write(a.Store, func(w *store.Writer) (*TicketView, error) {
		r := &w.Reader
		repo, old, err := writableTicket(r, repo, key)
		if err != nil {
			return nil, err
		}
		if p.Lane == "in_progress" && old.Lane != "in_progress" {
			if open, err := anyOpen(r, old.BlockedBy); err != nil || open {
				return nil, cmpErr(err, newError(http.StatusConflict, "blocked",
					fmt.Sprintf("Ticket %s is blocked by open tickets; close them before starting it.", key)))
			}
		}
		if p.Lane == "new" && old.Lane != "new" {
			if related, err := hasRelations(r, old); err != nil || related {
				return nil, cmpErr(err, errConflictCode("ticket_related",
					"Ticket %s has a parent, children or dependencies; remove them before moving it to new.", key))
			}
		}
		t, err := place(r, old, p.Lane, p.Before, p.After)
		if err != nil {
			return nil, err
		}
		at := now()
		switch {
		case p.Lane == "done" && t.State == "open":
			if err := checkChildrenClosed(r, t); err != nil {
				return nil, err
			}
			_, err = setState(r, t, "closed", nil, at)
		case p.Lane != "done" && t.State == "closed":
			_, err = setState(r, t, "open", nil, at)
		}
		if err != nil {
			return nil, err
		}
		t.Revision++
		t.UpdatedAt = at
		if err := writeTicket(w, old, t); err != nil {
			return nil, err
		}
		if old.State == "open" && t.State == "closed" {
			if ready, err = startableAfter(r, a.BaseURL, idOf(t)); err != nil {
				return nil, err
			}
		}
		return ticketView(r, a.BaseURL, repo, t)
	})
	if err != nil {
		return nil, err
	}
	a.notifyStartable(ready)
	a.publishTickets(actor, view)
	a.Events.PublishAs("board", workspaceOf(view.Repository), "", actor)
	return view, nil
}

// ---------------------------------------------------------------- comments

func ticketTarget(t *Ticket) Target { return Target{"ticket", t.Repo, t.Number} }

func commentsOf(r *store.Reader, target Target) ([]Comment, error) {
	return store.PrefixAll[Comment](r, store.Comments, target.prefix())
}

// insertComment inserts a comment for a target (ticket or pull request) in
// a write transaction.
func insertComment(w *store.Writer, target Target, author, body string, meta *jsontext.Value) (*Comment, error) {
	seq, err := w.Next("entry")
	if err != nil {
		return nil, err
	}
	mentioned, err := mentions(&w.Reader, body)
	if err != nil {
		return nil, err
	}
	c := &Comment{ID: newID("cmt"), Seq: seq, Author: author, Body: body, Mentions: mentioned, Meta: meta,
		CreatedAt: now(), Reactions: []Reaction{}}
	key := target.commentKey(seq)
	return c, putIndexed(w, store.Comments, key, nil, c, commentIndex(c, key))
}

const deliveryMeta = `{"registered_delivery":true}`

// NewComment is a comment to add.
type NewComment struct {
	deliveryRevision *uint64
	Body             string          `json:"body"`
	Meta             *jsontext.Value `json:"meta"`
}

// checkComment checks a new comment and gives its meta as it is kept.
func checkComment(input *NewComment) error {
	if err := checkCommentBody(input.Body); err != nil {
		return err
	}
	meta, err := normalMeta(input.Meta)
	input.Meta = meta
	return err
}

func checkCommentBody(body string) error {
	if strings.TrimSpace(body) == "" {
		return errInvalid("body must not be empty.")
	}
	return checkText("body", body, maxText)
}

func (a *App) listComments(c *caller, repoPath, key string, page *pageReq) (Page[CommentView], error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return Page[CommentView]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[CommentView], error) {
		repo, t, err := ticketByKey(r, repo, key)
		if err != nil {
			return Page[CommentView]{}, err
		}
		url := ticketURL(a.BaseURL, repo, t.Number)
		return scanPrefixes(page, r, store.Comments, [][]byte{ticketTarget(t).prefix()}, func(_, v []byte) (*CommentView, error) {
			var c Comment
			if err := store.Decode(v, &c); err != nil {
				return nil, err
			}
			view := commentView(&c, url)
			return &view, nil
		})
	})
}

func (a *App) addComment(c *caller, repoPath, key string, input NewComment) (*CommentView, error) {
	actor := &c.member.Kind
	if err := checkComment(&input); err != nil {
		return nil, err
	}
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	var view CommentView
	var tv *TicketView
	err = a.Store.Write(func(w *store.Writer) error {
		r := &w.Reader
		repo, old, err := writableTicket(r, repo, key)
		if err != nil {
			return err
		}
		if revision := input.deliveryRevision; revision != nil {
			if old.Revision != *revision || old.State != "open" || old.Assignee == nil {
				return errConflict("Ticket %s changed before delivery.", key)
			}
			meta := jsontext.Value(deliveryMeta)
			input.Meta = &meta
		} else if input.Meta != nil && string(*input.Meta) == deliveryMeta {
			return errInvalid("Reserved comment metadata.")
		}
		cm, err := insertComment(w, ticketTarget(old), c.name(), input.Body, input.Meta)
		if err != nil {
			return err
		}
		t := cloneTicket(old)
		t.UpdatedAt = cm.CreatedAt
		if err := writeTicket(w, old, t); err != nil {
			return err
		}
		if tv, err = ticketView(r, a.BaseURL, repo, t); err != nil {
			return err
		}
		view = commentView(cm, tv.URL)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("ticket", tv.Repository, tv.Key, actor)
	return &view, nil
}

// changeComment edits the body (body not nil), or deletes the comment and its
// entry index. The stored shape, metadata, creation time and order of the
// remaining comments stay.
func (a *App) changeComment(c *caller, repoPath, key, id string, body *string) (*CommentView, error) {
	actor := &c.member.Kind
	if body != nil {
		if err := checkCommentBody(*body); err != nil {
			return nil, err
		}
	}
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	var view *CommentView
	var path, number string
	err = a.Store.Write(func(w *store.Writer) error {
		r := &w.Reader
		repo, old, err := writableTicket(r, repo, key)
		if err != nil {
			return err
		}
		notFound := errNotFound("Comment %s was not found on %s.", id, key)
		ck, cm, err := entryComment(r, id, ticketTarget(old).owner(), notFound)
		if err != nil {
			return err
		}
		if err := c.requireSelfOrOwner(cm.Author); err != nil {
			return err
		}
		if body != nil {
			oldIndex := commentIndex(cm, ck)
			if cm.Mentions, err = mentions(r, *body); err != nil {
				return err
			}
			cm.Body = *body
			if err := putIndexed(w, store.Comments, ck, oldIndex, cm, commentIndex(cm, ck)); err != nil {
				return err
			}
			v := commentView(cm, ticketURL(a.BaseURL, repo, old.Number))
			view = &v
		} else if err := deleteComment(w, cm, ck); err != nil {
			return err
		}
		t := cloneTicket(old)
		t.UpdatedAt = now()
		path, number = repo.Path, strconv.FormatUint(old.Number, 10)
		return writeTicket(w, old, t)
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("ticket", path, number, actor)
	return view, nil
}

// entryComment is the comment entry id points to, when it is a comment of
// owner.
func entryComment(r *store.Reader, id, owner string, notFound *AppError) ([]byte, *Comment, error) {
	e, err := entry(r, id, owner)
	if err != nil || e == nil || e.Kind != "comment" {
		return nil, nil, cmpErr(err, notFound)
	}
	ck, err := entryKey(e)
	if err != nil {
		return nil, nil, err
	}
	var cm Comment
	found, err := r.Get(store.Comments, ck, &cm)
	if err != nil || !found {
		return nil, nil, cmpErr(err, notFound)
	}
	return ck, &cm, nil
}

// CommentPatch is a comment's new body.
type CommentPatch struct {
	Body string `json:"body"`
}

// NewReaction is a reaction to give or take back.
type NewReaction struct {
	TargetID string `json:"target_id"`
	Reaction string `json:"reaction"`
}

// ReactionAdded is a reaction given.
type ReactionAdded struct {
	ID       string `json:"id"`
	Reaction string `json:"reaction"`
}

// react gives (on) or takes back the caller's reaction to a comment of the
// ticket.
func (a *App) react(c *caller, repoPath, key string, input NewReaction, on bool) (*ReactionAdded, error) {
	actor := &c.member.Kind
	if err := checkReaction(input.Reaction); err != nil {
		return nil, err
	}
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return nil, err
	}
	var added *ReactionAdded
	var path, number string
	err = a.Store.Write(func(w *store.Writer) error {
		r := &w.Reader
		repo, t, err := writableTicket(r, repo, key)
		if err != nil {
			return err
		}
		notFound := errNotFound("Comment %s was not found on %s.", input.TargetID, key)
		e, err := entry(r, input.TargetID, ticketTarget(t).owner())
		if err != nil || e == nil {
			return cmpErr(err, notFound)
		}
		ck, err := entryKey(e)
		if err != nil {
			return err
		}
		var cm Comment
		if found, err := r.Get(store.Comments, ck, &cm); err != nil || !found {
			return cmpErr(err, notFound)
		}
		if given := setReaction(&cm.Reactions, c.name(), input.Reaction, on); given != nil {
			added = &ReactionAdded{ID: given.ID, Reaction: given.Reaction}
		}
		path, number = repo.Path, strconv.FormatUint(t.Number, 10)
		return w.Put(store.Comments, ck, &cm)
	})
	if err != nil {
		return nil, err
	}
	a.Events.PublishAs("ticket", path, number, actor)
	return added, nil
}

// ---------------------------------------------------------------- ticket ↔ pull requests

// LinkedPull is a pull request that links a ticket.
type LinkedPull struct {
	URL       string `json:"url"`
	Label     string `json:"label"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Merged    bool   `json:"merged"`
	Closes    *bool  `json:"closes,omitzero"`
	UpdatedAt string `json:"updated_at"`
}

// pullsLinking are the pull requests of this Branvil that link ticket id.
func pullsLinking(r *store.Reader, id ItemID) ([]Pull, error) {
	keys, err := r.PrefixKeys(store.IxTicketPulls, itemKey(id.Repo, id.Number))
	if err != nil {
		return nil, err
	}
	var pulls []Pull
	for _, key := range keys {
		parts, ok := store.DecodeKey(key, "susu")
		if !ok {
			return nil, errInternal("bad ticket-pull index")
		}
		var p Pull
		found, err := r.Get(store.Pulls, itemKey(parts[2].Str, parts[3].Num), &p)
		if err != nil {
			return nil, err
		}
		if found {
			pulls = append(pulls, p)
		}
	}
	return pulls, nil
}

// linkedPulls are the pull requests of this Branvil that link a ticket,
// oldest first.
func linkedPulls(r *store.Reader, baseURL string, t *Ticket, withCloses bool) ([]LinkedPull, error) {
	pulls, err := pullsLinking(r, idOf(t))
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(pulls, func(x, y Pull) int { return strings.Compare(x.CreatedAt, y.CreatedAt) })
	out := make([]LinkedPull, len(pulls))
	for i, p := range pulls {
		repo, err := repoByID(r, p.Repo)
		if err != nil {
			return nil, err
		}
		out[i] = LinkedPull{URL: itemURL(baseURL, repo.Path, "pulls", p.Number), Label: fmt.Sprintf("!%d", p.Number),
			Title: p.Title, State: p.State, Merged: p.Merged, UpdatedAt: p.UpdatedAt}
		if withCloses {
			closes := slices.ContainsFunc(p.Tickets, func(l TicketLink) bool {
				return l.Closes && l.Local != nil && *l.Local == idOf(t)
			})
			out[i].Closes = &closes
		}
	}
	return out, nil
}

func (a *App) ticketPulls(c *caller, repoPath, key string, page *pageReq) (Page[LinkedPull], error) {
	repo, err := a.visible(c, repoPath)
	if err != nil {
		return Page[LinkedPull]{}, err
	}
	return read(a.Store, func(r *store.Reader) (Page[LinkedPull], error) {
		_, t, err := ticketByKey(r, repo, key)
		if err != nil {
			return Page[LinkedPull]{}, err
		}
		all, err := linkedPulls(r, a.BaseURL, t, true)
		if err != nil {
			return Page[LinkedPull]{}, err
		}
		items := make([]positioned[LinkedPull], len(all))
		for i, p := range all {
			items[i] = positioned[LinkedPull]{store.Key{}.U(uint64(i)), p}
		}
		return slicePage(page, items), nil
	})
}

// ---------------------------------------------------------------- the board of a workspace

// CardView is a card of a board: its ticket with its comments and pull
// requests.
type CardView struct {
	*TicketView
	AwaitingStart bool          `json:"awaiting_start"`
	Seen          bool          `json:"seen"`
	Comments      []CommentView `json:"comments"`
	// CommentSummary is given for an open New ticket with comments, also when
	// the comments themselves were not asked for.
	CommentSummary *CommentSummary `json:"comment_summary"`
	PullRequests   []LinkedPull    `json:"pull_requests"`
}

// CommentSummary is how many comments a ticket has and when the last one was
// written.
type CommentSummary struct {
	Count  int    `json:"count"`
	LastAt string `json:"last_at"`
}

// CardQuery filters a board's cards.
type CardQuery struct {
	Repair                          *bool
	Lane, Assignee, State, Comments *string
}

// MentionQuery filters the tickets that mention a member.
type MentionQuery struct {
	Mentions, State, Comments *string
}

func withComments(comments *string) (bool, error) {
	if comments == nil || *comments == "all" {
		return true, nil
	}
	if *comments == "none" {
		return false, nil
	}
	return false, errInvalid("comments must be all or none.")
}

// mentioned are the tickets that mention the caller across the workspace,
// independent of lane or assignee.
func (a *App) mentioned(c *caller, workspace string, q MentionQuery, page *pageReq) (Page[CardView], error) {
	if q.Mentions == nil || *q.Mentions != "me" {
		return Page[CardView]{}, errInvalid("mentions must be me.")
	}
	state := "open"
	if q.State != nil {
		state = *q.State
	}
	if err := checkStateFilter(&state); err != nil {
		return Page[CardView]{}, err
	}
	comments, err := withComments(q.Comments)
	if err != nil {
		return Page[CardView]{}, err
	}
	ws, err := a.visibleWorkspace(c, workspace)
	if err != nil {
		return Page[CardView]{}, err
	}
	me := fold(c.name())
	return read(a.Store, func(r *store.Reader) (Page[CardView], error) {
		repos, err := store.PrefixAll[Repo](r, store.Repos, nil)
		if err != nil {
			return Page[CardView]{}, err
		}
		var prefixes [][]byte
		for _, repo := range repos {
			if repo.Workspace == ws.ID && !repo.Archived {
				prefixes = append(prefixes, store.Key{}.S(me).S(repo.ID))
			}
		}
		// Skip the same ticket's other sources, including on the next page.
		ticketID := func(key []byte) (*ItemID, error) {
			parts, ok := store.DecodeKey(key, "ssuu")
			if !ok {
				return nil, errInternal("bad ticket mention index")
			}
			return &ItemID{parts[1].Str, parts[2].Num}, nil
		}
		var previous *ItemID
		if page.after != nil {
			if previous, err = ticketID(page.after); err != nil {
				return Page[CardView]{}, err
			}
		}
		return scanPrefixes(page, r, store.IxTicketMentions, prefixes, func(key, _ []byte) (*CardView, error) {
			id, err := ticketID(key)
			if err != nil || previous != nil && *previous == *id {
				return nil, err
			}
			previous = id
			t, err := ticketByID(r, *id)
			if err != nil || state != "all" && t.State != state {
				return nil, err
			}
			repo, err := repoByID(r, t.Repo)
			if err != nil {
				return nil, err
			}
			return cardView(r, a.BaseURL, repo, t, comments)
		})
	})
}

// waitingWork follows only open dependencies back to the work in progress
// that waits for id, including tickets outside the requested board page.
func waitingWork(r *store.Reader, id ItemID) ([]ItemID, error) {
	var work []ItemID
	seen := map[ItemID]bool{}
	for next := []ItemID{id}; len(next) > 0; {
		blocked, err := referrers(r, next[len(next)-1], "blocked_by")
		if err != nil {
			return nil, err
		}
		next = next[:len(next)-1]
		for _, other := range blocked {
			if seen[other] {
				continue
			}
			seen[other] = true
			t, err := ticketByID(r, other)
			if err != nil {
				return nil, err
			}
			if t.State != "open" {
				continue
			}
			if t.Lane == "in_progress" {
				work = append(work, other)
			}
			next = append(next, other)
		}
	}
	return work, nil
}

func cardView(r *store.Reader, baseURL string, repo *Repo, t *Ticket, comments bool) (*CardView, error) {
	ticket, err := ticketView(r, baseURL, repo, t)
	if err != nil {
		return nil, err
	}
	card := &CardView{TicketView: ticket, Seen: t.Seen, Comments: []CommentView{}}
	if t.State == "open" && (t.Lane == "new" || t.Lane == "ready") &&
		(t.Interactive || ticket.InteractiveAncestor != nil) && len(ticket.Blocks) > 0 &&
		!slices.ContainsFunc(ticket.BlockedBy, func(b TicketRef) bool { return b.State == "open" }) {
		work, err := waitingWork(r, idOf(t))
		if err != nil {
			return nil, err
		}
		card.AwaitingStart = len(work) > 0
	}
	summarized := t.State == "open" && t.Lane == "new"
	if comments || summarized {
		all, err := commentsOf(r, ticketTarget(t))
		if err != nil {
			return nil, err
		}
		if summarized && len(all) > 0 {
			card.CommentSummary = &CommentSummary{len(all), all[len(all)-1].CreatedAt}
		}
		if comments {
			for i := range all {
				card.Comments = append(card.Comments, commentView(&all[i], ticket.URL))
			}
		}
	}
	card.PullRequests, err = linkedPulls(r, baseURL, t, false)
	return card, err
}

func (a *App) cards(c *caller, workspace string, q CardQuery, page *pageReq) (Page[CardView], error) {
	var indexes []uint64
	if q.Lane != nil {
		for _, l := range strings.Split(*q.Lane, ",") {
			i, ok := laneIndex(strings.TrimSpace(l))
			if !ok {
				return Page[CardView]{}, errInvalid("Unknown lane %s.", l)
			}
			indexes = append(indexes, i)
		}
	} else {
		for i := range lanes {
			indexes = append(indexes, uint64(i))
		}
	}
	slices.Sort(indexes)
	indexes = slices.Compact(indexes)
	if err := checkStateFilter(q.State); err != nil {
		return Page[CardView]{}, err
	}
	comments, err := withComments(q.Comments)
	if err != nil {
		return Page[CardView]{}, err
	}
	board, err := a.visibleWorkspace(c, workspace)
	if err != nil {
		return Page[CardView]{}, err
	}
	state := "open"
	if q.State != nil {
		state = *q.State
	}
	filter := TicketQuery{State: &state, Assignee: q.Assignee}
	return read(a.Store, func(r *store.Reader) (Page[CardView], error) {
		// Only the asked lanes are read: done keeps every finished ticket,
		// and candidates ask for ready and in_progress.
		prefixes := make([][]byte, len(indexes))
		for i, l := range indexes {
			prefixes[i] = store.Key{}.S(board.ID).U(l)
		}
		return scanPrefixes(page, r, store.IxCards, prefixes, func(k, _ []byte) (*CardView, error) {
			parts, ok := store.DecodeKey(k, "sussu")
			if !ok {
				return nil, errInternal("bad card key")
			}
			repo, err := repoByID(r, parts[3].Str)
			if err != nil {
				return nil, err
			}
			var t Ticket
			found, err := r.Get(store.Tickets, itemKey(repo.ID, parts[4].Num), &t)
			if err != nil || !found {
				return nil, cmpErr(err, errInternal("card index names a missing ticket"))
			}
			if repo.Archived || !matches(&t, &filter, c.name()) || q.Repair != nil && *q.Repair != (t.Repair != nil) {
				return nil, nil
			}
			return cardView(r, a.BaseURL, repo, &t, comments)
		})
	})
}

// SeenTickets are the tickets of a board the owner has seen, each named
// `<repository path>#<number>`.
type SeenTickets struct {
	Tickets []string `json:"tickets"`
}

// markSeen records that the owner has seen tickets. It is no edit of them:
// their revisions, times and `ticket` events stay. A ticket that left the
// board meanwhile is skipped.
func (a *App) markSeen(c *caller, workspace string, input SeenTickets) error {
	if err := c.requireOwner(); err != nil {
		return err
	}
	board, err := a.visibleWorkspace(c, workspace)
	if err != nil {
		return err
	}
	changed, err := write(a.Store, func(w *store.Writer) (bool, error) {
		r := &w.Reader
		changed := false
		for _, ref := range input.Tickets {
			path, key, _ := strings.Cut(ref, "#")
			repo, err := repoByPath(r, path)
			var t *Ticket
			if err == nil {
				repo, t, err = ticketByKey(r, repo, key)
			}
			if err != nil {
				if appError(err).Status == http.StatusNotFound {
					continue
				}
				return false, err
			}
			if t.Seen || repo.Archived || repo.Workspace != board.ID {
				continue
			}
			t.Seen = true
			if err := w.Put(store.Tickets, itemKey(t.Repo, t.Number), t); err != nil {
				return false, err
			}
			changed = true
		}
		return changed, nil
	})
	if err == nil && changed {
		a.Events.PublishAs("board", board.Name, "", &c.member.Kind)
	}
	return err
}

// ClosedItem is a ticket or pull request closed on a board.
type ClosedItem struct {
	Kind     string `json:"kind"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	Label    string `json:"label"`
	ClosedAt string `json:"closed_at"`
	Merged   bool   `json:"merged"`
}

// ClosedQuery is the time window of closed items.
type ClosedQuery struct {
	Since, Until *string
}

func (a *App) closed(c *caller, workspace string, q ClosedQuery, page *pageReq) (Page[ClosedItem], error) {
	since, until := "", "9999"
	var err error
	if q.Since != nil {
		if since, err = parseTime(*q.Since); err != nil {
			return Page[ClosedItem]{}, err
		}
	}
	if q.Until != nil {
		if until, err = parseTime(*q.Until); err != nil {
			return Page[ClosedItem]{}, err
		}
	}
	board, err := a.visibleWorkspace(c, workspace)
	if err != nil {
		return Page[ClosedItem]{}, err
	}
	window := func(r *store.Reader, table store.Table, scope string, kinds string) ([][]store.KeyPart, error) {
		end := store.Key{}.S(scope).S(until)
		if e := store.PrefixEnd(end); e != nil {
			end = e
		}
		entries, err := r.Range(table, store.Included(store.Key{}.S(scope).S(since)), store.Excluded(end), store.NoLimit, false)
		out := make([][]store.KeyPart, len(entries))
		for i, e := range entries {
			parts, ok := store.DecodeKey(e.Key, kinds)
			if !ok {
				return nil, errInternal("bad closed index")
			}
			out[i] = parts
		}
		return out, err
	}
	return read(a.Store, func(r *store.Reader) (Page[ClosedItem], error) {
		var items []positioned[ClosedItem]
		tickets, err := window(r, store.IxClosedTickets, board.ID, "sssu")
		if err != nil {
			return Page[ClosedItem]{}, err
		}
		for _, parts := range tickets {
			repo, err := repoByID(r, parts[2].Str)
			if err != nil {
				return Page[ClosedItem]{}, err
			}
			var t Ticket
			found, err := r.Get(store.Tickets, itemKey(repo.ID, parts[3].Num), &t)
			if err != nil {
				return Page[ClosedItem]{}, err
			}
			if found {
				items = append(items, positioned[ClosedItem]{store.Key{}.S(parts[1].Str).S("t").S(repo.ID).U(t.Number), ClosedItem{
					Kind: "ticket", URL: ticketURL(a.BaseURL, repo, t.Number), Title: t.Title,
					Label: fmt.Sprintf("#%d", t.Number), ClosedAt: parts[1].Str}})
			}
		}
		// Pull requests of the workspace's repositories.
		repos, err := store.PrefixAll[Repo](r, store.Repos, nil)
		if err != nil {
			return Page[ClosedItem]{}, err
		}
		for i := range repos {
			repo := &repos[i]
			if repo.Workspace != board.ID {
				continue
			}
			pulls, err := window(r, store.IxClosedPulls, repo.ID, "ssu")
			if err != nil {
				return Page[ClosedItem]{}, err
			}
			for _, parts := range pulls {
				var p Pull
				found, err := r.Get(store.Pulls, itemKey(repo.ID, parts[2].Num), &p)
				if err != nil {
					return Page[ClosedItem]{}, err
				}
				if found {
					items = append(items, positioned[ClosedItem]{store.Key{}.S(parts[1].Str).S("p").S(repo.ID).U(p.Number), ClosedItem{
						Kind: "pull_request", URL: itemURL(a.BaseURL, repo.Path, "pulls", p.Number), Title: p.Title,
						Label: fmt.Sprintf("!%d", p.Number), ClosedAt: parts[1].Str, Merged: p.Merged}})
				}
			}
		}
		slices.SortFunc(items, func(x, y positioned[ClosedItem]) int { return bytes.Compare(x.pos, y.pos) })
		return slicePage(page, items), nil
	})
}
