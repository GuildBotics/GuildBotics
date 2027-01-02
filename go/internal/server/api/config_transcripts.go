package api

import (
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/ops/commands"
)

func transcriptSizes(area base.Area, dir string) (int64, int64) {
	var size, count int64
	entries, _ := area.ReadDir(dir)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			size += info.Size()
			count++
		}
	}
	return size, count
}

// The form and pruning must agree on whether a retention policy was read.
func readTranscripts(root string) (map[string]any, int64, error) {
	_, stored, err := config.ViewOf(configDir(root)).CheckedMapping(commands.TranscriptFile)
	value, set := stored["retention_days"]
	if err != nil || !set {
		return stored, 30, err
	}
	switch v := value.(type) {
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return stored, max(1, n), nil
		}
	case int64:
		return stored, max(1, v), nil
	case uint64:
		if v == 0 {
			return stored, 30, nil
		}
		if v <= 1<<63-1 {
			return stored, int64(v), nil
		}
	}
	return stored, 30, errRetentionDays
}

var errRetentionDays = errors.New("invalid retention_days")

func (a *API) transcriptSettings(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Detail string `json:"detail"`
		Days   int64  `json:"retention_days"`
	}
	put := r.Method == http.MethodPut
	if put {
		if !decode(w, r, &form) {
			return
		}
		if form.Days < 1 || form.Days > 3650 {
			invalid(w, r, "retention_days must be between 1 and 3650")
			return
		}
		if form.Detail != "standard" && form.Detail != "full" {
			invalid(w, r, "detail must be standard or full")
			return
		}
	}
	root, resolved := a.requestedWorkspace(w, r)
	if !resolved {
		return
	}
	if root == "" {
		key := "workspace_not_configured.plain"
		if put {
			key = "workspace_not_configured.transcripts"
		}
		refuse(w, r, &commands.Refusal{Status: 409, Code: "workspace_not_configured", Key: "app_api.errors." + key})
		return
	}
	service, err := a.setupAt(root)
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	if put {
		_, err = service.Repository.Write(nil, nil, func(view config.View, w *base.Writer) error {
			path, err := view.Path(commands.TranscriptFile)
			if err != nil {
				return err
			}
			return w.WriteJSON(path, form)
		}, func(config.View) (config.Revisions, error) { return nil, nil })
		if err != nil {
			a.setupError(w, r, err)
			return
		}
	}
	// Explicitly saving the form can replace an invalid document.
	stored, days, err := readTranscripts(root)
	var warning string
	if err != nil {
		lang := language(r)
		path := filepath.Join(configDir(root), commands.TranscriptFile)
		reason := base.DecodeReason(lang, err)
		if file, ok := errors.AsType[*config.FileError](err); ok {
			reason = base.DecodeReason(lang, file.Err)
		} else if errors.Is(err, errRetentionDays) {
			reason = base.T(lang, "app_api.errors.retention_days_invalid")
		}
		warning = base.T(lang, "app_api.errors.transcripts_unreadable", "path", path, "reason", reason)
		if rejected := commands.PathRefusal(400, "unsafe_host_path", err); rejected != nil {
			rejected.Reason = warning
			refuse(w, r, rejected)
			return
		}
	}
	detail := "standard"
	if commands.FullTranscript(stored) {
		detail = "full"
	}
	area := base.WorkspaceArea(root)
	run := filepath.Join(root, ".guildbotics", "local", "run")
	sessions := filepath.Join(run, "sessions")
	total, _ := transcriptSizes(area, sessions)
	memory, journals := transcriptSizes(area, filepath.Join(root, ".guildbotics", "state", "documents", "memory_events"))
	var index int64
	if info, err := area.Stat(filepath.Join(run, "diagnostics.jsonl")); err == nil {
		index = info.Size()
	}
	reply(w, 200, map[string]any{"detail": detail, "retention_days": days, "read_error": warning, "sessions_dir": sessions,
		"total_size_bytes": total, "index_size_bytes": index, "index_rewrite_threshold_bytes": 8 << 20,
		"memory_size_bytes": memory, "memory_max_size_bytes": (8 << 20) * max(1, journals),
	})
}
