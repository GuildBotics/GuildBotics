package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/server/ops/commands"
)

func (a *API) machines(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var req struct {
			Schedule auth.Schedule `json:"schedule,omitzero"`
			Action   string        `json:"action"`
			ID       string        `json:"id"`
			Roles    []auth.Role   `json:"roles,omitzero"`
		}
		if !decode(w, r, &req, json.RejectUnknownMembers(true)) {
			return
		}
		err := auth.ErrApplication
		switch req.Action {
		case "schedule":
			err = a.auth.SetSchedule(req.Schedule)
		case "approve":
			if len(req.Roles) > 0 {
				err = a.auth.Decide(req.ID, req.Roles)
			}
		case "reject":
			err = a.auth.Decide(req.ID, nil)
		case "disconnect":
			err = a.auth.Detach(req.ID)
		case "resume":
			err = a.auth.Resume(req.ID)
		}
		if err != nil {
			invalid(w, r, "machine")
			return
		}
	}
	records, pending := a.auth.Machines()
	type machine struct {
		auth.Machine
		Runner string `json:"runner,omitzero"`
	}
	machines := make([]machine, len(records))
	for i, m := range records {
		machines[i] = machine{m, m.RunnerName()}
	}
	host, _ := os.Hostname()
	fingerprint := ""
	hostKey := "/etc/ssh/ssh_host_ed25519_key.pub"
	if a.ssh.ProgramData != "" {
		hostKey = filepath.Join(a.ssh.ProgramData, "ssh", "ssh_host_ed25519_key.pub")
	}
	if key, err := os.ReadFile(hostKey); err == nil {
		parts := strings.Fields(string(key))
		if len(parts) > 1 {
			if raw, err := base64.StdEncoding.DecodeString(parts[1]); err == nil {
				hash := sha256.Sum256(raw)
				fingerprint = "SHA256:" + base64.RawStdEncoding.EncodeToString(hash[:])
			}
		}
	}
	port := strings.TrimPrefix(a.auth.BaseURL(), "http://127.0.0.1:")
	reply(w, http.StatusOK, map[string]any{"schedule": a.auth.Schedule(), "machines": machines, "pending": pending, "host": host, "port": port, "fingerprint": fingerprint,
		"hub": map[string]string{"name": a.machineName, "runner": commands.HubRunner}})
}

func (a *API) machineExchange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &req, json.RejectUnknownMembers(true)) {
		return
	}
	m, token, err := a.auth.Redeem(req.Code)
	if err != nil {
		deny(w, r, auth.Unauthorized)
		return
	}
	backup := ""
	if slices.Contains(m.Roles, auth.Backup) {
		backup, err = a.auth.BackupToken(m.Generation)
		if err != nil {
			fail(w, r, 500, "internal_error", nil)
			return
		}
	}
	runner := ""
	if slices.Contains(m.Roles, auth.Runner) {
		app := a.memberApp()
		if app == nil {
			fail(w, r, http.StatusServiceUnavailable, "internal_error", nil)
			return
		}
		runner, err = app.MachineRunner(m.ID[:32], m.Generation, m.Name)
		if err != nil {
			fail(w, r, http.StatusInternalServerError, "internal_error", nil)
			return
		}
	}
	reply(w, http.StatusCreated, map[string]any{"backup": backup, "roles": m.Roles, "token": token, "runner": runner})
}
