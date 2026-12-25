package member

import (
	"encoding/json/v2"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	capability "guildbotics/go/internal/member"
)

// ReceiverHeartbeat records how current a chat receiver is, independently
// of the shared pending queue and its processed cursor.
type ReceiverHeartbeat struct {
	area  base.Area
	root  string
	mu    sync.Mutex
	saved map[string]beat
}

type beat struct {
	state string
	when  time.Time
}

func NewReceiverHeartbeat(workspace string) *ReceiverHeartbeat {
	return &ReceiverHeartbeat{area: base.WorkspaceArea(workspace), root: filepath.Join(workspace, ".guildbotics", "local", "chat-receivers"), saved: map[string]beat{}}
}

func (h *ReceiverHeartbeat) path(service, person, channel string) string {
	return filepath.Join(h.root, receiverKey(service, person, channel)+".json")
}

func (h *ReceiverHeartbeat) State(service, person, channel string, when time.Time) string {
	raw, _, err := h.area.ReadIfPresent(h.path(service, person, channel))
	if err != nil {
		return "unavailable"
	}
	state, stamp, err := readHeartbeat(raw)
	age := float64(when.UnixMilli())/1000 - stamp
	if err == nil && age >= 0 && age <= 15 && (state == "ready" || state == "catching_up") {
		return state
	}
	return "unavailable"
}

// CheckReceiverHeartbeat reads the saved state independently of its age.
func CheckReceiverHeartbeat(raw []byte) error {
	_, _, err := readHeartbeat(raw)
	return err
}

func readHeartbeat(raw []byte) (string, float64, error) {
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		return "", 0, err
	}
	state, stateOK := record["state"].(string)
	stamp, stampOK := record["checked_at"].(float64)
	if !stateOK || !stampOK {
		return "", 0, errors.New("receiver heartbeat requires state and checked_at")
	}
	return state, stamp, nil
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
	if err := h.area.Write(path, []byte(record)); err != nil {
		return capability.Refusal("cli.member.chat_updates.unavailable")
	}
	h.saved[path] = beat{state, monotonic}
	return nil
}
