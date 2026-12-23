//go:build windows && amd64

package client

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"guildbotics/go/internal/protocol"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestProtectedInstallRestoresBothFilesIfRegistrationFails(t *testing.T) {
	dir := t.TempDir()
	worker := filepath.Join(dir, "guildbotics.exe")
	supervisor := filepath.Join(dir, "guildbotics-runner.exe")
	check := func(path, want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("%s: %q, %v", path, data, err)
		}
	}
	for _, p := range []string{worker, supervisor} {
		if err := os.WriteFile(p, []byte("previous"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	conflict := errors.New("registration conflict")
	err := installProtected(dir, []byte("worker"), []byte("supervisor"), []byte("key"), func() error {
		check(worker, "worker")
		check(supervisor, "supervisor")
		return conflict
	})
	if !errors.Is(err, conflict) {
		t.Fatal(err)
	}
	check(worker, "previous")
	check(supervisor, "previous")
	if _, err := os.Stat(filepath.Join(dir, "release.pub")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestWindowsRunnerRequiresInheritedAdministratorProtection(t *testing.T) {
	for _, tc := range []struct {
		security string
		ok       bool
	}{
		{"O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", true},
		{"O:BUD:P(A;OICI;FA;;;BA)", false},
		{"O:BAD:P(A;;FA;;;BA)", false},
		{"O:BAD:P(A;OICI;FA;;;BA)(A;OICI;FW;;;BU)", false},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.security)
		if err != nil {
			t.Fatal(err)
		}
		if safeACL(sd, false) != tc.ok {
			t.Errorf("descriptor %s", tc.security)
		}
	}
}

func TestProtectedWorkerUpdatesOnlyFromFreshSignedRelease(t *testing.T) {
	_, root := buildWindowsSupervisor(t)
	exe := filepath.Join(root, "bin", "guildbotics.exe")
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("old"), 0700); err != nil {
		t.Fatal(err)
	}
	target := protocol.ClientTargets[0].Triple
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	for _, mode := range []string{"unsigned", "replay", "wrong-key", "tampered", "bad-exe", "version", "signed"} {
		t.Run(mode, func(t *testing.T) {
			version := "new"
			if mode == "version" {
				version = "other"
			}
			binary := data
			if mode == "bad-exe" {
				binary = []byte("invalid")
			}
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/runner/health":
					fmt.Fprintf(w, `{"version":%q}`, version)
				case "/api/v1/runner/clients/" + target:
					nonce := r.URL.Query().Get("nonce")
					if mode == "replay" {
						nonce = "previous"
					}
					hash := protocol.ClientDigest(binary)
					sig := ed25519.Sign(key, protocol.ClientProof(nonce, version, target, hash))
					if mode == "unsigned" {
						sig = nil
					}
					fmt.Fprintf(w, `{"version":%q,"target":%q,"sha256":%q,"signature":"%x"}`, version, target, hash, sig)
				case "/api/v1/runner/clients/" + target + "/binary":
					if mode == "tampered" {
						fmt.Fprint(w, "wrong")
						return
					}
					_, _ = w.Write(binary)
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer hub.Close()
			env := Environment{releaseKey: key.Public().(ed25519.PublicKey)}
			if mode == "wrong-key" {
				env.releaseKey[0] ^= 1
			}
			staged, err := prepareAt(t.Context(), runnerClient(hub.URL, "en", "fixture"), exe, "old", target, env, io.Discard)
			next := exe + ".next.exe"
			if mode == "signed" {
				if err != nil || staged != next {
					t.Fatal(staged, err)
				}
			} else if _, stat := os.Stat(next); err == nil || !os.IsNotExist(stat) {
				t.Fatalf("accepted %s: %v, %v", mode, err, stat)
			}
			if b, err := os.ReadFile(exe); err != nil || string(b) != "old" {
				t.Fatal("replaced active worker")
			}
		})
	}
}
