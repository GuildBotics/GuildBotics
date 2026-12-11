package member

import (
	"path/filepath"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	capability "guildbotics/go/internal/member"
)

// ReceiverHeartbeat records how current a chat receiver is, independently
// of the shared pending queue and its processed cursor.
type ReceiverHeartbeat struct {
	root  string
	mu    sync.Mutex
	saved map[string]beat
}

type beat struct {
	state string
	when  time.Time
}

func NewReceiverHeartbeat(workspace string) *ReceiverHeartbeat {
	return &ReceiverHeartbeat{root: filepath.Join(workspace, ".guildbotics", "local", "chat-receivers"), saved: map[string]beat{}}
}

func (h *ReceiverHeartbeat) path(service, person, channel string) string {
	return filepath.Join(h.root, receiverKey(service, person, channel)+".json")
}

func (h *ReceiverHeartbeat) State(service, person, channel string, when time.Time) string {
	record, err := readLocalRecord(h.path(service, person, channel))
	stamp, ok := record["checked_at"].(float64)
	state := textAt(record, "state")
	age := float64(when.UnixMilli())/1000 - stamp
	if err == nil && ok && age >= 0 && age <= 15 && (state == "ready" || state == "catching_up") {
		return state
	}
	return "unavailable"
}

func (h *ReceiverHeartbeat) Save(service, person, channel, state string, wall, monotonic time.Time) error {
	path := h.path(service, person, channel)
	h.mu.Lock()
	defer h.mu.Unlock()
	if prior, ok := h.saved[path]; ok && prior.state == state && monotonic.Sub(prior.when) < 5*time.Second {
		return nil
	}
	record, err := base.CompactJSON(map[string]any{"state": state, "checked_at": float64(wall.UnixMilli()) / 1000})
	if err != nil {
		return err
	}
	if err := base.AtomicWrite(path, []byte(record)); err != nil {
		return capability.Refusal("cli.member.chat_updates.unavailable")
	}
	h.saved[path] = beat{state, monotonic}
	return nil
}
