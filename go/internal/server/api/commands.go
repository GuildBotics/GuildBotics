package api

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/scheduler"
)

// asked carries the request, CLI consent (empty for the owner) and language.
type asked struct {
	request   protocol.RunRequest
	workspace *string
	consent   string
	language  string
}

// runCommand runs a command and answers its output once it ends, or, asked
// under an ID of the client's own, answers the run's state as the client
// reads it by that ID (POST /commands/run).
func (a *API) runCommand(w http.ResponseWriter, r *http.Request) {
	var request protocol.RunRequest
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	run := asked{request: request, language: language(r)}
	if len(r.Header.Values(workspaceHeader)) != 0 {
		root, ok := a.requestedWorkspace(w, r)
		if !ok {
			return
		}
		// Reject before reading or reserving a receipt. The worker checks
		// again under Admit in case selection changed while it was queued.
		if root != a.Selected().Workspace {
			fail(w, r, http.StatusConflict, "command_workspace_changing", nil)
			return
		}
		run.workspace = &root
	}
	if a.auth.Authenticate(r.Method, r.Header, false) != 0 {
		run.consent = a.auth.ConsentID(r.Header)
	}
	if run.consent != "" && len(request.InputIDs) > 0 {
		fail(w, r, http.StatusBadRequest, "command_input_file_invalid", nil)
		return
	}
	if request.RequestID != nil {
		a.submit(w, r, run)
		return
	}
	answer(w, a.runOnce(run))
}

// answer writes what a run answered.
func answer(w http.ResponseWriter, answer commands.Answer) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.Status)
	_, _ = w.Write(answer.Body)
}

// answerOf is status and value as a run's answer.
func answerOf(status int, value any) commands.Answer {
	body, err := base.EncodeJSON(value, json.Deterministic(true))
	if err != nil {
		return commands.Answer{Status: http.StatusInternalServerError, Body: jsontext.Value(`{}`)}
	}
	return commands.Answer{Status: status, Body: body}
}

func refusalAnswer(language string, f *commands.Refusal) commands.Answer {
	return answerOf(f.Status, refusalBody(language, f))
}

// runOnce runs what was asked as the server's work for the selected
// workspace: the caller going away does not stop it.
func (a *API) runOnce(run asked) commands.Answer {
	request, lang := run.request, run.language
	release, ok := a.Admit()
	if !ok {
		return refusalAnswer(lang, &commands.Refusal{Status: http.StatusConflict, Code: "command_workspace_changing"})
	}
	if run.workspace != nil && *run.workspace != a.Selected().Workspace {
		release()
		return refusalAnswer(lang, &commands.Refusal{Status: http.StatusConflict, Code: "command_workspace_changing"})
	}
	var place *commands.Place
	var execute func(context.Context) (commands.Ran, *commands.Refusal)
	cancelled := func() bool {
		select {
		case <-a.Work.Cancelled():
			return true
		default:
			return false
		}
	}
	if app := a.memberApp(); app != nil && (request.RequestID == nil || request.Preflight) && !app.MemberRunsEnabled() {
		release()
		return refusalAnswer(lang, &commands.Refusal{Status: http.StatusServiceUnavailable, Code: "command_error",
			Reason: base.T(lang, "cli.server.member_runners_disabled")})
	}
	stopping := &commands.Refusal{Status: http.StatusServiceUnavailable, Code: "command_cancelled"}
	// The ticket workflow asked for by name alone runs the next ticket the
	// member's patrol would pick; asked with arguments, or as a preflight,
	// it is a command as any other.
	if request.Command == scheduler.TicketCommand && len(request.Args) == 0 && !request.Preflight {
		// What the request itself gets wrong is refused before the run takes
		// the manual slot, and so is work a stop that does not wait refuses.
		if refusal := commands.ValidateRequest(a.commandSetting(), request); refusal != nil {
			release()
			return refusalAnswer(lang, refusal)
		}
		if cancelled() {
			release()
			return refusalAnswer(lang, stopping)
		}
		var refusal *commands.Refusal
		if place, refusal = a.manual.Take(request.RequestID, run.consent); refusal != nil {
			release()
			return refusalAnswer(lang, refusal)
		}
		opts := a.schedulerOptions()
		execute = func(ctx context.Context) (commands.Ran, *commands.Refusal) {
			return scheduler.ManualTicket(ctx, opts, request, lang, place)
		}
	} else {
		started, refusal := a.commands.Start(a.commandSetting(), request, lang)
		if refusal != nil {
			release()
			return refusalAnswer(lang, refusal)
		}
		if declaration, ok := started.Preflight(); ok {
			release()
			return a.preflight(declaration)
		}
		if cancelled() {
			release()
			return refusalAnswer(lang, stopping)
		}
		// Register cancellation for the writing run until it has settled.
		if refusal := started.Claim(&a.manual, request.RequestID, run.consent); refusal != nil {
			release()
			return refusalAnswer(lang, refusal)
		}
		place = started.Place()
		execute = started.Run
	}
	type ended struct {
		ran     commands.Ran
		refusal *commands.Refusal
	}
	done := make(chan ended, 1)
	// The run is the server's work before the selection is let go, so a
	// switch of the workspace waits for it.
	running := a.Work.Go(func(ctx context.Context) {
		defer release()
		defer func() {
			if place != nil {
				place.Release()
			}
			if p := recover(); p != nil {
				done <- ended{refusal: commands.Defect(a.log, panicked{p}, "RuntimeError")}
			}
		}()
		if request.RequestID != nil {
			ctx = a.receipts.WithReceipt(ctx, *request.RequestID)
		}
		ran, refusal := execute(ctx)
		done <- ended{ran, refusal}
	})
	// A stop that closed the work meanwhile starts none.
	if !running {
		release()
		if place != nil {
			place.Release()
		}
		return refusalAnswer(lang, &commands.Refusal{Status: http.StatusServiceUnavailable, Code: "server_stopping"})
	}
	result := <-done
	if result.refusal != nil {
		return refusalAnswer(lang, result.refusal)
	}
	return answerOf(http.StatusOK, map[string]any{"trace_id": result.ran.TraceID, "output": result.ran.Output})
}

func (a *API) preflight(declaration *commands.Declaration) commands.Answer {
	output, err := base.EncodeJSON(map[string]any{"read_only": declaration.ReadOnly, "person": declaration.Person}, json.Deterministic(true))
	if err != nil {
		return refusalAnswer("en", commands.Defect(a.log, err, "RuntimeError"))
	}
	return answerOf(http.StatusOK, map[string]any{"trace_id": "", "output": string(output)})
}

// submit runs what was asked under the client's ID, as the server's work
// that outlives the request: an ID kept answers its run's state and never
// starts work again.
func (a *API) submit(w http.ResponseWriter, r *http.Request, run asked) {
	id := *run.request.RequestID
	if state, ok := a.receipts.Read(id); ok {
		reply(w, http.StatusOK, state)
		return
	}
	admitted, refusal := a.receipts.Admit(id, a.instanceID)
	if refusal != nil {
		refuse(w, r, refusal)
		return
	}
	if admitted {
		// The ID is kept with its worker started at once: a request that
		// goes away leaves no kept ID without one.
		started := a.Work.Go(func(context.Context) {
			var answer *commands.Answer
			defer func() {
				if p := recover(); p != nil {
					a.log.Error("the run's worker panicked", "error", fmt.Sprint(p))
				}
				if answer == nil {
					stopped := refusalAnswer(run.language, commands.Defect(a.log, errors.New("command worker stopped"), "RuntimeError"))
					answer = &stopped
				}
				a.receipts.Finish(id, retained(*answer, run.language))
			}()
			ran := a.runOnce(run)
			answer = &ran
		})
		if !started {
			a.receipts.Finish(id, refusalAnswer(run.language, &commands.Refusal{Status: http.StatusServiceUnavailable, Code: "server_stopping"}))
		}
	}
	state, _ := a.receipts.Read(id)
	reply(w, http.StatusOK, state)
}

// retained is answer as a receipt keeps it: one too large to keep is
// answered as such, in language.
func retained(answer commands.Answer, language string) commands.Answer {
	if len(answer.Body) > commands.MaxResult {
		return refusalAnswer(language, &commands.Refusal{Status: http.StatusInternalServerError, Code: "command_result_too_large"})
	}
	return answer
}

// runResult answers the state of the run asked under the client's ID
// (GET /commands/runs/{id}).
func (a *API) runResult(w http.ResponseWriter, r *http.Request) {
	state, ok := a.receipts.Read(r.PathValue("id"))
	if !ok {
		fail(w, r, http.StatusNotFound, "command_result_missing", nil)
		return
	}
	reply(w, http.StatusOK, state)
}

// cancelRun cancels the manual run that writes, by its ID or the client's,
// and answers once it let its place go (POST /commands/runs/{id}/cancel).
func (a *API) cancelRun(w http.ResponseWriter, r *http.Request) {
	consent := ""
	if a.auth.Authenticate(r.Method, r.Header, false) != 0 {
		consent = a.auth.ConsentID(r.Header)
	}
	receipt, refusal := a.manual.Cancel(r.Context(), r.PathValue("id"), consent)
	if refusal != nil {
		refuse(w, r, refusal)
		return
	}
	reply(w, http.StatusOK, map[string]any{"request_id": receipt})
}

// panicked is a run that panicked, as an error.
type panicked struct{ value any }

func (p panicked) Error() string { return fmt.Sprintf("the run panicked: %v", p.value) }
