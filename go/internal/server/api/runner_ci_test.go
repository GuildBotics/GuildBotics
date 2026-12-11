package api_test

import (
	"crypto/sha256"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

// The owner's consent to a runner gives a token of the code host's runner
// member that reaches only the runner API; joining again revokes the last
// one.
func TestRunnerConsentIssuesOnlyRunnerAccessAndRejoinRevokesPrevious(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{NoWorkspace: true, CodeHost: true})
	data := filepath.Join(t.TempDir(), "data")
	branviltest.Initialize(t, data, "ownerfixture")
	s := branviltest.Start(t, data, &branvil.MemoryVault{})
	f.API.AttachCodeHost(codeHost{s.Service.Handler(), s.Service})
	cookie, csrf := sessionOf(t, f)
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	const redirect = "http://127.0.0.1:54321/callback"
	var tokens []string
	for range 2 {
		consent := map[string]any{"runner": "0123456789abcdef0123456789abcdef", "client": "Runner",
			"redirect_uri": redirect, "state": "s", "code_challenge": loopbackauth.B64(sum[:])}
		authorized := f.Do(t, f.Request(t, "POST", api.Prefix+"/apps/authorizations", consent, "Cookie", cookie, loopbackauth.CSRFHeader, csrf))
		if authorized.Status != http.StatusCreated {
			t.Fatalf("consent %d %s", authorized.Status, authorized.Body)
		}
		code := ""
		for _, pair := range must(base.ParseURL(authorized.JSON(t)["redirect"].(string))).QueryPairs() {
			if pair[0] == "code" {
				code = pair[1]
			}
		}
		issued := f.Do(t, f.Request(t, "POST", api.Prefix+"/apps/token", map[string]any{"code": code, "redirect_uri": redirect, "code_verifier": verifier}))
		token, _ := issued.JSON(t)["token"].(string)
		if issued.Status != http.StatusCreated || token == "" {
			t.Fatalf("token %d %s", issued.Status, issued.Body)
		}
		tokens = append(tokens, token)
	}
	for i, token := range tokens {
		if status, body := s.Get("/runner/health", token); status != map[bool]int{true: http.StatusUnauthorized, false: http.StatusOK}[i == 0] {
			t.Errorf("token %d on the runner API: %d %v", i, status, body)
		}
	}
	if status, _ := s.Get("/members", tokens[1]); status != http.StatusForbidden {
		t.Errorf("the runner's token on members: %d", status)
	}
	replay := f.Do(t, f.Request(t, "POST", api.Prefix+"/apps/token", map[string]any{"code": "unapproved", "redirect_uri": redirect, "code_verifier": strings.Repeat("a", 43)}))
	if replay.Status != http.StatusBadRequest {
		t.Errorf("an unapproved code: %d %s", replay.Status, replay.Body)
	}
}
