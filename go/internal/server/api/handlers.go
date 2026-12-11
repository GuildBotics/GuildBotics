package api

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/loopbackauth"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/workspace"
)

// health names the server, the workspace it opened by the identity a client
// compares with the one it means, and this machine by its name. The
// identities are read, or created on first use, on every answer.
func (a *API) health(w http.ResponseWriter, r *http.Request) {
	selected := a.Selected()
	now := a.now()
	device, err := workspace.EnsureDeviceIdentity(a.data, a.machineName, now)
	var opened, workspaceID any
	if err == nil && selected.Workspace != "" {
		var identity workspace.WorkspaceIdentity
		identity, err = workspace.EnsureWorkspaceIdentity(a.identityRoot, selected.Workspace, now)
		opened, workspaceID = selected.Workspace, identity.WorkspaceID
	}
	if err != nil {
		a.log.Error("cannot read the identities", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	reply(w, http.StatusOK, map[string]any{
		"status":              "ok",
		"version":             base.BuildVersion(),
		"workspace_id":        workspaceID,
		"service_instance_id": a.instanceID,
		"command_time":        commandTime(),
		"workspace":           opened,
		"machine_name":        device.DisplayName,
	})
}

var (
	commandEpoch    = time.Now()
	lastCommandTime atomic.Uint64
)

// commandTime is the nanoseconds since the Unix epoch on a clock that only
// goes forward, even when the system's is adjusted: each answer is later
// than the one before.
func commandTime() uint64 {
	now := uint64(commandEpoch.UnixNano()) + uint64(time.Since(commandEpoch))
	for {
		last := lastCommandTime.Load()
		next := max(now, last+1)
		if lastCommandTime.CompareAndSwap(last, next) {
			return next
		}
	}
}

// shutdown asks the server to stop: it refuses new work at once, and
// cancels the work running when forced.
func (a *API) shutdown(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Force bool `json:"force,omitzero"`
		// Interrupt the agent turns of the work the patrol starts again,
		// rather than wait for them.
		Interrupt bool    `json:"interrupt,omitzero"`
		Reason    *string `json:"reason"`
	}
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	if reason := request.Reason; reason != nil && *reason != "update" && *reason != "restart" && *reason != "stop" {
		invalid(w, r, "unknown reason "+*reason)
		return
	}
	if request.Interrupt {
		a.Shutdown.InterruptPatrol()
	}
	reason := "stop"
	if request.Reason != nil {
		reason = *request.Reason
	}
	a.drainHub(reason, request.Force)
	reply(w, http.StatusAccepted, map[string]any{"service_running": a.scheduler.Running()})
}

func lowerHex(value string, length int) bool {
	return len(value) == length && !strings.ContainsFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	})
}

func (a *API) proof(w http.ResponseWriter, r *http.Request) {
	var request struct {
		TokenID string `json:"token_id"`
		Nonce   string `json:"nonce"`
	}
	if !decode(w, r, &request) {
		return
	}
	if !lowerHex(request.TokenID, 16) || !lowerHex(request.Nonce, 64) {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	proof, ok := a.auth.Proof(request.TokenID, request.Nonce)
	if !ok {
		fail(w, r, http.StatusUnauthorized, "unauthorized", nil)
		return
	}
	reply(w, http.StatusOK, map[string]any{"proof": proof})
}

// sameOriginPath is a path of this server: not //host or /\host, which a
// browser reads as another host.
func sameOriginPath(path string) bool {
	return utf8.RuneCountInString(path) <= 2048 && strings.HasPrefix(path, "/") &&
		(len(path) < 2 || path[1] != '/' && path[1] != '\\') &&
		!strings.ContainsFunc(path, func(r rune) bool { return unicode.IsSpace(r) || r == '#' })
}

// entryLink is a single-use link into the screens for the owner or an app.
func (a *API) entryLink(w http.ResponseWriter, r *http.Request) {
	var request struct {
		// Next is where the browser lands once in: a path of this server.
		// Absent is the root; null is no path.
		Next base.Maybe[string] `json:"next"`
	}
	if !decode(w, r, &request) {
		return
	}
	next := "/"
	if request.Next.Set {
		if request.Next.Value == nil {
			fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
			return
		}
		next = *request.Next.Value
	}
	if !sameOriginPath(next) {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	reply(w, http.StatusCreated, a.auth.EntryLink(next))
}

// startSession spends an entry code for the browser's session cookie.
func (a *API) startSession(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &request) {
		return
	}
	if len(request.Code) < 1 || len(request.Code) > 128 {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	cookie, csrf, ok, err := a.auth.StartSession(request.Code)
	if err != nil {
		a.log.Error("cannot save the session", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if !ok {
		fail(w, r, http.StatusUnauthorized, "unauthorized", nil)
		return
	}
	w.Header().Set("Set-Cookie", loopbackauth.SessionSetCookie(a.auth.CookieName(), cookie, int64(auth.SessionLifetime/time.Second)))
	reply(w, http.StatusOK, map[string]any{"csrf": csrf})
}

func (a *API) session(w http.ResponseWriter, r *http.Request) {
	csrf, ok := a.auth.SessionCSRF(r.Header)
	if !ok {
		fail(w, r, http.StatusUnauthorized, "unauthorized", nil)
		return
	}
	reply(w, http.StatusOK, map[string]any{"csrf": csrf})
}

// authorizeApp is the owner's consent to an app: where the browser takes
// the app's code.
func (a *API) authorizeApp(w http.ResponseWriter, r *http.Request) {
	var request auth.Authorization
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	redirect, ok := a.auth.Authorize(request)
	if !ok {
		fail(w, r, http.StatusBadRequest, "invalid", nil)
		return
	}
	reply(w, http.StatusCreated, map[string]any{"redirect": redirect})
}

// appToken spends a consent's code for the app's token.
func (a *API) appToken(w http.ResponseWriter, r *http.Request) {
	var request auth.Exchange
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	issued, ok, err := a.auth.AppToken(request)
	switch {
	case err != nil:
		a.log.Error("cannot save app token", "error", err)
		fail(w, r, http.StatusInternalServerError, "internal_error", nil)
	case !ok:
		fail(w, r, http.StatusBadRequest, "invalid", nil)
	case issued.Runner != "":
		// The code host issues a runner's token, as its owner.
		var host RunnerJoin
		if handler := a.codeHostHandler.Load(); handler != nil {
			host, _ = (*handler).(RunnerJoin)
		}
		token, err := "", errors.New("code host unavailable")
		if host != nil {
			token, err = host.JoinRunner(issued.Runner)
		}
		if err != nil {
			a.log.Error("cannot issue the runner's token", "error", err)
			fail(w, r, http.StatusInternalServerError, "internal_error", nil)
			return
		}
		reply(w, http.StatusCreated, map[string]string{"token": token})
	default:
		reply(w, http.StatusCreated, issued)
	}
}

// RunnerJoin is the embedded code host as the owner's consent to a runner
// reaches it (*branvil.Service offers it).
type RunnerJoin interface {
	// JoinRunner is a new token of the runner on device; it revokes the
	// runner's previous one.
	JoinRunner(device string) (string, error)
}
