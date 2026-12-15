package api_test

import (
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/servertest"
)

func TestRunnerMachineEnrollmentRotatesCredentials(t *testing.T) {
	f := servertest.New(t, servertest.Options{NoWorkspace: true, CodeHost: true})
	data := filepath.Join(t.TempDir(), "data")
	branviltest.Initialize(t, data, "ownerfixture")
	host := machineHost{Host: branviltest.Host{}, auth: f.Auth}
	s := branviltest.StartHosted(t, data, &branvil.MemoryVault{}, host)
	f.API.AttachCodeHost(embedded{s.Service.App})
	key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("a", 32)))
	previous := ""
	for range 2 {
		code, r, err := f.Auth.Apply(key, "test")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Auth.Decide(code, []auth.Role{auth.Runner, auth.Backup}); err != nil {
			t.Fatal(err)
		}
		request := map[string]any{"code": <-r}
		res := f.Do(t, f.Request(t, "POST", api.Prefix+"/machines/exchange", request))
		if res.Status != 201 {
			t.Fatal(res.Status)
		}
		token := res.JSON(t)["runner"].(string)
		if status, _ := s.Get("/runner/health", res.JSON(t)["backup"].(string)); status != 401 {
			t.Fatal(status)
		}
		if f.Do(t, f.Request(t, "POST", api.Prefix+"/backup", nil, "Authorization", "Bearer "+token)).Status != 401 {
			t.Fatal("runner backup access")
		}
		if status, _ := s.Get("/runner/health", token); status != 200 {
			t.Fatal(status)
		}
		if status, _ := s.Get("/members", token); status != 403 {
			t.Fatal(status)
		}
		if previous != "" {
			if status, _ := s.Get("/runner/health", previous); status != 401 {
				t.Fatal(status)
			}
		}
		if f.Do(t, f.Request(t, "POST", api.Prefix+"/machines/exchange", request)).Status != 401 {
			t.Fatal("grant replay")
		}
		previous = token
	}
}

type machineHost struct {
	branviltest.Host
	auth *auth.Auth
}

func (h machineHost) MachineAllowed(g string, runner bool) bool {
	if runner {
		return h.auth.Allows(g, auth.Runner)
	}
	return h.auth.Allows(g, auth.Member, auth.Owner)
}

func TestMachineGitCredentialsFollowMembership(t *testing.T) {
	f := servertest.New(t, servertest.Options{NoWorkspace: true, CodeHost: true})
	data := filepath.Join(t.TempDir(), "data")
	branviltest.Initialize(t, data, "ownerfixture")
	s := branviltest.StartHosted(t, data, &branvil.MemoryVault{}, machineHost{auth: f.Auth})
	f.API.AttachCodeHost(embedded{s.Service.App})
	key := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("c", 32)))
	for _, role := range []auth.Role{auth.Owner, auth.Member} {
		code, result, err := f.Auth.Apply(key, "studio")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Auth.Decide(code, []auth.Role{role}); err != nil {
			t.Fatal(err)
		}
		m, bearer, err := f.Auth.Redeem(<-result)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]string{"device_id": "019691c2-8dc0-7654-8000-0000abc01234", "origin": s.URL, "display_name": "studio"}
		resp := f.Do(t, f.Request(t, "POST", api.Prefix+"/git-credentials", body, "Authorization", "Bearer "+bearer))
		if resp.Status != 200 {
			t.Fatal(resp.Status)
		}
		credential := resp.JSON(t)["password"].(string)
		if status, _ := s.Get("/me", credential); status != 200 {
			t.Fatal(status)
		}
		if status, _ := s.Get("/members", credential); status != 401 {
			t.Fatal(status)
		}
		if err := f.Auth.Detach(m.ID); err != nil {
			t.Fatal(err)
		}
		if status, _ := s.Get("/me", credential); status != 401 {
			t.Fatal(status)
		}
		key = base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("d", 32)))
	}
}
