package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/wire"
)

// Invocation is who and what a command's member requests act for. The host
// decides it; the guest never chooses its person or workspace.
type Invocation struct {
	RegisteredFor func(string) (bool, error) `json:"-"`
	Script        bool                       `json:"-"`

	ParticipantLabels map[string]string  `json:"-"`
	ChatSubject       *wire.ChatSubject  `json:"chat_subject"`
	Repair            bool               `json:"repair"`
	PersonID          string             `json:"person_id"`
	RunID             string             `json:"run_id"`
	TraceID           string             `json:"trace_id"`
	WorkKind          string             `json:"work_kind"`
	WorkIdentity      string             `json:"work_identity"`
	Cwd               string             `json:"cwd"`
	Access            wire.CommandAccess `json:"access"`
}

// MemberRequest is a guest's member request. Decode it with unknown members
// rejected.
type MemberRequest struct {
	Script    bool     `json:"-"` // Set only by the host outside an AI turn.
	Arguments []string `json:"arguments"`
	Stdin     string   `json:"stdin,omitzero"`
	TurnGrant string   `json:"turn_grant"`
}

// MemberResult is how a member request ended.
type MemberResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

// Handler answers a member request in this process. Its context is not
// cancelled when the request is: an accepted operation runs to its end.
type Handler func(ctx context.Context, arguments []string, stdin string, invocation Invocation) MemberResult

const (
	brokerKeys = "intelligences.agent_environment.broker."
	// memberTimeout is how long a request waits for its answer.
	memberTimeout = 300 * time.Second
	stdinLimit    = 2 << 20
	outputLimit   = 10 << 20
)

// refused is a request the broker turns down, said in English as every
// member command answer is.
func refused(name string) MemberResult {
	return MemberResult{ExitCode: 2, Stderr: base.T("en", brokerKeys+name)}
}

// Broker runs a command's member requests one at a time, in this process
// through a Handler or through the member CLI.
type Broker struct {
	handler    Handler
	tracker    *sync.WaitGroup
	program    string
	env        []string
	invocation Invocation
	timeout    time.Duration

	mu     sync.Mutex
	active string // the turn grant; "" when none

	serial chan struct{} // holds a token while an operation runs
	closed context.Context
	close  context.CancelFunc
}

// NewBroker runs member requests as program's `member` command, in the
// invocation's directory, with env and the invocation added to it. It
// refuses new operations from when interrupted is done.
func NewBroker(interrupted context.Context, program string, env []string, invocation Invocation) *Broker {
	b := &Broker{program: program, env: env, invocation: invocation, timeout: memberTimeout,
		serial: make(chan struct{}, 1)}
	b.closed, b.close = context.WithCancel(interrupted)
	return b
}

// NewNativeBroker runs member requests through handler. An operation that
// outlives its request's wait runs on in tracker, when given.
func NewNativeBroker(interrupted context.Context, invocation Invocation, handler Handler, tracker *sync.WaitGroup) *Broker {
	b := NewBroker(interrupted, "", nil, invocation)
	b.handler, b.tracker = handler, tracker
	return b
}

// Close refuses new operations; the one running goes on.
func (b *Broker) Close() { b.close() }

// Settle closes the broker and waits for the operation running to end.
func (b *Broker) Settle() {
	b.Close()
	b.serial <- struct{}{}
	<-b.serial
}

// Activate lends a new turn grant, which ends the one before it.
func (b *Broker) Activate() string {
	grant := make([]byte, 16)
	_, _ = rand.Read(grant)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active = hex.EncodeToString(grant)
	return b.active
}

// Deactivate ends the turn grant.
func (b *Broker) Deactivate() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active = ""
}

func (b *Broker) granted(grant string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active != "" && b.active == grant
}

// Execute runs request after the operations before it. A request given up
// while it waits for them never runs.
func (b *Broker) Execute(ctx context.Context, request MemberRequest) MemberResult {
	select {
	case b.serial <- struct{}{}:
	case <-ctx.Done():
		return refused("cancelled")
	}
	release := func() { <-b.serial }
	switch {
	case b.closed.Err() != nil:
		release()
		return refused("closed")
	case !b.granted(request.TurnGrant):
		release()
		return refused("grant_invalid")
	case len(request.Stdin) > stdinLimit:
		release()
		return refused("stdin_too_large")
	}
	if reason := rejection(request.Arguments, b.invocation.PersonID); reason != "" {
		release()
		return refused(reason)
	}
	if b.handler != nil {
		return b.native(ctx, request, release)
	}
	defer release()
	return b.run(ctx, request)
}

// native waits for the handler's answer up to the timeout. The operation
// keeps the serial slot until it ends, past the wait, so a later request
// never overlaps its writes.
func (b *Broker) native(ctx context.Context, request MemberRequest, release func()) MemberResult {
	answer := make(chan MemberResult, 1)
	operation := func() {
		defer release()
		defer func() {
			if recover() != nil {
				answer <- refused("worker_failed")
			}
		}()
		invocation := b.invocation
		invocation.Script = request.Script
		answer <- b.handler(context.WithoutCancel(ctx), request.Arguments, request.Stdin, invocation)
	}
	if b.tracker != nil {
		b.tracker.Go(operation)
	} else {
		go operation()
	}
	timer := time.NewTimer(b.timeout)
	defer timer.Stop()
	select {
	case result := <-answer:
		return result
	case <-timer.C:
		return MemberResult{ExitCode: 124, Stderr: base.T("en", brokerKeys+"timed_out")}
	case <-ctx.Done():
		return refused("cancelled")
	}
}

// boundedOutput keeps a stream up to outputLimit, and stops the command
// past it.
type boundedOutput struct {
	kept bytes.Buffer
	over bool
	stop context.CancelFunc
}

func (o *boundedOutput) Write(p []byte) (int, error) {
	if o.kept.Len()+len(p) > outputLimit {
		o.over = true
		o.stop()
		return 0, errors.New("member CLI output is too large")
	}
	return o.kept.Write(p)
}

// run runs the member CLI. A timeout or a cancelled request kills it.
func (b *Broker) run(ctx context.Context, request MemberRequest) MemberResult {
	invocation, err := base.EncodeJSON(b.invocation)
	if err != nil {
		return refused("cli_failed")
	}
	limited, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()
	env := append(b.env[:len(b.env):len(b.env)],
		"GUILDBOTICS_RUN_ID="+b.invocation.RunID,
		"GUILDBOTICS_TRACE_ID="+b.invocation.TraceID,
		"GUILDBOTICS_WORK_KIND="+b.invocation.WorkKind,
		"GUILDBOTICS_WORK_IDENTITY="+b.invocation.WorkIdentity,
		"GUILDBOTICS_MEMBER_INVOCATION="+string(invocation))
	cmd := base.Command(limited, b.program, append([]string{"member"}, request.Arguments...), env, b.invocation.Cwd)
	stdout := &boundedOutput{stop: cancel}
	stderr := &boundedOutput{stop: cancel}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(request.Stdin), stdout, stderr
	// A process the kill leaves holding the pipes does not hold the answer.
	cmd.WaitDelay = time.Second
	_ = cmd.Run()
	switch {
	case stdout.over || stderr.over:
		return refused("output_too_large")
	case cmd.ProcessState != nil && cmd.ProcessState.Exited():
	case ctx.Err() != nil:
		return refused("cancelled")
	case limited.Err() != nil:
		return refused("cli_timed_out")
	case cmd.ProcessState == nil:
		return refused("cli_failed")
	}
	return MemberResult{ExitCode: cmd.ProcessState.ExitCode(),
		Stdout: base.UTF8Lossy(stdout.kept.Bytes()), Stderr: base.UTF8Lossy(stderr.kept.Bytes())}
}

// rejection is the locale key name of why the guest may not run arguments
// as person, or "".
func rejection(arguments []string, person string) string {
	if len(arguments) == 0 {
		return "arguments_empty"
	}
	size := 0
	for _, argument := range arguments {
		size += len(argument)
	}
	if len(arguments) > 128 || size > 64<<10 {
		return "arguments_too_large"
	}
	for _, argument := range arguments {
		if strings.ContainsRune(argument, 0) {
			return "arguments_nul"
		}
	}
	for _, argument := range arguments {
		if argument == "--workspace" || strings.HasPrefix(argument, "--workspace=") {
			return "workspace_override"
		}
	}
	var people []string
	for i := 0; i < len(arguments); i++ {
		if arguments[i] == "--person" {
			i++
			if i == len(arguments) {
				return "person_value_missing"
			}
			people = append(people, arguments[i])
		} else if value, ok := strings.CutPrefix(arguments[i], "--person="); ok {
			people = append(people, value)
		}
	}
	for _, named := range people {
		if named != person {
			return "other_person"
		}
	}
	if len(people) == 0 && !(len(arguments) == 1 && arguments[0] == "help") {
		return "person_missing"
	}
	return ""
}
