package executor

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/host"
	"guildbotics/go/internal/runner/workspace"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/vm/vmtest"
)

const attempt = "att_0123456789ABCDEFGHIJKLMNOP"

// The volume sweeps run in a test binary re-run per runtime home, the one
// its process is bound to.
func TestMain(m *testing.M) {
	basetest.Main(m, map[string]func() int{
		"ended-volumes":      func() int { return vmtest.Checked(endedVolumes) },
		"member-disks":       func() int { return vmtest.Checked(memberDisks) },
		"swept-locks":        func() int { return vmtest.Checked(sweptLocks) },
		"unremovable-disk":   func() int { return vmtest.Checked(unremovableDisk) },
		"real-device-disks":  func() int { return vmtest.Checked(workDisksReopen) },
		"real-device-memory": func() int { return vmtest.Checked(ramWorkspaceInMicroVMs) },
	})
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fixture is the runner "fixture" of the runtime under home.
func fixture(ctx context.Context, c *vmtest.Checks, home string) (*Microsandbox, *vm.Runtime) {
	r, err := vm.Open(ctx, home, vmtest.Bundle)
	c.Expect(err == nil, "opening: %v", err)
	return NewMicrosandbox(Options{Home: home, Runtime: r, Runner: "fixture", Log: discard()}), r
}

// lockFile is the runtime's name lock of the volume name.
func lockFile(home, name string) string {
	return filepath.Join(home, "volumes", ".locks", name+".lock")
}

func isFile(path string) bool { return regularFile(path) }

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func listed(ctx context.Context, r *vm.Runtime, name string) bool {
	names, _ := r.VolumeKeys(ctx, "")
	return slices.Contains(names, name)
}

func createVolumes(ctx context.Context, c *vmtest.Checks, m *Microsandbox, names ...string) {
	for _, name := range names {
		_, err := m.createDisk(ctx, name, 128)
		c.Expect(err == nil, "creating %s: %v", name, err)
	}
}

func endedVolumes(ctx context.Context, c *vmtest.Checks, home, _ string) {
	m, r := fixture(ctx, c, home)
	work := m.workVolume(attempt)
	names := []string{m.tmpVolume(attempt), freshVolume(work), work, m.cacheVolume(attempt)}
	createVolumes(ctx, c, m, names...)
	for _, name := range names {
		c.Expect(isFile(lockFile(home, name)), "no lock of %s", name)
	}
	running := m.workVolume("att_1123456789ABCDEFGHIJKLMNOP")
	createVolumes(ctx, c, m, running)
	m.removeVolumes(ctx, names)
	for _, name := range names {
		c.Expect(!listed(ctx, r, name) && !exists(lockFile(home, name)), "%s stays", name)
	}
	c.Expect(listed(ctx, r, running) && isFile(lockFile(home, running)), "%s was removed", running)
}

func TestVolumeLocksAreRemovedAfterTheAttemptEnds(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "ended-volumes")
}

func memberDisks(ctx context.Context, c *vmtest.Checks, home, _ string) {
	m, r := fixture(ctx, c, home)
	owned := []string{"guildbotics-0123456789ab-0", "guildbotics-0123456789ab-1"}
	other := "guildbotics-abcdef012345-0"
	createVolumes(ctx, c, m, append(owned, other)...)
	for _, name := range owned {
		c.Expect(r.RemoveRetiredVolume(ctx, name) == nil, "removing %s", name)
		c.Expect(!listed(ctx, r, name) && !exists(lockFile(home, name)), "%s stays", name)
		c.Expect(vm.VolumeGone(r.RemoveRetiredVolume(ctx, name)), "%s removed again", name)
		c.Expect(!exists(lockFile(home, name)), "the lock of %s came back", name)
	}
	c.Expect(listed(ctx, r, other) && isFile(lockFile(home, other)), "%s was removed", other)
}

func TestVolumeLocksAreRemovedWithRetiredMemberDisks(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "member-disks")
}

func sweptLocks(ctx context.Context, c *vmtest.Checks, home, _ string) {
	m, r := fixture(ctx, c, home)
	orphan := freshVolume(m.workVolume(attempt))
	member := "guildbotics-0123456789ab-1"
	otherRunner := "bv-tmp-fixture-other-" + attempt
	for _, name := range []string{member, orphan, otherRunner} {
		createVolumes(ctx, c, m, name)
		c.Expect(r.RemoveVolume(ctx, name) == nil && isFile(lockFile(home, name)), "%s left no lock", name)
	}
	leftover := m.cacheVolume(attempt)
	createVolumes(ctx, c, m, leftover)
	starting := m.tmpVolume(attempt)
	held, err := base.TryLock(lockFile(home, starting))
	c.Expect(held != nil, "holding %s: %v", starting, err)
	storageOnly := m.workVolume(attempt)
	c.Expect(os.Mkdir(filepath.Join(home, "volumes", storageOnly), 0o700) == nil, "no storage")
	invalid := starting + fresh
	for _, name := range []string{storageOnly, invalid} {
		c.Expect(os.WriteFile(lockFile(home, name), nil, 0o600) == nil, "no lock of %s", name)
	}

	m.removeVolumes(ctx, nil)

	c.Expect(!exists(lockFile(home, orphan)), "the orphan's lock stays")
	c.Expect(!exists(lockFile(home, leftover)) && !listed(ctx, r, leftover), "the leftover stays")
	for _, name := range []string{member, otherRunner, starting, storageOnly, invalid} {
		c.Expect(isFile(lockFile(home, name)), "the lock of %s was removed", name)
	}
	if held != nil {
		held.Release()
	}
	m.removeVolumes(ctx, nil)
	c.Expect(!exists(lockFile(home, starting)), "the released lock stays")
}

func TestVolumeLockSweepPreservesLiveAndForeignNames(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "swept-locks")
}

// unremovableDisk sweeps while the disk of the work volume is held, as
// a microVM holds it, then once it is not.
func unremovableDisk(ctx context.Context, c *vmtest.Checks, home, _ string) {
	m, _ := fixture(ctx, c, home)
	name := m.workVolume(attempt)
	path, err := m.createDisk(ctx, name, 128)
	c.Expect(err == nil, "creating: %v", err)
	file, err := os.Open(path)
	c.Expect(err == nil, "opening: %v", err)
	held, err := base.TryLockWholeFile(file, false)
	c.Expect(held != nil, "holding: %v", err)
	m.removeVolumes(ctx, nil)
	c.Expect(isFile(path) && isFile(lockFile(home, name)), "the held disk was removed")
	if held != nil {
		held.Release()
	}
	m.removeVolumes(ctx, nil)
	c.Expect(!exists(path) && !exists(lockFile(home, name)), "the disk stays")
}

func TestVolumeLockSweepPreservesADiskThatTheSDKCannotRemove(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "unremovable-disk")
}

// pending waits for the end of ctx.
func pending(ctx context.Context) Outcome {
	<-ctx.Done()
	return Outcome{}
}

// The deadline is a second away in a bubble, whose clock moves only once
// the commands that end at once have.
func TestSDKCommandOutcomesControlArtifactsAndCache(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		stopped           bool
		exit              *int
		expected          Outcome
		artifacts, caches bool
	}{
		{true, nil, Outcome{Kind: Cancelled}, false, false},
		{false, nil, Outcome{Kind: TimedOut}, true, false},
		{false, new(1), ExitedWith(1), true, false},
		{false, new(0), ExitedWith(0), true, true},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.stopped {
				cancel()
			}
			flushed := false
			commands := pending
			if c.exit != nil {
				commands = func(context.Context) Outcome { return ExitedWith(*c.exit) }
			}
			result := settleCommands(ctx, commands, func(context.Context) bool { flushed = true; return true },
				time.After(time.Second), nil, true, make(chan []byte, 4))
			if result != c.expected || flushed != (result.Kind == TimedOut) || result.returnsArtifacts() != c.artifacts ||
				result.savesCache(true, false) != c.caches || result.savesCache(true, true) {
				t.Errorf("%+v: %+v, flushed %v", c, result, flushed)
			}
		})
	}
}

func TestCancellationInterruptsTimeoutFlush(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := make(chan []byte, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		outcome := settleCommands(ctx, pending, func(ctx context.Context) bool {
			cancel()
			<-ctx.Done()
			return false
		}, time.After(time.Second), nil, true, log)
		if outcome.Kind != Cancelled || outcome.returnsArtifacts() || len(log) != 0 {
			t.Errorf("%+v, %d lines", outcome, len(log))
		}
	})
}

func TestSDKJobTmpMountIsExecutableAndMatchesTheRequestedStorage(t *testing.T) {
	t.Parallel()
	m := NewMicrosandbox(Options{Runner: "fixture"})
	if tmp := m.jobTmp("attempt", new(uint32(2048))); tmp != (vm.JobMount{Guest: "/tmp", Kind: vm.MountMemory, MiB: 2048}) {
		t.Errorf("in memory: %+v", tmp)
	}
	if tmp := m.jobTmp("attempt", nil); tmp != (vm.JobMount{
		Guest: "/tmp", Kind: vm.MountNewDisk, Source: "bv-tmp-fixture-attempt", MiB: 4096,
	}) {
		t.Errorf("on disk: %+v", tmp)
	}
}

func TestSDKMountsUseTheSameWorkDiskForPreparationJobAndCollection(t *testing.T) {
	t.Parallel()
	overlay := filepath.Join(t.TempDir(), "work.qcow2")
	if _, err := workspace.CreateWorkOverlay(overlay, 128<<20); err != nil {
		t.Fatal(err)
	}
	cache := &jobDisk{name: "cache"}
	for _, c := range []struct {
		work diskMount
		want vm.JobMount
	}{
		{diskMount{name: "work"}, vm.JobMount{Guest: "/work", Kind: vm.MountVolume, Source: "work"}},
		{diskMount{overlay: overlay}, vm.JobMount{Guest: "/work", Kind: vm.MountOverlay, Source: overlay}},
	} {
		for phase, mounts := range map[string][]vm.JobMount{
			"prep":    helperDisks{work: c.work}.mounts(),
			"job":     {c.work.mount("/work")},
			"collect": helperDisks{work: c.work, cache: cache}.mounts(),
		} {
			want := []vm.JobMount{c.want}
			if phase == "collect" {
				want = append(want, vm.JobMount{Guest: cacheMount, Kind: vm.MountVolume, Source: "cache"})
			}
			if !slices.Equal(mounts, want) {
				t.Errorf("%s: %+v", phase, mounts)
			}
		}
	}
}

// stuckStream is a job whose script started and never ends: Recv answers
// only when its context ends, with that end.
type stuckStream struct{ started bool }

func (s *stuckStream) Recv(ctx context.Context) (vm.Event, error) {
	if !s.started {
		s.started = true
		return vm.Event{Kind: vm.EventStarted}, nil
	}
	<-ctx.Done()
	return vm.Event{}, ctx.Err()
}

func (*stuckStream) Close() {}

// A stop or the deadline ends a running job's relay at once: it is
// cancelled, however the stream's own end races it, and its run time is
// not logged.
func TestAStoppedJobEndsItsRelayAsCancelled(t *testing.T) {
	for range 50 {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			log := make(chan []byte, 8)
			ended := make(chan Outcome, 1)
			go func() { ended <- relayJob(ctx, &stuckStream{}, func() {}, log, time.Now()) }()
			synctest.Wait()
			cancel()
			select {
			case outcome := <-ended:
				if outcome.Kind != Cancelled {
					t.Fatalf("outcome %+v", outcome)
				}
			case <-time.After(time.Minute):
				t.Fatal("the relay did not end on its stop")
			}
			close(log)
			for line := range log {
				if strings.Contains(string(line), "commands ran for") {
					t.Errorf("logged %q", line)
				}
			}
		})
	}
}

// The microVM's metrics stand in for its host process: the CPU time and
// writes a phase reports are its vCPU time and disk writes, and its memory
// what it holds of the host's.
func TestAMicroVMsMetricsAreItsHostUsage(t *testing.T) {
	meter := host.StartMeter()
	meter.Sample(processOf(vm.Metrics{VCPUTimeNs: 1_500_000, DiskWriteBytes: 4096}))
	meter.Sample(processOf(vm.Metrics{VCPUTimeNs: 250_000_000, DiskWriteBytes: 1 << 20, HostResidentBytes: new(uint64(3 << 20))}))
	var phase ci.PhaseResources
	peak := meter.Finish(&phase)
	if phase.CPUTimeMs == nil || *phase.CPUTimeMs != 250 || phase.DiskWriteBytes == nil || *phase.DiskWriteBytes != 1<<20 ||
		peak == nil || *peak != 3<<10 {
		t.Errorf("phase %+v, peak %v", phase, peak)
	}
}

func TestCommitRecheckedAtBoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewMicrosandbox(Options{})
		job := &JobRun{MemoryMiB: 8192, RAMLimits: &ci.JobLimits{MemoryReservePercent: 10}}
		log := make(chan []byte, 8)
		var boots int
		start := func(context.Context, vm.Job) (*vm.Machine, error) {
			boots++
			return nil, io.ErrUnexpectedEOF
		}
		since := time.Now()
		m.sample = func(func() []string) *ci.Machine {
			if boots != 0 {
				return nil
			}
			available := uint64(10319)
			if time.Since(since) >= time.Second {
				available++
			}
			return &ci.Machine{TotalMemoryMiB: 20000, AvailableMemoryMiB: 18000, Commit: &ci.CommitMemory{AvailableMiB: available}}
		}
		_, err := m.startVM(t.Context(), job, vm.Job{}, start, log)
		if time.Since(since) != time.Second || err != io.ErrUnexpectedEOF || boots != 1 {
			t.Fatalf("boots=%d err=%v", boots, err)
		}
		<-log
		if got := string(<-log); !strings.Contains(got, "physical_available_mib=18000 commit_available_mib=10320") || !strings.Contains(got, "physical_available_mib=unknown commit_available_mib=unknown") {
			t.Fatal(got)
		}
		// A failed boot releases the gate, and a host without commit data
		// retains the original behavior.
		boots = 0
		_, _ = m.startVM(t.Context(), job, vm.Job{}, start, log)
		_, _ = m.startVM(t.Context(), job, vm.Job{}, start, log)
		if boots != 2 {
			t.Fatalf("boots=%d", boots)
		}
	})
}

func TestConcurrentBootsResampleCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewMicrosandbox(Options{})
		var spent bool
		m.sample = func(func() []string) *ci.Machine {
			free := uint64(8320)
			if spent {
				free = 0
			}
			return &ci.Machine{TotalMemoryMiB: 20000, AvailableMemoryMiB: 18000, Commit: &ci.CommitMemory{AvailableMiB: free}}
		}
		job := &JobRun{MemoryMiB: 8192}
		log := make(chan []byte, 4)
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		start := func(context.Context, vm.Job) (*vm.Machine, error) {
			started <- struct{}{}
			<-release
			spent = true
			return &vm.Machine{}, nil
		}
		done := make(chan error, 2)
		for range 2 {
			go func() { _, err := m.startVM(t.Context(), job, vm.Job{}, start, log); done <- err }()
		}
		synctest.Wait()
		if len(started) != 1 {
			t.Fatal("shared a commit sample")
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if err := <-done; err == nil || beforeCommands(err).Kind != CommitDeferred || len(started) != 1 {
			t.Fatal("second boot ignored depleted commit")
		}
	})
}
