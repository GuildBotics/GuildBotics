//go:build linux || darwin

package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/protocol"
)

func TestBackupServiceRetainsGenerations(t *testing.T) {
	for _, leave := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		const credential = "gbt_0123456789abcdef_fixture"
		var joined bool
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch strings.TrimPrefix(r.URL.Path, "/-/guildbotics/api") {
			case "/machines/exchange":
				if joined {
					fmt.Fprint(w, `{"token":"gbt_abcdef0123456789_machine","roles":["member"]}`)
					return
				}
				joined = true
				fmt.Fprintf(w, `{"token":"gbt_abcdef0123456789_machine","roles":["backup"],"backup":%q}`, credential)
			case "/local-api/proof":
				var ask map[string]string
				if err := json.UnmarshalRead(r.Body, &ask); err != nil {
					t.Error(err)
				}
				sum := sha256.Sum256([]byte("fixture"))
				_ = json.MarshalWrite(w, map[string]string{"proof": protocol.Proof(hex.EncodeToString(sum[:]), ask["token_id"], ask["nonce"])})
			case "/backup":
				if r.Header.Get("Authorization") != "Bearer "+credential {
					t.Error("wrong backup credential")
				}
				w.WriteHeader(http.StatusNoContent)
				cancel()
			default:
				t.Errorf("unexpected path %s", r.URL.Path)
			}
		}))
		defer hub.Close()
		port := strings.TrimPrefix(hub.URL, "http://127.0.0.1:")
		m, items := enrollmentMachine(t, port)
		home := m.Env.Cwd
		root := filepath.Join(home, ".guildbotics")
		dest := filepath.Join(home, "copies")
		lookup := m.Env.Lookup
		m.Env.Lookup = func(k string) (string, bool) {
			if v, ok := map[string]string{"GB_BACKUP_DIR": dest, "GB_KEEP_LIGHT": "2", "GB_KEEP_FULL": "3", "XDG_CONFIG_HOME": home, "CREDENTIALS_DIRECTORY": home}[k]; ok {
				return v, true
			}
			return lookup(k)
		}
		tool := filepath.Join(home, "test-tool")
		if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf sealed"), 0700); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		m.Stdout, m.Stderr = &output, &output
		look := m.LookPath
		m.LookPath = func(name string) (string, error) {
			if name == "git" {
				return look(name)
			}
			return tool, nil
		}
		enroll := func() error { return Enroll(t.Context(), m, strings.NewReader(strings.Repeat("x", 43))) }
		if err := enroll(); err != nil {
			t.Fatalf("%v %s", err, &output)
		}
		name := "guildbotics-backup-" + port
		unit := filepath.Join(home, "systemd", "user", name+".service")
		if runtime.GOOS == "darwin" {
			unit = filepath.Join(home, "Library", "LaunchAgents", name+".plist")
		} else {
			// Stand in for systemd delivering the decrypted credential.
			if items["guildbotics-backup"] != nil {
				t.Fatal("backup used the keychain")
			}
			if err := os.WriteFile(filepath.Join(home, "guildbotics-backup"), []byte(credential), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := ServeBackup(ctx, m); err != context.Canceled {
			t.Fatal("credential not available")
		}
		if b, err := os.ReadFile(unit); err != nil || !strings.Contains(string(b), "backup-serve") {
			t.Fatal("missing service", err)
		} else if runtime.GOOS == "darwin" && (!strings.Contains(string(b), "<key>KeepAlive</key><true/>") || strings.Contains(string(b), "/bin/sh")) {
			t.Fatal("backup must run directly and always restart")
		}
		generation := filepath.Join(dest, "guildbotics-full", "saved")
		if err := os.MkdirAll(generation, 0700); err != nil {
			t.Fatal(err)
		}
		var err error
		if leave {
			err = Leave(t.Context(), m)
		} else {
			err = enroll()
		}
		if err != nil || (items["guildbotics-backup"] != nil && *items["guildbotics-backup"] != "") || !strings.Contains(output.String(), dest) {
			t.Fatal("cleanup", err, output.String())
		}
		if _, err = os.Stat(generation); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{unit, filepath.Join(root, name+".json"), filepath.Join(root, name+".cred")} {
			if _, err = os.Stat(path); !os.IsNotExist(err) {
				t.Fatal(path)
			}
		}
	}
}
