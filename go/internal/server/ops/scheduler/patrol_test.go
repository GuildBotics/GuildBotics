package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/server/ops/commands"
)

type authorLinks struct {
	branvil.PatrolSource
	pull    branvil.Task
	links   []branvil.LinkView
	tickets map[string]*branvil.TicketView
}

func (p authorLinks) PullRequestCandidates(context.Context, branvil.RunHistory) ([]branvil.Task, error) {
	return []branvil.Task{p.pull}, nil
}

func (p authorLinks) TicketCandidates(context.Context, branvil.RunHistory) ([]branvil.Task, error) {
	return nil, nil
}

func (p authorLinks) RefreshPullRequest(context.Context, string, branvil.RunHistory) (*branvil.Task, error) {
	return &p.pull, nil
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
		links.pull = branvil.Task{URL: url, PullRequestURL: &url, TriggerReason: "pull_request_feedback", Resumes: test.resumes}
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
