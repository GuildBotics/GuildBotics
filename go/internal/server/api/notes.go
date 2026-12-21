package api

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"path/filepath"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/member"
	"guildbotics/go/internal/workspace"
)

func (a *API) notes(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	if root == "" {
		fail(w, r, 409, "config_not_found", nil)
		return
	}
	m := member.Memory{
		Root:   filepath.Join(root, ".guildbotics", "state", "documents"),
		Person: "owner", DecodeMetadata: config.ParseYAML, Now: a.now,
		Writes: base.NewSharedWrites(a.identityRoot, root),
	}
	var err error
	if r.Method == "GET" {
		var notes member.NoteList
		notes, err = m.Notes()
		if err == nil {
			reply(w, 200, notes)
			return
		}
	} else {
		var c member.NoteChange
		if !decode(w, r, &c, json.RejectUnknownMembers(true)) {
			return
		}
		device, e := workspace.EnsureDeviceIdentity(a.data, a.machineName, a.now())
		err = e
		if err == nil {
			m.Device = device.DeviceID
			err = m.ChangeNote(c)
			if err == nil {
				reply(w, 200, map[string]any{})
				return
			}
		}
	}
	if refusal, ok := errors.AsType[*member.Error](err); ok {
		reply(w, 409, map[string]any{"code": "note_conflict", "message": refusal.Render(language(r)), "context": map[string]any{}})
		return
	}
	fail(w, r, 500, "internal_error", nil)
}
