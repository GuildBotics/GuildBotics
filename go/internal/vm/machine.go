package vm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// Boot is a microVM to start from the snapshot in Snapshot, a directory of
// microsandbox snapshots, with what it is given.
type Boot struct {
	Snapshot  string
	MemoryMiB uint32
	CPUs      uint8
	Mounts    []Mount
	Network   Network
	// ScratchMiB is the size of a private directory in memory; zero is
	// ScratchMiB.
	ScratchMiB uint32
	// User is who the microVM's processes run as; "" is the image's user.
	User string
	// Setup is run as root before any other process: a microVM whose setup
	// fails does not start.
	Setup []string
	// Within is the command the host's own processes (RunGuest) run under; nil
	// for none.
	Within []string
	// Release, if set, is called once the microVM is removed: what it holds
	// on the host is held until then.
	Release func()
	// Log takes what the microVM's processes log.
	Log *slog.Logger
}

// Machine is a running microVM. Close removes it and its disks.
type Machine struct {
	sandbox *msb.Sandbox
	name    string
	clone   string
	// disks are the microVM's own disks, which go with it.
	disks []string
	// A failed create can leave a stopped sandbox without returning a handle.
	removeFailedSandbox bool
	log                 *slog.Logger
	runtime             *Runtime
	within              []string
	// stop removes the microVM and its disks.
	stop func()
	// release frees what the microVM held once it is removed.
	release func()
	closing sync.Once
}

// stopTimeout is how long a microVM, or a killed process in it, is given to stop.
const stopTimeout = 5 * time.Second

// CheckSnapshotImage checks the same image that Start will use.
func (r *Runtime) CheckSnapshotImage(ctx context.Context, path string) error {
	root, err := readRoot(path)
	if err != nil {
		return err
	}
	_, err = r.snapshotConfig(ctx, root)
	return err
}

func (r *Runtime) snapshotConfig(ctx context.Context, root root) (*msb.ImageConfig, error) {
	var err error
	var image *msb.ImageHandle
	var config *msb.ImageConfig
	if snapshotLayout == "flat" {
		detail, inspectErr := r.inspectCache(ctx, root.image, false)
		if inspectErr != nil {
			return nil, inspectErr
		}
		if detail.Config == nil {
			return nil, failure("no_config_digest", nil, "reference", root.image)
		}
		image, config = detail.ImageHandle, detail.Config
	} else {
		image, err = msb.Image.Get(ctx, root.image)
		if err == nil {
			err = r.verifyImage(image, true)
		}
	}
	if err != nil {
		return nil, err
	}
	if image.ManifestDigest() != root.digest {
		return nil, failure("snapshot_image", nil,
			"reference", root.image, "held", image.ManifestDigest(), "digest", root.digest)
	}
	return config, nil
}

// Start boots a microVM on a clone of the snapshot's disk, which no other
// microVM writes, with its network, mounts and resources set from the start.
// The boot outlives ctx: a microVM that boots after ctx is done is removed.
func (r *Runtime) Start(ctx context.Context, b Boot) (*Machine, error) {
	failed := func(err error) error {
		return runtimeFailure("start_failed", err,
			"memory_mib", strconv.FormatUint(uint64(b.MemoryMiB), 10), "cpus", strconv.Itoa(int(b.CPUs)))
	}
	root, err := readRoot(b.Snapshot)
	if err != nil {
		return nil, failed(err)
	}
	config, err := r.snapshotConfig(ctx, root)
	if err != nil {
		return nil, failed(err)
	}
	m := r.machine("guildbotics-"+randomHex(6), b.Log)
	m.stop, m.within = m.remove, b.Within
	scratch := b.ScratchMiB
	if scratch == 0 {
		scratch = ScratchMiB
	}
	removeStaleDisks(ctx, sdkVolumes(msb.ListVolumes), r.volumes(), time.Now(), m.log)
	// The named disks stay held, as the host's files, until it is removed.
	mountList := slices.Clone(b.Mounts)
	release, err := r.holdDisks(ctx, m.name, mountList)
	if err != nil {
		if ctx.Err() == nil {
			err = failed(err)
		}
		m.Close()
		if b.Release != nil {
			b.Release()
		}
		return nil, err
	}
	volumes := mounts(m.name, mountList, scratch)
	m.release = func() {
		release()
		if b.Release != nil {
			b.Release()
		}
	}
	clones := filepath.Join(filepath.Dir(b.Snapshot), "clones")
	removeStaleClones(clones, r.live, time.Now(), m.log)
	m.clone = filepath.Join(clones, m.name+cloneSuffix)
	if err = os.MkdirAll(clones, 0o700); err == nil {
		err = cloneFile(root.disk, m.clone)
	}
	if err != nil {
		m.Close()
		return nil, failed(failure("clone_failed", err, "path", root.disk))
	}
	return r.boot(ctx, m, func(ctx context.Context) error {
		sandbox, err := m.createSandbox(ctx, volumes,
			root.source(m.clone, config), msb.WithPullPolicy(msb.PullPolicyNever),
			msb.WithMemory(b.MemoryMiB), msb.WithCPUs(b.CPUs), msb.WithWorkdir("/"),
			msb.WithNetwork(b.Network.config()), msb.WithUser(b.User))
		if err != nil {
			return failed(err)
		}
		m.sandbox = sandbox
		return setUp(b.Setup, func(argv []string) (int, string, error) {
			output, err := sandbox.Exec(ctx, argv[0], argv[1:], msb.WithExecUser(rootUser))
			if err != nil {
				return 0, "", err
			}
			return output.ExitCode(), output.Stderr(), nil
		})
	})
}

// rootUser is who the host's own work in a microVM runs as.
const rootUser = "root"

// setUp turns the guest to IPv4 only, then runs setup, if any, with run,
// which answers the exit code and the standard error.
func setUp(setup []string, run func(argv []string) (int, string, error)) error {
	// The policy and the resolvers are IPv4: no tool may wait on IPv6.
	code, _, err := run([]string{"sh", "-ec", "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6"})
	if err == nil && code != 0 {
		err = failure("exit_code", nil, "code", strconv.Itoa(code))
	}
	if err != nil {
		return failure("ipv4_only_failed", err)
	}
	if len(setup) == 0 {
		return nil
	}
	code, reason, err := run(setup)
	if err == nil && code != 0 {
		err = errors.New(strings.TrimSpace(reason))
	}
	if err != nil {
		return failure("setup_failed", err)
	}
	return nil
}

// Close stops the microVM and removes it with its disks, once.
func (m *Machine) Close() {
	m.closing.Do(func() {
		m.stop()
		if m.release != nil {
			m.release()
		}
		m.runtime.forget(m.name)
	})
}

// remove stops the microVM, killing it if it has not stopped in time, and
// removes it, its own disks and its clone of the snapshot's disk, if it
// booted on one. Each step runs whatever the one before did; what fails
// is logged.
func (m *Machine) remove() {
	ctx := context.Background()
	storage := m.runtime.bootStorage()
	var steps []func() error
	if m.clone != "" {
		steps = append(steps, func() error { return os.Remove(m.clone) })
	}
	for _, disk := range m.disks {
		steps = append(steps,
			func() error { return storage.removeDisk(ctx, disk) },
			func() error { return removeVolumeLock(m.runtime.volumes(), disk) })
	}
	if m.sandbox != nil {
		steps = append([]func() error{
			func() error {
				if m.sandbox.StopWithTimeout(ctx, stopTimeout) != nil {
					return m.sandbox.Kill(ctx)
				}
				return nil
			},
			func() error { return m.sandbox.Destroy(ctx) },
			m.sandbox.Close,
		}, steps...)
	} else if m.removeFailedSandbox {
		steps = append([]func() error{func() error { return storage.destroy(ctx, m.name) }}, steps...)
	}
	for _, step := range steps {
		func() {
			defer func() {
				if p := recover(); p != nil {
					m.log.Error("microVM cleanup panicked", "vm", m.name, "panic", p)
				}
			}()
			if err := step(); err != nil && !gone(err) {
				m.log.Warn("microVM cleanup failed", "vm", m.name, "error", err)
			}
		}()
	}
}

// gone is a failure to remove what is not there.
func gone(err error) bool {
	return os.IsNotExist(err) || msb.IsKind(err, msb.ErrSandboxNotFound) || msb.IsKind(err, msb.ErrVolumeNotFound)
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
