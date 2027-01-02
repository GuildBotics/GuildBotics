package branvil

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
)

// The HTTP boundary: routing, authentication, idempotency and request
// parsing. Handlers only parse the request and call the domain. The host
// checks Host and Origin and sets the security headers.

// APIPrefix is where the API's routes are.
const APIPrefix = "/api/v1"

// ssePing is how often an idle event stream says it is alive.
const ssePing = 15 * time.Second

type callerKey struct{}

// writeJSON writes value as the response's JSON body.
func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := base.EncodeJSON(value, json.Deterministic(true))
	if err != nil {
		status, body = http.StatusInternalServerError, mustJSON(errInternal(err).body())
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func mustJSON(v any) []byte {
	body, _ := base.EncodeJSON(v)
	return body
}

func writeError(w http.ResponseWriter, err error) {
	e := appError(err)
	writeJSON(w, e.Status, e.body())
}

// request is what a handler is given: the request, its authenticated
// caller (nil on a route that authenticates itself), and its query.
type request struct {
	*http.Request
	app    *App
	caller *caller
	query  map[string]string
}

func (r *request) ctx() context.Context { return r.Context() }

func (r *request) path(name string) string { return r.PathValue(name) }

// get is a query parameter, nil when absent.
func (r *request) get(name string) *string {
	if v, ok := r.query[name]; ok {
		return &v
	}
	return nil
}

// page is the page request, its cursor bound to the collection, the
// caller, and every other query parameter.
func (r *request) page(collection string) (*pageReq, error) {
	limit, hasLimit := 0, false
	if l := r.get("limit"); l != nil {
		n, err := parseDecimal(*l)
		if err != nil {
			return nil, errInvalid("limit must be a number.")
		}
		limit, hasLimit = int(min(n, 1<<20)), true
	}
	var conditions []string
	for _, k := range slices.Sorted(maps.Keys(r.query)) {
		if k != "limit" && k != "cursor" {
			conditions = append(conditions, k+"="+r.query[k])
		}
	}
	binding := collection + "\n" + fold(r.caller.name()) + "\n" + strings.Join(conditions, "&")
	cursor := ""
	if c := r.get("cursor"); c != nil {
		cursor = *c
	}
	return newPageReq(r.app.cursorKey, binding, limit, hasLimit, cursor)
}

// paged is the collection's page request, with fold(the path values) after
// name.
func (r *request) paged(name string, values ...string) (*pageReq, error) {
	for _, v := range values {
		name += "\n" + v
	}
	return r.page(name)
}

// parseDecimal reads a decimal number as Rust's FromStr does, which allows
// one leading "+".
func parseDecimal(text string) (uint64, error) {
	return strconv.ParseUint(strings.TrimPrefix(text, "+"), 10, 64)
}

// pullNumber is the pull request number of the path.
func (r *request) pullNumber() (uint64, error) {
	text := r.path("number")
	n, err := parseDecimal(text)
	if err != nil || n < 1 {
		return 0, errNotFound("No pull request numbered %s.", text)
	}
	return n, nil
}

// decode reads the JSON body, of at most the API body limit, into v: an
// empty body is `{}`.
func decode[T any](r *request) (T, error) {
	var v T
	body, err := jsonBody(r)
	if err == nil {
		err = decodeBody(body, &v)
	}
	return v, err
}

// decodeComment reads a new comment. Its meta is a free JSON value, in
// which serde_json keeps a repeated name, while body and meta themselves
// are given once.
func decodeComment(r *request) (NewComment, error) {
	var v NewComment
	body, err := jsonBody(r)
	if err != nil {
		return v, err
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	if open, err := dec.ReadToken(); err == nil && open.Kind() == '{' {
		seen := map[string]bool{}
		for dec.PeekKind() == '"' {
			name, _ := dec.ReadToken()
			if seen[name.String()] {
				return v, errInvalid("Invalid JSON body: duplicate field `%s`", name.String())
			}
			seen[name.String()] = true
			if dec.SkipValue() != nil {
				break
			}
		}
	}
	return v, decodeBody(body, &v, jsontext.AllowDuplicateNames(true))
}

// jsonBody is the request's JSON body, `{}` when it is empty.
func jsonBody(r *request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, int64(r.app.Config.Limits.APIBodyMaxKiB)<<10))
	if errors.As(err, new(*http.MaxBytesError)) {
		return nil, errTooLarge("The request body is too large.")
	}
	if err != nil {
		return nil, errInvalid("Invalid JSON body: %v", err)
	}
	if len(body) == 0 {
		body = []byte("{}")
	}
	if tooDeep(body) {
		return nil, errInvalid("Invalid JSON body: recursion limit exceeded.")
	}
	return body, nil
}

func decodeBody(body []byte, v any, opts ...json.Options) error {
	if err := base.DecodeJSON(body, v, append(opts, json.RejectUnknownMembers(true))...); err != nil {
		return errInvalid("Invalid JSON body: %v", err)
	}
	return nil
}

// jsonDepthLimit is serde_json's recursion limit: a value nested this deep
// is refused.
const jsonDepthLimit = 128

// tooDeep is whether body nests jsonDepthLimit deep.
func tooDeep(body []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	for dec.StackDepth() < jsonDepthLimit {
		if _, err := dec.ReadToken(); err != nil {
			return false
		}
	}
	return true
}

// bytesUpTo reads a raw body of at most limit bytes and one more, which is
// enough for the domain to refuse it.
func bytesUpTo(r *request, limit int, tooLarge string) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(http.MaxBytesReader(nil, r.Body, int64(limit)+1), int64(limit)+1))
	if errors.As(err, new(*http.MaxBytesError)) {
		return nil, errTooLarge("%s", tooLarge)
	}
	if err != nil {
		return nil, errInvalid("Invalid body: %v", err)
	}
	return body, nil
}

// Handlers: ok answers 200 with the value, created 201, none 204.

func ok[T any](f func(r *request) (T, error)) func(*request, http.ResponseWriter) {
	return reply(http.StatusOK, f)
}

func created[T any](f func(r *request) (T, error)) func(*request, http.ResponseWriter) {
	return reply(http.StatusCreated, f)
}

func reply[T any](status int, f func(r *request) (T, error)) func(*request, http.ResponseWriter) {
	return func(r *request, w http.ResponseWriter) {
		v, err := f(r)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, status, v)
	}
}

// pullOK is ok for a route of a pull request, given its number.
func pullOK[T any](f func(r *request, n uint64) (T, error)) func(*request, http.ResponseWriter) {
	return ok(func(r *request) (T, error) {
		n, err := r.pullNumber()
		if err != nil {
			var zero T
			return zero, err
		}
		return f(r, n)
	})
}

func none(f func(r *request) error) func(*request, http.ResponseWriter) {
	return func(r *request, w http.ResponseWriter) {
		if err := f(r); err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// immutable answers bytes that never change at their address.
func immutable(f func(r *request, h http.Header) (string, []byte, error)) func(*request, http.ResponseWriter) {
	return func(r *request, w http.ResponseWriter) {
		kind, data, err := f(r, w.Header())
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		_, _ = w.Write(data)
	}
}

// Route is an API route: its method, path relative to APIPrefix, the
// credential it admits and its handler.
type Route struct {
	Method, Path string
	Auth         loopbackauth.RouteAuth
	handle       func(*request, http.ResponseWriter)
}

// formValues reads a query string as form_urlencoded does: a "+" is a
// space, a malformed percent escape stays as it is, the bytes are read as
// lossy UTF-8, and a repeated name keeps its last value.
func formValues(raw string) map[string]string {
	values := map[string]string{}
	for pair := range strings.SplitSeq(raw, "&") {
		if pair != "" {
			name, value, _ := strings.Cut(pair, "=")
			values[formDecode(name)] = formDecode(value)
		}
	}
	return values
}

func formDecode(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '+':
			b = append(b, ' ')
		case s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b, i = append(b, byte(v)), i+2
		default:
			b = append(b, s[i])
		}
	}
	return base.UTF8Lossy(b)
}

func isHex(c byte) bool {
	return strings.IndexByte("0123456789abcdefABCDEF", c) >= 0
}

// pathNames finds the names of a route path's values.
var pathNames = regexp.MustCompile(`\{([a-z]+)\}`)

// handler authenticates a route's caller and runs it.
func (a *App) handler(route Route) http.Handler {
	names := pathNames.FindAllStringSubmatch(route.Path, -1)
	return http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		for _, name := range names {
			if !utf8.ValidString(hr.PathValue(name[1])) {
				writeError(w, errNotFound("No such path (Invalid URL: Invalid UTF-8 in `%s`).", name[1]))
				return
			}
		}
		r := &request{Request: hr, app: a, query: formValues(hr.URL.RawQuery)}
		var err error
		if route.Auth == loopbackauth.MemberSession || route.Auth == loopbackauth.OwnerSession {
			r.caller, _ = hr.Context().Value(callerKey{}).(*caller)
			if r.caller == nil {
				if r.caller, err = a.authenticate(hr); err != nil {
					writeError(w, err)
					return
				}
			}
		}
		route.handle(r, w)
	})
}

func (a *App) routes() []Route {
	member, owner := loopbackauth.MemberSession, loopbackauth.OwnerSession
	return slices.Concat(a.upstreamRoutes(), []Route{
		{"GET", "/me", member, ok(func(r *request) (MemberView, error) { return memberView(r.caller.member), nil })},
		{"GET", "/session", loopbackauth.Session, ok(func(r *request) (SessionView, error) {
			m, csrf, err := a.hostSession(r.Request)
			if err != nil {
				return SessionView{}, err
			}
			return SessionView{memberView(m), csrf}, nil
		})},
		{"GET", "/members", owner, ok(func(r *request) (Page[MemberView], error) {
			page, err := r.page("members")
			if err != nil {
				return Page[MemberView]{}, err
			}
			return a.listMembers(r.caller, page)
		})},
		{"POST", "/members", owner, created(func(r *request) (MemberView, error) {
			input, err := decode[NewMember](r)
			if err != nil {
				return MemberView{}, err
			}
			return a.createMember(r.caller, input)
		})},
		{"PATCH", "/members/{name}", owner, ok(func(r *request) (MemberView, error) {
			patch, err := decode[MemberPatch](r)
			if err != nil {
				return MemberView{}, err
			}
			return a.updateMember(r.caller, r.path("name"), patch)
		})},
		{"GET", "/members/{name}/avatar", member, immutable(func(r *request, h http.Header) (string, []byte, error) {
			return a.avatar(r.path("name"))
		})},
		{"PUT", "/members/{name}/avatar", member, ok(func(r *request) (MemberView, error) {
			image, err := bytesUpTo(r, maxAvatarBytes, "The picture is too large.")
			if err != nil {
				return MemberView{}, err
			}
			return a.setAvatar(r.caller, r.path("name"), image)
		})},
		{"DELETE", "/members/{name}/avatar", member, ok(func(r *request) (MemberView, error) {
			return a.setAvatar(r.caller, r.path("name"), nil)
		})},
		{"GET", "/members/{name}/tokens", member, ok(func(r *request) (Page[TokenView], error) {
			page, err := r.paged("tokens", r.path("name"))
			if err != nil {
				return Page[TokenView]{}, err
			}
			return a.listTokens(r.caller, r.path("name"), page)
		})},
		{"POST", "/members/{name}/tokens", member, created(func(r *request) (IssuedToken, error) {
			input, err := decode[NewToken](r)
			if err != nil {
				return IssuedToken{}, err
			}
			return a.issueMemberToken(r.caller, r.path("name"), input)
		})},
		{"PUT", "/members/{name}/reviewers/{reviewer}", owner, ok(func(r *request) (MemberView, error) {
			return a.setReviewer(r.caller, r.path("name"), r.path("reviewer"), true)
		})},
		{"DELETE", "/members/{name}/reviewers/{reviewer}", owner, ok(func(r *request) (MemberView, error) {
			return a.setReviewer(r.caller, r.path("name"), r.path("reviewer"), false)
		})},
		{"DELETE", "/members/{name}/tokens/{id}", member, none(func(r *request) error {
			return a.revokeToken(r.caller, r.path("name"), r.path("id"))
		})},
		{"GET", "/workspaces", member, ok(func(r *request) (Page[WorkspaceView], error) {
			page, err := r.page("workspaces")
			if err != nil {
				return Page[WorkspaceView]{}, err
			}
			return a.listWorkspaces(r.caller, page)
		})},
		{"POST", "/workspaces", owner, created(func(r *request) (WorkspaceView, error) {
			input, err := decode[NewWorkspace](r)
			if err != nil {
				return WorkspaceView{}, err
			}
			return a.createWorkspace(r.caller, input)
		})},
		{"GET", "/workspaces/{workspace}", member, ok(func(r *request) (WorkspaceView, error) {
			return a.getWorkspace(r.caller, r.path("workspace"))
		})},
		{"GET", "/workspaces/{workspace}/board/cards", member, ok(func(r *request) (Page[CardView], error) {
			page, err := r.paged("cards", fold(r.path("workspace")))
			if err != nil {
				return Page[CardView]{}, err
			}
			q := CardQuery{Lane: r.get("lane"), Assignee: r.get("assignee"), State: r.get("state"), Comments: r.get("comments")}
			if v := r.get("repair"); v != nil {
				repair, err := strconv.ParseBool(*v)
				if err != nil || *v != "true" && *v != "false" {
					return Page[CardView]{}, errInvalid("repair must be true or false.")
				}
				q.Repair = &repair
			}
			return a.cards(r.caller, r.path("workspace"), q, page)
		})},
		{"PUT", "/workspaces/{workspace}/board/seen", owner, none(func(r *request) error {
			input, err := decode[SeenTickets](r)
			if err != nil {
				return err
			}
			return a.markSeen(r.caller, r.path("workspace"), input)
		})},
		{"GET", "/workspaces/{workspace}/notices", owner, ok(func(r *request) (Page[NoticeView], error) {
			page, err := r.paged("notices", fold(r.path("workspace")))
			if err != nil {
				return Page[NoticeView]{}, err
			}
			return a.notices(r.caller, r.path("workspace"), page)
		})},
		{"GET", "/workspaces/{workspace}/notices/unseen", owner, ok(func(r *request) (UnseenNotices, error) {
			return a.unseenNotices(r.caller, r.path("workspace"))
		})},
		{"PUT", "/workspaces/{workspace}/notices/seen", owner, none(func(r *request) error {
			input, err := decode[seenNotices](r)
			if err != nil {
				return err
			}
			return a.markNoticesSeen(r.caller, r.path("workspace"), input)
		})},
		{"GET", "/workspaces/{workspace}/owner-pulls", owner, ok(func(r *request) (Page[OwnerPulls], error) {
			return a.ownerPulls(r.ctx(), r.caller, r.path("workspace"))
		})},
		{"GET", "/repos", member, ok(func(r *request) (Page[RepoView], error) {
			page, err := r.page("repos")
			if err != nil {
				return Page[RepoView]{}, err
			}
			return a.listRepos(r.caller, page)
		})},
		{"POST", "/repos", owner, created(func(r *request) (RepoView, error) {
			input, err := decode[NewRepo](r)
			if err != nil {
				return RepoView{}, err
			}
			return a.createRepo(r.ctx(), r.caller, input)
		})},
		{"GET", "/repos/{repo}", member, ok(func(r *request) (RepoView, error) {
			return a.getRepo(r.caller, r.path("repo"))
		})},
		{"PATCH", "/repos/{repo}", owner, ok(func(r *request) (RepoView, error) {
			patch, err := decode[RepoPatch](r)
			if err != nil {
				return RepoView{}, err
			}
			return a.updateRepo(r.ctx(), r.caller, r.path("repo"), patch)
		})},
		{"POST", "/repos/{repo}/markdown", member, ok(func(r *request) (*MarkdownView, error) {
			input, err := decode[MarkdownInput](r)
			if err != nil {
				return nil, err
			}
			return a.renderMarkdown(r.caller, r.path("repo"), input.Source)
		})},
		{"GET", "/repos/{repo}/branches/{branch}", member, ok(func(r *request) (BranchView, error) {
			return a.branch(r.ctx(), r.caller, r.path("repo"), r.path("branch"))
		})},
		{"GET", "/repos/{repo}/verification", member, ok(func(r *request) (*mainState, error) {
			return a.mainVerification(r.ctx(), r.caller, r.path("repo"))
		})},
		{"GET", "/repos/{repo}/verification/commits", member, ok(func(r *request) (Page[verificationCommit], error) {
			page, err := r.paged("verification-commits", fold(r.path("repo")))
			if err != nil {
				return Page[verificationCommit]{}, err
			}
			return a.verificationCommits(r.ctx(), r.caller, r.path("repo"), page, r.query["range"])
		})},
		{"GET", "/repos/{repo}/releases", member, ok(func(r *request) (*releaseView, error) {
			return a.releases(r.ctx(), r.caller, r.path("repo"), r.get("since"), nil)
		})},
		{"POST", "/repos/{repo}/releases", owner, ok(func(r *request) (*releaseView, error) {
			input, err := decode[releaseInput](r)
			if err != nil {
				return nil, err
			}
			return a.releases(r.ctx(), r.caller, r.path("repo"), nil, &input)
		})},
		{"GET", "/repos/{repo}/commits/{sha}", member, ok(func(r *request) (CommitView, error) {
			return a.commit(r.ctx(), r.caller, r.path("repo"), r.path("sha"))
		})},
		{"GET", "/repos/{repo}/commits/{sha}/checks", member, ok(func(r *request) (*CommitChecksView, error) {
			return a.commitChecks(r.ctx(), r.caller, r.path("repo"), r.path("sha"))
		})},
		{"GET", "/repos/{repo}/pulls", member, ok(func(r *request) (Page[PullView], error) {
			page, err := r.paged("pulls-updated-desc", fold(r.path("repo")))
			if err != nil {
				return Page[PullView]{}, err
			}
			q := PullQuery{Sort: r.get("sort"), State: r.get("state"), Head: r.get("head"), Base: r.get("base"), PostMerge: r.get("post_merge")}
			return a.listPulls(r.ctx(), r.caller, r.path("repo"), q, page)
		})},
		{"GET", "/repos/{repo}/pulls/{number}", member, pullOK(func(r *request, n uint64) (*PullView, error) {
			return a.getPull(r.ctx(), r.caller, r.path("repo"), n)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/merge", owner, pullOK(func(r *request, n uint64) (*PullView, error) {
			if err := r.caller.requireOwner(); err != nil {
				return nil, err
			}
			input, err := decode[mergeRequest](r)
			if err != nil {
				return nil, err
			}
			repo, _, err := a.visiblePull(r.caller, r.path("repo"), n)
			if err != nil {
				return nil, err
			}
			return a.mergePull(r.ctx(), repo.ID, n, input, false)
		})},
		{"PATCH", "/repos/{repo}/pulls/{number}", member, pullOK(func(r *request, n uint64) (*PullView, error) {
			patch, err := decode[PullPatch](r)
			if err != nil {
				return nil, err
			}
			return a.updatePull(r.ctx(), r.caller, r.path("repo"), n, patch)
		})},
		{"GET", "/repos/{repo}/pulls/{number}/checks", member, pullOK(func(r *request, n uint64) (*pullChecks, error) {
			return a.getPullChecks(r.ctx(), r.caller, r.path("repo"), n)
		})},
		{"GET", "/repos/{repo}/pulls/{number}/activity", member, pullOK(func(r *request, n uint64) (*Activity, error) {
			return a.pullActivity(r.ctx(), r.caller, r.path("repo"), n)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/comments", member, created(func(r *request) (*CommentView, error) {
			n, err := r.pullNumber()
			if err != nil {
				return nil, err
			}
			input, err := decodeComment(r)
			if err != nil {
				return nil, err
			}
			return a.addPullComment(r.caller, r.path("repo"), n, input)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/reviews", member, created(func(r *request) (*ReviewSubmitted, error) {
			n, err := r.pullNumber()
			if err != nil {
				return nil, err
			}
			input, err := decode[NewReview](r)
			if err != nil {
				return nil, err
			}
			return a.reviewPull(r.ctx(), r.caller, r.path("repo"), n, input)
		})},
		{"GET", "/repos/{repo}/pulls/{number}/threads", member, pullOK(func(r *request, n uint64) (Page[ThreadView], error) {
			page, err := r.paged("threads", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[ThreadView]{}, err
			}
			return a.listThreads(r.ctx(), r.caller, r.path("repo"), n, page)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/threads/{id}/replies", member, created(func(r *request) (*ThreadCommentView, error) {
			n, err := r.pullNumber()
			if err != nil {
				return nil, err
			}
			input, err := decode[NewReply](r)
			if err != nil {
				return nil, err
			}
			return a.replyThread(r.caller, r.path("repo"), n, r.path("id"), input)
		})},
		{"PUT", "/repos/{repo}/pulls/{number}/threads/{id}/resolved", member, pullOK(func(r *request, n uint64) (*ThreadView, error) {
			input, err := decode[Resolution](r)
			if err != nil {
				return nil, err
			}
			return a.resolveThread(r.ctx(), r.caller, r.path("repo"), n, r.path("id"), input)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/reactions", member, pullOK(func(r *request, n uint64) (*ReactionAdded, error) {
			input, err := decode[NewReaction](r)
			if err != nil {
				return nil, err
			}
			return a.reactPull(r.caller, r.path("repo"), n, input, true)
		})},
		{"DELETE", "/repos/{repo}/pulls/{number}/reactions", member, none(func(r *request) error {
			n, err := r.pullNumber()
			if err != nil {
				return err
			}
			input, err := decode[NewReaction](r)
			if err == nil {
				_, err = a.reactPull(r.caller, r.path("repo"), n, input, false)
			}
			return err
		})},
		{"PUT", "/repos/{repo}/pulls/{number}/reviewers/{name}", member, pullOK(func(r *request, n uint64) (*PullView, error) {
			return a.setPullReviewer(r.ctx(), r.caller, r.path("repo"), n, r.path("name"), true)
		})},
		{"DELETE", "/repos/{repo}/pulls/{number}/reviewers/{name}", member, pullOK(func(r *request, n uint64) (*PullView, error) {
			return a.setPullReviewer(r.ctx(), r.caller, r.path("repo"), n, r.path("name"), false)
		})},
		{"GET", "/repos/{repo}/pulls/{number}/files", member, pullOK(func(r *request, n uint64) (Page[FileChange], error) {
			page, err := r.paged("files", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[FileChange]{}, err
			}
			return a.pullFiles(r.ctx(), r.caller, r.path("repo"), n, page)
		})},
		{"GET", "/repos/{repo}/pulls/{number}/commits", member, pullOK(func(r *request, n uint64) (Page[CommitSummary], error) {
			page, err := r.paged("commits", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[CommitSummary]{}, err
			}
			return a.pullCommits(r.ctx(), r.caller, r.path("repo"), n, page)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/close", member, pullOK(func(r *request, n uint64) (*PullView, error) {
			return a.setPullOpen(r.ctx(), r.caller, r.path("repo"), n, false)
		})},
		{"POST", "/repos/{repo}/pulls/{number}/reopen", member, pullOK(func(r *request, n uint64) (*PullView, error) {
			return a.setPullOpen(r.ctx(), r.caller, r.path("repo"), n, true)
		})},
		{"POST", "/repos/{repo}/tickets", member, created(func(r *request) (*TicketView, error) {
			input, err := decode[NewTicket](r)
			if err != nil {
				return nil, err
			}
			return a.createTicket(r.caller, r.path("repo"), input)
		})},
		{"GET", "/repos/{repo}/tickets/{number}", member, ok(func(r *request) (*TicketView, error) {
			return a.getTicket(r.caller, r.path("repo"), r.path("number"))
		})},
		{"PATCH", "/repos/{repo}/tickets/{number}", member, ok(func(r *request) (*TicketUpdated, error) {
			patch, err := decode[TicketPatch](r)
			if err != nil {
				return nil, err
			}
			return a.updateTicket(r.caller, r.path("repo"), r.path("number"), patch)
		})},
		{"DELETE", "/repos/{repo}/tickets/{number}", owner, none(func(r *request) error {
			return a.deleteTicket(r.caller, r.path("repo"), r.path("number"))
		})},
		{"POST", "/repos/{repo}/attachments", member, created(func(r *request) (*AttachmentView, error) {
			data, err := bytesUpTo(r, maxAttachmentBytes, "A file may be at most 10 MiB.")
			if err != nil {
				return nil, err
			}
			return a.uploadAttachment(r.caller, r.path("repo"), r.get("name"), data)
		})},
		{"GET", "/repos/{repo}/attachments/{id}", member, immutable(func(r *request, h http.Header) (string, []byte, error) {
			at, data, err := a.attachment(r.caller, r.path("repo"), r.path("id"))
			if err != nil {
				return "", nil, err
			}
			if at.MediaType == "application/octet-stream" {
				// Browsers may decode literal percent escapes in a plain filename.
				name := strings.ReplaceAll(url.QueryEscape(at.Name), "+", "%20")
				h.Set("Content-Disposition", "attachment; filename*=utf-8''"+name)
				h.Set("X-Content-Type-Options", "nosniff")
			}
			return at.MediaType, data, nil
		})},
		{"GET", "/repos/{repo}/tickets/{number}/pulls", member, ok(func(r *request) (Page[LinkedPull], error) {
			page, err := r.paged("ticket-pulls", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[LinkedPull]{}, err
			}
			return a.ticketPulls(r.caller, r.path("repo"), r.path("number"), page)
		})},
		{"GET", "/repos/{repo}/tickets/{number}/comments", member, ok(func(r *request) (Page[CommentView], error) {
			page, err := r.paged("ticket-comments", fold(r.path("repo")), r.path("number"))
			if err != nil {
				return Page[CommentView]{}, err
			}
			return a.listComments(r.caller, r.path("repo"), r.path("number"), page)
		})},
		{"POST", "/repos/{repo}/tickets/{number}/comments", member, created(func(r *request) (*CommentView, error) {
			input, err := decodeComment(r)
			if err != nil {
				return nil, err
			}
			return a.addComment(r.caller, r.path("repo"), r.path("number"), input)
		})},
		{"PATCH", "/repos/{repo}/tickets/{number}/comments/{id}", member, ok(func(r *request) (*CommentView, error) {
			input, err := decode[CommentPatch](r)
			if err != nil {
				return nil, err
			}
			return a.changeComment(r.caller, r.path("repo"), r.path("number"), r.path("id"), &input.Body)
		})},
		{"DELETE", "/repos/{repo}/tickets/{number}/comments/{id}", member, none(func(r *request) error {
			_, err := a.changeComment(r.caller, r.path("repo"), r.path("number"), r.path("id"), nil)
			return err
		})},
		{"POST", "/repos/{repo}/tickets/{number}/reactions", member, ok(func(r *request) (*ReactionAdded, error) {
			input, err := decode[NewReaction](r)
			if err != nil {
				return nil, err
			}
			return a.react(r.caller, r.path("repo"), r.path("number"), input, true)
		})},
		{"DELETE", "/repos/{repo}/tickets/{number}/reactions", member, none(func(r *request) error {
			input, err := decode[NewReaction](r)
			if err == nil {
				_, err = a.react(r.caller, r.path("repo"), r.path("number"), input, false)
			}
			return err
		})},
		{"PUT", "/repos/{repo}/tickets/{number}/assignee", member, ok(func(r *request) (*TicketView, error) {
			input, err := decode[NewAssignee](r)
			if err != nil {
				return nil, err
			}
			return a.setAssignee(r.caller, r.path("repo"), r.path("number"), &input.Name)
		})},
		{"DELETE", "/repos/{repo}/tickets/{number}/assignee", member, ok(func(r *request) (*TicketView, error) {
			return a.setAssignee(r.caller, r.path("repo"), r.path("number"), nil)
		})},
		{"PUT", "/repos/{repo}/tickets/{number}/board", member, ok(func(r *request) (*TicketView, error) {
			input, err := decode[Placement](r)
			if err != nil {
				return nil, err
			}
			return a.putOnBoard(r.caller, r.path("repo"), r.path("number"), input)
		})},
		{"PUT", "/repos/{repo}/tickets/{number}/repository", member, ok(func(r *request) (*TicketMoved, error) {
			input, err := decode[TicketMove](r)
			if err != nil {
				return nil, err
			}
			return a.moveTicket(r.caller, r.path("repo"), r.path("number"), input)
		})},
		{"GET", "/events", member, a.events},
		{"GET", "/admin/diagnostics", owner, ok(a.diagnostics)},
		{"GET", "/admin/language", owner, ok(func(r *request) (ownerLanguage, error) {
			if err := r.caller.requireOwner(); err != nil {
				return ownerLanguage{}, err
			}
			return a.Layout.ownerLanguage()
		})},
		{"PUT", "/admin/language", owner, ok(a.setOwnerLanguage)},
		{"GET", "/admin/webhook", owner, ok(func(r *request) (webhookView, error) {
			return a.webhookStatus(r.caller)
		})},
		{"PUT", "/admin/webhook", owner, ok(func(r *request) (webhookView, error) {
			input, err := decode[webhookInput](r)
			if err != nil {
				return webhookView{}, err
			}
			return a.updateWebhook(r.caller, &input)
		})},
		{"DELETE", "/admin/webhook", owner, ok(func(r *request) (webhookView, error) {
			return a.updateWebhook(r.caller, nil)
		})},
		{"POST", "/admin/notices", owner, ok(func(r *request) (hubNoticeResult, error) {
			input, err := decode[hubNotice](r)
			if err != nil {
				return hubNoticeResult{}, err
			}
			return a.takeHubNotice(r.ctx(), r.caller, input)
		})},
		{"POST", "/admin/backup", owner, ok(func(r *request) (*backupManifest, error) {
			input, err := decode[backupInput](r)
			if err != nil {
				return nil, err
			}
			return a.backup(r.ctx(), r.caller, input)
		})},
	}, a.ciRoutes(), a.memberRunnerRoutes(), a.runnerClientRoutes(), a.ciAdminRoutes())
}

// events streams the changes of the service as server-sent events.
func (a *App) events(r *request, w http.ResponseWriter) {
	if err := r.caller.requireAgentOrOwner(); err != nil {
		writeError(w, err)
		return
	}
	sub := a.Events.Subscribe()
	defer sub.Cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher := http.NewResponseController(w)
	_ = flusher.Flush()
	for {
		wait, cancel := context.WithTimeout(r.ctx(), ssePing)
		notice, received := sub.Next(wait)
		idle := errors.Is(wait.Err(), context.DeadlineExceeded) && r.ctx().Err() == nil
		cancel()
		var frame string
		switch {
		case received && notice.Reset:
			frame = "event: reset\ndata: {}\n\n"
		case received:
			frame = "event: change\ndata: " + string(mustJSON(notice.Change)) + "\n\n"
		case idle:
			frame = ":\n\n"
		default:
			return
		}
		if _, err := io.WriteString(w, frame); err != nil || flusher.Flush() != nil {
			return
		}
	}
}

// Diagnostics is what the owner sees of the service's state.
type Diagnostics struct {
	Service struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		BaseURL string `json:"base_url"`
	} `json:"service"`
	Storage struct {
		Engine               string              `json:"engine"`
		Path                 string              `json:"path"`
		FileBytes            int64               `json:"file_bytes"`
		SchemaVersion        int                 `json:"schema_version"`
		PendingRefOperations int                 `json:"pending_ref_operations"`
		Queues               store.StatsSnapshot `json:"queues"`
	} `json:"storage"`
	Git struct {
		Version      string `json:"version"`
		Repositories int    `json:"repositories"`
	} `json:"git"`
	Runner   any                 `json:"runner"`
	Upstream upstreamDiagnostics `json:"upstream"`
}

func (a *App) diagnostics(r *request) (*Diagnostics, error) {
	if err := r.caller.requireOwner(); err != nil {
		return nil, err
	}
	d := &Diagnostics{}
	var upstreamRepos []Repo
	err := a.Store.Read(func(rd *store.Reader) error {
		repos, err := rd.PrefixKeys(store.Repos, nil)
		journal, err2 := rd.PrefixKeys(store.Journal, nil)
		d.Git.Repositories, d.Storage.PendingRefOperations = len(repos), len(journal)
		var err3 error
		upstreamRepos, err3 = store.PrefixAll[Repo](rd, store.Repos, nil)
		return errors.Join(err, err2, err3)
	})
	if err != nil {
		return nil, err
	}
	d.Upstream = a.describeUpstream(upstreamRepos)
	d.Service.Name, d.Service.Version, d.Service.BaseURL = "branvil", base.BuildVersion(), a.BaseURL
	d.Storage.Engine, d.Storage.Path, d.Storage.SchemaVersion = "bbolt", a.Layout.DB(), store.SchemaVersion
	if info, err := os.Stat(a.Layout.DB()); err == nil {
		d.Storage.FileBytes = info.Size()
	}
	d.Storage.Queues = a.Store.Stats().Snapshot()
	d.Runner = a.CIDiagnostics()
	if d.Git.Version, err = a.git.version(r.ctx()); err != nil {
		d.Git.Version = "unavailable: " + appError(err).Message
	}
	return d, nil
}

// recorder keeps a response to replay it.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(b)
}
func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

// replayIdempotent replays the first response of a repeated Idempotency-Key
// (per member, same body) and refuses the key with another body.
func (a *App) replayIdempotent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// Token responses are never replayed: they hold a credential, which
		// would otherwise be kept in the database for 24 hours. An
		// attachment's upload is not either: its body is larger than a JSON
		// body may be, and a repeated upload only leaves an attachment no
		// ticket refers to.
		path := req.URL.Path
		key, present := req.Header["Idempotency-Key"]
		if req.Method != http.MethodPost || !present || strings.HasSuffix(path, "/tokens") ||
			strings.HasSuffix(path, "/markdown") || strings.HasSuffix(path, "/attachments") {
			next.ServeHTTP(w, req)
			return
		}
		k := key[0]
		if len(k) < 1 || len(k) > 128 || strings.ContainsFunc(k, func(c rune) bool { return c < 0x21 || c > 0x7e }) {
			writeError(w, errInvalid("Idempotency-Key must be 1-128 printable ASCII characters."))
			return
		}
		c, err := a.authenticate(req)
		if err != nil {
			writeError(w, err)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, int64(a.Config.Limits.APIBodyMaxKiB)<<10))
		if err != nil {
			writeError(w, errTooLarge("The request body is too large."))
			return
		}
		hashed := sha256.Sum256(append(append([]byte(strings.TrimPrefix(req.URL.EscapedPath(), APIPrefix)), 0), body...))
		bodyHash := hex.EncodeToString(hashed[:])
		member := fold(c.name())
		recordKey := store.Key{}.S(member).S(k)
		unlock, err := a.idempotency.lock(req.Context(), string(recordKey))
		if err != nil {
			writeError(w, errUnavailable("The request was cancelled."))
			return
		}
		defer unlock()
		var previous IdempotencyRecord
		found, err := read(a.Store, func(r *store.Reader) (bool, error) {
			return r.Get(store.Idempotency, recordKey, &previous)
		})
		if err != nil {
			writeError(w, err)
			return
		}
		cutoff := formatTime(time.Now().Add(-24 * time.Hour))
		if found && previous.CreatedAt >= cutoff {
			if previous.BodyHash != bodyHash {
				writeError(w, errConflictCode("idempotency_conflict", "This Idempotency-Key was used with another body."))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(int(previous.Status))
			_, _ = io.WriteString(w, previous.Body)
			return
		}
		req = req.WithContext(context.WithValue(req.Context(), callerKey{}, c))
		req.Body = io.NopCloser(bytes.NewReader(body))
		rec := &recorder{header: w.Header()}
		next.ServeHTTP(rec, req)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		if rec.status < 500 {
			record := &IdempotencyRecord{BodyHash: bodyHash, Status: uint16(rec.status),
				Body: base.UTF8Lossy(rec.body.Bytes()), CreatedAt: now()}
			if err := a.Store.Write(func(wr *store.Writer) error {
				return keepIdempotency(wr, cutoff, member, k, recordKey, record)
			}); err != nil {
				slog.Warn("idempotency record not kept", "error", err)
			}
		}
		w.WriteHeader(rec.status)
		_, _ = w.Write(rec.body.Bytes())
	})
}

// keepIdempotency keeps record, forgetting the keys older than cutoff.
func keepIdempotency(w *store.Writer, cutoff, member, key string, recordKey []byte, record *IdempotencyRecord) error {
	old, err := w.Range(store.IxIdempotencyTime, store.Included(nil), store.Excluded(store.Key{}.S(cutoff)), 256, false)
	if err != nil {
		return err
	}
	for _, e := range old {
		if parts, ok := store.DecodeKey(e.Key, "sss"); ok {
			if _, err := w.Del(store.Idempotency, store.Key{}.S(parts[1].Str).S(parts[2].Str)); err != nil {
				return err
			}
		}
		if _, err := w.Del(store.IxIdempotencyTime, e.Key); err != nil {
			return err
		}
	}
	var previous IdempotencyRecord
	found, err := w.Get(store.Idempotency, recordKey, &previous)
	if err != nil {
		return err
	}
	var oldIndex []ixEntry
	if found {
		oldIndex = idempotencyIndex(member, key, &previous)
	}
	return putIndexed(w, store.Idempotency, recordKey, oldIndex, record, idempotencyIndex(member, key, record))
}

// Handler serves the API under APIPrefix.
func (a *App) Handler() http.Handler { return a.HandlerWith(nil) }

// HandlerWith serves the API with extra routes beside the service's own.
func (a *App) HandlerWith(extra []Route) http.Handler {
	mux := http.NewServeMux()
	var routes []loopbackauth.Route
	for _, r := range append(a.routes(), extra...) {
		routes = append(routes, loopbackauth.Route{Method: r.Method, Path: r.Path, Auth: r.Auth, Handler: a.handler(r)})
	}
	loopbackauth.Handle(mux, APIPrefix, routes, func(_ loopbackauth.Route, h http.Handler) http.Handler { return h })
	// Routes match the raw path as axum's do: a path that is not written as a
	// route is none, and a known path answers another method 405 with the
	// methods it has.
	routed := http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		raw := hr.URL.EscapedPath()
		switch {
		case strings.HasPrefix(raw, "/git/"):
			a.smartHTTP(w, hr)
			return
		case raw == hookPrefix+"pre-receive" || raw == hookPrefix+"post-receive":
			a.receiveHook(w, hr, raw == hookPrefix+"pre-receive")
			return
		}
		if _, pattern := mux.Handler(hr); writtenAs(pattern, raw) {
			mux.ServeHTTP(w, hr)
			return
		}
		var allow []string
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
			probe := hr.Clone(hr.Context())
			probe.Method = method
			if _, pattern := mux.Handler(probe); writtenAs(pattern, raw) {
				allow = append(allow, method)
			}
		}
		switch {
		case allow != nil:
			w.Header().Set("Allow", strings.Join(allow, ","))
			w.WriteHeader(http.StatusMethodNotAllowed)
		case raw == APIPrefix || strings.HasPrefix(raw, APIPrefix+"/"):
			writeError(w, errNotFound("No such endpoint."))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return a.replayIdempotent(routed)
}

// writtenAs is whether the raw path is written as the mux pattern's path: its
// literal segments as they are, a value in each of the others.
func writtenAs(pattern, raw string) bool {
	_, path, found := strings.Cut(pattern, " ")
	if !found {
		path = pattern
	}
	want, got := strings.Split(path, "/"), strings.Split(raw, "/")
	if pattern == "" || len(want) != len(got) {
		return false
	}
	for i := range want {
		if !strings.HasPrefix(want[i], "{") && want[i] != got[i] {
			return false
		}
	}
	return true
}

// RouteInventory is every route of the API, with absolute paths.
func (a *App) RouteInventory() []loopbackauth.Route {
	var out []loopbackauth.Route
	for _, r := range a.routes() {
		out = append(out, loopbackauth.Route{Method: r.Method, Path: APIPrefix + r.Path, Auth: r.Auth})
	}
	return out
}
