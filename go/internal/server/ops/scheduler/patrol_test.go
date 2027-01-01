package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
)

type patrolInputs struct {
	branvil.PatrolSource
	pulls, tickets []branvil.Task
	refreshed      []string
	inProgress     int
	quotaError     error
}

func (p *patrolInputs) PullRequestCandidates(context.Context, branvil.RunHistory) ([]branvil.Task, error) {
	return slices.Clone(p.pulls), nil
}
func (p *patrolInputs) TicketCandidates(context.Context, branvil.RunHistory) ([]branvil.Task, error) {
	return slices.Clone(p.tickets), nil
}
func (p *patrolInputs) RefreshPullRequest(_ context.Context, url string, _ branvil.RunHistory) (*branvil.Task, error) {
	p.refreshed = append(p.refreshed, "pull "+url)
	for _, task := range p.pulls {
		if task.URL == url {
			return &task, nil
		}
	}
	return nil, nil
}
func (p *patrolInputs) RefreshTicket(_ context.Context, url string, _ branvil.RunHistory) (*branvil.Task, error) {
	p.refreshed = append(p.refreshed, "ticket "+url)
	for _, task := range p.tickets {
		if task.URL == url {
			return &task, nil
		}
	}
	return nil, nil
}
func (p *patrolInputs) TicketView(_ context.Context, url string) (*branvil.TicketView, error) {
	return &branvil.TicketView{URL: url, State: "open"}, nil
}
func (p *patrolInputs) InProgressTicketCount(context.Context) (int, error) {
	return p.inProgress, p.quotaError
}

func TestPatrolRefreshesPullsFirstAndRestrictsOnlyNewTicketsByQuota(t *testing.T) {
	ctx := t.Context()
	inProgress := branvil.Task{URL: "current", Status: "in_progress", TriggerReason: "working_lane"}
	ready := branvil.Task{URL: "ready", Status: "ready", TriggerReason: "ready_lane"}
	repair := branvil.Task{URL: "repair", Status: "ready", TriggerReason: "ready_lane", Repair: true}
	pull := branvil.Task{URL: "pull", Status: "in_progress", TriggerReason: "pull_request_review", PullRequestURL: new("pull")}
	tickets := &patrolInputs{inProgress: 2, tickets: []branvil.Task{ready, inProgress}}
	pulls := &patrolInputs{pulls: []branvil.Task{pull}}
	person := member{person: "mira", tickets: tickets, code: pulls, attempted: map[string]bool{}}
	run := &running{settings: Settings{TicketLimit: 2}, opts: Options{Setting: commands.Setting{
		Workspace: t.TempDir(), Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return time.Unix(1_800_000_000, 0) },
	}}}
	want := func(source, url string) {
		t.Helper()
		task, _, err := person.nextTask(ctx, run, source)
		if err != nil || task == nil || task.URL != url {
			t.Fatalf("%s wants %s: %v %v", source, url, task, err)
		}
	}
	want("routine", "pull")
	if !slices.Equal(pulls.refreshed, []string{"pull pull"}) || len(tickets.refreshed) != 0 {
		t.Fatal(pulls.refreshed, tickets.refreshed)
	}
	boundary := new(execution.Boundary)
	run.opts.Runner = &commands.Runner{Boundary: boundary}
	boundary.Claim("chat", execution.Item(run.opts.Setting.Workspace, person.person, "pull_request_review", pull.URL))
	want("routine", "current")
	boundary.Release("chat")
	want("routine", "pull")
	pulls.pulls = nil
	want("routine", "current")
	want("scheduled", "current")
	want("manual", "ready")
	tickets.quotaError = base.ErrServiceUnavailable
	want("routine", "current")
	want("scheduled", "current")
	want("manual", "ready")
	tickets.tickets = append(tickets.tickets, repair)
	pulls.pulls = []branvil.Task{pull}
	want("routine", "repair")
	want("scheduled", "repair")
}

type authorLinks struct {
	*patrolInputs
	links   []branvil.LinkView
	tickets map[string]*branvil.TicketView
}

func (p authorLinks) PullView(context.Context, string) (*branvil.PullView, error) {
	return &branvil.PullView{Author: "mira"}, nil
}
func (p authorLinks) LinkedTickets(context.Context, string) ([]branvil.LinkView, error) {
	return p.links, nil
}
func (p authorLinks) TicketView(_ context.Context, url string) (*branvil.TicketView, error) {
	if ticket := p.tickets[url]; ticket != nil {
		return ticket, nil
	}
	return nil, errors.New("ticket is unreadable")
}

func TestAuthorFeedbackUsesOnlyOneReadableOpenTicketOwnedByTheAuthor(t *testing.T) {
	own := &branvil.Assignee{Name: "mira"}
	other := &branvil.Assignee{Name: "rowan"}
	tickets := map[string]*branvil.TicketView{
		"one":    {URL: "one", State: "open", Assignee: own},
		"two":    {URL: "two", State: "open", Assignee: own},
		"closed": {URL: "closed", State: "closed", Assignee: own},
		"other":  {URL: "other", State: "open", Assignee: other},
	}
	for _, test := range []struct {
		urls    []string
		want    string
		resumes *branvil.AwaitedRun
	}{
		{[]string{"closed", "other", "one"}, "one", nil},
		{[]string{"one", "two"}, "pull", nil},
		{[]string{"one", "two"}, "one", &branvil.AwaitedRun{RunID: "prior", WorkKind: "ticket", WorkIdentity: "one"}},
		{[]string{"one", "missing"}, "", nil},
		{[]string{"one", "two", "missing"}, "", nil},
		{[]string{"closed", "other"}, "pull", nil},
	} {
		links := authorLinks{tickets: tickets}
		for _, url := range test.urls {
			links.links = append(links.links, branvil.LinkView{URL: url})
		}
		url := "pull"
		links.patrolInputs = &patrolInputs{pulls: []branvil.Task{{URL: url, PullRequestURL: &url, TriggerReason: "pull_request_feedback", Resumes: test.resumes}}}
		person := member{person: "mira", tickets: links, code: links, attempted: map[string]bool{}}
		run := &running{opts: Options{Setting: commands.Setting{Workspace: t.TempDir(), Log: slog.New(slog.DiscardHandler)}}}
		task, _, err := person.nextTask(t.Context(), run, "routine")
		if err != nil {
			t.Fatal(err)
		}
		if test.want == "" && task == nil {
			continue
		}
		kind := "ticket"
		if test.want == url {
			kind = "pull_request"
		}
		if task == nil || task.work.kind != kind || task.work.subject != test.want {
			t.Errorf("%v chose %+v, wanted %s", test.urls, task, test.want)
		}
	}
}
