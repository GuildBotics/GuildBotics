package api_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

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
			check("GET", "/health", true)
			check("POST", "/member/run", role == auth.Member)
			check("POST", "/commands/run", role != auth.Runner)
			check("POST", "/git-credentials", role != auth.Runner)
			check("POST", "/session/links", role == auth.Owner)
			check("GET", "/runtime/debug", role == auth.Owner)
			if err := f.Auth.Detach(m.ID); err != nil {
				t.Fatal(err)
			}
			check("GET", "/health", false)
		})
	}
}

func TestMachineGrantExchangeAndDetach(t *testing.T) {
	f := servertest.New(t, servertest.Options{})
	key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("b", 32)))
	id, _, _ := auth.KeyIdentity(key)
	code, result, err := f.Auth.Apply(key, "desktop")
	if err != nil {
		t.Fatal(err)
	}
	post := func(body any) int {
		return f.Do(t, f.Request(t, "POST", api.Prefix+"/machines", body, "Authorization", "Bearer "+f.Token, "Content-Type", "application/json")).Status
	}
	if status := post(map[string]any{"action": "approve", "id": code, "roles": []string{"owner"}}); status != 200 {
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
	token := response.JSON(t)["token"].(string)
	list := func() int {
		return f.Do(t, f.Request(t, "GET", api.Prefix+"/machines", nil, "Authorization", "Bearer "+token)).Status
	}
	before, status, after := list(), post(map[string]string{"action": "disconnect", "id": id}), list()
	if before != 200 || status != 200 || after != 401 {
		t.Fatal("access before, disconnect, after", before, status, after)
	}
}
