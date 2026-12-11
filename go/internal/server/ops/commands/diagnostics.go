package commands

import (
	"context"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/wire"
)

// HasHostSecret checks configuration through the same lookup used by a turn.
func (r *Runner) HasHostSecret(setting Setting, name string) bool {
	value, found, err := r.hostSecret(setting, r.Keychain, name)
	return err == nil && found && value != ""
}

// Diagnostic runs a read-only probe in an isolated guest. The caller owns the
// diagnostic trace and the workspace admission for the whole scenario.
func (r *Runner) Diagnostic(ctx context.Context, s Setting, request protocol.RunRequest, language, cwd string, trace observability.Trace) (wire.CommandReplyJson, *Refusal) {
	started, refusal := r.StartWork(s, request, language, Work{Source: "diagnostics", Kind: "diagnostic", Cwd: cwd})
	if refusal != nil {
		return wire.CommandReplyJson{}, refusal
	}
	if started.preparation != nil {
		return wire.CommandReplyJson{}, started.preparation
	}
	started.trace = trace.Person(started.command.PersonID)
	started.command.TraceID = trace.ID()
	started.diagnostic = true
	started.mask, _ = started.recordingMasks(false)
	reply, err := started.run(observability.WithTrace(ctx, started.trace))
	if err != nil {
		return wire.CommandReplyJson{}, commandError(started.mask.Text(err.Error()), nil)
	}
	reply.TextOutput = started.mask.Text(reply.TextOutput)
	if reply.Failure != nil {
		reply.Failure.Message = started.mask.Text(reply.Failure.Message)
		if result := reply.Failure.CliAgentResult; result != nil {
			for _, key := range []string{"stdout", "stderr"} {
				var value string
				if base.DecodeJSON((*result)[key], &value) == nil {
					(*result)[key], _ = base.EncodeJSON(started.mask.Text(value))
				}
			}
		}
	}
	return reply, nil
}
