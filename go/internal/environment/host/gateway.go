package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

// Provider is the inference provider a credential gateway relays to.
type Provider int

const (
	OpenAI Provider = iota
	Anthropic
	Gemini
	Jev
)

// CredentialHeader is the header the provider takes its credential in.
func (p Provider) CredentialHeader() string {
	switch p {
	case Anthropic:
		return "X-Api-Key"
	case Gemini:
		return "X-Goog-Api-Key"
	}
	return "Authorization"
}

// Route is a method and a path a gateway relays. Path is on the policy's
// origin, or an absolute http(s) URL pinning its own; a Path ending in "/*"
// covers the paths of one or more components below it.
type Route struct {
	Method, Path string
}

// Policy is where a gateway may relay a guest's request. It comes from the
// resolved catalog, never from the guest's request.
type Policy struct {
	Provider Provider
	Origin   string
	Routes   []Route
}

// Target is the URL the gateway relays a request for pathAndQuery to;
// false when no route covers it.
func (p Policy) Target(method, pathAndQuery string) (string, bool) {
	path, _, _ := strings.Cut(pathAndQuery, "?")
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.Contains(path, "..") ||
		strings.ContainsAny(path, `%#\`) {
		return "", false
	}
	for _, route := range p.Routes {
		if route.Method != method {
			continue
		}
		origin, configured := p.Origin, route.Path
		if strings.HasPrefix(configured, "https://") || strings.HasPrefix(configured, "http://") {
			pinned, err := base.ParseURL(configured)
			if err != nil {
				return "", false
			}
			origin, configured = pinned.Origin(), pinned.Path()
		}
		if !covers(configured, path) {
			continue
		}
		parsed, err := base.ParseURL(origin)
		if err != nil || !validOrigin(parsed) {
			return "", false
		}
		return strings.TrimRight(origin, "/") + pathAndQuery, true
	}
	return "", false
}

func covers(configured, path string) bool {
	prefix, wildcard := strings.CutSuffix(configured, "/*")
	if !wildcard {
		return path == configured
	}
	suffix, under := strings.CutPrefix(path, prefix+"/")
	if !under {
		return false
	}
	for segment := range strings.SplitSeq(suffix, "/") {
		if segment == "" || strings.IndexFunc(segment, func(r rune) bool {
			return !(r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
				strings.ContainsRune("._~@:+-", r)))
		}) >= 0 {
			return false
		}
	}
	return true
}

func validOrigin(u *base.URL) bool {
	_, query := u.Query()
	_, fragment := u.Fragment()
	return (u.Scheme() == "http" || u.Scheme() == "https") && u.Host() != "" && !query && !fragment &&
		u.Username() == "" && u.Password() == "" && u.Path() == "/"
}

// droppedHeaders are hop-by-hop, framing and credential headers, which the
// gateway never relays from a guest.
var droppedHeaders = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Host", "Authorization",
	"X-Api-Key", "X-Goog-Api-Key", "Cookie", "Content-Length", "Accept-Encoding"}

// Headers are the headers to relay a guest's request with: the supplied
// ones less what droppedHeaders and Connection name, with the real token
// and an uncompressed answer asked for. Go's own User-Agent is not added.
func (p Policy) Headers(supplied http.Header, token string) http.Header {
	headers := http.Header{}
	for name, values := range supplied {
		name = http.CanonicalHeaderKey(name)
		if !slices.Contains(droppedHeaders, name) {
			for _, value := range values {
				if utf8.ValidString(value) {
					headers.Set(name, value)
				}
			}
		}
	}
	for name, values := range supplied {
		if http.CanonicalHeaderKey(name) != "Connection" {
			continue
		}
		for _, value := range values {
			for named := range strings.SplitSeq(value, ",") {
				headers.Del(strings.TrimSpace(named))
			}
		}
	}
	if _, ok := headers["User-Agent"]; !ok {
		headers["User-Agent"] = []string{""}
	}
	headers.Set("Accept-Encoding", "identity")
	credential := token
	if p.Provider == OpenAI || p.Provider == Jev {
		credential = "Bearer " + token
	}
	headers.Set(p.Provider.CredentialHeader(), credential)
	return headers
}

// Leases lend a command's guest the stand-in token its gateway admits. A
// new lease ends the one before it, so a late request of an earlier turn
// never gets this turn's token or answer.
type Leases struct {
	mu         sync.Mutex
	generation uint64
	current    uint64 // the generation lent; 0 when none
	standIn    string
	context    context.Context
	cancel     context.CancelFunc
}

// Lease is one lending of a stand-in token.
type Lease struct {
	Generation uint64
	StandIn    string
	owner      *Leases
}

// Lend lends a new random stand-in token.
func (l *Leases) Lend() *Lease {
	token := make([]byte, 16)
	_, _ = rand.Read(token)
	return l.LendToken(hex.EncodeToString(token))
}

// LendToken lends standIn.
func (l *Leases) LendToken(standIn string) *Lease {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.revoke()
	l.context, l.cancel = context.WithCancel(context.Background())
	l.generation++
	l.current, l.standIn = l.generation, standIn
	return &Lease{Generation: l.generation, StandIn: standIn, owner: l}
}

// Authorize is the generation presented is lent in; false when it is not
// the token lent now.
func (l *Leases) Authorize(presented string) (uint64, bool) {
	generation, ctx := l.request(presented)
	return generation, ctx != nil
}

func (l *Leases) request(presented string) (uint64, context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current == 0 || !equalTokens(l.standIn, presented) {
		return 0, nil
	}
	return l.current, l.context
}

// Revoke ends the lease lent now.
func (l *Leases) Revoke() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.revoke()
}

func (l *Leases) revoke() {
	if l.cancel != nil {
		l.cancel()
		l.context, l.cancel = nil, nil
	}
	l.current, l.standIn = 0, ""
}

// Accepts reports whether presented is still lent in generation.
func (l *Leases) Accepts(generation uint64, presented string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current != 0 && l.current == generation && equalTokens(l.standIn, presented)
}

// Active reports whether the lease is still the one lent.
func (l *Lease) Active() bool { return l.owner.Accepts(l.Generation, l.StandIn) }

// Release ends the lease, unless a later one replaced it.
func (l *Lease) Release() {
	l.owner.mu.Lock()
	defer l.owner.mu.Unlock()
	if l.owner.current == l.Generation {
		l.owner.revoke()
	}
}

func equalTokens(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// Mask hides a token in a streamed answer, holding back an end of a chunk
// that may begin the token until the next chunk tells.
type Mask struct {
	secret, pending []byte
}

// NewMask hides secret.
func NewMask(secret string) *Mask { return &Mask{secret: []byte(secret)} }

// Feed is chunk with the token masked, less what it holds back; finish
// gives back all it holds.
func (m *Mask) Feed(chunk []byte, finish bool) []byte {
	m.pending = append(m.pending, chunk...)
	var output []byte
	offset := 0
	for offset < len(m.pending) {
		rest := m.pending[offset:]
		switch {
		case len(m.secret) > 0 && bytes.HasPrefix(rest, m.secret):
			output = append(output, bytes.Repeat([]byte{'*'}, len(m.secret))...)
			offset += len(m.secret)
		case !finish && bytes.HasPrefix(m.secret, rest):
			m.pending = m.pending[:copy(m.pending, rest)]
			return output
		default:
			output = append(output, rest[0])
			offset++
		}
	}
	m.pending = m.pending[:0]
	return output
}
