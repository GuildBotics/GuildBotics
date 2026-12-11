package branviltest

import (
	"context"
	"slices"
	"sync"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
)

// Faults sits at the in-process patrol API. Each call is recorded even if it
// is refused or blocked. A blocked operation ends only with its context.
type Faults struct {
	branvil.PatrolSource
	mu     sync.Mutex
	errors map[string]error
	blocks map[string]chan AgentCall
	calls  []AgentCall
}

type AgentCall struct {
	Operation string
	Subject   string
}

func (f *Faults) Fail(operation string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errors == nil {
		f.errors = make(map[string]error)
	}
	f.errors[operation] = err
}

func (f *Faults) Clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.errors)
}

func (f *Faults) Block(operation string) <-chan AgentCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocks == nil {
		f.blocks = make(map[string]chan AgentCall)
	}
	arrived := make(chan AgentCall, 1)
	f.blocks[operation] = arrived
	return arrived
}

func (f *Faults) Calls() []AgentCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *Faults) before(ctx context.Context, operation, subject string) error {
	call := AgentCall{Operation: operation, Subject: subject}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	arrived, err := f.blocks[operation], f.errors[operation]
	f.mu.Unlock()
	if arrived != nil {
		select {
		case arrived <- call:
		case <-ctx.Done():
		}
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func (f *Faults) TicketCandidates(ctx context.Context, history branvil.RunHistory) ([]branvil.Task, error) {
	if err := f.before(ctx, "candidates", ""); err != nil {
		return nil, err
	}
	return f.PatrolSource.TicketCandidates(ctx, history)
}

func (f *Faults) RefreshTicket(ctx context.Context, url string, history branvil.RunHistory) (*branvil.Task, error) {
	if err := f.before(ctx, "refresh", url); err != nil {
		return nil, err
	}
	return f.PatrolSource.RefreshTicket(ctx, url, history)
}

func (f *Faults) ReceiveTicketCandidate(ctx context.Context, url string, history branvil.RunHistory) (*branvil.Task, error) {
	if err := f.before(ctx, "can_receive_work", url); err != nil {
		return nil, err
	}
	return f.PatrolSource.ReceiveTicketCandidate(ctx, url, history)
}

func (f *Faults) InProgressTicketCount(ctx context.Context) (int, error) {
	if err := f.before(ctx, "in_progress_ticket_count", ""); err != nil {
		return 0, err
	}
	return f.PatrolSource.InProgressTicketCount(ctx)
}

func (f *Faults) MoveTicket(ctx context.Context, url string, lane string) (bool, error) {
	if err := f.before(ctx, "move_ticket", url); err != nil {
		return false, err
	}
	return f.PatrolSource.MoveTicket(ctx, url, lane)
}

func (f *Faults) PullRequestCandidates(ctx context.Context, history branvil.RunHistory) ([]branvil.Task, error) {
	if err := f.before(ctx, "pull_request_candidates", ""); err != nil {
		return nil, err
	}
	return f.PatrolSource.PullRequestCandidates(ctx, history)
}

func (f *Faults) RefreshPullRequest(ctx context.Context, url string, history branvil.RunHistory) (*branvil.Task, error) {
	if err := f.before(ctx, "refresh_pull_request", url); err != nil {
		return nil, err
	}
	return f.PatrolSource.RefreshPullRequest(ctx, url, history)
}

func (f *Faults) CanReceivePullWork(ctx context.Context, url string, history branvil.RunHistory) (bool, error) {
	if err := f.before(ctx, "can_receive_work", url); err != nil {
		return false, err
	}
	return f.PatrolSource.CanReceivePullWork(ctx, url, history)
}

func (f *Faults) ConvertPullToDraft(ctx context.Context, url string) (bool, error) {
	if err := f.before(ctx, "convert_pull_request_to_draft", url); err != nil {
		return false, err
	}
	return f.PatrolSource.ConvertPullToDraft(ctx, url)
}

func (f *Faults) YieldPullRequestChecks(ctx context.Context, url string) (int, error) {
	if err := f.before(ctx, "yield_pull_request_checks", url); err != nil {
		return 0, err
	}
	return f.PatrolSource.YieldPullRequestChecks(ctx, url)
}

func (f *Faults) Readiness(ctx context.Context, url string, logs bool, tail int) (*branvil.Readiness, error) {
	if err := f.before(ctx, "readiness", url); err != nil {
		return nil, err
	}
	return f.PatrolSource.Readiness(ctx, url, logs, tail)
}

func (f *Faults) LinkedTickets(ctx context.Context, url string) ([]branvil.LinkView, error) {
	if err := f.before(ctx, "linked_tickets", url); err != nil {
		return nil, err
	}
	return f.PatrolSource.LinkedTickets(ctx, url)
}

func (f *Faults) TicketView(ctx context.Context, url string) (*branvil.TicketView, error) {
	if err := f.before(ctx, "ticket_view", url); err != nil {
		return nil, err
	}
	return f.PatrolSource.TicketView(ctx, url)
}

func (f *Faults) PullView(ctx context.Context, url string) (*branvil.PullView, error) {
	if err := f.before(ctx, "pull_view", url); err != nil {
		return nil, err
	}
	return f.PatrolSource.PullView(ctx, url)
}

func (f *Faults) CommentTicket(ctx context.Context, url string, body string, status *base.WorkflowStatus) (branvil.Written[*branvil.CommentView], error) {
	if err := f.before(ctx, "comment", url); err != nil {
		return branvil.Written[*branvil.CommentView]{}, err
	}
	return f.PatrolSource.CommentTicket(ctx, url, body, status)
}

func (f *Faults) CommentPull(ctx context.Context, url string, body string, status *base.WorkflowStatus) (branvil.Written[*branvil.CommentView], error) {
	if err := f.before(ctx, "comment", url); err != nil {
		return branvil.Written[*branvil.CommentView]{}, err
	}
	return f.PatrolSource.CommentPull(ctx, url, body, status)
}
