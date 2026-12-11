package branvil

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// soon is how long a step that must not happen is given to happen.
const soon = 50 * time.Millisecond

func testApp(t *testing.T) *App {
	return NewApp(&Config{DataDir: t.TempDir()}, "http://127.0.0.1:7878", nil, nil, "git")
}

// heldOp is an operation that says it started, waits for release, then sets
// done.
func heldOp(started, release chan struct{}, done *atomic.Bool) func(context.Context) error {
	return func(context.Context) error {
		close(started)
		<-release
		done.Store(true)
		return nil
	}
}

// within runs f and reports whether it returned within d.
func within(d time.Duration, f func()) bool {
	finished := make(chan struct{})
	go func() { f(); close(finished) }()
	select {
	case <-finished:
		return true
	case <-time.After(d):
		return false
	}
}

func TestAnOperationRunsToItsEndWhenItsCallerStopsWaiting(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	started, release := make(chan struct{}), make(chan struct{})
	var done atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	go func() { _ = a.Locked(ctx, "r", heldOp(started, release, &done)) }()
	<-started
	// Its caller is gone; it still holds the lock until it ends.
	cancel()
	next := make(chan struct{})
	go func() { _ = a.Locked(t.Context(), "r", func(context.Context) error { return nil }); close(next) }()
	select {
	case <-next:
		t.Fatal("the lock was free while the operation ran")
	case <-time.After(soon):
	}
	close(release)
	<-next
	if !done.Load() {
		t.Error("the operation did not run to its end")
	}
}

func TestACallerThatStopsWaitingForTheLockStartsNothing(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	unlock, _ := a.repoLocks.lock(t.Context(), "r")
	var ran atomic.Bool
	ctx, cancel := context.WithTimeout(t.Context(), soon)
	defer cancel()
	if err := a.Locked(ctx, "r", func(context.Context) error { ran.Store(true); return nil }); err == nil {
		t.Error("the wait for the lock did not end with its caller")
	}
	unlock()
	_ = a.Locked(t.Context(), "r", func(context.Context) error { return nil })
	if ran.Load() {
		t.Error("an operation never started ran")
	}
}

func TestCloseWaitsForTheRunningOperationsAndStartsNoNewOne(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	started, release := make(chan struct{}), make(chan struct{})
	var done atomic.Bool
	go func() { _ = a.Finish(t.Context(), heldOp(started, release, &done)) }()
	<-started
	closed := make(chan struct{})
	go func() { a.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("close did not wait for the running operation")
	case <-time.After(soon):
	}
	var later atomic.Bool
	ctx, cancel := context.WithTimeout(t.Context(), soon)
	defer cancel()
	_ = a.Finish(ctx, func(context.Context) error { later.Store(true); return nil })
	close(release)
	<-closed
	if !done.Load() || later.Load() {
		t.Errorf("done %v, a later operation ran %v", done.Load(), later.Load())
	}
	ctx, cancel = context.WithTimeout(t.Context(), soon)
	defer cancel()
	_ = a.Finish(ctx, func(context.Context) error { later.Store(true); return nil })
	if later.Load() {
		t.Error("an operation started after the close")
	}
}

func TestCloseDoesNotWaitForAnOperationWaitingForItsLock(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	// A backup holds the lock; an operation waits for it.
	unlock, _ := a.repoLocks.lock(t.Context(), "r")
	var ran atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	waiting := make(chan struct{})
	go func() {
		_ = a.Locked(ctx, "r", func(context.Context) error { ran.Store(true); return nil })
		close(waiting)
	}()
	if !within(5*time.Second, a.Close) {
		t.Fatal("close waited for an operation that had not started")
	}
	unlock()
	select {
	case <-waiting:
		t.Error("the waiting operation ended after the close")
	case <-time.After(soon):
	}
	cancel()
	<-waiting
	if ran.Load() {
		t.Error("it started")
	}
}

func TestAnOperationInsideAnOperationIsRefused(t *testing.T) {
	t.Parallel()
	a := testApp(t)
	defer func() {
		if r := recover(); r != "an operation must not start another one" {
			t.Errorf("recovered %v", r)
		}
	}()
	_ = a.Finish(t.Context(), func(ctx context.Context) error {
		return a.Locked(ctx, "r", func(context.Context) error { return nil })
	})
}

func TestARepositoryLockOutsideAnOperationIsRefused(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r != "a repository lock is taken only in an operation" {
			t.Errorf("recovered %v", r)
		}
	}()
	testApp(t).LockRepo(t.Context(), "r")
}

func TestKeyedLocksSerializeOneKeyOnlyAndForgetIdleKeys(t *testing.T) {
	t.Parallel()
	var locks keyedLocks
	unlockA, _ := locks.lock(t.Context(), "a")
	// Another key is not blocked by a.
	if !within(time.Second, func() { unlock, _ := locks.lock(t.Context(), "b"); unlock() }) {
		t.Fatal("another key waited")
	}
	// The same key waits until a is released.
	waiter := make(chan struct{})
	go func() { unlock, _ := locks.lock(t.Context(), "a"); unlock(); close(waiter) }()
	select {
	case <-waiter:
		t.Fatal("the same key did not wait")
	case <-time.After(soon):
	}
	unlockA()
	<-waiter
	if locks.len() != 0 {
		t.Errorf("%d released keys are remembered", locks.len())
	}
	// A waiter that gives up leaves nothing behind either.
	unlockC, _ := locks.lock(t.Context(), "c")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := locks.lock(ctx, "c"); err == nil {
		t.Error("the waiter got a held lock")
	}
	unlockC()
	if locks.len() != 0 {
		t.Errorf("%d keys remain", locks.len())
	}
}
