package memberruns

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol/memberrun"
	"guildbotics/go/internal/server/ops/commands"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

const (
	// stopGrace is how long a stopped runner has to return the result.
	stopGrace = 60 * time.Second
	// interruptGrace is how long an interrupted entry has to reply before
	// its runner kills it, as the Hub's own microVMs allow.
	interruptGrace = 60 * time.Second
)

// ErrInterrupted is a run whose runner went away: its lease expired, or its
// connection ended, before it returned the result.
var ErrInterrupted = &commands.PlacementFailure{Code: commands.RunnerInterrupted, ErrorType: "InterruptedError",
	Say: commands.Said("cli.server.member_runner_interrupted"), Deferred: true}

// transferFailed is a failure to exchange the run's files with its runner,
// which the log keeps the cause of.
func transferFailed(log *slog.Logger, err error) error {
	log.Warn("member runner transfer failed", "error", err)
	return &vm.Failure{Key: "cli.server.member_runner_transfer_failed", Runtime: true}
}

// staging is the run whose mounts are staged for a runner: its workspace,
// member and work, and the Hub's data and package.
type staging struct {
	workspace, person, kind, identity string
	data, pkg                         string
}

// remote is the guest of a run placed on a runner: the entry runs in the
// runner's microVM, and the Hub's ports, the member window's processes and
// the session checkpoints go over the lease's relay.
type remote struct {
	hub     environment.Guest
	lease   *Lease
	key     string
	staging staging
	log     *slog.Logger

	requests chan checkpoint
	done     chan struct{}
	doneOnce sync.Once
}

func newRemote(hub environment.Guest, lease *Lease, s staging, log *slog.Logger) *remote {
	return &remote{hub: hub, lease: lease, key: lease.Slot(), staging: s, log: log,
		requests: make(chan checkpoint), done: make(chan struct{})}
}

// Machine is the Hub's own: its device's preflight decides what the run
// boots with.
func (g *remote) Machine() environment.Machine { return g.hub.Machine() }

// checkpoint is a request to save a tool's session from the runner's
// microVM, then persist; reply takes how it ended.
type checkpoint struct {
	tool, id string
	persist  func() (any, error)
	reply    chan checkpointResult
}

type checkpointResult struct {
	value any
	err   error
}

var errCheckpointInterrupted = errors.New("the runner session transfer was interrupted")

// Checkpoint saves session id of tool from the runner's microVM, once the
// run's relay takes it, then calls persist.
func (g *remote) Checkpoint(ctx context.Context, tool, id string, persist func() (any, error)) (any, error) {
	request := checkpoint{tool: tool, id: id, persist: persist, reply: make(chan checkpointResult, 1)}
	select {
	case g.requests <- request:
	case <-g.done:
		return nil, errCheckpointInterrupted
	case <-ctx.Done():
		return nil, errCheckpointInterrupted
	}
	select {
	case result := <-request.reply:
		return result.value, result.err
	case <-g.done:
		return nil, errCheckpointInterrupted
	}
}

// Run runs entry on the runner and has the member window's accepted
// writes settle before the runner is told the result was taken.
func (g *remote) Run(ctx context.Context, e environment.Entry) (wire.CommandReplyJson, error) {
	defer g.doneOnce.Do(func() { close(g.done) })
	settle := e.Settle
	if settle == nil {
		settle = func(reply wire.CommandReplyJson, err error) (wire.CommandReplyJson, error) { return reply, err }
	}
	var jobs *environment.GuestJobs
	if e.Processes != nil {
		var err error
		if jobs, err = e.Processes.Take(); err != nil {
			return settle(wire.CommandReplyJson{}, err)
		}
	}
	s := &settling{settle: settle}
	err := g.bridge(ctx, e, jobs, s)
	// No process runs once the relay is gone: those left are refused.
	if jobs != nil {
		for _, job := range jobs.Close() {
			job.Reply <- environment.GuestResult{Err: errClosed}
		}
		jobs.Done()
	}
	return s.finish(err)
}

var errClosed = &vm.Failure{Key: "capabilities.member_git.guest_closed"}

// settling settles the run's reply once: as soon as the runner returns
// it, or when the run ends without one.
type settling struct {
	settle  environment.Settle
	started bool
	done    chan struct{}
	reply   wire.CommandReplyJson
	err     error
}

// start settles reply and err meanwhile; done is closed once it has.
func (s *settling) start(reply wire.CommandReplyJson, err error) <-chan struct{} {
	s.started, s.done = true, make(chan struct{})
	go func() {
		defer close(s.done)
		s.reply, s.err = s.settle(reply, err)
	}()
	return s.done
}

// finish is the run's end: err when it failed, else the settled reply.
func (s *settling) finish(err error) (wire.CommandReplyJson, error) {
	if !s.started {
		return s.settle(wire.CommandReplyJson{}, err)
	}
	<-s.done
	if err != nil {
		return wire.CommandReplyJson{}, err
	}
	return s.reply, s.err
}

// bridge runs the run on the runner; the settled reply is s's when it
// returns no error.
func (g *remote) bridge(ctx context.Context, e environment.Entry, jobs *environment.GuestJobs, s *settling) error {
	revoke := context.AfterFunc(ctx, g.lease.Revoke)
	socket := g.lease.Socket()
	revoke()
	if socket == nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrInterrupted
	}
	run := filepath.Join(g.staging.data, "run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		_ = socket.CloseNow()
		return transferFailed(g.log, err)
	}
	staged, err := os.MkdirTemp(run, "member-stage-")
	if err != nil {
		_ = socket.CloseNow()
		return transferFailed(g.log, err)
	}
	defer os.RemoveAll(staged)
	mounts, outputs, err := stage(e, g.staging, staged)
	if err != nil {
		_ = socket.CloseNow()
		return transferFailed(g.log, err)
	}
	offer, err := g.offer(e, mounts, staged)
	if err != nil {
		_ = socket.CloseNow()
		return transferFailed(g.log, err)
	}
	relay := memberrun.NewRelay(context.Background(), e.LentPorts)
	incoming := make(chan []byte, 2)
	driving := make(chan struct{})
	go func() {
		defer close(driving)
		relay.Connect(socket, incoming)
	}()
	defer func() {
		relay.Stop()
		<-driving
	}()
	if relay.SendControl(offer) != nil {
		return ErrInterrupted
	}
	restored := &RestoredFiles{}
	b := &commandBridge{relay: relay, incoming: incoming, lease: g.lease, log: g.log,
		captures: &captures{lease: g.lease, outputs: outputs, restored: restored, requests: g.requests, log: g.log}}
	packet, err := b.run(ctx, e.Stop, jobs, s)
	if err != nil {
		return err
	}
	if err := g.acceptResult(packet, e, outputs, restored, relay); err != nil {
		return err
	}
	return ctx.Err()
}

// offer is the Start control of the run's plan, with its staged files.
func (g *remote) offer(e environment.Entry, mounts []memberrun.Mount, staged string) ([]byte, error) {
	network := e.Boot.Network
	env := make([][2]string, 0, len(e.Process.Env))
	for _, name := range slices.Sorted(maps.Keys(e.Process.Env)) {
		env = append(env, [2]string{name, e.Process.Env[name]})
	}
	plan := memberrun.Plan{WorkspaceKey: e.WorkspaceKey, Slots: e.Slots, LogicalCPUs: e.LogicalCPUs, ReadOnly: e.ReadOnly,
		Key: g.key, BuildCache: BuildCacheKey(g.staging.workspace, g.staging.person), Snapshot: g.lease.Snapshot(),
		MemoryMiB: e.Boot.MemoryMiB, CPUs: e.Boot.CPUs, Mounts: mounts, ConnectionPorts: slices.Clone(e.LentPorts),
		Domains: network.Domains, Unrestricted: network.Unrestricted, LocalNetwork: network.LocalNetwork,
		Nameservers: network.Nameservers, Cwd: e.Process.Cwd, Env: env, Request: jsontext.Value(e.Process.Stdin),
	}
	if e.Claude != nil {
		plan.Claude = &memberrun.Claude{Contract: e.Claude.Contract, Conversations: e.Claude.Conversations}
	}
	for _, list := range []*[]string{&plan.Domains, &plan.Nameservers} {
		if *list == nil {
			*list = []string{}
		}
	}
	if plan.ConnectionPorts == nil {
		plan.ConnectionPorts = []uint16{}
	}
	files, err := memberrun.Pack(staged)
	if err != nil {
		return nil, err
	}
	return memberrun.Encode(memberrun.Control{Kind: memberrun.ControlStart, Start: plan}, files)
}

// acceptResult takes the runner's result while the lease holds: its files
// go back to their places on the Hub, and the runner is told.
func (g *remote) acceptResult(packet []byte, e environment.Entry, outputs []output, restored *RestoredFiles, relay *memberrun.Relay) error {
	result, archive, err := finishResult(g.lease, g.log, packet)
	if err != nil {
		return err
	}
	if e.Usage != nil && result.Usage != nil {
		*e.Usage = *result.Usage
	}
	if len(archive) > 0 {
		received, err := os.MkdirTemp(filepath.Join(g.staging.data, "run"), "member-returned-")
		if err != nil {
			return transferFailed(g.log, err)
		}
		defer os.RemoveAll(received)
		if err := memberrun.Unpack(archive, received, memberrun.ReturnedLimit); err != nil {
			return transferFailed(g.log, err)
		}
		for _, out := range outputs {
			file := filepath.Join(received, itoa(uint64(out.index)))
			if _, err := os.Lstat(file); err == nil {
				if err := restored.restore(file, out.path, out.baseline); err != nil {
					return transferFailed(g.log, err)
				}
			}
		}
	}
	if size := result.ArtifactsUnsaved; size != nil && e.ArtifactsUnsaved != nil {
		e.ArtifactsUnsaved(environment.UnsavedArtifacts{Bytes: size.Bytes, Entries: size.Entries,
			MaxBytes: memberrun.ReturnedLimit, MaxEntries: memberrun.MaxArchiveEntries})
	}
	finished, err := memberrun.Encode(memberrun.Control{Kind: memberrun.ControlFinished}, nil)
	if err != nil {
		return transferFailed(g.log, err)
	}
	if relay.SendControl(finished) != nil {
		return ErrInterrupted
	}
	return nil
}

// finishResult is the result packet's reply and archive, while the lease still
// holds: an expired assignment returns nothing.
func finishResult(lease *Lease, log *slog.Logger, packet []byte) (memberrun.Finish, []byte, error) {
	if !lease.Admitted(lease.Runner(), lease.Claim().Lease) {
		return memberrun.Finish{}, nil, ErrInterrupted
	}
	control, archive, err := memberrun.Decode(packet)
	if err != nil {
		return memberrun.Finish{}, nil, runnerDecodeFailure("member result", err)
	}
	if control.Kind != memberrun.ControlFinish {
		return memberrun.Finish{}, nil, transferFailed(log, errors.New("unexpected member result"))
	}
	reply := control.Finish.Reply
	if len(archive) == 0 && reply.Failure == nil {
		return memberrun.Finish{}, nil, transferFailed(log, errors.New("missing member run archive"))
	}
	return control.Finish, archive, nil
}

// replyOf is the command's reply, or how it failed on the runner.
func replyOf(log *slog.Logger, finished memberrun.Finish) (wire.CommandReplyJson, error) {
	reply := finished.Reply
	if failure := reply.Failure; failure != nil {
		return wire.CommandReplyJson{}, vm.WithBootLogs(remoteFailure(*failure), finished.BootLogs)
	}
	var out wire.CommandReplyJson
	if err := wire.Read(reply.Reply, &out); err != nil {
		return wire.CommandReplyJson{}, runnerDecodeFailure("command guest reply", err)
	}
	return out, nil
}

func runnerDecodeFailure(source string, err error) error {
	return &vm.Failure{Key: base.ResponseDecodeKey, Runtime: true,
		Params: []string{"source", "runner " + source, "reason", base.DecodeReason("", err)}}
}

// remoteFailure is the runner's failure as the person reads it: the
// command's own, or the runtime's.
func remoteFailure(failure memberrun.RemoteFailure) error {
	errorType := "CommandError"
	if failure.Runtime {
		errorType = "AgentRuntimeError"
	}
	text := failure.Text
	return &commands.PlacementFailure{RemoteExecution: true, ErrorType: errorType, Say: func(string) string { return text }}
}

// captures are the run's session checkpoints: each request saves a tool's
// session files from the runner into their place on the Hub.
type captures struct {
	lease    *Lease
	outputs  []output
	restored *RestoredFiles
	requests <-chan checkpoint
	log      *slog.Logger
}

// output is the session mount of tool, if the run has one.
func (c *captures) output(tool string) (*output, bool) {
	for i := range c.outputs {
		if out := &c.outputs[i]; out.session && out.tool == tool {
			return out, true
		}
	}
	return nil, false
}

var (
	errSessionUnsaved      = commands.CallRefused{Key: "host_runner_session_unsaved"}
	errAssignmentExpired   = commands.CallRefused{Key: "host_runner_assignment_expired"}
	errSessionMountMissing = commands.CallRefused{Key: "host_runner_session_mount_missing"}
)

// store puts archive's session files in out's place while the lease holds.
func (c *captures) store(out *output, archive []byte) error {
	claim := c.lease.Claim()
	err := func() error {
		received, err := os.MkdirTemp(filepath.Dir(out.baseline), ".member-session-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(received)
		if err := memberrun.Unpack(archive, received, memberrun.ReturnedLimit); err != nil {
			return err
		}
		if !c.lease.Admitted(c.lease.Runner(), claim.Lease) {
			return errors.New("member assignment expired")
		}
		return c.restored.restore(received, out.path, out.baseline)
	}()
	if err != nil {
		c.log.Warn("cannot store member session", "error", err)
		return errSessionUnsaved
	}
	if !c.lease.Admitted(c.lease.Runner(), claim.Lease) {
		return errAssignmentExpired
	}
	return nil
}

// commandBridge relays a run's member processes and session captures to
// its runner until the runner returns the run's result (Finish), and on
// until the member window has settled the writes it accepted: the runner's
// microVM runs their processes until the Hub acknowledges the result.
type commandBridge struct {
	relay    *memberrun.Relay
	incoming <-chan []byte
	lease    *Lease
	captures *captures
	log      *slog.Logger
}

type pendingKind int

const (
	pendingNone pendingKind = iota
	pendingProcess
	pendingSession
)

func (b *commandBridge) send(control memberrun.Control, payload []byte) error {
	packet, err := memberrun.Encode(control, payload)
	if err != nil {
		return transferFailed(b.log, err)
	}
	if b.relay.SendControl(packet) != nil {
		return ErrInterrupted
	}
	return nil
}

// RunCommands is the Hub's side of a run's relay without a lease or session
// checkpoints, as the runner's worker meets it: it relays the processes
// jobs brings to the runner, interrupts and stops the run as stop says, and
// returns the runner's result packet once settle has taken its reply.
func RunCommands(ctx context.Context, relay *memberrun.Relay, incoming <-chan []byte, stop vm.Stop,
	jobs *environment.GuestJobs, settle environment.Settle, log *slog.Logger) ([]byte, error) {
	b := &commandBridge{relay: relay, incoming: incoming, log: log}
	return b.run(ctx, stop, jobs, &settling{settle: settle})
}

// run is the result packet, once s has settled its reply.
func (b *commandBridge) run(ctx context.Context, stop vm.Stop, jobs *environment.GuestJobs, s *settling) ([]byte, error) {
	var expired <-chan struct{}
	if b.lease != nil {
		expired = b.lease.Expired()
	}
	var jobsIn <-chan environment.GuestJob
	if jobs != nil {
		jobsIn = jobs.Jobs()
	}
	var requests <-chan checkpoint
	if b.captures != nil {
		requests = b.captures.requests
	}
	cancelled := mergeDone(ctx.Done(), stop.Cancelled)
	interrupted := stop.Interrupted
	pending := pendingNone
	var job environment.GuestJob
	var session checkpoint
	var sessionOut *output
	var finished []byte
	var settledIn <-chan struct{}
	var stopping, interrupting <-chan time.Time
	stoppingSet, interruptingSet := false, false
	for {
		idle := pending == pendingNone && !stoppingSet
		var takeJob <-chan environment.GuestJob
		var takeRequest <-chan checkpoint
		if idle {
			takeJob = jobsIn
			if finished == nil {
				takeRequest = requests
			}
		}
		var interrupt <-chan struct{}
		if !interruptingSet && !stoppingSet && finished == nil {
			interrupt = interrupted
		}
		var cancel <-chan struct{}
		if !stoppingSet {
			cancel = cancelled
		}
		var interruptDue <-chan time.Time
		if !stoppingSet && finished == nil {
			interruptDue = interrupting
		}
		select {
		case <-expired:
			return nil, ErrInterrupted
		case <-cancel:
			// A cancelled run waits for no write: its result is taken as
			// it came.
			if finished != nil {
				return finished, nil
			}
			if err := b.send(memberrun.Control{Kind: memberrun.ControlStop}, nil); err != nil {
				return nil, err
			}
			stoppingSet, stopping = true, time.After(stopGrace)
		case <-interrupt:
			if err := b.send(memberrun.Control{Kind: memberrun.ControlInterrupt}, nil); err != nil {
				return nil, err
			}
			interruptingSet, interrupting = true, time.After(interruptGrace+stopGrace)
		case <-interruptDue:
			if err := b.send(memberrun.Control{Kind: memberrun.ControlStop}, nil); err != nil {
				return nil, err
			}
			stoppingSet, stopping = true, time.After(stopGrace)
		case <-settledIn:
			return finished, nil
		case next := <-takeJob:
			p := next.Process
			env := make([][2]string, 0, len(p.Env))
			for _, name := range slices.Sorted(maps.Keys(p.Env)) {
				env = append(env, [2]string{name, p.Env[name]})
			}
			timeout := max(time.Until(next.Deadline), 0)
			control := memberrun.Control{Kind: memberrun.ControlRun, Run: memberrun.Run{Argv: p.Argv, Cwd: p.Cwd,
				Environment: env, Limit: uint64(max(p.Limit, 0)), TimeoutMS: uint64(timeout / time.Millisecond)}}
			if err := b.send(control, p.Stdin); err != nil {
				next.Reply <- environment.GuestResult{Err: errClosed}
				return nil, err
			}
			pending, job = pendingProcess, next
		case request := <-takeRequest:
			out, ok := b.captures.output(request.tool)
			if !ok {
				request.reply <- checkpointResult{err: errSessionMountMissing}
				continue
			}
			control := memberrun.Control{Kind: memberrun.ControlCaptureSession, CaptureSession: memberrun.CaptureSession{
				Index: uint64(out.index), ID: request.id, Patterns: out.patterns}}
			if err := b.send(control, nil); err != nil {
				request.reply <- checkpointResult{err: errCheckpointInterrupted}
				return nil, err
			}
			pending, session, sessionOut = pendingSession, request, out
		case packet, open := <-b.incoming:
			if !open {
				return nil, ErrInterrupted
			}
			control, payload, err := memberrun.Decode(packet)
			if err != nil {
				return nil, runnerDecodeFailure("member relay", err)
			}
			switch {
			case control.Kind == memberrun.ControlFinish:
				if finished != nil {
					return nil, transferFailed(b.log, errors.New("repeated member result"))
				}
				finished = packet
				settledIn = s.start(replyOf(b.log, control.Finish))
			case control.Kind == memberrun.ControlSessionCaptured:
				if pending != pendingSession {
					return nil, transferFailed(b.log, errors.New("unsolicited session capture"))
				}
				pending = pendingNone
				var result checkpointResult
				if len(payload) > 0 {
					if result.err = b.captures.store(sessionOut, payload); result.err == nil {
						result.value, result.err = session.persist()
					}
				}
				session.reply <- result
			default:
				if pending != pendingProcess {
					return nil, transferFailed(b.log, errors.New("unsolicited member process result"))
				}
				pending = pendingNone
				switch {
				case control.Kind == memberrun.ControlOutput && uint64(len(payload)) <= uint64(max(job.Process.Limit, 0))*2 &&
					control.Output.StdoutLen <= uint64(len(payload)):
					n := control.Output.StdoutLen
					job.Reply <- environment.GuestResult{Output: vm.Output{Code: int(control.Output.Code),
						Stdout: slices.Clone(payload[:n]), Stderr: slices.Clone(payload[n:])}}
				case control.Kind == memberrun.ControlError && len(payload) == 0:
					job.Reply <- environment.GuestResult{Err: processFailure(control.Error)}
				default:
					job.Reply <- environment.GuestResult{Err: errClosed}
					return nil, transferFailed(b.log, errors.New("invalid member process result"))
				}
			}
		case <-stopping:
			return nil, context.Canceled
		}
	}
}

// processFailure is how a member process failed on the runner.
func processFailure(failure memberrun.RemoteFailure) error {
	return &remoteProcessError{failure}
}

type remoteProcessError struct{ failure memberrun.RemoteFailure }

func (e *remoteProcessError) Error() string { return e.failure.Text }

// mergeDone is closed once either channel is (a nil one never is).
func mergeDone(a, b <-chan struct{}) <-chan struct{} {
	if b == nil {
		return a
	}
	if a == nil {
		return b
	}
	merged := make(chan struct{})
	go func() {
		select {
		case <-a:
		case <-b:
		}
		close(merged)
	}()
	return merged
}

// output is a host place the run's result writes back to: the files the
// runner returns as index. A session file or directory has the immutable
// staged copy it was given as baseline; a session directory names its tool
// and the session paths of the files it keeps.
type output struct {
	index    int
	path     string
	baseline string
	session  bool
	tool     string
	patterns []string
}

// tool is a provisioned AI CLI as staging reads it.
type tool struct {
	Name      string `json:"name"`
	Provision struct {
		StateRoot    string   `json:"state_root"`
		Persisted    []string `json:"persisted"`
		SessionPaths []string `json:"session_paths"`
	} `json:"provision"`
}

func toolCatalog(pkg string) ([]tool, error) {
	data, err := os.ReadFile(filepath.Join(pkg, "templates", "environment", "cli_provision.json"))
	if err != nil {
		return nil, err
	}
	var tools []tool
	if err := json.Unmarshal(data, &tools); err != nil {
		return nil, err
	}
	return tools, nil
}

// persisted is the tool whose persisted state guest is, whether that is a
// directory, and the tool's session paths.
func persisted(catalog []tool, guest string) (string, bool, []string, bool) {
	for _, t := range catalog {
		for _, entry := range t.Provision.Persisted {
			if guest == environment.GuestHome+"/"+t.Provision.StateRoot+"/"+strings.TrimRight(entry, "/") {
				return t.Name, strings.HasSuffix(entry, "/"), t.Provision.SessionPaths, true
			}
		}
	}
	return "", false, nil, false
}

var errUnexpectedMount = errors.New("unexpected Hub mount for a member run")

// stage classifies the microVM's mounts for the runner, copying into root
// (one directory per mount, by index) only what another machine may be
// given: the read-only inputs the configuration and inspections share,
// the selected sessions of the tools, and the stand-ins of a tool's state.
// The runner keeps the clones and the build cache on its own disks; the
// working directory comes back as the run's artifacts. Any other mount of
// the Hub is refused.
func stage(e environment.Entry, s staging, root string) ([]memberrun.Mount, []output, error) {
	cloneRoot, err := environment.GuestPath(filepath.Join(s.workspace, ".guildbotics", "local", "clones", s.person))
	if err != nil {
		return nil, nil, err
	}
	catalog, err := toolCatalog(s.pkg)
	if err != nil {
		return nil, nil, err
	}
	var mounts []memberrun.Mount
	var outputs []output
	next := len(e.Boot.Mounts)
	for index, m := range e.Boot.Mounts {
		source := func() (string, error) {
			if m.Host == "" {
				return "", errors.New("member mount has no source")
			}
			return m.Host, nil
		}
		staged := filepath.Join(root, itoa(uint64(index)))
		generated := []memberrun.Generated{}
		var class memberrun.Source
		tool, directory, patterns, isPersisted := persisted(catalog, m.Guest)
		switch {
		case m.Guest == environment.CodeRoot:
			class = memberrun.SourceCode
		case m.Guest == cloneRoot:
			class = memberrun.SourceCheckout
		case m.Guest == environment.GoCacheDir:
			class = memberrun.SourceBuildCache
		case m.Guest == e.Process.Cwd && m.Host == "":
			class = memberrun.SourcePrivate
		case m.Guest == e.Process.Cwd:
			path, err := source()
			if err != nil {
				return nil, nil, err
			}
			outputs = append(outputs, output{index: index, path: path})
			class = memberrun.SourceArtifacts
		case m.Readonly && slices.Contains(e.Shareable, m.Guest):
			path, err := source()
			if err == nil {
				err = memberrun.Copy(path, staged)
			}
			if err != nil {
				return nil, nil, err
			}
			class = memberrun.SourceReadOnly
		case isPersisted:
			path, err := source()
			if err != nil {
				return nil, nil, err
			}
			out := output{index: index, path: path, baseline: staged}
			if directory {
				out.session, out.tool, out.patterns = true, tool, patterns
				id, found, err := commands.ProviderSessionID(s.workspace, s.person, tool, s.kind, s.identity)
				if err != nil {
					return nil, nil, err
				}
				if err := os.Mkdir(staged, 0o700); err != nil {
					return nil, nil, err
				}
				if found {
					if _, err := memberrun.CopySession(path, staged, patterns, id); err != nil {
						return nil, nil, err
					}
				}
				class = memberrun.SourceSessionDir
			} else {
				if err := memberrun.Copy(path, staged); err != nil {
					return nil, nil, err
				}
				class = memberrun.SourceSessionFile
			}
			outputs = append(outputs, out)
		default:
			t, ok := standIn(catalog, e.LentMounts, m.Guest)
			if !ok {
				return nil, nil, errUnexpectedMount
			}
			path, err := source()
			if err == nil {
				err = memberrun.Copy(path, staged)
			}
			if err != nil {
				return nil, nil, err
			}
			for _, leaf := range t.Provision.Persisted {
				if e.ReadOnly || strings.ContainsAny(leaf, `/\`) || slices.Contains(e.LentMounts, m.Guest+"/"+leaf) {
					continue
				}
				generated = append(generated, memberrun.Generated{Leaf: leaf, Index: uint64(next)})
				outputs = append(outputs, output{index: next,
					path:     filepath.Join(s.data, "agent_environment", t.Name, t.Provision.StateRoot, leaf),
					baseline: filepath.Join(root, itoa(uint64(next)))})
				next++
			}
			class = memberrun.SourceStandIn
		}
		var quota *uint32
		if m.QuotaMiB != 0 {
			q := m.QuotaMiB
			quota = &q
		}
		mounts = append(mounts, memberrun.Mount{At: m.Guest, Source: class, QuotaMiB: quota, Generated: generated})
	}
	return mounts, outputs, nil
}

// standIn is the tool whose state root guest is, when the session lends
// it: a stand-in of the tool's login.
func standIn(catalog []tool, lent []string, guest string) (tool, bool) {
	if !slices.Contains(lent, guest) {
		return tool{}, false
	}
	for _, t := range catalog {
		if t.Provision.StateRoot != "" && guest == environment.GuestHome+"/"+t.Provision.StateRoot {
			return t, true
		}
	}
	return tool{}, false
}

// RestoredFiles are the files this run's results changed: a change
// accepted in this run supersedes the immutable staged baseline.
type RestoredFiles struct{ digests map[string][32]byte }

// expected is the digest the place of baseline's file should have now:
// the last one this run wrote, or the baseline's own; none when the
// baseline has no such file.
func (r *RestoredFiles) expected(baseline string) (*[32]byte, error) {
	if digest, ok := r.digests[baseline]; ok {
		return &digest, nil
	}
	file, err := os.Open(baseline)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	digest, err := fileDigest(file)
	return &digest, err
}

// restore writes source (a file or directory) at target, without
// following links on the way. With a baseline (the staged copy), a file
// is written only where the target still holds what the run was given, or
// what it last wrote: another run's newer write stays.
func (r *RestoredFiles) restore(source, target, baseline string) error {
	parent, err := base.OpenHostDirectory(filepath.Dir(target), true)
	if err != nil {
		return err
	}
	defer parent.Close()
	return r.restoreEntry(source, parent, filepath.Base(target), baseline)
}

func (r *RestoredFiles) restoreEntry(source string, dir *base.Dir, name, baseline string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		if err := dir.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		child, err := dir.OpenDir(name)
		if err != nil {
			return err
		}
		defer child.Close()
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			original := ""
			if baseline != "" {
				original = filepath.Join(baseline, entry.Name())
			}
			if err := r.restoreEntry(filepath.Join(source, entry.Name()), child, entry.Name(), original); err != nil {
				return err
			}
		}
		return nil
	case !info.Mode().IsRegular():
		return nil
	}
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	var digest [32]byte
	if baseline != "" {
		if digest, err = fileDigest(file); err != nil {
			return err
		}
		current, err := dir.OpenRegular(name)
		switch {
		case err == nil:
			now, err := fileDigest(current)
			_ = current.Close()
			if err != nil {
				return err
			}
			expected, err := r.expected(baseline)
			if err != nil {
				return err
			}
			if now == digest || expected == nil || *expected != now {
				return nil
			}
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}
	temp := ".member-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	out, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, file)
	if err == nil {
		err = out.Sync()
	}
	if closed := out.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = dir.Rename(temp, name)
	}
	if err != nil {
		_ = dir.Remove(temp)
		return err
	}
	if baseline != "" {
		if r.digests == nil {
			r.digests = map[string][32]byte{}
		}
		r.digests[baseline] = digest
	}
	return nil
}

func fileDigest(file *os.File) ([32]byte, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return [32]byte{}, err
	}
	return [32]byte(hash.Sum(nil)), nil
}
