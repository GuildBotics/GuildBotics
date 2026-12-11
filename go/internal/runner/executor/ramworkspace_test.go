package executor

import (
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/runner/ci"
)

// The supervisor the guest runs is the Rust runner's, byte for byte, while
// both runners exist.
func TestTheSupervisorIsTheRustRunners(t *testing.T) {
	t.Parallel()
	rust, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "crates", "gb-runner", "src", "runner", "executor", "ram_workspace.py"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rust) != supervisor {
		t.Error("ram_workspace.py differs from the Rust runner's copy")
	}
}

func fixtureRAM(returned string) *ramWorkspace {
	return &ramWorkspace{
		config: &ci.RAMWorkspace{Paths: []string{"target"}, MaxMiB: 64}, returned: returned, quotaMiB: 128, cache: true,
	}
}

func TestCacheVolumeIsRequestedOnlyAfterTheGuestAsksForIt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		ram := fixtureRAM(dir)
		path := filepath.Join(dir, "volume.raw")
		created := 0
		create := func() *jobDisk {
			created++
			if err := os.WriteFile(path, []byte("cache image"), 0o600); err != nil {
				t.Error(err)
			}
			return &jobDisk{"cache", path}
		}
		if outcome, err := ram.runWithCache(func() Outcome { return ExitedWith(7) }, create); outcome != ExitedWith(7) || err != nil || created != 0 {
			t.Fatalf("%+v, %v, created %d", outcome, err, created)
		}
		release := make(chan struct{})
		type result struct {
			outcome Outcome
			err     error
		}
		results := make(chan result)
		go func() {
			outcome, err := ram.runWithCache(func() Outcome { <-release; return ExitedWith(0) }, create)
			results <- result{outcome, err}
		}()
		mark := func(name, content string) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		mark("cache.requested", "")
		if created != 0 {
			t.Error("the cache was created before the commands succeeded")
		}
		// The commands succeeded: the cache is created while the microVM runs.
		mark("exit", "0")
		if image, err := os.ReadFile(filepath.Join(dir, cacheImage)); created != 1 || string(image) != "cache image" {
			t.Errorf("created %d: %q, %v", created, image, err)
		}
		close(release)
		if r := <-results; r.outcome != ExitedWith(0) || r.err != nil {
			t.Errorf("%+v", r)
		}
	})
}

func TestRAMFitsInsideTheVMAndTheRunnerBudget(t *testing.T) {
	t.Parallel()
	machine := ci.Machine{LogicalCPUs: 8, TotalMemoryMiB: 20_000, AvailableMemoryMiB: 18_000}
	ram := ci.RAMWorkspace{Paths: []string{"output"}, MaxMiB: 4608}
	config := ci.DefaultExecutorConfig()
	limits := config.Limits()
	limits.MaxJobs = 2
	allows := func(vm uint64) bool { return ram.MemoryAllows(new(uint32(2048)), vm, limits, &machine) }
	if !allows(8192) || !allows(7680) || allows(7679) || allows(6144) {
		t.Error("the VM's own budget")
	}
	limits.MaxJobs = 3
	if allows(8192) {
		t.Error("three slots")
	}
	limits.MaxJobs = 2
	machine.AvailableMemoryMiB = 10_191
	if allows(8192) {
		t.Error("10191 MiB available")
	}
	machine.AvailableMemoryMiB = 10_192
	if !allows(8192) {
		t.Error("10192 MiB available")
	}
	machine.Commit = &ci.CommitMemory{AvailableMiB: 10_191, StartedAttempts: []string{}}
	if allows(8192) {
		t.Error("10191 MiB to commit")
	}
}

func TestSuccessfulRAMCacheCollectionCanFinishAfterTheCommandDeadline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ram := fixtureRAM(dir)
	exit := func(code string) {
		if err := os.WriteFile(filepath.Join(dir, "exit"), []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(at string, ram *ramWorkspace, hasArtifacts bool, flush time.Duration, flushes bool, cancelled Outcome) {
		t.Helper()
		if got, ok := flushTime(ram, hasArtifacts); got != flush && flushes || ok != flushes {
			t.Errorf("%s: flush %v, %v", at, got, ok)
		}
		if got := cancelledOutcome(ram, hasArtifacts); got != cancelled {
			t.Errorf("%s: cancelled %+v", at, got)
		}
	}
	stopped := Outcome{Kind: Cancelled}
	check("no RAM workspace", nil, false, 0, false, stopped)
	check("running", ram, false, timeoutFlush, true, stopped)
	exit("7")
	check("failed", ram, false, timeoutFlush, true, stopped)
	exit("0")
	check("succeeded", ram, false, helperSecs*time.Second, true, ExitedWith(0))
	check("succeeded with artifacts", ram, true, helperSecs*time.Second, true, stopped)
	if vmTimeoutSecs(30, ram) != 30+helperSecs+60 || vmTimeoutSecs(30, nil) != 90 {
		t.Error("the microVM's time limit")
	}
}
