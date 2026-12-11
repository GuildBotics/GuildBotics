package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strconv"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/server/ops/commands"
)

// CIImages is the embedded code host's CI image cache as its owner reaches
// it: the code host's handler offers it when the code host runs CI
// (*branvil.Service does).
type CIImages interface {
	// CIImageState is the CI settings and the image operation in progress.
	CIImageState(ctx context.Context) (any, error)
	// LoadCIImage starts loading the archive at path on this machine into
	// the automatic runner, and answers the CI settings.
	LoadCIImage(ctx context.Context, path string) (any, error)
}

// loadCIImage starts loading a CI archive into the embedded code host's
// runner, as its owner (POST /intelligences/agent-environment/ci-images).
func (a *API) loadCIImage(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Path *string `json:"path"`
	}
	if !decode(w, r, &input, json.RejectUnknownMembers(true)) {
		return
	}
	if input.Path == nil {
		invalid(w, r, "missing field `path`")
		return
	}
	a.ciImages(w, r, func(owner CIImages) (any, error) { return owner.LoadCIImage(r.Context(), *input.Path) })
}

// ciImagesState answers the embedded code host's CI state while a load runs
// (POST /intelligences/agent-environment/ci-images/state).
func (a *API) ciImagesState(w http.ResponseWriter, r *http.Request) {
	if !decode(w, r, &struct{}{}, json.RejectUnknownMembers(true)) {
		return
	}
	a.ciImages(w, r, func(owner CIImages) (any, error) { return owner.CIImageState(r.Context()) })
}

func (a *API) ciImages(w http.ResponseWriter, r *http.Request, operation func(CIImages) (any, error)) {
	var owner CIImages
	if handler := a.codeHostHandler.Load(); handler != nil {
		owner, _ = (*handler).(CIImages)
	}
	if owner == nil {
		refuse(w, r, &commands.Refusal{Status: http.StatusBadRequest, Code: "branvil", Key: "integrations.branvil.api.stopped"})
		return
	}
	state, err := operation(owner)
	if err != nil {
		refuse(w, r, branvilRefusal(err, "ci_images"))
		return
	}
	reply(w, http.StatusOK, state)
}

// branvilRefusal is a refusal of the code host's operation as the setup
// screens say it: what the code host said, and which operation it refused.
// An owner's CI image operation meets no refusal with a sentence of its own.
func branvilRefusal(err error, operation string) *commands.Refusal {
	e := &branvil.AppError{Status: http.StatusInternalServerError, Code: "internal", Message: err.Error()}
	errors.As(err, &e)
	message := []rune(e.Message)
	status := http.StatusBadRequest
	if e.Status == http.StatusServiceUnavailable {
		status = e.Status
	}
	return &commands.Refusal{Status: status, Code: "branvil", Key: "integrations.branvil.api.refused",
		Params: []string{"operation", operation, "status", strconv.Itoa(e.Status), "code", e.Code,
			"message", string(message[:min(len(message), 500)])}}
}
