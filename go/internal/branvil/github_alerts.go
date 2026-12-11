package branvil

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

type dependencyIdentifier struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type dependencyAlert struct {
	ID               string                 `json:"id"`
	State            string                 `json:"state"`
	URL              *string                `json:"url"`
	Package          *string                `json:"package"`
	Ecosystem        *string                `json:"ecosystem"`
	ManifestPath     *string                `json:"manifest_path"`
	Severity         *string                `json:"severity"`
	Identifiers      []dependencyIdentifier `json:"identifiers"`
	Summary          *string                `json:"summary"`
	Description      *string                `json:"description"`
	AffectedVersions *string                `json:"affected_versions"`
	PatchedVersion   *string                `json:"patched_version"`
	CreatedAt        *string                `json:"created_at"`
	UpdatedAt        *string                `json:"updated_at"`
}

type githubAlert struct {
	Number     uint64
	State      string
	URL        *string `json:"html_url"`
	CreatedAt  *string `json:"created_at"`
	UpdatedAt  *string `json:"updated_at"`
	Dependency struct {
		Package      struct{ Name, Ecosystem *string }
		ManifestPath *string `json:"manifest_path"`
	}
	Advisory struct {
		Severity, Summary, Description *string
		Identifiers                    []dependencyIdentifier
	} `json:"security_advisory"`
	Vulnerability struct {
		Severity *string
		Range    *string                      `json:"vulnerable_version_range"`
		Patched  struct{ Identifier *string } `json:"first_patched_version"`
	} `json:"security_vulnerability"`
}

func (a githubAlert) view() (*dependencyAlert, error) {
	state := a.State
	switch state {
	case "fixed":
		state = "resolved"
	case "auto_dismissed":
		state = "dismissed"
	case "dismissed", "open":
	default:
		return nil, errUnavailable("GitHub sent a Dependabot alert GuildBotics cannot read.")
	}
	if a.Number == 0 {
		return nil, errUnavailable("GitHub sent a Dependabot alert GuildBotics cannot read.")
	}
	severity := a.Vulnerability.Severity
	if severity == nil {
		severity = a.Advisory.Severity
	}
	date := func(s *string) *string {
		if s == nil {
			return nil
		}
		at, err := base.ParseRFC3339(*s)
		if err != nil {
			return nil
		}
		text := formatTime(at)
		return &text
	}
	ids := []dependencyIdentifier{}
	for _, id := range a.Advisory.Identifiers {
		if id.Type != "" && id.Value != "" {
			ids = append(ids, id)
		}
	}
	return &dependencyAlert{strconv.FormatUint(a.Number, 10), state, a.URL, a.Dependency.Package.Name, a.Dependency.Package.Ecosystem,
		a.Dependency.ManifestPath, severity, ids, a.Advisory.Summary, a.Advisory.Description, a.Vulnerability.Range, a.Vulnerability.Patched.Identifier, date(a.CreatedAt), date(a.UpdatedAt)}, nil
}

func cursorFromGitHub(link string) (string, error) {
	for _, entry := range strings.Split(link, ",") {
		if !strings.Contains(entry, "rel=\"next\"") {
			continue
		}
		target, _, ok := strings.Cut(strings.TrimSpace(entry), ">")
		if ok && strings.HasPrefix(target, "<") {
			_, query, _ := strings.Cut(target, "?")
			for _, field := range strings.Split(query, "&") {
				if encoded, ok := strings.CutPrefix(field, "after="); ok {
					if raw, err := url.PathUnescape(encoded); err == nil && raw != "" && utf8.ValidString(raw) {
						return raw, nil
					}
				}
			}
		}
		return "", errUnavailable("GitHub sent a next page of Dependabot alerts that GuildBotics cannot follow.")
	}
	return "", nil
}

const dependabotAccess = "Check that the reader's account can read the repository's Dependabot alerts: a GitHub App needs Repository permissions → Dependabot alerts: Read-only and access to the repository, with the added permission approved on the installation; a fine-grained token needs the same permission, a classic token the security_events (or repo) scope. Dependabot alerts must also be enabled for the repository."

func upstreamReadError(err error, guidance string) error {
	e, ok := err.(*githubError)
	if !ok {
		return err
	}
	msg := e.message
	if guidance != "" && (e.status == 401 || e.status == 403 || e.status == 404) {
		msg += " " + guidance
	}
	switch {
	case e.status == 404:
		return errNotFound("%s", msg)
	case e.status >= 400 && e.status < 500 && e.status != 429:
		return errConflictCode("upstream_refused", "%s", msg)
	default:
		return errUnavailable("%s", msg)
	}
}

func (a *App) alertsSource(ctx context.Context, c *caller, path string) (*Upstream, upstreamUser, error) {
	repo, err := a.visible(c, path)
	if err != nil {
		return nil, upstreamUser{}, err
	}
	if repo.Upstream == nil {
		return nil, upstreamUser{}, errUnsupported("%s has no upstream, so it has no dependency alerts.", repo.Path)
	}
	who, err := a.upstreamUser(ctx, repo.Upstream.Reader.Member)
	return repo.Upstream, who, err
}

func (g *githubHost) readAlerts(ctx context.Context, who upstreamUser, path string, out any) (string, error) {
	resp, err := g.request(ctx, http.MethodGet, who, path, "", nil)
	if err != nil {
		return "", upstreamReadError(err, dependabotAccess)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", upstreamReadError(githubFailure(resp, who.token), dependabotAccess)
	}
	next, err := cursorFromGitHub(resp.Header.Get("Link"))
	if err != nil {
		return "", err
	}
	body, err := githubBody(resp)
	if err != nil {
		return "", upstreamReadError(err, dependabotAccess)
	}
	return next, upstreamReadError(githubDecode(body, out), dependabotAccess)
}

func (a *App) upstreamAlerts(r *request) (Page[*dependencyAlert], error) {
	path := r.path("repo")
	query := r.URL.Query()
	state := query.Get("state")
	if !query.Has("state") {
		state = "open"
	}
	var hostState string
	switch state {
	case "open":
		hostState = "open"
	case "resolved":
		hostState = "fixed"
	case "dismissed":
		hostState = "dismissed,auto_dismissed"
	default:
		return Page[*dependencyAlert]{}, errInvalid("state is open, resolved, or dismissed.")
	}
	page, err := r.paged("upstream/dependency-alerts", fold(path), state)
	if err != nil {
		return Page[*dependencyAlert]{}, err
	}
	return a.dependencyAlerts(r.ctx(), r.caller, path, hostState, page)
}

func (a *App) dependencyAlerts(ctx context.Context, c *caller, path, hostState string, page *pageReq) (Page[*dependencyAlert], error) {
	u, who, err := a.alertsSource(ctx, c, path)
	if err != nil {
		return Page[*dependencyAlert]{}, err
	}
	binding := u.Provider + "\n" + u.Repository + "\n"
	endpoint := fmt.Sprintf("/repos/%s/dependabot/alerts?state=%s&per_page=%d", u.Repository, hostState, page.limit)
	if page.after != nil {
		after, ok := strings.CutPrefix(string(page.after), binding)
		if !ok || after == "" {
			return Page[*dependencyAlert]{}, errInvalidCursor()
		}
		endpoint += "&after=" + githubEscape(after, false)
	}
	var alerts []githubAlert
	next, err := a.upstream.github.readAlerts(ctx, who, endpoint, &alerts)
	if err != nil {
		return Page[*dependencyAlert]{}, err
	}
	if alerts == nil {
		return Page[*dependencyAlert]{}, errUnavailable("GitHub sent no list of Dependabot alerts.")
	}
	out := Page[*dependencyAlert]{Items: make([]*dependencyAlert, 0, len(alerts))}
	for _, alert := range alerts {
		view, err := alert.view()
		if err != nil {
			return Page[*dependencyAlert]{}, err
		}
		out.Items = append(out.Items, view)
	}
	if next != "" {
		out.NextCursor = page.cursor([]byte(binding + next))
	}
	return out, nil
}

func (a *App) upstreamAlert(r *request) (*dependencyAlert, error) {
	return a.dependencyAlert(r.ctx(), r.caller, r.path("repo"), r.path("id"))
}

func (a *App) dependencyAlert(ctx context.Context, c *caller, path, id string) (*dependencyAlert, error) {
	if githubNumber(id) == 0 {
		return nil, errNotFound("'%s' names no Dependabot alert.", id)
	}
	u, who, err := a.alertsSource(ctx, c, path)
	if err != nil {
		return nil, err
	}
	var alert githubAlert
	if _, err = a.upstream.github.readAlerts(ctx, who, "/repos/"+u.Repository+"/dependabot/alerts/"+id, &alert); err != nil {
		return nil, err
	}
	return alert.view()
}

type githubLog struct {
	Log       string `json:"log"`
	Bytes     uint64 `json:"log_bytes"`
	Truncated bool   `json:"truncated"`
	Pruned    bool   `json:"pruned"`
}

func (a *App) upstreamLog(r *request) (*githubLog, error) {
	id, ok := strings.CutPrefix(r.path("id"), "github-")
	if !ok || githubNumber(id) == 0 {
		return nil, errNotFound("No such check run.")
	}
	repo, err := a.visible(r.caller, r.path("repo"))
	if err != nil {
		return nil, err
	}
	if repo.Upstream == nil {
		return nil, errNotFound("No such check run.")
	}
	tail := 64 << 10
	if raw := r.get("tail_bytes"); raw != nil {
		n, err := parseDecimal(*raw)
		if err != nil {
			return nil, errInvalid("tail_bytes must be a number.")
		}
		tail = int(max(1, min(n, 4<<20)))
	}
	who, err := a.upstreamUser(r.ctx(), repo.Upstream.Reader.Member)
	if err != nil {
		return nil, err
	}
	path := "/repos/" + repo.Upstream.Repository + "/actions/jobs/" + id + "/logs"
	resp, err := a.upstream.github.request(r.ctx(), http.MethodGet, who, path, "", nil)
	if err != nil {
		return nil, upstreamReadError(err, "")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, upstreamReadError(githubFailure(resp, who.token), "")
	}
	var size uint64
	kept := make([]byte, 0, tail+(32<<10))
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		size += uint64(n)
		kept = append(kept, buf[:n]...)
		if len(kept) > 2*tail {
			kept = append(kept[:0], kept[len(kept)-tail:]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errUnavailable("GitHub's job log could not be read.")
		}
	}
	kept = kept[max(0, len(kept)-tail):]
	log := base.UTF8Lossy(kept)
	if who.token != "" {
		log = strings.ReplaceAll(log, who.token, "***")
	}
	return &githubLog{Log: log, Bytes: size, Truncated: size > uint64(tail)}, nil
}
