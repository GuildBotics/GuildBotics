package commands

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/server/ops/execution"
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
		if b.pending != nil {
			b.pending.ack(false)
			b.pending = nil
		}
	}
}

type instruction struct {
	message wire.WaitInstructionResultJson
	ack     func(bool)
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
	ack := make(chan bool, 1)
	i := &instruction{wire.WaitInstructionResultJson{ID: rand.Text(), Text: text}, func(delivered bool) { ack <- delivered }}
	select {
	case b.offers <- i:
	default:
		return false
	}
	select {
	case delivered := <-ack:
		return delivered
	case <-b.done:
		select {
		case delivered := <-ack:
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

func (t *turns) queuedInstruction(box *inbox) (*instruction, <-chan struct{}, error) {
	boundary := t.started.runner.Boundary
	if boundary == nil {
		return nil, nil, nil
	}
	batch, wake := boundary.NextInstruction(t.command.RunID, box.done)
	if len(batch) == 0 {
		return nil, wake, nil
	}
	key := batch[0].Work(t.workspace)
	raw, err := json.Marshal(batch)
	if err != nil {
		boundary.Instructions.Finish(key, t.command.RunID, batch, false)
		return nil, nil, err
	}
	message := wire.WaitInstructionResultJson{ID: rand.Text(), Text: "<chat_instructions>" + string(raw) + "</chat_instructions>"}
	ack := func(delivered bool) {
		if delivered {
			s := t.started.setting
			if err := s.AppendEvidence(observability.OpenRunStore(t.workspace), t.command.RunID, "instruction_delivered", execution.InstructionEvidence(batch)); err != nil {
				s.Log.Warn("cannot record instruction delivery", "error", err)
				// A failed write cannot undo provider acceptance. Only ordinary queued input retries.
				delivered = batch[0].Ack != nil || batch[0].Action == "pause"
			}
		}
		boundary.Instructions.Finish(key, t.command.RunID, batch, delivered)
	}
	return &instruction{message, ack}, nil, nil
}

func (t *turns) waitInstruction(ctx context.Context, grant string) (any, *host.CallError) {
	t.mu.Lock()
	b := t.instructions
	if b == nil || grant != t.grant || b.pending != nil {
		t.mu.Unlock()
		return nil, t.fail("turn_invalid")
	}
	t.mu.Unlock()
	if t.started.inputAccepted != nil {
		t.started.inputAccepted()
	}
	timeout := time.NewTimer(240 * time.Second)
	defer timeout.Stop()
	for {
		i, wake, err := t.queuedInstruction(b)
		if err != nil {
			return nil, t.fail("turn_invalid")
		}
		if i == nil {
			select {
			case <-wake:
				continue
			case i = <-b.offers:
			case <-ctx.Done():
			case <-t.ctx.Done():
			case <-b.done:
			case <-timeout.C:
			}
			if i == nil {
				return wire.WaitInstructionResultJson{}, nil
			}
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		if b != t.instructions || b.pending != nil || ctx.Err() != nil {
			i.ack(false)
			return nil, t.fail("turn_invalid")
		}
		b.pending = i
		return i.message, nil
	}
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
	i.ack(req.Delivered)
	return nil, nil
}

func (s Setting) AppendEvidence(store observability.RunStore, id, kind string, payload any) error {
	return base.NewSharedWrites(s.IdentityRoot, s.Workspace).Transaction(func(writer *base.Writer) error {
		record, err := store.Read(id)
		if err != nil {
			return err
		}
		if record == nil {
			return errors.New("run must start before evidence")
		}
		_, err = store.Append(writer, *record, map[string]any{"kind": "evidence", "evidence_type": kind, "payload": payload},
			base.FormatRFC3339(s.now().UTC()), observability.NewRedactor(nil))
		return err
	})
}

// Offer uses the ordered chat queue but limits delivery to the current turn.
func (r *Runner) Offer(ctx context.Context, root string, i execution.Instruction) (string, string, error) {
	id := r.Boundary.WorkHolder(i.Work(root))
	if id == "" {
		return "", "", nil
	}
	value, ok := liveTurns.Load(id)
	if !ok || ctx.Err() != nil {
		return "busy", "", nil
	}
	t := value.(*turns)
	t.mu.Lock()
	box := t.instructions
	t.mu.Unlock()
	if box == nil {
		return "busy", "", nil
	}
	q := &r.Boundary.Instructions
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	i.Expired = ctx.Done()
	i.TurnDone = box.done
	i.Ack = make(chan bool, 1)
	if err := q.Enqueue(root, []execution.Instruction{i}, func([]execution.Instruction) error { return ctx.Err() }); err != nil {
		if ctx.Err() != nil {
			return "busy", "", nil
		}
		return "", "", err
	}
	confirmed := func(delivered bool) (string, string, error) {
		if delivered {
			return "injected", id, nil
		}
		return "busy", "", nil
	}
	select {
	case delivered := <-i.Ack:
		return confirmed(delivered)
	case <-box.done:
	case <-ctx.Done():
	case <-t.ctx.Done():
	}
	if q.Withdraw(i) {
		return confirmed(false)
	}
	select {
	case delivered := <-i.Ack:
		return confirmed(delivered)
	default:
		return "offered", id, nil
	}
}
