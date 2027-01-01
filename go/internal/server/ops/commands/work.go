package commands

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/wire"
)

// Work describes an autonomous run at the same boundary as a manual command.
type Work struct {
	AdditionalKeys []execution.WorkKey
	// InputAccepted is called once the guest can accept further instructions.
	InputAccepted                func()
	Source, Kind, Subject, RunID string
	Interrupted                  <-chan struct{}
	Identity                     observability.WorkIdentity
	Attributes                   map[string]string
	Invocation                   *wire.CommandRequestJsonInvocation
	Repair                       bool
	InvalidLine                  bool
	After                        func(context.Context, *Started, *Refusal) *Refusal
	Before                       func(context.Context) error
	// Label is what the trace and events call a run a screen starts for
	// itself, such as the command editor's assistant: its trace carries
	// only the attributes given. "" names the run by its command.
	Label string
	// PartOf is the work the run is part of, as its guest is told: its kind
	// and identity; zero for the run's own.
	PartOf [2]string
	// Cwd is where the run works, made when missing; "" for the default.
	Cwd string
	// FailedStatus and FailedCode answer a failed command; zero for 400
	// command_error.
	FailedStatus int
	FailedCode   string
	// Result is the result the command must return; nil when none is read.
	Result *ResultType
	// Place is the manual slot the run holds, if any.
	Place *Place
	// ParticipantLabels name a chat run's people by their accounts, for the
	// member commands it asks the host for; the guest is not given them.
	ParticipantLabels map[string]string
}

// ResultType is a result a command returns: its type's name, and whether a
// value is one.
type ResultType struct {
	Name  string
	Valid func(jsontext.Value) bool
}

// failed is a run that failed as a command, said in reason, as w answers
// one.
func (w Work) failed(reason string, context map[string]any) *Refusal {
	refusal := commandError(reason, context)
	if w.FailedCode != "" {
		refusal.Status, refusal.Code = w.FailedStatus, w.FailedCode
	}
	return refusal
}

func (r *Runner) StartWork(s Setting, request protocol.RunRequest, language string, work Work) (*Started, *Refusal) {
	return r.start(s, request, language, work)
}

func (s Setting) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Started) recordingMasks(required bool) (observability.Redactor, error) {
	return s.runner.recordingMask(s.setting, required)
}

// NotificationMask covers values rotated while the command was running.
// Review limits can stop work before a command starts.
func (r *Runner) NotificationMask(setting Setting, run *Started) (observability.Redactor, bool) {
	mask, err := r.recordingMask(setting, false)
	if run == nil {
		return mask, err == nil
	}
	return mask.Union(run.mask), err == nil && run.maskComplete
}

func (r *Runner) recordingMask(setting Setting, required bool) (observability.Redactor, error) {
	device := config.DeviceKey{MachineRoot: filepath.Dir(setting.Data), Keychain: r.Keychain}
	writes := base.NewSharedWrites(setting.IdentityRoot, setting.Workspace)
	names := []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "GEMINI_API_KEY", "JEV_API_KEY", "TYPESAFE_API_KEY"}
	var values []string
	var failure error
	for _, scope := range []config.Scope{config.IdentityScope, config.WorkspaceScope} {
		root := setting.Workspace
		if scope == config.IdentityScope {
			root = setting.IdentityRoot
		}
		indexed, err := config.ReadSecretIndex(filepath.Join(root, ".guildbotics", "config"))
		if err != nil {
			failure = err
		}
		names = append(names, indexed...)
		store, err := config.NewSecretStore(writes, scope, device)
		if err != nil {
			failure = err
			continue
		}
		if device.Keychain == nil && len(indexed) > 0 {
			failure = errors.New("redaction keychain unavailable")
			continue
		}
		stored, err := store.Values()
		if err != nil {
			failure = err
		}
		for name, value := range stored {
			names = append(names, name)
			values = append(values, value)
		}
	}
	if r.Inherited != nil {
		for _, name := range names {
			if value, ok := r.Inherited(name); ok {
				values = append(values, value)
			}
		}
	}
	minimum := 8
	if required {
		minimum = 4
	}
	return observability.RedactorWithMinLength(values, minimum), failure
}

// Available is this Hub as the selected workspace's commands run on it, or
// why none can: whether one can depends on the AI CLI tools it needs too.
func (r *Runner) Available(ctx context.Context, s Setting) (*environment.Device, error) {
	if r == nil || r.Guest == nil {
		return nil, errors.New("command runtime unavailable")
	}
	guest, err := r.Guest(ctx)
	if err != nil {
		return nil, err
	}
	host := environment.Host{Data: s.Data, Home: r.Home, Package: r.Package, IdentityRoot: s.IdentityRoot,
		Inherited: r.Inherited, Resolvers: r.Resolvers, LocalAppData: r.LocalAppData}
	device := environment.ReadDevice(ctx, host, s.Workspace, guest.Machine())
	_, err = device.Boot(nil)
	return device, err
}

func originalConfigError(copied *environment.Configuration, err error) error {
	if file, ok := errors.AsType[*config.FileError](err); ok {
		if path, ok := copied.Original(file.Path); ok {
			return config.WrapFile(path, file.Err)
		}
	}
	return err
}

func (r *Runner) KeepAwake() func() {
	if r != nil && r.HoldAwake != nil {
		return r.HoldAwake()
	}
	return func() {}
}

// ID returns the run admitted for this command.
func (s *Started) ID() string { return s.record.RunID }

// Speak runs the read-only failure message helper in the admitted run.
// It has no workflow invocation and cannot finish the parent run.
func (s *Started) Speak(ctx context.Context, message string) string {
	name := "functions/talk_as"
	person := s.record.MemberID
	helper, refusal := s.runner.StartWork(s.setting, protocol.RunRequest{Command: name, Person: &person,
		Args: []string{"topic=" + message, "context_location=Ticket"}}, s.language, Work{Source: s.record.Source,
		Kind: s.command.WorkKind, Subject: s.command.WorkIdentity, RunID: s.record.RunID})
	if refusal != nil {
		s.setting.Log.Warn("failure message helper could not be prepared", "code", refusal.Code)
		return ""
	}
	if helper.preparation != nil {
		s.setting.Log.Warn("failure message helper could not be prepared", "code", helper.preparation.Code)
		return ""
	}
	if !helper.command.Access.ReadOnly {
		return ""
	}
	helper.mask, helper.maskComplete = s.mask, s.maskComplete
	helper.command.WantsResult = true
	helper.trace = s.trace
	reply, err := helper.run(ctx)
	if err != nil {
		s.setting.Log.Warn("failure message helper could not run", "error", s.mask.Text(err.Error()))
		return ""
	}
	if reply.Failure != nil {
		return ""
	}
	var speech struct {
		Content string `json:"content"`
	}
	if json.Unmarshal(reply.Result, &speech) != nil {
		return ""
	}
	return strings.TrimSpace(s.mask.Local(speech.Content).(string))
}
