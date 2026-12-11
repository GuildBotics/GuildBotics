// Package commands runs a command a person asks for: which member runs it,
// which file it is and what it may do, where it works, and its run in an
// isolated environment of its own, as gb-server's commands.rs does.
package commands

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/cases"
	textlanguage "golang.org/x/text/language"

	"guildbotics/go/internal/base"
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
// Placement chooses the guest that runs a prepared work item. With no
// placement service the Runner uses the Hub's own guest.
type Placement interface {
	GuestFor(ctx context.Context, workspace, person, kind string, access wire.CommandAccess) (environment.Guest, error)
}

type Runner struct {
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
	// Home is the person's home directory, which ~ in a working directory
	// names.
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
}

// Setting is where the server runs a command: the machine's data, the
// members' identities, the selected workspace, and this run of the server.
type Setting struct {
	Data, IdentityRoot, Workspace, InstanceID, MachineName string
	Log                                                    *slog.Logger
	// Recorder writes the run's trace.
	Recorder *observability.Recorder
	Announce observability.Announce
	Now      func() time.Time
}

// Refusal is how a run is answered when it does not succeed: its status
// and code, and its message, which is Reason when set, else the sentence of
// Key (app_api.errors.<Code> when empty) with Params.
type Refusal struct {
	Status                              int
	Code                                string
	Key                                 string
	Params                              []string
	Reason                              string
	Context                             map[string]any
	FailureCategory, RetryAt, RetryText string
}

// Ran is what a run that succeeded answers.
type Ran struct {
	TraceID string
	Output  string
}

// Started is a run whose member, file and working directory are settled,
// ready to run.
type Started struct {
	runner       *Runner
	setting      Setting
	language     string
	roots        config.CommandRoots
	command      environment.Command
	trace        observability.Trace
	record       observability.RunRecord
	repair       bool
	after        func(context.Context, *Started, *Refusal) *Refusal
	before       func(context.Context) error
	mask         observability.Redactor
	maskComplete bool
	preparation  *Refusal
	interrupted  <-chan struct{}
}

func refused(status int, code string) *Refusal { return &Refusal{Status: status, Code: code} }

// commandError is a run that failed as a command, said in reason.
func commandError(reason string, context map[string]any) *Refusal {
	return &Refusal{Status: 400, Code: "command_error", Reason: reason, Context: context}
}

// Defect is a failure the caller is not told the words of: they are
// logged, and the caller is told only its type.
func Defect(log *slog.Logger, what error, errorType string) *Refusal {
	log.Error("cannot run the command", "error", what.Error())
	return &Refusal{Status: 500, Code: "internal_error", Reason: "An unexpected app API error occurred.",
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
	if request.Cwd != nil && request.ClientCwd != nil || request.Command == "" ||
		request.Upload != nil && (request.ClientCwd == nil || request.Preflight) ||
		(request.ExpectedCommandFileID != nil) != (request.ExpectedCommandFileRevision != nil) {
		return refused(422, "validation_error")
	}
	if field := laterField(request); field != "" {
		return &Refusal{Status: 422, Code: "validation_error", Key: "app_api.errors.run_field_unsupported", Params: []string{"field", field}}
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
	if info, err := os.Stat(project); err != nil || !info.Mode().IsRegular() {
		return nil, &Refusal{Status: 400, Code: "config_not_found", Context: map[string]any{"path": project}}
	}
	team, err := config.LoadTeam(configDir, s.IdentityRoot)
	if err != nil {
		// A broken file is the person's to fix.
		if file, ok := errors.AsType[*config.FileError](err); ok {
			return nil, &Refusal{Status: 400, Code: "member_config_invalid", Reason: file.Error(), Context: map[string]any{"path": file.Path}}
		}
		return nil, Defect(s.Log, err, "ValueError")
	}
	person, refusal := SelectPerson(team, request.Person)
	if refusal != nil {
		return nil, refusal
	}
	if person.PersonType == "human" {
		return nil, &Refusal{Status: 400, Code: "human_subject", Reason: base.T(language, "cli.member.human_subject")}
	}
	roots := config.CommandRoots{Config: configDir, Templates: filepath.Join(r.Package, "templates")}
	path, unresolved := roots.Resolve(request.Command, team.Language, person.PersonID)
	// Where the run works is settled once its member and file are known.
	cwd := filepath.Join(s.Data, "run", "empty")
	if request.Cwd != nil {
		if cwd, refusal = workingDirectory(*request.Cwd, r.Home, language); refusal != nil {
			return nil, refusal
		}
	}
	var access wire.CommandAccess
	var preparation *Refusal
	if unresolved == nil {
		access, err = config.CommandAccess(path)
		unresolved = err
	}
	if work.InvalidLine {
		preparation = commandError(base.T(language, "cli.server.command_line_unreadable"), nil)
	} else if unresolved != nil {
		preparation = commandError(unresolved.Error(), nil)
	} else if work.Source == "manual" && work.Invocation == nil && !access.ReadOnly {
		preparation = commandError(base.T(language, "app_api.errors.command_writes_unsupported", "command", request.Command), nil)
	}
	if preparation != nil && work.Source == "manual" {
		return nil, preparation
	}
	trace := observability.OpenTrace(s.Recorder.Diagnostics(s.Workspace), work.Source)
	if work.RunID != "" {
		trace, err = observability.ResumeTrace(s.Recorder.Diagnostics(s.Workspace), work.Source, work.RunID)
		if err != nil {
			return nil, Defect(s.Log, err, "RuntimeError")
		}
	}
	trace = trace.Announced(s.Announce).Attribute("run.entry", "command").Attribute("server.instance_id", s.InstanceID)
	for key, value := range work.Attributes {
		trace = trace.Attribute(key, value)
	}
	traceID := trace.ID()
	identity := work.Subject
	if identity == "" {
		identity = traceID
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
		runner: r, setting: s, language: language, roots: roots, repair: work.Repair, before: work.Before, after: work.After, preparation: preparation, interrupted: work.Interrupted,
		record: observability.RunRecord{SchemaVersion: base.SharedRecordSchemaVersion, RunID: traceID, WorkKind: work.Kind,
			WorkIdentity: work.Identity, ExecutionMode: mode, MemberID: person.PersonID, DeviceID: device.DeviceID, Source: work.Source,
			Attributes: work.Attributes, StartedAt: base.FormatRFC3339(s.now()), Status: observability.Running},

		command: environment.Command{
			Workspace: s.Workspace, Name: request.Command, Path: path,
			Args: request.Args, Cwd: cwd, Pipe: request.Message, Access: access,
			PersonID: person.PersonID, RunID: traceID, TraceID: traceID,
			WorkKind: work.Kind, WorkIdentity: identity, Invocation: work.Invocation,
		},
		trace: trace,
	}, nil
}

// Run runs the command until it ends or ctx is cancelled, its start and
// end recorded in its trace.
func (s *Started) Run(ctx context.Context) (Ran, *Refusal) {
	c := s.command
	mask, maskErr := s.recordingMasks(false)
	s.mask, s.maskComplete = mask, maskErr == nil
	var ran Ran
	var refusal *Refusal
	boundary := s.runner.Boundary
	if boundary == nil {
		boundary = new(execution.Boundary)
	}
	err := boundary.Run(ctx, execution.Admission{
		Workspace: s.setting.Workspace, Identity: s.setting.IdentityRoot, Command: c.Name, Record: s.record,
		Redactor: s.mask, Exclusive: c.Invocation != nil && c.Invocation.Work != nil || !c.Access.ReadOnly,
		Now: s.setting.now, Log: s.setting.Log,
	}, func(ctx context.Context) observability.RunState {
		ran, refusal = s.runTraced(ctx)
		if refusal != nil && ctx.Err() == nil && s.Interrupted() {
			refusal = refused(503, "execution_interrupted")
		}
		if s.after != nil {
			refusal = s.after(ctx, s, refusal)
		}
		switch {
		case ctx.Err() != nil:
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
	case errors.Is(err, execution.ErrDraining), errors.Is(err, execution.ErrLease):
		return Ran{}, refused(409, "execution_deferred")
	case err != nil:
		return Ran{}, Defect(s.setting.Log, err, "RuntimeError")
	}
	return ran, refusal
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

func (s *Started) runTraced(ctx context.Context) (Ran, *Refusal) {
	c := s.command
	var answer *Refusal
	var output string
	_, _ = observability.RunCommand(ctx, s.trace, c.Name, c.PersonID, func(ctx context.Context) (struct{}, error) {
		if s.preparation != nil {
			answer = s.preparation
			return struct{}{}, &failed{errorType: "CommandError"}
		}
		if s.before != nil {
			if err := s.before(ctx); err != nil {
				if service, ok := errors.AsType[*base.ServiceError](err); ok && service.IsUnavailable() && s.record.Source != "manual" {
					answer = refused(503, "execution_deferred")
					return struct{}{}, &failed{errorType: "ServiceError", code: service.Key(), deferred: true}
				}
				answer = Defect(s.setting.Log, err, "ServiceError")
				return struct{}{}, err
			}
		}
		reply, err := s.run(ctx)
		traced := map[string]any{"trace_id": c.TraceID}
		switch {
		case ctx.Err() != nil:
			answer = &Refusal{Status: 503, Code: "command_cancelled", Context: traced}
			return struct{}{}, ctx.Err()
		case err != nil:
			message, told := "", false
			if failure, ok := errors.AsType[*vm.Failure](err); ok && !failure.Runtime {
				message, told = failure.Text(s.language), true
			} else if failure, ok := errors.AsType[commandFailure](err); ok {
				message, told = failure.Error(), true
			}
			if told {
				answer = commandError(message, traced)
				masked := s.mask.Text(message)
				return struct{}{}, &failed{errorType: "CommandError", message: &masked}
			}
			// The runtime's own failure, or another, is a defect.
			answer = Defect(s.setting.Log, err, "AgentRuntimeError")
			return struct{}{}, &failed{errorType: "AgentRuntimeError"}
		}
		s.trace.CommandOutput(c.Name, c.PersonID, s.mask.Local(reply.TextOutput).(string))
		if reply.Failure != nil {
			ended, told := failedInEnvironment(*reply.Failure)
			if told {
				answer = commandError(reply.Failure.Message, traced)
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
			if ended.message != nil {
				masked := s.mask.Text(*ended.message)
				ended.message = &masked
			}
			return struct{}{}, ended
		}
		output = reply.TextOutput
		return struct{}{}, nil
	})
	if answer != nil {
		return Ran{}, answer
	}
	return Ran{TraceID: c.TraceID, Output: output}, nil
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
	team, err := config.LoadTeam(roots.Config, s.setting.IdentityRoot)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	c.Path, err = roots.Resolve(c.Name, team.Language, c.PersonID)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	c.Access, err = config.CommandAccess(c.Path)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	if !c.Access.ReadOnly && s.record.Source == "manual" && c.Invocation == nil {
		return wire.CommandReplyJson{}, commandFailure{errors.New(base.T(s.language, "app_api.errors.command_writes_unsupported", "command", c.Name))}
	}
	if !c.Access.ReadOnly {
		files, err := environment.PrepareRunFiles(s.setting.Data, c.RunID)
		if err != nil {
			return wire.CommandReplyJson{}, commandFailure{err}
		}
		defer files.Release()
		c.Cwd = files.Path
	}
	resolved, err := resolvedGuest(roots, s.setting, c.PersonID, s.runner.Package, copied)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{originalConfigError(copied, err)}
	}
	var guest environment.Guest
	if r.Placement == nil {
		guest, err = r.Guest(ctx)
	} else {
		guest, err = r.Placement.GuestFor(ctx, c.Workspace, c.PersonID, c.WorkKind, c.Access)
	}
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	session, closeSession, err := s.commandSession(ctx, c, &resolved)
	if err != nil {
		return wire.CommandReplyJson{}, commandFailure{err}
	}
	defer closeSession()
	if r.HostLocale != nil {
		c.Language, c.TimeZone = r.HostLocale(ctx)
	}
	c.Stop = vm.Stop{Cancelled: ctx.Done(), Interrupted: s.interrupted}
	return environment.Run(ctx, guest, device, c, session, func(warning error) {
		s.setting.Log.Warn(environment.Spoken(warning, s.language))
	}, nil)
}

// failedInEnvironment is a command's failure as the guest entry said: its
// own failure or an AI CLI tool's, which the caller is told, or another
// error of its code, which it is not. The tool's failure counts only as the
// tool reported it in full.
func failedInEnvironment(failure wire.CommandReplyJsonFailure) (*failed, bool) {
	var tool *wire.CliAgentExecutionResultJson
	if failure.CliAgentResult != nil {
		if data, err := json.Marshal(failure.CliAgentResult); err == nil {
			var result wire.CliAgentExecutionResultJson
			if wire.Read(data, &result) == nil {
				tool = &result
			}
		}
	}
	ended := &failed{errorType: failure.Type}
	if failure.Command {
		ended.errorType = "CommandError"
	}
	if tool != nil && tool.ErrorCategory == "authentication" {
		ended.code = "cli_agent_authentication"
	}
	told := failure.Command || tool != nil && failure.Type == "CliAgentExecutionError"
	if told {
		ended.message = &failure.Message
	}
	return ended, told
}

// failed is how a command ended without finishing, as its command.failed
// says: the error type and code, and the person's message, if any.
type failed struct {
	errorType, code string
	message         *string
	deferred        bool
}

func (f *failed) Error() string          { return f.errorType }
func (f *failed) ErrorType() string      { return f.errorType }
func (f *failed) Code() string           { return f.code }
func (f *failed) Deferred(_ string) bool { return f.deferred }

func (f *failed) FailureMessage() (string, bool) {
	if f.message == nil {
		return "", false
	}
	return *f.message, true
}

// workingDirectory is cwd with ~ as home, which must then be absolute,
// spelled plainly.
func workingDirectory(cwd, home, language string) (string, *Refusal) {
	expanded := base.ExpandHome(cwd, home)
	if !filepath.IsAbs(expanded) {
		return "", &Refusal{Status: 400, Code: "command_cwd_not_absolute",
			Key: "app_api.errors.command_cwd_not_absolute", Params: []string{"cwd", cwd}}
	}
	normalized, err := base.NormalizePath(expanded, "")
	if err != nil {
		return "", commandError(err.Error(), nil)
	}
	return normalized, nil
}

// laterField is the first member of request that asks for what this server
// does not do yet, or "".
func laterField(request protocol.RunRequest) string {
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"preflight", request.Preflight},
		{"remotes", len(request.Remotes) > 0},
		{"client_cwd", request.ClientCwd != nil},
		{"upload", request.Upload != nil},
		{"input_ids", len(request.InputIDs) > 0},
		{"request_id", request.RequestID != nil},
		{"expected_command_file_id", request.ExpectedCommandFileID != nil},
		{"expected_command_file_revision", request.ExpectedCommandFileRevision != nil},
	} {
		if field.set {
			return field.name
		}
	}
	return ""
}

// resolvedGuest is what the guest is told of its member and the
// commands it may run, as the host resolves them, each command at its path
// in the microVM.
func resolvedGuest(r config.CommandRoots, s Setting, person, pkg string, copied *environment.Configuration) (wire.ResolvedGuestJson, error) {
	resolved, err := config.ResolveGuest(r, s.Workspace, s.IdentityRoot, person)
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
