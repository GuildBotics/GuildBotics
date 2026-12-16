package member

import (
	"crypto/rand"
	"errors"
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
	person := s.person.PersonID
	key := execution.Item(s.service.Workspace, person, kind, url)
	b := s.service.Boundary
	fresh, ok := b.Claim(s.holder, key)
	busy := capability.Refusal("cli.member.work_busy", "person", person, "kind", kind, "url", url)
	if !ok {
		return busy
	}
	if kind == "branch" {
		return nil
	}
	records, err := observability.OpenRunStore(s.service.Workspace).MemberRecords(person)
	if err == nil && runhistory.Read(person, records).Unfinished(kind, url, s.service.Now()) {
		err = busy
	}
	if err != nil && fresh {
		b.Drop(s.holder, key)
	}
	return err
}

func (s *session) ticketClaim(tickets *branvil.Agent, url string, ownerOnly bool) error {
	t, err := tickets.TicketView(s.ctx, url)
	if err != nil {
		return err
	}
	if t.Assignee != nil && strings.EqualFold(t.Assignee.Name, s.person.PersonID) {
		return s.claim("ticket", t.URL)
	}
	if ownerOnly {
		return capability.Refusal("cli.member.work_owner", "url", url)
	}
	task, err := tickets.RefreshTicket(s.ctx, t.URL, branvil.RunHistory{})
	if err != nil || task == nil || task.MentionAt == nil {
		return err
	}
	return s.mentionClaim(task)
}

func (s *session) mentionClaim(task *branvil.Task) error {
	records, err := observability.OpenRunStore(s.service.Workspace).MemberRecords(s.person.PersonID)
	if err != nil || runhistory.Mentions(s.person.PersonID, records).Processed(task) {
		return err
	}
	s.mentionAt = base.FormatRFC3339(*task.MentionAt)
	return s.claim("ticket_mention", task.URL)
}

func workError(err error, url string) error {
	if errors.Is(err, execution.ErrAmbiguous) {
		return capability.Refusal("cli.member.work_ambiguous", "url", url)
	}
	return err
}

func (s *session) pullClaim(code *branvil.Agent, url string, ownerOnly bool) ([2]string, error) {
	var work [2]string
	p, err := code.PullView(s.ctx, url)
	if err != nil {
		return work, err
	}
	if !strings.EqualFold(p.Author, s.person.PersonID) {
		if ownerOnly {
			return work, capability.Refusal("cli.member.work_owner", "url", url)
		}
		work = [2]string{"pull_request_review", p.URL}
		if s.command.Name == "pr comment" || s.command.Name == "pr reaction add" {
			at, review, err := code.PullMention(s.ctx, p, s.command.Text("comment-id"))
			if err != nil {
				return work, err
			}
			if !review && at != nil {
				return work, s.mentionClaim(&branvil.Task{URL: p.URL, MentionAt: at})
			}
		}
	} else {
		tickets, err := s.agent("ticket_service")
		if err != nil {
			return work, err
		}
		defer tickets.Close()
		kind, subject, err := execution.PullWork(s.ctx, code, tickets, p.URL, p.Author)
		if err != nil {
			return work, workError(err, url)
		}
		work = [2]string{kind, subject}
		if len(p.Unanswered) > 0 && !s.service.Boundary.Owns(s.holder, execution.Item(s.service.Workspace, s.person.PersonID, kind, subject)) {
			return work, capability.Refusal("cli.member.work_busy", "person", s.person.PersonID, "kind", kind, "url", subject)
		}
	}
	return work, s.claim(work[0], work[1])
}

func (s *session) branchClaim(code *branvil.Agent, repo, branch string) ([2]string, error) {
	work := [2]string{"branch", repo + "@" + branch}
	if err := s.claim(work[0], work[1]); err != nil {
		return work, err
	}
	pulls, err := code.OpenPullRequests(s.ctx, repo, branch)
	if err != nil {
		return work, err
	}
	if len(pulls) > 1 {
		return work, workError(execution.ErrAmbiguous, work[1])
	}
	if len(pulls) == 1 {
		return s.pullClaim(code, pulls[0], true)
	}
	if url := code.BranchTicket(repo, branch); url != "" {
		tickets, err := s.agent("ticket_service")
		if err != nil {
			return work, err
		}
		defer tickets.Close()
		return [2]string{"ticket", url}, s.ticketClaim(tickets, url, true)
	}
	return work, nil
}

func (s *session) claimWrite(a *branvil.Agent) error {
	p := s.command
	url := p.Text("url")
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
		url = repo + "@" + head
	case "pr update", "pr comment", "pr reaction add", "pr reply", "pr review", "pr review-comment":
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
			return workError(err, url)
		}
		if ticket != "" {
			s.authorTicket = ticket
			return s.claim("ticket", ticket)
		}
	}
	return nil
}
