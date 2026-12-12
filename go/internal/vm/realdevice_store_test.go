package vm

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/vm/vmtest"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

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

// onDevice runs role in a test binary bound to the runtime home, with arg.
func onDevice(t *testing.T, role, home, arg string) {
	t.Helper()
	// The Windows runtime stages its guest bootstrap in a temporary file.
	env := basetest.NewEnv(t).With("MSB_HOME", home, "TMP", t.TempDir())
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
	r, err := OpenBuilder(ctx, home, nil, os.LookupEnv)
	if c.Expect(err == nil, "opening: %v", err); err != nil {
		return
	}
	const image = "docker.io/library/alpine:3.22"
	held, err := msb.Image.Get(ctx, image)
	if c.Expect(err == nil, "the image is not held: %v", err); err != nil {
		return
	}
	manifest := held.ManifestDigest()
	// A build captures this way, also in place of an earlier snapshot.
	const name = "guildbotics-shared-store-test"
	path := filepath.Join(dir, name)
	for i := range 2 {
		lock, err := base.TryLock(filepath.Join(dir, SnapshotBuildLock))
		if c.Expect(lock != nil, "the build lock: %v", err); lock == nil {
			return
		}
		built, err := r.BuildSnapshot(ctx, Build{
			Dir: dir, Image: image, MemoryMiB: 512, CPUs: 1, Log: deviceLog(),
			Home: "/root", Steps: []BuildStep{{Script: "echo original >/snapshot-marker; echo \"$PATH\" >/snapshot-path"}},
			Name: func(string) string { return name }, Output: func(string) {},
		})
		lock.Release()
		c.Expect(err == nil && built == path, "capture %d: %s %v", i, built, err)
		if err != nil {
			return
		}
		err = r.SweepImages(ctx, []string{dir})
		c.Expect(err == nil, "sweeping: %v", err)
		held, err = msb.Image.Get(ctx, image)
		c.Expect(err == nil && held.ManifestDigest() == manifest, "the image went with the sweep: %v", err)
		checkIsolatedBoots(ctx, c, r, path)
	}
	c.Expect(r.RemoveSnapshot(ctx, path) == nil, "removing the snapshot")
}

func checkIsolatedBoots(ctx context.Context, c *vmtest.Checks, r *Runtime, path string) {
	for i := range 2 {
		m, err := r.Start(ctx, Boot{Snapshot: path, MemoryMiB: 512, CPUs: 1, Log: deviceLog()})
		if err != nil {
			c.Expect(false, "boot %d: %v", i, err)
			break
		}
		ended, err := m.Exec(ctx, Process{
			Argv: []string{"sh", "-ec", `test "$PATH" = "$(cat /snapshot-path)"; cat /snapshot-marker; echo changed >/snapshot-marker`}, Cwd: "/",
		}, Stop{})
		m.Close()
		c.Expect(err == nil && ended.Code == 0 && string(ended.Reply) == "original\n",
			"boot %d: %q %v", i, ended.Reply, err)
	}
}
