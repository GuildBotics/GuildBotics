package executor

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/workspace"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/vm/vmtest"
)

// The real-device tests boot microVMs on this device, in a disposable
// runtime home under GUILDBOTICS_REAL_EXECUTOR_DATA. They run only while
// the owner attends, one at a time.
func onDevice(t *testing.T, role string) {
	t.Helper()
	if os.Getenv("GUILDBOTICS_REAL_DEVICE") != "1" {
		t.Skip("real_device: owner approval required; set GUILDBOTICS_REAL_DEVICE=1")
	}
	if _, ci := os.LookupEnv("CI"); ci {
		t.Fatal("real_device requires an attending owner")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the real-device executor tests run on Unix")
	}
	data := os.Getenv("GUILDBOTICS_REAL_EXECUTOR_DATA")
	if !filepath.IsAbs(data) {
		t.Fatal("disposable test data required: GUILDBOTICS_REAL_EXECUTOR_DATA, absolute")
	}
	env := basetest.NewEnv(t).With("MSB_HOME", filepath.Join(data, "msb"))
	for _, name := range []string{"GUILDBOTICS_RAM_TEST_IMAGE_NO_LOSETUP", "GUILDBOTICS_RAM_TEST_IMAGE_NO_LOOP"} {
		if value, ok := os.LookupEnv(name); ok {
			env = env.With(name, value)
		}
	}
	output, err := basetest.Command(t, role, env, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

func TestRealDeviceWorkDisksReopenWhileAnUnrelatedVMIsRunning(t *testing.T) {
	onDevice(t, "real-device-disks")
}

// workDisksReopen hands /work, a named disk and a qcow2 overlay, from one
// microVM to the next while an unrelated one runs.
func workDisksReopen(ctx context.Context, c *vmtest.Checks, home, dir string) {
	r, err := vm.Open(ctx, home, nil)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	name := fmt.Sprintf("disk-handoff-%d", os.Getpid())
	m := NewMicrosandbox(Options{Home: home, Runtime: r, Runner: name, Log: discard()})
	const sizeMiB = 128
	volume, err := m.createDisk(ctx, name, sizeMiB)
	if c.Expect(err == nil, "creating: %v", err); err != nil {
		return
	}
	defer m.removeVolumes(context.WithoutCancel(ctx), []string{name})
	seed, err := filepath.EvalSymlinks(dir)
	c.Expect(err == nil, "%v", err)
	source, err := os.ReadFile(volume)
	c.Expect(err == nil && os.WriteFile(filepath.Join(seed, workspace.CacheBase), source, 0o600) == nil, "copying: %v", err)
	overlay := filepath.Join(seed, "work.qcow2")
	_, err = workspace.CreateWorkOverlay(overlay, sizeMiB<<20)
	c.Expect(err == nil, "%v", err)
	for kind, disk := range map[string]diskMount{"named": {name: name}, "qcow2": {overlay: overlay}} {
		err := handOff(ctx, r, name+"-"+kind, disk)
		c.Expect(err == nil, "%s: %v", kind, err)
	}
}

func handOff(ctx context.Context, r *vm.Runtime, name string, disk diskMount) error {
	start := func(phase string, mounts ...vm.JobMount) (*vm.Machine, error) {
		return r.StartJob(ctx, vm.Job{
			Name: name + "-" + phase, Image: "docker.io/library/alpine:3.22", User: "0:0",
			CPUs: 1, MemoryMiB: 256, MaxDuration: 90 * time.Second, Mounts: mounts, Log: discard(),
		})
	}
	run := func(m *vm.Machine, script string) error {
		code, stderr, err := m.Run(ctx, []string{"/bin/sh", "-ec", script})
		if err == nil && code != 0 {
			err = fmt.Errorf("%d: %s", code, stderr)
		}
		return err
	}
	prep, err := start("prep", disk.mount("/work"))
	if err != nil {
		return err
	}
	err = run(prep, "echo prepared >/work/marker; sync")
	var unrelated *vm.Machine
	if err == nil {
		unrelated, err = start("unrelated")
	}
	prep.Close()
	if err != nil {
		return err
	}
	defer unrelated.Close()
	job, err := start("job", disk.mount("/work"))
	if err != nil {
		return err
	}
	err = run(job, `test "$(cat /work/marker)" = prepared`)
	job.Close()
	if err != nil {
		return fmt.Errorf("the job did not read the prepared /work: %w", err)
	}
	if err := run(unrelated, "true"); err != nil {
		return fmt.Errorf("the unrelated microVM stopped during the handoff: %w", err)
	}
	return nil
}

func TestRealDeviceRAMWorkspaceInMicroVMs(t *testing.T) {
	onDevice(t, "real-device-memory")
}

const verifyAndWrite = `
            set -eu
            test "$(id -u):$(id -g)" = 1000:1000
            test ! -x /.branvil-ram-return
            test ! -x /branvil-cache
            grep -q ' /work/demo .* - overlay ' /proc/self/mountinfo
            grep -q ' /tmp .* - tmpfs ' /proc/self/mountinfo
            test "$(cat demo/input)" = original
            test "$(cat demo/deleted)" = remove
            test ! -e demo/current
            echo updated > demo/input
            rm demo/deleted
            test ! -e demo/deleted
            echo current > demo/current
            echo 'fixture output is ready'
        `

// ramCase is a job of the RAM workspace's run on a real device.
type ramCase struct {
	name, command string
	expected      Outcome
}

// ramWorkspaceInMicroVMs runs jobs with and without a RAM workspace, each
// starting from the cache the one before kept.
func ramWorkspaceInMicroVMs(ctx context.Context, c *vmtest.Checks, home, dir string) {
	r, err := vm.Open(ctx, home, nil)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	m := NewMicrosandbox(Options{Home: home, Runtime: r, Runner: fmt.Sprintf("ram-test-%d", os.Getpid()), Log: discard()})
	root, err := filepath.EvalSymlinks(dir)
	c.Expect(err == nil, "%v", err)
	published := filepath.Join(root, "seed", "cache.raw")
	tree, err := workspace.TreeFromIndex(nil)
	c.Expect(err == nil, "%v", err)
	config := ci.DefaultExecutorConfig()
	limits := config.Limits()
	var cacheData *uint64
	var diskIdentity, ramIdentity string
	noLosetup, hasNoLosetup := os.LookupEnv("GUILDBOTICS_RAM_TEST_IMAGE_NO_LOSETUP")
	noLoop, hasNoLoop := os.LookupEnv("GUILDBOTICS_RAM_TEST_IMAGE_NO_LOOP")
	cancelled := Outcome{Kind: Cancelled}
	for _, k := range []ramCase{
		{"seed", "mkdir demo; echo original > demo/input; echo remove > demo/deleted; echo stale > demo/old.xml", ExitedWith(0)},
		{"success", verifyAndWrite, ExitedWith(0)},
		{"failure", "exit 7", ExitedWith(7)},
		{"timeout", "sleep 600 & wait", Outcome{Kind: TimedOut}},
		{"cancel", "sleep 600 & wait", cancelled},
		{"miss", verifyAndWrite, ExitedWith(0)},
		{"miss-restore", `set -e; test "$(cat demo/input)" = updated; test ! -e demo/deleted; test "$(cat demo/current)" = current`, ExitedWith(0)},
		{"cold", "set -e; test ! -e demo; mkdir demo; echo current > demo/current", ExitedWith(0)},
		{"cold-restore", `set -e; test "$(cat demo/current)" = current; test ! -e demo/input`, ExitedWith(0)},
		{"unsupported", `set -e; test "$(cat demo/input)" = original; echo disk > demo/current`, ExitedWith(0)},
		{"no-losetup", verifyAndWrite, ExitedWith(0)},
		{"no-loop", `set -e; test "$(cat demo/input)" = original; echo disk > demo/current`, ExitedWith(0)},
	} {
		image := "guildbotics/agent-environment:dev"
		switch {
		case k.name == "no-losetup" && !hasNoLosetup, k.name == "no-loop" && !hasNoLoop:
			continue
		case k.name == "no-losetup":
			image = noLosetup
		case k.name == "no-loop":
			image = noLoop
		}
		is := func(names ...string) bool { return strings.Contains(" "+strings.Join(names, " ")+" ", " "+k.name+" ") }
		seed := k.name == "seed"
		active := !is("seed", "unsupported", "cold", "no-loop")
		returnsChanges := is("success", "failure", "timeout", "miss", "no-losetup")
		saveCache := is("seed", "failure", "timeout", "cancel", "miss", "cold", "miss-restore", "cold-restore", "no-losetup", "no-loop")
		commands := []string{`printf 'fixture identity HOME=%s USER=%s LOGNAME=%s\n' "${HOME-<unset>}" "${USER-<unset>}" "${LOGNAME-<unset>}"`}
		if is("failure", "timeout", "cancel") {
			commands = append(commands, verifyAndWrite)
		}
		if k.name == "no-losetup" {
			commands = append(commands, "! command -v losetup")
		}
		commands = append(commands, k.command)
		attemptDir := filepath.Join(root, k.name)
		io, work := filepath.Join(attemptDir, "io"), filepath.Join(attemptDir, "work")
		for _, d := range []string{io, work} {
			c.Expect(os.MkdirAll(d, 0o700) == nil, "%s", d)
		}
		c.Expect(emptyTar(filepath.Join(io, Checkout)) == nil, "no checkout")
		base := ""
		if !is("seed", "cold") {
			source := published
			switch k.name {
			case "miss-restore":
				source = filepath.Join(root, "miss", "cache.raw")
			case "cold-restore":
				source = filepath.Join(root, "cold", "cache.raw")
			}
			base = filepath.Join(attemptDir, "base.raw")
			c.Expect(os.Link(source, base) == nil, "%s: no cache to start from", k.name)
		}
		job := &ci.JobDef{Name: "ram-test", Image: image, Commands: commands, TmpfsMiB: new(uint32(64)),
			Cache: &ci.CacheDef{Paths: []string{"demo"}}}
		if !seed {
			paths := []string{"demo"}
			if k.name == "unsupported" {
				paths = []string{"demo/input"}
			}
			job.RAMWorkspace = &ci.RAMWorkspace{Paths: paths, MaxMiB: 64}
			job.Artifacts = []ci.ArtifactDef{{Name: "test", Paths: []string{"demo/"}}}
		}
		timeout := uint64(30)
		if k.name == "timeout" {
			timeout = 15
		}
		cacheDisk := filepath.Join(attemptDir, "cache.raw")
		run := &JobRun{
			AttemptID: k.name, Job: job, CPUs: 1, MemoryMiB: 1536, RAMLimits: &limits, WorkQuotaMiB: 64,
			TimeoutSecs: timeout, IO: io, CacheBase: base, CacheDisk: cacheDisk, Tree: tree, CacheData: cacheData,
			ExactCache: is("success", "unsupported", "miss-restore", "cold-restore"), SaveCache: saveCache, Work: work,
		}
		if !exists(base) {
			run.CacheBase = ""
		}
		text, outcome := runLogged(ctx, m, run, k.name == "cancel")
		c.Expect(outcome == k.expected, "%s: %+v\n%s", k.name, outcome, text)
		c.Expect(strings.Contains(text, "RAM workspace enabled") == active, "%s: %s", k.name, text)
		if k.name == "no-loop" {
			c.Expect(strings.Contains(text, "ext4 loop-mount probe failed"), "%s: %s", k.name, text)
		}
		if seed || k.name == "success" {
			spaces := run.Resources.Spaces
			c.Expect(spaces != nil && spaces.Tmp != nil && spaces.Tmp.Limit == 64<<20 && spaces.Work != nil && spaces.Work.Limit == 64<<20, "%s: missing workspace limits: %+v", k.name, spaces)
			c.Expect(spaces != nil && ((seed && spaces.RAM == nil) || (!seed && spaces.RAM != nil && spaces.RAM.Limit == 64<<20 && spaces.RAM.Peak > 0)), "%s: RAM usage: %+v", k.name, spaces)
			identity := ""
			for line := range strings.SplitSeq(text, "\n") {
				if rest, ok := strings.CutPrefix(line, "fixture identity "); ok {
					identity = rest
				}
			}
			c.Expect(identity != "", "missing job identity in %s: %s", k.name, text)
			if seed {
				diskIdentity = identity
			} else {
				ramIdentity = identity
			}
		}
		read := func(name string) string {
			data, _ := os.ReadFile(filepath.Join(work, name))
			return string(data)
		}
		switch {
		case seed:
			c.Expect(run.KeptData != nil, "%s kept nothing: %s", k.name, text)
			// Its cache image is the one the next jobs start from.
			cacheData = run.KeptData
		case returnsChanges:
			c.Expect(read("demo/current") == "current\n" && read("demo/input") == "updated\n" &&
				!exists(filepath.Join(work, "demo/deleted")) && !exists(filepath.Join(work, "demo/old.xml")), "%s: %s", k.name, text)
		case k.name == "cold":
			c.Expect(strings.Contains(text, "no cache was restored") && read("demo/current") == "current\n", "%s", text)
		case k.name == "cancel":
			c.Expect(!exists(filepath.Join(work, "demo/current")), "%s", text)
		case is("unsupported", "no-loop"):
			c.Expect(strings.Contains(text, "using disk") && read("demo/current") == "disk\n", "%s: %s", k.name, text)
		}
		c.Expect((run.KeptData != nil) == is("seed", "miss", "cold", "no-losetup", "no-loop"), "%s: %s", k.name, text)
		if !seed {
			c.Expect(isFile(cacheDisk) == (run.KeptData != nil), "%s: %s", k.name, text)
		}
	}
	c.Expect(diskIdentity == ramIdentity, "job identity changed with RAM workspace: %q, %q", diskIdentity, ramIdentity)
}

// runLogged runs job and returns its log; with stopAtOutput, it stops the
// job once it says its output is ready.
func runLogged(ctx context.Context, m *Microsandbox, job *JobRun, stopAtOutput bool) (string, Outcome) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	log := make(chan []byte)
	text := make(chan string)
	go func() {
		var all strings.Builder
		for bytes := range log {
			all.Write(bytes)
			if stopAtOutput && strings.Contains(all.String(), "\nfixture output is ready\n") {
				stop()
			}
		}
		text <- all.String()
	}()
	outcome := m.Run(ctx, job, log)
	close(log)
	return <-text, outcome
}

// emptyTar writes an archive without members at path.
func emptyTar(path string) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(tar.NewWriter(file).Close(), file.Close())
}
