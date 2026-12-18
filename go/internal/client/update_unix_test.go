//go:build unix

package client

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/protocol"
)

func TestConcurrentCallsDownloadOnceThenResumeAndFailuresDoNotReplace(t *testing.T) {
	// macOS reaches the temporary directory through /var, a link to /private/var.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "guildbotics")
	const version = "0.1.0+aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	binary := []byte("#!/bin/sh\nif [ \"$1\" = version ]; then echo " + version + "; else printf '%s\\n' \"$*\"; fi\n")
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":%q}`, version)
	})
	mux.HandleFunc("GET /clients/aarch64-apple-darwin", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":%q,"target":"aarch64-apple-darwin","sha256":%q}`, version, protocol.ClientDigest(binary))
	})
	mux.HandleFunc("GET /clients/aarch64-apple-darwin/binary", func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Write(binary)
	})
	mux.HandleFunc("GET /clients/bad", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":%q,"target":"bad","sha256":"incorrect"}`, version)
	})
	mux.HandleFunc("GET /clients/bad/binary", func(w http.ResponseWriter, _ *http.Request) { w.Write(binary) })
	server := httptest.NewServer(mux)
	defer server.Close()
	owner := &OwnerClient{http: newHTTP(), origin: server.URL, token: "fixture", language: "en"}
	old := []byte("#!/bin/sh\necho old\n")
	if err := replaceExecutable(exe, old); err != nil {
		t.Fatal(err)
	}
	entries := Environment{Entries: []string{"PATH=/usr/bin:/bin"}}
	var wg sync.WaitGroup
	results, errs := make([]string, 2), make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			results[i], errs[i] = prepareAt(t.Context(), owner, exe, "old", updateTarget("darwin/arm64"), entries, &strings.Builder{})
		})
	}
	wg.Wait()
	for i := range 2 {
		if results[i] != exe || errs[i] != nil {
			t.Fatal(results[i], errs[i])
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("downloaded %d times", calls.Load())
	}
	output, err := exec.Command(exe, "run", "original", "argument").Output()
	if err != nil || strings.TrimSpace(string(output)) != "run original argument" {
		t.Fatal(string(output), err)
	}
	if updated, err := prepareAt(t.Context(), owner, exe, "old.dev", "test", entries, &strings.Builder{}); updated != "" || err != nil {
		t.Fatal(updated, err)
	}
	if err := replaceExecutable(exe, old); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareAt(t.Context(), owner, exe, "old", "bad", entries, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatal(err)
	}
	if _, err := prepareAt(t.Context(), owner, exe, "old", "missing", entries, &strings.Builder{}); err == nil {
		t.Fatal("a missing release updated")
	}
	if data, _ := os.ReadFile(exe); string(data) != string(old) {
		t.Fatal(string(data))
	}
}

func TestMacSignedEnrollmentAndUpdate(t *testing.T) {
	const target = "aarch64-apple-darwin"
	const binary = "new client"
	mux := http.NewServeMux()
	mux.HandleFunc("/-/guildbotics/api/machines/exchange", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"token":"gbt_0123456789abcdef_fixture","roles":["member"]}`)
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"version":"new"}`) })
	mux.HandleFunc("/clients/"+target, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":"new","target":%q,"sha256":%q}`, target, protocol.ClientDigest([]byte(binary)))
	})
	mux.HandleFunc("/clients/"+target+"/binary", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, binary) })
	hub := httptest.NewServer(mux)
	defer hub.Close()
	_, port, _ := strings.Cut(hub.URL, "127.0.0.1:")
	m, _ := enrollmentMachine(t, port)
	mac, _ := macFixture()
	m.runnerTarget = &mac
	tool := filepath.Join(m.Env.Cwd, "codesign")
	m.Env.codesign = tool
	const script = `#!/bin/sh
set -eu
if [ "$1" = -dv ]; then
    /usr/bin/tail -n 1 "$2" >&2
else
    test "$1" = --force && test "$2" = -s && test "$3" = "Apple Development: Example" && test "$4" = -i || exit 1
    printf ' signed by %%s as %%s\nTeamIdentifier=%s' "$3" "$5" >> "$6"
fi
`
	team := func(id string) {
		if err := os.WriteFile(tool, []byte(fmt.Sprintf(script, id)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	lookup := m.Env.Lookup
	m.Env.Lookup = func(k string) (string, bool) {
		if k == "GUILDBOTICS_CLIENT_SIGNING_IDENTITY" {
			return "Apple Development: Example", true
		}
		return lookup(k)
	}
	enroll := func() error { return Enroll(t.Context(), m, strings.NewReader(strings.Repeat("x", 43))) }
	exe := filepath.Join(m.Env.Cwd, ".guildbotics", "bin", "guildbotics")
	check := func(want string) {
		t.Helper()
		if got, err := os.ReadFile(exe); err != nil || string(got) != want+" signed by Apple Development: Example as local.guildbotics.client\nTeamIdentifier=ABCDEFGHI1" {
			t.Fatalf("%q %v", got, err)
		}
	}
	team("not set")
	if err := enroll(); err == nil || !strings.Contains(err.Error(), "Team ID") {
		t.Fatalf("missing Team ID: %v", err)
	}
	team("ABCDEFGHI1")
	if err := enroll(); err != nil {
		t.Fatal(err)
	}
	check("client")
	m.Env.Lookup = lookup
	owner := &OwnerClient{http: newHTTP(), origin: hub.URL, language: "en"}
	update := func() error {
		_, err := prepareAt(t.Context(), owner, filepath.Join(m.Env.Cwd, ".local", "bin", "guildbotics"), "old", target, m.Env, &strings.Builder{})
		return err
	}
	team("ABCDEFGHI2")
	if err := update(); err == nil {
		t.Fatal("accepted update from another team")
	}
	check("client")
	team("ABCDEFGHI1")
	if err := update(); err != nil {
		t.Fatal(err)
	}
	check(binary)

	// A role change keeps the identity. Leaving ends that enrollment.
	if err := enroll(); err != nil {
		t.Fatal(err)
	}
	check("client")
	if err := Leave(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{exe, tool} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := enroll(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(exe); err != nil || string(got) != "client" {
		t.Fatalf("unsigned re-enrollment: %q %v", got, err)
	}
	// A linked bin belongs to a different installation.
	other := t.TempDir()
	record := filepath.Join(other, "guildbotics.signing")
	if err := os.WriteFile(record, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Dir(exe)
	if err := os.Rename(bin, bin+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, bin); err != nil {
		t.Fatal(err)
	}
	if err := Leave(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatal(err)
	}
}
