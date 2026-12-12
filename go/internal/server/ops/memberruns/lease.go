// Package memberruns runs members' commands on enrolled runners: the Hub's
// side of a member run.
package memberruns

import (
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"guildbotics/go/internal/runner/ci"
)

const leaseLength = ci.MemberLeaseSecs * time.Second

// Lease is the authority for a runner's assignment and every stream opened
// under it: only the claiming runner, holding the lease token, renews it or
// connects, and only before it expires.
type Lease struct {
	runner, slot, snapshot string
	claim                  ci.MemberClaim

	clock     Clock
	mu        sync.Mutex
	until     time.Time
	connected bool
	timer     Timer
	expired   chan struct{}
	expire    func()

	socketOnce sync.Once
	socket     chan *websocket.Conn
}

// NewLease is the lease of run id for runner in slot, running snapshot,
// valid for ci.MemberLeaseSecs.
func NewLease(id, runner, slot, snapshot string) *Lease {
	return newLease(systemClock{}, id, runner, slot, snapshot)
}

func newLease(clock Clock, id, runner, slot, snapshot string) *Lease {
	l := &Lease{
		clock: clock, runner: runner, slot: slot, snapshot: snapshot,
		claim: ci.MemberClaim{ID: id, Lease: strings.ReplaceAll(uuid.NewString(), "-", ""),
			LeaseSecs: ci.MemberLeaseSecs},
		until:   clock.Now().Add(leaseLength),
		expired: make(chan struct{}),
		socket:  make(chan *websocket.Conn, 1),
	}
	l.expire = sync.OnceFunc(func() { close(l.expired) })
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timer = clock.AfterFunc(leaseLength, l.check)
	return l
}

// Runner is the runner the run is assigned to.
func (l *Lease) Runner() string { return l.runner }

// Slot is the runner's slot the run uses.
func (l *Lease) Slot() string { return l.slot }

// Snapshot is the snapshot the run boots.
func (l *Lease) Snapshot() string { return l.snapshot }

// Claim is what the runner receives for the run.
func (l *Lease) Claim() ci.MemberClaim { return l.claim }

// check expires the lease at its deadline, or waits for the renewed one.
func (l *Lease) check() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current() {
		l.timer.Reset(l.until.Sub(l.clock.Now()))
	}
}

// current is whether the lease has not expired, expiring it at its
// deadline; l.mu is held.
func (l *Lease) current() bool {
	if !l.clock.Now().Before(l.until) {
		l.expire()
	}
	select {
	case <-l.expired:
		l.timer.Stop()
		return false
	default:
		return true
	}
}

func (l *Lease) holder(runner, token string) bool {
	return runner == l.runner && token == l.claim.Lease
}

// Admitted is whether runner, with the lease token, holds the lease now.
func (l *Lease) Admitted(runner, token string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holder(runner, token) && l.current()
}

// Connect admits the holder's one stream connection; false for anyone else,
// after expiry, or once it has connected.
func (l *Lease) Connect(runner, token string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.holder(runner, token) || !l.current() || l.connected {
		return false
	}
	l.connected = true
	return true
}

// Renew extends the holder's lease by ci.MemberLeaseSecs from now; false
// for anyone else or after expiry.
func (l *Lease) Renew(runner, token string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.holder(runner, token) || !l.current() {
		return false
	}
	l.until = l.clock.Now().Add(leaseLength)
	l.timer.Reset(leaseLength)
	return true
}

// Revoke expires the lease now.
func (l *Lease) Revoke() {
	l.expire()
	l.timer.Stop()
}

// Expired is closed once the lease expires or is revoked.
func (l *Lease) Expired() <-chan struct{} { return l.expired }

// SetSocket hands the runner's stream connection to Socket. Only the first
// is taken; a later one, or one set after expiry, is closed.
func (l *Lease) SetSocket(conn *websocket.Conn) {
	handed := false
	l.socketOnce.Do(func() {
		l.socket <- conn
		handed = true
	})
	if !handed {
		_ = conn.CloseNow()
	}
	select {
	case <-l.expired:
		l.dropSocket()
	default:
	}
}

// Socket waits for the runner's stream connection; nil once the lease has
// expired, which closes a connection no one took.
func (l *Lease) Socket() *websocket.Conn {
	select {
	case <-l.expired:
		l.dropSocket()
		return nil
	default:
	}
	select {
	case <-l.expired:
		l.dropSocket()
		return nil
	case conn := <-l.socket:
		return conn
	}
}

func (l *Lease) dropSocket() {
	select {
	case conn := <-l.socket:
		_ = conn.CloseNow()
	default:
	}
}

// Clock is the time of the Hub's queue and its leases.
type Clock interface {
	Now() time.Time
	// AfterFunc calls f in its own goroutine once d has passed.
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a call AfterFunc arranged.
type Timer interface {
	Reset(d time.Duration) bool
	Stop() bool
}

// systemClock is the system's time.
type systemClock struct{}

func (systemClock) Now() time.Time                            { return time.Now() }
func (systemClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }
