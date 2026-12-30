package vm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/vm/vmtest"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// pullImages pulls a tag from a registry, then the tag's next version, the
// first by its digest, and has a build pull its image; then loads an image
// held under two spellings of its tag again.
func pullImages(ctx context.Context, c *vmtest.Checks, home, root string) {
	proxy := httptest.NewServer(http.NotFoundHandler())
	defer proxy.Close()
	c.Expect(os.Setenv("HTTP_PROXY", proxy.URL) == nil, "setting the proxy")
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer server.Close()
	r, err := OpenBuilder(ctx, home, vmtest.Bundle, os.LookupEnv)
	c.Expect(err == nil, "opening: %v", err)
	if err != nil {
		return
	}
	at := strings.TrimPrefix(server.URL, "http://")
	reference := at + "/test/pulled:1"
	// push puts a version at reference and tells the registry's digest of
	// its manifest.
	push := func(file, content string) (string, string) {
		layer, err := vmtest.ImageArchive(filepath.Join(root, file), "test/pushed:1", content)
		image, _ := tarball.ImageFromPath(filepath.Join(root, file), nil)
		tag, _ := name.ParseReference(reference)
		if err == nil {
			err = remote.Write(tag, image)
		}
		var digest string
		if err == nil {
			head, headErr := remote.Head(tag)
			if err = headErr; err == nil {
				digest = head.Digest.String()
			}
		}
		c.Expect(err == nil, "pushing %s: %v", file, err)
		return layer, digest
	}
	held := func(what string) map[string]string {
		images, err := vmtest.Images(ctx)
		c.Expect(err == nil, "%s: %v", what, err)
		return images
	}
	repository := at + "/test/pulled"

	first, d1 := push("v1.tar", "one\n")
	// The first pull names both the tag and the digest, as the image the
	// clients are built in is: no other spelling's cache entry stands in.
	both := reference + "@" + d1
	c.Expect(r.PullImage(ctx, both) == nil, "pulling by the tag and the digest")
	detail, err := r.InspectImage(ctx, both, true)
	c.Expect(err == nil && detail != nil && detail.ManifestDigest == d1, "not held by the tag and the digest: %v", err)
	c.Expect(r.PullImage(ctx, reference) == nil, "pulling the first version")
	images := held("first")
	c.Expect(images[reference] == d1 && images[repository+"@"+d1] == d1, "the first version is not held at the registry's manifest %s: %v", d1, images)
	second, d2 := push("v2.tar", "two\n")
	c.Expect(r.PullImage(ctx, reference) == nil, "pulling the next version")
	images = held("next")
	c.Expect(images[reference] == d2 && images[repository+"@"+d2] == d2, "the tag is not on the next version %s: %v", d2, images)
	// The tag moved on: nothing holds the first version but its digest.
	c.Expect(r.SweepImages(ctx, nil) == nil, "sweeping")
	c.Expect(!vmtest.Layer(home, first) && vmtest.Layer(home, second), "the sweep kept the wrong version")
	// A version pulled by its digest is held as that digest names it.
	c.Expect(r.PullImage(ctx, repository+"@"+d1) == nil, "pulling the first version by its digest")
	c.Expect(held("by digest")[repository+"@"+d1] == d1, "the first version is not held by its digest: %v", held("by digest"))

	// A build pulls an image this device does not hold before its microVM
	// boots, which the runtime here, a stand-in, cannot.
	dir := filepath.Join(root, "snapshots")
	c.Expect(os.MkdirAll(dir, 0o700) == nil, "no directory")
	built := at + "/test/built:1"
	_, err = vmtest.ImageArchive(filepath.Join(root, "built.tar"), "test/pushed:1", "built\n")
	if err == nil {
		image, _ := tarball.ImageFromPath(filepath.Join(root, "built.tar"), nil)
		tag, _ := name.ParseReference(built)
		err = remote.Write(tag, image)
	}
	c.Expect(err == nil, "pushing the built image: %v", err)
	for _, image := range []string{built, at + "/test/absent:1"} {
		_, err = r.BuildSnapshot(ctx, Build{Dir: dir, Image: image, Pull: true, MemoryMiB: 512, CPUs: 1, Log: discard(),
			Name: func(string) string { return "unused" }, Output: func(string) {}})
		failure, _ := errors.AsType[*Failure](err)
		c.Expect(failure != nil && failure.Key == runtimeKeys+"build_start_failed", "building on %s: %v", image, err)
	}
	c.Expect(held("built")[built] != "", "the build did not pull its image: %v", held("built"))
	c.Expect(strings.Contains(err.Error(), at+"/test/absent:1"), "a failed pull does not name the image: %v", err)
	server.Close()

	// A load moves every spelling of the tag it loads, and no other tag.
	for i, file := range []string{"alias-1.tar", "alias-2.tar"} {
		_, err := vmtest.ImageArchive(filepath.Join(root, file), "test/alias:1", file)
		c.Expect(err == nil, "%s: %v", file, err)
		var tags []string
		if i == 0 {
			tags = []string{"docker.io/test/alias:1"}
		}
		_, err = r.LoadImage(ctx, filepath.Join(root, file), tags)
		c.Expect(err == nil, "loading %s: %v", file, err)
		images := held(file)
		c.Expect(images["test/alias:1"] != "" && images["docker.io/test/alias:1"] == images["test/alias:1"],
			"loading %s left the spellings apart: %v", file, images)
		c.Expect(images[reference] == d2, "loading %s moved another tag: %v", file, images)
	}
	if snapshotLayout == "flat" {
		// A held manifest may have been reserialized by the image store.
		// Only the tag's original digest is registered in the inventory.
		metaPath := filepath.Join(home, "cache", "manifests", vmtest.Sha([]byte(reference))[7:]+".json")
		raw, err := os.ReadFile(metaPath)
		var meta map[string]any
		if err != nil || json.Unmarshal(raw, &meta) != nil {
			c.Expect(false, "reading manifest metadata: %v", err)
			return
		}
		manifest := jsontext.Value(meta["raw_manifest_json"].(string))
		c.Expect(manifest.Indent() == nil && vmtest.Sha(manifest) != d2, "reserializing the manifest")
		meta["raw_manifest_json"] = string(manifest)
		update := func() {
			data, err := json.Marshal(meta)
			c.Expect(err == nil && os.WriteFile(metaPath, data, 0o600) == nil, "updating the cached metadata")
		}
		update()
		for _, ref := range []string{reference, "test/alias:1"} {
			original := held(ref)[ref]
			if ref == "test/alias:1" {
				c.Expect(vmtest.LegacyCache(home, ref) == nil, "legacy alias")
			}
			local := original
			if ref == reference {
				local = vmtest.Sha(manifest)
			}
			// The stand-in cannot boot, but the SDK must have prepared the
			// exact held disk before trying, with the registry offline.
			path := filepath.Join(home, "cache", "flat", "refs", strings.ReplaceAll(local, ":", "_")+".json")
			count := 0
			for i := range 3 {
				if i == 2 {
					c.Expect(os.WriteFile(path, []byte("{}"), 0o600) == nil, "damaging the flat reference")
				}
				_, err = r.BuildSnapshot(ctx, Build{Dir: dir, Image: ref, MemoryMiB: 512, CPUs: 1, Log: discard(),
					Name: func(string) string { return "unused" }, Output: func(string) {}})
				data, read := os.ReadFile(path)
				var disk struct {
					Manifest string `json:"manifest_digest"`
					Size     uint64 `json:"virtual_size_bytes"`
				}
				images := held(ref)
				c.Expect(read == nil && json.Unmarshal(data, &disk) == nil && disk.Manifest == local && disk.Size > 0 &&
					images[ref] == original, "preparing %s: %v (%v)", ref, read, err)
				if i == 1 {
					c.Expect(len(images) == count, "a warm build added another image reference: %v", images)
				}
				count = len(images)
			}
		}
		var doc map[string]any
		if err := json.Unmarshal(manifest, &doc); err != nil {
			c.Expect(false, "manifest: %v", err)
			return
		}
		for _, descriptor := range []any{doc["config"], doc["layers"].([]any)[0]} {
			entry := descriptor.(map[string]any)
			digest := entry["digest"]
			entry["digest"] = vmtest.Sha([]byte("changed"))
			changed, _ := json.Marshal(doc)
			meta["raw_manifest_json"] = string(changed)
			update()
			_, err = r.BuildSnapshot(ctx, Build{Dir: dir, Image: reference, Pull: true, MemoryMiB: 512, CPUs: 1, Log: discard()})
			key, _ := commandKey(errors.Unwrap(err))
			c.Expect(key == "build_image_changed", "changed descriptor: %v", err)
			entry["digest"] = digest
		}
	}
}

func TestAPulledOrLoadedImageIsHeldByItsDigestAndEverySpellingOfItsTag(t *testing.T) {
	t.Parallel()
	vmtest.InRole(t, "pull")
}
