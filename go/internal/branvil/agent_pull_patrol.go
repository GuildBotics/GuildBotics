package branvil

import (
	"context"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// PatrolSource is the in-process API the host uses to discover and check
// work. Choosing and starting a workflow belongs to the embedding host.
type PatrolSource interface {
	TicketCandidates(context.Context, RunHistory) ([]Task, error)
	RefreshTicket(context.Context, string, RunHistory) (*Task, error)
	ReceiveTicketCandidate(context.Context, string, RunHistory) (*Task, error)
	InProgressTicketCount(context.Context) (int, error)
	MoveTicket(context.Context, string, string) (bool, error)
	PullRequestCandidates(context.Context, RunHistory) ([]Task, error)
	RefreshPullRequest(context.Context, string, RunHistory) (*Task, error)
	CanReceivePullWork(context.Context, string, RunHistory) (bool, error)
	ConvertPullToDraft(context.Context, string) (bool, error)
	YieldPullRequestChecks(context.Context, string) (int, error)
	Readiness(context.Context, string, bool, int) (*Readiness, error)
	LinkedTickets(context.Context, string) ([]LinkView, error)
	TicketView(context.Context, string) (*TicketView, error)
	PullView(context.Context, string) (*PullView, error)
	CommentTicket(context.Context, string, string, *base.WorkflowStatus) (Written[*CommentView], error)
	CommentPull(context.Context, string, string, *base.WorkflowStatus) (Written[*CommentView], error)
}

var _ PatrolSource = (*Agent)(nil)

func (a *Agent) PullRequestCandidates(ctx context.Context, history RunHistory) ([]Task, error) {
	return agentCall(ctx, a, "pulls_patrol", func(c *caller) ([]Task, error) {
		out := []Task{}
		var cursor string
		for {
			page, err := a.page(c, "patrol", 100, cursor)
			if err != nil {
				return nil, err
			}
			entries, err := a.app.patrol(ctx, c, ptr(false), page)
			if err != nil {
				return nil, err
			}
			for _, p := range entries.Items {
				task, err := a.pullCandidate(ctx, c, &p.PullView, &p.Activity, history, false)
				if err != nil {
					return nil, err
				}
				if task != nil {
					out = append(out, *task)
				}
			}
			if entries.NextCursor == nil {
				return out, nil
			}
			cursor = *entries.NextCursor
		}
	})
}

func (a *Agent) RefreshPullRequest(ctx context.Context, url string, history RunHistory) (*Task, error) {
	return a.refreshPull(ctx, url, history, false)
}

func (a *Agent) CanReceivePullWork(ctx context.Context, url string, history RunHistory) (bool, error) {
	task, err := a.refreshPull(ctx, url, history, true)
	return task != nil, err
}

func (a *Agent) refreshPull(ctx context.Context, url string, history RunHistory, recipient bool) (*Task, error) {
	path, number, err := a.pullItem(url)
	if err != nil {
		return nil, err
	}
	if a.CheckPush(path) != nil {
		return nil, nil
	}
	return agentCall(ctx, a, "pulls_get", func(c *caller) (*Task, error) {
		p, err := a.app.getPull(ctx, c, path, number)
		if err != nil {
			return nil, err
		}
		if p.HeadSHA == "" {
			return nil, nil
		}
		activity, err := a.app.pullActivity(ctx, c, path, number)
		if err != nil {
			return nil, agentError(err, "pulls_activity")
		}
		return a.pullCandidate(ctx, c, p, activity, history, recipient)
	})
}

func (a *Agent) pullCandidate(ctx context.Context, c *caller, p *PullView, activity *Activity, history RunHistory, recipient bool) (*Task, error) {
	if p.HeadSHA == "" || a.CheckPush(p.Repository) != nil || p.State != "open" || p.Draft {
		return nil, nil
	}
	repo, err := a.app.visible(c, p.Repository)
	if err != nil {
		return nil, agentError(err, "review_rounds")
	}
	now := time.Now()
	me := agentFold(a.person)
	var latest *RecordedRun
	for _, run := range slices.Backward(history.runs) {
		if !run.touches(p.URL) {
			continue
		}
		hold := run.hold(p.URL)
		if run.Completed || hold != nil && hold.HoldsSelection(now) {
			latest = &run
			break
		}
	}
	reason := pullWork(p, activity, me, repo.ReviewRounds, latest, now)
	var resumes *AwaitedRun
	if !recipient && agentFold(p.Author) == me && latest != nil {
		if status := latest.state(p.URL, base.ReasonAwaitingChecks); status != nil {
			fields := status.Fields()
			resumes = &AwaitedRun{RunID: fields.RunID, WorkKind: fields.WorkKind, WorkIdentity: fields.WorkIdentity}
			if reason == "" {
				if fields.Head == p.HeadSHA {
					r, err := a.readiness(ctx, c, p.Repository, p.Number, false, MaxAgentLogTail)
					if err != nil {
						if ctx.Err() != nil {
							return nil, ctx.Err()
						}
						return nil, nil
					}
					if r.Required != nil && *r.Required == HeadChecksRunning {
						return nil, nil
					}
				}
				reason = "pull_request_checks"
			}
		}
	}
	if reason == "" || recipient && reason != "pull_request_review" && reason != "pull_request_feedback" {
		return nil, nil
	}
	if agentFold(p.Author) == me {
		manual, err := read(a.app.Store, func(r *store.Reader) (bool, error) {
			pull, err := loadPull(r, repo, p.Number)
			if err != nil {
				return false, err
			}
			return interactive(r, pull)
		})
		if err != nil || manual {
			return nil, agentError(err, "interactive")
		}
	}
	return &Task{Repair: p.Repair, ID: p.URL, URL: p.URL, Title: p.Title, Provider: "branvil", Label: p.Label,
		Description: p.Body, Comments: []TaskMessage{}, Status: "in_progress", Assignee: &a.person, PullRequestURL: &p.URL,
		TriggerReason: reason, CreatedAt: agentTime(p.CreatedAt), Resumes: resumes, ReviewRounds: &repo.ReviewRounds}, nil
}

func pullWork(p *PullView, activity *Activity, me string, limit uint32, latest *RecordedRun, now time.Time) string {
	var held bool
	if latest != nil {
		hold := latest.hold(p.URL)
		held = hold != nil && hold.HoldsSelection(now) && !(p.Repair && hold.Reason() == base.ReasonFailed)
	}
	readyAt := ""
	if p.ReadyAt != nil {
		readyAt = *p.ReadyAt
	}
	if held {
		started := latest.StartedAt
		after := func(text string) bool {
			t := agentTime(text)
			return t != nil && started != nil && t.After(*started)
		}
		lifted := after(readyAt)
		for _, c := range activity.Comments {
			_, notice := workflowStatus(c.Meta)
			lifted = lifted || !notice && agentFold(c.Author) != me && after(c.CreatedAt)
		}
		for _, r := range activity.Reviews {
			lifted = lifted || agentFold(r.Author) != me && after(r.SubmittedAt)
		}
		for _, thread := range activity.Threads {
			for _, c := range thread.Comments {
				lifted = lifted || agentFold(c.Author) != me && after(c.CreatedAt)
			}
		}
		if !lifted {
			return ""
		}
	}
	if agentFold(p.Author) == me {
		if len(p.Unanswered) != 0 {
			return "pull_request_feedback"
		}
		return ""
	}
	if slices.ContainsFunc(p.Reviewers, func(name string) bool { return agentFold(name) == me }) {
		return "pull_request_review"
	}
	allHeads, rounds := map[string]bool{}, map[string]bool{}
	lastSpoken := ""
	record := func(head, at string, reply bool) {
		lastSpoken = max(lastSpoken, at)
		if head != "" && !reply {
			allHeads[head] = true
			if at > readyAt {
				rounds[head] = true
			}
		}
	}
	for _, r := range activity.Reviews {
		if agentFold(r.Author) == me {
			record(r.Commit, r.SubmittedAt, r.ReplyOnly)
		}
	}
	reacted := func(reactions []ReactionView) bool {
		return slices.ContainsFunc(reactions, func(r ReactionView) bool { return agentFold(r.Author) == me })
	}
	unansweredThread := false
	for _, t := range activity.Threads {
		mine := false
		for _, c := range t.Comments {
			if agentFold(c.Author) == me {
				mine = true
				record(t.Commit, c.CreatedAt, c.ReplyToID != nil)
			}
		}
		if mine && !t.Resolved {
			last := t.Comments[len(t.Comments)-1]
			unansweredThread = unansweredThread || agentFold(last.Author) != me && !reacted(last.Reactions)
		}
	}
	for _, c := range activity.Comments {
		if _, notice := workflowStatus(c.Meta); !notice && agentFold(c.Author) == me {
			lastSpoken = max(lastSpoken, c.CreatedAt)
		}
	}
	var unansweredStatement bool
	if lastSpoken != "" {
		for _, c := range activity.Comments {
			_, notice := workflowStatus(c.Meta)
			unansweredStatement = unansweredStatement || !notice && c.CreatedAt > lastSpoken && agentFold(c.Author) != me && !reacted(c.Reactions)
		}
		for _, r := range activity.Reviews {
			unansweredStatement = unansweredStatement || r.SubmittedAt > lastSpoken && agentFold(r.Author) != me &&
				strings.TrimSpace(r.Body) != "" && !reacted(r.Reactions)
		}
	}
	current := allHeads[p.HeadSHA]
	if (len(allHeads) == 0 || current) && !unansweredThread && !unansweredStatement {
		return ""
	}
	if !p.Repair && !current && uint32(len(rounds)) >= limit {
		return "pull_request_review_limit"
	}
	return "pull_request_review"
}

// PullMention distinguishes a response in the member's own review from
// a request addressed to them in conversation, review text or an inline.
func (a *Agent) PullMention(ctx context.Context, p *PullView, id string) (*time.Time, bool, error) {
	activity, err := agentCall(ctx, a, "pulls_activity", func(c *caller) (*Activity, error) {
		return a.app.pullActivity(ctx, c, p.Repository, p.Number)
	})
	if err != nil {
		return nil, false, err
	}
	var at, spoken string
	var review bool
	note := func(author, body, when string) {
		if strings.EqualFold(author, a.person) {
			spoken = max(spoken, when)
		} else if len(mentionedNames(body, []Member{{Name: a.person}})) > 0 {
			at = max(at, when)
		}
	}
	for _, c := range activity.Comments {
		note(c.Author, c.Body, c.CreatedAt)
	}
	for _, r := range activity.Reviews {
		review = review || strings.EqualFold(r.Author, a.person)
		note(r.Author, r.Body, r.SubmittedAt)
	}
	for _, thread := range activity.Threads {
		mine, target := false, false
		for _, c := range thread.Comments {
			mine = mine || strings.EqualFold(c.Author, a.person)
			target = target || c.ID == id
			note(c.Author, c.Body, c.CreatedAt)
		}
		if mine && target {
			return nil, true, nil
		}
	}
	if at > spoken {
		return agentTime(at), false, nil
	}
	return nil, review, nil
}
