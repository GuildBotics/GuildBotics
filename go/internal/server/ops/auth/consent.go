package auth

import (
	"guildbotics/go/internal/loopbackauth"

	"strings"
)

// Authorization is an app's request for the owner's consent: a client
// name, the loopback address its code returns to, its state and its PKCE
// S256 challenge. A runner joining the code host names its device.
type Authorization struct {
	Runner        *string `json:"runner"`
	Client        string  `json:"client"`
	RedirectURI   string  `json:"redirect_uri"`
	State         string  `json:"state"`
	CodeChallenge string  `json:"code_challenge"`
}

// Exchange spends a consent's code for the app's token.
type Exchange struct {
	Code         string `json:"code"`
	RedirectURI  string `json:"redirect_uri"`
	CodeVerifier string `json:"code_verifier"`
}

// Issued is what an exchange gives: an app's new token, or the device of a
// runner, whose token the code host issues.
type Issued struct {
	Runner    string `json:"-"`
	ID        string `json:"id"`
	Label     string `json:"label"`
	Token     string `json:"token"`
	CreatedAt string `json:"created_at"`
}

// Authorize is where the consent sends the browser back: the app's
// redirect with a single-use code and its state. False for a request that
// cannot be consented to.
func (a *Auth) Authorize(request Authorization) (string, bool) {
	redirect, ok := loopbackauth.LoopbackRedirect(request.RedirectURI)
	runner := ""
	if request.Runner != nil {
		runner = *request.Runner
	}
	if !ok || request.Runner != nil && !deviceID(runner) ||
		!loopbackauth.ValidClient(request.Client) || !loopbackauth.ValidChallenge(request.CodeChallenge) ||
		len(request.State) < 1 || len(request.State) > 512 {
		return "", false
	}
	for _, pair := range redirect.QueryPairs() {
		if pair[0] == "code" || pair[0] == "state" {
			return "", false
		}
	}
	code := a.consents.Issue(consent{runner, request.Client, request.RedirectURI, request.CodeChallenge}, a.now())
	redirect.AppendQueryPair("code", code)
	redirect.AppendQueryPair("state", request.State)
	return redirect.String(), true
}

// AppToken spends a consent's code. False when the code is not live, or the
// redirect or the verifier is not the consent's. A new app token revokes
// the client's previous one.
func (a *Auth) AppToken(request Exchange) (Issued, bool, error) {
	c, ok := a.consents.Take(request.Code, a.now())
	if !ok || c.redirectURI != request.RedirectURI || !verifier(request.CodeVerifier) ||
		!loopbackauth.VerifierMatches(request.CodeVerifier, c.challenge) {
		return Issued{}, false, nil
	}
	if c.runner != "" {
		return Issued{Runner: c.runner}, true, nil
	}
	label := appPrefix + c.client
	id, digest, text := newToken()
	createdAt := iso(a.now())
	a.mu.Lock()
	defer a.mu.Unlock()
	kept := a.records.clone()
	for kid, t := range kept.Tokens {
		if t.Label == label {
			delete(kept.Tokens, kid)
		}
	}
	kept.Tokens[id] = token{label, digest, createdAt}
	if err := a.save(kept); err != nil {
		return Issued{}, false, err
	}
	return Issued{ID: id, Label: label, Token: text, CreatedAt: createdAt}, true, nil
}

// deviceID is a runner's device: 32 hexadecimal digits.
func deviceID(id string) bool {
	return len(id) == 32 && !strings.ContainsFunc(id, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F')
	})
}

// verifier is made only of RFC 7636's unreserved characters.
func verifier(v string) bool {
	return !strings.ContainsFunc(v, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && !strings.ContainsRune("-._~", r)
	})
}
