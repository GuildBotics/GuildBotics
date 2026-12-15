// Package auth is who may use the server and how a browser or an app comes
// to be one of them, in the files the Python version keeps: whoever can read
// the owner token file is the owner and can ask for an entry link, a
// single-use code a browser exchanges for its session cookie; an app on
// another machine exchanges its one-time approval code for a token. Tokens and
// sessions are kept in <data>/server/<port>/auth.json, only as digests; the
// single-use codes only in memory, so a restart spends them.
package auth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/protocol"
)

const (
	// SessionLifetime is how long a browser session lasts, however much it
	// is used.
	SessionLifetime = 30 * 24 * time.Hour
	// cookiePrefix is followed by the port: a browser sends a cookie to
	// every port of a host, so one name would let the servers of two ports
	// end each other's sessions.
	cookiePrefix = "guildbotics_session"
	ownerLabel   = "owner-file"

	recordsFile = "auth.json"
)

type token struct {
	Label     string `json:"label"`
	Digest    string `json:"digest"`
	CreatedAt string `json:"created_at"`
}

type session struct {
	Bound      bool    `json:"bound,omitzero"`
	Generation string  `json:"generation,omitzero"`
	CSRF       string  `json:"csrf"`
	ExpiresAt  float64 `json:"expires_at"`
}

// records are auth.json: the tokens by id, the sessions by the digest of
// their cookie.
type records struct {
	Schedule Schedule           `json:"schedule,omitzero"`
	Machines map[string]Machine `json:"machines,omitzero"`
	Tokens   map[string]token   `json:"tokens,omitzero"`
	Sessions map[string]session `json:"sessions,omitzero"`
}

func (r records) clone() records {
	c := records{Schedule: r.Schedule, Tokens: make(map[string]token, len(r.Tokens)), Sessions: make(map[string]session, len(r.Sessions))}
	for id, t := range r.Tokens {
		c.Tokens[id] = t
	}
	for id, s := range r.Sessions {
		c.Sessions[id] = s
	}
	c.Machines = maps.Clone(r.Machines)
	if c.Machines == nil {
		c.Machines = make(map[string]Machine)
	}
	return c
}

// Denied is why a request was not let through; 0 lets it through.
type Denied int

const (
	Unauthorized Denied = iota + 1
	CSRFMismatch
)

// UnreadableRecordsError is an auth.json that exists but is not readable as
// the records: the server stops rather than forget every token and session.
type UnreadableRecordsError struct {
	Path string
	Err  error
}

func (e *UnreadableRecordsError) Error() string { return e.Path + ": " + e.Err.Error() }
func (e *UnreadableRecordsError) Unwrap() error { return e.Err }

// Sentence says so in language.
func (e *UnreadableRecordsError) Sentence(language string) string {
	return base.T(language, "runtime.service_lock.auth_records_unreadable", "path", e.Path, "reason", e.Err.Error())
}

// Auth is the credentials of the server on one port.
type Auth struct {
	baseURL, cookie, dir string
	now                  func() time.Time

	mu       sync.Mutex
	records  records
	requests map[string]*Application
	forwards map[string]chan struct{}
	grants   loopbackauth.Codes[string]
	entries  loopbackauth.Codes[string]
}

// Open is the credentials of the server on port, under data, read at the
// time now gives; the owner token file is made to hold a token that
// authenticates.
func Open(data string, port int, now func() time.Time) (*Auth, error) {
	dir := protocol.CredentialsDir(data, port)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	a := &Auth{
		baseURL: "http://127.0.0.1:" + strconv.Itoa(port),
		cookie:  cookiePrefix + "_" + strconv.Itoa(port),
		dir:     dir,
		now:     now,
		records: records{Tokens: map[string]token{}, Sessions: map[string]session{}},
	}
	path := filepath.Join(dir, recordsFile)
	text, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, &UnreadableRecordsError{path, err}
	default:
		var read records
		if err := base.DecodeJSON(text, &read, json.RejectUnknownMembers(true)); err != nil {
			return nil, &UnreadableRecordsError{path, err}
		}
		a.records = read.clone()
		for id, t := range a.records.Tokens {
			if t.Label != ownerLabel && !strings.HasPrefix(t.Label, "machine:") && !strings.HasPrefix(t.Label, "backup:") {
				delete(a.records.Tokens, id)
			}
		}
	}
	if err := a.keepOwnerToken(); err != nil {
		return nil, err
	}
	return a, nil
}

// BaseURL is the server's own URL, which requests must name.
func (a *Auth) BaseURL() string { return a.baseURL }

// CookieName is the name of the session cookie.
func (a *Auth) CookieName() string { return a.cookie }

// OwnerTokenPath is the owner token file.
func (a *Auth) OwnerTokenPath() string { return filepath.Join(a.dir, protocol.OwnerTokenFile) }

// Authenticate lets the owner through: a Bearer token of the owner file, or
// with allowApps an app's too, else the session cookie with that session's
// CSRF value on every write. A request with an Authorization header is
// decided by it alone.
func (a *Auth) Authenticate(method string, header http.Header, allowApps bool) Denied {
	if generation := a.MachineGeneration(header); generation != "" {
		if a.Allows(generation, Owner) || allowApps && a.Allows(generation, Member) {
			return 0
		}
		return Unauthorized
	}
	if values := header.Values("Authorization"); len(values) > 0 {
		scheme, token, _ := strings.Cut(values[0], " ")
		if !loopbackauth.VisibleASCII(values[0]) || !asciiEqualFold(scheme, "bearer") || !a.knownToken(token, allowApps) {
			return Unauthorized
		}
		return 0
	}
	return a.AuthenticateSession(method, header)
}

// AuthenticateSession lets a browser session through, its CSRF value
// required on every method but GET, HEAD and OPTIONS.
func (a *Auth) AuthenticateSession(method string, header http.Header) Denied {
	csrf, ok := a.SessionCSRF(header)
	if !ok {
		return Unauthorized
	}
	sent := header.Get(loopbackauth.CSRFHeader)
	if !loopbackauth.VisibleASCII(sent) {
		sent = ""
	}
	safe := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
	if !safe && !loopbackauth.CSRFMatches(sent, csrf) {
		return CSRFMismatch
	}
	return 0
}

// SessionCSRF is the CSRF value of the request's live session. A session
// lasts SessionLifetime however much it is used.
func (a *Auth) SessionCSRF(header http.Header) (string, bool) {
	cookie, ok := loopbackauth.CookieValue(header, a.cookie)
	if !ok {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.records.Sessions[loopbackauth.Digest(cookie)]
	if !ok || !s.Bound || s.ExpiresAt <= seconds(a.now()) || s.Generation != "" && !a.permits(s.Generation, Owner) {
		return "", false
	}
	return s.CSRF, true
}

// Proof is what only the holder of the token's digest can answer: a client
// asks it before it trusts the port with its token.
func (a *Auth) Proof(tokenID, nonce string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.records.Tokens[tokenID]
	if !ok {
		return "", false
	}
	return protocol.Proof(t.Digest, tokenID, nonce), true
}

// EntryLink is a single-use link into the screens.
type EntryLink struct {
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at"`
}

// EntryLink lands on next, a path of this server. The code travels in the
// URL's fragment, which a browser never sends.
func (a *Auth) EntryLink(next string) EntryLink {
	return a.entryLink(next, "")
}
func (a *Auth) entryLink(next, generation string) EntryLink {
	now := a.now()
	code := a.entries.Issue(generation, now)
	query := ""
	if next != "/" {
		u, _ := base.ParseURL("http://x/")
		u.AppendQueryPair("next", next)
		q, _ := u.Query()
		query = "?" + q
	}
	return EntryLink{a.baseURL + "/enter" + query + "#" + code, iso(now.Add(loopbackauth.CodeLifetime))}
}

// StartSession spends an entry code: the new session's cookie value and
// CSRF value, ok false for a code that is not live.
func (a *Auth) StartSession(code string) (cookie, csrf string, ok bool, err error) {
	now := a.now()
	generation, valid := a.entries.Take(code, now)
	if !valid {
		return "", "", false, nil
	}
	cookie, csrf = loopbackauth.RandomSecret(32), loopbackauth.RandomSecret(32)
	a.mu.Lock()
	defer a.mu.Unlock()
	if generation != "" && !a.permits(generation, Owner) {
		return "", "", false, nil
	}
	kept := a.records.clone()
	for digest, s := range kept.Sessions {
		if s.ExpiresAt <= seconds(now) {
			delete(kept.Sessions, digest)
		}
	}
	kept.Sessions[loopbackauth.Digest(cookie)] = session{true, generation, csrf, seconds(now.Add(SessionLifetime))}
	if err := a.save(kept); err != nil {
		return "", "", false, err
	}
	return cookie, csrf, true, nil
}

// ConsentID is the public ID of the app token the request authenticates
// with, "" for any other credential: the CLI authorization a run is asked
// by, which only it or the owner cancels.
func (a *Auth) ConsentID(header http.Header) string {
	values := header.Values("Authorization")
	if len(values) == 0 {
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
	if !ok || !strings.HasPrefix(t.Label, "machine:") || !loopbackauth.DigestMatches(secret, t.Digest) {
		return ""
	}
	return id
}

func (a *Auth) knownToken(text string, allowApps bool) bool {
	id, secret, ok := protocol.ParseToken(text)
	if !ok {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.records.Tokens[id]
	return ok && t.Label == ownerLabel &&
		loopbackauth.DigestMatches(secret, t.Digest)
}

// keepOwnerToken keeps a token in the owner file that authenticates. When
// the file is missing or does not (replaced, restored without it), its
// previous token is revoked and every session ends with it.
func (a *Auth) keepOwnerToken() error {
	path := a.OwnerTokenPath()
	if text, err := os.ReadFile(path); err == nil && a.knownToken(string(text), false) {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.records.clone()
	kept.Sessions = map[string]session{}
	kept.Tokens = map[string]token{}
	for id, t := range a.records.Tokens {
		if t.Label != ownerLabel {
			kept.Tokens[id] = t
		}
	}
	id, digest, text := newToken()
	kept.Tokens[id] = token{ownerLabel, digest, iso(a.now())}
	// The records first: a token file the records do not know would end
	// every session again at the next start.
	if err := a.save(kept); err != nil {
		return err
	}
	return base.AtomicWrite(path, []byte(text+"\n"))
}

// save writes r, then holds it; the caller holds mu.
func (a *Auth) save(r records) error {
	text, err := base.EncodeJSON(r, json.Deterministic(true))
	if err != nil {
		return err
	}
	if err := base.AtomicWrite(filepath.Join(a.dir, recordsFile), text); err != nil {
		return err
	}
	a.records = r
	return nil
}

// newToken is a fresh token: its public id, its secret's digest, and its
// text.
func newToken() (id, digest, text string) {
	secret := loopbackauth.RandomSecret(32)
	id = randomHex(8)
	return id, loopbackauth.Digest(secret), protocol.TokenPrefix + "_" + id + "_" + secret
}

func seconds(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// iso writes t as the records do, to the microsecond in UTC.
func iso(t time.Time) string {
	return base.FormatRFC3339Opts(time.UnixMicro(t.UnixMicro()).UTC(), base.FractionMicros, true)
}

// asciiEqualFold compares s with lower, a lowercase ASCII word, folding
// only ASCII letters.
func asciiEqualFold(s, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// CopyRegistrations transfers app digests only. Open issues a fresh owner token.
func CopyRegistrations(from, to string, port int) error {
	path := filepath.Join(protocol.CredentialsDir(from, port), recordsFile)
	raw, found, err := base.ReadHostFileIfPresent(path)
	if err != nil || !found {
		return err
	}
	var r records
	if err := base.DecodeJSON(raw, &r, json.RejectUnknownMembers(true)); err != nil {
		return &UnreadableRecordsError{path, err}
	}
	for id, t := range r.Tokens {
		if t.Label == ownerLabel {
			delete(r.Tokens, id)
		}
	}
	r.Sessions = nil
	return (&Auth{dir: protocol.CredentialsDir(to, port)}).save(r)
}

// BackupRegistrations excludes local owner credentials and browser sessions.
// The archive is port independent, including when restored to a test Hub.
func BackupRegistrations(data, archive string, port int, at time.Time) error {
	path := filepath.Join(protocol.CredentialsDir(data, port), recordsFile)
	raw, found, err := base.ReadHostFileIfPresent(path)
	if err != nil || !found {
		return err
	}
	var r records
	if err := base.DecodeJSON(raw, &r, json.RejectUnknownMembers(true)); err != nil {
		return &UnreadableRecordsError{path, err}
	}
	r.Sessions = nil
	for id, t := range r.Tokens {
		if !strings.HasPrefix(t.Label, "machine:") && !strings.HasPrefix(t.Label, "backup:") {
			delete(r.Tokens, id)
		}
	}
	if len(r.Machines) == 0 && r.Schedule.Minutes == 0 {
		return nil
	}
	raw, err = base.EncodeJSON(machineArchive{iso(at), r}, json.Deterministic(true))
	if err != nil {
		return err
	}
	return base.AtomicWrite(filepath.Join(archive, "machines.json"), raw)
}

type machineArchive struct {
	At      string  `json:"backed_up_at"`
	Records records `json:"registrations"`
}

func RestoreRegistrations(archive, data string, port int) error {
	path := filepath.Join(archive, "machines.json")
	raw, found, err := base.ReadHostFileIfPresent(path)
	if err != nil || !found {
		return err
	}
	var copy machineArchive
	if err := base.DecodeJSON(raw, &copy, json.RejectUnknownMembers(true)); err != nil {
		return &UnreadableRecordsError{path, err}
	}
	if _, err := time.Parse(time.RFC3339Nano, copy.At); err != nil {
		return err
	}
	r := copy.Records
	r.Sessions = nil
	for _, t := range r.Tokens {
		if !strings.HasPrefix(t.Label, "machine:") && !strings.HasPrefix(t.Label, "backup:") {
			return ErrApplication
		}
	}
	for id, m := range r.Machines {
		if key, _, ok := KeyIdentity(m.Key); !ok || key != id || id != m.ID {
			return ErrApplication
		}
		if !m.Detached {
			m.PausedAt = copy.At
			r.Machines[id] = m
		}
	}
	return (&Auth{dir: protocol.CredentialsDir(data, port)}).save(r)
}
