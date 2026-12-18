package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/protocol/backup"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/servertest"
)

func TestMachineRoutePermissions(t *testing.T) {
	for _, role := range []auth.Role{auth.Owner, auth.Member, auth.Runner} {
		t.Run(string(role), func(t *testing.T) {
			f := servertest.New(t, servertest.Options{})
			key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("a", 32)))
			code, result, err := f.Auth.Apply(key, "laptop")
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Auth.Decide(code, []auth.Role{role}); err != nil {
				t.Fatal(err)
			}
			m, token, err := f.Auth.Redeem(<-result)
			if err != nil {
				t.Fatal(err)
			}
			check := func(method, path string, allowed bool) {
				response := f.Do(t, f.Request(t, method, api.Prefix+path, nil, "Authorization", "Bearer "+token))
				if (response.Status != http.StatusUnauthorized) != allowed {
					t.Errorf("%s status %d want allowed %v", path, response.Status, allowed)
				}
			}
			check("POST", "/backup", false)
			check("GET", "/health", true)
			check("POST", "/member/run", role == auth.Member)
			check("POST", "/commands/run", role != auth.Runner)
			check("POST", "/git-credentials", role != auth.Runner)
			check("POST", "/session/links", role == auth.Owner)
			check("GET", "/runtime/debug", role == auth.Owner)
			check("GET", "/diagnostics/decisions", role == auth.Owner)
			check("GET", "/diagnostics/decisions/export", role == auth.Owner)
			if err := f.Auth.Detach(m.ID); err != nil {
				t.Fatal(err)
			}
			check("GET", "/health", false)
		})
	}
}

func TestMachineGrantExchangeAndDetach(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	var archive string
	f := servertest.New(t, servertest.Options{Now: clock.Now, Backup: func(_ context.Context, dir string, light bool) error {
		archive = dir
		if !light {
			t.Error("expected light")
		}
		if err := os.MkdirAll(filepath.Join(dir, "code-host"), 0700); err != nil {
			return err
		}
		for _, name := range []string{"manifest.json", "code-host/manifest.json"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); err != nil {
				return err
			}
		}
		return nil
	}})
	key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("b", 32)))
	id, _, _ := auth.KeyIdentity(key)
	code, result, err := f.Auth.Apply(key, "desktop")
	if err != nil {
		t.Fatal(err)
	}
	post := func(body any) int {
		return f.Do(t, f.Request(t, "POST", api.Prefix+"/machines", body, "Authorization", "Bearer "+f.Token, "Content-Type", "application/json")).Status
	}
	if status := post(map[string]any{"action": "approve", "id": code, "roles": []string{"owner", "backup"}}); status != 200 {
		t.Fatal(status)
	}
	grant := <-result
	exchange := func() servertest.Response {
		return f.Do(t, f.Request(t, "POST", api.Prefix+"/machines/exchange", map[string]string{"code": grant}, "Content-Type", "application/json"))
	}
	if !f.Auth.Download(grant) {
		t.Fatal("download not authorized")
	}
	response := exchange()
	if response.Status != 201 || exchange().Status != 401 || f.Auth.Download(grant) {
		t.Fatal("single use", response.Status)
	}
	bt := response.JSON(t)["backup"].(string)
	for _, path := range []string{"/session/links", "/member/run", "/backup", "/machines"} {
		res := f.Do(t, f.Request(t, "POST", api.Prefix+path, map[string]string{}, "Authorization", "Bearer "+bt, "Content-Type", "application/json"))
		if (res.Status == 401) != (path != "/backup") {
			t.Fatal(path, res.Status)
		}
	}
	call := func(q protocol.BackupRequest) servertest.Response {
		return f.Do(t, f.Request(t, "POST", api.Prefix+"/backup", q, "Authorization", "Bearer "+bt, "Content-Type", "application/json"))
	}
	pull := protocol.BackupRequest{Destination: protocol.BackupDestination{Path: "/archive", Light: 24, Full: 7}}
	if call(pull).Status != 200 || call(protocol.BackupRequest{Kind: "light", Result: "write"}).Status != 204 {
		t.Fatal("failure report")
	}
	machines, _ := f.Auth.Machines()
	if machines[0].BackupState.Reason != "write" {
		t.Fatal("failure lost")
	}
	if call(pull).Status != 204 {
		t.Fatal("immediate retry")
	}
	clock.Advance(time.Hour)
	transfer := call(pull)
	if transfer.Status != 200 {
		t.Fatal(transfer.Status)
	}
	if err := backup.Receive(bytes.NewReader(transfer.Body), t.TempDir(), transfer.Header.Get("X-Backup-Kind"), 24); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(archive); !os.IsNotExist(err) {
		t.Fatal("temporary copy remains")
	}
	if call(protocol.BackupRequest{Kind: "light", Result: "ok"}).Status != 204 || call(pull).Status != 204 {
		t.Fatal("unconfirmed")
	}
	token := response.JSON(t)["token"].(string)
	list := func() int {
		return f.Do(t, f.Request(t, "GET", api.Prefix+"/machines", nil, "Authorization", "Bearer "+token)).Status
	}
	before, status, after := list(), post(map[string]string{"action": "disconnect", "id": id}), list()
	if before != 200 || status != 200 || after != 401 {
		t.Fatal("access before, disconnect, after", before, status, after)
	}
}

func TestMachinesNameTheRunnerEachJoinsAs(t *testing.T) {
	f := servertest.New(t, servertest.Options{})
	ids := map[string]string{}
	for name, role := range map[string]auth.Role{"builder": auth.Runner, "laptop": auth.Owner} {
		key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat(name[:1], 32)))
		ids[name], _, _ = auth.KeyIdentity(key)
		code, _, err := f.Auth.Apply(key, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Auth.Decide(code, []auth.Role{role}); err != nil {
			t.Fatal(err)
		}
	}
	view := f.Call(t, "GET", api.Prefix+"/machines", nil).JSON(t)
	runners := map[string]any{}
	for _, raw := range view["machines"].([]any) {
		m := raw.(map[string]any)
		runners[m["name"].(string)] = m["runner"]
	}
	if runners["builder"] != "runner-"+ids["builder"][:32] || runners["laptop"] != nil {
		t.Fatalf("runners %v", runners)
	}
	if hub := view["hub"].(map[string]any); hub["name"] != servertest.MachineName || hub["runner"] != "hub-runner" {
		t.Fatalf("hub %v", hub)
	}
}
