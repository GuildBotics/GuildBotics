package member

import (
	"crypto/rand"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/runhistory"
)

func (s *session) beginClaims() {
	if s.service.Boundary == nil {
		return
	}
	if inv := s.invocation; inv != nil {
		if !slices.Contains([]string{"ticket", "ticket_mention", "pull_request", "pull_request_review"}, inv.WorkKind) {
			s.holder = inv.RunID
		}
	} else {
		s.holder = rand.Text()
	}
}

func (s *session) endClaims() {
	if s.holder != "" && s.invocation == nil {
		s.service.Boundary.Release(s.holder)
	}
}

func (s *session) claim(kind, url string) error {
	return s.claimAs(s.person.PersonID, kind, url, false)
}

// claimAs reserves the work of a person.
func (s *session) claimAs(person, kind, url string, allowWaiting bool) error {
	key := execution.Item(s.service.Workspace, person, kind, url)
	b := s.service.Boundary
	busy := capability.Refusal("cli.member.work_busy", "person", person, "kind", kind, "url", url)
	if kind != "branch" {
		paused, err := b.Instructions.Paused(key)
		if err != nil {
			return err
		}
		if paused {
			return s.forward(person, kind, url, busy)
		}
	}
	fresh, ok := b.Claim(s.holder, key)
	if !ok {
		return s.forward(person, kind, url, busy)
	}
	// Patrol leaves interactive work alone, so a wait that an earlier run
	// recorded there has no one else to continue it.
	if kind == "branch" || slices.Contains(s.interactiveWork, url) {
		return nil
	}
	records, err := observability.OpenRunStore(s.service.Workspace).MemberRecords(person)
	if err == nil && !runhistory.Read(person, records).HoldsWrite(kind, url, s.service.Now(), allowWaiting) {
		return nil
	}
	// Do not offer the instruction back to this chat's temporary claim.
	if fresh {
		b.Drop(s.holder, key)
	}
	if err != nil {
		return err
	}
	return s.forward(person, kind, url, busy)
}

func (s *session) unfinished(owner, kind, url string) (bool, error) {
	key := execution.Item(s.service.Workspace, owner, kind, url)
	b := s.service.Boundary
	paused, err := b.Instructions.Paused(key)
	if err != nil {
		return false, err
	}
	if holder := b.WorkHolder(key); paused || holder != "" && holder != s.holder {
		return true, nil
	}
	records, err := observability.OpenRunStore(s.service.Workspace).MemberRecords(owner)
	if err != nil {
		return false, err
	}
	return runhistory.Read(owner, records).Unfinished(kind, url, s.service.Now()), nil
}

// closesOwn is whether a registered command only closes a ticket that it
// created in its repository. It may do so whoever has the ticket.
func (s *session) closesOwn(t *branvil.TicketView) (bool, error) {
	if s.invocation == nil || s.invocation.RegisteredFor == nil || s.command.Name != "ticket update" ||
		s.command.Text("state") != "closed" || !s.command.Only("person", "url", "state", "state-reason", "human-approved", "format") ||
		!strings.EqualFold(t.Author, s.person.PersonID) {
		return false, nil
	}
	return s.invocation.RegisteredFor(t.Repository)
}

// has is whether the member is t's assignee.
func (s *session) has(t *branvil.TicketView) bool {
	return t.Assignee != nil && strings.EqualFold(t.Assignee.Name, s.person.PersonID)
}

func (s *session) ticketClaim(tickets *branvil.Agent, url string, ownerOnly bool) error {
	t, err := tickets.TicketView(s.ctx, url)
	if err != nil {
		return err
	}
	if s.command.Has("delivery-revision") {
		allowed, err := s.invocation.RegisteredFor(t.Repository)
		if err != nil {
			return err
		}
		if !allowed {
			return capability.Refusal("cli.member.delivery_registered")
		}
	}
	if t.Assignee != nil {
		if closes, err := s.closesOwn(t); err != nil {
			return err
		} else if closes {
			// Person IDs are lower case; an account keeps the case it was made with.
			return s.claimAs(strings.ToLower(t.Assignee.Name), "ticket", t.URL, true)
		}
	}
	if t.Assignee == nil && s.command.Name == "ticket update" || s.has(t) {
		if s.invocation == nil && t.Assignee != nil && (t.Interactive || t.InteractiveAncestor != nil) {
			s.interactiveWork = append(s.interactiveWork, t.URL)
		}
		return s.claimAs(s.person.PersonID, "ticket", t.URL, s.command.Has("delivery-revision"))
	}
	if t.Assignee != nil && s.invocation != nil && s.invocation.ChatSubject != nil {
		owner := t.Assignee.Name
		busy := ownerOnly
		if !busy {
			busy, err = s.unfinished(owner, "ticket", t.URL)
		}
		if err != nil {
			return err
		}
		if busy {
			return s.forward(owner, "ticket", t.URL, capability.Refusal("cli.member.work_owner", "url", url))
		}
	}
	if ownerOnly {
		return capability.Refusal("cli.member.work_owner", "url", url)
	}
	task, err := tickets.RefreshTicket(s.ctx, t.URL, branvil.RunHistory{})
	if err != nil || task == nil || task.MentionAt == nil {
		return err
	}

	records, err := observability.OpenRunStore(s.service.Workspace).MemberRecords(s.person.PersonID)
	if err != nil || runhistory.Mentions(s.person.PersonID, records).Processed(task) {
		return err
	}
	s.mentionAt = base.FormatRFC3339(*task.MentionAt)
	return s.claim("ticket_mention", task.URL)
}

func (s *session) pullClaim(code *branvil.Agent, url string, ownerOnly bool) ([2]string, error) {
	var work [2]string
	p, err := code.PullView(s.ctx, url)
	if err != nil {
		return work, err
	}
	author := strings.EqualFold(p.Author, s.person.PersonID)
	feedback := s.answersFeedback() && author && len(p.Unanswered) > 0
	if feedback {
		if err := s.requireProcedures(handling, fixing); err != nil {
			return work, err
		}
	}
	if s.holder == "" {
		return work, nil
	}
	if !author && !ownerOnly {
		return [2]string{"pull_request_review", p.URL}, s.claim("pull_request_review", p.URL)
	}
	refusal := capability.Refusal("cli.member.work_owner", "url", url)
	if !author && (s.invocation == nil || s.invocation.ChatSubject == nil) {
		return work, refusal
	}
	tickets, err := s.agent("ticket_service")
	if err != nil {
		return work, err
	}
	defer tickets.Close()
	kind, subject, err := execution.PullWork(s.ctx, code, tickets, p.URL, p.Author)
	if err != nil {
		return work, err
	}
	if !author {
		return work, s.forward(p.Author, kind, subject, refusal)
	}
	work = [2]string{kind, subject}
	if s.invocation == nil && p.Interactive {
		s.interactiveWork = append(s.interactiveWork, p.URL)
		for _, link := range p.Tickets {
			s.interactiveWork = append(s.interactiveWork, link.URL)
		}
	}
	// The author's patrol answers the feedback, except on interactive work.
	// Interactive replies and pushes can take the normal reservation after
	// reading the procedures. Chat still forwards to pending author work.
	if len(p.Unanswered) > 0 && !p.Interactive && (s.invocation != nil || !feedback) && !s.service.Boundary.Owns(s.holder, execution.Item(s.service.Workspace, s.person.PersonID, kind, subject)) {
		return work, s.forward(s.person.PersonID, kind, subject, capability.Refusal("cli.member.work_busy", "person", s.person.PersonID, "kind", kind, "url", subject))
	}
	if kind == "ticket" {
		return work, s.ticketClaim(tickets, subject, true)
	}
	return work, s.claim(work[0], work[1])
}

func (s *session) branchClaim(code *branvil.Agent, repo, branch string) ([2]string, error) {
	work := [2]string{"branch", repo + "@" + branch}
	branchErr := s.claim(work[0], work[1])
	if branchErr != nil && (s.invocation == nil || s.invocation.ChatSubject == nil) {
		return work, branchErr
	}
	pulls, err := code.OpenPullRequests(s.ctx, repo, branch)
	if err != nil {
		return work, err
	}
	if len(pulls) > 1 {
		return work, capability.Refusal("cli.member.work_ambiguous", "url", work[1])
	}
	if len(pulls) == 1 {
		work, err = s.pullClaim(code, pulls[0], true)
		if err != nil {
			return work, err
		}
		return work, branchErr
	}
	if url := code.BranchTicket(repo, branch); url != "" {
		tickets, err := s.agent("ticket_service")
		if err != nil {
			return work, err
		}
		defer tickets.Close()
		work = [2]string{"ticket", url}
		if err := s.ticketClaim(tickets, url, true); err != nil {
			return work, err
		}
	}
	return work, branchErr
}

func (s *session) answersFeedback() bool {
	switch s.command.Name {
	case "pr reply", "pr comment", "git push", "git publish":
		return true
	}
	return false
}

func (s *session) checkWrite(a *branvil.Agent) error {
	p := s.command
	url := p.Text("url")
	switch p.Name {
	case "ticket create":
		return s.requireProcedures(creating)
	case "pr review", "pr review-comment":
		if err := s.requireProcedures(reviewing); err != nil {
			return err
		}
	case "pr create":
		if p.Text("draft") == "true" {
			if err := s.requireProcedures(collecting); err != nil {
				return err
			}
		}
	case "pr reply", "pr comment":
		_, err := s.pullClaim(a, url, false)
		return err
	}
	if s.holder == "" {
		return nil
	}
	switch p.Name {
	case "ticket update", "ticket comment", "ticket reaction add":
		return s.ticketClaim(a, url, p.Name == "ticket update")
	case "pr create":
		repo, head := p.Text("repo"), p.Text("head")
		work, err := s.branchClaim(a, repo, head)
		if err != nil {
			return err
		}
		s.branchWork = work
	case "pr update", "pr reaction add", "pr review", "pr review-comment":
		if _, err := s.pullClaim(a, url, p.Name == "pr update"); err != nil {
			return err
		}
	default:
		return nil
	}
	if urls := p.List("issue-url"); len(urls) > 0 {
		tickets, err := s.agent("ticket_service")
		if err != nil {
			return err
		}
		defer tickets.Close()
		ticket, err := execution.AuthorTicket(s.ctx, tickets, s.person.PersonID, urls)
		if err != nil {
			return err
		}
		if ticket != "" {
			s.authorTicket = ticket
			return s.ticketClaim(tickets, ticket, true)
		}
	}
	if p.Name == "pr update" && s.changesPullLinks() {
		return s.claim("pull_request", url)
	}
	return nil
}
