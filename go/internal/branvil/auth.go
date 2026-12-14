package branvil

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
)

// Members' credentials and permissions: tokens (stored as SHA-256 only and
// compared in constant time), the host's owner credentials, and the checks of
// what a member's kind may do.

const (
	tokenPrefix   = "bvt_"
	gitWriteScope = "push-"
	runnerScope   = "runner-"
)

// Host is the embedding host's authentication. Its owner is Branvil's
// owner: the host's owner Bearer token and its browser session both identify
// them.
type Host interface {
	// CheckSession is the live session's CSRF value, checking csrf, the
	// value a write sent (nil for a read). It fails with ErrUnauthorized or
	// ErrCSRFMismatch.
	CheckSession(cookie string, csrf *string) (string, error)
	// OwnerToken is whether token is the host owner's Bearer token.
	OwnerToken(token string) bool
	MachineAllowed(generation string, runner bool) bool
	MachineRunners() map[string]string
	// RunnerClient answers the host's client release for target to a
	// runner: the manifest, or with binary the executable.
	RunnerClient(w http.ResponseWriter, r *http.Request, target string, binary bool)
}

// The ways a host refuses a session.
var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrCSRFMismatch = errors.New("csrf mismatch")
)

// caller is the authenticated member of a request.
type caller struct {
	member *Member
}

func (c *caller) name() string { return c.member.Name }

func (c *caller) isOwner() bool { return c.member.Kind == MemberOwner }

// requireAgentOrOwner: the owner and agents read and work on every
// repository, its tickets, and its pull requests; a runner uses the runner
// API only.
func (c *caller) requireAgentOrOwner() error {
	if c.member.Kind == MemberRunner {
		return errForbidden("A runner uses only the runner API.")
	}
	return nil
}

func (c *caller) requireOwner() error {
	if !c.isOwner() {
		return errForbidden("Only the owner may do this.")
	}
	return nil
}

// requireSelfOrOwner: a member reads and manages its own record and tokens;
// only the owner those of others.
func (c *caller) requireSelfOrOwner(name string) error {
	if fold(name) == fold(c.name()) {
		return nil
	}
	return c.requireOwner()
}

// issueToken creates a token for a member inside a write transaction and
// returns the stored record and the token text (shown once).
func issueToken(w *store.Writer, member, label string) (*Token, string, error) {
	return issueScopedToken(w, member, label, "")
}

// Scope is part of the indexed ID, so changing it invalidates a credential.
func issueScopedToken(w *store.Writer, member, label, scope string) (*Token, string, error) {
	id := scope + strings.ToLower(newULID().String())
	secret := loopbackauth.RandomSecret(32)
	token := &Token{
		ID: "tok_" + id, Member: fold(member), Label: label,
		Hash: loopbackauth.Digest(secret), CreatedAt: now(),
	}
	if err := putIndexed(w, store.Tokens, idKey(token.ID), nil, token, tokenIndex(token)); err != nil {
		return nil, "", err
	}
	return token, tokenPrefix + id + "_" + secret, nil
}

// revoke deletes a token record and its index entry.
func revoke(w *store.Writer, token *Token) error {
	if _, err := w.Del(store.Tokens, idKey(token.ID)); err != nil {
		return err
	}
	return reindex(w, tokenIndex(token), nil)
}

// revokeAll revokes every token of member, or only those with label when it
// is given.
func revokeAll(w *store.Writer, member string, label *string) error {
	keys, err := w.PrefixKeys(store.IxMemberTokens, store.Key{}.S(fold(member)))
	if err != nil {
		return err
	}
	for _, k := range keys {
		parts, ok := store.DecodeKey(k, "ss")
		if !ok {
			continue
		}
		var t Token
		found, err := w.Get(store.Tokens, idKey(parts[1].Str), &t)
		if err != nil {
			return err
		}
		if found && (label == nil || t.Label == *label) {
			if err := revoke(w, &t); err != nil {
				return err
			}
		}
	}
	return nil
}

// autoLabel is the label of the automatic runner's token.
const autoLabel = "auto"

// isReservedLabel: Branvil issues these labels itself, never through the
// tokens endpoint.
func isReservedLabel(label string) bool { return label == autoLabel }

// owner is the member the service creates when it first opens its data.
func owner(r *store.Reader) (*Member, error) {
	members, err := store.PrefixAll[Member](r, store.Members, nil)
	if err != nil {
		return nil, err
	}
	for i := range members {
		if members[i].Kind == MemberOwner {
			return &members[i], nil
		}
	}
	return nil, errInternal("there is no owner")
}

// parseToken splits `bvt_<id>_<secret>` into the stored token id and the
// secret.
func parseToken(text string) (string, string, bool) {
	rest, ok := strings.CutPrefix(text, tokenPrefix)
	if !ok {
		return "", "", false
	}
	id, secret, found := strings.Cut(rest, "_")
	if !found || id == "" || secret == "" {
		return "", "", false
	}
	return "tok_" + id, secret, true
}

// checkToken looks up the member a token belongs to.
func checkToken(r *store.Reader, text string) (*Member, *Token, error) {
	id, secret, ok := parseToken(text)
	if !ok {
		return nil, nil, nil
	}
	var token Token
	found, err := r.Get(store.Tokens, idKey(id), &token)
	if err != nil || !found || !loopbackauth.DigestMatches(secret, token.Hash) {
		return nil, nil, err
	}
	var member Member
	found, err = r.Get(store.Members, memberKey(token.Member), &member)
	if err != nil || !found {
		return nil, nil, err
	}
	if member.Kind == MemberRunner && !strings.HasPrefix(token.ID, "tok_"+runnerScope) {
		return nil, nil, nil
	}
	return &member, &token, nil
}

// authenticateToken authenticates a token and records its use (at most
// once a minute).
func (a *App) authenticateFor(text string, allowGitRead bool) (*Member, error) {
	var member *Member
	var token *Token
	err := a.Store.Read(func(r *store.Reader) (err error) {
		member, token, err = checkToken(r, text)
		return err
	})
	if err != nil {
		return nil, err
	}
	// Retire unbound device credentials. Only fetch and the credential helper
	// identity check accept the read-only kind.
	if member == nil {
		return nil, errUnauthorized()
	}
	if strings.HasPrefix(token.ID, "tok_"+gitReadScope) {
		if !allowGitRead {
			return nil, errUnauthorized()
		}
	} else if member.Kind == MemberOwner && strings.HasPrefix(token.Label, deviceGitPrefix) {
		return nil, errUnauthorized()
	}
	if generation, _, bound := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(token.ID, "tok_"+gitReadScope), "tok_"+runnerScope), "."); bound {
		if a.host == nil || !a.host.MachineAllowed(generation, member.Kind == MemberRunner) {
			return nil, errUnauthorized()
		}
	}
	if a.touchToken(token.ID) {
		// Bookkeeping only: the request does not wait behind other writers
		// for it, and a closing service skips it.
		go func() {
			if !a.operations.TryRLock() {
				return
			}
			defer a.operations.RUnlock()
			at := now()
			err := a.Store.Write(func(w *store.Writer) error {
				var t Token
				found, err := w.Get(store.Tokens, idKey(token.ID), &t)
				if err != nil || !found {
					return err
				}
				t.LastUsedAt = &at
				return w.Put(store.Tokens, idKey(token.ID), &t)
			})
			if err != nil {
				slog.Warn("token use not recorded: " + err.Error())
			}
		}()
	}
	return member, nil
}

// authenticate authenticates an API request: a member's Bearer token, the
// host owner's Bearer token, or the host's browser session (with the CSRF
// header on anything but GET and HEAD).
func (a *App) authenticate(req *http.Request) (*caller, error) {
	if value := req.Header.Values("Authorization"); len(value) > 0 {
		token, ok := strings.CutPrefix(value[0], "Bearer ")
		if !ok {
			return nil, errUnauthorized()
		}
		token = strings.TrimSpace(token)
		if !strings.HasPrefix(token, tokenPrefix) && a.host != nil && a.host.OwnerToken(token) {
			m, err := a.readOwner()
			return &caller{m}, err
		}
		m, err := a.authenticateFor(token, req.Method == http.MethodGet && req.URL.Path == APIPrefix+"/me")
		if err != nil {
			return nil, err
		}
		return &caller{m}, nil
	}
	m, _, err := a.hostSession(req)
	if err != nil {
		return nil, err
	}
	return &caller{m}, nil
}

func (a *App) readOwner() (*Member, error) {
	var m *Member
	err := a.Store.Read(func(r *store.Reader) (err error) {
		m, err = owner(r)
		return err
	})
	return m, err
}

// hostSession resolves a host browser session without accepting a Bearer
// credential, and gives its CSRF value.
func (a *App) hostSession(req *http.Request) (*Member, string, error) {
	if a.host == nil {
		return nil, "", errUnauthorized()
	}
	var csrf *string
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		sent := req.Header.Get(loopbackauth.CSRFHeader)
		csrf = &sent
	}
	value, err := a.host.CheckSession(strings.Join(req.Header.Values("Cookie"), "; "), csrf)
	switch {
	case errors.Is(err, ErrCSRFMismatch):
		return nil, "", newError(http.StatusForbidden, "csrf_mismatch",
			"The X-GuildBotics-CSRF header does not match the current session.")
	case err != nil:
		return nil, "", errUnauthorized()
	}
	m, err := a.readOwner()
	return m, value, err
}

func machineScope(scope, generation string) string {
	if generation == "" {
		return scope
	}
	return scope + generation + "."
}
