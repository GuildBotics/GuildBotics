package client

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/config/keychain"
	"guildbotics/go/internal/protocol"
)

// memoryItem is a keychain item kept in memory.
type memoryItem struct{ value *string }

func (i memoryItem) Read() (string, bool, error) {
	return *i.value, *i.value != "", nil
}
func (i memoryItem) Create(value string) error { *i.value = value; return nil }
func (i memoryItem) Set(value string) error    { *i.value = value; return nil }
func (i memoryItem) Delete() error             { *i.value = ""; return nil }

// The join ends by naming every role the Hub approved, not only the
// runner's: here a machine approved as owner and member.
func TestEnrollNamesTheApprovedRoles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install on Windows also changes the user's registry")
	}
	const token, link = "gbt_0123456789abcdef_fixture", "http://127.0.0.1/entry"
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/-/guildbotics/api") {
		case "/machines/exchange":
			fmt.Fprintf(w, `{"token":%q,"roles":["owner","member"]}`, token)
		case "/local-api/proof":
			var body struct {
				ID    string `json:"token_id"`
				Nonce string `json:"nonce"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil {
				t.Error(err)
			}
			digest := sha256.Sum256([]byte("fixture"))
			fmt.Fprintf(w, `{"proof":%q}`, protocol.Proof(hex.EncodeToString(digest[:]), body.ID, body.Nonce))
		case "/session/links":
			fmt.Fprintf(w, `{"url":%q}`, link)
		default:
			t.Errorf("%s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hub.Close)
	_, port, _ := strings.Cut(hub.URL, "127.0.0.1:")
	m, _ := enrollmentMachine(t, port)
	// An unfinished local update must not hide a forwarded Hub on another port.
	_, _, marker := base.HubBuilds(runtime.GOOS, m.Env.Cwd, "", "")
	if err := base.AtomicWrite(marker, []byte("old")); err != nil {
		t.Fatal(err)
	}
	var opened []string
	m.Open = func(url string) { opened = append(opened, url) }
	var output bytes.Buffer
	m.Stdout, m.Stderr = &output, &output
	if err := Enroll(t.Context(), m, strings.NewReader(strings.Repeat("x", 43)+"\n")); err != nil {
		t.Fatalf("%v\n%s", err, &output)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if last := lines[len(lines)-1]; last != base.T("en", "cli.server.machine_joined", "roles", "owner, member") {
		t.Errorf("last line %q", last)
	}
	if !strings.Contains(output.String(), base.T("en", "cli.server.machine_licenses")+"\n") {
		t.Errorf("the join does not name the licenses:\n%s", &output)
	}
	if len(opened) != 1 || opened[0] != link {
		t.Errorf("opened %v", opened)
	}
}

func enrollmentMachine(t *testing.T, port string) (Machine, map[string]*string) {
	t.Helper()
	env := basetest.NewEnv(t)
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		t.Fatal(err)
	}
	machine := filepath.Join(home, ".guildbotics")
	env = env.With("HOME", home, base.HomeEnv, machine, protocol.PortEnv, port, "LANGUAGE", "en",
		"GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"), "GIT_CONFIG_NOSYSTEM", "1")
	binary := filepath.Join(home, "downloaded-guildbotics")
	if err := os.WriteFile(binary, []byte("client"), 0o700); err != nil {
		t.Fatal(err)
	}
	items := map[string]*string{}
	m := Machine{
		Env: Environment{Entries: env.List(), Cwd: home, Lookup: func(name string) (string, bool) {
			value, found := env.Vars[name]
			return value, found
		}},
		Executable: binary, Stdout: io.Discard, Stderr: io.Discard,
		LookPath: func(name string) (string, error) {
			if name == "launchctl" {
				return "/usr/bin/false", nil
			}
			return exec.LookPath(name)
		},
		Keychain: func(service, account string) keychain.Item {
			if items[service] == nil {
				items[service] = new(string)
			}
			return memoryItem{items[service]}
		},
	}
	return m, items
}
