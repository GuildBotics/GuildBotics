package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// The remote runner's pinned runtime, installed before taking any work.

const runtimeReleases = "https://github.com/superradcompany/microsandbox/releases/download"

// runtimeAsset is a release asset, where it is placed and its sha256.
type runtimeAsset struct{ asset, path, hash string }

var windowsRuntime = [2]runtimeAsset{
	{"msb-windows-x86_64.exe", "bin/msb.exe", "05f8fc16dcd0a680a87b9c18c8cd28ab97f63e4a42e9c97cd6b2ef63750e78ac"},
	{"libkrunfw-windows-x86_64.dll", "lib/libkrunfw.dll", "3a9d045972633a3a4cccff1afa57bc6036c0febb0f20ceff4561bb06a5013435"},
}

var linuxRuntime = [2]runtimeAsset{
	{"msb-linux-x86_64", "bin/msb", "bb2eca72f33bd845c65c7f693d4e12a2e1c0bab3d6c931aef84af6173b15fc5e"},
	{"libkrunfw-linux-x86_64.so", "lib/libkrunfw.so", "2b7ac057570c7b83ea418ddb88e5b6f1767427c3bf341837cc47123fdc83e161"},
}

var macRuntime = [2]runtimeAsset{
	{"msb-darwin-aarch64", "bin/msb", "5f2392c9ff838fb6df111d9c178592b5362c57eb29401ebdb0f04c6d58fed1ac"},
	{"libkrunfw-darwin-aarch64.dylib", "lib/libkrunfw.5.dylib", "ffce321daf9a1d17c4d6fe6d54104ccce45815630ae6daa81e281050d8055da7"},
}

type runnerTarget struct {
	os    string
	files [2]runtimeAsset
}

func targetFor(platform string) runnerTarget {
	switch platform {
	case "windows/amd64":
		return runnerTarget{"windows", windowsRuntime}
	case "linux/amd64":
		return runnerTarget{"linux", linuxRuntime}
	case "darwin/arm64":
		return runnerTarget{"darwin", macRuntime}
	}
	return runnerTarget{}
}

func (m Machine) target() runnerTarget {
	if m.runnerTarget != nil {
		return *m.runnerTarget
	}
	return targetFor(runtime.GOOS + "/" + runtime.GOARCH)
}

func digestMatches(data []byte, expected string) bool {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == expected
}

func runtimeInstalled(root string, files [2]runtimeAsset) bool {
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(root, file.path))
		if err != nil || !digestMatches(data, file.hash) {
			return false
		}
	}
	return true
}

// prepareRuntime installs this OS's pinned runtime under root and returns
// it as the files ("msb" and "libkrunfw") vm.Open places.
func (target runnerTarget) prepareRuntime(ctx context.Context, root, language string, transport http.RoundTripper) (fs.FS, error) {
	files := target.files
	err := prepareRuntimeFrom(ctx, root, language, files, runtimeReleases+"/v"+vm.Version(), transport)
	return placedRuntime{root, files}, err
}

// prepareRuntimeFrom returns only a fully verified runtime; an interrupted
// install stays retryable.
func prepareRuntimeFrom(ctx context.Context, root, language string, files [2]runtimeAsset, release string, transport http.RoundTripper) error {
	mismatch := errors.New(base.T(language, "cli.server.runner_runtime_invalid"))
	lock, err := base.HoldLock(filepath.Join(root, "install.lock"), base.SharedWriteTimeout)
	if err != nil {
		return err
	}
	defer lock.Release()
	if !runtimeInstalled(root, files) {
		client := &http.Client{Transport: transport, Timeout: 600 * time.Second}
		// Verify both downloads before changing the installation.
		var downloads [2][]byte
		for i, file := range files {
			if downloads[i], err = download(ctx, client, release+"/"+file.asset); err != nil {
				return err
			}
			if !digestMatches(downloads[i], file.hash) {
				return mismatch
			}
		}
		if err := base.AtomicWriteMode(filepath.Join(root, files[0].path), downloads[0], 0o755); err != nil {
			return err
		}
		if err := base.AtomicWrite(filepath.Join(root, files[1].path), downloads[1]); err != nil {
			return err
		}
	}
	versionCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := base.Command(versionCtx, filepath.Join(root, files[0].path), []string{"--version"}, []string{}, root).Output()
	if err != nil || strings.TrimSpace(string(out)) != "msb "+vm.Version() {
		return mismatch
	}
	// The Linux release uses an unversioned file name; the SDK expects its
	// ABI file name.
	firmware := vm.RuntimeFiles(root)[1]
	if firmware != filepath.Join(root, files[1].path) {
		if placed, err := os.ReadFile(firmware); err != nil || !digestMatches(placed, files[1].hash) {
			data, err := os.ReadFile(filepath.Join(root, files[1].path))
			if err == nil {
				err = base.AtomicWrite(firmware, data)
			}
			return err
		}
	}
	return nil
}

func download(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if err := checked(res); err != nil {
		return nil, err
	}
	return io.ReadAll(res.Body)
}

// placedRuntime is the installed runtime as vm.Open takes it.
type placedRuntime struct {
	root  string
	files [2]runtimeAsset
}

func (p placedRuntime) Open(name string) (fs.File, error) {
	switch name {
	case "msb":
		return os.Open(filepath.Join(p.root, p.files[0].path))
	case "libkrunfw":
		return os.Open(filepath.Join(p.root, p.files[1].path))
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}
