package commands

import (
	"context"
	"crypto/rand"
	"sync"
	"time"

	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/wire"
)

var liveTurns sync.Map // run ID -> *turns

// Each grant has its own rendezvous. Nothing queues for a later turn.
type inbox struct {
	tool    string
	offers  chan *instruction
	done    chan struct{}
	pending *instruction
}

func (b *inbox) stop() {
	select {
	case <-b.done:
	default:
		close(b.done)
	}
}

type instruction struct {
	message wire.WaitInstructionResultJson
	ack     chan bool
}

// Steer delivers text only to a waiting guest and waits for provider acceptance.
func Steer(ctx context.Context, runID, text string) bool {
	value, ok := liveTurns.Load(runID)
	if !ok || text == "" || ctx.Err() != nil {
		return false
	}
	t := value.(*turns)
	t.mu.Lock()
	b := t.instructions
	t.mu.Unlock()
	if b == nil {
		return false
	}
	i := &instruction{wire.WaitInstructionResultJson{ID: rand.Text(), Text: text}, make(chan bool, 1)}
	select {
	case b.offers <- i:
	default:
		return false
	}
	select {
	case delivered := <-i.ack:
		return delivered
	case <-b.done:
		select {
		case delivered := <-i.ack:
			return delivered
		default:
			return false
		}
	case <-t.ctx.Done():
		return false
	case <-ctx.Done():
		return false
	}
}

func (t *turns) waitInstruction(ctx context.Context, grant string) (any, *host.CallError) {
	t.mu.Lock()
	b := t.instructions
	if b == nil || grant != t.grant || b.pending != nil {
		t.mu.Unlock()
		return nil, t.fail("turn_invalid")
	}
	t.mu.Unlock()
	select {
	case i := <-b.offers:
		t.mu.Lock()
		defer t.mu.Unlock()
		if b != t.instructions || b.pending != nil {
			i.ack <- false
			return nil, t.fail("turn_invalid")
		}
		b.pending = i
		return i.message, nil
	case <-ctx.Done():
	case <-t.ctx.Done():
	case <-b.done:
	case <-time.After(240 * time.Second):
	}
	return wire.WaitInstructionResultJson{}, nil
}

func (t *turns) ackInstruction(req wire.InstructionAckArgumentsJson) (any, *host.CallError) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.instructions
	if b == nil || req.TurnGrant != t.grant || b.pending == nil || req.ID != b.pending.message.ID {
		return nil, t.fail("turn_invalid")
	}
	i := b.pending
	b.pending = nil
	if req.Delivered {
		t.transcript(map[string]any{"type": "io", "io_type": "cli_agent.request", "payload": map[string]any{
			"prompt": i.message.Text, "cli_agent": b.tool, "person_id": t.command.PersonID,
		}})
	}
	i.ack <- req.Delivered
	return nil, nil
}
