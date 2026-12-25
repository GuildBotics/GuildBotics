package api_test

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/server/api"
	"guildbotics/go/internal/server/servertest"
)

// embedded is a code host the server embeds, as the member operations
// find it.
type embedded struct{ app *branvil.App }

func (e embedded) MemberApp() *branvil.App                        { return e.app }
func (embedded) ServeHTTP(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }

func TestOwnerAPIIssuesForTheRequestingDeviceAndRejectsOtherOrigins(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{CodeHost: true})
	code := branviltest.Start(t, filepath.Join(f.Root, "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(embedded{code.Service.App})
	owner := code.OK("/me", branviltest.OwnerToken).S("name")
	origin := code.URL
	cookie, csrf := sessionOf(t, f)
	const device = "019691c2-8dc0-7654-8000-0000abc01234"
	for _, credentials := range [][]string{
		{"Authorization", "Bearer " + f.Token},
		{"Cookie", cookie, loopbackauth.CSRFHeader, csrf},
	} {
		for _, tc := range []struct {
			origin, device string
			status         int
		}{
			{origin, device, http.StatusOK},
			{"http://127.0.0.1:1", device, http.StatusOK},
			{origin, "bad", http.StatusUnprocessableEntity},
		} {
			body := map[string]any{"origin": tc.origin, "device_id": tc.device, "display_name": "Client"}
			response := f.Do(t, f.Request(t, "POST", api.Prefix+"/git-credentials", body, credentials...))
			if response.Status != tc.status {
				t.Fatalf("%s %s: %d %s", tc.origin, tc.device, response.Status, response.Body)
			}
			if tc.status != http.StatusOK {
				continue
			}
			if tc.origin != origin {
				if strings.TrimSpace(string(response.Body)) != "null" {
					t.Errorf("another origin: %s", response.Body)
				}
				continue
			}
			issued := response.JSON(t)
			if issued["username"] != owner {
				t.Errorf("username %v, want %s", issued["username"], owner)
			}
			if me := code.OK("/me", issued["password"].(string)); me.S("name") != owner {
				t.Errorf("the token is of %s", me.S("name"))
			}
		}
	}
	tokens := code.OK("/members/"+owner+"/tokens?limit=100", branviltest.OwnerToken)
	count := 0
	for _, token := range tokens.Items("items") {
		if token.S("label") == "git:Client (abc01234)" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%d tokens of the device", count)
	}
}

func TestDeviceIsValidatedBeforeItsSuffixOrLabelIsUsed(t *testing.T) {
	t.Parallel()
	f := servertest.New(t, servertest.Options{CodeHost: true})
	code := branviltest.Start(t, filepath.Join(f.Root, "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(embedded{code.Service.App})
	request := func(device, name string) int {
		body := map[string]any{"origin": "http://127.0.0.1:1", "device_id": device, "display_name": name}
		return f.Call(t, "POST", api.Prefix+"/git-credentials", body).Status
	}
	const device = "019691c2-8dc0-7654-8000-0000abc01234"
	for _, name := range []string{"Fixture machine", strings.Repeat("x", 241)} {
		if status := request(device, name); status != http.StatusOK {
			t.Errorf("%q: %d", name, status)
		}
	}
	for _, name := range []string{"", " ", "a\nb", "a\x00b", strings.Repeat("x", 242)} {
		if status := request(device, name); status != http.StatusUnprocessableEntity {
			t.Errorf("%q: %d", name, status)
		}
	}
	for _, id := range []string{"", "x", "../../../../abc01234", "019691C2-8DC0-7654-8000-0000ABC01234"} {
		if status := request(id, "Fixture"); status != http.StatusUnprocessableEntity {
			t.Errorf("%q: %d", id, status)
		}
	}
}

// The device's lock is only a regular file under the machine's own data.
func TestNoTokenIsIssuedWhereTheDevicesLockLeadsElsewhere(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the links are Unix ones")
	}
	f := servertest.New(t, servertest.Options{CodeHost: true})
	code := branviltest.Start(t, filepath.Join(f.Root, "branvil"), &branvil.MemoryVault{})
	f.API.AttachCodeHost(embedded{code.Service.App})
	body := map[string]any{"origin": code.URL, "device_id": "019691c2-8dc0-7654-8000-0000abc01234", "display_name": "Client"}
	outside, locks := filepath.Join(f.Root, "outside"), filepath.Join(f.Data(), "run", "git-credentials")
	replaceFixtureFile(t, filepath.Join(outside, "notes"), "someone's\n")
	before := treeOf(t, outside)
	lock := filepath.Join(locks, "abc01234.lock")
	for _, c := range []struct {
		place string
		put   func() error
	}{
		{locks, func() error { return os.Symlink(outside, locks) }},
		{lock, func() error { return os.Symlink(filepath.Join(outside, "notes"), lock) }},
		{lock, func() error { return os.Symlink(filepath.Join(outside, "missing"), lock) }},
		{lock, func() error { return os.Mkdir(lock, 0o755) }},
	} {
		if err := os.MkdirAll(filepath.Dir(c.place), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := c.put(); err != nil {
			t.Fatal(err)
		}
		response := f.Call(t, "POST", api.Prefix+"/git-credentials", body)
		if answer := response.JSON(t); response.Status != http.StatusServiceUnavailable || !strings.Contains(answer["message"].(string), c.place) {
			t.Errorf("%s: %d %s", c.place, response.Status, response.Body)
		}
		if after := treeOf(t, outside); !maps.Equal(before, after) {
			t.Fatalf("outside was %q, is %q", before, after)
		}
		if err := os.Remove(c.place); err != nil {
			t.Fatal(err)
		}
	}
	if response := f.Call(t, "POST", api.Prefix+"/git-credentials", body); response.Status != http.StatusOK {
		t.Errorf("without the links: %d %s", response.Status, response.Body)
	}
}
