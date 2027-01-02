package api

import (
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/toollogin"
)

// Routes are the API's registered routes.
func (a *API) Routes() (routes []loopbackauth.Route) {
	for _, r := range a.routes() {
		routes = append(routes, r.Route)
	}
	return routes
}

// MainPaths are the screens' paths.
var MainPaths = mainPaths

// Receipts are the runs clients asked for under IDs of their own.
func (a *API) Receipts() *commands.Receipts { return &a.receipts }

// OccupyManual holds the manual slot as the run trace would, until
// release.
func (a *API) OccupyManual(trace string) (release func()) {
	place, _ := a.manual.Take(nil, "")
	place.Hold(trace)
	return place.Release
}

// Watch tells watch of every event a run announces from now on, in order.
func (a *API) Watch(watch func(map[string]any)) { a.watch.Store(&watch) }

// DiagnosticRecords supplies the selected workspace's diagnostic recorder to tests.
func (a *API) DiagnosticRecords() observability.Diagnostics {
	return a.recorder.Diagnostics(a.Selected().Workspace)
}

// SetDiagnosticToolService installs the fake private runtime before a test's calls.
func (a *API) SetDiagnosticToolService(service *toollogin.Service) { a.toolLogin = service }
