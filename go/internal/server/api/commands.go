package api

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"

	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/server/ops/scheduler"
)

// runCommand runs a command synchronously and answers its output once it
// ends (POST /commands/run).
func (a *API) runCommand(w http.ResponseWriter, r *http.Request) {
	var request protocol.RunRequest
	if !decode(w, r, &request, json.RejectUnknownMembers(true)) {
		return
	}
	// An app's run works in a copy of the client's own directory, which it
	// names, and never in a directory of this machine.
	if a.auth.Authenticate(r.Method, r.Header, false) != 0 &&
		(request.Cwd != nil || len(request.InputIDs) > 0 || request.ClientCwd == nil) {
		fail(w, r, http.StatusBadRequest, "command_client_cwd_refused", nil)
		return
	}
	release, ok := a.Admit()
	if !ok {
		fail(w, r, http.StatusConflict, "command_workspace_changing", nil)
		return
	}
	setting := a.commandSetting()
	var execute func(context.Context) (commands.Ran, *commands.Refusal)
	if request.Command == scheduler.TicketCommand && a.auth.Authenticate(r.Method, r.Header, false) == 0 {
		opts, lang := a.schedulerOptions(), language(r)
		execute = func(ctx context.Context) (commands.Ran, *commands.Refusal) {
			return scheduler.ManualTicket(ctx, opts, request, lang)
		}
	} else {
		started, refusal := a.commands.Start(setting, request, language(r))
		if refusal != nil {
			release()
			refuse(w, r, refusal)
			return
		}
		execute = started.Run
	}
	// A stop that does not wait for the work refuses work not started yet.
	select {
	case <-a.Work.Cancelled():
		release()
		fail(w, r, http.StatusServiceUnavailable, "command_cancelled", nil)
		return
	default:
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
			if p := recover(); p != nil {
				done <- ended{refusal: commands.Defect(a.log, panicked{p}, "RuntimeError")}
			}
		}()
		ran, refusal := execute(ctx)
		done <- ended{ran, refusal}
	})
	// A stop that closed the work meanwhile starts none.
	if !running {
		release()
		fail(w, r, http.StatusServiceUnavailable, "server_stopping", nil)
		return
	}
	result := <-done
	if result.refusal != nil {
		refuse(w, r, result.refusal)
		return
	}
	reply(w, http.StatusOK, map[string]any{"trace_id": result.ran.TraceID, "output": result.ran.Output, "worktree_changes": nil})
}

// panicked is a run that panicked, as an error.
type panicked struct{ value any }

func (p panicked) Error() string { return fmt.Sprintf("the run panicked: %v", p.value) }
