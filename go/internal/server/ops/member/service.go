// Package member assembles the member capabilities with their host providers.
package member

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/integrations"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
)

const Timeout = 300 * time.Second

type Service struct {
	ChatIdentities                             *integrations.ChatIdentities
	ChatTransport                              http.RoundTripper
	InstructionDeadline                        time.Time
	Offer, Instruct                            func(context.Context, string, execution.Instruction) (string, string, error)
	Boundary                                   *execution.Boundary
	Workspace, IdentityRoot, Data, MachineName string
	Keychain                                   config.Keychain
	Recorder                                   *observability.Recorder
	Branvil                                    *branvil.App
	Now                                        func() time.Time
	LocalTime                                  func() *time.Location
	// processes run in the microVM of the command a guest request comes
	// from.
	processes *environment.GuestProcesses
}

type Response struct {
	Result  protocol.MemberResult
	Payload []byte
}

type answer struct {
	payload  any
	text     *string
	target   *branvil.WorkTarget
	download []byte
	metadata map[string]any
}

type session struct {
	branchWork       [2]string
	authorTicket     string
	holder           string
	mentionAt        string
	interactiveWork  []string // URLs that patrol leaves to this session
	service          Service
	ctx              context.Context
	invocation       *host.Invocation
	command          capability.Command
	body             *string
	language         string
	team             config.Team
	person           config.Member
	people           []map[string]any
	project          map[string]any
	writes           *base.SharedWrites
	secrets          *config.SecretStore
	mask, memoryMask observability.Redactor
	guard            func() error
	interactive      observability.InteractiveSession
	attributes       map[string]string
}

func (s Service) Execute(ctx context.Context, request protocol.MemberRequest, plan bool, incoming io.Reader, invocation *host.Invocation) (response Response) {
	if s.Now == nil {
		s.Now = time.Now
	}
	path := filepath.Join(s.Workspace, ".guildbotics", "config")
	project, _ := config.ReadProject(path)
	language := base.Language(textAt(project, "language"))
	parsed, err := capability.Parse(request.Arguments)
	if err != nil {
		return Response{Result: renderError(err, language, observability.Redactor{}, plan)}
	}
	if parsed.Help {
		result := protocol.MemberResult{Stdout: capability.Usage(parsed.Name)}
		if plan {
			result = protocol.MemberResult{Metadata: map[string]any{"plan": map[string]any{"result": result}}}
		}
		return Response{Result: result}
	}
	if plan {
		return Response{Result: protocol.MemberResult{Metadata: map[string]any{"plan": parsed.Plan()}}}
	}
	if invocation != nil && invocation.Access.ReadOnly && !parsed.ReadOnly {
		return Response{Result: renderError(capability.Refusal("cli.member.lease.invalid_delegation"), language, observability.Redactor{}, false)}
	}
	if parsed.Name == "help" {
		if !parsed.Has("section") {
			return Response{Result: protocol.MemberResult{Stdout: reference[""]}}
		}
		if section := parsed.Text("section"); section == "" || reference[section] == "" {
			return Response{Result: renderError(capability.Refusal("cli.member.procedure_unknown", "names", strings.Join(procedureNames, ", ")), language, observability.Redactor{}, false)}
		}
		if invocation == nil && !parsed.Has("person") {
			return Response{Result: renderError(capability.Refusal("cli.member.option_required", "option", "--person"), language, observability.Redactor{}, false)}
		}
	}
	var body *string
	if request.Phase == nil {
		if body, err = parsed.Content(request.Stdin); err != nil {
			return Response{Result: renderError(err, language, observability.Redactor{}, false)}
		}
	}
	call := session{service: s, ctx: ctx, invocation: invocation, command: parsed, body: body, project: project, language: language}
	if err := call.load(path); err != nil {
		return Response{Result: renderError(err, language, call.mask, false)}
	}
	call.beginClaims()
	defer call.endClaims()
	if request.Phase != nil {
		call.interactive.Host, call.interactive.ThreadKey = request.InteractiveHost, request.InteractiveThreadKey
		return call.exchange(request, incoming)
	}
	if invocation == nil {
		call.startInteractive(request)
		defer func() {
			status := "failed"
			if response.Result.ExitCode == 0 {
				status = "succeeded"
			}
			call.interactiveStatus(status)
		}()
	}
	if err := call.startRun(); err != nil {
		return Response{Result: renderError(err, call.language, call.mask, false)}
	}
	request.Arguments = call.command.BoundArguments(request.Arguments, call.person.PersonID)
	call.command, err = capability.Parse(request.Arguments)
	if err != nil {
		return Response{Result: renderError(err, call.language, call.mask, false)}
	}
	payload, err := call.execute(request, incoming)
	if err == nil {
		err = call.record(payload)
	}
	mask := call.mask
	if strings.HasPrefix(parsed.Name, "memory ") || parsed.Name == "context" {
		mask = call.memoryMask
	}
	if err != nil {
		return Response{Result: renderError(err, call.language, mask, false)}
	}
	var output string
	if payload.text != nil {
		output = mask.Local(*payload.text).(string)
	} else {
		raw, err := base.EncodeJSON(payload.payload)
		if err != nil {
			return Response{Result: renderError(err, call.language, mask, false)}
		}
		value, err := base.ParseJSON(raw)
		if err != nil {
			return Response{Result: renderError(err, call.language, mask, false)}
		}
		if fields, ok := value.(map[string]any); ok {
			delete(fields, "target")
		}
		output, err = capability.Format(mask.Local(value), parsed.Text("format"), call.language)
		if err != nil {
			return Response{Result: renderError(err, call.language, mask, false)}
		}
	}
	if payload.download != nil {
		payload.metadata["size"] = len(payload.download)
	}
	return Response{protocol.MemberResult{Stdout: output + "\n", Metadata: payload.metadata}, payload.download}
}

func (s *session) load(path string) error {
	team, err := config.LoadTeam(path, s.service.IdentityRoot)
	if err != nil {
		return err
	}
	s.language = team.Language
	selected := s.command.Text("person")
	if s.invocation != nil {
		selected = s.invocation.PersonID
	}
	person, ok := team.Find(selected)
	if !ok {
		return capability.Refusal("cli.member.person_mismatch")
	}
	if person.PersonType != "agent" {
		return capability.Refusal("cli.member.human_subject")
	}
	s.team = team
	s.person = person
	for _, m := range team.Members {
		// Human owners do not run patrols but remain reachable by name.
		if !m.IsActive && m.PersonType == "agent" && m.PersonID != person.PersonID {
			continue
		}
		metadata, err := team.MemberSettings(path, s.service.IdentityRoot, m.PersonID)
		if err != nil {
			return err
		}
		s.people = append(s.people, metadata)
	}
	s.writes = base.NewSharedWrites(s.service.IdentityRoot, s.service.Workspace)
	device := config.DeviceKey{MachineRoot: filepath.Dir(s.service.Data), Keychain: s.service.Keychain}
	s.secrets, err = config.NewSecretStore(s.writes, config.IdentityScope, device)
	if err != nil {
		return err
	}
	values, err := s.secrets.Values()
	if err != nil {
		return err
	}
	other, err := config.NewSecretStore(s.writes, config.WorkspaceScope, device)
	if err != nil {
		return err
	}
	extra, err := other.Values()
	if err != nil {
		return err
	}
	all := make([]string, 0, len(values)+len(extra))
	for value := range maps.Values(values) {
		all = append(all, value)
	}
	for value := range maps.Values(extra) {
		all = append(all, value)
	}
	s.mask = observability.NewRedactor(all)
	s.memoryMask = observability.RedactorWithMinLength(all, 4)
	s.guard = s.ensureCurrent
	return nil
}

func (s *session) execute(request protocol.MemberRequest, incoming io.Reader) (answer, error) {
	switch name := s.command.Name; {
	case name == "task instruct":
		return s.instruct()
	case name == "help":
		name := s.command.Text("section")
		_, err := s.deliver(name)
		return answer{text: new(strings.TrimSpace(reference[name]))}, err
	case name == "context":
		return s.context()
	case strings.HasPrefix(name, "memory "):
		return s.memory()
	case strings.HasPrefix(name, "chat "):
		return s.chat(incoming)
	case strings.HasPrefix(name, "git "):
		return s.git()
	default:
		return s.repository(request, incoming)
	}
}

func (s *session) serviceConfig(kind string) map[string]any {
	return objectAt(objectAt(s.project, "services"), kind)
}

func (s *session) agent(kind string) (*branvil.Agent, error) {
	if !strings.EqualFold(textAt(s.serviceConfig(kind), "name"), "branvil") {
		return nil, base.ErrServiceUnsupported
	}
	if s.service.Branvil == nil {
		return nil, base.ErrServiceUnavailable
	}
	name, err := s.service.Branvil.AgentWorkspace(s.service.Workspace)
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, base.ErrServiceUnsupported
	}
	return s.service.Branvil.Agent(name, s.person.PersonID, s.person.Name, s.team.AgentNames()), nil
}

func (s *session) checkAgentActive(id string) error {
	for _, m := range s.team.Members {
		if m.PersonType == "agent" && !m.IsActive && strings.EqualFold(m.PersonID, id) {
			return capability.Refusal("cli.member.inactive_agent", "person", m.PersonID)
		}
	}
	return nil
}

func renderError(err error, language string, mask observability.Redactor, plan bool) protocol.MemberResult {
	if refusal, ok := errors.AsType[*capability.Error](err); ok {
		prefix, suffix := "Error: ", "\n"
		if plan {
			prefix, suffix = "", ""
		}
		return protocol.MemberResult{ExitCode: refusal.ExitCode(), Stderr: prefix + mask.Local(refusal.Render(language)).(string) + suffix}
	}
	if service, ok := errors.AsType[*base.ServiceError](err); ok {
		var args []string
		for k, v := range service.Args() {
			args = append(args, k, v)
		}
		return protocol.MemberResult{ExitCode: 1, Stderr: "Error: " + mask.Local(base.T(language, service.Key(), args...)).(string) + "\n"}
	}
	return protocol.MemberResult{ExitCode: 1, Stderr: base.T(language, "cli.member.execution_failed")}
}

func textAt(m map[string]any, key string) string { value, _ := m[key].(string); return value }
func objectAt(m map[string]any, key string) map[string]any {
	value, _ := m[key].(map[string]any)
	return value
}
