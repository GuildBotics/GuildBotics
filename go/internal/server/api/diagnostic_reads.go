package api

import (
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"golang.org/x/text/cases"
	tag "golang.org/x/text/language"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

func diagnosticLimit(w http.ResponseWriter, r *http.Request) (url.Values, int, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	limit := 200
	if values, present := query["limit"]; err == nil && present {
		limit, err = strconv.Atoi(values[0])
	}
	if err != nil || len(query["limit"]) > 1 || limit < 1 || limit > 1000 {
		fail(w, r, 422, "validation_error", nil)
		return nil, 0, false
	}
	return query, limit, true
}

func queryText(q url.Values, key string) *string {
	if q.Has(key) {
		return new(q.Get(key))
	}
	return nil
}

func emptyTrace(id string) map[string]any {
	return map[string]any{"trace_id": id, "summary": nil, "records": []any{}, "transcript_available": false}
}

func (a *API) diagnosticResult(w http.ResponseWriter, r *http.Request, value any, err error) {
	if err != nil {
		a.log.Warn("cannot read diagnostic records", "error", err)
		fail(w, r, 500, "internal_error", nil)
		return
	}
	reply(w, 200, value)
}

func chatTraceTitle(r *http.Request) func(string) string {
	return func(provider string) string {
		if provider == "" {
			return base.T(language(r), "app_api.commands.sources.chat")
		}
		return base.T(language(r), "observability.trace_title.chat_trigger", "provider", cases.Title(tag.Und).String(provider))
	}
}

func (a *API) diagnosticTraces(w http.ResponseWriter, r *http.Request) {
	q, limit, ok := diagnosticLimit(w, r)
	if !ok {
		return
	}
	var preferRunning *string
	switch q.Get("prefer_running") {
	case "true":
		preferRunning = &a.instanceID
	case "false":
	case "":
		if !q.Has("prefer_running") {
			break
		}
		fallthrough
	default:
		fail(w, r, 422, "validation_error", nil)
		return
	}
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	if root == "" {
		reply(w, 200, map[string]any{"traces": []any{}})
		return
	}
	value, err := a.recorder.Diagnostics(root).SearchTraces(observability.TraceSearch{
		Source: queryText(q, "source"), Person: queryText(q, "person_id"), Command: queryText(q, "command"),
		Query: queryText(q, "q"), AttrKey: queryText(q, "attr_key"), AttrValue: queryText(q, "attr_value"),
		Limit: limit, IncludeAssistant: q.Get("include_assistant") != "false", SearchTranscript: q.Get("search_transcript") == "true", IncludeSystem: true, PreferRunningIn: preferRunning,
	}, chatTraceTitle(r))
	a.diagnosticResult(w, r, value, err)
}

func (a *API) diagnosticTrace(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if root == "" {
		reply(w, 200, emptyTrace(id))
		return
	}
	value, err := a.recorder.Diagnostics(root).TraceDetail(id, chatTraceTitle(r))
	a.diagnosticResult(w, r, a.presentTrace(value), err)
}

func (a *API) diagnosticGlobal(w http.ResponseWriter, r *http.Request) {
	_, limit, ok := diagnosticLimit(w, r)
	if !ok {
		return
	}
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	if root == "" {
		reply(w, 200, emptyTrace(""))
		return
	}
	store := a.recorder.Diagnostics(root)
	value, err := store.LatestSystemRecords(limit)
	if err != nil {
		a.diagnosticResult(w, r, nil, err)
		return
	}
	result := value.(map[string]any)
	detail, _ := store.TraceDetail(jsonTextField(result, "trace_id"), nil)
	result["summary"] = jsonObject(detail)["summary"]
	records, _ := result["records"].([]any)
	result["transcript_available"] = len(records) != 0
	reply(w, 200, a.presentTrace(result))
}

func (a *API) diagnosticDecisions(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	if root == "" {
		fail(w, r, 404, "config_not_found", nil)
		return
	}
	q := r.URL.Query()
	f := observability.DecisionFilter{Person: q.Get("person_id"), Route: q.Get("route"), Source: q.Get("source")}
	for key, target := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if q.Has(key) {
			t, err := time.Parse(time.RFC3339, q.Get(key))
			if err != nil {
				fail(w, r, 422, "validation_error", nil)
				return
			}
			*target = t
		}
	}
	value, err := a.recorder.Diagnostics(root).Decisions(f)
	a.diagnosticResult(w, r, value, err)
}

func (a *API) diagnosticCases(w http.ResponseWriter, r *http.Request) {
	root, ok := a.requestedWorkspace(w, r)
	if !ok {
		return
	}
	ids := r.URL.Query()["evaluation_id"]
	if root == "" || len(ids) == 0 {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	value, err := a.recorder.Diagnostics(root).DecisionCases(ids)
	if errors.Is(err, fs.ErrInvalid) || errors.Is(err, fs.ErrNotExist) {
		fail(w, r, 422, "validation_error", nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.diagnosticResult(w, r, value, err)
}
