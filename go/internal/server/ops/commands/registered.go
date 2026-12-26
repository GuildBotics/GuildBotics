package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/wire"
)

// registeredRun is the run as the owner may have registered it, nil when
// this version of the command is not registered. Such a run gets the
// registered operations and nothing that another command, an AI or a
// repository's code could act through: no AI, no other command, and no
// machine but the Hub's.
func (s *Started) registeredRun(c environment.Command, roots config.CommandRoots, resolved *wire.ResolvedGuestJson) (*branvil.RegisteredRun, error) {
	app := s.runner.codeHost()
	if app == nil {
		return nil, nil
	}
	file, err := roots.Read(c.Path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(file)
	run := branvil.RegisteredRun{Root: c.Workspace, Person: c.PersonID, Command: c.Name, SHA256: hex.EncodeToString(sum[:])}
	registered, err := app.IsRegistered(run)
	if err != nil {
		// A mistake in the code host's configuration stops only what needs it.
		s.setting.Log.Warn("cannot read the registered commands", "error", err)
		return nil, nil
	}
	if !registered {
		return nil, nil
	}
	clear(resolved.Brains)
	for name := range resolved.Commands {
		if name != c.Name {
			delete(resolved.Commands, name)
		}
	}
	return &run, nil
}

func (r *Runner) codeHost() *branvil.App {
	if r.CodeHost == nil {
		return nil
	}
	return r.CodeHost()
}

// registeredCall answers a registered run's operation. What it changes
// upstream is on the run's record, whether or not it succeeds.
func (t *turns) registeredCall(ctx context.Context, args jsontext.Value) (any, *host.CallError) {
	var req struct {
		Operation string         `json:"operation"`
		Arguments jsontext.Value `json:"arguments"`
	}
	app := t.started.runner.codeHost()
	if t.registered == nil || app == nil {
		return nil, host.Refused(base.T(t.lang, "app_api.errors.host_call_unsupported"))
	}
	if wire.Read(args, &req) != nil {
		return nil, t.fail("turn_invalid")
	}
	out, err := app.Registered(ctx, *t.registered, req.Operation, req.Arguments)
	outcome := "done"
	var refused *host.CallError
	if err != nil {
		refused = &host.CallError{Category: "failed", Message: err.Error()}
		if e, ok := errors.AsType[*branvil.RegisteredError](err); ok {
			refused.Category = e.Kind
		}
		outcome = refused.Category
	}
	if slices.Contains(branvil.RegisteredWrites, req.Operation) {
		var target struct {
			Repository string `json:"repository"`
			Number     uint64 `json:"number"`
			State      string `json:"state"`
		}
		_ = json.Unmarshal(req.Arguments, &target)
		t.started.trace.Person(t.command.PersonID).Command(t.started.label).Event("registered.operation", map[string]any{"operation": req.Operation, "outcome": outcome,
			"repository": t.started.mask.Local(target.Repository), "number": target.Number, "state": t.started.mask.Local(target.State)})
	}
	return out, refused
}
