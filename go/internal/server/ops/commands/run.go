// Package commands runs a command a person asks for: which member runs it,
// which file it is and what it may do, where it works, and its run in an
// isolated environment of its own.
package commands

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/cases"
	textlanguage "golang.org/x/text/language"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/sampling"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
	"guildbotics/go/internal/workspace"
)

// Runner runs commands in isolated environments.
type Runner struct {
	// Placement reserves the machine each run's microVM runs on; nil runs
	// every one in the Hub's own guest.
	Placement Placement
	// Guest is what a command's guest entry runs in; it is asked for on
	// every run, so it may open the microVM runtime on the first.
	Guest func(ctx context.Context) (environment.Guest, error)
	// Drain, when set, waits for the microVMs still booting or running once
	// the server's work has ended.
	Drain func(ctx context.Context)
	// Package is the Python package: the bundled templates, and the code the
	// guest runs.
	Package string
	// Home is the host user home.
	Home string
	// HostLocale is the host's UI language as gettext names it ("" when it
	// names none) and its IANA time zone, which every run is told afresh.
	HostLocale func(ctx context.Context) (language, timeZone string)
	// Inherited is the server's environment, which a workspace's debug
	// settings fall back to.
	Inherited base.LookupEnv
	// Resolvers are the device's IPv4 nameservers.
	Resolvers func() []string
	// LocalAppData is Windows' %LOCALAPPDATA%; "" elsewhere.
	LocalAppData  string
	ToolLogin     *toollogin.Service
	HoldAwake     func() func()
	Boundary      *execution.Boundary
	Keychain      config.Keychain
	MemberHandler func(workspace string, processes *environment.GuestProcesses) host.Handler
	// CodeHost answers the operations of the commands the owner registered;
	// nil, or a nil answer, registers none.
	CodeHost func() *branvil.App
}

// Setting is where the server runs a command: the machine's data, the
// members' identities, the selected workspace, and this run of the server.
type Setting struct {
	LastParticipation                                      config.LastParticipation
	Data, IdentityRoot, Workspace, InstanceID, MachineName string
	Log                                                    *slog.Logger
	// Recorder writes the run's trace.
	Recorder *observability.Recorder
	Announce observability.Announce
	Waiting  func(bool)
	Now      func() time.Time
}

// Refusal is how a run is answered when it does not succeed: its status
// and code, and its message, which is Reason when set, else the sentence of
// Key (app_api.errors.<Code> when empty) with Params.
type Refusal struct {
	WorkBusy                            bool
	Status                              int
	Code                                string
	Key                                 string
	Params                              []string
	Reason                              string
	Context                             map[string]any
	FailureCategory, RetryAt, RetryText string
}

// Ran is the trace, output and optional structured result of a successful run.
type Ran struct {
	TraceID string
	Output  string
	Result  jsontext.Value
}

// Started is a run whose member, file and working directory are settled,
// ready to run.
type Started struct {
	cli           execution.CLIResult
	usage         observability.TokenUsage
	resources     *sampling.Resources
	inputAccepted func()
	runner        *Runner
	setting       Setting
	language      string
	roots         config.CommandRoots
	command       environment.Command
	trace         observability.Trace
	record        observability.RunRecord
	repair        bool
	after         func(context.Context, *Started, *Refusal) *Refusal
	additional    []execution.Reservation
	before        func(context.Context) error
	mask          observability.Redactor
	maskComplete  bool
	preparation   *Refusal
	interrupted   <-chan struct{}
	// label is what the trace and events call the run.
	label string
	// failedStatus and failedCode answer a failed command.
	failedStatus int
	failedCode   string
	result       *ResultType
	// defaultCwd: the run names no directory, and works in one of its own
	// when it writes.
	defaultCwd     bool
	diagnostic     bool
	fullTranscript bool
	// inputs are the uploads the run selected.
	inputs []vm.Mount
	// place is the manual slot the run holds, if any.
	place *Place
	// participantLabels are the chat's, as Work gives them.
	participantLabels map[string]string
	// declaration is what a preflight answers instead of running.
	declaration *Declaration
}

// Declaration is what a preflight tells of the run it would start: whether
// its command only reads and the member it runs as.
type Declaration struct {
	ReadOnly bool
	Person   string
}

func refused(status int, code string) *Refusal { return &Refusal{Status: status, Code: code} }

// commandError is a run that failed as a command, said in reason.
func commandError(reason string, context map[string]any) *Refusal {
	return &Refusal{Status: 400, Code: "command_error", Reason: reason, Context: context}
}

// PathRefusal is the refusal of a host path that is not used, telling what
// to change; nil when err is not about one.
func PathRefusal(status int, code string, err error) *Refusal {
	problem, ok := errors.AsType[*base.PathProblem](err)
	if !ok {
		return nil
	}
	refused := &Refusal{Status: status, Code: code, Params: []string{"path", problem.Path}}
	switch problem.Kind {
	case base.PathInvalid:
		refused.Key = "safe_paths.invalid"
	case base.PathLink:
		refused.Key = "safe_paths.link"
	case base.PathManagedLink:
		refused.Key = "safe_paths.managed_link"
	case base.PathMissing:
		refused.Key = "safe_paths.missing"
	default:
		refused.Key = "safe_paths.unavailable"
		refused.Params = append(refused.Params, "reason", problem.Err.Error())
	}
	return refused
}

// Defect is a failure the caller is not told the words of: they are
// logged, and the caller is told only its type.
func Defect(log *slog.Logger, what error, errorType string) *Refusal {
	if base.IsManagedLink(what) {
		return PathRefusal(400, "unsafe_host_path", what)
	}
	log.Error("cannot run the command", "error", what.Error())
	return &Refusal{Status: 500, Code: "internal_error", Key: "app_api.errors.unexpected_error",
		Context: map[string]any{"error_type": errorType}}
}

// Start settles what request runs in the setting, for a caller who reads
// language: the request's own checks, the workspace, the member, the
// command's file and access, and its working directory.
func (r *Runner) Start(s Setting, request protocol.RunRequest, language string) (*Started, *Refusal) {
	return r.start(s, request, language, Work{Source: "manual", Kind: "manual"})
}

// ValidateRequest checks the caller's fields before any work selection.
func ValidateRequest(s Setting, request protocol.RunRequest) *Refusal {
	if request.Command == "" ||
		(request.ExpectedCommandFileID != nil) != (request.ExpectedCommandFileRevision != nil) {
		return refused(422, "validation_error")
	}
	if request.ExpectedWorkspace != nil {
		identity, found, err := workspace.ReadWorkspaceIdentity(s.Workspace)
		if s.Workspace == "" || err != nil || !found || identity.WorkspaceID != *request.ExpectedWorkspace {
			return refused(409, "command_workspace_changed")
		}
	}
	return nil
}

func (r *Runner) start(s Setting, request protocol.RunRequest, language string, work Work) (*Started, *Refusal) {
	if refusal := ValidateRequest(s, request); refusal != nil {
		return nil, refusal
	}
	if s.Workspace == "" {
		return nil, &Refusal{Status: 400, Code: "config_not_found", Context: map[string]any{"path": ""}}
	}
	configDir := filepath.Join(s.Workspace, ".guildbotics", "config")
	project := filepath.Join(configDir, "team", "project.yml")
	if !config.HasProject(configDir) {
		return nil, &Refusal{Status: 400, Code: "config_not_found", Context: map[string]any{"path": project}}
	}
	team, refusal := loadTeam(s.Log, configDir, s.IdentityRoot, s.LastParticipation)
	if refusal != nil {
		return nil, refusal
	}
	person, refusal := SelectPerson(team, request.Person)
	if refusal != nil {
		// A run refused for its member never started, but the screens are
		// told.
		if work.Source == "manual" {
			label := work.Label
			if label == "" {
				label = request.Command
			}
			payload := map[string]any{"command": label, "code": refusal.Code}
			maps.Copy(payload, refusal.Context)
			execution.EventBus{Diagnostics: s.Recorder.Diagnostics(s.Workspace), Announce: s.Announce, Now: s.now}.
				Publish("command.failed", payload, execution.Origin{})
		}
		return nil, refusal
	}
	if person.PersonType == "human" {
		return nil, &Refusal{Status: 400, Code: "human_subject", Reason: base.T(language, "cli.member.human_subject")}
	}
	roots := config.CommandRoots{Config: configDir, Templates: filepath.Join(r.Package, "templates")}
	path, unresolved := roots.Resolve(request.Command, team.Language, person.PersonID)
	if request.ExpectedCommandFileID != nil {
		if refusal := r.guard(s, roots, team, request, person.PersonID, language); refusal != nil {
			return nil, refusal
		}
	}
	// Where the run works is settled once its member and file are known; a
	// directory of its own is made without following a link on the way.
	var err error
	cwd := filepath.Join(s.Data, "run", "empty")
	if work.Cwd != "" {
		dir, err := base.OpenHostDirectory(work.Cwd, true)
		if err != nil {
			return nil, Defect(s.Log, err, "OSError")
		}
		_ = dir.Close()
		cwd = work.Cwd
	}
	var access wire.CommandAccess
	var preparation *Refusal
	if unresolved == nil {
		access, err = roots.Access(path)
		unresolved = err
	}
	if work.InvalidLine {
		preparation = work.failed(base.T(language, "cli.server.command_line_unreadable"), nil)
	} else if unresolved != nil {
		preparation = work.failed(unresolved.Error(), nil)
	}
	if preparation != nil && work.Source == "manual" {
		return nil, preparation
	}
	if request.Preflight {
		return &Started{declaration: &Declaration{ReadOnly: access.ReadOnly, Person: person.PersonID}}, nil
	}
	inputs, err := InputsOf(s.Data).Mounts(request.InputIDs)
	if err != nil {
		return nil, refused(400, "command_input_file_invalid")
	}
	trace := observability.OpenTrace(s.Recorder.Diagnostics(s.Workspace), work.Source)
	if work.RunID != "" {
		trace, err = observability.ResumeTrace(s.Recorder.Diagnostics(s.Workspace), work.Source, work.RunID)
		if err != nil {
			return nil, Defect(s.Log, err, "RuntimeError")
		}
	}
	trace = trace.Announced(s.Announce)
	label := work.Label
	if label == "" {
		label = request.Command
		trace = trace.Attribute("run.entry", "command")
	}
	for key, value := range work.Attributes {
		trace = trace.Attribute(key, value)
	}
	traceID := trace.ID()
	identity := work.Subject
	if identity == "" {
		identity = traceID
	}
	kind := work.Kind
	if work.PartOf != ([2]string{}) {
		kind, identity = work.PartOf[0], work.PartOf[1]
	}
	mode := observability.Autonomous
	if work.Source == "manual" {
		mode = observability.UserInitiated
	}
	machineName := s.MachineName
	if machineName == "" {
		machineName = filepath.Base(filepath.Dir(s.Data))
	}
	device, err := workspace.EnsureDeviceIdentity(s.Data, machineName, s.now())
	if err != nil {
		return nil, Defect(s.Log, err, "RuntimeError")
	}
	if work.Invocation != nil {
		work.Invocation.RunID = traceID
	}

	return &Started{
		runner: r, setting: s, language: language, roots: roots, repair: work.Repair, before: work.Before, additional: work.Additional, inputAccepted: work.InputAccepted, after: work.After, preparation: preparation, interrupted: work.Interrupted,
		label: label, failedStatus: work.FailedStatus, failedCode: work.FailedCode, result: work.Result,
		defaultCwd: work.Cwd == "", inputs: inputs, place: work.Place, participantLabels: work.ParticipantLabels,
		record: observability.RunRecord{SchemaVersion: base.SharedRecordSchemaVersion, RunID: traceID, WorkKind: work.Kind,
			WorkIdentity: work.Identity, ExecutionMode: mode, MemberID: person.PersonID, DeviceID: device.DeviceID, Source: work.Source,
			Attributes: work.Attributes, StartedAt: base.FormatRFC3339(s.now()), Status: observability.Running},

		command: environment.Command{
			Workspace: s.Workspace, Name: request.Command, Path: path,
			Args: request.Args, Cwd: cwd, Pipe: request.Message, Access: access,
			PersonID: person.PersonID, RunID: traceID, TraceID: traceID,
			WorkKind: kind, WorkIdentity: identity, Invocation: work.Invocation, WantsResult: work.Result != nil,
		},
		trace: trace,
	}, nil
}

// Run runs the command until it ends or ctx is cancelled, its start and
// end recorded in its trace.
func (s *Started) Run(ctx context.Context) (Ran, *Refusal) {
	c := s.command
	if s.place != nil {
		// The place is the run's, not the request's: it is let go once the
		// run has settled.
		defer s.place.Release()
	}
	mask, maskErr := s.recordingMasks(false)
	s.mask, s.maskComplete = mask, maskErr == nil
	var ran Ran
	var refusal *Refusal
	boundary := s.runner.Boundary
	if boundary == nil {
		boundary = new(execution.Boundary)
	}
	s.resources = new(sampling.Resources)
	err := boundary.Run(ctx, execution.Admission{
		Resources: s.resources, Usage: &s.usage, CLI: &s.cli,
		Workspace: s.setting.Workspace, Identity: s.setting.IdentityRoot, Command: c.Name, Record: s.record,
		Redactor: s.mask, Key: workKey(c), Additional: s.additional,
		Now: s.setting.now, Log: s.setting.Log,
	}, func(ctx context.Context) observability.RunState {
		if s.place != nil {
			s.place.Hold(c.RunID)
		}
		ran, refusal = s.runTraced(ctx)
		// A workflow can handle a refusal and return success to its worker.
		if refusal != nil && refusal.FailureCategory == "rate_limited" && s.cli.Tool != "" {
			s.cli.Limited = true
			payload := map[string]any{"tool": s.cli.Tool, "model": s.mask.Text(s.cli.Model), "retry_after_at": refusal.RetryAt}
			if err := s.setting.AppendEvidence(observability.OpenRunStore(s.setting.Workspace), c.RunID, "cli_rate_limited", payload); err != nil {
				s.setting.Log.Warn("cannot record AI CLI limit", "error", err)
			}
		}
		if err := s.handoffConversation(boundary.Destinations(c.RunID)); err != nil {
			refusal = Defect(s.setting.Log, err, "RuntimeError")
		}
		if s.after != nil {
			refusal = s.after(ctx, s, refusal)
		}
		switch {
		case errors.Is(context.Cause(ctx), execution.ErrPaused):
			refusal = refused(409, "execution_deferred")
			return observability.Cancelled
		case ctx.Err() != nil, s.place != nil && s.place.Cancellation().IsCancelled():
			return observability.Cancelled
		case refusal == nil:
			return observability.Succeeded
		case refusal.Code == "execution_interrupted":
			return observability.Interrupted
		case refusal.Code == "execution_deferred":
			return observability.Deferred
		default:
			return observability.Failed
		}
	})
	switch {
	case errors.Is(err, execution.ErrDuplicate):
		return Ran{}, refused(409, "execution_duplicate")
	case errors.Is(err, execution.ErrDraining), errors.Is(err, execution.ErrPaused), errors.Is(err, execution.ErrUnfinished):
		return Ran{}, refused(409, "execution_deferred")
	case err != nil:
		if busy, ok := errors.AsType[*execution.WorkBusy](err); ok {
			if s.record.Source != "manual" {
				return Ran{}, &Refusal{Status: 409, Code: "execution_deferred", WorkBusy: true}
			}
			item, _ := busy.Target["url"].(string)
			if item == "" {
				item = busy.Command
			}
			return Ran{}, &Refusal{Status: 409, Code: "work_already_running",
				Key: "app_api.errors.work_already_running", Params: []string{"target", item, "started_at", busy.Started},
				Context: map[string]any{"run_id": busy.ID, "target": busy.Target, "started_at": busy.Started}}
		}
		return Ran{}, Defect(s.setting.Log, err, "RuntimeError")
	}
	return ran, refusal
}

func workKey(c environment.Command) execution.WorkKey {
	if c.Invocation == nil || c.Invocation.Work == nil {
		return execution.WorkKey{}
	}
	work := c.Invocation.Work
	if chat := work.Chat; chat != nil {
		return execution.Thread(c.Workspace, chat.Service, chat.ChannelID, chat.ThreadID)
	}
	return execution.Item(c.Workspace, c.PersonID, work.Kind, work.Identity)
}

// Interrupted reports the service stop signal for restartable work.
func (s *Started) Interrupted() bool {
	select {
	case <-s.interrupted:
		return true
	default:
		return false
	}
}

// A hostFailure supplies both the reply and the local trace. Only command
// errors already visible to the caller may also announce their message.
type hostFailure struct {
	reason string
	trace  failed
}

func newHostFailure(kind, reason string, mask observability.Redactor) hostFailure {
	detail := mask.Text(reason)
	if detail == "" {
		detail = kind + ": diagnostic detail unavailable"
	}
	return hostFailure{reason, failed{errorType: kind, diagnostic: detail}}
}

// Only runtime text and boot logs can echo the command's arguments.
// Manual defects without boot logs have never exposed their raw details.
func (s *Started) environmentFailure(kind, reason string, cause error, told bool) hostFailure {
	mask := s.mask.WithArguments(s.command.Args)
	if !s.maskComplete && !told {
		return newHostFailure(kind, "", mask)
	}
	failure := newHostFailure(kind, reason, mask)
	if s.maskComplete {
		logs := vm.BootLogText(cause, mask.TextTail)
		if !told && s.record.Source == "manual" && logs == "" {
			failure.trace.diagnostic = ""
		} else {
			failure.trace.diagnostic += logs
		}
	}
	return failure
}

func (f hostFailure) command(s *Started, traced map[string]any) (*Refusal, error) {
	answer := s.failed(f.reason, traced)
	answer.FailureCategory = f.trace.code
	message := s.mask.Text(f.reason)
	f.trace.message = &message
	return answer, &f.trace
}

func (f hostFailure) deferRun() (*Refusal, error) {
	f.trace.deferred = true
	return refused(503, "execution_deferred"), &f.trace
}

func serviceFailure(language string, err error, mask observability.Redactor, complete bool) hostFailure {
	reason := err.Error()
	if service, ok := errors.AsType[*base.ServiceError](err); ok {
		var params []string
		for key, value := range service.Args() {
			params = append(params, key, value)
		}
		reason = base.T(language, service.Key(), params...)
	} else if !complete {
		reason = ""
	}
	failure := newHostFailure(observability.ErrorType(err), reason, mask)
	// RunCommand recognizes cancellation through the original service error.
	failure.trace.cause = err
	return failure
}

// SelectionFailure supplies the manual reply and the patrol diagnostic
// when work selection fails before a command has started.
func (r *Runner) SelectionFailure(setting Setting, language string, err error) (*Refusal, error) {
	mask, complete := r.NotificationMask(setting, nil)
	failure := serviceFailure(language, err, mask, complete)
	return commandError(mask.Text(failure.reason), nil), &failure.trace
}

func (s *Started) runTraced(ctx context.Context) (Ran, *Refusal) {
	c := s.command
	var output string
	var result jsontext.Value
	answer, _ := observability.RunCommand(ctx, s.trace, s.label, c.PersonID, func(ctx context.Context) (*Refusal, error) {
		if s.preparation != nil {
			failure := newHostFailure("CommandError", s.preparation.Reason, s.mask)
			return s.preparation, &failure.trace
		}
		if s.before != nil {
			if err := s.before(ctx); err != nil {
				failure := serviceFailure(s.language, err, s.mask, s.maskComplete)
				if service, ok := errors.AsType[*base.ServiceError](err); ok && service.IsUnavailable() && s.record.Source != "manual" {
					failure.trace.code = service.Key()
					return failure.deferRun()
				}
				return Defect(s.setting.Log, err, "ServiceError"), &failure.trace
			}
		}
		type outcome struct {
			reply wire.CommandReplyJson
			err   error
		}
		ended, finished := environment.UntilFinished(ctx, s.cancellation(), func(ctx context.Context) outcome {
			reply, err := s.run(observability.WithTrace(ctx, s.trace.Person(c.PersonID).Command(s.label)))
			return outcome{reply, err}
		})
		reply, err := ended.reply, ended.err
		traced := map[string]any{"trace_id": c.TraceID}
		var answer *Refusal
		switch {
		case !finished:
			message := base.T(s.language, "app_api.errors.command_cancelled_by_user")
			answer = &Refusal{Status: 503, Code: "command_cancelled", Key: "app_api.errors.command_cancelled_by_user", Context: traced}
			return answer, &failed{errorType: "CancelledError", code: "cancelled", message: &message}
		case ctx.Err() != nil:
			return &Refusal{Status: 503, Code: "command_cancelled", Context: traced}, ctx.Err()
		case (err != nil || reply.Failure != nil) && s.Interrupted():
			return refused(503, "execution_interrupted"), &failed{errorType: "InterruptedForStopError", code: "interrupted_for_stop", deferred: true}
		case err != nil:
			if placement, ok := errors.AsType[*PlacementFailure](err); ok {
				if placement.Code == RunnerInterrupted {
					answer = refused(503, "execution_interrupted")
					answer.FailureCategory = placement.Code
					return answer, &failed{errorType: placement.ErrorType, code: placement.Code, deferred: true}
				}
				reason := placement.Say(s.language)
				if placement.RemoteExecution {
					return s.environmentFailure(placement.ErrorType, reason, err, true).command(s, traced)
				}
				failure := newHostFailure(placement.ErrorType, reason, s.mask)
				failure.trace.code = placement.Code
				if placement.Deferred && s.record.Source != "manual" {
					return failure.deferRun()
				}
				return failure.command(s, traced)
			}
			message, told := "", false
			if failure, ok := errors.AsType[*vm.Failure](err); ok {
				message, told = failure.Text(s.language), !failure.Runtime
			} else if failure, ok := errors.AsType[commandFailure](err); ok {
				return newHostFailure("CommandError", failure.Error(), s.mask).command(s, traced)
			} else {
				message = err.Error()
			}
			if told {
				return s.environmentFailure("CommandError", message, err, true).command(s, traced)
			}
			failure := s.environmentFailure("AgentRuntimeError", message, err, false)
			return Defect(s.setting.Log, err, failure.trace.errorType), &failure.trace
		}
		s.trace.CommandOutput(s.label, c.PersonID, s.mask.Local(reply.TextOutput).(string))
		if reply.Failure != nil {
			if s.record.Source == "event_queue" && reply.Failure.Type == "JudgmentIncomplete" {
				return s.environmentFailure(reply.Failure.Type, reply.Failure.Message, nil, false).deferRun()
			}
			ended, told := s.failedInEnvironment(*reply.Failure)
			if told {
				answer = s.failed(reply.Failure.Message, traced)
			} else {
				answer = Defect(s.setting.Log, fmt.Errorf("%s: %s", reply.Failure.Type, s.mask.Text(reply.Failure.Message)), ended.errorType)
			}
			if details := reply.Failure.CliAgentResult; details != nil {
				if raw, err := json.Marshal(details); err == nil {
					var cause struct {
						Category string `json:"error_category"`
						Details  struct {
							RetryAt   string `json:"retry_after_at"`
							RetryText string `json:"retry_after_text"`
						} `json:"error_details"`
					}
					if json.Unmarshal(raw, &cause) == nil {
						answer.FailureCategory = cause.Category
						answer.RetryAt, answer.RetryText = s.mask.Text(cause.Details.RetryAt), s.mask.Text(cause.Details.RetryText)
					}
				}
			}
			return answer, ended
		}
		if s.result != nil && !s.result.Valid(reply.Result) {
			message := base.T(s.language, "app_api.errors.command_result_invalid", "command", c.Name, "kind", s.result.Name)
			return newHostFailure("CommandError", message, s.mask).command(s, traced)
		}
		output, result = reply.TextOutput, reply.Result
		return nil, nil
	})
	if answer != nil {
		return Ran{}, answer
	}
	ran := Ran{TraceID: c.TraceID, Output: output, Result: result}
	return ran, nil
}

// failed is a run that failed as a command, said in reason, as its work
// answers one.
func (s *Started) failed(reason string, context map[string]any) *Refusal {
	return Work{FailedStatus: s.failedStatus, FailedCode: s.failedCode}.failed(reason, context)
}

// cancellation is the cancellation of the person who asked for the run,
// nil when none may cancel it.
func (s *Started) cancellation() *environment.RunCancellation {
	if s.place == nil {
		return nil
	}
	return s.place.Cancellation()
}

// Preflight is what a preflight answers instead of running, if the run is
// one.
func (s *Started) Preflight() (*Declaration, bool) { return s.declaration, s.declaration != nil }

// Claim takes the manual slot for a run that writes: the run holds it
// until it has settled. receipt and consent are what the run was asked with.
func (s *Started) Claim(slot *Slot, receipt *string, consent string) *Refusal {
	if s.command.Access.ReadOnly || s.place != nil {
		return nil
	}
	place, refusal := slot.Take(receipt, consent)
	s.place = place
	return refusal
}

// Place is the manual slot the run holds, if any.
func (s *Started) Place() *Place { return s.place }

// Release lets go of the manual slot of a run that will not run.
func (s *Started) Release() {
	if s.place != nil {
		s.place.Release()
	}
}

// commandFailure is a failure to prepare the command's run that the person
// who ran it is told, such as a file of the configuration it cannot read.
type commandFailure struct{ error }

// run runs the command in its guest, with a command-scoped host window.
func (s *Started) run(ctx context.Context) (wire.CommandReplyJson, error) {
	c := s.command
	releaseAwake := s.runner.KeepAwake()
	defer releaseAwake()
	registered, err := workspace.Registered(s.setting.Data)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{err}
	}
	r := s.runner
	device := environment.Host{
		Data: s.setting.Data, Home: r.Home, Package: r.Package, IdentityRoot: s.setting.IdentityRoot,
		Registered: registered, Inherited: r.Inherited, Resolvers: r.Resolvers, LocalAppData: r.LocalAppData,
	}
	// The run reads the configuration once, from its copy, which its
	// microVM is given; the command's file is the copy's.
	copied, err := environment.CopyConfiguration(device, c.Workspace)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{err}
	}
	defer copied.Close()
	c.Config = copied
	roots := s.roots
	roots.Config = copied.Path()
	transcript, _ := config.ReadMapping(roots.Config, TranscriptFile)
	s.fullTranscript = FullTranscript(transcript)
	team, err := config.LoadScheduledTeam(roots.Config, s.setting.IdentityRoot, s.setting.LastParticipation)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	c.Path, err = roots.Resolve(c.Name, team.Language, c.PersonID)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	c.Access, err = roots.Access(c.Path)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	if s.diagnostic && !c.Access.ReadOnly {
		return wire.CommandReplyJson{}, commandFailure{errors.New(base.T(s.language, "app_api.errors.diagnostic_read_only"))}
	}
	if s.defaultCwd && !c.Access.ReadOnly {
		files, err := environment.PrepareRunFiles(s.setting.Data, c.RunID)
		if err != nil {
			return wire.CommandReplyJson{}, commandFailure{err}
		}
		defer files.Release()
		c.Cwd = files.Path
	}
	resolved, err := resolvedGuest(team, roots, s.setting, c.PersonID, s.runner.Package, copied)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	allowed, err := s.registeredRun(c, roots, &resolved)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{err}
	}
	c.Tools, err = r.allowedTools(roots, c.Path, team.Language, c.PersonID, c.Args)
	if err != nil {
		return wire.CommandReplyJson{}, notAllowed(err)
	}
	if slices.Contains(c.Tools, environment.ClaudeTool) {
		if c.Claude, err = r.claude(c); err != nil {
			return wire.CommandReplyJson{}, commandFailure{err}
		}
	}
	guest, err := r.Guest(ctx)
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	var placed *Placed
	if r.Placement != nil {
		waiting := func(waiting bool) {
			if r.Boundary != nil {
				r.Boundary.SetWaiting(c.RunID, waiting)
			}
			if s.setting.Waiting != nil {
				s.setting.Waiting(waiting)
			}
		}
		placed, err = r.Placement.Place(ctx, Placing{Command: c, Host: device, Guest: guest, Interrupted: s.interrupted, Log: s.setting.Log, Waiting: waiting, HubOnly: allowed != nil})
		if err != nil {
			return wire.CommandReplyJson{}, err
		}
		defer placed.Release()
		guest = placed.Guest
		c.Resources, c.Elsewhere = placed.Resources, placed.Runner != HubRunner
	}
	execution.Placed(ctx)
	session, closeSession, err := s.commandSession(ctx, c, &resolved, placed, allowed)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{err}
	}
	defer closeSession()
	session.Inputs, session.ArtifactsUnsaved = s.inputs, s.artifactsUnsaved
	if s.resources != nil {
		session.Resources = s.resources
		s.resources.Runner = HubRunner
		if placed != nil {
			s.resources.Runner = placed.Runner
		}
		defer func() {
			res := s.resources
			if res.CPUs == 0 {
				return
			}
			if peak := res.GuestPeakMemoryMiB; peak != nil && (*peak == 0 || *peak > uint64(res.MemoryMiB)) {
				res.GuestPeakMemoryMiB = nil
			}
			s.trace.Person(c.PersonID).Command(s.label).Announced(nil).Event("command.resources", map[string]any{"resources": *res})
		}()
	}
	if r.HostLocale != nil {
		c.Language, c.TimeZone = r.HostLocale(ctx)
	}
	c.Stop = vm.Stop{Cancelled: ctx.Done(), Interrupted: s.interrupted}
	return environment.Run(ctx, guest, device, c, session, func(warning error) {
		s.setting.Log.Warn(environment.Spoken(warning, s.language))
	})
}

// artifactsUnsaved records on the run and in its trace that its artifacts
// were not kept, which leaves the run's result as it is.
func (s *Started) artifactsUnsaved(size environment.UnsavedArtifacts) {
	c := s.command
	payload := map[string]any{"bytes": size.Bytes, "entries": size.Entries, "max_bytes": size.MaxBytes, "max_entries": size.MaxEntries}
	if err := s.setting.AppendEvidence(observability.OpenRunStore(c.Workspace), c.RunID, "artifacts_unsaved", payload); err != nil {
		s.setting.Log.Warn("cannot record the unsaved artifacts", "error", err)
	}
	// Rounded up, so that a size over the limit never reads as the limit.
	mib := func(bytes uint64) string { return strconv.FormatUint((bytes+1<<20-1)>>20, 10) }
	s.trace.Person(c.PersonID).Command(s.label).Announced(nil).Event("command.artifacts_unsaved", map[string]any{
		"message": base.T(s.language, "cli.server.member_artifacts_unsaved", "size", mib(size.Bytes), "max_size", mib(size.MaxBytes),
			"entries", strconv.FormatUint(size.Entries, 10), "max_entries", strconv.FormatUint(size.MaxEntries, 10))})
}

// failedInEnvironment is a command's failure as the guest entry said: its
// own failure or an AI CLI tool's, which the caller is told, or another
// error of its code, which it is not. The tool's failure counts only as the
// tool reported it in full.
func (s *Started) failedInEnvironment(failure wire.CommandReplyJsonFailure) (*failed, bool) {
	var tool *wire.CliAgentExecutionResultJson
	if failure.CliAgentResult != nil {
		if data, err := json.Marshal(failure.CliAgentResult); err == nil {
			var result wire.CliAgentExecutionResultJson
			if wire.Read(data, &result) == nil {
				tool = &result
			}
		}
	}
	kind := failure.Type
	if failure.Command {
		kind = "CommandError"
	}
	told := failure.Command || tool != nil && failure.Type == "CliAgentExecutionError"
	result := s.environmentFailure(kind, failure.Message, nil, told)
	ended := &result.trace
	if tool != nil && tool.ErrorCategory == "authentication" {
		ended.code = "cli_agent_authentication"
	}
	if told {
		message := s.mask.Text(result.reason)
		ended.message = &message
	}
	return ended, told
}

// failed is how a command ended without finishing, as its command.failed
// says: the error type and code, and the person's message, if any.
type failed struct {
	cause           error
	errorType, code string
	message         *string
	diagnostic      string
	deferred        bool
}

func (f *failed) Unwrap() error          { return f.cause }
func (f *failed) Error() string          { return f.errorType }
func (f *failed) ErrorType() string      { return f.errorType }
func (f *failed) Code() string           { return f.code }
func (f *failed) Deferred(_ string) bool { return f.deferred }

func (f *failed) FailureDiagnosticMessage() string { return f.diagnostic }

func (f *failed) FailureMessage() (string, bool) {
	if f.message == nil {
		return "", false
	}
	return *f.message, true
}

// resolvedGuest is what the guest is told of its member and the
// commands it may run, as the host resolves them, each command and clone at
// its path in the microVM.
func resolvedGuest(team config.Team, r config.CommandRoots, s Setting, person, pkg string, copied *environment.Configuration) (wire.ResolvedGuestJson, error) {
	resolved, err := team.ResolveGuest(r, s.Workspace, s.IdentityRoot, person)
	if err != nil {
		return wire.ResolvedGuestJson{}, err
	}
	for name, path := range resolved.Commands {
		if original, ok := copied.Original(path); ok {
			path = original
		}
		if resolved.Commands[name], err = commandPath(pkg, path); err != nil {
			return wire.ResolvedGuestJson{}, err
		}
	}
	for name, path := range resolved.ClonePaths {
		if resolved.ClonePaths[name], err = environment.GuestPath(path); err != nil {
			return wire.ResolvedGuestJson{}, err
		}
	}
	return resolved, nil
}

// commandPath is where a command file is in the microVM: the package's at
// its code root, any other at its own path.
func commandPath(pkg, path string) (string, error) {
	pkg, err := base.NormalizePath(pkg, "")
	if err != nil {
		return "", err
	}
	if path, err = base.NormalizePath(path, ""); err != nil {
		return "", err
	}
	if rel, ok := strings.CutPrefix(path, pkg+string(filepath.Separator)); ok {
		return environment.CodeRoot + "/" + filepath.ToSlash(rel), nil
	}
	return environment.GuestPath(path)
}

// SelectPerson is the member a run executes as: the one named, or the
// team's default.
func SelectPerson(team config.Team, named *string) (config.Member, *Refusal) {
	var available []string
	for _, m := range team.Members {
		if m.Name != "" && lower(m.Name) != lower(m.PersonID) {
			available = append(available, m.PersonID+" ("+m.Name+")")
		} else {
			available = append(available, m.PersonID)
		}
	}
	slices.Sort(available)
	listed := "none"
	if len(available) > 0 {
		listed = strings.Join(available, ", ")
	}
	if available == nil {
		available = []string{}
	}
	identifier := team.DefaultPersonID()
	if named != nil {
		identifier = *named
	}
	if identifier == "" {
		return config.Member{}, &Refusal{Status: 400, Code: "person_selection_required", Params: []string{"available", listed},
			Context: map[string]any{"available": available}}
	}
	m, ok := team.Find(identifier)
	if !ok {
		return config.Member{}, &Refusal{Status: 400, Code: "person_not_found", Key: "app_api.errors.person_not_found.with_available",
			Params: []string{"person", identifier, "available", listed}, Context: map[string]any{"identifier": identifier, "available": available}}
	}
	return m, nil
}

// lower is text in lowercase, as Rust's to_lowercase has it. Each call
// makes its own Caser: one shared between requests races.
func lower(s string) string { return cases.Lower(textlanguage.Und).String(s) }
