package hubcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/clientrelease"
	"guildbotics/go/internal/vm"
)

// clientBuildTimeout bounds one preparation of the image and the clients.
const clientBuildTimeout = 30 * time.Minute

// clientImage is what the clients are built in: Go at the version of go.mod
// and the C compilers scripts/build-client.sh takes from PATH. They come from
// one day of the Debian archive, no older than the Go image: the digest of its
// signed index fixes every package's version and digest.
var clientImage = environment.Recipe{
	Image: "golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e",
	Steps: []environment.Step{{Label: "compilers", Script: `rm -rf /etc/apt/sources.list.d
echo "deb https://snapshot.debian.org/archive/debian/20261219T203502Z bookworm main" > /etc/apt/sources.list
apt-get update
echo "77737fa4b34f2693e982cc9ee35736816c35a7778fc2d326cc1bbf5b301fe1aa  $(echo /var/lib/apt/lists/*_InRelease)" | sha256sum -c -
apt-get install -y --no-install-recommends gcc-mingw-w64-x86-64
if [ "$(uname -m)" != x86_64 ]; then
    apt-get install -y --no-install-recommends gcc-x86-64-linux-gnu libc6-dev-amd64-cross
fi
rm -rf /var/lib/apt/lists/*`}},
}

// hubClients publishes this build's clients for systems and for those the
// build of commit previous published, building the ones that are missing. With
// previous, it withdraws the others: an interrupted update to this build may
// have published one the owner has turned off since.
func (e cliEntry) hubClients(ctx context.Context, systems []string, previous string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, clientBuildTimeout)
	defer cancel()
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	before := ""
	if previous != "" {
		if before, err = clientrelease.Version(previous); err != nil {
			return err
		}
	}
	lock, err := base.HoldLock(filepath.Join(data, "client-build.lock"), clientBuildTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	version := base.BuildVersion()
	var missing []protocol.ClientTarget
	for _, target := range protocol.ClientTargets {
		wanted := slices.Contains(systems, target.System) || before != "" && clientrelease.Published(data, before, target)
		published := clientrelease.Published(data, version, target)
		if wanted && !published {
			missing = append(missing, target)
		} else if !wanted && published && before != "" {
			if err := clientrelease.Withdraw(data, version, target); err != nil {
				return err
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	// The lock keeps it to one build; a killed one leaves it to the next.
	out := filepath.Join(data, ".clients")
	if err := errors.Join(os.RemoveAll(out), os.Mkdir(out, 0o700)); err != nil {
		return err
	}
	defer os.RemoveAll(out)
	for _, target := range missing {
		fmt.Fprintf(e.stdout, "[client %s]\n", target.System)
		var log tail
		if err := buildClient(ctx, data, target.System, out, e.language, io.MultiWriter(e.stdout, &log)); err != nil {
			return errors.New(base.T(e.language, "cli.server.client_build_failed", "system", target.System,
				"reason", strings.TrimSpace(environment.Spoken(err, e.language)+"\n"+string(log))))
		}
		binary, err := os.ReadFile(filepath.Join(out, target.System))
		if err != nil {
			return err
		}
		if err := clientrelease.Publish(data, version, target, binary); err != nil {
			return err
		}
	}
	return nil
}

// tail keeps the end of what is written to it.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	const limit = 2000
	*t = append(*t, p...)
	if len(*t) > limit {
		*t = bytes.Clone((*t)[len(*t)-limit:])
	}
	return len(p), nil
}

// buildClient builds system's client from this build's source tree as
// out/<system>. A Mac builds its own with its compiler, without the Darwin
// headers of another supplier. Every other one is built in a microVM of its
// own runtime home: this build may bring another version of the runtime than
// the one the running Hub uses.
var buildClient = func(ctx context.Context, data, system, out, language string, output io.Writer) error {
	source := base.SourceRoot()
	if runtime.GOOS == "darwin" && system == "macos" {
		cmd := exec.CommandContext(ctx, filepath.Join(source, "scripts", "build-client.sh"), system, filepath.Join(out, system))
		cmd.Stdout, cmd.Stderr = output, output
		return cmd.Run()
	}
	// A short name: the runtime's socket paths under it must stay within the
	// system's limit.
	home := filepath.Join(data, "build")
	r, err := (&microVMs{home: home}).open(ctx)
	if err != nil {
		return err
	}
	show := func(text string) { _, _ = io.WriteString(output, text) }
	resources := config.DefaultResources()
	name := clientImage.Name("")
	status, err := environment.ReadSnapshotStatus(home, name)
	if err != nil {
		return err
	}
	snapshot := status.Path
	if status.State != environment.SnapshotReady {
		if snapshot, err = environment.BuildSnapshot(ctx, home, name, language, func(ctx context.Context, dir string) (string, error) {
			return r.BuildSnapshot(ctx, vm.Build{
				Dir: dir, Steps: clientImage.Steps, Name: clientImage.Name, Image: clientImage.Image, Pull: true,
				MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs, Nameservers: deviceResolvers(),
				Home: "/root", Output: show, Log: slog.Default(),
			})
		}); err != nil {
			return err
		}
		if _, err := environment.PruneSnapshots(home, name, nil, func(path string) (bool, error) {
			return true, r.RemoveSnapshot(ctx, path)
		}); err != nil {
			return err
		}
		if err := r.SweepImages(ctx, []string{environment.SnapshotsDir(home)}); err != nil {
			return err
		}
	}
	machine, err := r.Start(ctx, vm.Boot{
		Snapshot: snapshot, MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs,
		Mounts: []vm.Mount{
			{Guest: "/source", Host: source, Readonly: true},
			{Guest: "/out", Host: out, QuotaMiB: 1024},
			{Guest: "/cache", Volume: "client-build-cache", QuotaMiB: 16384},
		},
		Network: vm.Network{Unrestricted: true, Nameservers: deviceResolvers()},
		Log:     slog.Default(),
	})
	if err != nil {
		return err
	}
	defer machine.Close()
	code, err := machine.RunScript(ctx, `export PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=local
export GOCACHE=/cache/build GOMODCACHE=/cache/mod ZIG_HOME=/cache/zig ZIG_GLOBAL_CACHE_DIR=/cache/zig-cache
/source/scripts/build-client.sh `+system+" /out/"+system, "/root", show)
	if err == nil && code != 0 {
		err = fmt.Errorf("build-client.sh: exit %d", code)
	}
	return err
}

// runHubClients builds system's client as a process of its own: a process
// has one microVM runtime home, and the server's is the members'. Its output
// goes to the Hub's log, and its error tells why it failed.
func runHubClients(ctx context.Context, program, system string) error {
	cmd := exec.CommandContext(ctx, program, "server", "hub-clients", "--system", system)
	var reason bytes.Buffer
	cmd.Stdout, cmd.Stderr = os.Stderr, &reason
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 30 * time.Second
	if err := cmd.Run(); err != nil {
		if text := strings.TrimSpace(strings.TrimPrefix(reason.String(), "Error: ")); text != "" {
			return errors.New(text)
		}
		return err
	}
	return nil
}
