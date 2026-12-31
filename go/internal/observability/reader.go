package observability

// Reading the index and command transcripts written by either host.

import (
	"path/filepath"
	"sort"
	"strings"
)

type stampKey struct {
	micros int64
	text   string
}

func (k stampKey) less(o stampKey) bool {
	return k.micros < o.micros || k.micros == o.micros && k.text < o.text
}

// stamp is a record's time to order it by: its microseconds, then its text.
func stamp(value any) stampKey {
	s := str(value, "timestamp")
	t, ok := recordTime(s)
	if !ok {
		return stampKey{0, s}
	}
	return stampKey{t.UnixMicro(), s}
}

func sortByStamp(records []any) {
	sort.SliceStable(records, func(i, j int) bool { return stamp(records[i]).less(stamp(records[j])) })
}

// TraceSearch selects traces and how much of the diagnostics store is
// searched. A nil option is not given; an empty one may still be.
type TraceSearch struct {
	Source           *string
	Person           *string
	Command          *string
	Query            *string
	AttrKey          *string
	AttrValue        *string
	IncludeAssistant bool
	// PreferRunning lists live runs first.
	PreferRunning    bool
	IncludeSystem    bool
	SearchTranscript bool
	Limit            int
}

func nonEmpty(s *string) (string, bool) {
	if s == nil || *s == "" {
		return "", false
	}
	return *s, true
}

func values(records []map[string]any) []any {
	out := make([]any, len(records))
	for i, r := range records {
		out[i] = r
	}
	return out
}

// ActivityTargets is the local work declarations, which alone enrich the
// shared activity timeline.
func (d Diagnostics) ActivityTargets() []any {
	indexed, _ := d.indexed()
	targets := []any{}
	for _, r := range indexed {
		if eqStr(get(r, "type"), "target.recorded") {
			targets = append(targets, r)
		}
	}
	return targets
}

// TranscriptExists tells whether the trace has a transcript.
func (d Diagnostics) TranscriptExists(id string) bool {
	return d.area().IsFile(filepath.Join(d.sessions, safeID(id)+".jsonl"))
}

func (d Diagnostics) runStore() RunStore {
	return OpenRunStore(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(d.index)))))
}

func (d Diagnostics) completionSummaries() map[[2]string]string {
	summaries, err := d.runStore().SummariesBySubject()
	if err != nil {
		return map[[2]string]string{}
	}
	return summaries
}

func (d Diagnostics) indexed() ([]any, error) {
	records, err := d.readRecords(d.index)
	if err != nil {
		return nil, err
	}
	return values(records[max(0, len(records)-indexRetained):]), nil
}

// Traces is the execution summaries, from the index, never transcript I/O
// as searchable text.
func (d Diagnostics) Traces(source, person, query, attrKey, attrValue *string, limit int, trigger func(string) string) (any, error) {
	return d.SearchTraces(TraceSearch{Source: source, Person: person, Query: query, AttrKey: attrKey,
		AttrValue: attrValue, Limit: limit, IncludeAssistant: true, IncludeSystem: true}, trigger)
}

// SearchTraces is the summaries of the traces search selects, a chat
// trigger's title named by trigger from its provider: the screens' words.
func (d Diagnostics) SearchTraces(search TraceSearch, trigger func(string) string) (any, error) {
	groups := map[string][]any{}
	indexed, err := d.indexed()
	if err != nil {
		return nil, err
	}
	for _, record := range indexed {
		if id := str(record, "trace_id"); id != "" {
			groups[id] = append(groups[id], record)
		}
	}
	live := liveTraces(indexed)
	var completions map[[2]string]string
	summaries := []any{}
	for _, id := range sortedNames(groups) {
		records := groups[id]
		summary := summarize(id, records, trigger, func(attrs map[string]any, person string) string {
			if completions == nil {
				completions = d.completionSummaries()
			}
			return completedTitle(completions, attrs, person)
		})
		markInterrupted(summary, live)
		if s, ok := nonEmpty(search.Source); ok && str(summary, "source") != s {
			continue
		}
		if s, ok := nonEmpty(search.Person); ok && str(summary, "person_id") != s {
			continue
		}
		if search.Command != nil && str(summary, "command") != *search.Command {
			continue
		}
		key, hasKey := nonEmpty(search.AttrKey)
		value, hasValue := nonEmpty(search.AttrValue)
		if hasKey && hasValue {
			v, ok := lookup(summary["attributes"], key)
			if !ok || display(v) != value {
				continue
			}
		}
		if !search.IncludeAssistant {
			command := str(summary, "command")
			if strings.HasPrefix(command, "author:") || strings.HasPrefix(command, "troubleshoot:") {
				continue
			}
		}
		if !matchesQuery(summary, records, search.Query) {
			found := false
			if search.SearchTranscript {
				query := ""
				if search.Query != nil {
					query = strings.ToLower(*search.Query)
				}
				transcript, err := d.readRecords(filepath.Join(d.sessions, safeID(id)+".jsonl"))
				if err != nil {
					return nil, err
				}
				for _, record := range transcript {
					for _, key := range []string{"message", "type", "span"} {
						if s, ok := record[key].(string); ok && strings.Contains(strings.ToLower(s), query) {
							found = true
						}
					}
					for _, key := range []string{"payload", "attributes"} {
						v, ok := record[key]
						if empty, isObject := v.(map[string]any); !ok || v == nil || isObject && len(empty) == 0 {
							continue
						}
						if strings.Contains(strings.ToLower(compact(v)), query) {
							found = true
						}
					}
					if found {
						break
					}
				}
			}
			if !found {
				continue
			}
		}
		summaries = append(summaries, summary)
	}
	if search.IncludeSystem && search.Source == nil && search.Person == nil && search.Command == nil && search.AttrKey == nil {
		for _, s := range systemSummaries(indexed, false, trigger) {
			id := strings.TrimPrefix(str(s, "trace_id"), "system:")
			if !strings.HasPrefix(str(s, "trace_id"), "system:") {
				id = ""
			}
			var records []any
			for _, r := range indexed {
				kind := str(r, "type")
				if eqStr(get(r, "attributes", "system_session_id"), id) && (kind == "system.started" || kind == "system.finished") {
					records = append(records, r)
				}
			}
			if matchesQuery(s, records, search.Query) {
				summaries = append(summaries, s)
			}
		}
	}
	sort.SliceStable(summaries, func(i, j int) bool {
		a, b := summaries[i], summaries[j]
		ar := search.PreferRunning && eqStr(get(a, "status"), "running")
		br := search.PreferRunning && eqStr(get(b, "status"), "running")
		if ar != br {
			return ar
		}
		as := stamp(map[string]any{"timestamp": get(a, "started_at")})
		bs := stamp(map[string]any{"timestamp": get(b, "started_at")})
		return bs.less(as)
	})
	summaries = summaries[:min(len(summaries), search.Limit)]
	runs := d.runStore()
	for _, summary := range summaries {
		addRunner(runs, summary.(map[string]any))
	}
	return map[string]any{"traces": summaries}, nil
}

// LatestSystemRecords is the newest system session, which is stored on disk
// and can be read offline.
func (d Diagnostics) LatestSystemRecords(limit int) (any, error) {
	indexed, err := d.indexed()
	if err != nil {
		return nil, err
	}
	id, found := "", false
	for i := len(indexed) - 1; i >= 0 && !found; i-- {
		if str(indexed[i], "type") == "system.started" {
			id, found = asString(get(indexed[i], "attributes", "system_session_id"))
		}
	}
	if !found {
		return map[string]any{"trace_id": "", "records": []any{}}, nil
	}
	read, err := d.readRecords(filepath.Join(d.sessions, safeID(id)+".jsonl"))
	if err != nil {
		return nil, err
	}
	records := values(read)
	sortByStamp(records)
	shown := []any{}
	for _, r := range records[max(0, len(records)-limit):] {
		shown = append(shown, record(r))
	}
	return map[string]any{"trace_id": "system:" + id, "records": shown}, nil
}

// liveTraces is the traces with execution records since the newest system
// session started. A session starts only while no work runs, so an unfinished
// trace outside them lost its server.
func liveTraces(indexed []any) map[string]bool {
	live := map[string]bool{}
	for _, r := range indexed {
		kind := str(r, "type")
		if kind == "system.started" {
			clear(live)
		} else if strings.HasSuffix(kind, ".started") || strings.HasSuffix(kind, ".finished") {
			live[str(r, "trace_id")] = true
		}
	}
	return live
}

func markInterrupted(summary map[string]any, live map[string]bool) {
	if eqStr(summary["status"], "running") && !live[str(summary, "trace_id")] {
		summary["status"] = string(Interrupted)
	}
}

// TraceDetail is a trace's summary and records, a chat trigger's title
// named by trigger as in SearchTraces.
func (d Diagnostics) TraceDetail(id string, trigger func(string) string) (any, error) {
	path := filepath.Join(d.sessions, safeID(strings.TrimPrefix(id, "system:"))+".jsonl")
	var summary any
	indexed, err := d.indexed()
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(id, "system:") {
		for _, s := range systemSummaries(indexed, true, trigger) {
			if eqStr(s["trace_id"], id) {
				summary = s
				break
			}
		}
	} else {
		var own []any
		for _, r := range indexed {
			if str(r, "trace_id") == id {
				own = append(own, r)
			}
		}
		if len(own) > 0 {
			found := summarize(id, own, trigger, func(attrs map[string]any, person string) string {
				return completedTitle(d.completionSummaries(), attrs, person)
			})
			markInterrupted(found, liveTraces(indexed))
			summary = found
		}
	}
	if s, ok := summary.(map[string]any); ok {
		addRunner(d.runStore(), s)
	}
	read, err := d.readRecords(path)
	if err != nil {
		return nil, err
	}
	records := values(read)
	sortByStamp(records)
	records = collapse(records)
	workspace := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(d.index))))
	paths, err := children(d.area(), filepath.Join(workspace, ".guildbotics/state/documents/memory_events"))
	if err != nil {
		return nil, err
	}
	var audit []any
	for _, path := range paths {
		if !hasExtension(path, "jsonl") {
			continue
		}
		read, err := d.readRecords(path)
		if err != nil {
			return nil, err
		}
		for _, r := range read {
			if str(r, "trace_id") == id {
				audit = append(audit, r)
			}
		}
	}
	for i, j := 0, len(audit)-1; i < j; i, j = i+1, j-1 {
		audit[i], audit[j] = audit[j], audit[i]
	}
	sort.SliceStable(audit, func(i, j int) bool { return stamp(audit[j]).less(stamp(audit[i])) })
	records = append(records, audit[:min(len(audit), 1000)]...)
	sortByStamp(records)
	shown := make([]any, len(records))
	for i, r := range records {
		shown[i] = record(r)
	}
	return map[string]any{"trace_id": id, "summary": summary, "records": shown, "transcript_available": d.area().IsFile(path)}, nil
}

func addRunner(runs RunStore, summary map[string]any) {
	id := str(summary, "trace_id")
	if id == "" || strings.HasPrefix(id, "system:") {
		return
	}
	if run, err := runs.Read(id); err == nil && run != nil {
		if runner := run.runner(); runner != "" {
			summary["runner"] = runner
		}
	}
}

// display is a value as Python's str shows it.
func display(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case nil:
		return "None"
	}
	return compact(v)
}

func increment(result map[string]any, key string) {
	n, _ := asU64(result[key])
	result[key] = n + 1
}

func summarize(id string, records []any, trigger func(string) string, completion func(map[string]any, string) string) map[string]any {
	result := map[string]any{"trace_id": id, "source": "", "person_id": "", "command": "", "workflow": "", "title": "",
		"started_at": "", "updated_at": "", "status": "info", "event_count": uint64(0), "log_count": uint64(0),
		"error_count": uint64(0), "span_count": uint64(0), "attributes": map[string]any{}}
	if strings.HasPrefix(id, "system:") {
		result["source"] = "system"
		result["command"] = "Global / system"
	}
	var status TraceStatus
	spans := map[string]bool{}
	sorted := append([]any(nil), records...)
	sortByStamp(sorted)
	for _, r := range sorted {
		status.Add(r)
		if timestamp := str(r, "timestamp"); timestamp != "" {
			if eqStr(result["started_at"], "") {
				result["started_at"] = timestamp
			}
			result["updated_at"] = timestamp
		}
		for _, key := range []string{"source", "person_id", "command", "workflow"} {
			if v, ok := get(r, key).(string); ok && eqStr(result[key], "") {
				result[key] = v
			}
		}
		if span := str(r, "span_id"); span != "" {
			spans[span] = true
		}
		event := str(r, "type")
		failed := strings.HasSuffix(event, ".failed")
		switch str(r, "kind") {
		case "event":
			increment(result, "event_count")
			if failed {
				increment(result, "error_count")
			}
			if strings.HasSuffix(event, ".finished") || failed {
				for _, key := range []string{"event_count", "log_count", "error_count", "span_count"} {
					if v := get(r, "payload", key); isU64(v) {
						result[key] = clone(v)
					}
				}
			}
		case "log":
			increment(result, "log_count")
			if level := strings.ToUpper(str(r, "level")); level == "ERROR" || level == "CRITICAL" {
				increment(result, "error_count")
			}
		}
	}
	result["status"] = status.Resolve()
	spanCount, _ := asU64(result["span_count"])
	result["span_count"] = max(spanCount, uint64(len(spans)))
	attributes := FirstSeenAttributes(sorted)
	result["attributes"] = attributes
	result["title"] = ResolveTraceTitle(sorted, attributes, str(result, "command"), str(result, "workflow"), id,
		func() string { return completion(attributes, str(result, "person_id")) }, trigger)
	return result
}

func matchesQuery(summary map[string]any, records []any, query *string) bool {
	q, ok := nonEmpty(query)
	if !ok {
		return true
	}
	var searchable []string
	for _, key := range []string{"trace_id", "source", "person_id", "command", "workflow"} {
		searchable = append(searchable, str(summary, key))
	}
	searchable = append(searchable, compact(summary["attributes"]))
	for _, r := range records {
		switch str(r, "kind") {
		case "event":
			searchable = append(searchable, str(r, "type"))
		case "log":
			searchable = append(searchable, str(r, "message"))
		case "memory":
			searchable = append(searchable, str(r, "type")+" "+compact(get(r, "payload")))
		}
	}
	return strings.Contains(strings.ToLower(strings.Join(searchable, " ")), strings.ToLower(q))
}

func systemSummaries(indexed []any, includeLatest bool, trigger func(string) string) []map[string]any {
	groups := map[string][]any{}
	var order []string
	for _, r := range indexed {
		if kind := str(r, "type"); kind != "system.started" && kind != "system.finished" {
			continue
		}
		id := str(get(r, "attributes"), "system_session_id")
		if id == "" {
			continue
		}
		if _, ok := groups[id]; !ok {
			order = append(order, id)
		}
		groups[id] = append(groups[id], r)
	}
	latest := ""
	if len(order) > 0 {
		latest = order[len(order)-1]
	}
	var summaries []map[string]any
	for _, id := range sortedNames(groups) {
		records := groups[id]
		if id == latest && !includeLatest {
			continue
		}
		s := summarize("system:"+id, records, trigger, func(map[string]any, string) string { return "" })
		if id != latest && !anyFact(records, "type", "system.finished") {
			s["status"] = "interrupted"
		}
		summaries = append(summaries, s)
	}
	return summaries
}

func completedTitle(summaries map[[2]string]string, attrs map[string]any, person string) string {
	attr := func(key string) string { return asText(attrs[key]) }
	provider := strings.TrimSpace(attr("chat.provider"))
	subject := attr("target.url")
	if provider != "" {
		subject = provider + ":" + attr("chat.channel") + ":" + attr("chat.thread") + ":" + attr("event_id")
	}
	return summaries[[2]string{subject, person}]
}

// record is a record as the screens read it.
func record(raw any) map[string]any {
	result := map[string]any{}
	for _, key := range []string{"kind", "timestamp", "span", "source", "person_id", "command", "workflow", "type", "level", "message"} {
		result[key] = str(raw, key)
	}
	for _, key := range []string{"trace_id", "span_id", "parent_id", "call_id"} {
		result[key] = clone(get(raw, key))
	}
	for _, key := range []string{"attributes", "payload"} {
		if v := get(raw, key); isObject(v) {
			result[key] = clone(v)
		} else {
			result[key] = map[string]any{}
		}
	}
	return result
}
