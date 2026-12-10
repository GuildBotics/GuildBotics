package observability

// Completed replies replace deltas; interrupted replies retain partial text.

import (
	"strings"
)

func collapse(records []any) []any {
	records = append([]any(nil), records...)
	pending := map[string][]int{}
	thinking := map[string][]int{}
	dropped := map[int]bool{}
	for i, r := range records {
		if !eqStr(get(r, "type"), "agent_runtime.assistant") {
			continue
		}
		stream := asText(get(r, "span_id"))
		switch asText(get(r, "payload", "name")) {
		case "started", "delta":
			pending[stream] = append(pending[stream], i)
		case "thinking":
			thinking[stream] = append(thinking[stream], i)
		case "completed":
			for _, i := range pending[stream] {
				dropped[i] = true
			}
			delete(pending, stream)
		}
	}
	for _, indexes := range thinking {
		start := 0
		for end := 1; end <= len(indexes); end++ {
			if end == len(indexes) || indexes[end] != indexes[end-1]+1 {
				if run := indexes[start:end]; len(run) >= 2 {
					merge(records, run, "thinking", dropped)
				}
				start = end
			}
		}
	}
	for _, indexes := range pending {
		var deltas []int
		for _, i := range indexes {
			if eqStr(get(records[i], "payload", "name"), "delta") {
				deltas = append(deltas, i)
			}
		}
		if len(deltas) > 0 {
			merge(records, deltas, "partial", dropped)
			anchor := deltas[len(deltas)-1]
			for _, i := range indexes {
				if i != anchor {
					dropped[i] = true
				}
			}
		}
	}
	var kept []any
	for i, r := range records {
		if !dropped[i] {
			kept = append(kept, r)
		}
	}
	return kept
}

func merge(records []any, indexes []int, name string, dropped map[int]bool) {
	anchor := indexes[len(indexes)-1]
	var message strings.Builder
	for _, i := range indexes {
		message.WriteString(asText(get(records[i], "payload", "message")))
	}
	payload := map[string]any{"name": name, "message": takeChars(message.String(), 8192)}
	if name == "partial" {
		payload["partial"] = true
	}
	record := cloneObject(records[anchor].(map[string]any))
	record["payload"] = payload
	records[anchor] = record
	for _, i := range indexes {
		if i != anchor {
			dropped[i] = true
		}
	}
}
