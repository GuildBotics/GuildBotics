package api

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/server/ops/commands"
)

// canonicalUUID is a UUID as its canonical, lowercase spelling.
var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// gitCredentialRequest asks for this machine's Git token of the embedded
// code host at Origin.
type gitCredentialRequest struct {
	Origin      string `json:"origin"`
	DeviceID    string `json:"device_id"`
	DisplayName string `json:"display_name"`
}

// valid is checked before the device's ID or name enters a path or a
// token's label.
func (r gitCredentialRequest) valid() bool {
	return canonicalUUID.MatchString(r.DeviceID) && strings.TrimSpace(r.DisplayName) != "" &&
		len(r.DisplayName) <= 241 && !strings.ContainsFunc(r.DisplayName, unicode.IsControl)
}

// gitCredentials issues the requesting device's own token of the embedded
// code host, rotating the one it had; an origin the server does not serve
// answers null. The credential goes straight to the answer, never to a
// record.
func (a *API) gitCredentials(w http.ResponseWriter, r *http.Request) {
	var request gitCredentialRequest
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	if !request.valid() {
		invalid(w, r, "device")
		return
	}
	app := a.memberApp()
	if app == nil || !strings.EqualFold(request.Origin, strings.TrimRight(app.BaseURL, "/")) {
		reply(w, http.StatusOK, nil)
		return
	}
	unavailable := &commands.Refusal{Status: http.StatusServiceUnavailable, Code: "git_credentials", Key: "app_api.errors.internal_error"}
	// By the legacy label's suffix: devices whose suffixes collide never
	// rotate at once either.
	lock, err := base.Area(a.data).HoldLock(filepath.Join(a.data, "run", "git-credentials", request.DeviceID[len(request.DeviceID)-8:]+".lock"), time.Minute)
	if refused := commands.PathRefusal(http.StatusServiceUnavailable, "git_credentials", err); refused != nil {
		refuse(w, r, refused)
		return
	}
	if err != nil {
		refuse(w, r, unavailable)
		return
	}
	defer lock.Release()
	generation, ok := a.auth.RequestGeneration(r.Header)
	if !ok {
		fail(w, r, http.StatusUnauthorized, "unauthorized", nil)
		return
	}
	credential, err := app.MachineGitCredential(request.Origin, request.DeviceID, request.DisplayName, generation)
	if service, ok := errors.AsType[*base.ServiceError](err); ok {
		var params []string
		for k, v := range service.Args() {
			params = append(params, k, v)
		}
		refuse(w, r, &commands.Refusal{Status: http.StatusServiceUnavailable, Code: "git_credentials", Key: service.Key(), Params: params})
		return
	}
	if err != nil {
		refuse(w, r, unavailable)
		return
	}
	if credential == nil {
		reply(w, http.StatusOK, nil)
		return
	}
	reply(w, http.StatusOK, map[string]string{"username": credential.Username(), "password": credential.Password()})
}
