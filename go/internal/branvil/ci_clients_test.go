package branvil_test

import (
	"net/http"
	"reflect"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

// The runner API's client release is the host's answer, which only a
// runner's Bearer token reaches.
func TestOnlyARunnerReachesTheHostsClientRelease(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := w.Member(w.Owner, "client-runner", "runner")
	status, body := w.Get("/runner/member-runs/package", runner)
	branviltest.WantError(t, status, body, http.StatusForbidden, "forbidden", "runner with member runs disabled")
	status, body = w.Post("/runner/cache", runner, []string{"invalid-id"})
	branviltest.WantError(t, status, body, http.StatusBadRequest, "invalid", "malformed cache attempt ID")
	for _, c := range []struct {
		path   string
		binary bool
	}{{"/runner/clients/fixture-target", false}, {"/runner/clients/fixture-target/binary", true}} {
		status, body := w.Get(c.path, runner)
		if want := map[string]any{"target": "fixture-target", "binary": c.binary}; status != http.StatusOK || !reflect.DeepEqual(body, want) {
			t.Errorf("%s: %d %v", c.path, status, body)
		}
		for _, caller := range []string{w.Owner, w.Rowan} {
			status, body := w.Get(c.path, caller)
			branviltest.WantError(t, status, body, http.StatusForbidden, "forbidden", c.path+" as a member that is not a runner")
		}
		status, body = w.Get(c.path, "bvt_unknown")
		branviltest.WantError(t, status, body, http.StatusUnauthorized, "unauthorized", c.path+" with an unknown token")
		// The owner's browser session is no runner's credential.
		request, err := http.NewRequest("GET", w.URL+branvil.APIPrefix+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Cookie", branviltest.SessionCookie)
		status, body = w.Do(request)
		branviltest.WantError(t, status, body, http.StatusUnauthorized, "unauthorized", c.path+" with a session")
	}
}
