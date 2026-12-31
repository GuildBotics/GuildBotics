package vm

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// Runtime is the microVM runtime this process runs its microVMs with.
type Runtime struct {
	home    string
	tracked tracked
	storage *bootStorage
}

// opened is the runtime home of this process: the SDK finds it through
// MSB_HOME, which it reads at its first call.
var opened struct {
	sync.Mutex
	home string
	// Keep the last active pool reachable so GC cannot unlink SQLite's WAL
	// index during the next inspection. Idle connections can expire, so
	// each cleanup replaces it after its first successful catalog access.
	catalog atomic.Pointer[msb.LocalContext]
}

// OpenBuilder opens a runtime for snapshot builds. The SDK's registry
// client consults process proxy settings even for literal loopback IPs.
func OpenBuilder(ctx context.Context, home string, files fs.FS, lookup base.LookupEnv) (*Runtime, error) {
	if snapshotLayout == "flat" {
		excluded, ok := lookup("NO_PROXY")
		if !ok {
			excluded, _ = lookup("no_proxy")
		}
		if err := os.Setenv("NO_PROXY", "127.0.0.1,"+excluded); err != nil {
			return nil, failure("not_placed", err, "home", home)
		}
	}
	return Open(ctx, home, files)
}

// Open binds this process to the runtime under home, placing it there from
// files ("msb" and "libkrunfw") unless it is placed at this SDK's version,
// and removes what microVMs no process removed left there. Nil files place
// nothing. A process has one runtime home.
func Open(ctx context.Context, home string, files fs.FS) (*Runtime, error) {
	opened.Lock()
	defer opened.Unlock()
	if opened.home == "" {
		if err := os.Setenv("MSB_HOME", home); err != nil {
			return nil, failure("not_placed", err, "home", home)
		}
		opened.home = home
	} else if opened.home != home {
		panic("vm: the runtime is at " + opened.home + ", not " + home)
	}
	config := msb.RuntimeConfig{Home: home}
	if err := place(ctx, config, files); err != nil {
		return nil, err
	}
	resolved, err := msb.ResolveRuntime(config)
	if err != nil {
		return nil, failure("not_installed", nil)
	}
	if !strings.HasPrefix(resolved.MSBPath, home+string(filepath.Separator)) {
		return nil, failure("not_placed", failure("runtime_elsewhere", nil, "path", resolved.MSBPath), "home", home)
	}
	// Its disks are not encrypted by the runtime: no other account reads them.
	if err := os.Chmod(home, 0o700); err != nil {
		return nil, failure("not_placed", err, "home", home)
	}
	if _, err := localCatalog(); err != nil {
		return nil, failure("not_placed", err, "home", home)
	}
	r := &Runtime{home: home}
	removeExecLogs(home, slog.Default())
	removeStaleDisks(ctx, sdkVolumes, r.volumes(), time.Now(), slog.Default())
	return r, nil
}

// Resolve the destination anew on every call to preserve the SDK's
// configuration and catalog file checks.
func localCatalog() (*msb.LocalContext, error) {
	catalog, err := msb.ConfiguredContext()
	if err != nil {
		return nil, err
	}
	local, ok := catalog.(*msb.LocalContext)
	if !ok {
		return nil, failure("backend_not_local", nil, "kind", string(catalog.Kind()))
	}
	return local, nil
}

func listVolumes(ctx context.Context) ([]*msb.Volume, error) {
	catalog, err := localCatalog()
	if err != nil {
		return nil, err
	}
	volumes, err := catalog.Volumes().List(ctx)
	// A cancelled open may never have initialized the new pool.
	if err == nil {
		opened.catalog.Store(catalog)
	}
	return volumes, err
}

// Install downloads the runtime this SDK pins and installs it under home,
// replacing what is there.
func Install(ctx context.Context, home string) error {
	_, err := msb.InstallRuntime(ctx, msb.RuntimeConfig{Home: home}, msb.InstallOptions{Version: msb.SDKVersion(), Force: true})
	return err
}

// place installs files under config.Home unless its version file names this
// SDK's version, and writes that file once they are placed.
func place(ctx context.Context, config msb.RuntimeConfig, files fs.FS) error {
	version := filepath.Join(config.Home, "version")
	placed, _, err := base.ReadIfPresent(version)
	if err != nil {
		return failure("not_placed", err, "home", config.Home)
	}
	if files == nil || string(placed) == msb.SDKVersion() && msb.IsRuntimeInstalled(config) {
		return nil
	}
	notPlaced := func(err error) error { return failure("not_placed", err, "home", config.Home) }
	if err := os.MkdirAll(config.Home, 0o700); err != nil {
		return notPlaced(err)
	}
	staged, err := os.MkdirTemp(config.Home, ".staged-")
	if err != nil {
		return notPlaced(err)
	}
	defer os.RemoveAll(staged)
	if !msb.IsRuntimeInstalled(config) {
		// The runtime places its files only where neither of them is.
		for _, path := range RuntimeFiles(config.Home) {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return notPlaced(err)
			}
		}
	}
	for name, as := range map[string]string{"msb": msbExecutable(), "libkrunfw": libkrunfw()} {
		data, err := fs.ReadFile(files, name)
		if err == nil {
			err = os.WriteFile(filepath.Join(staged, as), data, 0o755)
		}
		if err != nil {
			return notPlaced(err)
		}
	}
	if _, err := msb.InstallRuntime(ctx, config, msb.InstallOptions{
		Source: msb.InstallSourceDirectory, SourcePath: staged, Version: msb.SDKVersion(), Force: true,
	}); err != nil {
		return notPlaced(err)
	}
	if err := base.AtomicWrite(version, []byte(msb.SDKVersion())); err != nil {
		return notPlaced(err)
	}
	return nil
}

// RuntimeFiles are where the runtime under home has its executable and its
// firmware library.
func RuntimeFiles(home string) [2]string {
	return [2]string{filepath.Join(home, "bin", msbExecutable()), filepath.Join(home, "lib", libkrunfw())}
}

// msbExecutable is the runtime executable's name the SDK installs from a
// directory.
func msbExecutable() string {
	if runtime.GOOS == "windows" {
		return "msb.exe"
	}
	return "msb"
}

// Home is the runtime home this process runs its microVMs with.
func (r *Runtime) Home() string { return r.home }

// libkrunfw is the firmware library's name the SDK installs from a directory.
func libkrunfw() string {
	switch runtime.GOOS {
	case "darwin":
		return "libkrunfw.5.dylib"
	case "windows":
		return "libkrunfw.dll"
	}
	return "libkrunfw.so.5.6.1"
}

// Version is the version of the runtime this build places.
func Version() string { return msb.SDKVersion() }
