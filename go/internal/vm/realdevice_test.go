//go:build unix

package vm

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/vm/vmtest"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// The real-device tests boot microVMs on this device. They run only while
// the owner attends, one at a time, each in a test binary bound to the
// runtime home it uses.
var realDeviceRoles = map[string]func() int{
	"real-device-ci-store":    func() int { return vmtest.Checked(sharedImageStore) },
	"real-device-large-stdin": func() int { return vmtest.Checked(largeStdin) },
	"real-device-copy-disk":   func() int { return vmtest.Checked(copyDisk) },
	"real-device-owner-exit":  func() int { return vmtest.Checked(ownerExit) },
	"real-device-owner":       holdSyntheticLogin,
}

// realDevice skips t unless the owner asked for real-device tests, which
// never run under CI.
func realDevice(t *testing.T) {
	t.Helper()
	if os.Getenv("GUILDBOTICS_REAL_DEVICE") != "1" {
		t.Skip("real_device: owner approval required; set GUILDBOTICS_REAL_DEVICE=1")
	}
	if _, ci := os.LookupEnv("CI"); ci {
		t.Fatal("real_device requires an attending owner")
	}
}

// verification is the runtime home that built the snapshot of the
// disposable verification root, and that snapshot: the one built in its
// workspace. A microVM boots from a snapshot only in a runtime that holds
// the snapshot's image.
func verification(t *testing.T) (home, snapshot string) {
	t.Helper()
	root := os.Getenv("GUILDBOTICS_REAL_DEVICE_ROOT")
	if root == "" {
		t.Fatal("verification root required: GUILDBOTICS_REAL_DEVICE_ROOT")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	home = os.Getenv("GUILDBOTICS_REAL_DEVICE_RUNTIME")
	if !filepath.IsAbs(home) {
		t.Fatal("the runtime home that built the snapshot required: GUILDBOTICS_REAL_DEVICE_RUNTIME")
	}
	dir := filepath.Join(root, "workspace", ".guildbotics", "local", "agent_environment", "snapshots")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var built []string
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), "guildbotics-")
		if !ok || len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" || !entry.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, entry.Name()+".failed")); errors.Is(err, os.ErrNotExist) {
			built = append(built, filepath.Join(dir, entry.Name()))
		}
	}
	if len(built) != 1 {
		t.Fatalf("build the snapshot from this checkout first: %v", built)
	}
	return home, built[0]
}

// onDevice runs role in a test binary bound to the runtime home, with arg.
func onDevice(t *testing.T, role, home, arg string) {
	t.Helper()
	env := basetest.NewEnv(t).With("MSB_HOME", home)
	output, err := basetest.Command(t, role, env, arg).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

// deviceLog shows what the microVMs' processes log to the attending owner.
func deviceLog() *slog.Logger { return slog.New(slog.NewTextHandler(os.Stderr, nil)) }

func TestRealDeviceIsolatedCommandUsesTheCIImageStore(t *testing.T) {
	realDevice(t)
	data := os.Getenv("GUILDBOTICS_REAL_EXECUTOR_DATA")
	if !filepath.IsAbs(data) {
		t.Fatal("disposable test data required: GUILDBOTICS_REAL_EXECUTOR_DATA, absolute")
	}
	dir, err := os.MkdirTemp(data, "gb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	onDevice(t, "real-device-ci-store", filepath.Join(data, "msb"), dir)
}

// sharedImageStore captures a snapshot in dir, twice, from a microVM on an
// image the CI image store holds, sweeps the images, and runs a command
// on the snapshot.
func sharedImageStore(ctx context.Context, c *vmtest.Checks, home, dir string) {
	r, err := Open(ctx, home, nil)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	const image = "docker.io/library/alpine:3.22"
	held, err := msb.Image.Get(ctx, image)
	if c.Expect(err == nil, "the image is not held: %v", err); err != nil {
		return
	}
	manifest := held.ManifestDigest()
	lock, err := base.TryLock(filepath.Join(dir, SnapshotBuildLock))
	if c.Expect(lock != nil, "the build lock: %v", err); lock == nil {
		return
	}
	// A build captures this way, also in place of an earlier snapshot.
	const name = "guildbotics-shared-store-test"
	path := filepath.Join(dir, name)
	for i := range 2 {
		built, err := r.BuildSnapshot(ctx, Build{
			Dir: dir, Image: image, MemoryMiB: 512, CPUs: 1, Log: deviceLog(),
			Name: func(string) string { return name }, Output: func(string) {},
		})
		c.Expect(err == nil && built == path, "capture %d: %s %v", i, built, err)
	}
	lock.Release()
	err = r.SweepImages(ctx, []string{dir})
	c.Expect(err == nil, "sweeping: %v", err)
	held, err = msb.Image.Get(ctx, image)
	c.Expect(err == nil && held.ManifestDigest() == manifest, "the image went with the sweep: %v", err)
	var reply struct {
		Result string `json:"result"`
	}
	m, err := r.Start(ctx, Boot{Snapshot: path, MemoryMiB: 512, CPUs: 1, Log: deviceLog()})
	if err == nil {
		var ended Ended
		ended, err = m.Exec(ctx, Process{
			Argv: []string{"sh", "-ec", `printf '%s\n' '{"result":"shared image"}'`}, Cwd: "/",
		}, Stop{})
		m.Close()
		if err == nil {
			err = json.Unmarshal(ended.Reply, &reply)
		}
	}
	c.Expect(r.RemoveSnapshot(ctx, path) == nil, "removing the snapshot")
	c.Expect(err == nil && reply.Result == "shared image", "the command: %q %v", reply.Result, err)
}

func TestRealDeviceLargeStdinReachesAllGuestProcessEntries(t *testing.T) {
	realDevice(t)
	home, snapshot := verification(t)
	onDevice(t, "real-device-large-stdin", home, snapshot)
}

// largeStdin gives more than 5 MiB of input to a process through each way
// a process runs in a microVM.
func largeStdin(ctx context.Context, c *vmtest.Checks, home, snapshot string) {
	r, err := Open(ctx, home, nil)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	m, err := r.Start(ctx, Boot{Snapshot: snapshot, MemoryMiB: 4096, CPUs: 2, Log: deviceLog()})
	if c.Expect(err == nil, "starting: %v", err); err != nil {
		return
	}
	defer m.Close()
	data := make([]byte, 5<<20+73)
	for i := range data {
		data[i] = byte((i*31 + i/251) % 256)
	}
	sum := sha256.Sum256(data)
	expected := hex.EncodeToString(sum[:]) + "\n"
	argv := []string{"python3", "-c", "import hashlib,sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())"}
	probe, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	// A process that ends before its input does is not a failure.
	for _, input := range [][]byte{nil, data} {
		for range 100 {
			if _, err := m.Capture(probe, []string{"true"}, input, nil, 1024); err != nil {
				c.Expect(false, "a process that reads no input: %v", err)
				return
			}
		}
	}
	p := Process{Argv: argv, Cwd: "/", Stdin: data}
	ended, err := m.Exec(probe, p, Stop{})
	c.Expect(err == nil && ended.Code == 0 && string(ended.Reply) == expected, "exec: %d %q %v", ended.Code, ended.Reply, err)
	output, err := m.Capture(probe, argv, data, nil, 1024)
	c.Expect(err == nil && string(output) == expected, "capture: %q %v", output, err)
	ended, err = m.private(probe, p, Dialogue{Output: func([]byte) {}})
	c.Expect(err == nil && ended.Code == 0 && string(ended.Reply) == expected, "private: %d %q %v", ended.Code, ended.Reply, err)
	guest, err := m.RunGuest(probe, GuestProcess{Argv: argv, Cwd: "/", Stdin: data, Limit: 1024},
		nil, time.Now().Add(30*time.Second), nil)
	c.Expect(err == nil && guest.Code == 0 && string(guest.Stdout) == expected, "guest process: %d %q %v", guest.Code, guest.Stdout, err)
}

func TestRealDeviceCopyDiskExceeds64MiBAndIsRemovedWithTheVM(t *testing.T) {
	realDevice(t)
	home, snapshot := verification(t)
	onDevice(t, "real-device-copy-disk", home, snapshot)
}

// copyDiskProbe writes more than the 64 MiB of a directory in memory to a
// client's copy, which is on a disk of its own, while a read-only empty
// directory stays in memory.
const copyDiskProbe = `
import os, subprocess
from pathlib import Path
copy = Path('/work-copy')
assert os.stat(copy).st_dev != os.stat('/').st_dev
assert subprocess.check_output(['stat', '-f', '-c', '%T', str(copy)]).strip() != b'tmpfs'
assert subprocess.check_output(['stat', '-f', '-c', '%T', '/work-empty']).strip() == b'tmpfs'
empty = os.statvfs('/work-empty')
assert empty.f_blocks * empty.f_frsize == 64 * 1024 * 1024
with (copy / 'build-output').open('wb') as output:
    for _ in range(65):
        output.write(b'x' * (1024 * 1024))
    output.flush()
    os.fsync(output.fileno())
assert (copy / 'build-output').stat().st_size == 65 * 1024 * 1024
print('copy disk verified')
`

func copyDisk(ctx context.Context, c *vmtest.Checks, home, snapshot string) {
	r, err := Open(ctx, home, nil)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	// As the environment plans a client's writable copy and a read-only
	// command's empty directory.
	mounts := []Mount{{Guest: "/work-copy", QuotaMiB: 16 * 1024}, {Guest: "/work-empty", Readonly: true}}
	m, err := r.Start(ctx, Boot{Snapshot: snapshot, MemoryMiB: 4096, CPUs: 2, Mounts: mounts, Log: deviceLog()})
	if c.Expect(err == nil, "starting: %v", err); err != nil {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	ended, err := m.private(probe, Process{Argv: []string{"python3", "-c", copyDiskProbe}, Cwd: "/work-copy"},
		Dialogue{Output: func([]byte) {}})
	m.Close()
	c.Expect(err == nil && ended.Code == 0 && string(ended.Reply) == "copy disk verified\n",
		"the copy disk probe: %d %q %v", ended.Code, ended.Reply, err)
	left, err := r.VolumeKeys(ctx, m.name+"-")
	c.Expect(err == nil && len(left) == 0, "disks left with the VM: %v %v", left, err)
}

func TestRealDeviceOwnerExitStopsTheVM(t *testing.T) {
	realDevice(t)
	home, snapshot := verification(t)
	onDevice(t, "real-device-owner-exit", home, snapshot)
}

// ownerExit kills an owner process while its microVM holds a synthetic
// login in memory, after checking no form of it is on the runtime's disks,
// and expects the microVM to go with it.
func ownerExit(ctx context.Context, c *vmtest.Checks, home, snapshot string) {
	executable, err := os.Executable()
	if c.Expect(err == nil, "%v", err); err != nil {
		return
	}
	owner := exec.Command(executable, snapshot)
	owner.Env = []string{"GB_TEST_ROLE=real-device-owner", "MSB_HOME=" + home,
		"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}
	owner.Stderr = os.Stderr
	stdout, err := owner.StdoutPipe()
	if err == nil {
		err = owner.Start()
	}
	if c.Expect(err == nil, "starting the owner: %v", err); err != nil {
		return
	}
	holding := make(chan string, 1)
	go func() {
		defer close(holding)
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if name, ok := strings.CutPrefix(lines.Text(), "owner-holds-login:"); ok {
				holding <- name
				return
			}
		}
	}()
	var name string
	select {
	case name = <-holding:
	case <-time.After(120 * time.Second):
	}
	if name == "" {
		_ = owner.Process.Kill()
		_ = owner.Wait()
		c.Expect(false, "the owner exited or did not start a VM before the synthetic login was in memory")
		return
	}
	c.Expect(strings.HasPrefix(name, "guildbotics-"), "the owner's VM is %s", name)
	clones := filepath.Join(filepath.Dir(snapshot), "clones")
	scanned := privateDisk(home, clones, diskCanary, []string{syntheticLogin})
	c.Expect(owner.Process.Kill() == nil, "killing the owner")
	waited := owner.Wait()
	status, _ := owner.ProcessState.Sys().(syscall.WaitStatus)
	r, err := Open(ctx, home, nil)
	c.Expect(err == nil, "opening: %v", err)
	ended := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		_, err := msb.GetSandbox(ctx, name)
		if msb.IsKind(err, msb.ErrSandboxNotFound) {
			ended = true
			break
		}
		if err != nil {
			c.Expect(false, "cannot inspect the owner probe's VM: %v", err)
			break
		}
	}
	if !ended {
		if vm, err := msb.GetSandbox(ctx, name); err == nil {
			_ = vm.Kill(ctx)
			_ = vm.Destroy(ctx)
			fmt.Fprintf(os.Stderr, "sandbox status before fixture cleanup: %v\n", vm.Status())
		}
	}
	// The killed owner removed neither its /tmp disk nor its clone of the
	// snapshot's disk. The synthetic login was on a directory in memory.
	if r != nil {
		_ = r.RemoveVolume(ctx, tmpDisk(name))
	}
	_ = os.Remove(filepath.Join(clones, name+".raw"))
	c.Expect(status.Signaled() && status.Signal() == syscall.SIGKILL, "the owner exited before it was killed: %v", waited)
	c.Expect(ended, "the VM outlived the killed owner")
	c.Expect(scanned == nil, "%v", scanned)
}

// holdSyntheticLogin starts a microVM that holds a synthetic login in
// memory and a positive control on its disk, tells its name, and keeps
// it, owned by this process, while the test scans the disks.
func holdSyntheticLogin() int {
	ctx := context.Background()
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		return 1
	}
	r, err := Open(ctx, os.Getenv("MSB_HOME"), nil)
	if err != nil {
		return fail("opening: %v", err)
	}
	m, err := r.Start(ctx, Boot{
		Snapshot: os.Args[1], MemoryMiB: 4096, CPUs: 2, Log: deviceLog(),
		Mounts: []Mount{{Guest: "/run/owner-probe"}},
	})
	if err != nil {
		return fail("starting: %v", err)
	}
	ended, err := m.private(ctx, Process{
		Argv: []string{"sh", "-ec", `test "$(stat -f -c %T /run/owner-probe)" = tmpfs; cat > /run/owner-probe/login; ` +
			`printf %s "$GB_DISK_CANARY" > /var/tmp/owner-positive-control; sync; printf 'ready\n'`},
		Cwd: "/", Env: map[string]string{"GB_DISK_CANARY": diskCanary}, Stdin: []byte(syntheticLogin),
	}, Dialogue{Output: func([]byte) {}})
	if err != nil || ended.Code != 0 || string(ended.Reply) != "ready\n" {
		m.Close()
		return fail("holding the login: %d %q %v", ended.Code, ended.Reply, err)
	}
	fmt.Printf("owner-holds-login:%s\n", m.name)
	for {
		time.Sleep(time.Hour)
	}
}
