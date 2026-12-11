package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"

	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/commands"
)

// uploadInput keeps the file of the multipart field "file" for runs to
// select by the ID it answers (POST /commands/input-files).
func (a *API) uploadInput(w http.ResponseWriter, r *http.Request) {
	invalid := func(key string) {
		refuse(w, r, &commands.Refusal{Status: http.StatusBadRequest, Code: "command_input_file_invalid", Key: "app_api.errors." + key})
	}
	failed := func(err error) {
		a.log.Error("cannot save a command input file", "error", err.Error())
		fail(w, r, http.StatusInternalServerError, "command_input_file_save_failed", nil)
	}
	parts, err := r.MultipartReader()
	if err != nil {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	for {
		part, err := parts.NextRawPart()
		if errors.Is(err, io.EOF) {
			fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
			return
		}
		if err != nil {
			invalid("command_input_file_unreadable")
			return
		}
		// The name as the client sent it: Part.FileName keeps only what
		// follows the last separator of this machine.
		_, params, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if params["name"] != "file" {
			continue
		}
		store := commands.InputsOf(a.data)
		id, path, err := store.Upload(params["filename"], part)
		switch {
		case errors.Is(err, commands.ErrInputTooLarge):
			invalid("command_input_file_too_large")
			return
		case errors.Is(err, commands.ErrInputEmpty):
			invalid("command_input_file_empty")
			return
		case errors.As(err, new(commands.InputUnreadable)):
			invalid("command_input_file_incomplete")
			return
		case err != nil:
			failed(err)
			return
		}
		guest, err := environment.GuestPath(path)
		if err != nil {
			failed(err)
			return
		}
		reply(w, http.StatusOK, map[string]any{"id": id, "path": filepath.Clean(path), "guest_path": guest})
		return
	}
}
