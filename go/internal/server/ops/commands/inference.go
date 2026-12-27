package commands

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/wire"
)

const turnKeys = "intelligences.inference."

type turns struct {
	started             *Started
	command             environment.Command
	tools, summaryTools map[string]bool
	requiredOnce        sync.Once
	requiredMask        observability.Redactor
	requiredErr         error

	ctx       context.Context
	workspace string
	lang      string
	broker    *host.Broker
	window    *host.Window
	loans     map[string]*toollogin.Loan
	limits    map[string]int

	instructions *inbox
	mu           sync.Mutex
	ready        bool
	work         map[string]bool
	mounts       map[string]bool
	released     chan struct{}
	grant        string
	// active is the AI CLI tool of the turn under way.
	active atomic.Pointer[toollogin.Tool]
	// machine is what the run is placed on, and loginRefused tells it that the
	// login a tool has there could not be used.
	machine      string
	loginRefused func()
	// claudeDisk is where Claude Code keeps the conversations it goes on with.
	claudeDisk string
	// checkpoint saves a session on the machine of a run placed on another
	// one; nil on the Hub's.
	checkpoint Checkpoint
	// registered is set for a run of a command the owner registered.
	registered *branvil.RegisteredRun
}

func chatParticipants(inv *wire.CommandRequestJsonInvocation) (*wire.ChatSubject, map[string]string, error) {
	if inv == nil || inv.Work == nil || inv.Work.Chat == nil {
		return nil, nil, nil
	}
	var prompt struct {
		Labels map[string]string `json:"participant_labels"`
	}
	if raw := inv.Payload["prompt"]; raw != nil {
		if err := json.Unmarshal(raw, &prompt); err != nil {
			return nil, nil, err
		}
	}
	return (*wire.ChatSubject)(inv.Work.Chat), prompt.Labels, nil
}

func (s *Started) commandSession(ctx context.Context, c environment.Command, resolved *wire.ResolvedGuestJson, placed *Placed, registered *branvil.RegisteredRun) (environment.Session, func(), error) {
	r := s.runner
	t := &turns{started: s, command: c, registered: registered, tools: make(map[string]bool), summaryTools: make(map[string]bool), ctx: ctx, workspace: c.Workspace, lang: resolved.Language, loans: make(map[string]*toollogin.Loan),
		limits: make(map[string]int), released: make(chan struct{})}
	t.machine = environment.HubMachine
	if placed != nil {
		t.checkpoint, t.machine, t.loginRefused = placed.Checkpoint, placed.Runner, placed.LoginRefused
	}
	// A read-only command keeps no conversation that another could go on with.
	if placed != nil && c.Claude != nil && c.Claude.Conversations != "" {
		t.claudeDisk = placed.ClaudeDisk
	}
	var session environment.Session
	if placed != nil && placed.KeepCheckout {
		session.CloneSlot = placed.Slot
	}
	if r.MemberHandler != nil {
		session.Processes = environment.NewGuestProcesses()
		// The member window works in the checkout of the machine the run
		// was placed on.
		if placed != nil && placed.Slot != "" {
			session.Processes.SetLocation(placed.Runner, placed.Slot)
		}
		subject, labels, err := chatParticipants(c.Invocation)
		if err != nil {
			return session, nil, err
		}
		t.broker = host.NewNativeBroker(ctx, host.Invocation{
			PersonID: c.PersonID, RunID: c.RunID, TraceID: c.TraceID, WorkKind: c.WorkKind, WorkIdentity: c.WorkIdentity,
			RegisteredFor: func(repo string) (bool, error) {
				if registered == nil {
					return false, nil
				}
				return r.codeHost().RegisteredFor(*registered, repo)
			},
			Cwd: c.Cwd, Access: c.Access, Repair: s.repair, ChatSubject: subject, ParticipantLabels: labels,
			ReadsOthers: func() error {
				if tool := t.active.Load(); tool != nil {
					return r.ToolLogin.Allowed(t.machine, *tool, "read")
				}
				// What is read outside a turn can be the input of the next one.
				for _, name := range c.Tools {
					if tool, found := toollogin.Find(name); found {
						if err := r.ToolLogin.Allowed(t.machine, tool, "read"); err != nil {
							return err
						}
					}
				}
				return nil
			},
		}, r.MemberHandler(c.Workspace, session.Processes), nil)
	}
	onDenied := func(route host.Route) {
		s.trace.Event("gateway.route_refused", map[string]any{"method": s.mask.Local(route.Method), "path": s.mask.Local(route.Path)})
	}
	var gateways []*host.Gateway
	closeSession := func() {
		liveTurns.CompareAndDelete(c.RunID, t)
		t.mu.Lock()
		if t.instructions != nil {
			t.instructions.stop()
		}
		t.mu.Unlock()
		if t.broker != nil {
			t.broker.Close()
		}
		if t.window != nil {
			_ = t.window.Close()
		}
		for _, loan := range t.loans {
			loan.Close()
		}
		for _, gateway := range gateways {
			_ = gateway.Close()
		}
	}
	ok := false
	defer func() {
		if !ok {
			closeSession()
		}
	}()

	resolved.InferenceKeys, resolved.InferenceUrls = wire.ResolvedGuestJsonInferenceKeys{}, wire.ResolvedGuestJsonInferenceUrls{}
	for _, slot := range slices.Sorted(maps.Keys(resolved.Brains)) {
		brain := resolved.Brains[slot]
		switch brain.Kind {
		case wire.ResolvedBrainKindAiCli:
			var name string
			_ = json.Unmarshal(brain.Definition["adapter"], &name)
			t.tools[name], t.summaryTools[name] = name != "", name != ""
			// Claude Code signs in by itself, where no other login is lent.
			if t.loans[name] == nil && r.ToolLogin != nil && c.Claude == nil && name != environment.ClaudeTool {
				tool, found := toollogin.Find(name)
				if !found {
					continue
				}
				loan, err := r.ToolLogin.OpenLoan(c.Workspace, tool, t.lang, t.machine, s.uses, onDenied)
				if err != nil {
					return environment.Session{}, nil, err
				}
				t.loans[name] = loan
				mounts, err := loan.Mounts(c.Access.ReadOnly)
				if err != nil {
					return environment.Session{}, nil, err
				}
				session.Mounts = append(session.Mounts, mounts...)
				session.Ports = append(session.Ports, loan.Port())
			}
		case wire.ResolvedBrainKindModel, wire.ResolvedBrainKindJev:
			var name string
			var limits struct {
				RPM int `json:"max_requests_per_minute"`
			}
			_ = json.Unmarshal(brain.Definition["name"], &name)
			_ = json.Unmarshal(brain.Definition["rate_limit"], &limits)
			if name != "" {
				t.limits[name] = limits.RPM
			}
			provider, policy, env, suffix, err := inferencePolicy(brain)
			if err != nil {
				return environment.Session{}, nil, err
			}
			if provider != "" {
				t.summaryTools[provider] = true
			}
			if provider == "" || resolved.InferenceKeys[provider] != "" || r.ToolLogin == nil {
				continue
			}
			var override string
			if json.Unmarshal(brain.Definition["api_key_env"], &override) == nil && override != "" {
				env = override
			}
			token, err := s.inferenceSecret(env)
			if err != nil {
				return environment.Session{}, nil, err
			}
			gateway, err := host.OpenGateway(policy, func(context.Context, string) (string, error) { return token, nil }, nil, onDenied)
			if err != nil {
				return environment.Session{}, nil, err
			}
			gateways = append(gateways, gateway)
			session.Ports = append(session.Ports, gateway.Port)
			resolved.InferenceKeys[provider] = gateway.Lend(rand.Text()).StandIn
			resolved.InferenceUrls[provider] = gateway.URL() + suffix
		}
	}
	var err error
	t.window, err = host.OpenWindow(t.call, t.broker)
	if err != nil {
		return environment.Session{}, nil, err
	}
	session.Window, session.Resolved = t.window.Guest(), *resolved
	session.Ports = append(session.Ports, session.Window.Port)
	session.Prepared = t.prepare
	if t.broker != nil {
		session.Settle = func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) {
			t.broker.Settle()
			return reply, err
		}
	}
	if c.RunID != "" {
		liveTurns.Store(c.RunID, t)
	}
	ok = true
	return session, closeSession, nil
}

func (s *Started) inferenceSecret(name string) (string, error) {
	value, _, err := s.runner.hostSecret(s.setting, s.runner.ToolLogin.Keychain, name)
	if err != nil {
		return "", errors.New(base.T(s.language, turnKeys+"secret_unavailable"))
	}
	return value, nil
}

// hostSecret is the host's secret name: the server's environment's when it
// is set, else the members' stores' (the workspace's over the identity's);
// found is false for none.
func (r *Runner) hostSecret(s Setting, keychain config.Keychain, name string) (value string, found bool, err error) {
	if lookup := r.Inherited; lookup != nil {
		if value, _ := lookup(name); value != "" {
			return value, true, nil
		}
	}
	device := config.DeviceKey{MachineRoot: filepath.Dir(s.Data), Keychain: keychain}
	writes := base.NewSharedWrites(s.IdentityRoot, s.Workspace)
	for _, scope := range []config.Scope{config.IdentityScope, config.WorkspaceScope} {
		store, err := config.NewSecretStore(writes, scope, device)
		if err != nil {
			return "", false, err
		}
		stored, ok, err := store.Get(name)
		if err != nil {
			return "", false, err
		}
		if ok {
			value, found = stored, true
		}
	}
	return value, found, nil
}

func inferencePolicy(brain wire.ResolvedBrain) (string, host.Policy, string, string, error) {
	if brain.Kind == wire.ResolvedBrainKindJev {
		var endpoint string
		_ = json.Unmarshal(brain.Definition["base_url"], &endpoint)
		u, err := base.ParseURL(endpoint)
		if err != nil || u.Scheme() != "https" && u.Scheme() != "http" || u.Username() != "" || u.Password() != "" {
			return "", host.Policy{}, "", "", errors.New(base.T("en", turnKeys+"invalid_endpoint"))
		}
		suffix := strings.TrimRight(u.Path(), "/")
		return "jev", host.Policy{Provider: host.Jev, Origin: u.Origin(),
			Routes: []host.Route{{Method: "POST", Path: suffix + "/systemone"}}}, "TYPESAFE_API_KEY", suffix, nil
	}
	var model string
	_ = json.Unmarshal(brain.Definition["model_class"], &model)
	for _, spec := range []struct {
		name, origin, route, env, base string
		header                         host.Provider
	}{
		{"openai", "https://api.openai.com", "/v1/*", "OPENAI_API_KEY", "/v1", host.OpenAI},
		{"anthropic", "https://api.anthropic.com", "/v1/*", "ANTHROPIC_API_KEY", "", host.Anthropic},
		{"gemini", "https://generativelanguage.googleapis.com", "/v1beta/*", "GOOGLE_API_KEY", "", host.Gemini},
	} {
		if strings.Contains(strings.ToLower(model), spec.name) {
			return spec.name, host.Policy{Provider: spec.header, Origin: spec.origin,
				Routes: []host.Route{{Method: "GET", Path: spec.route}, {Method: "POST", Path: spec.route}}}, spec.env, spec.base, nil
		}
	}
	return "", host.Policy{}, "", "", nil
}

func (t *turns) prepare(shape *environment.Shape) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.work = shape.WorkMounts
	t.mounts = make(map[string]bool, len(shape.Mounts))
	for _, mount := range shape.Mounts {
		t.mounts[mount.Guest] = mount.Readonly
		if _, mentioned := t.work[mount.Guest]; !mentioned {
			t.work[mount.Guest] = false
		}
	}
	t.ready = true
}

func (t *turns) fail(name string) *host.CallError { return host.Refused(base.T(t.lang, turnKeys+name)) }

func (t *turns) call(ctx context.Context, call string, args jsontext.Value) (any, *host.CallError) {
	switch call {
	case "wait_instruction":
		var req wire.WaitInstructionArgumentsJson
		if wire.Read(args, &req) != nil {
			return nil, t.fail("turn_invalid")
		}
		return t.waitInstruction(ctx, req.TurnGrant)
	case "instruction_ack":
		var req wire.InstructionAckArgumentsJson
		if wire.Read(args, &req) != nil {
			return nil, t.fail("turn_invalid")
		}
		return t.ackInstruction(req)
	case "begin_turn":
		var req struct{ Tool, Cwd string }
		if json.Unmarshal(args, &req, json.MatchCaseInsensitiveNames(true)) != nil {
			return nil, t.fail("turn_invalid")
		}
		return t.begin(ctx, req.Tool, req.Cwd)
	case "end_turn":
		var req struct {
			Grant string `json:"turn_grant"`
		}
		if json.Unmarshal(args, &req) != nil {
			return nil, t.fail("turn_invalid")
		}
		return t.end(req.Grant)
	case "member":
		var req host.MemberRequest
		if json.Unmarshal(args, &req) != nil || req.Arguments == nil || t.broker == nil {
			return nil, t.fail("member_unavailable")
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		req.TurnGrant = t.grant
		if req.TurnGrant == "" {
			req.TurnGrant = t.broker.Activate()
			defer t.broker.Deactivate()
		}
		return t.broker.Execute(ctx, req), nil
	case "registered":
		return t.registeredCall(ctx, args)
	case "record":
		return t.record(args)
	case "evidence", "require_completion", "record_completed", "record_completion_missing":
		return t.ledger(call, args)
	case "save":
		// Claude Code's sessions stay on the machine of its login.
		if t.checkpoint != nil && t.command.Claude == nil {
			return t.saveOnRunner(ctx, args)
		}
		return t.conversation(call, args)
	case "resolve", "mark_unhealthy":
		return t.conversation(call, args)
	case "required_io":
		return t.requiredIO(args)
	case "decision_evaluated":
		var req map[string]any
		if json.Unmarshal(args, &req) != nil || objectField(req, "payload") == nil {
			return nil, t.recordError("host_record_invalid")
		}
		req["type"] = call
		t.transcript(req)
		return nil, nil
	case "acquire_inference":
		var req struct {
			Name string `json:"model_name"`
		}
		_ = json.Unmarshal(args, &req)
		if limit, found := t.limits[req.Name]; found && inferenceRates.acquire(ctx, req.Name, limit) {
			return nil, nil
		}
		return nil, t.fail("model_unavailable")
	default:
		return nil, host.Refused(base.T(t.lang, "app_api.errors.host_call_unsupported"))
	}
}

// credentialOutcomes applies the part of a guest's record batch that
// changes this device's login status. The execution layer owns transcripts.
func (t *turns) credentialOutcomes(args jsontext.Value) (any, *host.CallError) {
	var request struct {
		Entries []jsontext.Value `json:"entries"`
	}
	if err := wire.Read(args, &request); err != nil {
		return nil, t.fail("turn_invalid")
	}
	var changes []wire.CredentialEntry
	for _, raw := range request.Entries {
		var kind struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &kind); err != nil {
			return nil, t.fail("turn_invalid")
		}
		if kind.Type == "credential" {
			var entry wire.CredentialEntry
			if err := wire.Read(raw, &entry); err != nil || t.loans[entry.Tool] == nil && !t.runsClaude(entry.Tool) {
				return nil, t.fail("turn_invalid")
			}
			changes = append(changes, entry)
		}
	}
	for _, entry := range changes {
		if loan := t.loans[entry.Tool]; loan != nil {
			if _, err := loan.Outcome(entry.Failed); err != nil {
				return nil, t.fail("secret_unavailable")
			}
		} else if entry.Failed && t.loginRefused != nil {
			t.loginRefused()
		}
	}
	return nil, nil
}

// runsClaude is whether tool is Claude Code, in the environment of its own.
func (t *turns) runsClaude(tool string) bool {
	return tool == environment.ClaudeTool && t.command.Claude != nil
}

// lend gives the turn of tool the environment, and on another machine the
// files, that it works with the Hub's login. Claude Code gets nothing: the
// person still has to allow it on this machine, and it signs in by itself.
func (t *turns) lend(ctx context.Context, tool string) (env, files map[string]string, err error) {
	files = map[string]string{}
	loan := t.loans[tool]
	switch {
	case t.runsClaude(tool):
		found, _ := toollogin.Find(tool)
		if err = t.started.runner.ToolLogin.Allowed(t.machine, found, t.started.uses...); err != nil {
			err = errors.New(environment.Spoken(err, t.lang))
		}
		return map[string]string{}, files, err
	case t.checkpoint != nil:
		// A microVM on another machine mounts none of the loan's files: the
		// turn writes them there.
		return loan.BeginRemote(ctx, t.workspace, t.lang)
	}
	env, err = loan.Begin(ctx, t.workspace, t.lang)
	return env, files, err
}

func (t *turns) begin(ctx context.Context, tool, cwd string) (any, *host.CallError) {
	t.mu.Lock()
	for t.grant != "" && ctx.Err() == nil && t.ctx.Err() == nil {
		released := t.released
		t.mu.Unlock()
		select {
		case <-released:
		case <-ctx.Done():
		case <-t.ctx.Done():
		}
		t.mu.Lock()
	}
	defer t.mu.Unlock()
	if t.tools[tool] && t.runsClaude(tool) != (tool == environment.ClaudeTool || t.command.Claude != nil) {
		return nil, host.Refused(environment.Spoken(errClaudeAlone, t.lang))
	}
	if !t.ready || ctx.Err() != nil || t.ctx.Err() != nil || t.loans[tool] == nil && !t.runsClaude(tool) || t.broker == nil {
		return nil, t.fail("turn_invalid")
	}
	if !admits(t.work, cwd) {
		return nil, t.fail("turn_directory")
	}
	env, files, err := t.lend(ctx, tool)
	if err != nil {
		return nil, host.Refused(err.Error())
	}
	found, _ := toollogin.Find(tool)
	t.active.Store(&found)
	t.grant = t.broker.Activate()
	t.instructions = &inbox{tool: tool, offers: make(chan *instruction), done: make(chan struct{})}
	token := t.window.Guest().Token
	env["GUILDBOTICS_MEMBER_BROKER_TOKEN"] = token
	return map[string]any{
		"turn_grant": t.grant, "env": env, "cwd": cwd, "home": environment.GuestHome,
		"mounts": t.mounts, "turn_files": files,
		"member": map[string]string{"name": "guildbotics_member", "url": t.window.MCPURL(), "authorization": "Bearer " + token},
	}, nil
}

func (t *turns) end(grant string) (any, *host.CallError) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.grant == "" || t.grant != grant {
		return nil, t.fail("turn_invalid")
	}
	t.broker.Deactivate()
	t.instructions.stop()
	t.instructions = nil
	reason := ""
	if loan := t.loans[t.active.Swap(nil).Name]; loan != nil {
		reason = loan.End()
	}
	t.grant = ""
	close(t.released)
	t.released = make(chan struct{})
	return map[string]string{"refusal": reason}, nil
}

func admits(roots map[string]bool, cwd string) bool {
	if !strings.HasPrefix(cwd, "/") || strings.HasPrefix(cwd, "//") || strings.ContainsRune(cwd, 0) ||
		slices.Contains(strings.Split(cwd, "/"), "..") {
		return false
	}
	actual := path.Clean(cwd)
	best, permitted := "", false
	for root, work := range roots {
		if (actual == root || strings.HasPrefix(actual, strings.TrimSuffix(root, "/")+"/")) && len(root) > len(best) {
			best, permitted = root, work
		}
	}
	return permitted
}

type rateWindows struct {
	mu    sync.Mutex
	calls map[string][]time.Time
}

var inferenceRates = rateWindows{calls: map[string][]time.Time{}}

func (l *rateWindows) acquire(ctx context.Context, model string, limit int) bool {
	if limit <= 0 {
		return ctx.Err() == nil
	}
	for ctx.Err() == nil {
		l.mu.Lock()
		now := time.Now()
		queue := l.calls[model]
		first := 0
		for first < len(queue) && now.Sub(queue[first]) >= time.Minute {
			first++
		}
		queue = queue[first:]
		l.calls[model] = queue
		if len(queue) < limit {
			l.calls[model] = append(queue, now)
			l.mu.Unlock()
			return true
		}
		wait := queue[0].Add(time.Minute).Sub(now)
		l.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
	return false
}
