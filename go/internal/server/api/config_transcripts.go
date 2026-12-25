package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/server/ops/commands"
)

const transcriptFile = "transcripts.yml"

func transcriptSizes(dir string) (int64, int64) {
	var size, count int64
	entries, _ := os.ReadDir(dir)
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

func transcriptRetention(value any) int64 {
	days := int64(30)
	switch v := value.(type) {
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			days = n
		}
	case int64:
		if v != 0 {
			days = v
		}
	case uint64:
		if v > 0 && v <= 1<<63-1 {
			days = int64(v)
		}
	}
	return max(1, days)
}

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
			path, err := view.Path(transcriptFile)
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
	snapshot, err := service.Repository.ReadConfig(transcriptFile)
	if err == nil && snapshot == nil {
		err = config.CheckAbsent(filepath.Join(configDir(root), transcriptFile))
	}
	if err != nil {
		a.setupError(w, r, err)
		return
	}
	var stored map[string]any
	if snapshot != nil {
		// Saving replaces what is not YAML, so the screen has to open.
		value, _ := config.ParseYAML(snapshot.Content)
		stored, _ = value.(map[string]any)
	}
	detail := "standard"
	if d, ok := stored["detail"].(string); ok && strings.EqualFold(strings.TrimSpace(d), "full") {
		detail = "full"
	}
	run := filepath.Join(root, ".guildbotics", "local", "run")
	sessions := filepath.Join(run, "sessions")
	total, _ := transcriptSizes(sessions)
	memory, journals := transcriptSizes(filepath.Join(root, ".guildbotics", "state", "documents", "memory_events"))
	var index int64
	if info, err := os.Stat(filepath.Join(run, "diagnostics.jsonl")); err == nil {
		index = info.Size()
	}
	reply(w, 200, map[string]any{"detail": detail, "retention_days": transcriptRetention(stored["retention_days"]), "sessions_dir": sessions,
		"total_size_bytes": total, "index_size_bytes": index, "index_rewrite_threshold_bytes": 8 << 20,
		"memory_size_bytes": memory, "memory_max_size_bytes": (8 << 20) * max(1, journals),
	})
}
