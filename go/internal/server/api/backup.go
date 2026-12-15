package api

import (
	"net/http"
	"os"
	"path/filepath"

	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/protocol/backup"
	"guildbotics/go/internal/server/ops/auth"
)

func (a *API) backup(w http.ResponseWriter, r *http.Request) {
	gen := a.auth.BackupGeneration(r.Header)
	var q protocol.BackupRequest
	if !decode(w, r, &q) {
		return
	}
	if q.Result == "" {
		if !a.backupLock.TryLock() {
			w.WriteHeader(503)
			return
		}
		defer a.backupLock.Unlock()
	}
	kind, err := a.auth.Transfer(gen, q)
	if err != nil {
		invalid(w, r, "backup")
		return
	}
	if kind == "" {
		w.WriteHeader(204)
		return
	}
	reason := "create"
	defer func() {
		if reason != "" {
			_, _ = a.auth.Transfer(gen, protocol.BackupRequest{Kind: kind, Result: reason})
		}
	}()
	if a.createBackup == nil {
		w.WriteHeader(503)
		return
	}
	temp, err := os.MkdirTemp(a.data, ".backup-")
	if err != nil {
		w.WriteHeader(500)
		return
	}
	defer os.RemoveAll(temp)
	path := filepath.Join(temp, "archive")
	if err = a.createBackup(r.Context(), path, kind == "light"); err != nil {
		w.WriteHeader(500)
		return
	}
	if !a.auth.Allows(gen, auth.Backup) {
		deny(w, r, auth.Unauthorized)
		return
	}
	w.Header().Set("X-Backup-Kind", kind)
	w.Header().Set("Content-Type", "application/x-tar")
	reason = "stream"
	if backup.Send(w, path) == nil {
		reason = ""
	}
}
