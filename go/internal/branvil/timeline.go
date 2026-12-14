package branvil

import (
	"strconv"

	"guildbotics/go/internal/branvil/store"
)

// Timeline reads the code host's side of the owner's ticket timeline.
type Timeline struct {
	app   *App
	owner *caller
}

func (a *App) Timeline() (Timeline, error) {
	owner, err := a.readOwner()
	return Timeline{app: a, owner: &caller{member: owner}}, err
}

func (t Timeline) OwnerName() string { return t.owner.name() }

// Item recognizes a local canonical ticket or pull request URL.
func (t Timeline) Item(url, kind string) (repo, key string, ok bool) {
	repo, key, ok = parseItemURL(t.app.BaseURL, url, kind)
	return repo, key, ok && canonicalAgentNumber(key)
}

func (t Timeline) Ticket(repo, key string) (*TicketView, error) {
	return t.app.getTicket(t.owner, repo, key)
}

// TimelinePull pairs a visible saved pull with its links, without resolving live refs.
type TimelinePull struct {
	*Pull
	repo       *Repo
	URL, Label string
	Upstream   *PublishedView
}

func (t Timeline) Pull(repoPath, key string) (*TimelinePull, error) {
	number, err := strconv.ParseUint(key, 10, 64)
	if err != nil {
		return nil, err
	}
	repo, p, err := t.app.visiblePull(t.owner, repoPath, number)
	if err != nil {
		return nil, err
	}
	upstream, err := publication(p)
	if err != nil {
		return nil, err
	}
	v := &TimelinePull{Pull: p, repo: repo, URL: t.app.pullURL(repo.Path, number), Label: "!" + key}
	if upstream != nil {
		v.Upstream = upstream.view()
	}
	return v, nil
}

func (t Timeline) Comments(repo, key string) ([]CommentView, error) {
	return timelinePages(t, "comments:"+repo+"#"+key, func(page *pageReq) (Page[CommentView], error) {
		return t.app.listComments(t.owner, repo, key, page)
	})
}

func (t Timeline) LinkedPulls(repo, key string) ([]LinkedPull, error) {
	return timelinePages(t, "pulls:"+repo+"#"+key, func(page *pageReq) (Page[LinkedPull], error) {
		return t.app.ticketPulls(t.owner, repo, key, page)
	})
}

func (t Timeline) Activity(pull *TimelinePull) (*Activity, error) {
	return read(t.app.Store, func(r *store.Reader) (*Activity, error) {
		return conversationOf(r, pull.Pull, pull.URL)
	})
}

func (t Timeline) Attempts(pull *TimelinePull) ([]AttemptSummary, error) {
	return t.app.pullAttempts(pull.repo, pull.Number)
}

func (t Timeline) Cards(workspace string) ([]CardView, error) {
	return timelinePages(t, "cards:"+workspace, func(page *pageReq) (Page[CardView], error) {
		return t.app.cards(t.owner, workspace, CardQuery{State: new("open"), Comments: new("none")}, page)
	})
}

func (t Timeline) Closed(workspace string, since string, until *string) ([]ClosedItem, error) {
	return timelinePages(t, "closed:"+workspace, func(page *pageReq) (Page[ClosedItem], error) {
		return t.app.closed(t.owner, workspace, ClosedQuery{Since: &since, Until: until}, page)
	})
}

func timelinePages[T any](t Timeline, binding string, load func(*pageReq) (Page[T], error)) ([]T, error) {
	return agentPages(&Agent{app: t.app}, t.owner, "timeline:"+binding, load)
}
