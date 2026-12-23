package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
)

type timelineItem struct{ repo, key string }
type timelineSession struct {
	value                        map[string]any
	tickets, pulls, subjectPulls map[timelineItem]bool
}

type timeline struct {
	host branvil.Timeline
	activityWindow
	activity
	now      time.Time
	people   map[string]string
	attempts map[string][]branvil.AttemptSummary
	pulls    map[timelineItem]*branvil.TimelinePull
}

func (a *API) ticketTimeline(w http.ResponseWriter, r *http.Request) {
	window, root, ok := a.activityWindow(w, r)
	if !ok {
		return
	}
	now := a.now()
	read, err := a.workspaceActivity(root, language(r), window, now)
	if err != nil {
		a.diagnosticResult(w, r, nil, err)
		return
	}
	app := a.memberApp()
	if app == nil {
		refuse(w, r, &commands.Refusal{Status: 503, Code: "branvil_stopped", Key: "integrations.branvil.api.stopped"})
		return
	}
	host, err := app.Timeline()
	if err != nil {
		a.diagnosticResult(w, r, nil, err)
		return
	}
	t := timeline{host: host, activityWindow: window, activity: read, now: now, people: map[string]string{},
		attempts: map[string][]branvil.AttemptSummary{}, pulls: map[timelineItem]*branvil.TimelinePull{}}
	for _, raw := range t.members {
		member := jsonObject(raw)
		delete(member, "roles")
		id := jsonTextField(member, "person_id")
		account := id
		if member["person_type"] == "human" {
			account = host.OwnerName()
		}
		t.people[account] = id
	}
	var workspace string
	var focus *timelineItem
	if q := r.URL.Query(); q.Has("ticket") {
		name, valid := t.item(q.Get("ticket"), "tickets")
		if !valid || len(q["ticket"]) != 1 {
			fail(w, r, 422, "validation_error", nil)
			return
		}
		focus = &name
	} else {
		workspace, err = app.AgentWorkspace(root)
		if err != nil {
			a.diagnosticResult(w, r, nil, err)
			return
		}
	}
	tickets, summary, err := t.read(workspace, focus)
	a.diagnosticResult(w, r, map[string]any{"start": observability.IsoTimestamp(window.start), "end": observability.IsoTimestamp(window.end),
		"members": t.members, "summary": summary, "tickets": tickets}, err)
}

func (t *timeline) item(url, kind string) (timelineItem, bool) {
	repo, key, ok := t.host.Item(url, kind)
	return timelineItem{repo, key}, ok
}

func (t *timeline) person(account string) string {
	return firstDiagnosticText(t.people[account], account)
}

func (t *timeline) pull(name timelineItem) (*branvil.TimelinePull, error) {
	if cached := t.pulls[name]; cached != nil {
		return cached, nil
	}
	pull, err := t.host.Pull(name.repo, name.key)
	if err == nil {
		t.pulls[name] = pull
	}
	return pull, err
}

func (t *timeline) pullAttempts(pull *branvil.TimelinePull) ([]branvil.AttemptSummary, error) {
	if cached, present := t.attempts[pull.URL]; present {
		return cached, nil
	}
	jobs, err := t.host.Attempts(pull)
	if err == nil {
		t.attempts[pull.URL] = jobs
	}
	return jobs, err
}

func recordTime(row map[string]any, key string) time.Time {
	return recordStamp(jsonTextField(row, key))
}
func optionalTime(stamp *string) time.Time {
	if stamp == nil {
		return time.Time{}
	}
	return recordStamp(*stamp)
}

func (t *timeline) read(workspace string, focus *timelineItem) ([]any, any, error) {
	order := []timelineItem{}
	includeWithoutWork := map[timelineItem]bool{}
	add := func(name timelineItem, unconditional bool) {
		if _, exists := includeWithoutWork[name]; !exists {
			order = append(order, name)
		}
		includeWithoutWork[name] = unconditional || includeWithoutWork[name]
	}
	if focus != nil {
		add(*focus, true)
	}
	work := []timelineSession{}
	for _, raw := range t.sessions {
		row := jsonObject(raw)
		id := jsonTextField(row, "trace_id")
		start, end := recordTime(row, "started_at"), recordTime(row, "ended_at")
		if start.IsZero() || start.After(t.end) || end.Before(t.start) && !(row["mode"] == "workflow" && t.running[id]) {
			continue
		}
		tickets, pulls := map[timelineItem]bool{}, map[timelineItem]bool{}
		addLink := func(link string, toTickets, toPulls map[timelineItem]bool) {
			if ticket, ok := t.item(link, "tickets"); ok {
				toTickets[ticket] = true
			} else if pull, ok := t.item(link, "pulls"); ok {
				toPulls[pull] = true
			}
		}
		for _, link := range diagnosticArray(row["links"]) {
			addLink(jsonTextField(jsonObject(link), "url"), tickets, pulls)
		}
		subjectPulls := pulls
		if subject, known := t.subjects[id]; known {
			tickets, subjectPulls = map[timelineItem]bool{}, map[timelineItem]bool{}
			addLink(subject, tickets, subjectPulls)
		}
		if focus != nil {
			work = append(work, timelineSession{row, tickets, pulls, subjectPulls})
			// The focused ticket supplies its linked pulls, so discovery is unnecessary.
			continue
		}
		for name := range subjectPulls {
			if pull, err := t.pull(name); err == nil {
				for _, link := range pull.Tickets {
					if ticket, ok := t.item(link.URL, "tickets"); ok {
						tickets[ticket] = true
					}
				}
			}
		}
		work = append(work, timelineSession{row, tickets, pulls, nil})
		for _, name := range orderedTimelineItems(tickets) {
			add(name, false)
		}
	}
	var summary any
	if workspace != "" {
		closed, err := t.host.Closed(workspace, t.start.UTC().Format(time.RFC3339Nano), nil)
		if err != nil {
			return nil, nil, err
		}
		closedTickets, mergedPulls := 0, 0
		for _, item := range closed {
			if t.contains(recordStamp(item.ClosedAt)) {
				if item.Kind == "ticket" {
					closedTickets++
				} else if item.Kind == "pull_request" && item.Merged {
					mergedPulls++
				}
			}
		}
		summary = map[string]int{"closed_tickets": closedTickets, "merged_pulls": mergedPulls}
		ciTickets, err := t.ciTickets(workspace, closed)
		if err != nil {
			return nil, nil, err
		}
		for _, name := range ciTickets {
			add(name, true)
		}
	}
	rows := []any{}
	for _, name := range order {
		row, err := t.ticket(name, work, includeWithoutWork[name])
		if err != nil {
			return nil, nil, err
		}
		if row != nil {
			rows = append(rows, row)
		}
	}
	return rows, summary, nil
}

func orderedTimelineItems[T any](items map[timelineItem]T) []timelineItem {
	return slices.SortedFunc(maps.Keys(items), func(a, b timelineItem) int {
		if a.repo == b.repo {
			return strings.Compare(a.key, b.key)
		}
		return strings.Compare(a.repo, b.repo)
	})
}

func (t *timeline) ciTickets(workspace string, closed []branvil.ClosedItem) ([]timelineItem, error) {
	cards, err := t.host.Cards(workspace)
	if err != nil {
		return nil, err
	}
	tickets, names := map[timelineItem]bool{}, map[timelineItem]bool{}
	remember := func(ticket *branvil.TicketView, links []branvil.LinkedPull) {
		started := optionalTime(ticket.StartedAt)
		if started.IsZero() || started.After(t.end) {
			return
		}
		if name, ok := t.item(ticket.URL, "tickets"); ok {
			tickets[name] = true
			for _, link := range links {
				if pull, ok := t.item(link.URL, "pulls"); ok {
					names[pull] = true
				}
			}
		}
	}
	for _, card := range cards {
		remember(card.TicketView, card.PullRequests)
	}
	for _, item := range closed {
		if item.Kind != "ticket" {
			continue
		}
		if name, ok := t.item(item.URL, "tickets"); ok {
			if view, err := t.host.Ticket(name.repo, name.key); err == nil {
				started := optionalTime(view.StartedAt)
				if !started.IsZero() && !started.After(t.end) {
					if links, err := t.host.LinkedPulls(name.repo, name.key); err == nil {
						remember(view, links)
					}
				}
			}
		}
	}
	rows := []timelineItem{}
	for _, name := range orderedTimelineItems(names) {
		pull, err := t.pull(name)
		if err != nil || pull.State != "open" && optionalTime(pull.ClosedAt).Before(t.start) ||
			recordStamp(pull.CreatedAt).After(t.end) {
			continue
		}
		moved := t.contains(optionalTime(pull.MergedAt)) || t.upstreamActive(pull.Upstream)
		if !moved {
			jobs, _ := t.pullAttempts(pull)
			moved = slices.ContainsFunc(jobs, func(job branvil.AttemptSummary) bool {
				start := optionalTime(job.StartedAt)
				return !start.IsZero() && !start.After(t.end) && !t.ended(job.FinishedAt).Before(t.start)
			})
		}
		if moved {
			for _, link := range pull.Tickets {
				if ticket, ok := t.item(link.URL, "tickets"); ok && tickets[ticket] {
					rows = append(rows, ticket)
				}
			}
		}
	}
	return rows, nil
}

func (t *timeline) ended(value *string) time.Time {
	if at := optionalTime(value); !at.IsZero() {
		return at
	}
	return t.now
}

func (t *timeline) ticket(name timelineItem, sessions []timelineSession, include bool) (map[string]any, error) {
	view, err := t.host.Ticket(name.repo, name.key)
	if err != nil {
		return nil, err
	}
	start := optionalTime(view.StartedAt)
	if start.IsZero() || start.After(t.end) {
		return nil, nil
	}
	linked, err := t.host.LinkedPulls(name.repo, name.key)
	if err != nil {
		return nil, err
	}
	type seenPull struct {
		name          timelineItem
		view          *branvil.TimelinePull
		author        string
		work, reviews []any
	}
	pulls := []seenPull{}
	urls := map[string]bool{view.URL: true}
	for _, link := range linked {
		if name, ok := t.item(link.URL, "pulls"); ok {
			pull, err := t.pull(name)
			if err != nil {
				return nil, err
			}
			urls[pull.URL] = true
			pulls = append(pulls, seenPull{name, pull, t.person(pull.Author), []any{}, []any{}})
		}
	}
	work := []any{}
	for _, session := range sessions {
		if !session.tickets[name] && (len(session.subjectPulls) == 0 ||
			!slices.ContainsFunc(pulls, func(p seenPull) bool { return session.subjectPulls[p.name] })) {
			continue
		}
		part := t.conversationPart(session.value, urls)
		person := jsonTextField(part, "person_id")
		index := slices.IndexFunc(pulls, func(p seenPull) bool { return session.pulls[p.name] })
		if index < 0 {
			index = slices.IndexFunc(pulls, func(p seenPull) bool {
				return p.author == person && !recordStamp(p.view.CreatedAt).After(recordTime(part, "ended_at")) &&
					(p.view.ClosedAt == nil || !optionalTime(p.view.ClosedAt).Before(recordTime(part, "started_at")))
			})
		}
		bars, overlaps := t.bars(part, start)
		include = include || overlaps
		switch {
		case index < 0:
			work = append(work, bars...)
		case pulls[index].author == person:
			pulls[index].work = append(pulls[index].work, bars...)
		default:
			pulls[index].reviews = append(pulls[index].reviews, bars...)
		}
	}
	if !include {
		return nil, nil
	}
	events := []map[string]any{}
	event := func(kind, at, account, url string) map[string]any {
		row := map[string]any{"kind": kind, "at": at, "person_id": t.person(account), "url": url}
		stamp := recordStamp(at)
		if t.contains(stamp) && !stamp.Before(start) {
			events = append(events, row)
		}
		return row
	}
	comments, err := t.host.Comments(name.repo, name.key)
	if err != nil {
		return nil, err
	}
	for _, comment := range comments {
		event("comment", comment.CreatedAt, comment.Author, comment.URL)
	}
	rows := []any{}
	for _, seen := range pulls {
		pull := seen.view
		activity, err := t.host.Activity(pull)
		if err != nil {
			return nil, err
		}
		for _, comment := range activity.Comments {
			event("comment", comment.CreatedAt, comment.Author, comment.URL)
		}
		for _, review := range activity.Reviews {
			if !review.ReplyOnly {
				event("review", review.SubmittedAt, review.Author, review.URL)["verdict"] = review.Verdict
			}
		}
		event("pull_created", pull.CreatedAt, pull.Author, pull.URL)
		if pull.MergedAt != nil {
			event("pull_merged", *pull.MergedAt, pull.Author, pull.URL)
		}
		jobs, err := t.jobs(pull, start)
		if err != nil {
			return nil, err
		}
		rows = append(rows, map[string]any{"url": pull.URL, "label": pull.Label, "title": pull.Title,
			"state": pull.State, "merged": pull.Merged, "person_id": seen.author, "created_at": pull.CreatedAt,
			"merged_at": pull.MergedAt, "closed_at": pull.ClosedAt, "work": seen.work, "reviews": seen.reviews,
			"upstream": t.upstream(pull.Upstream, start), "jobs": jobs})
	}
	slices.SortStableFunc(events, func(a, b map[string]any) int { return strings.Compare(jsonTextField(a, "at"), jsonTextField(b, "at")) })
	var assignee any
	if view.Assignee != nil {
		assignee = t.person(view.Assignee.Name)
	}
	return map[string]any{"url": view.URL, "label": "#" + view.Key, "title": view.Title, "state": view.State,
		"created_at": view.CreatedAt, "closed_at": view.ClosedAt, "started_at": view.StartedAt, "work": work,
		"pulls": rows, "events": events, "assignee_person_id": assignee}, nil
}
