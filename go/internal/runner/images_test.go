package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/vm/vmtest"

	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// The image cache is driven by a test binary re-run per runtime home, the
// one its process is bound to, without booting a microVM.
func TestMain(m *testing.M) {
	basetest.Main(m, map[string]func() int{
		"hub-collects":       func() int { return vmtest.Checked(hubCollectsOldVersions) },
		"concurrent-install": func() int { return vmtest.Checked(concurrentInstall) },
		"legacy-cache":       func() int { return vmtest.Checked(legacyCache) },
	})
}

// imageArchive writes under root a docker-save archive of tag whose
// content is version, and tells its path and configuration digest.
func imageArchive(c *vmtest.Checks, root, tag, version string) (string, string) {
	path := filepath.Join(root, version+".tar")
	_, err := vmtest.ImageArchive(path, tag, version)
	c.Expect(err == nil, "writing %s: %v", path, err)
	image, err := tarball.ImageFromPath(path, nil)
	if c.Expect(err == nil, "reading %s: %v", path, err); err != nil {
		return path, ""
	}
	config, err := image.ConfigName()
	c.Expect(err == nil, "the configuration of %s: %v", path, err)
	return path, config.String()
}

func hubCollectsOldVersions(ctx context.Context, c *vmtest.Checks, home, root string) {
	log := slog.New(slog.DiscardHandler)
	hub, _ := (&Settings{MsbHome: home, MemberSnapshots: []string{filepath.Join(home, "member-snapshots")}, RuntimeFiles: vmtest.Bundle, Log: log}).microsandbox(ctx, "test")
	lock, err := hub.LockImages(ctx, true, nil)
	if c.Expect(err == nil, "locking: %v", err); err != nil {
		return
	}
	v1, _ := imageArchive(c, root, "test/image:dev", "1")
	_, err = hub.Load(ctx, v1)
	c.Expect(err == nil, "loading the first version: %v", err)
	images, err := hub.Images(ctx)
	if c.Expect(err == nil && len(images) > 0, "the images: %v %v", images, err); len(images) == 0 {
		return
	}
	first := images[len(images)-1]
	pin := "docker.io/test/image@" + first.Digest

	v2, _ := imageArchive(c, root, "docker.io/test/image:dev", "2")
	_, err = hub.Load(ctx, v2)
	c.Expect(err == nil, "loading the next version: %v", err)
	inspect := func(reference string) *executor.ImageInfo {
		held, err := hub.Inspect(ctx, reference)
		c.Expect(err == nil, "inspecting %s: %v", reference, err)
		return held
	}
	current := inspect(first.Reference)
	alias := inspect("docker.io/test/image:dev")
	if c.Expect(current != nil && alias != nil, "the tag is gone: %v %v", current, alias); current == nil || alias == nil {
		return
	}
	c.Expect(current.Digest != first.Digest, "the tag stays on the first version")
	c.Expect(alias.ConfigDigest == current.ConfigDigest, "the spellings of the tag differ: %+v %+v", alias, current)
	c.Expect(inspect(pin) != nil, "the first version is not pinned")

	lock.Release()
	hub.Collect(ctx)
	c.Expect(inspect(pin) == nil, "the runner kept the first version")
	held := inspect(first.Reference)
	c.Expect(held != nil && held.Digest == current.Digest, "the runner collected the current version: %+v", held)
}

func TestHubRunnerCollectsSupersededImages(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "hub-collects")
}

// concurrentInstall synchronizes the cache with a server that installs
// another version of the archive's tag, under the image lock, while the
// archive downloads.
func concurrentInstall(ctx context.Context, c *vmtest.Checks, home, root string) {
	ms, _ := (&Settings{MsbHome: home, RuntimeFiles: vmtest.Bundle, Log: slog.New(slog.DiscardHandler)}).
		microsandbox(ctx, "test")
	archive, digest := imageArchive(c, root, "test/image:dev", "1")
	replacement, current := imageArchive(c, root, "test/image:dev", "2")
	data, err := os.ReadFile(archive)
	c.Expect(err == nil, "reading the archive: %v", err)
	sum := sha256.Sum256(data)
	saved := ci.Archive{
		ID:     hex.EncodeToString(sum[:]),
		Images: []ci.Image{{Reference: "test/image:dev", Architecture: ci.Architecture(), Digest: digest}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/runner/images", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.MarshalWrite(w, []ci.Archive{saved})
	})
	mux.HandleFunc("GET /api/v1/runner/images/{id}", func(w http.ResponseWriter, r *http.Request) {
		lock, err := ms.LockImages(r.Context(), true, nil)
		if c.Expect(err == nil, "locking: %v", err); err == nil {
			_, err = ms.Load(r.Context(), replacement)
			c.Expect(err == nil, "installing the next version: %v", err)
			lock.Release()
		}
		_, _ = io.Copy(w, bytes.NewReader(data))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	err = NewAPI(server.URL, "unused", nil).SyncImages(ctx, ms)
	c.Expect(err == nil, "synchronizing: %v", err)
	held, err := ms.Inspect(ctx, "test/image:dev")
	c.Expect(err == nil && held != nil && held.ConfigDigest == current,
		"the download replaced the installed version %s: %+v %v", current, held, err)
}

// A version installed while an archive downloads is not overwritten by it.
func TestADownloadCannotOverwriteAConcurrentlyInstalledVersion(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "concurrent-install")
}

func TestSyncReloadsLegacyCacheOnce(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "legacy-cache")
}

func legacyCache(ctx context.Context, c *vmtest.Checks, home, root string) {
	ms, _ := (&Settings{MsbHome: home, RuntimeFiles: vmtest.Bundle, Log: slog.New(slog.DiscardHandler)}).microsandbox(ctx, "test")
	const tag = "test/image:dev"
	archive, digest := imageArchive(c, root, tag, "1")
	_, err := ms.Load(ctx, archive)
	c.Expect(err == nil, "load: %v", err)
	if err = vmtest.LegacyCache(home, tag); err != nil {
		c.Expect(false, "%v", err)
		return
	}
	inv, err := ms.Inventory(ctx)
	c.Expect(err == nil && len(inv.Images) == 0 && strings.Contains(inv.Detail, tag), "legacy inventory: %+v %v", inv, err)
	resolve := func() (string, error) {
		d, lock, err := ms.ResolveImage(ctx, &ci.JobDef{Image: tag}, nil)
		if lock != nil {
			lock.Release()
		}
		return d, err
	}
	_, err = resolve()
	c.Expect(err != nil, "resolved legacy cache")
	data, err := os.ReadFile(archive)
	c.Expect(err == nil, "archive: %v", err)
	sum := sha256.Sum256(data)
	saved := ci.Archive{ID: hex.EncodeToString(sum[:]), Images: []ci.Image{{Reference: tag, Architecture: ci.Architecture(), Digest: digest}}}
	var downloads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/runner/images", func(w http.ResponseWriter, _ *http.Request) { _ = json.MarshalWrite(w, []ci.Archive{saved}) })
	mux.HandleFunc("GET /api/v1/runner/images/"+saved.ID, func(w http.ResponseWriter, _ *http.Request) {
		if downloads.Add(1) > 1 {
			_, _ = w.Write(data)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	api := NewAPI(server.URL, "unused", nil)
	err = api.SyncImages(ctx, ms)
	c.Expect(err != nil && strings.Contains(err.Error(), tag), "bad download: %v", err)
	for range 2 {
		err = api.SyncImages(ctx, ms)
		c.Expect(err == nil, "retry: %v", err)
		got, err := resolve()
		c.Expect(err == nil && got == digest, "resolved %q: %v", got, err)
	}
	c.Expect(downloads.Load() == 2, "downloads: %d", downloads.Load())
}
