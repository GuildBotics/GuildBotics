package vm

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
)

// booting is a boot of the microVM name in r that waits for release and
// whose removal waits for removed; stopped is closed when its removal starts.
func booting(r *Runtime, name string, release, removed <-chan struct{}) (m *Machine, create func(context.Context) error, stopped chan struct{}) {
	m = r.machine(name, discard())
	stopped = make(chan struct{})
	m.stop = func() {
		close(stopped)
		<-removed
	}
	return m, func(context.Context) error {
		<-release
		return nil
	}, stopped
}

func closed() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

func fired(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestACancelledBootRemovesTheMicroVMThatBootsLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &Runtime{}
		release := make(chan struct{})
		m, create, stopped := booting(r, "guildbotics-0123456789ab", release, closed())
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(time.Second)
			cancel()
		}()
		got, err := r.boot(ctx, m, func(ctx context.Context) error {
			err := create(ctx)
			if ctx.Err() != nil {
				t.Error("the boot ended with its caller")
			}
			return err
		})
		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("%v %v", got, err)
		}
		synctest.Wait()
		if fired(stopped) {
			t.Fatal("removed before it booted")
		}
		close(release)
		synctest.Wait()
		if !fired(stopped) || r.live(m.name) {
			t.Error("the microVM that booted late is still there")
		}
	})
}

func TestDrainWaitsForACancelledLateBootAndItsRemoval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &Runtime{}
		release, removed := make(chan struct{}), make(chan struct{})
		m, create, stopped := booting(r, "guildbotics-0123456789ab", release, removed)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.boot(ctx, m, create); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		drained := make(chan struct{})
		go func() {
			r.Drain(t.Context())
			close(drained)
		}()
		synctest.Wait()
		if fired(drained) {
			t.Fatal("drained while the microVM boots")
		}
		close(release)
		synctest.Wait()
		if !fired(stopped) || fired(drained) {
			t.Fatal("drained while the microVM is removed")
		}
		close(removed)
		synctest.Wait()
		if !fired(drained) {
			t.Error("not drained once the microVM is gone")
		}
	})
}

func TestDrainGivesUpOnAHangingBootAndRemovesTheMicroVMsLeftRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &Runtime{}
		release := make(chan struct{})
		hanging, create, hangingStopped := booting(r, "guildbotics-0123456789ab", release, closed())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.boot(ctx, hanging, create); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		running, create, runningStopped := booting(r, "guildbotics-0123456789ac", closed(), closed())
		if _, err := r.boot(t.Context(), running, create); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		r.Drain(t.Context())
		if waited := time.Since(started); waited != stopTimeout {
			t.Errorf("drained after %s", waited)
		}
		if !fired(runningStopped) || fired(hangingStopped) {
			t.Errorf("removed: running %v, hanging %v", fired(runningStopped), fired(hangingStopped))
		}
		close(release)
		synctest.Wait()
		if !fired(hangingStopped) {
			t.Error("the boot that ended after the drain left its microVM")
		}
	})
}

func TestACancelledBootKeepsTheImageLockUntilCreationEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &Runtime{home: t.TempDir()}
		path := filepath.Join(r.home, ImageLock)
		free := func() bool {
			lock, err := base.TryLock(path)
			if err != nil {
				t.Fatal(err)
			}
			if lock != nil {
				lock.Release()
			}
			return lock != nil
		}
		loading, err := base.TryLock(path)
		if err != nil || loading == nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		booted := false
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()
		if _, err := r.bootHoldingImages(ctx, r.machine("guildbotics-000000000001", discard()), func(context.Context) error {
			booted = true
			return nil
		}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		loading.Release()
		synctest.Wait()
		if booted || !free() {
			t.Fatal("a boot cancelled while waiting booted or kept the lock")
		}

		release, started := make(chan struct{}), make(chan struct{})
		m, create, stopped := booting(r, "guildbotics-000000000002", release, closed())
		ctx, cancel = context.WithCancel(t.Context())
		go func() {
			<-started
			cancel()
		}()
		if _, err := r.bootHoldingImages(ctx, m, func(ctx context.Context) error {
			close(started)
			return create(ctx)
		}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if free() {
			t.Fatal("a sweep did not wait for the boot its caller left")
		}
		close(release)
		synctest.Wait()
		if !free() || !fired(stopped) {
			t.Error("the boot kept the lock or its microVM once it ended")
		}
	})
}
