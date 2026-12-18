package auth

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/protocol"
)

type Role string

const (
	Backup           Role = "backup"
	Owner            Role = "owner"
	Member           Role = "member"
	Runner           Role = "runner"
	maxApplications       = 32
	approvalLifetime      = 5 * time.Minute
)

var ErrApplication = errors.New("invalid or expired machine application")

type Machine struct {
	BackupState *BackupState `json:"backup_state,omitempty"`
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Key         string       `json:"key"`
	Roles       []Role       `json:"roles"`
	LastSeen    string       `json:"last_seen"`
	PausedAt    string       `json:"paused_at,omitzero"`
	Detached    bool         `json:"detached"`
	Generation  string       `json:"generation"`
}

// RunnerName is the CI runner a machine with the runner role joins as; ""
// for a machine without the role or one that is paused.
func (m Machine) RunnerName() string {
	if !slices.Contains(m.Roles, Runner) || m.PausedAt != "" {
		return ""
	}
	return "runner-" + m.ID[:32]
}

type Application struct {
	Machine
	Code    string `json:"code"`
	expires time.Time
	result  chan string
}

// KeyIdentity accepts only canonical OpenSSH Ed25519 public key blobs.
func KeyIdentity(key string) (id, code string, ok bool) {
	if len(key) != 68 {
		return
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(key)
	if err != nil || len(blob) != 51 || string(blob[:19]) != "\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" {
		return
	}
	hash := sha256.Sum256(blob)
	short := base32.StdEncoding.EncodeToString(hash[:5])
	return hex.EncodeToString(hash[:]), short[:4] + "-" + short[4:], true
}

func (a *Auth) expire() {
	for code, r := range a.requests {
		if !a.now().Before(r.expires) {
			close(r.result)
			delete(a.requests, code)
		}
	}
}

// Apply starts one approval per fingerprint. Only the authenticated SSH
// command that started it receives the exchange grant.
func (a *Auth) Apply(key, name string) (string, <-chan string, error) {
	id, code, ok := KeyIdentity(key)
	if !ok || len(name) == 0 || len(name) > 128 || strings.ContainsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-", r)
	}) {
		return "", nil, ErrApplication
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	m := a.records.Machines[id]
	if m.Detached || len(a.requests) >= maxApplications || a.requests[code] != nil {
		return "", nil, ErrApplication
	}
	if a.requests == nil {
		a.requests = map[string]*Application{}
	}
	m.ID, m.Name, m.Key = id, name, key
	r := &Application{Machine: m, Code: code, expires: a.now().Add(approvalLifetime), result: make(chan string, 1)}
	a.requests[code] = r
	return code, r.result, nil
}

func (a *Auth) Machines() ([]Machine, []Application) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	machines := []Machine{}
	pending := []Application{}
	for _, m := range a.records.Machines {
		if !m.Detached {
			m.Roles = slices.Clone(m.Roles)
			if m.BackupState != nil {
				b := *m.BackupState
				b.Reason = b.warning(a.now(), a.records.Schedule.defaults())
				m.BackupState = &b
			}
			machines = append(machines, m)
		}
	}
	for _, r := range a.requests {
		v := *r
		v.Roles = slices.Clone(v.Roles)
		pending = append(pending, v)
	}
	slices.SortFunc(machines, func(x, y Machine) int { return strings.Compare(x.ID, y.ID) })
	slices.SortFunc(pending, func(x, y Application) int { return strings.Compare(x.Code, y.Code) })
	return machines, pending
}

// Decide rejects with nil roles. A fresh generation prevents reuse of
// an outstanding grant after a role change.
func (a *Auth) Decide(code string, roles []Role) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	r := a.requests[code]
	if r == nil {
		return ErrApplication
	}
	if roles != nil {
		if len(roles) == 0 {
			return ErrApplication
		}
		for i, role := range roles {
			if (role != Owner && role != Member && role != Runner && role != Backup) || slices.Contains(roles[:i], role) {
				return ErrApplication
			}
		}
		m := r.Machine
		m.PausedAt = ""
		m.Generation = randomHex(16)
		m.Roles = slices.Clone(roles)
		if !slices.Contains(roles, Backup) {
			m.BackupState = nil
		} else if m.BackupState == nil {
			m.BackupState = &BackupState{Since: a.now()}
		}
		m.LastSeen = iso(a.now())
		if err := a.replaceMachine(m); err != nil {
			return err
		}
		r.result <- a.grants.Issue(m.Generation, a.now())
	}
	delete(a.requests, code)
	close(r.result)
	return nil
}

func (a *Auth) replaceMachine(m Machine) error {
	kept := a.records.clone()
	kept.Machines[m.ID] = m
	old := a.records.Machines[m.ID]
	if err := a.save(kept); err != nil {
		return err
	}
	if ch := a.forwards[m.ID]; ch != nil && old.Generation != m.Generation {
		close(ch)
		delete(a.forwards, m.ID)
	}
	return nil
}

func (a *Auth) Detach(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	m, ok := a.records.Machines[id]
	if !ok {
		return ErrApplication
	}
	m.Detached = true
	m.Generation = ""
	m.Roles = nil
	if err := a.replaceMachine(m); err != nil {
		return err
	}
	for code, r := range a.requests {
		if r.ID == id {
			delete(a.requests, code)
			close(r.result)
		}
	}
	return nil
}

func (a *Auth) exchange(grant string) (Machine, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	generation, ok := a.grants.Take(grant, a.now())
	if ok {
		for _, m := range a.records.Machines {
			if !m.Detached && m.PausedAt == "" && m.Generation == generation {
				m.Roles = slices.Clone(m.Roles)
				return m, nil
			}
		}
	}
	return Machine{}, ErrApplication
}

func (a *Auth) AuthorizedKey(key, command, port string) string {
	id, _, ok := KeyIdentity(key)
	if !ok {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	m, known := a.records.Machines[id]
	if m.Detached {
		return ""
	}
	options, comment := "restrict", ""
	if known && m.PausedAt == "" {
		comment = " " + m.forwardID()
		options += `,port-forwarding,permitopen="127.0.0.1:` + port + `"`
	}
	return options + `,command="` + command + " " + key + `" ssh-ed25519 ` + key + comment
}

// The helper needs to distinguish approvals without receiving the credential.
func (m Machine) forwardID() string {
	sum := sha256.Sum256([]byte("forward:" + m.Generation))
	return hex.EncodeToString(sum[:])
}

// permits is called with mu held. A generation is never reused.
func (a *Auth) permits(generation string, roles ...Role) bool {
	if generation == "" {
		return false
	}
	for _, m := range a.records.Machines {
		if m.Detached || m.PausedAt != "" || m.Generation != generation {
			continue
		}
		for _, role := range roles {
			if slices.Contains(m.Roles, role) {
				// Count authenticated traffic, never an unsigned sshd key probe.
				last, _ := time.Parse(time.RFC3339Nano, m.LastSeen)
				if now := a.now(); now.Sub(last) >= time.Minute {
					m.LastSeen = iso(now)
					_ = a.replaceMachine(m)
				}
				return true
			}
		}
	}
	return false
}

func (a *Auth) Redeem(grant string) (Machine, string, error) {
	m, err := a.exchange(grant)
	if err != nil {
		return Machine{}, "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.permits(m.Generation, Owner, Member, Runner, Backup) {
		return Machine{}, "", ErrApplication
	}
	id, digest, text := newToken()
	kept := a.records.clone()
	kept.Tokens[id] = token{"machine:" + m.Generation, digest, iso(a.now())}
	if err := a.save(kept); err != nil {
		return Machine{}, "", err
	}
	return m, text, nil
}

// MachineGeneration returns only an authenticated machine identity. An
// expired generation still identifies a revoked credential for diagnostics.
func (a *Auth) MachineGeneration(header http.Header) string {
	return a.generation(header, "machine:")
}
func (a *Auth) generation(header http.Header, prefix string) string {
	values := header.Values("Authorization")
	if len(values) != 1 || !loopbackauth.VisibleASCII(values[0]) {
		return ""
	}
	scheme, text, _ := strings.Cut(values[0], " ")
	id, secret, ok := protocol.ParseToken(text)
	if !ok || !asciiEqualFold(scheme, "bearer") {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.records.Tokens[id]
	generation, matched := strings.CutPrefix(t.Label, prefix)
	if !ok || !matched || !loopbackauth.DigestMatches(secret, t.Digest) {
		return ""
	}
	return generation
}

func (a *Auth) Allows(generation string, roles ...Role) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.permits(generation, roles...)
}

// MachineLink binds the resulting browser cookie to the requesting
// machine, even when the request used an existing browser session.
func (a *Auth) MachineLink(header http.Header, next string) (EntryLink, bool) {
	if a.Authenticate(http.MethodPost, header, false) != 0 {
		return EntryLink{}, false
	}
	generation := a.MachineGeneration(header)
	if generation != "" {
		if !a.Allows(generation, Owner) {
			return EntryLink{}, false
		}
	} else if len(header.Values("Authorization")) == 0 {
		cookie, ok := loopbackauth.CookieValue(header, a.cookie)
		if !ok {
			return EntryLink{}, false
		}
		a.mu.Lock()
		s, found := a.records.Sessions[loopbackauth.Digest(cookie)]
		a.mu.Unlock()
		if !found {
			return EntryLink{}, false
		}
		generation = s.Generation
	}
	return a.entryLink(next, generation), true
}

// BrowserRole applies an additional role check after session and CSRF validation.
func (a *Auth) BrowserRole(header http.Header, role Role) bool {
	cookie, ok := loopbackauth.CookieValue(header, a.cookie)
	if !ok {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.records.Sessions[loopbackauth.Digest(cookie)]
	return ok && (s.Generation == "" || a.permits(s.Generation, role))
}

// Resume preserves credentials only for the machine reviewed by the owner.
func (a *Auth) Resume(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	m, ok := a.records.Machines[id]
	if !ok || m.Detached || m.PausedAt == "" {
		return ErrApplication
	}
	m.PausedAt = ""
	return a.replaceMachine(m)
}

func (a *Auth) RequestGeneration(header http.Header) (string, bool) {
	if len(header.Values("Authorization")) != 0 {
		return a.MachineGeneration(header), true
	}
	cookie, ok := loopbackauth.CookieValue(header, a.cookie)
	if !ok {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, found := a.records.Sessions[loopbackauth.Digest(cookie)]
	return s.Generation, found
}

func (a *Auth) Download(grant string) bool {
	generation, ok := a.grants.Peek(grant, a.now())
	return ok && a.Allows(generation, Owner, Member, Runner, Backup)
}
