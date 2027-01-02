package branvil

import (
	"context"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

type Task struct {
	Repair         bool          `json:"repair"`
	ID             string        `json:"id"`
	URL            string        `json:"url"`
	Title          string        `json:"title"`
	Provider       string        `json:"provider"`
	Label          string        `json:"label"`
	Description    string        `json:"description"`
	Comments       []TaskMessage `json:"comments"`
	Status         string        `json:"status"`
	Assignee       *string       `json:"assignee"`
	PullRequestURL *string       `json:"pull_request_url"`
	TriggerReason  string        `json:"trigger_reason"`
	CreatedAt      *time.Time    `json:"created_at"`
	MentionAt      *time.Time    `json:"mention_at,omitzero"`
	Resumes        *AwaitedRun   `json:"resumes"`
	ReviewRounds   *uint32       `json:"review_rounds,omitzero"`

	ClosedDependencies []string `json:"closed_dependencies,omitzero"`
	// Author work on a linked pull must not run alongside a resumed ticket.
	ContinuedPulls []LinkedPull `json:"-"`
}

type TaskMessage struct {
	Content    string `json:"content"`
	Author     string `json:"author"`
	AuthorType string `json:"author_type"`
	Timestamp  string `json:"timestamp"`
	Reactions  []any  `json:"reactions"`
	FileInfo   []any  `json:"file_info"`
}

type AwaitedRun struct {
	RunID        string `json:"run_id"`
	WorkKind     string `json:"work_kind"`
	WorkIdentity string `json:"work_identity"`
}

type RecordedState struct {
	URL    string
	Status base.WorkflowStatus
}

// RecordedRun is the evidence the host recorded about a member turn. It may
// carry states about additional items besides the one that started the run.
type RecordedRun struct {
	Kind, Subject string
	Pending       base.WorkflowStatusReason
	WaitingFor    []string
	RunID         string
	URL           string
	StartedAt     *time.Time
	Completed     bool
	States        []RecordedState
}

func (r RecordedRun) state(url string, reasons ...base.WorkflowStatusReason) *base.WorkflowStatus {
	for _, entry := range slices.Backward(r.States) {
		if entry.URL == url && slices.Contains(reasons, entry.Status.Reason()) {
			return &entry.Status
		}
	}
	return nil
}

func (r RecordedRun) hold(url string) *base.WorkflowStatus {
	return r.state(url, base.ReasonFailed, base.ReasonRateLimited)
}

func (r RecordedRun) touches(url string) bool {
	return r.URL == url || slices.ContainsFunc(r.States, func(s RecordedState) bool { return s.URL == url })
}

// RunHistory is ordered by start time, with undated entries first.
type RunHistory struct {
	runs        []RecordedRun
	instruction string
}

func (h RunHistory) WithInstruction(url string) RunHistory {
	h.instruction = url
	return h
}

// AwaitedPull preserves the checkout and conversation of a chat-originated wait.
func (h RunHistory) AwaitedPull(kind, subject string) string {
	for _, r := range slices.Backward(h.runs) {
		for _, entry := range slices.Backward(r.States) {
			f := entry.Status.Fields()
			if f.WorkKind == kind && f.WorkIdentity == subject {
				if f.Reason == base.ReasonAwaitingChecks {
					// ticket_work follows checks_awaited and names the ticket, not the pull.
					if kind == "ticket" && entry.URL == subject {
						continue
					}
					return entry.URL
				}
				return ""
			}
		}
		if r.Completed && r.Kind == kind && r.Subject == subject {
			return ""
		}
	}
	return ""
}

func NewRunHistory(runs []RecordedRun) RunHistory {
	ordered := slices.Clone(runs)
	slices.SortStableFunc(ordered, func(a, b RecordedRun) int {
		switch {
		case a.StartedAt == nil && b.StartedAt == nil:
			return 0
		case a.StartedAt == nil:
			return -1
		case b.StartedAt == nil:
			return 1
		default:
			return a.StartedAt.Compare(*b.StartedAt)
		}
	})
	return RunHistory{runs: ordered}
}

func agentTime(s string) *time.Time {
	t, ok := base.ParseTimestamp(s)
	if !ok {
		return nil
	}
	return &t
}

func (a *Agent) availableTicket(t *TicketView) bool {
	return t.State == "open" && !t.Interactive && t.InteractiveAncestor == nil && a.checkScope(t.Repository) == nil
}

func (a *Agent) boardCards(c *caller, lane *string) ([]CardView, error) {
	if lane == nil {
		return agentPages(a, c, "mentions:"+a.workspace, func(p *pageReq) (Page[CardView], error) {
			return a.app.mentioned(c, a.workspace, MentionQuery{Mentions: ptr("me"), State: ptr("open")}, p)
		})
	}
	return agentPages(a, c, "cards:"+a.workspace+":"+*lane, func(p *pageReq) (Page[CardView], error) {
		return a.app.cards(c, a.workspace, CardQuery{Lane: lane, Assignee: ptr("me"), State: ptr("open")}, p)
	})
}

// InProgressTicketCount counts the workspace's In progress tickets, whoever
// they are assigned to, except those worked on in a conversation.
func (a *Agent) InProgressTicketCount(ctx context.Context) (int, error) {
	return agentCall(ctx, a, "cards", func(c *caller) (int, error) {
		cards, err := agentPages(a, c, "in_progress:"+a.workspace, func(p *pageReq) (Page[CardView], error) {
			return a.app.cards(c, a.workspace, CardQuery{Lane: ptr("in_progress"), State: ptr("open"), Comments: ptr("none")}, p)
		})
		if err != nil {
			return 0, err
		}
		count := 0
		for _, card := range cards {
			if a.availableTicket(card.TicketView) {
				count++
			}
		}
		return count, nil
	})
}

func (a *Agent) TicketCandidates(ctx context.Context, history RunHistory) ([]Task, error) {
	return agentCall(ctx, a, "cards", func(c *caller) ([]Task, error) {
		assigned, err := a.boardCards(c, ptr("ready,in_progress"))
		if err != nil {
			return nil, err
		}
		mentioned, err := a.boardCards(c, nil)
		if err != nil {
			return nil, err
		}
		unique := make(map[string]CardView)
		for _, card := range append(assigned, mentioned...) {
			unique[card.URL] = card
		}
		cards := make([]CardView, 0, len(unique))
		for _, card := range unique {
			cards = append(cards, card)
		}
		order := func(t CardView) (int, string) {
			switch t.Lane {
			case "in_progress":
				return 0, t.CreatedAt
			case "ready":
				return 1, t.Rank
			default:
				return 2, t.CreatedAt
			}
		}
		slices.SortFunc(cards, func(a, b CardView) int {
			left, lkey := order(a)
			right, rkey := order(b)
			if left != right {
				return left - right
			}
			if n := strings.Compare(lkey, rkey); n != 0 {
				return n
			}
			return strings.Compare(a.URL, b.URL)
		})
		now := time.Now()
		out := make([]Task, 0, len(cards))
		for _, card := range cards {
			if task := a.selectTicket(card, true, history, now); task != nil {
				out = append(out, *task)
			}
		}
		return out, nil
	})
}

func (a *Agent) RefreshTicket(ctx context.Context, url string, history RunHistory) (*Task, error) {
	return a.ticketCandidate(ctx, url, true, history)
}

func (a *Agent) ReceiveTicketCandidate(ctx context.Context, url string, history RunHistory) (*Task, error) {
	return a.ticketCandidate(ctx, url, false, history)
}

func (a *Agent) ticketCandidate(ctx context.Context, url string, patrol bool, history RunHistory) (*Task, error) {
	path, key, err := a.item(url, "tickets")
	if err != nil {
		return nil, err
	}
	return agentCall(ctx, a, "card", func(c *caller) (*Task, error) {
		repo, err := a.app.visible(c, path)
		if err != nil {
			return nil, err
		}
		card, err := read(a.app.Store, func(r *store.Reader) (*CardView, error) {
			repo, ticket, err := ticketByKey(r, repo, key)
			if err != nil {
				return nil, err
			}
			return cardView(r, a.app.BaseURL, repo, ticket, true)
		})
		if err != nil {
			return nil, err
		}
		return a.selectTicket(*card, patrol, history, time.Now()), nil
	})
}

func (a *Agent) selectTicket(card CardView, patrol bool, history RunHistory, now time.Time) *Task {
	me := agentFold(a.person)
	if me == "" || !a.availableTicket(card.TicketView) {
		return nil
	}
	assigned := card.Assignee != nil && agentFold(card.Assignee.Name) == me
	blocked := slices.ContainsFunc(card.BlockedBy, func(t TicketRef) bool { return t.State == "open" })
	if assigned && (card.Lane != "ready" && card.Lane != "in_progress" || card.Lane == "ready" && blocked) {
		return nil
	}
	task := &Task{Repair: card.Repair, ID: card.URL, URL: card.URL, Title: card.Title, Provider: "branvil",
		Label: "#" + card.Key, Description: card.Body, Status: card.Lane, CreatedAt: agentTime(card.CreatedAt),
		Comments: make([]TaskMessage, 0, len(card.Comments))}
	mentions := func(names []string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return agentFold(name) == me })
	}
	for _, c := range card.Comments {
		kind := "User"
		switch agentFold(c.Author) {
		case "":
			kind = ""
		case me:
			kind = "Assistant"
		}
		display := a.roster[agentFold(c.Author)]
		if display == "" {
			display = kind
		}
		task.Comments = append(task.Comments, TaskMessage{Content: c.Body, Author: display, AuthorType: kind,
			Timestamp: c.CreatedAt, Reactions: []any{}, FileInfo: []any{}})
	}
	if !assigned {
		at := ""
		pending := mentions(card.Mentions) && agentFold(card.Author) != me
		if pending {
			at = card.CreatedAt
		}
		for _, c := range card.Comments {
			if _, notice := workflowStatus(c.Meta); notice {
				continue
			}
			if agentFold(c.Author) == me {
				if !patrol {
					pending = false
				}
			} else if mentions(c.Mentions) {
				pending, at = true, c.CreatedAt
			}
		}
		if !pending {
			return nil
		}
		task.MentionAt, task.TriggerReason = agentTime(at), "issue_mention"
		return task
	}
	task.Assignee = &a.person
	since := agentTime(card.Assignee.AssignedAt)
	var runs []RecordedRun
	for _, run := range history.runs {
		if run.touches(card.URL) && !earlier(run.StartedAt, since) && (run.Completed || run.hold(card.URL) != nil) {
			runs = append(runs, run)
		}
	}
	var latest *RecordedRun
	if len(runs) != 0 {
		latest = &runs[len(runs)-1]
	}
	pending := latest == nil && mentions(card.Mentions)
	unanswered := false
	for _, c := range card.Comments {
		if _, notice := workflowStatus(c.Meta); notice {
			continue
		}
		if agentFold(c.Author) == me {
			if c.Meta == nil || string(*c.Meta) != deliveryMeta || latest == nil || latest.state(card.URL, base.ReasonAsking, base.ReasonBlocked) == nil {
				continue
			}
		}
		mentioned := mentions(c.Mentions)
		if len(c.Mentions) != 0 && !mentioned {
			continue
		}
		at := agentTime(c.CreatedAt)
		if earlier(at, since) || latest != nil && at != nil && latest.StartedAt != nil && !at.After(*latest.StartedAt) {
			continue
		}
		unanswered = true
		pending = pending || mentioned
	}
	var hold *base.WorkflowStatus
	if latest != nil && !unanswered {
		hold = latest.hold(card.URL)
	}
	if hold != nil && hold.HoldsSelection(now) {
		if !card.Repair || hold.Reason() != base.ReasonFailed {
			return nil
		}
		task.TriggerReason = "working_lane"
		return task
	}
	instructed := history.instruction == card.URL
	// A hold left here is a rate limit whose reset has passed.
	resumes := hold != nil && !latest.Completed && !history.finishedPullSince(card.PullRequests, latest.StartedAt)
	if blocked && (instructed || resumes) {
		return nil
	}
	if !resumes && card.Lane == "in_progress" && !blocked && len(card.BlockedBy) != 0 {
		task.ClosedDependencies = a.closedDependencies(card, history, since, now)
		resumes = len(task.ClosedDependencies) != 0
	}
	if resumes {
		task.ContinuedPulls = card.PullRequests
	}
	linkedPull := latestLinkedPull(card.PullRequests)
	switch {
	case len(task.ClosedDependencies) != 0:
		task.TriggerReason = "dependencies_closed"
	case card.Lane == "ready":
		if latest != nil && !unanswered && !pending && !resumes && !instructed {
			return nil
		}
		task.TriggerReason = "ready_lane"
	case instructed:
		task.TriggerReason = "working_lane"
	case unanswered:
		task.TriggerReason = "issue_comment"
	case pending:
		task.TriggerReason = "issue_mention"
	case resumes, card.Repair && latest == nil:
		task.TriggerReason = "working_lane"
	case linkedPull == "closed" && slices.Contains([]base.WorkflowStatusReason{base.ReasonWorkRemaining, base.ReasonAwaitingChecks}, a.workStatus(runs, card.URL)):
		// A merge can outrun the run that would have reported after the checks.
		task.TriggerReason, task.ContinuedPulls = "working_lane", card.PullRequests
	case linkedPull != "" || latest != nil:
		return nil
	default:
		task.TriggerReason = "working_lane"
	}
	return task
}

// Only the latest report for this assignment can release a wait. An
// author's pull may have run under its own identity or the ticket's.
func (a *Agent) closedDependencies(card CardView, history RunHistory, since *time.Time, now time.Time) []string {
	for _, run := range slices.Backward(history.runs) {
		ticket := run.Kind == "ticket" && run.Subject == card.URL
		if earlier(run.StartedAt, since) || !ticket && !run.onAuthorPull(card.PullRequests) {
			continue
		}
		if !run.Completed {
			// A failed feedback run leaves its hold on the pull, not the ticket.
			if hold := run.hold(run.URL); hold != nil && hold.HoldsSelection(now) {
				return nil
			}
			continue
		}
		if run.StartedAt == nil || run.Pending != base.ReasonAsking && run.Pending != base.ReasonBlocked {
			return nil
		}
		for _, person := range run.WaitingFor {
			if _, agent := a.roster[agentFold(person)]; !agent {
				return nil
			}
		}
		var closed []string
		for _, dep := range card.BlockedBy {
			if dep.closedAt != nil && earlier(run.StartedAt, agentTime(*dep.closedAt)) {
				closed = append(closed, dep.URL)
			}
		}
		return closed
	}
	return nil
}

// A check wait can resume under the original command's work kind.
func (r RecordedRun) onAuthorPull(pulls []LinkedPull) bool {
	return r.Kind != "pull_request_review" && slices.ContainsFunc(pulls, func(p LinkedPull) bool { return p.URL == r.URL })
}

// finishedPullSince reports whether author work on one of pulls was reported
// after since. Work on a pull with several tickets does not name them.
func (h RunHistory) finishedPullSince(pulls []LinkedPull, since *time.Time) bool {
	return slices.ContainsFunc(h.runs, func(r RecordedRun) bool {
		return r.Completed && !earlier(r.StartedAt, since) && r.onAuthorPull(pulls)
	})
}

func earlier(at, since *time.Time) bool {
	return at != nil && since != nil && at.Before(*since)
}

func latestLinkedPull(pulls []LinkedPull) string {
	var latest *LinkedPull
	for i := range pulls {
		p := &pulls[i]
		if latest == nil || p.State == "open" && latest.State != "open" ||
			(p.State == "open") == (latest.State == "open") && p.UpdatedAt > latest.UpdatedAt {
			latest = p
		}
	}
	if latest == nil {
		return ""
	}
	if latest.Merged {
		return "closed"
	}
	return latest.State
}

func (a *Agent) workStatus(runs []RecordedRun, url string) base.WorkflowStatusReason {
	for _, run := range slices.Backward(runs) {
		for _, entry := range slices.Backward(run.States) {
			fields := entry.Status.Fields()
			if entry.URL != url || fields.PersonID != a.person || fields.WorkKind != "ticket" || fields.WorkIdentity != url {
				continue
			}
			switch fields.Reason {
			case base.ReasonCompleted, base.ReasonWorkRemaining, base.ReasonAsking, base.ReasonBlocked, base.ReasonAwaitingChecks:
				return fields.Reason
			}
		}
	}
	return ""
}

func (a *Agent) ClosedSince(ctx context.Context, start, end time.Time) ([]ClosedItem, error) {
	return agentCall(ctx, a, "closed", func(c *caller) ([]ClosedItem, error) {
		return agentPages(a, c, "closed:"+a.workspace, func(page *pageReq) (Page[ClosedItem], error) {
			q := ClosedQuery{Since: ptr(start.Format(time.RFC3339Nano)), Until: ptr(end.Format(time.RFC3339Nano))}
			return a.app.closed(c, a.workspace, q, page)
		})
	})
}

// Unfinished reports the latest disposition for this work, including waits
// recorded by a different run (for example a chat that opened a pull).
func (h RunHistory) Unfinished(kind, url string, now time.Time) bool {
	return h.HoldsWrite(kind, url, now, false)
}

// HoldsWrite allows exceptions only for work waiting for an answer.
func (h RunHistory) HoldsWrite(kind, url string, now time.Time, allowWaiting bool) bool {
	for _, r := range slices.Backward(h.runs) {
		for _, entry := range slices.Backward(r.States) {
			f := entry.Status.Fields()
			if f.WorkKind != kind || f.WorkIdentity != url {
				continue
			}
			switch f.Reason {
			case base.ReasonAsking, base.ReasonBlocked:
				return !allowWaiting
			case base.ReasonCompleted:
				return false
			case base.ReasonFailed, base.ReasonRateLimited:
				return entry.Status.HoldsSelection(now)
			default:
				return true
			}
		}
		if r.Completed && r.Kind == kind && r.Subject == url {
			return r.Pending != ""
		}
	}
	return false
}

// OwnerResume accepts an explicit command, including on a linked author PR.
func (a *Agent) OwnerResume(ctx context.Context, url string, ticket bool, after time.Time) (*CommentView, error) {
	owner, err := a.app.OwnerName()
	if err != nil {
		return nil, err
	}
	return agentCall(ctx, a, "resume", func(c *caller) (*CommentView, error) {
		var latest *CommentView
		scan := func(rows []CommentView, err error) error {
			if err != nil {
				return err
			}
			for _, row := range rows {
				line, _, _ := strings.Cut(row.Body, "\n")
				if row.Author != owner || strings.TrimSpace(line) != "/resume" {
					continue
				}
				at, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
				if err != nil {
					return err
				}
				if at.After(after) {
					latest = &row
					after = at
				}
			}
			return nil
		}
		pulls := []string{url}
		if ticket {
			repo, key, err := a.item(url, "tickets")
			if err != nil {
				return nil, err
			}
			if err := scan(agentPages(a, c, url, func(p *pageReq) (Page[CommentView], error) { return a.app.listComments(c, repo, key, p) })); err != nil {
				return nil, err
			}
			links, err := agentPages(a, c, url, func(p *pageReq) (Page[LinkedPull], error) { return a.app.ticketPulls(c, repo, key, p) })
			if err != nil {
				return nil, err
			}
			pulls = nil
			for _, link := range links {
				if link.State == "open" {
					pulls = append(pulls, link.URL)
				}
			}
		}
		for _, pull := range pulls {
			repo, n, err := a.pullItem(pull)
			if err != nil {
				return nil, err
			}
			if ticket {
				view, err := a.app.getPull(ctx, c, repo, n)
				if err != nil {
					return nil, err
				}
				if !strings.EqualFold(view.Author, a.person) {
					continue
				}
			}
			if err := scan(agentPages(a, c, pull, func(p *pageReq) (Page[CommentView], error) { return a.app.listPullComments(c, repo, n, p) })); err != nil {
				return nil, err
			}
		}
		return latest, nil
	})
}
