package member

import (
	"io"
	"path/filepath"
	"slices"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/membergit"
)

// gitRoot is the member's private root of host repositories.
func (s *session) gitRoot() string {
	return filepath.Join(s.service.Workspace, ".guildbotics", "local", "member_git", s.person.PersonID)
}

// lazyAgent is the agent of kind, made once on first use and closed by
// close.
func (s *session) lazyAgent(kind string) (get func() (*branvil.Agent, error), close func()) {
	var agent *branvil.Agent
	var err error
	made := false
	return func() (*branvil.Agent, error) {
			if !made {
				agent, err = s.agent(kind)
				made = true
			}
			return agent, err
		}, func() {
			if agent != nil {
				agent.Close()
			}
		}
}

// gitWorkspace is the member's Git of this invocation; close returns the
// credentials it borrowed.
func (s *session) gitWorkspace() (*membergit.Workspace, func()) {
	code, closeCode := s.lazyAgent("code_hosting_service")
	tickets, closeTickets := s.lazyAgent("ticket_service")
	account := map[string]any{}
	for _, m := range s.people {
		if textAt(m, "person_id") == s.person.PersonID {
			account = objectAt(m, "account_info")
		}
	}
	name, email := textAt(account, "git_user"), textAt(account, "git_email")
	if name == "" {
		name = s.person.Name
	}
	if email == "" {
		email = s.person.PersonID + "@guildbotics.local"
	}
	w := &membergit.Workspace{
		HostRoot: s.gitRoot(), Area: base.WorkspaceArea(s.service.Workspace), Cwd: s.service.Workspace,
		Clones:    filepath.Join(s.service.Workspace, ".guildbotics", "local", "clones", s.person.PersonID),
		Processes: s.service.processes, Code: code, Tickets: tickets, Guard: s.guard,
		Name: name, Email: email, Language: s.language, Deadline: time.Now().Add(Timeout),
		RenderError: func(err error) string { return renderError(err, s.language, s.mask, false).ErrorText() },
	}
	if s.holder != "" {
		w.Claim = func(repo, branch string) ([2]string, error) {
			a, err := code()
			if err != nil {
				return [2]string{}, err
			}
			return s.branchClaim(a, repo, branch)
		}
	} else if s.answersFeedback() {
		// A ticket or PR run already owns its checkout. Check the actual
		// destination even if it differs from the prepared branch.
		w.BeforePush = func(repo, branch string) error {
			a, err := code()
			if err != nil {
				return err
			}
			urls, err := a.OpenPullRequests(s.ctx, repo, branch)
			if err != nil {
				return err
			}
			for _, url := range urls {
				if _, err := s.pullClaim(a, url, true); err != nil {
					return err
				}
			}
			return nil
		}
	}
	if s.service.Branvil != nil {
		w.Program = s.service.Branvil.GitProgram()
	}
	if inv := s.invocation; inv != nil {
		w.Cwd, w.Work = inv.Cwd, &[2]string{inv.WorkKind, inv.WorkIdentity}
	}
	return w, func() { closeCode(); closeTickets() }
}

func (s *session) git() (answer, error) {
	c := s.command
	w, done := s.gitWorkspace()
	defer done()
	switch c.Name {
	case "git show":
		code, err := w.Code()
		if err != nil {
			return answer{}, err
		}
		result, err := membergit.Show(s.ctx, w.Program, w.HostRoot, code, c.Text("repo"), c.List("path"), w.Deadline)
		return answer{payload: result}, err
	case "git prepare":
		return s.prepare(w)
	}
	if c.Text("workspace-mode") == "current" {
		return answer{}, capability.Refusal("cli.member.current_requires_exchange")
	}
	path, err := w.Resolve(c.Text("repo-path"))
	if err != nil {
		return answer{}, err
	}
	var result any
	switch c.Name {
	case "git commit":
		result, err = w.Commit(s.ctx, path, *s.body)
	case "git push":
		result, err = w.Push(s.ctx, path)
	default:
		result, err = w.Publish(s.ctx, path, *s.body)
	}
	return answer{payload: result}, err
}

func (s *session) prepare(w *membergit.Workspace) (answer, error) {
	c := s.command
	issue, pull, repo, branch := c.Text("issue-url"), c.Text("pr-url"), c.Text("repo"), c.Text("branch")
	switch {
	case pull != "" && repo != "":
		return answer{}, capability.Refusal("cli.member.prepare_repo_pr")
	case branch != "" && (pull != "" || issue != ""):
		return answer{}, capability.Refusal("cli.member.prepare_branch_anchor")
	case pull == "" && issue == "" && (repo == "" || branch == ""):
		return answer{}, capability.Refusal("capabilities.member_git.prepare_anchor")
	case w.Work == nil:
		return answer{}, capability.Refusal("capabilities.member_git.work_required")
	}
	mode := "branch"
	var start *string
	switch {
	case pull != "":
		code, err := w.Code()
		if err != nil {
			return answer{}, err
		}
		head, err := code.PullRequestHead(s.ctx, pull)
		if err != nil {
			return answer{}, err
		}
		repo, branch, mode = head.Repository, head.Branch, "pull_request_review"
	case issue != "":
		tickets, err := w.Tickets()
		if err != nil {
			return answer{}, err
		}
		ticket, err := tickets.TicketView(s.ctx, issue)
		if err != nil {
			return answer{}, err
		}
		if repo != "" && repo != ticket.Repository {
			return answer{}, capability.Refusal("cli.member.ticket_repository_mismatch", "url", issue, "repository", ticket.Repository, "requested", repo)
		}
		code, err := w.Code()
		if err != nil {
			return answer{}, err
		}
		base, err := code.TicketBase(s.ctx, ticket.Repository, ticket.Key)
		if err != nil {
			return answer{}, err
		}
		repo, branch, mode, start = ticket.Repository, "ticket/"+ticket.Key, "issue", &base
	}
	if w.Claim != nil {
		var work [2]string
		var err error
		if pull != "" {
			a, e := w.Code()
			if e != nil {
				return answer{}, e
			}
			work, err = s.pullClaim(a, pull, false)
		} else {
			work, err = w.Claim(repo, branch)
		}
		if err != nil {
			return answer{}, err
		}
		w.Work = &work
	}
	result, err := w.Prepare(s.ctx, repo, branch, start)
	if err != nil {
		return answer{}, err
	}
	result["issue_url"], result["pr_url"], result["mode"] = issue, pull, mode
	return answer{payload: result}, nil
}

// exchange answers a phase of an interactive client's current-workspace
// Git. A push is one command: its retries start nothing, and its lifecycle
// begins once the push itself does.
func (s *session) exchange(request protocol.MemberRequest, incoming io.Reader) Response {
	phase := *request.Phase
	if !slices.Contains([]string{"git commit", "git push", "git publish"}, s.command.Name) ||
		s.command.Text("workspace-mode") != "current" || s.invocation != nil {
		return Response{Result: renderError(capability.Refusal("cli.member.current_requires_exchange"), s.language, s.mask, false)}
	}
	// The client commits locally between exchanges. Keep the reservation
	// until its final phase, with bounded cleanup if the client disconnects.
	if id := textAt(request.Data, "operation_id"); id != "" && s.service.Boundary != nil {
		holder := "interactive/" + s.person.PersonID + "/" + id
		if phase == protocol.MemberRelease {
			s.service.Boundary.Release(holder)
			return Response{Result: protocol.MemberResult{Stdout: "{}\n"}}
		}
		s.holder = holder
		defer func() { s.holder = "" }()
		b := s.service.Boundary
		time.AfterFunc(Timeout, func() { b.Release(holder) })
	}
	recorded := phase == protocol.MemberPush || phase == protocol.MemberRecord && s.command.Name == "git commit"
	started := false
	begin := func() {
		if recorded && !started {
			started = true
			s.startInteractive(request)
		}
	}
	if phase == protocol.MemberRecord {
		begin()
	}
	response := func() Response {
		var data []byte
		if incoming != nil {
			var err error
			if data, err = io.ReadAll(incoming); err != nil {
				return Response{Result: renderError(err, s.language, s.mask, false)}
			}
		}
		w, done := s.gitWorkspace()
		defer done()
		payload, bundle, err := w.Exchange(s.ctx, phase, request.Data, data, begin)
		if err == nil && recorded {
			err = s.recordPush(payload)
		}
		if err != nil {
			return Response{Result: renderError(err, s.language, s.mask, false)}
		}
		stdout, err := base.CompactJSON(payload)
		if err != nil {
			return Response{Result: renderError(err, s.language, s.mask, false)}
		}
		result := protocol.MemberResult{Stdout: stdout}
		if len(bundle) > 0 {
			result.Metadata = map[string]any{"size": len(bundle)}
		}
		return Response{result, bundle}
	}()
	if started {
		status := "failed"
		if response.Result.ExitCode == 0 {
			status = "succeeded"
		}
		s.interactiveStatus(status)
	}
	return response
}

// recordPush records a push that reached the remote as the repository's
// activity.
func (s *session) recordPush(result map[string]any) error {
	if result["pushed"] != true {
		return nil
	}
	ref := ""
	if branch := textAt(result, "branch"); branch != "" {
		ref = "refs/heads/" + branch
	}
	commits := result["commits"]
	if commits == nil {
		commits = []any{}
	}
	return s.writes.Transaction(func(w *base.Writer) error {
		return s.recordEvent(w, "repository.push", map[string]any{"action": "push", "ref": ref, "commits": commits},
			map[string]string{"target.action": "push", "target.provider": "branvil"})
	})
}
