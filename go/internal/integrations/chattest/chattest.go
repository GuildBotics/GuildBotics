// Package chattest is a chat whose operations can fail or wait on demand,
// in front of a real one (the local chat), for the tests of the layers that
// read and post through integrations. Only tests import it.
package chattest

import (
	"context"
	"slices"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/integrations"
)

// Call is a read or a post the chat was asked for; the fields its
// operation does not take are empty.
type Call struct {
	Operation string // channel, thread, resolve or post
	Channel   string
	Thread    string
	Name      string
	Cursor    string
	Since     time.Time
	Limit     int
}

// Faults passes every operation to the chat it wraps, unless a failure is
// set for the operation and its subject, or the operation is held.
type Faults struct {
	integrations.ChatService

	mu      sync.Mutex
	errors  map[string]error
	calls   []Call
	held    string
	entered chan struct{}
	release chan struct{}
}

func New(inner integrations.ChatService) *Faults {
	return &Faults{ChatService: inner, errors: map[string]error{}}
}

// Fail makes operation fail with err for subject: the channel, the thread
// for "thread", the name for "resolve", and "" for "identity".
func (f *Faults) Fail(operation, subject string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errors[operation+":"+subject] = err
}

// Hold makes operation wait from now on: entered closes when one call
// waits, and release lets them all go on.
func (f *Faults) Hold(operation string) (entered <-chan struct{}, release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held, f.entered, f.release = operation, make(chan struct{}), make(chan struct{})
	return f.entered, sync.OnceFunc(func() { close(f.release) })
}

// Calls are the operations asked for so far, in order.
func (f *Faults) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// enter records call and is its failure; a held operation waits first.
func (f *Faults) enter(ctx context.Context, call Call, subject string) error {
	f.mu.Lock()
	entered, release := f.entered, f.release
	held := f.held == call.Operation
	f.mu.Unlock()
	if held {
		select {
		case <-entered:
		default:
			close(entered)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if call.Operation != "identity" && call.Operation != "reaction" {
		f.calls = append(f.calls, call)
	}
	return f.errors[call.Operation+":"+subject]
}

func (f *Faults) BotIdentity(ctx context.Context) (integrations.ChatIdentity, error) {
	if err := f.enter(ctx, Call{Operation: "identity"}, ""); err != nil {
		return integrations.ChatIdentity{}, err
	}
	return f.ChatService.BotIdentity(ctx)
}

func (f *Faults) ListChannelEvents(ctx context.Context, channel string, query integrations.ChannelEventsQuery) (integrations.ChatEventPage, error) {
	call := Call{Operation: "channel", Channel: channel, Cursor: query.Cursor, Since: query.Since, Limit: query.Limit}
	if err := f.enter(ctx, call, channel); err != nil {
		return integrations.ChatEventPage{}, err
	}
	return f.ChatService.ListChannelEvents(ctx, channel, query)
}

func (f *Faults) ListThreadEvents(ctx context.Context, channel, thread, cursor string, limit int) (integrations.ChatEventPage, error) {
	call := Call{Operation: "thread", Channel: channel, Thread: thread, Cursor: cursor, Limit: limit}
	if err := f.enter(ctx, call, thread); err != nil {
		return integrations.ChatEventPage{}, err
	}
	return f.ChatService.ListThreadEvents(ctx, channel, thread, cursor, limit)
}

func (f *Faults) ResolveChannelID(ctx context.Context, name string) (string, bool, error) {
	if err := f.enter(ctx, Call{Operation: "resolve", Name: name}, name); err != nil {
		return "", false, err
	}
	return f.ChatService.ResolveChannelID(ctx, name)
}

func (f *Faults) PostMessage(ctx context.Context, channel, text, thread string, options integrations.ChatPostOptions) (integrations.ChatPostResult, error) {
	if err := f.enter(ctx, Call{Operation: "post", Channel: channel}, channel); err != nil {
		return integrations.ChatPostResult{}, err
	}
	return f.ChatService.PostMessage(ctx, channel, text, thread, options)
}

func (f *Faults) AddReaction(ctx context.Context, channel, message string, reaction base.SemanticReaction) error {
	if err := f.enter(ctx, Call{Operation: "reaction"}, channel); err != nil {
		return err
	}
	return f.ChatService.AddReaction(ctx, channel, message, reaction)
}
