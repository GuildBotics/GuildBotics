package branvil

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/cases"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
)

// Agent acts as one roster member through the same domain operations as HTTP.
// The embedding host supplies the member and the namespace it can write.
type Agent struct {
	app       *App
	workspace string
	person    string
	display   string
	roster    map[string]string
	rosterMu  sync.Mutex
	ready     bool
	tokenMu   sync.Mutex
	token     *IssuedToken
}

func (a *App) Agent(workspace, person, display string, roster map[string]string) *Agent {
	members := make(map[string]string, len(roster))
	for name, display := range roster {
		if name = strings.TrimSpace(name); name != "" {
			members[agentFold(name)] = display
		}
	}
	return &Agent{app: a, workspace: workspace, person: person, display: display, roster: members}
}

var agentCaseFold = cases.Fold()

func agentFold(s string) string { return agentCaseFold.String(s) }

func (a *Agent) PersonID() string { return a.person }

func ValidAgentRepository(path string) bool {
	if !strings.Contains(path, "/") {
		return false
	}
	for name := range strings.SplitSeq(path, "/") {
		if name == "" || name == "." || name == ".." {
			return false
		}
		for _, c := range name {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-", c)) {
				return false
			}
		}
	}
	return true
}

func (a *Agent) CheckPush(repo string) error {
	if err := a.checkScope(repo); err != nil {
		slog.Warn("refused out-of-scope write", "member", a.person, "workspace", a.workspace)
		return err
	}
	return nil
}

func (a *Agent) checkScope(repo string) error {
	i := strings.LastIndexByte(repo, '/')
	if a.workspace == "" || !ValidAgentRepository(repo) || agentFold(repo[:i]) != agentFold(a.workspace) {
		return base.ErrServiceOutOfScope
	}
	return nil
}

func agentRepo(repo string) error {
	if !ValidAgentRepository(repo) {
		return agentDiagnostic(base.ServiceNotFound, "not_path", "path", repo)
	}
	return nil
}

func (a *Agent) item(url, kind string) (string, string, error) {
	repo, key, ok := parseItemURL(a.app.BaseURL, url, kind)
	if ok && canonicalAgentNumber(key) {
		return repo, key, nil
	}
	if kind == "tickets" {
		return "", "", agentDiagnostic(base.ServiceNotFound, "not_ticket", "url", url)
	}
	return "", "", agentDiagnostic(base.ServiceNotFound, "not_pull_request", "url", url)
}

func canonicalAgentNumber(key string) bool {
	if key == "" || len(key) > 10 || key[0] == '0' {
		return false
	}
	for _, c := range key {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (a *Agent) related(urls []string) error {
	for _, url := range urls {
		repo, _, err := a.item(url, "tickets")
		if err != nil {
			return err
		}
		if err := a.CheckPush(repo); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) caller() (*caller, error) {
	if err := checkMemberName(a.person); err != nil {
		return nil, err
	}
	a.rosterMu.Lock()
	if !a.ready {
		names := make([][2]string, 0, len(a.roster))
		for name, display := range a.roster {
			names = append(names, [2]string{name, display})
		}
		err := a.app.EnsureAgents(names)
		if err != nil {
			a.rosterMu.Unlock()
			return nil, err
		}
		a.ready = true
	}
	a.rosterMu.Unlock()
	if err := a.app.EnsureAgents([][2]string{{a.person, a.display}}); err != nil {
		return nil, err
	}
	member, err := read(a.app.Store, func(r *store.Reader) (*Member, error) {
		return memberByName(r, a.person)
	})
	if err != nil {
		return nil, err
	}
	if member.Kind != MemberAgent {
		return nil, errInvalid("Member %s is not an agent.", a.person)
	}
	return &caller{member: member}, nil
}

func agentDiagnostic(class base.ServiceErrorClass, code string, pairs ...string) error {
	args := make(map[string]string, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		args[pairs[i]] = pairs[i+1]
	}
	return base.ServiceDiagnostic(class, "integrations.branvil.api."+code, args)
}

func agentError(err error, operation string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var service *base.ServiceError
	if errors.As(err, &service) {
		return err
	}
	e := appError(err)
	if e.closingLink != nil {
		return agentDiagnostic(base.ServiceUnsupported, "closes_foreign", "repository", e.closingLink[0], "url", e.closingLink[1])
	}
	message := e.Message
	count := 0
	for i := range message {
		if count == 500 {
			message = message[:i]
			break
		}
		count++
	}
	switch e.Status {
	case http.StatusUnauthorized:
		return agentDiagnostic(base.ServiceFailure, "authentication")
	case http.StatusNotFound:
		return agentDiagnostic(base.ServiceNotFound, "not_found", "message", message)
	case http.StatusUnprocessableEntity:
		if e.Code == noMergeBase {
			return agentDiagnostic(base.ServiceUnsupported, noMergeBase)
		}
		return agentDiagnostic(base.ServiceUnsupported, "unsupported", "message", message)
	}
	switch e.Code {
	case "head_moved":
		return agentDiagnostic(base.ServiceFailure, "head_moved")
	case "public_text_missing":
		return agentDiagnostic(base.ServiceFailure, "public_text_missing")
	case "public_title_invalid":
		return agentDiagnostic(base.ServiceFailure, "public_title_invalid")
	case "public_text_author":
		return agentDiagnostic(base.ServiceFailure, "public_text_author")
	case "ticket_ready_current":
		return agentDiagnostic(base.ServiceFailure, "ticket_ready_current")
	case "ticket_ready_closed":
		return agentDiagnostic(base.ServiceFailure, "ticket_ready_closed")
	case "retry_runner_ineligible":
		return agentDiagnostic(base.ServiceFailure, "retry_runner_ineligible")
	case "retry_runner_excluded":
		return agentDiagnostic(base.ServiceFailure, "retry_runner_excluded")
	case "ticket_placement":
		return base.ServiceDiagnostic(base.ServiceFailure, "integrations.resources.ticket_placement", nil)
	case "label_undefined":
		return agentDiagnostic(base.ServiceFailure, "label_undefined", "message", message)
	case "repo_archived":
		return agentDiagnostic(base.ServiceFailure, "repo_archived", "message", message)
	case "invalid_cursor":
		return base.ErrServiceInvalidContinuation
	}
	class := base.ServiceFailure
	if e.Code == "unavailable" {
		class = base.ServiceUnavailable
	}
	return agentDiagnostic(class, "refused", "operation", operation, "status", strconv.Itoa(e.Status), "code", e.Code, "message", message)
}

// agentCall keeps the store open across the in-process operation, including
// operations that call Finish. It does not hold the repository or Git lock.
func agentCall[T any](ctx context.Context, a *Agent, operation string, fn func(*caller) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if !a.app.agentRequests.TryRLock() {
		return zero, agentDiagnostic(base.ServiceUnavailable, "stopped")
	}
	defer a.app.agentRequests.RUnlock()
	select {
	case <-a.app.closing:
		return zero, agentDiagnostic(base.ServiceUnavailable, "stopped")
	default:
	}
	c, err := a.caller()
	if err != nil {
		return zero, agentError(err, "agent")
	}
	result, err := fn(c)
	return result, agentError(err, operation)
}

// OwnCommentBody reads the full comment or review behind a patrol notification.
// Shared run evidence retains its URL but bounds its text.
func (a *Agent) OwnCommentBody(ctx context.Context, url string) (string, error) {
	item, id, _ := strings.Cut(url, "#")
	kind := "ticket"
	path, key, err := a.item(item, "tickets")
	if err != nil {
		kind = "pull"
		path, key, err = a.item(item, "pulls")
		if err != nil {
			return "", err
		}
	}
	if err := a.checkScope(path); err != nil {
		return "", err
	}
	number, _ := strconv.ParseUint(key, 10, 64)
	return agentCall(ctx, a, "comment_body", func(c *caller) (string, error) {
		repo, err := a.app.visible(c, path)
		if err != nil {
			return "", err
		}
		return read(a.app.Store, func(r *store.Reader) (string, error) {
			target := Target{kind, repo.ID, number}
			e, err := entry(r, id, target.owner())
			if err != nil || e == nil {
				return "", err
			}
			key, err := entryKey(e)
			if err != nil {
				return "", err
			}
			table := map[string]store.Table{"comment": store.Comments, "review": store.Reviews, "inline": store.Inline}[e.Kind]
			var comment struct {
				Author string `json:"author"`
				Body   string `json:"body"`
			}
			found, err := r.Get(table, key, &comment)
			if err != nil || !found || comment.Author != c.name() {
				return "", err
			}
			return comment.Body, nil
		})
	})
}

type WorkTarget struct {
	Kind   string `json:"kind"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Label  string `json:"label"`
	Closed bool   `json:"closed,omitzero"`
}

// Written carries the view and the evidence the embedding host records.
type Written[T any] struct {
	View   T
	Target WorkTarget
}

func ticketTargetOf(v *TicketView) WorkTarget {
	return WorkTarget{Kind: "ticket", URL: v.URL, Title: v.Title, Label: "#" + v.Key}
}

func pullTargetOf(p *PullView) WorkTarget {
	return WorkTarget{Kind: "pull_request", URL: p.URL, Title: p.Title, Label: p.Label}
}

func workflowPayload(status *base.WorkflowStatus) *jsontext.Value {
	if status == nil {
		return nil
	}
	return ptr(status.Payload())
}

func workflowStatus(value *jsontext.Value) (base.WorkflowStatus, bool) {
	if value == nil {
		return base.WorkflowStatus{}, false
	}
	return base.WorkflowStatusFromPayload(*value)
}

func agentComment(body string, status *base.WorkflowStatus) NewComment {
	return NewComment{Body: strings.TrimRightFunc(body, unicode.IsSpace), Meta: workflowPayload(status)}
}

// GitTokenLabel identifies the credentials lent to member runs.
const GitTokenLabel = "guildbotics-git"

func (a *Agent) GitCredential(ctx context.Context) (base.GitCredential, error) {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	return agentCall(ctx, a, "members_issue_token", func(c *caller) (base.GitCredential, error) {
		if a.token == nil {
			issued, err := write(a.app.Store, func(w *store.Writer) (IssuedToken, error) {
				token, value, err := issueScopedToken(w, c.name(), GitTokenLabel, gitWriteScope)
				if err != nil {
					return IssuedToken{}, err
				}
				return IssuedToken{ID: token.ID, Token: value}, nil
			})
			if err != nil {
				return base.GitCredential{}, err
			}
			a.token = &issued
		}
		return base.NewGitCredential(a.person, a.token.Token), nil
	})
}

// Close returns the credential lent to this run.
func (a *Agent) Close() {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	if a.token == nil {
		return
	}
	id := a.token.ID
	a.token = nil
	_, err := agentCall(context.Background(), a, "members_revoke_token", func(c *caller) (struct{}, error) {
		return struct{}{}, a.app.revokeToken(c, c.name(), id)
	})
	var failure *base.ServiceError
	if err != nil && (!errors.As(err, &failure) || !failure.IsNotFound()) {
		kind := "unknown"
		if failure != nil {
			kind = failure.Key()
		}
		slog.Warn("the member Git token was not revoked", "provider", "branvil", "error_type", kind)
	}
}
