package branvil

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// Resource is a named collection or detail in the member API.
type Resource string

const (
	TrackerTickets       Resource = "tracker_tickets"
	Tickets              Resource = "tickets"
	TicketComments       Resource = "ticket_comments"
	TicketAttachments    Resource = "ticket_attachments"
	TicketPullRequests   Resource = "ticket_pull_requests"
	PullRequests         Resource = "pull_requests"
	PullRequestComments  Resource = "pull_request_comments"
	PullRequestReviews   Resource = "pull_request_reviews"
	PullRequestFiles     Resource = "pull_request_files"
	PullRequestThreads   Resource = "pull_request_threads"
	PullRequestReadiness Resource = "pull_request_readiness"
	CIAttempts           Resource = "ci_attempts"
	CIJobLog             Resource = "ci_job_log"
	DependencyAlerts     Resource = "dependency_alerts"
	// CodeScanningAlert is an alert of a pull request, or of the default branch
	// when the subject is a repository.
	CodeScanningAlert  Resource = "code_scanning_alert"
	CodeScanningAlerts Resource = "code_scanning_alerts"
	CodeScanningStatus Resource = "code_scanning_status"

	MaxAgentPageBytes = 10 * 1024 * 1024 / 16
	MaxAgentLogTail   = MaxAgentPageBytes / 10
)

type ReadPage struct {
	Items        []jsontext.Value `json:"items"`
	Continuation *string          `json:"continuation"`
	Target       *WorkTarget      `json:"target"`
}

type readConditions struct {
	since, until, job, branch, sha, conclusion string
	limit                                      int
	text, state, label, lane, id               string
	failedLogs                                 bool
	tail                                       int
}

func agentReadConditions(resource Resource, parameters jsontext.Value, cursor string) (readConditions, error) {
	c := readConditions{limit: 30, tail: MaxAgentLogTail}
	var detail bool
	switch resource {
	case TrackerTickets, DependencyAlerts, CodeScanningAlerts:
		c.state = "open"
	case Tickets, PullRequests, PullRequestReadiness, CIJobLog, CodeScanningAlert, CodeScanningStatus:
		detail = true
	case CIAttempts, TicketComments, TicketAttachments, TicketPullRequests, PullRequestComments, PullRequestReviews, PullRequestFiles, PullRequestThreads:
	default:
		return c, base.ErrServiceInvalidResource
	}
	if detail && cursor != "" {
		return c, base.ErrServiceInvalidContinuation
	}
	values := map[string]jsontext.Value{}
	if len(parameters) != 0 && (parameters.Kind() != '{' || json.Unmarshal(parameters, &values) != nil) {
		return c, base.ErrServiceInvalidParameters
	}
	for key, raw := range values {
		valid := false
		switch key {
		case "page_size":
			valid = !detail && raw.Kind() == '0' && json.Unmarshal(raw, &c.limit) == nil && c.limit >= 1 && c.limit <= 100
		case "log_tail_bytes":
			valid = (resource == PullRequestReadiness || resource == CIJobLog) && raw.Kind() == '0' && json.Unmarshal(raw, &c.tail) == nil && c.tail >= 1 && c.tail <= MaxAgentLogTail
		case "failed_logs":
			valid = resource == PullRequestReadiness && (raw.Kind() == 't' || raw.Kind() == 'f') && json.Unmarshal(raw, &c.failedLogs) == nil
		default:
			var s string
			if raw.Kind() == '"' && json.Unmarshal(raw, &s) == nil && utf8.RuneCountInString(s) <= 256 {
				switch key {
				case "since", "until":
					t, err := parseTime(s)
					valid = resource == CIAttempts && err == nil
					if key == "since" {
						c.since = t
					} else {
						c.until = t
					}
				case "job":
					c.job, valid = s, resource == CIAttempts
				case "branch":
					c.branch, valid = s, resource == CIAttempts
				case "sha":
					c.sha, valid = strings.ToLower(s), resource == CIAttempts && isSHA(s)
				case "conclusion":
					c.conclusion, valid = s, resource == CIAttempts
				case "text":
					c.text, valid = s, resource == TrackerTickets
				case "label":
					c.label, valid = s, resource == TrackerTickets
				case "lane":
					c.lane, valid = s, resource == TrackerTickets && slices.Contains(lanes[:], s)
				case "id":
					c.id, valid = s, resource == DependencyAlerts || resource == CodeScanningAlert && canonicalAgentNumber(s)
				case "state":
					c.state = s
					valid = resource == TrackerTickets && slices.Contains([]string{"open", "closed", "all"}, s) ||
						resource == DependencyAlerts && slices.Contains([]string{"open", "resolved", "dismissed"}, s) ||
						resource == CodeScanningAlerts && slices.Contains([]string{scanOpen, scanDismissed, "fixed"}, s)
				}
			}
		}
		if !valid {
			return c, base.ErrServiceInvalidParameters
		}
	}
	if c.until != "" && c.since >= c.until {
		return c, base.ErrServiceInvalidParameters
	}
	if c.id != "" && (len(values) != 1 || cursor != "") {
		return c, base.ErrServiceInvalidParameters
	}
	if resource == CodeScanningAlert && c.id == "" {
		return c, base.ErrServiceInvalidParameters
	}
	return c, nil
}

// operation names the Branvil call used in service refusals.
func (q readConditions) operation(resource Resource) string {
	switch resource {
	case CIAttempts:
		return "ci_attempts"
	case CIJobLog:
		return "job_log"
	case TrackerTickets:
		if q.lane != "" {
			return "list_tickets"
		}
		return "tickets_list_tickets"
	case DependencyAlerts:
		if q.id != "" {
			return "upstream_dependency_alert"
		}
		return "upstream_dependency_alerts"
	case Tickets:
		return "tickets_get_ticket"
	case TicketComments:
		return "tickets_list_comments"
	case TicketAttachments:
		return "attachments_of_ticket"
	case TicketPullRequests:
		return "tickets_ticket_pulls"
	case PullRequests:
		return "pulls_get"
	case CodeScanningAlert:
		return "pulls_alert_get"
	case CodeScanningAlerts:
		return "code_scanning_alerts"
	case CodeScanningStatus:
		return "code_scanning_status"
	case PullRequestComments:
		return "pulls_list_comments"
	case PullRequestReviews:
		return "pulls_list_reviews"
	case PullRequestThreads:
		return "pulls_list_threads"
	case PullRequestFiles:
		return "pulls_files"
	default:
		return ""
	}
}

func (a *Agent) page(c *caller, binding string, limit int, cursor string) (*pageReq, error) {
	return newPageReq(a.app.cursorKey, "agent:"+c.name()+":"+binding, limit, true, cursor)
}

func agentPages[T any](a *Agent, c *caller, binding string, load func(*pageReq) (Page[T], error)) ([]T, error) {
	items := []T{}
	var cursor string
	for {
		page, err := a.page(c, binding, 100, cursor)
		if err != nil {
			return nil, err
		}
		result, err := load(page)
		if err != nil {
			return nil, err
		}
		items = append(items, result.Items...)
		if result.NextCursor == nil {
			return items, nil
		}
		cursor = *result.NextCursor
	}
}

func readPageOf[T any](page Page[T], err error) (ReadPage, error) {
	if err != nil {
		return ReadPage{}, err
	}
	out := ReadPage{Items: make([]jsontext.Value, 0, len(page.Items)), Continuation: page.NextCursor}
	for _, item := range page.Items {
		data, err := json.Marshal(item)
		if err != nil {
			return ReadPage{}, base.ErrServiceInvalidResult
		}
		out.Items = append(out.Items, data)
	}
	return out, nil
}

func agentDetail[T any](item T, target *WorkTarget) (ReadPage, error) {
	page, err := readPageOf(Page[T]{Items: []T{item}}, nil)
	page.Target = target
	return page, err
}

func (a *Agent) Read(ctx context.Context, resource Resource, subject string, parameters jsontext.Value, cursor string) (ReadPage, error) {
	q, err := agentReadConditions(resource, parameters, cursor)
	if err != nil {
		return ReadPage{}, err
	}
	if resource == PullRequestReadiness {
		r, err := a.Readiness(ctx, subject, q.failedLogs, q.tail)
		if err != nil {
			return ReadPage{}, err
		}
		return agentDetail(r, &r.Target)
	}
	if resource == TicketPullRequests && !strings.HasPrefix(subject, a.app.BaseURL+"/") {
		return ReadPage{}, agentDiagnostic(base.ServiceUnsupported, "foreign_ticket", "url", subject)
	}
	return agentCall(ctx, a, q.operation(resource), func(c *caller) (ReadPage, error) {
		binding, err := json.Marshal([]string{
			string(resource), subject, q.text, q.state, q.label, q.lane, strconv.Itoa(q.limit),
			q.since, q.until, q.job, q.branch, q.sha, q.conclusion,
		})
		if err != nil {
			return ReadPage{}, base.ErrServiceInvalidParameters
		}
		if resource == TrackerTickets && q.lane != "" {
			return a.readBoardTracker(c, subject, q, cursor)
		}
		if resource == CodeScanningAlerts || resource == CodeScanningStatus || resource == CodeScanningAlert && ValidAgentRepository(subject) {
			return a.readDefaultScans(ctx, c, resource, subject, q, cursor)
		}
		page, err := a.page(c, string(binding), q.limit, cursor)
		if err != nil {
			return ReadPage{}, err
		}
		switch resource {
		case CIAttempts:
			return readPageOf(a.ciAttempts(c, subject, q, page))
		case CIJobLog:
			path, id, ok := parseItemURL(a.app.BaseURL, subject, "jobs")
			if !ok || !ci.ValidAttemptID(id) {
				return ReadPage{}, base.ErrServiceNotFound
			}
			if err := a.CheckPush(path); err != nil {
				return ReadPage{}, err
			}
			log, err := a.app.JobLog(ctx, c, path, id, uint64(q.tail))
			if err != nil {
				return ReadPage{}, err
			}
			return agentDetail(log, nil)
		case TrackerTickets, DependencyAlerts:
			if err := agentRepo(subject); err != nil {
				return ReadPage{}, err
			}
			if resource == TrackerTickets {
				return readPageOf(a.app.listTickets(c, subject, q.ticketQuery(), page))
			}
			if q.id == "" {
				return readPageOf(a.app.dependencyAlerts(ctx, c, subject, q.state, page))
			}
			item, err := a.app.dependencyAlert(ctx, c, subject, q.id)
			if err != nil {
				return ReadPage{}, err
			}
			return agentDetail(item, nil)
		case Tickets, TicketComments, TicketAttachments, TicketPullRequests:
			repo, key, err := a.item(subject, "tickets")
			if err != nil {
				return ReadPage{}, err
			}
			switch resource {
			case Tickets:
				v, err := a.app.getTicket(c, repo, key)
				if err != nil {
					return ReadPage{}, err
				}
				return agentDetail(v, ptr(ticketTargetOf(v)))
			case TicketComments:
				return readPageOf(a.app.listComments(c, repo, key, page))
			case TicketAttachments:
				return readPageOf(a.app.ticketAttachments(c, repo, key, page))
			default:
				return readPageOf(a.app.ticketPulls(c, repo, key, page))
			}
		default:
			repo, n, err := a.pullItem(subject)
			if err != nil {
				return ReadPage{}, err
			}
			switch resource {
			case PullRequests:
				v, err := a.app.getPull(ctx, c, repo, n)
				if err != nil {
					return ReadPage{}, err
				}
				return agentDetail(v, ptr(pullTargetOf(v)))
			case CodeScanningAlert:
				alert, _ := strconv.ParseUint(q.id, 10, 64)
				v, err := a.app.scanAlertView(c, repo, n, alert)
				if err != nil {
					return ReadPage{}, err
				}
				return agentDetail(v, nil)
			case PullRequestComments:
				return readPageOf(a.app.listPullComments(c, repo, n, page))
			case PullRequestReviews:
				return readPageOf(a.app.listReviews(c, repo, n, page))
			case PullRequestThreads:
				return readPageOf(a.app.listThreads(ctx, c, repo, n, page))
			default:
				return a.readPullFiles(ctx, c, repo, n, page)
			}
		}
	})
}

func optionalText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (q readConditions) ticketQuery() TicketQuery {
	return TicketQuery{Q: optionalText(q.text), State: optionalText(q.state), Lane: optionalText(q.lane), Label: optionalText(q.label)}
}

func (a *Agent) readBoardTracker(c *caller, subject string, q readConditions, cursor string) (ReadPage, error) {
	if err := agentRepo(subject); err != nil {
		return ReadPage{}, err
	}
	items, err := agentPages(a, c, "tracker:"+subject, func(page *pageReq) (Page[TicketView], error) {
		return a.app.listTickets(c, subject, q.ticketQuery(), page)
	})
	if err != nil {
		return ReadPage{}, err
	}
	items = slices.DeleteFunc(items, func(t TicketView) bool { return !a.onBoard(&t) })
	slices.SortStableFunc(items, func(a, b TicketView) int { return strings.Compare(a.Rank, b.Rank) })
	return readOffset(items, q.limit, cursor)
}

func (a *Agent) ciAttempts(c *caller, path string, q readConditions, page *pageReq) (Page[AttemptSummary], error) {
	if err := a.CheckPush(path); err != nil {
		return Page[AttemptSummary]{}, err
	}
	repo, err := a.app.visible(c, path)
	if err != nil {
		return Page[AttemptSummary]{}, err
	}
	prefix := store.Key{}.S(repo.ID)
	if q.sha != "" {
		prefix = prefix.S(q.sha)
	}
	return read(a.app.Store, func(r *store.Reader) (Page[AttemptSummary], error) {
		return scanPrefixes(page, r, store.IxCISha, [][]byte{prefix}, func(_, id []byte) (*AttemptSummary, error) {
			x, err := GetAttempt(r, string(id))
			if err != nil || x == nil {
				return nil, err
			}
			if x.CreatedAt < q.since || q.until != "" && x.CreatedAt >= q.until ||
				q.job != "" && x.Job.Name != q.job || q.conclusion != "" && (x.Conclusion == nil || *x.Conclusion != q.conclusion) {
				return nil, nil
			}
			// A branch may have moved since this attempt was queued.
			if q.branch != "" && x.CacheScope != "branch:"+q.branch {
				run, err := GetRun(r, repo.ID, x.SHA)
				if err != nil || run == nil {
					return nil, err
				}
				if !slices.Contains(run.Branches, q.branch) && !slices.Contains(run.ProtectedBranches, q.branch) {
					return nil, nil
				}
			}
			return ptr(a.app.attemptSummary(repo.Path, x)), nil
		})
	})
}
