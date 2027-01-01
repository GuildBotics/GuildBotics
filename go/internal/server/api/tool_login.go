package api

import (
	"context"
	"crypto/subtle"
	"encoding/json/v2"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
)

// browserLogin begins a private login only after the browser proves it has
// the session CSRF token in its first message.
func (a *API) browserLogin(w http.ResponseWriter, r *http.Request) {
	tool, supported := toollogin.Find(r.PathValue("agent"))
	csrf, session := a.auth.SessionCSRF(r.Header)
	if !supported || !tool.Kept() || a.toolLogin == nil || !session || r.Header.Get("Origin") == "" {
		fail(w, r, http.StatusForbidden, "forbidden", nil)
		return
	}
	// The API dispatcher already checks that Origin equals its loopback
	// origin, including port. The WebSocket library accepts that decision.
	socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer socket.CloseNow()
	socket.SetReadLimit(8192)
	first, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	kind, data, err := socket.Read(first)
	cancel()
	var start struct {
		CSRF      string `json:"csrf"`
		Workspace string `json:"workspace,omitzero"`
		Language  string `json:"language,omitzero"`
	}
	if err != nil || kind != websocket.MessageText || json.Unmarshal(data, &start) != nil ||
		subtle.ConstantTimeCompare([]byte(start.CSRF), []byte(csrf)) != 1 || a.Shutdown.Stopping() {
		return
	}
	if current, ok := a.auth.SessionCSRF(r.Header); !ok || current != csrf {
		return
	}
	release, ok := a.Admit()
	if !ok {
		return
	}
	defer release()
	// A browser sets no headers on a WebSocket.
	r.Header.Set(languageHeader, start.Language)
	if start.Workspace != "" {
		r.Header.Set(workspaceHeader, start.Workspace)
	}
	workspace, valid := a.requestedWorkspace(w, r)
	if !valid || workspace == "" {
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	input := make(chan []byte, 8)
	done := make(chan struct{})
	service := a.toolLogin
	lang := language(r)
	if !a.Work.Go(func(work context.Context) {
		defer close(done)
		stop := context.AfterFunc(work, cancel)
		defer stop()
		err := service.Login(ctx, workspace, tool, lang, vm.Dialogue{Input: input, Output: func(chunk []byte) {
			if writeLoginFrame(ctx, socket, websocket.MessageBinary, chunk) != nil {
				cancel()
			}
		}})
		if err == nil {
			a.probe(tool.Name).forget()
		}
		if ctx.Err() != nil {
			return
		}
		var problem *string
		if err != nil {
			message := environment.Spoken(err, lang)
			problem = &message
		}
		reply, err := json.Marshal(map[string]any{"saved": problem == nil, "error": problem})
		if err == nil {
			_ = writeLoginFrame(ctx, socket, websocket.MessageText, reply)
		}
	}) {
		return
	}
	reading := make(chan struct{})
	go func() {
		defer close(reading)
		for {
			kind, data, err := socket.Read(ctx)
			if _, valid := a.auth.SessionCSRF(r.Header); err != nil || kind != websocket.MessageText || !valid {
				cancel()
				return
			}
			select {
			case input <- data:
			default:
				cancel()
				return
			}
		}
	}()
	select {
	case <-done:
	case <-a.Shutdown.Stopped():
		cancel()
		<-done
	case <-ctx.Done():
		<-done
	}
	cancel()
	<-reading
}

func writeLoginFrame(ctx context.Context, c *websocket.Conn, kind websocket.MessageType, data []byte) error {
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Write(deadline, kind, data)
}

// deleteLogin removes the login the Hub keeps of a tool, and nothing else
// (DELETE /intelligences/cli-agents/{agent}/login).
func (a *API) deleteLogin(w http.ResponseWriter, r *http.Request) {
	tool, found := toollogin.Find(r.PathValue("agent"))
	if !found || !tool.Kept() || a.toolLogin == nil {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	switch err := a.toolLogin.Delete(tool); {
	case errors.Is(err, toollogin.ErrBusy):
		refuse(w, r, &commands.Refusal{Status: http.StatusConflict, Code: "cli_tool_login_busy", Params: []string{"label", tool.Label}})
	case err != nil:
		refuse(w, r, commands.Defect(a.log, err, "OSError"))
	default:
		a.probe(tool.Name).forget()
		reply(w, http.StatusOK, struct{}{})
	}
}

type usageProbe struct {
	mu         sync.Mutex
	generation uint64
	active     chan struct{}
	usage      map[string]any
	check      map[string]any
	checked    time.Time
}

func (a *API) probe(tool string) *usageProbe {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	if a.usage[tool] == nil {
		a.usage[tool] = &usageProbe{}
	}
	return a.usage[tool]
}

func (p *usageProbe) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.generation++
	p.usage, p.check = nil, nil
	p.checked = time.Time{}
}

func (p *usageProbe) snapshot(tool string, refreshing bool) map[string]any {
	result := map[string]any{"agent": tool, "usage": nil, "check": nil, "refreshing": refreshing}
	if p.usage != nil {
		result["usage"] = p.usage
	}
	if p.check != nil {
		result["check"] = p.check
	}
	return result
}

func (a *API) toolUsage(w http.ResponseWriter, r *http.Request) {
	workspace, valid := a.requestedWorkspace(w, r)
	if !valid {
		return
	}
	if workspace == "" {
		fail(w, r, http.StatusBadRequest, "config_not_found", nil)
		return
	}
	tool, ok := toollogin.Find(r.PathValue("agent"))
	if !ok {
		fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
		return
	}
	refresh := false
	if r.URL.Query().Has("refresh") {
		switch r.URL.Query().Get("refresh") {
		case "true":
			refresh = true
		case "false":
		default:
			fail(w, r, http.StatusUnprocessableEntity, "validation_error", nil)
			return
		}
	}
	if tool.Name == environment.ClaudeTool {
		machines := []map[string]any{}
		refreshing := false
		var readers []environment.ClaudeMachine
		var err error
		if a.toolLogin.ClaudeMachines != nil {
			readers, err = a.toolLogin.ClaudeMachines(true)
		}
		if err != nil {
			fail(w, r, http.StatusServiceUnavailable, "config_not_found", nil)
			return
		}
		var available time.Time
		for _, m := range readers {
			row := map[string]any{"machine": m.Machine, "usage": nil, "state": m.State}
			app := a.memberApp()
			switch {
			case m.Outdated:
				row["reason"] = "outdated"
			case m.State != environment.ClaudeReady:
			case app == nil || !app.CISettings().MemberRunsEnabled(m.Machine):
				row["reason"] = "environmentOff"
			default:
				if a.memberRuns != nil && environment.ClaudeUsageDue(a.now(), m.Usage, m.FailedAt) {
					if m.Machine != environment.HubMachine {
						a.memberRuns.RequestClaudeUsage(m.Machine)
						row["reason"] = "checking"
					} else if a.commands != nil && a.Work.Go(a.commands.ReadClaudeUsage) {
						row["reason"] = "checking"
					}
					refreshing = refreshing || row["reason"] == "checking"
				}
				if !m.FailedAt.IsZero() && (!m.Usage.Valid() || m.FailedAt.After(m.Usage.CheckedAt)) {
					row["reason"] = "readFailed"
				}
			}
			if u := m.Usage; u.Valid() {
				reached := false
				windows := []map[string]any{}
				for _, v := range u.Windows {
					reached = reached || v.UsedPercent >= 100
					minutes, label := 10080, v.Window
					if v.Window == "session" {
						minutes = 300
					}
					if v.Window == "session" || v.Window == "week" {
						label = ""
					}
					reset := ""
					if !v.ResetsAt.IsZero() {
						reset = v.ResetsAt.Format(time.RFC3339Nano)
					}
					windows = append(windows, map[string]any{"window": v.Window, "label": label, "window_minutes": minutes, "used_percent": v.UsedPercent, "resets_at": reset})
				}
				if !reached && u.CheckedAt.After(available) {
					available = u.CheckedAt
				}
				row["usage"] = map[string]any{"agent": tool.Name, "checked_at": u.CheckedAt, "windows": windows, "limit_reached": reached}
			}
			machines = append(machines, row)
		}
		if !available.IsZero() {
			a.usageAvailable(workspace, tool.Name, available)
		}
		reply(w, http.StatusOK, map[string]any{"agent": tool.Name, "usage": nil, "check": nil, "refreshing": refreshing, "machines": machines})
		return
	}
	probe := a.probe(tool.Name)
	lang := language(r)
	if !a.toolLogin.Status(tool).Saved || a.toolLogin.Allowed("", tool) != nil {
		probe.forget()
		probe.mu.Lock()
		value := probe.snapshot(tool.Name, false)
		probe.mu.Unlock()
		reply(w, http.StatusOK, value)
		return
	}
	probe.mu.Lock()
	active := probe.active
	joined := active != nil
	ttl := 30 * time.Second
	if probe.check["status"] == "succeeded" {
		ttl = 5 * time.Minute
	}
	if active == nil && (refresh || a.now().Sub(probe.checked) >= ttl) {
		active = make(chan struct{})
		probe.active = active
		generation := probe.generation
		if !a.Work.Go(func(ctx context.Context) { a.runUsage(ctx, probe, active, generation, workspace, tool, lang) }) {
			probe.active = nil
			probe.mu.Unlock()
			fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
			return
		}
	}
	// A plain read answers at once with a reading; one that joins a probe
	// running since a lost login does too, as that probe's result is
	// discarded.
	answerNow := probe.usage != nil || joined && probe.generation > 0
	cached := probe.snapshot(tool.Name, active != nil)
	probe.mu.Unlock()
	if active == nil || !refresh && answerNow {
		reply(w, http.StatusOK, cached)
		return
	}
	select {
	case <-r.Context().Done():
	case <-active:
		probe.mu.Lock()
		result := probe.snapshot(tool.Name, false)
		probe.mu.Unlock()
		reply(w, http.StatusOK, result)
	}
}

func (a *API) runUsage(ctx context.Context, probe *usageProbe, active chan struct{}, generation uint64, workspace string, tool toollogin.Tool, lang string) {
	traceID, present := a.recorder.Diagnostics(workspace).SystemTraceID()
	if !present {
		traceID = ""
	}
	value, err := a.toolLogin.Usage(ctx, workspace, tool, lang)
	probe.mu.Lock()
	defer probe.mu.Unlock()
	defer close(active)
	probe.active = nil
	if generation != probe.generation {
		return
	}
	probe.checked = a.now()
	status := "succeeded"
	var message *string
	if err != nil {
		status = "failed"
		text := environment.Spoken(err, lang)
		message = &text
	} else {
		probe.usage = value
		if at, ok := base.ParseTimestamp(jsonTextField(value, "checked_at")); ok && usageAvailable(value) {
			a.usageAvailable(workspace, tool.Name, at)
		}
	}
	probe.check = map[string]any{
		"status": status, "message": message, "checked_at": probe.checked.UTC().Format(time.RFC3339), "trace_id": traceID,
	}
}

// A credit balance alone does not say how much of the windows was used.
func usageAvailable(value map[string]any) bool {
	windows, _ := value["windows"].([]any)
	for _, raw := range windows {
		if used, ok := jsonObject(raw)["used_percent"].(float64); !ok || used >= 100 {
			return false
		}
	}
	return len(windows) > 0
}

func (a *API) usageAvailable(root, tool string, at time.Time) {
	if err := execution.UsageAvailable(a.identityRoot, root, tool, at); err != nil {
		a.log.Warn("cannot clear AI CLI limit", "tool", tool, "error", err)
	}
}
