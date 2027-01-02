package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
)

func originPort(t *testing.T, raw string) int {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestOwnerAndConsentSendFreshProofsBeforeCredentials(t *testing.T) {
	const id, synthetic = "0123456789abcdef", "synthetic-test-credential"
	token := "gbt_" + id + "_" + synthetic
	var mu sync.Mutex
	var nonces []string
	valid := true
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/-/guildbotics/api/local-api/proof":
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Guildbotics-Language") != "" {
				t.Error("proof request carried owner headers")
			}
			var ask map[string]string
			if err := json.UnmarshalRead(r.Body, &ask); err != nil || ask["token_id"] != id || len(ask["nonce"]) != 64 || slices.Contains(nonces, ask["nonce"]) {
				t.Error("missing or repeated nonce")
				return
			}
			nonces = append(nonces, ask["nonce"])
			sum := sha256.Sum256([]byte(synthetic))
			proof := protocol.Proof(hex.EncodeToString(sum[:]), id, ask["nonce"])
			if !valid {
				proof = "unproven"
			}
			_ = json.MarshalWrite(w, map[string]string{"proof": proof})
		case "/-/guildbotics/api/health":
			if !valid || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-Guildbotics-Language") != "ja" {
				t.Error("headers did not follow proof")
			}
			_ = json.MarshalWrite(w, map[string]string{"workspace_id": "selected"})
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
		}
	}))
	defer network.Close()
	port := originPort(t, network.URL)
	owner := connect(t.Context(), port, token, "ja")
	if owner == nil {
		t.Fatal("proof failed")
	}
	idGot, err := owner.memberWorkspace(t.Context(), "", nil, false, Environment{})
	if err != nil || idGot != "selected" {
		t.Fatalf("%q %v", idGot, err)
	}
	consent, err := consentClient(t.Context(), t.TempDir(), port, "ja", "cli.server.role_missing", func() (string, bool, error) { return token, true, nil })
	if consent == nil || err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	valid = false
	mu.Unlock()
	if connect(t.Context(), port, token, "ja") != nil {
		t.Fatal("bad proof authenticated owner")
	}
	if _, err := consentClient(t.Context(), t.TempDir(), port, "ja", "cli.server.role_missing", func() (string, bool, error) { return token, true, nil }); err == nil {
		t.Fatal("bad proof authenticated consent")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(nonces) != 4 {
		t.Fatal("missing proof calls")
	}
}

// A forwarded CLI normally reads the consent credential from the OS keychain.
func TestForwardedMemberRequiresAWorkspaceOnTheHub(t *testing.T) {
	t.Parallel()
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		io.WriteString(w, `{}`)
	}))
	defer network.Close()
	owner := &OwnerClient{http: network.Client(), origin: network.URL, language: "en"}
	if _, err := owner.memberWorkspace(t.Context(), "", nil, false, Environment{}); err == nil || err.Error() != "cli.member.client.remote_workspace_required" {
		t.Fatal(err)
	}
}

func TestCallerPathAcceptsMissingDestinationsButRejectsAFileAsParent(t *testing.T) {
	dir, err := base.Canonicalize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := callerPath(filepath.Join(dir, "absent", "other"), "", dir)
	if err != nil || got != filepath.Join(dir, "absent", "other") {
		t.Fatalf("%q %v", got, err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := callerPath(file+string(filepath.Separator)+".."+string(filepath.Separator)+"other", "", dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
