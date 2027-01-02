package branvil

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/loopbackauth"
)

// App is the process-wide state shared by every request.
type App struct {
	// host is the embedding host, which authenticates the owner.
	host   Host
	Config *Config
	// BaseURL is the permanent base URL (`http://127.0.0.1:7878`), never
	// ending in `/`.
	BaseURL   string
	Layout    Layout
	Store     *store.Store
	git       *Git
	transfers chan struct{}
	hookKey   string
	Events    *Events
	// ci is the CI service's state.
	ci                *ciService
	spaceHistoryIndex spaceIndex
	merges            mergeIndex
	// cursorKey signs collection cursors; made per process, so a restart
	// ends the cursors handed out before (invalid_cursor).
	cursorKey []byte
	// secrets are members' upstream credentials and the webhook's URL.
	secrets        Secrets
	upstream       *upstreamSync
	webhookClient  *http.Client
	webhookMu      sync.Mutex
	languageMu     sync.Mutex
	webhookProblem *string
	crashAt        string
	// repoLocks are the one boundary per repository for ref changes Branvil
	// makes and for recording ref changes.
	repoLocks keyedLocks
	// operations is held (read) by every running operation; Close takes it
	// for good, and none starts once it waits for it.
	operations sync.RWMutex
	// agentRequests keeps the store open for in-process member operations.
	agentRequests sync.RWMutex
	closing       chan struct{}
	closeOnce     sync.Once
	// FileDeletions is held (read) by whatever deletes files the database
	// refers to (the attachment sweep), from its decision until the files are
	// gone, and (write) by a backup from its database copy until it has
	// copied the files, so the backup has every file its copy refers to.
	FileDeletions sync.RWMutex
	// idempotency runs the requests that carry the same Idempotency-Key of
	// the same member one at a time; other keys do not wait for them.
	idempotency keyedLocks
	// hubNotices keeps a request with the key of a notice waiting until the
	// delivery under way is recorded.
	hubNotices keyedLocks
	// tokenTouched is when a token's last_used_at was last written (to write
	// it at most once a minute).
	tokenMu      sync.Mutex
	tokenTouched map[string]time.Time
}

// NewApp makes the service's state over an open store; gitPath is the
// absolute path of the git it runs.
func NewApp(cfg *Config, baseURL string, s *store.Store, vault Vault, gitPath string) *App {
	key := make([]byte, 32)
	rand.Read(key)
	layout := Layout(cfg.DataDir)
	return &App{
		Config:  cfg,
		BaseURL: baseURL,
		Layout:  layout,
		Store:   s,
		git: newGit(layout, gitPath, cfg.Limits.GitConcurrency,
			time.Duration(cfg.Limits.GitCommandTimeoutSecs)*time.Second),
		Events:            NewEvents(),
		transfers:         make(chan struct{}, max(cfg.Limits.GitHTTPConcurrency, 1)),
		hookKey:           loopbackauth.RandomSecret(32),
		crashAt:           cfg.Failpoint,
		cursorKey:         key,
		secrets:           NewSecrets(vault, string(layout)),
		upstream:          &upstreamSync{github: newGitHub(cfg.Upstream.GitHub), wake: make(chan struct{}, 1), following: make(map[string]followingView)},
		webhookClient:     webhookClient(time.Duration(cfg.Limits.WebhookTimeoutSecs) * time.Second),
		closing:           make(chan struct{}),
		tokenTouched:      map[string]time.Time{},
		ci:                newCIService(cfg),
		spaceHistoryIndex: spaceIndex{recent: recentSuccesses{}, ready: make(chan struct{}), repos: map[string][]*spaceAttempt{}},
	}
}

// SetHost sets the embedding host, which authenticates the owner, before the
// service serves requests.
func (a *App) SetHost(h Host) { a.host = h }

type operationKey struct{}

// Locked runs op under the repository's lock (Finish). Waiting for the lock
// ends with ctx: nothing has started then.
func (a *App) Locked(ctx context.Context, repoID string, op func(ctx context.Context) error) error {
	return a.run(ctx, repoID, op)
}

// Finish runs op, a write of several steps (Git, the database, the upstream
// host), to its end: a caller that stops waiting (a closed request) cannot
// leave it halfway, nor kill its Git in the middle of a ref update. A
// stopping service starts no new one and waits for the running ones (Close).
// op never calls Finish or Locked itself: once Close waits, that call would
// wait for ever.
func (a *App) Finish(ctx context.Context, op func(ctx context.Context) error) error {
	return a.run(ctx, "", op)
}

// LockRepo takes the repository's lock inside an operation (Finish) that
// takes it only around its own ref and record changes, never while it waits
// for the upstream host.
func (a *App) LockRepo(ctx context.Context, repoID string) func() {
	if ctx.Value(operationKey{}) == nil {
		panic("a repository lock is taken only in an operation")
	}
	unlock, _ := a.repoLocks.lock(context.WithoutCancel(ctx), repoID)
	return unlock
}

func (a *App) run(ctx context.Context, repoID string, op func(ctx context.Context) error) error {
	if ctx.Value(operationKey{}) != nil {
		panic("an operation must not start another one")
	}
	if repoID != "" {
		unlock, err := a.repoLocks.lock(ctx, repoID)
		if err != nil {
			return err
		}
		defer unlock()
	}
	// Never waited for while the lock is held: an operation waiting for its
	// lock has not started, and Close waits only for started ones.
	if !a.operations.TryRLock() {
		<-ctx.Done()
		return ctx.Err()
	}
	defer a.operations.RUnlock()
	return op(context.WithValue(context.WithoutCancel(ctx), operationKey{}, true))
}

// Close starts no operation from now on and waits until the running ones
// have ended; it also ends every event subscription.
func (a *App) Close() {
	a.closeOnce.Do(func() {
		close(a.closing)
		a.Events.Close()
		a.agentRequests.Lock()
		// Never released: the service is about to stop.
		a.operations.Lock()
	})
}

// pullURL is a pull request's page.
func (a *App) pullURL(repo string, number uint64) string {
	return itemURL(a.BaseURL, repo, "pulls", number)
}

// keyedLocks is one lock per key. An entry lives only while someone holds or
// waits for its lock, so the map never grows past the requests in flight.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	held  chan struct{}
	users int
}

// lock waits for key's lock until ctx ends, and returns its release.
func (k *keyedLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	l := k.locks[key]
	if l == nil {
		l = &keyedLock{held: make(chan struct{}, 1)}
		k.locks[key] = l
	}
	l.users++
	k.mu.Unlock()
	leave := func() {
		k.mu.Lock()
		if l.users--; l.users == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
	select {
	case l.held <- struct{}{}:
		return func() { <-l.held; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

func (k *keyedLocks) len() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.locks)
}

// touchToken is whether a token's use is due to be written now (at most once
// a minute).
func (a *App) touchToken(id string) bool {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	now := time.Now()
	if t, ok := a.tokenTouched[id]; ok && now.Sub(t) < time.Minute {
		return false
	}
	a.tokenTouched[id] = now
	return true
}

// failpoint simulates a process crash for the recovery tests.
func (a *App) failpoint(name string) {
	if a.crashAt == name {
		fmt.Fprintln(os.Stderr, "branvil: failpoint", name, "reached")
		os.Exit(1)
	}
}
