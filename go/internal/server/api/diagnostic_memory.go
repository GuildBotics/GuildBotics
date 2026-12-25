package api

import (
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

func diagnosticJSON(value any) string {
	s, _ := base.CompactJSON(value)
	return s
}

func recordStamp(value string) time.Time {
	stamp, _ := observability.ParseTimestamp(value)
	return stamp
}

func memoryEventStamp(value string) time.Time {
	if stamp, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return stamp
	}
	stamp, _ := time.Parse("2006-01-02T15:04:05.999999999", value)
	return stamp
}

func (a *API) diagnosticMemory(w http.ResponseWriter, r *http.Request) {
	query, limit, ok := diagnosticLimit(w, r)
	if !ok {
		return
	}
	events := []any{}
	if root := a.Selected().Workspace; root != "" {
		area := base.WorkspaceArea(root)
		documents := filepath.Join(root, ".guildbotics", "state", "documents")
		since, until := memoryEventStamp(query.Get("since")), memoryEventStamp(query.Get("until"))
		type entry struct {
			stamp time.Time
			value map[string]any
		}
		matches := []entry{}
		paths, _ := area.ReadDir(filepath.Join(documents, "memory_events"))
		for _, path := range paths {
			if filepath.Ext(path.Name()) != ".jsonl" || !path.Type().IsRegular() {
				continue
			}
			data, err := area.Read(filepath.Join(documents, "memory_events", path.Name()))
			if err != nil || !utf8.Valid(data) {
				continue
			}
			for line := range strings.SplitSeq(string(data), "\n") {
				raw, _ := base.ParseJSON([]byte(line))
				event := jsonObject(raw)
				if event == nil {
					continue
				}
				attrs, payload := jsonObject(event["attributes"]), jsonObject(event["payload"])
				stamp := memoryEventStamp(jsonTextField(event, "timestamp"))
				if !since.IsZero() && (stamp.IsZero() || stamp.Before(since)) ||
					!until.IsZero() && (stamp.IsZero() || stamp.After(until)) {
					continue
				}
				if !strings.Contains(strings.ToLower(diagnosticJSON(payload["source"])), strings.ToLower(query.Get("source"))) {
					continue
				}
				fields := map[string]any{"person_id": event["person_id"], "trace_id": event["trace_id"], "doc_id": attrs["memory.doc_id"], "action": attrs["memory.action"]}
				matched := true
				for key, value := range fields {
					if filter := query.Get(key); filter != "" && value != filter {
						matched = false
						break
					}
				}
				if !matched {
					continue
				}
				search := map[string]any{"type": event["type"], "message": event["message"], "person_id": event["person_id"], "attributes": attrs, "payload": payload}
				if strings.Contains(strings.ToLower(diagnosticJSON(search)), strings.ToLower(query.Get("q"))) {
					matches = append(matches, entry{stamp, event})
				}
			}
		}
		slices.Reverse(matches)
		sort.SliceStable(matches, func(i, j int) bool { return matches[i].stamp.After(matches[j].stamp) })
		for _, match := range matches[:min(limit, len(matches))] {
			events = append(events, memoryEvent(documents, match.value))
		}
	}
	reply(w, 200, map[string]any{"event_count": len(events), "events": events})
}

func memoryEvent(root string, event map[string]any) map[string]any {
	attrs, payload := jsonObject(event["attributes"]), jsonObject(event["payload"])
	path := jsonTextField(attrs, "memory.path")
	action, ok := attrs["memory.action"].(string)
	if !ok {
		action = strings.TrimPrefix(jsonTextField(event, "type"), "memory.")
	}
	source := []any{}
	for _, v := range diagnosticArray(payload["source"]) {
		if item := jsonObject(v); item != nil {
			source = append(source, item)
		}
	}
	stringsIn := func(key string) []string {
		values := []string{}
		for _, v := range diagnosticArray(payload[key]) {
			if value, ok := v.(string); ok {
				values = append(values, value)
			}
		}
		return values
	}
	var resultCount any
	switch count := payload["result_count"].(type) {
	case int64:
		resultCount = count
	case uint64:
		if count <= 1<<63-1 {
			resultCount = count
		}
	}
	var duration any
	switch n := payload["duration_ms"].(type) {
	case float64, int64, uint64:
		duration = n
	}
	return map[string]any{
		"timestamp": jsonTextField(event, "timestamp"), "action": action, "person_id": jsonTextField(event, "person_id"),
		"scope": jsonTextField(attrs, "memory.scope"), "doc_id": jsonTextField(attrs, "memory.doc_id"), "path": path,
		"title": jsonTextField(payload, "title"), "summary": jsonTextField(payload, "summary"), "kind": jsonTextField(attrs, "memory.kind"),
		"trace_id": event["trace_id"], "run_id": jsonTextField(attrs, "run_id"), "task_run_id": jsonTextField(attrs, "task_run_id"),
		"source": source, "changed_fields": stringsIn("changed_fields"), "query_keywords": stringsIn("query_keywords"),
		"result_count": resultCount, "duration_ms": duration, "body_preview": memoryPreview(root, path),
	}
}

func diagnosticArray(value any) []any {
	array, _ := value.([]any)
	return array
}

func memoryPreview(root, path string) string {
	prefix, relative, ok := strings.Cut(path, "/")
	if !ok || prefix != "documents" {
		return ""
	}
	parts := strings.Split(relative, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\\x00") {
			return ""
		}
	}
	dir, err := base.OpenHostDirectory(filepath.Join(root, filepath.Join(parts...)), false)
	if err != nil {
		return ""
	}
	defer dir.Close()
	file, err := dir.OpenRegular("body.md")
	if err != nil {
		return ""
	}
	defer file.Close()
	const chars = 800
	prefixBytes, err := io.ReadAll(io.LimitReader(file, chars*utf8.UTFMax))
	if err != nil {
		return ""
	}
	offset := 0
	for range chars {
		if offset == len(prefixBytes) {
			break
		}
		r, width := utf8.DecodeRune(prefixBytes[offset:])
		if r == utf8.RuneError && width == 1 {
			return ""
		}
		offset += width
	}
	return string(prefixBytes[:offset])
}
