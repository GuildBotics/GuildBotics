package api

import (
	"errors"
	"net/http"

	"guildbotics/go/internal/environment"
)

func (a *API) diagnosticFiles(w http.ResponseWriter, r *http.Request) {
	files, oversized := []string{}, []string{}
	run, err := environment.CompletedRunFiles(a.data, r.PathValue("id"))
	if err == nil {
		defer run.Close()
		files, oversized, err = run.List(environment.RunFileLimit)
		if err != nil {
			a.diagnosticResult(w, r, nil, err)
			return
		}
	}
	reply(w, 200, map[string]any{"files": files, "oversized": oversized, "pending": errors.Is(err, environment.ErrRunActive)})
}

func (a *API) diagnosticFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if !r.URL.Query().Has("path") {
		fail(w, r, 400, "validation_error", nil)
		return
	}
	data, err := environment.ReadRunFile(a.data, r.PathValue("id"), path)
	if err == nil {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment")
		_, _ = w.Write(data)
		return
	}
	fail(w, r, 404, "command_run_file_missing", nil)
}
