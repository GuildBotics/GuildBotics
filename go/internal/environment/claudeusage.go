package environment

import (
	"context"
	"encoding/json/v2"
	"sync"
	"time"

	"guildbotics/go/internal/base"
)

// A reading never owns a slot or a disk. Only a live work area can take
// one. Forget the previous operation even if it used the same disk.
type claudeReadings struct {
	mu   sync.Mutex
	id   string
	last *base.ClaudeUsage
	next time.Time
}

// ClaudeReading returns immediately, including while a probe is running.
func ClaudeReading(home string, login ClaudeLogin) *base.ClaudeUsage {
	value, ok := machinePools.Load(home)
	if !ok || login.State != ClaudeReady {
		return nil
	}
	r := &value.(*machinePool).readings
	r.mu.Lock()
	defer r.mu.Unlock()
	if login.ID == r.id {
		return r.last
	}
	return nil
}

func (a *workArea) sample(ctx context.Context, contract string) {
	r := &a.pool.readings
	env := map[string]string{"HOME": GuestHome, "CLAUDE_CONFIG_DIR": claudeRoot, "ANTHROPIC_CONFIG_DIR": anthropicRoot, "DISABLE_AUTOUPDATER": "1", "TZ": "UTC"}
	argv := a.command("probe", GuestHome, GuestArgv("guildbotics.guest.claude_usage", contract))
	for ctx.Err() == nil {
		r.mu.Lock()
		if r.id != a.loginID {
			r.id, r.last, r.next = a.loginID, nil, time.Time{}
		}
		delay := time.Until(r.next)
		if delay <= 0 {
			r.next = time.Now().Add(5 * time.Minute)
		}
		r.mu.Unlock()
		if delay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
				continue
			}
		}
		data, err := a.Capture(ctx, argv, nil, env, 4096)
		var u base.ClaudeUsage
		if err == nil && json.Unmarshal(data, &u) == nil && u.Valid() {
			r.mu.Lock()
			if r.id == a.loginID {
				r.last = &u
			}
			r.mu.Unlock()
		}
	}
}
