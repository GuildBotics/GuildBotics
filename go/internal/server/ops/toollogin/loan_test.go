package toollogin

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/choicetest"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/vm"
)

type syntheticKeychain struct{}

func (syntheticKeychain) Read() (string, bool, error) {
	return base64.StdEncoding.EncodeToString(make([]byte, 32)), true, nil
}

func (syntheticKeychain) Create(string) error { return errors.New("synthetic key already exists") }

func syntheticFiles(t Tool, now time.Time) config.CredentialFiles {
	return accountFiles(t, "synthetic-device-login", now.Add(time.Hour))
}

func accountFiles(t Tool, marker string, expiry time.Time) config.CredentialFiles {
	b := t.Provision.Broker
	paths := func(name []string) []string {
		out := append([]string{}, name...)
		for i, entry := range out {
			if entry == "*" {
				out[i] = "fixture-account"
			}
		}
		return out
	}
	document := map[string]any{}
	private := []string{"not_lent"}
	if len(b.Access) > 0 && b.Access[0] == "*" {
		private = []string{"fixture-account", "not_lent"}
	}
	putField(document, private, "synthetic-private-field")
	var access = marker
	var expires any = expiry.UnixMilli()
	if b.ExpiryFormat == "jwt" {
		payload, _ := json.Marshal(map[string]any{"exp": expiry.Unix(), "private_claim": "synthetic-private-claim"})
		access = "fixture." + base64.RawURLEncoding.EncodeToString(payload) + "." + marker
		expires = access
	} else if b.ExpiryFormat == "rfc3339" {
		expires = expiry.UTC().Format(time.RFC3339)
	}
	putField(document, paths(b.Access), access)
	if len(b.Expires) > 0 {
		putField(document, paths(b.Expires), expires)
	}
	if len(b.RefreshToken) > 0 {
		putField(document, paths(b.RefreshToken), "synthetic-refresh-token")
	}
	encoded, _ := json.Marshal(document)
	return config.CredentialFiles{t.Provision.Auth: encoded}
}

// syntheticService is a device whose person chose every tool.
func syntheticService(t testing.TB, root string) *Service {
	t.Helper()
	service := &Service{Data: filepath.Join(root, "data"), Package: choicetest.Package(t, ""), Keychain: syntheticKeychain{}, Log: slog.New(slog.DiscardHandler)}
	choicetest.ChooseAll(t, service.Data, service.Package)
	return service
}

func TestEveryToolLendsOnlyItselfAndRewritesMountedFilesInPlace(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"codex", "claude", "grok"} {
		t.Run(name, func(t *testing.T) {
			tool, _ := Find(name)
			files := syntheticFiles(tool, time.Now())
			actual, _, err := tool.access(files)
			if err != nil {
				t.Fatal(err)
			}
			if candidate := strings.ReplaceAll(string(files[tool.Provision.Auth]), "synthetic-refresh-token", ""); len(tool.Provision.Broker.RefreshToken) > 0 {
				if _, _, err := tool.access(config.CredentialFiles{tool.Provision.Auth: []byte(candidate)}); err == nil {
					t.Fatal("accepted account credentials without their refresh token")
				}
			}
			service := syntheticService(t, t.TempDir())
			if err := service.seal(tool, files); err != nil {
				t.Fatal(err)
			}
			loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, []string{"own"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(loan.Close)
			if _, err := loan.Begin(t.Context(), "workspace", "en"); err != nil {
				t.Fatal(err)
			}
			name := tool.Provision.Auth
			if tool.Provision.Broker.StandInCommand != "" {
				name = "stand-in.json"
			}
			file := filepath.Join(loan.root, name)
			data, err := os.ReadFile(file)
			if err != nil || strings.Contains(string(data), actual) || strings.Contains(string(data), "synthetic-private") ||
				strings.Contains(string(data), "synthetic-refresh-token") || !strings.Contains(string(data), "guildbotics-stand-in-") {
				t.Fatalf("stand-in contract failed for %s", tool.Name)
			}
			before, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			loan.End()
			if _, err := loan.Begin(t.Context(), "workspace", "en"); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(file)
			if err != nil || !os.SameFile(before, after) || after.Mode().Perm()&0o077 != 0 {
				t.Fatalf("mounted stand-in was replaced or exposed: %v", err)
			}
			loan.End()
		})
	}
}

func TestParallelLoansSpendOneRefreshAndARejectedFreshLoginIsSticky(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"parallel", "requester first", "requester last"} {
		t.Run(order, func(t *testing.T) {
			testRejectedFreshLogin(t, order)
		})
	}
}

func testRejectedFreshLogin(t *testing.T, order string) {
	tool, _ := Find("claude")
	service := syntheticService(t, t.TempDir())
	stale := accountFiles(tool, "expired-synthetic", time.Now().Add(-time.Minute))
	if err := service.seal(tool, stale); err != nil {
		t.Fatal(err)
	}
	var rotations atomic.Int32
	service.Prepare = func(context.Context, string, string) (vm.Boot, Private, error) {
		return vm.Boot{}, func(_ context.Context, _ vm.Boot, _ vm.Process, _ map[string][]byte, capture []string, _ vm.Dialogue) (vm.PrivateSession, error) {
			rotations.Add(1)
			fresh := accountFiles(tool, "refreshed-synthetic", time.Now().Add(time.Hour))
			// The provider can rotate credentials and then exit with a failure.
			return vm.PrivateSession{Files: map[string][]byte{capture[0]: fresh[tool.Provision.Auth]}, Ended: vm.Ended{Code: 2}}, nil
		}, nil
	}
	answer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer refreshed-synthetic" {
			t.Error("the provider received an unexpected credential")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(answer.Close)
	tool.Provision.Broker.Upstream = answer.URL
	first, err := service.OpenLoan("workspace", tool, "ja", environment.HubMachine, []string{"own"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(first.Close)
	second, err := service.OpenLoan("workspace", tool, "ja", environment.HubMachine, []string{"own"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	loans := []*Loan{first, second}
	if order == "requester last" {
		loans = []*Loan{second, first}
	}
	begins := make(chan error, 2)
	for _, loan := range loans {
		begin := func() {
			_, err := loan.Begin(t.Context(), "workspace", "ja")
			begins <- err
		}
		if order == "parallel" {
			go begin()
		} else {
			begin()
		}
	}
	for range loans {
		if err := <-begins; err != nil {
			t.Fatal(err)
		}
	}
	if rotations.Load() != 1 {
		t.Fatalf("%d processes spent the refresh token", rotations.Load())
	}
	reject := func() int {
		t.Helper()
		doc, err := os.ReadFile(filepath.Join(first.root, tool.Provision.Auth))
		if err != nil {
			t.Fatal(err)
		}
		standIn, err := credentialDocument(doc)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(t.Context(), "POST", fmt.Sprintf("http://127.0.0.1:%d/v1/messages", first.Port()), strings.NewReader("{}"))
		auth, _ := field(standIn, tool.Provision.Broker.Access).(string)
		req.Header.Set("Authorization", "Bearer "+auth)
		reply, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		reply.Body.Close()
		return reply.StatusCode
	}
	status := reject()
	refused := first.End() != ""
	failed := service.Status(tool).AuthenticationFailed
	if status != 401 || !refused || !failed || rotations.Load() != 1 {
		t.Fatalf("status=%d refused=%t authenticationFailed=%t rotations=%d", status, refused, failed, rotations.Load())
	}
	second.End()
	// A later, independent turn can still refresh on its first rejection.
	if _, err := first.Begin(t.Context(), "workspace", "ja"); err != nil {
		t.Fatal(err)
	}
	if status := reject(); status != 401 || rotations.Load() != 2 {
		t.Fatalf("independent turn: status=%d rotations=%d", status, rotations.Load())
	}
}

// Withdrawing a choice ends a turn under way: its next request gets no
// credential, and none leaves the Hub.
func TestAWithdrawnChoiceEndsTheTurnUnderWay(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	service := syntheticService(t, t.TempDir())
	if err := service.seal(tool, syntheticFiles(tool, time.Now())); err != nil {
		t.Fatal(err)
	}
	loan, err := service.OpenLoan("workspace", tool, "en", environment.HubMachine, []string{"own"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loan.Close)
	if _, err := loan.Begin(t.Context(), "workspace", "en"); err != nil {
		t.Fatal(err)
	}
	if err := service.Choose(tool, environment.ChoiceRequest{}); err != nil {
		t.Fatal(err)
	}
	loan.mu.Lock()
	token, err := loan.access(t.Context(), "workspace", "en", "")
	loan.mu.Unlock()
	if _, refused := errors.AsType[host.LoginRefusal](err); token != "" || !refused || !strings.Contains(err.Error(), "Codex has not been selected") {
		t.Fatalf("lent %t, %v", token != "", err)
	}
	loan.End()
	if _, err := loan.Begin(t.Context(), "workspace", "en"); err == nil {
		t.Fatal("a turn began")
	}
}

// Work that did not say it uses the tool may run on any machine, but gets no
// login on one the tool was not chosen for.
func TestAMachineTheToolIsNotChosenForGetsNoLogin(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	service := syntheticService(t, t.TempDir())
	if err := service.seal(tool, syntheticFiles(tool, time.Now())); err != nil {
		t.Fatal(err)
	}
	loan, err := service.OpenLoan("workspace", tool, "en", "fixture-runner", []string{"own"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(loan.Close)
	if _, err := loan.Begin(t.Context(), "workspace", "en"); err == nil || !strings.Contains(err.Error(), "Codex has not been selected") {
		t.Fatal(err)
	}
}

func TestUsageSealsRotationBeforeFailureAndClearsMarkerOnlyForAValidReading(t *testing.T) {
	t.Parallel()
	tool, _ := Find("codex")
	service := syntheticService(t, t.TempDir())
	initial := syntheticFiles(tool, time.Now())
	if err := service.seal(tool, initial); err != nil {
		t.Fatal(err)
	}
	if err := service.Outcome(tool, true); err != nil {
		t.Fatal(err)
	}
	next := accountFiles(tool, "next-synthetic", time.Now().Add(2*time.Hour))
	expected, _, _ := tool.access(next)
	phase := 0
	service.Prepare = func(context.Context, string, string) (vm.Boot, Private, error) {
		return vm.Boot{}, func(_ context.Context, boot vm.Boot, process vm.Process, given map[string][]byte, capture []string, d vm.Dialogue) (vm.PrivateSession, error) {
			if d.Interactive || boot.Network.Unrestricted || boot.Network.LocalNetwork || len(given) != 1 ||
				len(capture) != 1 || len(boot.Network.Domains) == 0 || process.Argv[len(process.Argv)-1] != tool.Name {
				t.Error("usage left its private credential plan")
			}
			files := map[string][]byte{capture[0]: append([]byte{}, next[tool.Provision.Auth]...)}
			switch phase {
			case 0:
				return vm.PrivateSession{Ended: vm.Ended{Code: 1}, Files: files}, nil
			case 1:
				return vm.PrivateSession{Ended: vm.Ended{Reply: []byte(`{"windows":[]}`)}, Files: files}, nil
			}
			return vm.PrivateSession{Ended: vm.Ended{Reply: []byte(`{"windows":[],"reset_credits":{"available_count":1}}`)}, Files: files}, nil
		}, nil
	}
	if _, err := service.Usage(t.Context(), "workspace", tool, "en"); err == nil {
		t.Fatal("failing provider exit reported usage")
	}
	stored, err := service.open(tool)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := tool.access(stored)
	if err != nil || got != expected || !service.Status(tool).AuthenticationFailed {
		t.Fatal("rotation or previous refusal was discarded")
	}
	phase = 1
	if _, err := service.Usage(t.Context(), "workspace", tool, "en"); err == nil || !service.Status(tool).AuthenticationFailed {
		t.Fatal("a missing reading cleared the refusal marker")
	}
	phase = 2
	if _, err := service.Usage(t.Context(), "workspace", tool, "en"); err != nil || service.Status(tool).AuthenticationFailed {
		t.Fatalf("reset credit did not count as a reading: %v", err)
	}
}
