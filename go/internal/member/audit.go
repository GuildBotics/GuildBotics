package member

import (
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
)

func (m Memory) auditDoc(action string, d document, fields []string) {
	payload := m.summary(d)
	payload["source"] = d.meta["source"]
	if fields == nil {
		fields = []string{}
	}
	payload["changed_fields"] = fields
	m.audit(action, payload, map[string]any{
		"memory.doc_id": d.id, "memory.path": payload["path"],
		"memory.scope": d.scope, "memory.kind": d.meta["kind"],
	})
}

func (m Memory) audit(action string, payload, attributes map[string]any) {
	if !safeID(m.Device) {
		return
	}
	if attributes == nil {
		attributes = map[string]any{}
	}
	attributes["memory.action"] = action
	label := memoryText(payload, "title")
	if label == "" {
		label = memoryText(payload, "doc_id")
	}
	if action == "recall" {
		var queries []string
		for _, raw := range payload["query_keywords"].([]any) {
			queries = append(queries, raw.(string))
		}
		label = strings.Join(queries, ", ")
		attributes["memory.result_count"], attributes["memory.duration_ms"] = payload["result_count"], payload["duration_ms"]
		payload["changed_fields"] = []string{}
	}
	row := m.Mask.Redact(map[string]any{
		"schema_version": base.SharedRecordSchemaVersion, "person_id": m.Person, "kind": "memory",
		"type": "memory." + action, "timestamp": m.Now().UTC().Format(time.RFC3339),
		"message": "memory " + action + ": " + label, "attributes": attributes, "payload": payload,
	}).(map[string]any)
	if m.Audit != nil {
		m.Audit(row)
	}
	_ = writeAudit(m.Writes, filepath.Join(m.Root, "memory_events", m.Device+".jsonl"), row, memoryAuditLimit)
}

func writeAudit(writes *base.SharedWrites, path string, row map[string]any, limit int) error {
	line, err := base.CompactJSON(row)
	if err != nil {
		return err
	}
	if size := len(line) + 1; size > limit {
		row = maps.Clone(row)
		attributes, _ := row["attributes"].(map[string]any)
		keep := map[string]any{}
		for _, key := range []string{"memory.action", "memory.doc_id", "memory.scope", "memory.kind"} {
			if value, ok := attributes[key]; ok {
				keep[key] = value
			}
		}
		summary := map[string]any{"truncated": true, "original_size_bytes": size}
		row["attributes"], row["message"], row["payload"] = keep, "memory audit payload omitted because it exceeded the file limit", summary
		line, err = base.CompactJSON(row)
		if err != nil {
			return err
		}
		if len(line)+1 > limit {
			line, err = base.CompactJSON(summary)
			if err != nil {
				return err
			}
		}
	}
	return writes.Transaction(func(w *base.Writer) error {
		info, err := base.WorkspaceArea(writes.Workspace).Stat(path)
		if errors.Is(err, fs.ErrNotExist) || err == nil && info.Size()+int64(len(line))+1 <= int64(limit) {
			return w.AppendText(path, line+"\n")
		}
		if err != nil {
			return err
		}
		_, err = w.UpdateText(path, func(current *string) (*string, error) {
			if current == nil {
				value := line + "\n"
				return &value, nil
			}
			if len(*current)+len(line)+1 <= limit {
				value := *current + line + "\n"
				return &value, nil
			}
			rows := strings.Split(strings.TrimSuffix(*current, "\n"), "\n")
			size := len(line) + 1
			tail := []string{line}
			for _, old := range slices.Backward(rows) {
				if size+len(old)+1 > limit {
					break
				}
				size += len(old) + 1
				tail = append(tail, old)
			}
			slices.Reverse(tail)
			value := strings.Join(tail, "\n") + "\n"
			return &value, nil
		})
		return err
	})
}
