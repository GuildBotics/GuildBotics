package branvil

import (
	"context"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

func (a *Agent) pullItem(url string) (string, uint64, error) {
	repo, key, err := a.item(url, "pulls")
	n, _ := strconv.ParseUint(key, 10, 64)
	return repo, n, err
}

func (a *Agent) PullView(ctx context.Context, url string) (*PullView, error) {
	repo, number, err := a.pullItem(url)
	if err != nil {
		return nil, err
	}
	return agentCall(ctx, a, "pulls_get", func(c *caller) (*PullView, error) {
		return a.app.getPull(ctx, c, repo, number)
	})
}

func agentPullWrite[T any](ctx context.Context, a *Agent, url, operation string, fn func(*caller, string, uint64) (T, error)) (T, error) {
	var zero T
	repo, number, err := a.pullItem(url)
	if err != nil {
		return zero, err
	}
	if err := a.CheckPush(repo); err != nil {
		return zero, err
	}
	return agentCall(ctx, a, operation, func(c *caller) (T, error) { return fn(c, repo, number) })
}

func agentPullRemark[T any](ctx context.Context, a *Agent, url, operation string, fn func(*caller, string, uint64) (T, error)) (Written[T], error) {
	return agentPullWrite(ctx, a, url, operation, func(c *caller, repo string, number uint64) (Written[T], error) {
		p, err := a.app.getPull(ctx, c, repo, number)
		if err != nil {
			return Written[T]{}, agentError(err, "pulls_get")
		}
		view, err := fn(c, repo, number)
		return Written[T]{View: view, Target: pullTargetOf(p)}, err
	})
}

func (a *Agent) CommentPull(ctx context.Context, url, body string, status *base.WorkflowStatus) (Written[*CommentView], error) {
	return agentPullRemark(ctx, a, url, "pulls_add_comment", func(c *caller, repo string, n uint64) (*CommentView, error) {
		return a.app.addPullComment(c, repo, n, agentComment(body, status))
	})
}

func (a *Agent) Review(ctx context.Context, url string, input NewReview) (Written[*ReviewSubmitted], error) {
	input.Body = strings.TrimRightFunc(input.Body, unicode.IsSpace)
	return agentPullRemark(ctx, a, url, "pulls_review", func(c *caller, repo string, n uint64) (*ReviewSubmitted, error) {
		return a.app.reviewPull(ctx, c, repo, n, input)
	})
}

func (a *Agent) ReviewComment(ctx context.Context, url string, input NewInline) (Written[*ThreadCommentView], error) {
	input.Body = strings.TrimRightFunc(input.Body, unicode.IsSpace)
	if input.StartSide == nil || input.StartLine == nil {
		input.StartSide, input.StartLine = nil, nil
	}
	return agentPullRemark(ctx, a, url, "pulls_inline_comment", func(c *caller, repo string, n uint64) (*ThreadCommentView, error) {
		return a.app.inlineComment(ctx, c, repo, n, input)
	})
}

func (a *Agent) Reply(ctx context.Context, url, id, body string) (Written[*ThreadCommentView], error) {
	return agentPullRemark(ctx, a, url, "pulls_reply", func(c *caller, repo string, n uint64) (*ThreadCommentView, error) {
		return a.app.replyThread(c, repo, n, id, NewReply{Body: strings.TrimRightFunc(body, unicode.IsSpace)})
	})
}

func (a *Agent) ReactPull(ctx context.Context, url, id string, reaction base.SemanticReaction) (*ReactionAdded, error) {
	return agentPullWrite(ctx, a, url, "pulls_react", func(c *caller, repo string, n uint64) (*ReactionAdded, error) {
		_, err := a.app.reactPull(c, repo, n, NewReaction{TargetID: id, Reaction: string(reaction)}, true)
		if err != nil {
			return nil, err
		}
		return &ReactionAdded{ID: id, Reaction: string(reaction)}, nil
	})
}

func (a *Agent) LinkedTickets(ctx context.Context, url string) ([]LinkView, error) {
	p, err := a.PullView(ctx, url)
	if err != nil {
		return nil, err
	}
	return a.LocalTicketLinks(p), nil
}

// LocalTicketLinks excludes external references from work and completion decisions.
func (a *Agent) LocalTicketLinks(p *PullView) []LinkView {
	var links []LinkView
	for _, link := range p.Tickets {
		if _, _, ok := parseItemURL(a.app.BaseURL, link.URL, "tickets"); ok {
			links = append(links, link)
		}
	}
	return links
}

// RepairMerged reports whether pull reached the branch that the repair ticket
// restores and no failure reported on the ticket includes the merge.
func (a *Agent) RepairMerged(ctx context.Context, pull *PullView, ticket string) (bool, error) {
	path, key, err := a.item(ticket, "tickets")
	if err != nil {
		return false, err
	}
	return agentCall(ctx, a, "repair_merged", func(c *caller) (bool, error) {
		branch, err := a.ticketBase(c, path, key)
		if err != nil || pull.MergeSHA == nil || pull.Repository != path || pull.Base != branch {
			return false, err
		}
		repo, err := a.app.visible(c, path)
		if err != nil {
			return false, err
		}
		t, err := read(a.app.Store, func(r *store.Reader) (*Ticket, error) {
			_, t, err := ticketByKey(r, repo, key)
			return t, err
		})
		if err != nil || t.Repair == nil {
			return false, err
		}
		failed, err := a.app.git.ancestor(ctx, a.app.Layout.RepoDir(path), *pull.MergeSHA, t.Repair.Reported)
		return !failed, err
	})
}

func (a *Agent) TicketBase(ctx context.Context, repo, key string) (string, error) {
	if err := agentRepo(repo); err != nil {
		return "", err
	}
	if !canonicalAgentNumber(key) {
		return "", base.ErrServiceNotFound
	}
	return agentCall(ctx, a, "ticket_base", func(c *caller) (string, error) {
		return a.ticketBase(c, repo, key)
	})
}

func (a *Agent) ticketBase(c *caller, path, key string) (string, error) {
	repo, err := a.app.visible(c, path)
	if err != nil {
		return "", agentError(err, "repos_get")
	}
	ticket, err := a.app.getTicket(c, path, key)
	if err != nil {
		return "", agentError(err, "tickets_get_ticket")
	}
	if ticket.Repair {
		if ticket.RepairBranch != nil {
			return *ticket.RepairBranch, nil
		}
		return repo.DefaultBranch, nil
	}
	for parent := ticket.Parent; parent != nil; parent = ticket.Parent {
		if parent.Repository == path {
			branch := "ticket/" + parent.Key
			ok, err := read(a.app.Store, func(r *store.Reader) (bool, error) {
				p, err := openPull(r, repo, branch, repo.DefaultBranch)
				if err != nil || p == nil {
					return false, err
				}
				return collecting(r, repo, p)
			})
			if err != nil {
				return "", agentError(err, "collection_branch")
			}
			if ok {
				return branch, nil
			}
		}
		ticket, err = a.app.getTicket(c, parent.Repository, parent.Key)
		if err != nil {
			return "", agentError(err, "tickets_get_ticket")
		}
	}
	return repo.DefaultBranch, nil
}

type AgentPullCreated struct {
	Written[*PullView]
	Created bool
}

func (a *Agent) CreatePull(ctx context.Context, repo string, input NewPull) (AgentPullCreated, error) {
	if err := agentRepo(repo); err != nil {
		return AgentPullCreated{}, err
	}
	if err := a.CheckPush(repo); err != nil {
		return AgentPullCreated{}, err
	}
	return agentCall(ctx, a, "pulls_create", func(c *caller) (AgentPullCreated, error) {
		var out AgentPullCreated
		if input.Base == "" {
			open, err := a.openPullRequests(ctx, c, repo, input.Head)
			if err != nil {
				return out, agentError(err, "pulls_list")
			}
			switch len(open) {
			case 0:
				for _, link := range input.Tickets {
					path, key, err := a.item(link.URL, "tickets")
					if err == nil && path == repo {
						input.Base, err = a.ticketBase(c, repo, key)
						if err != nil {
							return out, err
						}
						break
					}
				}
			case 1:
				input.Base = open[0].Base
			default:
				return out, agentDiagnostic(base.ServiceFailure, "ambiguous_base")
			}
		}
		input.requirePublicText = true
		result, err := a.app.createPull(ctx, c, repo, input)
		if err != nil {
			return out, err
		}
		return AgentPullCreated{Written: Written[*PullView]{View: &result.Pull, Target: pullTargetOf(&result.Pull)}, Created: result.Created}, nil
	})
}

type AgentPullUpdate struct {
	Title, Body *string
	PublicText  *PublicPullText
	Tickets     *[]LinkInput
}

func (a *Agent) UpdatePull(ctx context.Context, url string, input AgentPullUpdate) (Written[*PullView], error) {
	return agentPullWrite(ctx, a, url, "pulls_update", func(c *caller, repo string, n uint64) (Written[*PullView], error) {
		v, err := a.app.updatePull(ctx, c, repo, n, PullPatch{Title: input.Title, Body: input.Body, PublicText: input.PublicText, Tickets: input.Tickets})
		if err != nil {
			return Written[*PullView]{}, err
		}
		return Written[*PullView]{View: v, Target: pullTargetOf(v)}, nil
	})
}

func (a *Agent) ConvertPullToDraft(ctx context.Context, url string) (bool, error) {
	return agentPullWrite(ctx, a, url, "pulls_patch", func(c *caller, repo string, n uint64) (bool, error) {
		for {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			p, err := a.app.getPull(ctx, c, repo, n)
			if err != nil || p.State != "open" || p.Draft {
				return false, err
			}
			_, err = a.app.updatePull(ctx, c, repo, n, PullPatch{Draft: ptr(true), Revision: &p.Revision})
			if err == nil {
				return true, nil
			}
			if e, ok := err.(*AppError); !ok || e.Status != http.StatusConflict || e.Code != "conflict" {
				return false, err
			}
		}
	})
}

func (a *Agent) openPullRequests(ctx context.Context, c *caller, repo, head string) ([]PullView, error) {
	return agentPages(a, c, "open:"+repo+":"+head, func(page *pageReq) (Page[PullView], error) {
		return a.app.listPulls(ctx, c, repo, PullQuery{State: ptr("open"), Head: &head}, page)
	})
}

func (a *Agent) OpenPullRequests(ctx context.Context, repo, head string) ([]string, error) {
	if err := agentRepo(repo); err != nil {
		return nil, err
	}
	return agentCall(ctx, a, "pulls_list", func(c *caller) ([]string, error) {
		pulls, err := a.openPullRequests(ctx, c, repo, head)
		if err != nil {
			return nil, err
		}
		urls := make([]string, 0, len(pulls))
		for _, p := range pulls {
			urls = append(urls, p.URL)
		}
		return urls, nil
	})
}

type PullRequestHead struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
}

func (a *Agent) PullRequestHead(ctx context.Context, url string) (PullRequestHead, error) {
	p, err := a.PullView(ctx, url)
	if err != nil {
		return PullRequestHead{}, err
	}
	return PullRequestHead{Repository: p.HeadRepository, Branch: p.Head}, nil
}

type ArtifactRef struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

func (a *Agent) Artifact(ctx context.Context, url, name string, limit int) (Download[ArtifactRef], error) {
	repo, n, err := a.pullItem(url)
	if err != nil {
		return Download[ArtifactRef]{}, err
	}
	return agentCall(ctx, a, "artifact", func(c *caller) (Download[ArtifactRef], error) {
		var out Download[ArtifactRef]
		p, err := a.app.getPull(ctx, c, repo, n)
		if err != nil {
			return out, agentError(err, "pulls_get")
		}
		file, err := a.app.ArtifactFile(c, repo, p.HeadSHA, name)
		if err != nil {
			return out, err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return out, err
		}
		tooLarge := agentDiagnostic(base.ServiceFailure, "artifact_too_large", "name", name, "limit", strconv.Itoa(limit))
		if info.Size() > int64(limit) {
			return out, tooLarge
		}
		content, err := io.ReadAll(io.LimitReader(file, min(int64(limit), math.MaxInt64-1)+1))
		if err != nil {
			return out, err
		}
		if len(content) > limit {
			return out, tooLarge
		}
		return Download[ArtifactRef]{Metadata: ArtifactRef{Name: name, ID: p.HeadSHA + "/" + name}, Content: content}, nil
	})
}

func (a *Agent) RetryJob(ctx context.Context, url string, selection RunnerSelection) (string, error) {
	repo, id, ok := parseItemURL(a.app.BaseURL, url, "jobs")
	if !ok {
		return "", base.ErrServiceNotFound
	}
	if err := a.CheckPush(repo); err != nil {
		return "", err
	}
	return agentCall(ctx, a, "job_retry", func(c *caller) (string, error) {
		attempt, err := a.app.RetryJob(ctx, c, repo, id, selection)
		if err != nil {
			return "", err
		}
		return attempt.URL, nil
	})
}

func (a *Agent) YieldPullRequestChecks(ctx context.Context, url string) (int, error) {
	return agentPullWrite(ctx, a, url, "pulls_yield_checks", func(c *caller, repo string, n uint64) (int, error) {
		result, err := a.app.YieldPullChecks(ctx, c, repo, n)
		if err != nil {
			return 0, err
		}
		return len(result.Yielded), nil
	})
}
