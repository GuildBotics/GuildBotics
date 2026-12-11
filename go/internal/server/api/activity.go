package api

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
)

type activityWindow struct{ start, end time.Time }

func (window activityWindow) contains(t time.Time) bool {
	return !t.IsZero() && !t.Before(window.start) && !t.After(window.end)
}

func (a *API) activityWindow(w http.ResponseWriter, r *http.Request) (activityWindow, string, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	var window activityWindow
	if err != nil || len(q["start"]) > 1 || len(q["end"]) > 1 {
		fail(w, r, 422, "validation_error", nil)
		return window, "", false
	}
	window.end = recordStamp(q.Get("end"))
	if window.end.IsZero() {
		window.end = a.now().UTC()
	}
	window.start = recordStamp(q.Get("start"))
	if window.start.IsZero() {
		window.start = window.end.Add(-7 * 24 * time.Hour)
	}
	if window.start.After(window.end) {
		fail(w, r, 400, "invalid_ticket_timeline_range", map[string]any{"start": q.Get("start"), "end": q.Get("end")})
		return window, "", false
	}
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return window, "", false
	}
	if root == "" {
		fail(w, r, 400, "config_not_found", nil)
		return window, "", false
	}
	project := filepath.Join(configDir(root), "team", "project.yml")
	if _, err := os.Stat(project); err != nil {
		fail(w, r, 400, "config_not_found", map[string]any{"path": project})
		return window, "", false
	}
	return window, root, true
}

type activity struct {
	members, sessions []any
	subjects          map[string]string
	running           map[string]bool
	targets           map[string][]any
}

func (a *API) workspaceActivity(root, lang string, window activityWindow, now time.Time) (activity, error) {
	team, err := config.LoadTeam(configDir(root), a.identityRoot)
	if err != nil {
		return activity{}, err
	}
	summary, err := team.ScreenSummary(configDir(root), a.identityRoot)
	if err != nil {
		return activity{}, err
	}
	runs, err := observability.OpenRunStore(root).RecordsBetween(window.start, window.end)
	if err != nil {
		return activity{}, err
	}
	conversations, err := observability.OpenInteractiveSessions(root).ListBetween(window.start, window.end)
	if err != nil {
		return activity{}, err
	}
	read := activity{members: []any{}, subjects: map[string]string{}, running: map[string]bool{}, targets: map[string][]any{}}
	for _, raw := range diagnosticArray(summary["members"]) {
		member := jsonObject(raw)
		read.members = append(read.members, map[string]any{"person_id": member["person_id"], "name": member["name"],
			"person_type": member["person_type"], "roles": member["roles"]})
	}
	lifecycles := make([]any, 0, len(runs)+len(conversations))
	for _, run := range runs {
		lifecycle := observability.LifecycleFromRun(run)
		if run.Result != nil {
			lifecycle["outcome"] = string(run.Result.Status)
		}
		lifecycles = append(lifecycles, lifecycle)
		if subject, ok := run.Attributes["target.url"]; ok {
			read.subjects[run.RunID] = subject
		}
		read.running[run.RunID] = run.FinishedAt == nil
	}
	for _, raw := range conversations {
		conv := jsonObject(raw)
		lifecycles = append(lifecycles, observability.LifecycleFromSession(conv))
		read.targets[jsonTextField(conv, "trace_id")] = diagnosticArray(conv["targets"])
	}
	start, end := window.start, window.end
	for _, raw := range lifecycles {
		lifecycle := jsonObject(raw)
		if at := recordStamp(jsonTextField(lifecycle, "started_at")); !at.IsZero() && at.Before(start) {
			start = at
		}
		at := recordStamp(jsonTextField(lifecycle, "ended_at"))
		if at.IsZero() {
			at = now
		}
		if at.After(end) {
			end = at
		}
	}
	events, err := observability.OpenActivityEvents(root).ListBetween(start, end)
	if err != nil {
		return activity{}, err
	}
	facts := make([]any, 0, len(events))
	for _, raw := range events {
		event := jsonObject(raw)
		if event["kind"] == observability.ResumedEvent || window.contains(recordStamp(jsonTextField(event, "occurred_at"))) {
			facts = append(facts, map[string]any{
				"kind": "event", "type": event["kind"], "timestamp": event["occurred_at"],
				"trace_id": event["local_trace_id"], "person_id": event["member_id"], "source": event["source"],
				"command": event["command"], "workflow": event["workflow"], "payload": event["payload"], "attributes": event["attributes"],
			})
		}
	}
	store := a.recorder.Diagnostics(root)
	for _, raw := range store.ActivityTargets() {
		at := recordStamp(jsonTextField(jsonObject(raw), "timestamp"))
		if window.contains(at) && at.Before(window.end) {
			facts = append(facts, raw)
		}
	}
	read.sessions = observability.Sessions(read.members, lifecycles, facts, store.TranscriptExists, func(key string, pairs [][2]string) string {
		params := make([]string, 0, 2*len(pairs))
		for _, pair := range pairs {
			params = append(params, pair[0], pair[1])
		}
		return base.T(lang, key, params...)
	}, memoryActivityLink)
	return read, nil
}

// memoryActivityLink points a recorded document action at the diagnostics screen.
func memoryActivityLink(raw any) any {
	record := jsonObject(raw)
	a, p := jsonObject(record["attributes"]), jsonObject(record["payload"])
	label := firstDiagnosticText(jsonTextField(p, "title"), jsonTextField(a, "memory.doc_id"), jsonTextField(a, "memory.path"))
	if label == "" {
		return nil
	}
	stamp := jsonTextField(record, "timestamp")
	address := strings.Builder{}
	address.WriteString("/diagnostics?tab=memory")
	for _, pair := range [][2]string{
		{"doc_id", jsonTextField(a, "memory.doc_id")}, {"memory_trace_id", jsonTextField(record, "trace_id")},
		{"timestamp", stamp}, {"action", jsonTextField(a, "memory.action")}, {"person_id", jsonTextField(record, "person_id")},
	} {
		if pair[1] != "" {
			address.WriteByte('&')
			address.WriteString(pair[0])
			address.WriteByte('=')
			address.WriteString(strings.NewReplacer("%2A", "*", "~", "%7E").Replace(url.QueryEscape(pair[1])))
		}
	}
	return map[string]any{"kind": "doc", "label": label, "url": address.String(), "timestamp": stamp}
}
