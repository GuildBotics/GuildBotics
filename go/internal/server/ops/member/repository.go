package member

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
)

// Marked unescapes backslash-escaped brackets before parsing inline links.
var attachmentLabelSyntax = strings.NewReplacer(
	"[", "&#91;", "]", "&#93;", "\\", "\\\\", "_", "\\_", "*", "\\*",
	"~", "\\~", "`", "\\`", "<", "\\<", "&", "\\&", "|", "\\|",
)

func (s *session) repository(request protocol.MemberRequest, incoming io.Reader) (answer, error) {
	p := s.command
	if p.Name == "task forward" || p.Name == "task pause" || p.Name == "task resume" {
		return s.controlWork()
	}
	if p.Name == "task complete" || p.Name == "task status" || p.Name == "checks await" {
		return s.control()
	}
	kind := "code_hosting_service"
	if strings.HasPrefix(p.Name, "ticket ") {
		kind = "ticket_service"
	}
	if p.Name == "ticket read" || p.Name == "pr read" || p.Name == "repo-info read" {
		resource := branvil.Resource(p.Text("resource"))
		switch resource {
		case branvil.Tickets, branvil.TicketComments, branvil.TicketAttachments, branvil.TrackerTickets:
			kind = "ticket_service"
		default:
			kind = "code_hosting_service"
		}
		var params jsontext.Value
		if raw := p.Text("params"); raw != "" {
			if _, err := base.ParseJSON([]byte(raw)); err != nil {
				return answer{}, capability.Refusal("cli.member.params_invalid")
			}
			params = jsontext.Value(raw)
		}
		agent, err := s.agent(kind)
		if err != nil {
			return answer{}, err
		}
		defer agent.Close()
		page, err := agent.Read(s.ctx, resource, p.Text("subject"), params, p.Text("continuation"))
		if err == nil {
			raw, encodeErr := base.EncodeJSON(page)
			switch {
			case encodeErr != nil:
				err = base.ErrServiceInvalidResult
			case len(raw) > branvil.MaxAgentPageBytes:
				err = base.ErrServiceResponseTooLarge
			}
		}
		return answer{payload: page, target: page.Target}, err
	}

	if p.Has("delivery-revision") && (s.invocation == nil || s.invocation.RegisteredFor == nil || s.holder == "") {
		return answer{}, capability.Refusal("cli.member.delivery_registered")
	}
	body := ""
	if s.body != nil {
		body = *s.body
	}
	var agent *branvil.Agent
	getAgent := func() (*branvil.Agent, error) {
		if !p.ReadOnly {
			if err := s.guard(); err != nil {
				return nil, err
			}
		}
		var err error
		agent, err = s.agent(kind)
		if err == nil && !p.ReadOnly {
			err = s.checkWrite(agent)
		}
		return agent, err
	}
	defer func() {
		if agent != nil {
			agent.Close()
		}
	}()
	writeURL := p.Text("url")
	reaction := base.SemanticReaction(p.Text("reaction"))
	switch p.Name {
	case "ticket create":
		title, err := editTitle(p.Text("title"))
		if err != nil {
			return answer{}, err
		}
		if !p.Flag("human-approved") && !s.takesUp() && (p.Text("lane") != "new" || p.Has("assignee")) {
			return answer{}, capability.Approval("cli.member.ticket_create")
		}
		assignee, err := s.assignee(p.Optional("assignee"))
		if err != nil {
			return answer{}, err
		}
		agent, err := getAgent()
		if err != nil {
			return answer{}, err
		}
		return written(agent.CreateTicket(s.ctx, p.Text("tracker"), branvil.NewTicket{
			Title: title, Body: body, Labels: clean(p.List("label")), Lane: p.Optional("lane"),
			Interactive: p.Flag("interactive"), Assignee: assignee, Parent: p.Optional("parent"), BlockedBy: clean(p.List("blocked-by")),
		}))
	case "ticket update":
		input, err := s.ticketUpdate()
		if err != nil {
			return answer{}, err
		}
		agent, err := getAgent()
		if err != nil {
			return answer{}, err
		}
		if err := s.approve(agent, &input.Patch); err != nil {
			return answer{}, err
		}
		return written(agent.UpdateTicket(s.ctx, writeURL, input))
	case "ticket comment", "ticket reaction add", "ticket attachment upload", "ticket attachment download":
		agent, err := getAgent()
		if err != nil {
			return answer{}, err
		}
		switch p.Name {
		case "ticket comment":
			if p.Has("delivery-revision") {
				return written(agent.DeliverTicket(s.ctx, writeURL, body, uint64(p.Integer("delivery-revision"))))
			}
			return written(agent.CommentTicket(s.ctx, writeURL, body, nil))
		case "ticket reaction add":
			return plain(agent.ReactTicket(s.ctx, writeURL, p.Text("comment-id"), reaction))
		case "ticket attachment upload":
			if incoming == nil {
				return answer{}, capability.Refusal("cli.member.attachment_upload_read")
			}
			data, err := io.ReadAll(io.LimitReader(incoming, protocol.MaxMemberAttachment+1))
			if err != nil {
				return answer{}, capability.Refusal("cli.member.attachment_upload_read")
			}
			if len(data) > protocol.MaxMemberAttachment {
				return answer{}, capability.Refusal("cli.member.attachment_upload_size")
			}
			var name *string
			if value, ok := request.Data["attachment_name"].(string); ok {
				name = &value
			}
			view, err := agent.UploadAttachment(s.ctx, p.Text("repo"), name, data)
			if err != nil {
				return answer{}, err
			}
			markdown := "[" + attachmentLabelSyntax.Replace(view.Name) + "](" + view.URL + ")"
			if strings.HasPrefix(view.MediaType, "image/") {
				markdown = "!" + markdown
			}
			result := answer{payload: struct {
				*branvil.AttachmentView
				Markdown string `json:"markdown"`
			}{view, markdown}}
			if p.Text("format") == "markdown" {
				result.text = &markdown
			}
			return result, nil
		default:
			download, err := agent.Attachment(s.ctx, writeURL, p.Text("id"), protocol.MaxMemberAttachment)
			if err != nil {
				return answer{}, err
			}
			return downloaded(download, p.Text("dest"), []string{download.Metadata.Name, download.Metadata.ID}), nil
		}
	case "pr create", "pr update":
		return s.pullWrite(getAgent)
	case "pr comment", "pr review", "pr review-comment", "pr reply", "pr reaction add", "pr artifact download", "pr attachment download", "checks retry":
		var inline branvil.NewInline
		if p.Name == "pr review-comment" {
			var err error
			inline, err = reviewLocation(p, body)
			if err != nil {
				return answer{}, err
			}
		}
		if p.Name == "pr artifact download" && strings.TrimSpace(p.Text("name")) == "" {
			return answer{}, capability.Refusal("cli.member.artifact_name_required")
		}
		agent, err := getAgent()
		if err != nil {
			return answer{}, err
		}
		switch p.Name {
		case "pr comment":
			return written(agent.CommentPull(s.ctx, writeURL, body, nil))
		case "pr review":
			return written(agent.Review(s.ctx, writeURL, branvil.NewReview{Verdict: p.Text("event"), Body: body, Commit: p.Text("head")}))
		case "pr review-comment":
			return written(agent.ReviewComment(s.ctx, writeURL, inline))
		case "pr reply":
			return written(agent.Reply(s.ctx, writeURL, p.Text("reply-target-id"), body))
		case "pr reaction add":
			return plain(agent.ReactPull(s.ctx, writeURL, p.Text("comment-id"), reaction))
		case "pr artifact download":
			download, err := agent.Artifact(s.ctx, writeURL, strings.TrimSpace(p.Text("name")), capability.MaxArtifactBytes)
			if err != nil {
				return answer{}, err
			}
			return downloaded(download, p.Text("dest"), []string{}), nil
		case "pr attachment download":
			download, err := agent.PullAttachment(s.ctx, writeURL, p.Text("id"), protocol.MaxMemberAttachment)
			if err != nil {
				return answer{}, err
			}
			return downloaded(download, p.Text("dest"), []string{download.Metadata.Name, download.Metadata.ID}), nil
		default:
			url, err := agent.RetryJob(s.ctx, p.Text("job-url"), branvil.RunnerSelection{Runner: p.Optional("runner"), ExcludeRunners: p.List("exclude-runner")})
			return answer{payload: map[string]any{"url": url}}, err
		}
	default:
		return answer{}, capability.Refusal("cli.member.unknown_command")
	}
}

func plain(v any, err error) (answer, error) { return answer{payload: v}, err }
func written[T any](write branvil.Written[T], err error) (answer, error) {
	return answer{payload: write.View, target: &write.Target}, err
}

func downloaded[T any](file branvil.Download[T], dest string, attachment []string) answer {
	return answer{payload: file.Metadata, download: file.Content, metadata: map[string]any{
		"download": map[string]any{"destination": dest, "attachment": attachment},
	}}
}

func clean(items []string) []string {
	var trimmed []string
	for _, item := range items {
		if item = strings.TrimSpace(item); item != "" {
			trimmed = append(trimmed, item)
		}
	}
	return trimmed
}

func editTitle(value string) (string, error) {
	title := strings.TrimSpace(value)
	if title == "" || strings.ContainsAny(value, "\r\n") {
		return "", capability.Refusal("cli.member.title_invalid")
	}
	return title, nil
}

func optionalTitle(value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	title, err := editTitle(*value)
	return &title, err
}

func (s *session) assignee(id *string) (*string, error) {
	if id == nil {
		return nil, nil
	}
	if err := s.checkAgentActive(*id); err != nil {
		return nil, err
	}
	for _, person := range s.people {
		if textAt(person, "person_id") == *id {
			if textAt(person, "person_type") == "agent" {
				return id, nil
			}
			if s.service.Branvil != nil && textAt(person, "person_type") == "human" {
				var err error
				name, err := s.service.Branvil.OwnerName()
				if err == nil && name != "" {
					return &name, nil
				}
			}
		}
	}
	return nil, capability.Refusal("cli.member.ticket_assignee", "person", *id)
}

// takesUp is whether the command puts a ticket on the member's own list.
func (s *session) takesUp() bool {
	return s.command.Text("lane") == "ready" && s.command.Text("assignee") == s.person.PersonID
}

// approve refuses what a person decides about the ticket as it is. Without
// approval a member takes up an unassigned New or Ready ticket and closes
// their own, and patch changes only the ticket that was checked.
func (s *session) approve(agent *branvil.Agent, patch *branvil.TicketPatch) error {
	p := s.command
	if p.Flag("human-approved") || !p.Has("lane") && !p.Has("state") {
		return nil
	}
	t, err := agent.TicketView(s.ctx, p.Text("url"))
	switch {
	case err != nil:
		return err
	case p.Has("lane") && (t.Lane != "new" && t.Lane != "ready" || t.Assignee != nil):
		return capability.Approval("cli.member.ticket_assignment_lane")
	// The code host closes a repair ticket once the checks pass.
	case p.Has("state") && (t.Repair || !s.has(t)):
		return capability.Approval("cli.member.ticket_state")
	}
	patch.Revision = &t.Revision
	return nil
}

func (s *session) ticketUpdate() (branvil.AgentTicketUpdate, error) {
	var update branvil.AgentTicketUpdate
	p := s.command
	lane := p.Text("lane")
	if s.invocation != nil && lane != "ready" && (p.Has("assignee") || p.Has("lane")) {
		return update, capability.Refusal("cli.member.ticket_update_interactive_only")
	}
	if p.Has("before") && p.Has("after") {
		return update, capability.Refusal("cli.member.ticket_order_conflict")
	}
	if s.invocation != nil && (p.Has("before") || p.Has("after")) {
		return update, capability.Refusal("cli.member.ticket_order_workflow")
	}
	if p.Has("state-reason") && p.Text("state") != "closed" {
		return update, capability.Refusal("cli.member.state_reason")
	}
	title, err := optionalTitle(p.Optional("title"))
	if err != nil {
		return update, err
	}
	if !p.Flag("human-approved") {
		switch {
		case (p.Has("assignee") || p.Has("lane")) && !s.takesUp():
			return update, capability.Approval("cli.member.ticket_assignment_lane")
		case p.Has("before") || p.Has("after"):
			return update, capability.Approval("cli.member.ticket_order")
		case p.Has("interactive"):
			return update, capability.Approval("cli.member.ticket_interactive")
		case p.Has("state") && p.Text("state") != "closed":
			return update, capability.Approval("cli.member.ticket_state")
		}
	}
	assignee, err := s.assignee(p.Optional("assignee"))
	if err != nil {
		return update, err
	}
	var interactive *bool
	if p.Has("interactive") {
		value := p.Flag("interactive")
		interactive = &value
	}
	update = branvil.AgentTicketUpdate{
		Assignee: assignee, Lane: lane, Before: p.Text("before"), After: p.Text("after"),
		Patch: branvil.TicketPatch{
			Title: title, Body: s.body, State: p.Optional("state"), Interactive: interactive,
			StateReason: base.Maybe[string]{Set: p.Has("state-reason"), Value: p.Optional("state-reason")},
			Parent:      base.Maybe[string]{Set: p.Has("parent"), Value: p.Optional("parent")},
			AddLabels:   clean(p.List("add-label")), RemoveLabels: clean(p.List("remove-label")),
			AddBlockedBy: clean(p.List("add-blocked-by")), RemoveBlockedBy: clean(p.List("remove-blocked-by")),
		},
	}
	if s.invocation != nil && (s.invocation.WorkKind == "ticket" || s.invocation.WorkKind == "ticket_mention") {
		update.CurrentTicket = &s.invocation.WorkIdentity
	}
	q := update.Patch
	if q.Title == nil && q.Body == nil && q.State == nil && !q.Parent.Set && q.Interactive == nil &&
		update.Assignee == nil && lane == "" && update.Before == "" && update.After == "" &&
		len(q.AddLabels)+len(q.RemoveLabels)+len(q.AddBlockedBy)+len(q.RemoveBlockedBy) == 0 {
		return update, capability.Refusal("cli.member.ticket_update_empty")
	}
	return update, nil
}

func (s *session) changesPullLinks() bool {
	return len(s.command.List("issue-url")) != 0 || s.command.Flag("drop-issue-links")
}

func (s *session) pullWrite(acquire func() (*branvil.Agent, error)) (answer, error) {
	p := s.command
	urls := p.List("issue-url")
	switch {
	case p.Flag("closes-issue") && len(urls) == 0:
		return answer{}, capability.Refusal("cli.member.ticket_links_required")
	case p.Flag("drop-issue-links") && len(urls) > 0:
		return answer{}, capability.Refusal("cli.member.ticket_links_exclusive")
	}
	links := make([]branvil.LinkInput, 0, len(urls))
	for _, url := range urls {
		if strings.TrimSpace(url) == "" {
			return answer{}, capability.Refusal("cli.member.ticket_links_invalid")
		}
		links = append(links, branvil.LinkInput{URL: url, Closes: p.Flag("closes-issue")})
	}
	body, public, err := s.pullBodies()
	if err != nil {
		return answer{}, err
	}
	title, err := optionalTitle(p.Optional("title"))
	if err != nil {
		return answer{}, err
	}
	if p.Name == "pr create" {
		agent, err := acquire()
		if err != nil {
			return answer{}, err
		}
		text := ""
		if body != nil {
			text = *body
		}
		result, err := agent.CreatePull(s.ctx, p.Text("repo"), branvil.NewPull{
			Head: p.Text("head"), Base: p.Text("base"), Title: *title, Body: text, PublicText: public, Draft: p.Text("draft") == "true", Tickets: links,
		})
		if err != nil {
			return answer{}, err
		}
		if result.Created && s.holder != "" && s.invocation != nil {
			// Existing tickets were reserved before creation. A new pull URL
			// is only known now. Keep the original branch until run settlement.
			work := [2]string{"ticket", s.authorTicket}
			if s.authorTicket == "" {
				work = [2]string{"pull_request", result.View.URL}
				if _, ok := s.service.Boundary.Claim(s.holder, execution.Item(s.service.Workspace, s.person.PersonID, work[0], work[1])); !ok {
					return answer{}, capability.Refusal("cli.member.work_busy", "person", s.person.PersonID, "kind", work[0], "url", work[1])
				}
			}
			w, done := s.gitWorkspace()
			defer done()
			if err = w.BindBranch(result.View.Repository, result.View.Head, s.branchWork, work); err != nil {
				return answer{}, err
			}
			if s.invocation.ChatSubject != nil {
				s.service.Boundary.Handoff(s.holder, work)
			}
		}
		return answer{payload: struct {
			*branvil.PullView
			Created bool `json:"created"`
		}{result.View, result.Created}, target: &result.Target}, nil
	}
	var patchLinks *[]branvil.LinkInput
	if s.changesPullLinks() {
		patchLinks = &links
	}
	if body == nil && title == nil && public == nil && patchLinks == nil {
		return answer{}, capability.Refusal("cli.member.pr_update_empty")
	}
	agent, err := acquire()
	if err != nil {
		return answer{}, err
	}
	return written(agent.UpdatePull(s.ctx, p.Text("url"), branvil.AgentPullUpdate{Title: title, Body: body, PublicText: public, Tickets: patchLinks}))
}

func (s *session) pullBodies() (*string, *branvil.PublicPullText, error) {
	var content struct {
		Body   *string `json:"body"`
		Public *string `json:"public_body"`
	}
	content.Body = s.body
	if s.command.Flag("content-json") {
		content.Body = nil
		if s.body == nil || !strings.HasPrefix(strings.TrimSpace(*s.body), "{") ||
			json.Unmarshal([]byte(*s.body), &content, json.RejectUnknownMembers(true)) != nil {
			return nil, nil, capability.Refusal("cli.member.public_content_json")
		}
	}
	title := s.command.Optional("public-title")
	if (title == nil) != (content.Public == nil) {
		return nil, nil, capability.Refusal("cli.member.public_content_pair")
	}
	if title == nil {
		return content.Body, nil, nil
	}
	cleaned, err := editTitle(*title)
	return content.Body, &branvil.PublicPullText{Title: cleaned, Body: *content.Public}, err
}

func reviewLocation(p capability.Command, body string) (branvil.NewInline, error) {
	var request branvil.NewInline
	switch {
	case strings.TrimSpace(p.Text("path")) == "":
		return request, capability.Refusal("cli.member.review_path")
	case p.Has("start-line") != p.Has("start-side"):
		return request, capability.Refusal("cli.member.review_range")
	case p.Has("start-side") && p.Text("start-side") != p.Text("side"):
		return request, capability.Refusal("cli.member.review_range_side")
	case p.Integer("start-line") > p.Integer("line"):
		return request, capability.Refusal("cli.member.review_range_order")
	}
	var start *uint64
	if p.Has("start-line") {
		n := uint64(p.Integer("start-line"))
		start = &n
	}
	return branvil.NewInline{Body: body, Commit: p.Text("head"), Path: p.Text("path"), Line: uint64(p.Integer("line")), Side: p.Text("side"), StartLine: start, StartSide: p.Optional("start-side")}, nil
}
