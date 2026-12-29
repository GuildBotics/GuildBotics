package branvil

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

type githubHost struct {
	api, web, git string
	http          *http.Client
	mu            sync.Mutex
	cache         map[githubCacheKey]githubCacheEntry
	installations map[[32]byte]installationToken
	renew         keyedLocks
}

type githubCacheKey struct {
	member, path string
}

type githubCacheEntry struct {
	etag string
	body []byte
}

type installationToken struct {
	Token   string
	Expires time.Time `json:"expires_at"`
}

type upstreamCredential struct {
	Token *string         `json:"token,omitempty"`
	App   *githubIdentity `json:"app,omitempty"`
}

type githubIdentity struct {
	AppID          string `json:"app_id"`
	InstallationID string `json:"installation_id"`
	PrivateKey     string `json:"private_key"`
}

type upstreamUser struct {
	member, token string
}

type githubError struct {
	status  int
	message string
}

func (e *githubError) accessDenied() bool {
	return e.status == 401 || e.status == 403 || e.status == 404
}

func (e *githubError) Error() string { return e.message }

func newGitHub(c GitHubConfig) *githubHost {
	return &githubHost{
		api: strings.TrimRight(c.APIURL, "/"), web: strings.TrimRight(c.WebURL, "/"),
		git: strings.TrimRight(c.GitURL, "/"),
		http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 10 || (via[0].URL.Scheme == "https" && r.URL.Scheme != "https") {
				return http.ErrUseLastResponse
			}
			if r.URL.Host != via[0].URL.Host || r.URL.Scheme != via[0].URL.Scheme {
				r.Header.Del("Authorization")
			}
			return nil
		}},
		cache:         make(map[githubCacheKey]githubCacheEntry),
		installations: make(map[[32]byte]installationToken),
	}
}

var githubRepo = regexp.MustCompile("^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,98}[a-zA-Z0-9])?/[a-zA-Z0-9_-][a-zA-Z0-9._-]{0,99}$")

func githubNumber(s string) uint64 {
	if s == "" || s[0] == '0' || strings.Trim(s, "0123456789") != "" {
		return 0
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (c upstreamCredential) validate() error {
	fine := func(value string, max int, lines bool) bool {
		return len(value) > 0 && len(value) <= max && !strings.ContainsFunc(value, func(r rune) bool {
			return unicode.IsControl(r) && !(lines && unicode.IsSpace(r))
		})
	}
	if c.Token != nil && c.App == nil && fine(*c.Token, 4096, false) {
		return nil
	}
	if c.App != nil && c.Token == nil && fine(c.App.AppID, 64, false) &&
		fine(c.App.InstallationID, 64, false) && fine(c.App.PrivateKey, 16<<10, true) {
		return nil
	}
	return errInvalid("The body is {\"token\": \"...\"} or {\"app\": {\"app_id\", \"installation_id\", \"private_key\"}}.")
}

func githubJWT(app *githubIdentity, at time.Time) (string, error) {
	id := githubNumber(app.AppID)
	if id == 0 || githubNumber(app.InstallationID) == 0 {
		return "", &githubError{400, "The app id and installation id must be numbers."}
	}
	key := githubRSAKey(app.PrivateKey)
	if key == nil || key.N.BitLen() < 2048 || key.N.BitLen() > 8192 {
		return "", &githubError{400, "The private key is not a supported RSA private key in PEM form."}
	}
	encode := base64.RawURLEncoding.EncodeToString
	message := encode([]byte("{\"alg\":\"RS256\",\"typ\":\"JWT\"}")) + "." +
		encode(mustJSON(map[string]any{"iss": id, "iat": at.Add(-time.Minute).Unix(), "exp": at.Add(9 * time.Minute).Unix()}))
	digest := sha256.Sum256([]byte(message))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", &githubError{400, "The private key cannot sign."}
	}
	return message + "." + encode(signature), nil
}

func redactUpstream(message, token string) string {
	if token != "" {
		message = strings.ReplaceAll(message, token, "***")
	}
	message = strings.TrimSpace(message)
	if len(message) > 600 {
		cut := 600
		for !utf8.RuneStart(message[cut]) {
			cut--
		}
		message = message[:cut] + "…"
	}
	return message
}

func (g *githubHost) request(ctx context.Context, method string, who upstreamUser, path, etag string, value any) (*http.Response, error) {
	return g.requestAs(ctx, method, who, path, etag, "application/vnd.github+json", value)
}

func (g *githubHost) requestAs(ctx context.Context, method string, who upstreamUser, path, etag, accept string, value any) (*http.Response, error) {
	var body io.Reader
	if value != nil {
		body = bytes.NewReader(mustJSON(value))
	}
	req, err := http.NewRequestWithContext(ctx, method, g.api+path, body)
	if err != nil {
		return nil, &githubError{0, "GitHub request is invalid."}
	}
	req.Header.Set("Authorization", "Bearer "+who.token)
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "branvil/"+base.BuildVersion())
	if value != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		// Transport errors may contain the request URL or peer-supplied text.
		key := "integrations.branvil.api.github_unreachable"
		var dns *net.DNSError
		var timeout net.Error
		switch {
		case errors.As(err, &timeout) && timeout.Timeout():
			key = "integrations.branvil.api.github_timeout"
		case errors.As(err, &dns):
			key = "integrations.branvil.api.github_dns"
		case errors.Is(err, syscall.ECONNREFUSED):
			key = "integrations.branvil.api.github_refused"
		case githubTLSFailure(err):
			key = "integrations.branvil.api.github_tls"
		}
		return nil, &githubError{0, base.T("en", key)}
	}
	return resp, nil
}

func githubTLSFailure(err error) bool {
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	if errors.As(err, &certificate) || errors.As(err, &record) {
		return true
	}
	// TLS over TCP wraps alerts in net.OpError with a private cause.
	// An HTTPS proxy can add another operation around the alert.
	for {
		op, ok := errors.AsType[*net.OpError](err)
		if !ok {
			return false
		}
		if op.Op == "remote error" || op.Op == "local error" {
			return true
		}
		err = op.Err
	}
}

func githubFailure(resp *http.Response, token string) error {
	status := resp.StatusCode
	if status == 429 || status == 403 && (resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "") {
		until := ""
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			until = " until " + formatTime(time.Unix(reset, 0))
		}
		return &githubError{429, "GitHub's rate limit for the account is used up" + until + "; try again later."}
	}
	message := fmt.Sprintf("GitHub answered %d", status)
	switch status {
	case 401:
		message = "GitHub refused the token"
	case 403:
		message = "GitHub refused the request (permissions or rate limit)"
	case 404:
		message = "GitHub has no such resource, or the token cannot see it"
	}
	var body struct{ Message string }
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) == nil && body.Message != "" {
		return &githubError{status, message + ": " + redactUpstream(body.Message, token)}
	}
	return &githubError{status, message + "."}
}

func githubDecode(body []byte, out any) error {
	if err := json.Unmarshal(body, out); err != nil {
		return &githubError{0, base.ResponseDecodeError("", "GitHub", err).Error()}
	}
	return nil
}

func githubBody(resp *http.Response) ([]byte, error) {
	const limit = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return nil, &githubError{0, "Could not read GitHub's response."}
	}
	return body, nil
}

func (g *githubHost) get(ctx context.Context, who upstreamUser, path string, out any) error {
	key := githubCacheKey{who.member, path}
	g.mu.Lock()
	cached := g.cache[key]
	g.mu.Unlock()
	resp, err := g.request(ctx, http.MethodGet, who, path, cached.etag, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 304 {
		if cached.etag == "" {
			return &githubError{304, "GitHub answered 304 to a first read."}
		}
		return githubDecode(cached.body, out)
	}
	if resp.StatusCode/100 != 2 {
		if resp.StatusCode == 404 {
			g.mu.Lock()
			delete(g.cache, key)
			g.mu.Unlock()
		}
		return githubFailure(resp, who.token)
	}
	body, err := githubBody(resp)
	if err != nil {
		return err
	}
	if err = githubDecode(body, out); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if etag := resp.Header.Get("ETag"); etag != "" {
		if len(g.cache) >= 1024 {
			clear(g.cache)
		}
		g.cache[key] = githubCacheEntry{etag, body}
	} else {
		delete(g.cache, key)
	}
	return nil
}

func (g *githubHost) send(ctx context.Context, method string, who upstreamUser, path string, value, out any) error {
	resp, err := g.request(ctx, method, who, path, "", value)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return githubFailure(resp, who.token)
	}
	body, err := githubBody(resp)
	if err != nil {
		return err
	}
	return githubDecode(body, out)
}

func (g *githubHost) check(ctx context.Context, member string, c upstreamCredential) (string, error) {
	if c.Token != nil {
		var user struct{ Login string }
		err := g.get(ctx, upstreamUser{member, *c.Token}, "/user", &user)
		if err == nil && user.Login == "" {
			err = &githubError{0, "GitHub sent no login."}
		}
		return user.Login, err
	}
	jwt, err := githubJWT(c.App, time.Now())
	if err != nil {
		return "", err
	}
	var app struct{ Slug string }
	if err = g.get(ctx, upstreamUser{member, jwt}, "/app", &app); err != nil {
		return "", err
	}
	if app.Slug == "" {
		return "", &githubError{0, "GitHub sent no slug."}
	}
	if _, err = g.token(ctx, c); err != nil {
		return "", err
	}
	return app.Slug + "[bot]", nil
}

func (g *githubHost) token(ctx context.Context, c upstreamCredential) (string, error) {
	if c.Token != nil {
		return *c.Token, nil
	}
	key := sha256.Sum256(mustJSON(c.App))
	unlock, err := g.renew.lock(ctx, string(key[:]))
	if err != nil {
		return "", err
	}
	defer unlock()
	g.mu.Lock()
	kept := g.installations[key]
	g.mu.Unlock()
	if time.Until(kept.Expires) > 5*time.Minute {
		return kept.Token, nil
	}
	jwt, err := githubJWT(c.App, time.Now())
	if err != nil {
		return "", err
	}
	path := "/app/installations/" + c.App.InstallationID + "/access_tokens"
	var token installationToken
	if err = g.send(ctx, http.MethodPost, upstreamUser{token: jwt}, path, struct{}{}, &token); err != nil {
		return "", err
	}
	if token.Token == "" || token.Expires.IsZero() {
		return "", &githubError{0, "GitHub sent no installation token."}
	}
	g.mu.Lock()
	if len(g.installations) >= 1024 {
		clear(g.installations)
	}
	g.installations[key] = token
	g.mu.Unlock()
	return token.Token, nil
}

func (g *githubHost) branchTip(ctx context.Context, who upstreamUser, repository, branch string) (string, error) {
	path := "/repos/" + repository + "/git/ref/heads/" + githubEscape(branch, true)
	var body json.RawMessage
	err := g.get(ctx, who, path, &body)
	if e, ok := err.(*githubError); ok && e.status == 404 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(body) > 0 && body[0] == '[' {
		return "", nil
	}
	var ref struct{ Object struct{ SHA string } }
	if err = githubDecode(body, &ref); err != nil {
		return "", err
	}
	if !oid(ref.Object.SHA) {
		return "", &githubError{0, "GitHub sent an invalid branch tip."}
	}
	return ref.Object.SHA, nil
}

// githubEscape leaves only unreserved bytes, and branch path delimiters.
func githubEscape(value string, path bool) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.ContainsRune("-._~", rune(b)) || path && b == '/' {
			out.WriteByte(b)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hex[b>>4])
		out.WriteByte(hex[b&15])
	}
	return out.String()
}

func githubRSAKey(raw string) *rsa.PrivateKey {
	start, ok := strings.CutPrefix(strings.TrimSpace(raw), "-----BEGIN ")
	if !ok {
		return nil
	}
	label, body, ok := strings.Cut(start, "-----")
	if !ok {
		return nil
	}
	body, ok = strings.CutSuffix(body, "-----END "+label+"-----")
	if !ok {
		return nil
	}
	der, err := base64.StdEncoding.Strict().DecodeString(strings.Join(strings.Fields(body), ""))
	if err != nil {
		return nil
	}
	switch label {
	case "RSA PRIVATE KEY":
		key, _ := x509.ParsePKCS1PrivateKey(der)
		return key
	case "PRIVATE KEY":
		parsed, _ := x509.ParsePKCS8PrivateKey(der)
		key, _ := parsed.(*rsa.PrivateKey)
		return key
	default:
		return nil
	}
}
