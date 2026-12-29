package environment

import (
	"context"
	"encoding/json/v2"
	"path/filepath"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// The panel never reserves a work slot. Admission can interrupt an idle
// boot without acquiring the pool lock or waiting for the CLI.
type claudeReadings struct {
	mu       sync.Mutex
	areas    map[*workArea]bool
	entering int
	sampling *workArea
	cancel   context.CancelFunc
	id       string
	last     *base.ClaudeUsage
	failed   time.Time
}

func (r *claudeReadings) admitting() func() {
	r.mu.Lock()
	r.entering++
	if r.cancel != nil && r.sampling == nil {
		r.cancel()
	}
	r.mu.Unlock()
	return func() { r.mu.Lock(); r.entering--; r.mu.Unlock() }
}

func (r *claudeReadings) add(a *workArea) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.areas == nil {
		r.areas = map[*workArea]bool{}
	}
	r.areas[a] = true
}

func (r *claudeReadings) remove(a *workArea) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.areas, a)
	if r.sampling == a {
		r.cancel()
	}
}

// ClaudeReading is scoped to a single login operation, even on the same disk.
func ClaudeReading(home string, login ClaudeLogin) (*base.ClaudeUsage, time.Time) {
	if value, ok := machinePools.Load(home); ok && login.State == ClaudeReady {
		r := &value.(*machinePool).readings
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.id == login.ID {
			return r.last, r.failed
		}
	}
	return nil, time.Time{}
}

// ClaudeUsageDue keeps failed attempts on a shorter interval than successful readings.
func ClaudeUsageDue(now time.Time, u *base.ClaudeUsage, failed time.Time) bool {
	return (!u.Valid() || now.Sub(u.CheckedAt) >= 5*time.Minute) && now.Sub(failed) >= 30*time.Second
}

// ReadUsage handles one request from member status. No timer starts a VM.
func (c LocalClaude) ReadUsage(ctx context.Context) {
	login, err := ReadClaudeLogin(c.Home, c.Contract)
	if err != nil || login.State != ClaudeReady || login.ID == "" {
		return
	}
	r := &poolFor(c.Home).readings
	r.mu.Lock()
	if r.cancel != nil || r.id == login.ID && !ClaudeUsageDue(time.Now(), r.last, r.failed) {
		r.mu.Unlock()
		return
	}
	var area *workArea
	for a := range r.areas {
		if a.loginID == login.ID {
			area = a
			break
		}
	}
	if area == nil && (r.entering > 0 || len(r.areas) > 0) {
		r.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	r.sampling, r.cancel = area, cancel
	r.mu.Unlock()

	argv := GuestArgv("guildbotics.guest.claude_usage", c.Contract)
	var data []byte
	if area != nil {
		env := map[string]string{"HOME": GuestHome, "CLAUDE_CONFIG_DIR": claudeRoot, "ANTHROPIC_CONFIG_DIR": anthropicRoot, "DISABLE_AUTOUPDATER": "1", "TZ": "UTC"}
		data, err = area.Capture(ctx, area.command("probe", GuestHome, argv), nil, env, 4096)
	} else {
		data, err = c.idleUsage(ctx, login.ID, argv)
	}
	var u base.ClaudeUsage
	ok := err == nil && len(data) <= 4096 && json.Unmarshal(data, &u) == nil && u.Valid()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sampling, r.cancel = nil, nil
	if ctx.Err() == context.Canceled {
		return
	}
	if r.id != login.ID {
		r.id, r.last = login.ID, nil
	}
	if ok {
		r.last, r.failed = &u, time.Time{}
	} else {
		r.failed = time.Now()
	}
}

func (c LocalClaude) idleUsage(ctx context.Context, id string, argv []string) ([]byte, error) {
	if c.Runtime == nil {
		return nil, nil
	}
	recipe, err := ClaudeRecipe(filepath.Join(c.Package, "templates"))
	if err != nil {
		return nil, err
	}
	snapshot, err := ClaudeSnapshot(c.Home, recipe.Name(""))
	if err != nil {
		return nil, err
	}
	gate, err := base.TryLock(filepath.Join(c.Home, "claude-login.lock"))
	if err != nil || gate == nil {
		return nil, err
	}
	defer gate.Release()
	active, err := base.TryLock(filepath.Join(c.Home, "claude-active.lock"))
	if err != nil || active == nil {
		return nil, err
	}
	defer active.Release()
	login, err := ReadClaudeLogin(c.Home, c.Contract)
	if err != nil || login.ID != id || login.State != ClaudeReady || ctx.Err() != nil {
		return nil, err
	}
	b := c.boot(snapshot)
	p := vm.Process{Argv: argv, Cwd: GuestHome, Env: map[string]string{"TZ": "UTC"}}
	if err := c.claude(recipe).Apply(&b, &p); err != nil {
		return nil, err
	}
	ended, err := c.Runtime.Once(ctx, b, p)
	if err != nil || ended.Code != 0 {
		return nil, err
	}
	return ended.Reply, nil
}
