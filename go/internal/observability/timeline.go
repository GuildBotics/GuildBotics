package observability

// Activity sessions are shared lifecycles, enriched by their fact records.

import (
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// LifecycleFromRun is the lifecycle of a task run.
func LifecycleFromRun(r RunRecord) map[string]any {
	summary := ""
	if r.Result != nil {
		summary = r.SafeSummary
	}
	ended := ""
	if r.FinishedAt != nil {
		ended = *r.FinishedAt
	}
	return map[string]any{"trace_id": r.RunID, "person_id": r.MemberID, "source": r.Source,
		"command": r.WorkKind, "status": string(r.Status), "started_at": r.StartedAt, "ended_at": ended,
		"attributes": strMapValue(r.Attributes), "summary": summary,
		"has_evidence": r.Result != nil || len(r.ProviderEvidence) > 0}
}

// LifecycleFromSession is the lifecycle of a conversation's shared record.
func LifecycleFromSession(r any) map[string]any {
	attributes, ok := lookup(r, "attributes")
	if !isObject(attributes) || !ok {
		attributes = map[string]any{}
	}
	lifecycle := map[string]any{"trace_id": str(r, "trace_id"), "person_id": str(r, "person_id"),
		"source": "interactive", "command": str(r, "command"), "status": str(r, "status"),
		"started_at": str(r, "started_at"), "ended_at": str(r, "last_seen_at"),
		"attributes": clone(attributes), "summary": "", "has_evidence": true}
	if targets := get(r, "targets"); isArray(targets) {
		lifecycle["targets"] = clone(targets)
	}
	return lifecycle
}

// first is the first nonempty string of values.
func first(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func timeOf(v any, key string) (time.Time, bool) {
	return ParseTimestamp(str(v, key))
}

func link(kind, label, url, timestamp string) map[string]any {
	return map[string]any{"kind": kind, "label": label, "url": url, "timestamp": timestamp}
}

// Dedupe keeps one link of each URL (or kind and label, without one),
// preferring a ticket, pull request or commit.
func Dedupe(links []any) []any {
	result := []any{}
	specific := func(v any) bool {
		switch str(v, "kind") {
		case "ticket", "pull_request", "commit":
			return true
		}
		return false
	}
	key := func(v any) string {
		if str(v, "url") == "" {
			return str(v, "kind") + ":label:" + str(v, "label")
		}
		return str(v, "url")
	}
	for _, item := range links {
		found := false
		for i, existing := range result {
			if key(existing) == key(item) {
				if !specific(existing) && specific(item) {
					result[i] = item
				}
				found = true
				break
			}
		}
		if !found {
			result = append(result, item)
		}
	}
	return result
}

func attributeLinks(a any, stamp string) []any {
	url, label := str(a, "target.url"), str(a, "target.label")
	if url == "" && label == "" {
		return nil
	}
	kind := "external"
	switch str(a, "target.kind") {
	case "ticket", "pull_request":
		kind = str(a, "target.kind")
	}
	if label == "" {
		label = url
	} else {
		label = TargetReferenceLabel(str(a, "target.kind"), label)
	}
	return []any{link(kind, label, url, stamp)}
}

// Links is the links of a fact record.
func Links(record any) []any {
	return LinksWith(record, nil)
}

// LinksWith includes an optional display link after the record's sources.
func LinksWith(record any, displayLink func(any) any) []any {
	a := get(record, "attributes")
	if IsReadOnlyAction(a) {
		return []any{}
	}
	p := get(record, "payload")
	stamp := str(record, "timestamp")
	result := attributeLinks(a, stamp)
	var sources []any
	all, _ := asArray(get(p, "source"))
	for _, source := range all {
		if isObject(source) {
			sources = append(sources, source)
		}
	}
	for _, source := range sources {
		if url := str(source, "url"); url != "" {
			title := ""
			if len(sources) == 1 {
				title = str(p, "title")
			}
			result = append(result, link("external", firstNonEmpty(title, url), url, stamp))
		}
	}
	if displayLink != nil {
		if display := displayLink(record); display != nil {
			result = append(result, display)
		}
	}
	commits, _ := asArray(get(p, "commits"))
	for _, c := range commits {
		if !isObject(c) {
			continue
		}
		url := first(get(c, "url"), get(c, "html_url"))
		sha := first(get(c, "id"), get(c, "sha"))
		if url == "" && sha == "" {
			continue
		}
		message := ""
		if all := lines(strings.TrimSpace(str(c, "message"))); len(all) > 0 {
			message = all[0]
		}
		label := url
		if message != "" {
			label = message
		} else if sha != "" {
			label = takeChars(sha, 7)
		}
		result = append(result, link("commit", label, url, stamp))
	}
	return Dedupe(result)
}

// Sentence is a localized sentence of a key and its parameters.
type Sentence func(key string, params [][2]string) string

// Sessions is the activity sessions of the agent members' lifecycles, with
// their facts.
func Sessions(members, lifecycles, records []any, detail func(string) bool, sentence Sentence, displayLink ...func(any) any) []any {
	var additional func(any) any
	if len(displayLink) != 0 {
		additional = displayLink[0]
	}
	records = append([]any(nil), records...)
	sortByTime(records, "timestamp")
	var agents []any
	for _, m := range members {
		if !eqStr(get(m, "person_type"), "human") {
			agents = append(agents, m)
		}
	}
	return sessionsOf(agents, lifecycles, records, detail, sentence, additional)
}

// sortByTime orders values by their key's time, those without one first.
func sortByTime(values []any, key string) {
	sort.SliceStable(values, func(i, j int) bool {
		a, aok := timeOf(values[i], key)
		b, bok := timeOf(values[j], key)
		if aok != bok {
			return !aok
		}
		return aok && a.Before(b)
	})
}

var attributionKeys = []string{"target.label", "target.url", "target.kind", "memory.doc_id", "memory.path",
	"memory.title", "memory.action"}

// sessionsOf: records are in timestamp order.
func sessionsOf(members, lifecycles, records []any, detail func(string) bool, sentence Sentence, displayLink func(any) any) []any {
	admitted := func(person string) bool {
		for _, m := range members {
			if str(m, "person_id") == person {
				return true
			}
		}
		return false
	}
	// Each lifecycle's facts, found once rather than by a scan per lifecycle.
	byTrace := map[string][]any{}
	for _, r := range records {
		if id, ok := get(r, "trace_id").(string); ok {
			byTrace[id] = append(byTrace[id], r)
		}
	}
	sessions := []any{}
	for _, lifecycle := range lifecycles {
		id := str(lifecycle, "trace_id")
		if id == "" || !admitted(str(lifecycle, "person_id")) || eqStr(get(lifecycle, "source"), "manual") {
			continue
		}
		start, ok := timeOf(lifecycle, "started_at")
		if !ok {
			continue
		}
		facts := byTrace[id]
		end, ok := timeOf(lifecycle, "ended_at")
		if !ok {
			end = start
			for _, r := range facts {
				if t, ok := timeOf(r, "timestamp"); ok && !t.Before(end) {
					end = t
				}
			}
		}
		described := append([]any{map[string]any{"attributes": get(lifecycle, "attributes")}}, facts...)
		attrs := FirstSeenAttributes(described)
		var worked []any
		for _, r := range described {
			if !IsReadOnlyAction(get(r, "attributes")) {
				worked = append(worked, r)
			}
		}
		sessionLinks := attributeLinks(FirstSeenAttributes(worked), "")
		for _, r := range worked {
			sessionLinks = append(sessionLinks, LinksWith(r, displayLink)...)
		}
		targets, _ := asArray(get(lifecycle, "targets"))
		for _, target := range targets {
			sessionLinks = append(sessionLinks, attributeLinks(target, "")...)
		}
		sessionLinks = Dedupe(sessionLinks)
		var status TraceStatus
		status.Observe(str(lifecycle, "status"))
		for _, r := range facts {
			status.Add(r)
		}
		interactive := eqStr(get(lifecycle, "source"), "interactive")
		resolved := status.Resolve()
		if !interactive && slices.Contains([]string{"success", "running", "info"}, resolved) &&
			!anyFact(facts, "type", "workflow.rate_limited") && !eqBool(get(lifecycle, "has_evidence"), true) &&
			len(sessionLinks) == 0 && !attributed(attrs) && !anyFact(facts, "kind", "memory") {
			continue
		}
		title := ResolveTraceTitle(facts, attrs, str(lifecycle, "command"), "", id,
			func() string { return str(lifecycle, "summary") },
			func(provider string) string {
				switch provider {
				case "slack":
					provider = "Slack"
				case "local":
					provider = "Local"
				case "branvil":
					provider = "GuildBotics"
				}
				return sentence("observability.trace_title.chat_trigger", [][2]string{{"provider", provider}})
			})
		segments := segmentsOf(facts, start, end, resolved)
		// Python's datetime year range fits in an int64 count of microseconds.
		duration := float64(end.UnixMicro()-start.UnixMicro()) / 1_000_000.0
		mode := "workflow"
		if interactive {
			mode = "interactive"
		}
		session := map[string]any{"trace_id": id, "person_id": clone(get(lifecycle, "person_id")),
			"source": clone(get(lifecycle, "source")), "command": clone(get(lifecycle, "command")),
			"workflow": "", "title": title, "mode": mode, "status": resolved,
			"started_at": IsoTimestamp(start), "ended_at": IsoTimestamp(end),
			"duration_seconds": math.Max(duration, 0), "links": sessionLinks, "detail_available": detail(id)}
		if runner, ok := attrs["runner"].(string); ok {
			session["runner"] = runner
		}
		// Only a resumed run has more than one stretch to tell apart.
		if len(segments) > 1 {
			session["segments"] = segments
		}
		if outcome, ok := lookup(lifecycle, "outcome"); ok {
			session["outcome"] = clone(outcome)
		}
		sessions = append(sessions, session)
	}
	sortByTime(sessions, "started_at")
	return sessions
}

func anyFact(facts []any, key, value string) bool {
	for _, r := range facts {
		if eqStr(get(r, key), value) {
			return true
		}
	}
	return false
}

func attributed(attrs map[string]any) bool {
	for _, k := range attributionKeys {
		// Only a string that is not blank names what it worked on.
		if s, ok := attrs[k].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// segmentsOf is the stretches a lifecycle actually ran: a run resumed under
// the same record stood still from each `stopped_at` until its resumption.
func segmentsOf(facts []any, start, end time.Time, status string) []any {
	var result []any
	from := start
	for _, fact := range facts {
		if !eqStr(get(fact, "type"), ResumedEvent) {
			continue
		}
		p := get(fact, "payload")
		stopped, ok := timeOf(p, "stopped_at")
		resumed, ok2 := timeOf(fact, "timestamp")
		if !ok || !ok2 || stopped.Before(from) || resumed.Before(stopped) || resumed.After(end) {
			continue
		}
		result = append(result, map[string]any{"started_at": IsoTimestamp(from), "ended_at": IsoTimestamp(stopped),
			"status": clone(get(p, "stopped_status"))})
		from = resumed
	}
	return append(result, map[string]any{"started_at": IsoTimestamp(from), "ended_at": IsoTimestamp(end), "status": status})
}
