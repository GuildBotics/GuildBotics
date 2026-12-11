package branvil

import (
	"net/http"

	"guildbotics/go/internal/loopbackauth"
)

// runnerClientRoutes are the host's client release on the runner API, so a
// runner updates itself with its own token.
func (a *App) runnerClientRoutes() []Route {
	client := func(binary bool) func(*request, http.ResponseWriter) {
		return func(r *request, w http.ResponseWriter) {
			if _, err := a.memberRunnerCaller(r); err != nil {
				writeError(w, err)
				return
			}
			if a.host == nil {
				panic("runner routes require a host")
			}
			a.host.RunnerClient(w, r.Request, r.path("target"), binary)
		}
	}
	return []Route{
		{"GET", "/runner/clients/{target}", loopbackauth.RunnerBearer, client(false)},
		{"GET", "/runner/clients/{target}/binary", loopbackauth.RunnerBearer, client(true)},
	}
}

// memberRunnerCaller is the runner calling a route the host answers: only
// with a Bearer token, never the host's browser session.
func (a *App) memberRunnerCaller(r *request) (*caller, error) {
	if len(r.Header.Values("Authorization")) == 0 {
		return nil, errUnauthorized()
	}
	c, err := a.authenticate(r.Request)
	if err != nil {
		return nil, err
	}
	return c, requireRunner(c)
}
