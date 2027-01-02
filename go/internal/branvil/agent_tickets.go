package branvil

import (
	"context"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
)

func (a *Agent) TicketView(ctx context.Context, url string) (*TicketView, error) {
	repo, key, err := a.item(url, "tickets")
	if err != nil {
		return nil, err
	}
	return agentCall(ctx, a, "tickets_get_ticket", func(c *caller) (*TicketView, error) {
		return a.app.getTicket(c, repo, key)
	})
}

func agentTicketWrite[T any](ctx context.Context, a *Agent, url, operation string, fn func(*caller, string, string) (T, error)) (T, error) {
	var zero T
	repo, key, err := a.item(url, "tickets")
	if err != nil {
		return zero, err
	}
	if err := a.CheckPush(repo); err != nil {
		return zero, err
	}
	return agentCall(ctx, a, operation, func(c *caller) (T, error) { return fn(c, repo, key) })
}

func (a *Agent) CommentTicket(ctx context.Context, url, body string, status *base.WorkflowStatus) (Written[*CommentView], error) {
	return a.commentTicket(ctx, url, agentComment(body, status))
}

func (a *Agent) DeliverTicket(ctx context.Context, url, body string, revision uint64) (Written[*CommentView], error) {
	input := agentComment(body, nil)
	input.deliveryRevision = &revision
	return a.commentTicket(ctx, url, input)
}

func (a *Agent) commentTicket(ctx context.Context, url string, input NewComment) (Written[*CommentView], error) {
	return agentTicketWrite(ctx, a, url, "tickets_add_comment", func(c *caller, repo, key string) (Written[*CommentView], error) {
		v, err := a.app.getTicket(c, repo, key)
		if err != nil {
			return Written[*CommentView]{}, agentError(err, "tickets_get_ticket")
		}
		comment, err := a.app.addComment(c, repo, key, input)
		return Written[*CommentView]{View: comment, Target: ticketTargetOf(v)}, err
	})
}

func (a *Agent) CreateTicket(ctx context.Context, tracker string, input NewTicket) (Written[*TicketView], error) {
	if err := agentRepo(tracker); err != nil {
		return Written[*TicketView]{}, err
	}
	if err := a.CheckPush(tracker); err != nil {
		return Written[*TicketView]{}, err
	}
	links := slices.Clone(input.BlockedBy)
	if input.Parent != nil {
		links = append(links, *input.Parent)
	}
	if err := a.related(links); err != nil {
		return Written[*TicketView]{}, err
	}
	input.UpstreamIssue = nil
	return agentCall(ctx, a, "tickets_create_ticket", func(c *caller) (Written[*TicketView], error) {
		v, err := a.app.createTicket(c, tracker, input)
		if err != nil {
			return Written[*TicketView]{}, err
		}
		return Written[*TicketView]{View: v, Target: ticketTargetOf(v)}, nil
	})
}

type AgentTicketUpdate struct {
	Patch         TicketPatch
	Assignee      *string
	Lane          string
	CurrentTicket *string
	// Before and After are ticket URLs, and at most one may be set.
	Before, After string
}

func (a *Agent) UpdateTicket(ctx context.Context, url string, input AgentTicketUpdate) (Written[*TicketView], error) {
	return agentTicketWrite(ctx, a, url, "tickets_update_ticket", func(c *caller, repo, key string) (Written[*TicketView], error) {
		var out Written[*TicketView]
		p := input.Patch
		p.UpstreamIssue = base.Maybe[string]{}
		links := append(slices.Clone(p.AddBlockedBy), p.RemoveBlockedBy...)
		if p.Parent.Value != nil {
			if *p.Parent.Value == "" {
				p.Parent.Value = nil
			} else {
				links = append(links, *p.Parent.Value)
			}
		}
		if err := a.related(links); err != nil {
			return out, err
		}
		if p.State == nil {
			p.StateReason = base.Maybe[string]{}
		}
		placement, err := a.agentPlacement(c, repo, key, input)
		if err != nil {
			return out, err
		}
		if input.Lane == "ready" {
			p.ready = &readyUpdate{assignee: input.Assignee, currentTicket: input.CurrentTicket, placement: placement}
		} else if input.Lane != "" && input.Lane != "in_progress" {
			return out, base.ErrServiceInvalidParameters
		}
		updated, err := a.app.updateTicket(c, repo, key, p)
		if err != nil {
			return out, err
		}
		v := updated.Ticket
		if input.Lane != "ready" {
			if placement != nil {
				v, err = a.app.putOnBoard(c, repo, key, *placement)
				if err != nil {
					return out, agentError(err, "tickets_put_on_board")
				}
			}
			if input.Assignee != nil {
				v, err = a.app.setAssignee(c, repo, key, input.Assignee)
				if err != nil {
					return out, agentError(err, "tickets_set_assignee")
				}
			}
			if placement == nil && input.Lane != "" {
				v, err = a.app.putOnBoard(c, repo, key, Placement{Lane: input.Lane})
				if err != nil {
					return out, agentError(err, "tickets_put_on_board")
				}
			}
		}
		target := ticketTargetOf(v)
		target.Closed = updated.StateChanged && v.State == "closed"
		return Written[*TicketView]{View: v, Target: target}, nil
	})
}

func (a *Agent) agentPlacement(c *caller, repo, key string, input AgentTicketUpdate) (*Placement, error) {
	if input.Before == "" && input.After == "" {
		return nil, nil
	}
	badPlacement := base.ServiceDiagnostic(base.ServiceFailure, "integrations.resources.ticket_placement", nil)
	if input.Before != "" && input.After != "" {
		return nil, badPlacement
	}
	url := input.Before
	if url == "" {
		url = input.After
	}
	other, anchor, err := a.item(url, "tickets")
	if err != nil {
		return nil, err
	}
	if err := a.CheckPush(other); err != nil {
		return nil, err
	}
	v, err := a.app.getTicket(c, repo, key)
	if err != nil {
		return nil, err
	}
	w, err := a.app.getTicket(c, other, anchor)
	if err != nil {
		return nil, err
	}
	if repo != other || key == anchor || !a.onBoard(v) || !a.onBoard(w) || v.Lane != w.Lane || input.Lane != "" && input.Lane != v.Lane {
		return nil, badPlacement
	}
	ref := other + "#" + anchor
	p := &Placement{Lane: v.Lane}
	if input.Before != "" {
		p.Before = &ref
	} else {
		p.After = &ref
	}
	return p, nil
}

func (a *Agent) onBoard(ticket *TicketView) bool {
	workspace, _, ok := strings.Cut(ticket.Repository, "/")
	return ok && strings.EqualFold(workspace, a.workspace)
}

func (a *Agent) MoveTicket(ctx context.Context, url, lane string) (bool, error) {
	return agentTicketWrite(ctx, a, url, "tickets_put_on_board", func(c *caller, repo, key string) (bool, error) {
		if lane != "ready" && lane != "in_progress" {
			return false, base.ErrServiceInvalidParameters
		}
		_, err := a.app.putOnBoard(c, repo, key, Placement{Lane: lane})
		return err == nil, err
	})
}

func (a *Agent) ReactTicket(ctx context.Context, url, id string, reaction base.SemanticReaction) (*ReactionAdded, error) {
	return agentTicketWrite(ctx, a, url, "tickets_react", func(c *caller, repo, key string) (*ReactionAdded, error) {
		_, err := a.app.react(c, repo, key, NewReaction{TargetID: id, Reaction: string(reaction)}, true)
		if err != nil {
			return nil, err
		}
		return &ReactionAdded{ID: id, Reaction: string(reaction)}, nil
	})
}

type Download[T any] struct {
	Metadata T
	Content  []byte
}

type AgentAttachment struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	MediaType    string   `json:"media_type"`
	Size         uint64   `json:"size"`
	ReferencedBy []string `json:"referenced_by"`
}

func (a *Agent) Attachment(ctx context.Context, url, id string, limit int) (Download[AgentAttachment], error) {
	repo, key, err := a.item(url, "tickets")
	if err != nil {
		return Download[AgentAttachment]{}, err
	}
	return agentAttachment(ctx, a, url, id, limit, "attachments_of_ticket", func(c *caller, page *pageReq) (Page[ReferencedAttachment], error) {
		return a.app.ticketAttachments(c, repo, key, page)
	})
}

func (a *Agent) PullAttachment(ctx context.Context, url, id string, limit int) (Download[AgentAttachment], error) {
	repo, number, err := a.pullItem(url)
	if err != nil {
		return Download[AgentAttachment]{}, err
	}
	return agentAttachment(ctx, a, url, id, limit, "attachments_of_pull", func(c *caller, page *pageReq) (Page[ReferencedAttachment], error) {
		return a.app.pullAttachments(c, repo, number, page)
	})
}

// agentAttachment downloads an attachment the item at url refers to: one of
// those load lists.
func agentAttachment(ctx context.Context, a *Agent, url, id string, limit int, operation string,
	load func(*caller, *pageReq) (Page[ReferencedAttachment], error)) (Download[AgentAttachment], error) {
	return agentCall(ctx, a, operation, func(c *caller) (Download[AgentAttachment], error) {
		var out Download[AgentAttachment]
		items, err := agentPages(a, c, "attachment:"+url, func(page *pageReq) (Page[ReferencedAttachment], error) { return load(c, page) })
		if err != nil {
			return out, err
		}
		for _, item := range items {
			if item.ID != id {
				continue
			}
			if limit < 0 || item.Size > uint64(limit) {
				return out, base.AttachmentTooLargeError(item.Name, limit)
			}
			_, content, err := a.app.attachment(c, item.repo, id)
			if err != nil {
				return out, agentError(err, "attachments_get")
			}
			if len(content) > limit {
				return out, base.AttachmentTooLargeError(item.Name, limit)
			}
			meta := AgentAttachment{item.ID, item.Name, item.MediaType, item.Size, item.ReferencedBy}
			return Download[AgentAttachment]{Metadata: meta, Content: content}, nil
		}
		return out, base.AttachmentMissingError(url, id)
	})
}

func (a *Agent) UploadAttachment(ctx context.Context, repo string, name *string, content []byte) (*AttachmentView, error) {
	if err := agentRepo(repo); err != nil {
		return nil, err
	}
	if err := a.CheckPush(repo); err != nil {
		return nil, err
	}
	return agentCall(ctx, a, "attachments_upload", func(c *caller) (*AttachmentView, error) {
		return a.app.uploadAttachment(c, repo, name, content)
	})
}

func (a *Agent) BranchTicket(repo, branch string) string {
	key, ok := strings.CutPrefix(branch, "ticket/")
	if !ok || !canonicalAgentNumber(key) {
		return ""
	}
	return itemURL(a.app.BaseURL, repo, "tickets", key)
}
