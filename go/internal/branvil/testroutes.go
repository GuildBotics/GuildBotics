package branvil

import (
	"net/http"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/loopbackauth"
)

// TestRoutes are routes no client of the server uses, kept for the tests
// that drive the service over HTTP: agents reach the same operations in
// process. Only the test server mounts them.
func (a *App) TestRoutes() []Route {
	member := loopbackauth.MemberSession
	return []Route{
		{"GET", "/repos/{repo}/upstream/dependency-alerts", member, ok(a.upstreamAlerts)},
		{"GET", "/repos/{repo}/upstream/dependency-alerts/{id}", member, ok(a.upstreamAlert)},
		{"GET", "/health", loopbackauth.Public, ok(func(*request) (map[string]any, error) {
			return map[string]any{"service": "branvil", "version": base.BuildVersion(), "api": 1}, nil
		})},
		{"GET", "/members/{name}", member, ok(func(r *request) (MemberView, error) {
			return a.getMember(r.caller, r.path("name"))
		})},
		{"GET", "/workspaces/{workspace}/tickets", member, ok(func(r *request) (Page[CardView], error) {
			page, err := r.paged("mentioned-tickets", fold(r.path("workspace")))
			if err != nil {
				return Page[CardView]{}, err
			}
			q := MentionQuery{Mentions: r.get("mentions"), State: r.get("state"), Comments: r.get("comments")}
			return a.mentioned(r.caller, r.path("workspace"), q, page)
		})},
		{"GET", "/workspaces/{workspace}/board/closed", member, ok(func(r *request) (Page[ClosedItem], error) {
			page, err := r.paged("closed", fold(r.path("workspace")))
			if err != nil {
				return Page[ClosedItem]{}, err
			}
			return a.closed(r.caller, r.path("workspace"), ClosedQuery{Since: r.get("since"), Until: r.get("until")}, page)
		})},
		{"POST", "/repos/{repo}/pulls", member, func(r *request, w http.ResponseWriter) {
			input, err := decode[NewPull](r)
			var result *PullCreated
			if err == nil {
				result, err = a.createPull(r.ctx(), r.caller, r.path("repo"), input)
			}
			switch {
			case err != nil:
				writeError(w, err)
			case result.Created:
				writeJSON(w, http.StatusCreated, result)
			default:
				writeJSON(w, http.StatusOK, result)
			}
		}},
		{"GET", "/repos/{repo}/pulls/{number}/comments", member, pullOK(func(r *request, n uint64) (Page[CommentView], error) {
			page, err := r.paged("pull-comments", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[CommentView]{}, err
			}
			return a.listPullComments(r.caller, r.path("repo"), n, page)
		})},
		{"GET", "/repos/{repo}/pulls/{number}/reviews", member, pullOK(func(r *request, n uint64) (Page[ReviewView], error) {
			page, err := r.paged("reviews", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[ReviewView]{}, err
			}
			return a.listReviews(r.caller, r.path("repo"), n, page)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/checks/yield", member, pullOK(func(r *request, n uint64) (*YieldChecksView, error) {
			return a.YieldPullChecks(r.ctx(), r.caller, r.path("repo"), n)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/inline-comments", member, created(func(r *request) (*ThreadCommentView, error) {
			n, err := r.pullNumber()
			if err != nil {
				return nil, err
			}
			input, err := decode[NewInline](r)
			if err != nil {
				return nil, err
			}
			return a.inlineComment(r.ctx(), r.caller, r.path("repo"), n, input)
		})},
		{"GET", "/pulls", member, ok(func(r *request) (Page[PatrolEntry], error) {
			page, err := r.page("patrol")
			if err != nil {
				return Page[PatrolEntry]{}, err
			}
			var draft *bool
			if v := r.get("draft"); v != nil {
				if *v != "true" && *v != "false" {
					return Page[PatrolEntry]{}, errInvalid("draft must be true or false.")
				}
				d := *v == "true"
				draft = &d
			}
			return a.patrol(r.ctx(), r.caller, draft, page)
		})},
		{"GET", "/repos/{repo}/tickets", member, ok(func(r *request) (Page[TicketView], error) {
			page, err := r.paged("tickets", fold(r.path("repo")))
			if err != nil {
				return Page[TicketView]{}, err
			}
			q := TicketQuery{Q: r.get("q"), State: r.get("state"), Lane: r.get("lane"), Assignee: r.get("assignee"), Label: r.get("label")}
			return a.listTickets(r.caller, r.path("repo"), q, page)
		})},
		{"GET", "/repos/{repo}/tickets/{number}/attachments", member, ok(func(r *request) (Page[ReferencedAttachment], error) {
			page, err := r.paged("ticket-attachments", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[ReferencedAttachment]{}, err
			}
			return a.ticketAttachments(r.caller, r.path("repo"), r.path("number"), page)
		})},
	}
}
