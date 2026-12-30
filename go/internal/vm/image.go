package vm

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// ImageLock, a file of the runtime home, is held while an image is loaded,
// or until a microVM holds the image it boots on, so that a sweep removes
// neither meanwhile. A CI job holds it shared, from checking its image
// until its microVM boots, so that no load re-points the tag meanwhile.
const ImageLock = "images.lock"

// imageLockWait is how long an image load or a boot waits for ImageLock.
const imageLockWait = 10 * time.Minute

// holdImages waits for ImageLock while ctx lasts, imageLockWait at most.
func (r *Runtime) holdImages(ctx context.Context) (*base.FileLock, error) {
	path := filepath.Join(r.home, ImageLock)
	deadline := time.Now().Add(imageLockWait)
	for {
		lock, err := base.TryLock(path)
		if err != nil || lock != nil {
			return lock, err
		}
		if !time.Now().Before(deadline) {
			return nil, &base.LockTimeoutError{Path: path}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// bootHoldingImages boots m by create while holding ImageLock, until the
// microVM holds its image: a sweep could otherwise remove it. The lock goes
// with the boot, which outlives ctx, so a caller that leaves once create
// started does not release it, and one that leaves before boots nothing.
func (r *Runtime) bootHoldingImages(ctx context.Context, m *Machine, create func(context.Context) error) (*Machine, error) {
	lock, err := r.holdImages(ctx)
	if err != nil {
		return nil, err
	}
	return r.boot(ctx, m, func(ctx context.Context) error {
		defer lock.Release()
		return create(ctx)
	})
}

// DigestReference is whether reference pins a manifest digest rather than
// naming a tag.
func DigestReference(reference string) bool { return strings.Contains(reference, "@sha256:") }

// HeldImage is an image this device holds: its reference, the digest of
// its configuration, and its size when the runtime knows it.
type HeldImage struct {
	Reference    string
	ConfigDigest string
	Size         *int64
}

// eligibleImage is whether an image a workspace may declare: named, not the
// default one, and for this device's architecture.
func eligibleImage(reference, defaultImage, architecture, device string) bool {
	return reference != defaultImage && !DigestReference(reference) && architecture == device
}

func (r *Runtime) manifestPath(canonical string) string {
	return filepath.Join(r.home, "cache", "manifests", strings.TrimPrefix(blobDigest(canonical), "sha256:")+".json")
}

// The SDK catalog and the cache used to boot are updated separately.
// Never select an image or discard its old pin while they disagree.
func (r *Runtime) verifyImage(image *msb.ImageHandle, requireOCI bool) error {
	ref, err := name.ParseReference(image.Reference())
	if err != nil {
		return err
	}
	canonical := ref.Name()
	// Name drops the tag of a reference that also pins a digest. The SDK keeps it.
	if tagged, digest, pinned := strings.Cut(image.Reference(), "@"); pinned {
		if tag, err := name.NewTag(tagged, name.WithDefaultTag("")); err == nil && tag.TagStr() != "" {
			canonical = tag.Name() + "@" + digest
		}
	}
	// The SDK spells Docker Hub without the index prefix.
	if rest, ok := strings.CutPrefix(canonical, "index.docker.io/"); ok {
		canonical = "docker.io/" + rest
	}
	data, err := os.ReadFile(r.manifestPath(canonical))
	var cached struct {
		Digest   string `json:"manifest_digest"`
		PullAuth string `json:"pull_auth"`
	}
	if err == nil {
		err = json.Unmarshal(data, &cached)
	}
	if err != nil {
		return failure("image_cache_unreadable", err, "reference", image.Reference())
	}
	if cached.Digest == "" || cached.Digest != image.ManifestDigest() {
		return failure("image_cache_mismatch", nil, "reference", image.Reference())
	}
	// Anonymous PullPolicyNever accepts local archives and anonymous pulls.
	// Older SDKs did not record the origin. Only a fresh import can establish it.
	if requireOCI && cached.PullAuth != "local_archive" && cached.PullAuth != "anonymous" {
		return failure("image_cache_origin", nil, "reference", image.Reference())
	}
	return nil
}

// ImageNeedsReload identifies a consistent cache entry that anonymous
// sandboxes cannot reuse. Other inspection failures must stay visible.
func ImageNeedsReload(err error) bool {
	f, ok := errors.AsType[*Failure](err)
	return ok && f.Key == runtimeKeys+"image_cache_origin"
}

// SnapshotUsesOCI reports whether member snapshots boot with an OCI image.
const SnapshotUsesOCI = snapshotLayout != "flat"

func (r *Runtime) inspectCache(ctx context.Context, reference string, requireOCI bool) (*msb.ImageDetail, error) {
	detail, err := msb.Image.Inspect(ctx, reference)
	if err != nil {
		return nil, err
	}
	if err = r.verifyImage(detail.ImageHandle, requireOCI); err != nil {
		return nil, err
	}
	return detail, nil
}

// Images are the images for architecture this device holds that a workspace
// may declare instead of defaultImage, each with a configuration digest.
func (r *Runtime) Images(ctx context.Context, defaultImage, architecture string) ([]HeldImage, error) {
	failed := func(err error) error { return failure("images_failed", err) }
	handles, err := msb.Image.List(ctx)
	if err != nil {
		return nil, failed(err)
	}
	var held []HeldImage
	for _, handle := range handles {
		if !eligibleImage(handle.Reference(), defaultImage, handle.Architecture(), architecture) {
			continue
		}
		detail, err := r.inspectCache(ctx, handle.Reference(), SnapshotUsesOCI)
		if ImageNeedsReload(err) {
			continue
		}
		if err != nil {
			return nil, failed(err)
		}
		if !eligibleImage(detail.Reference(), defaultImage, detail.Architecture(), architecture) {
			continue
		}
		if detail.Config != nil && detail.Config.Digest != "" {
			held = append(held, HeldImage{handle.Reference(), detail.Config.Digest, handle.SizeBytes()})
		}
	}
	return held, nil
}

// HeldImageDigest is the configuration digest of the image reference this
// device holds for architecture, empty when it holds none a workspace may
// declare. It neither pulls the image nor boots a microVM.
func (r *Runtime) HeldImageDigest(ctx context.Context, reference, defaultImage, architecture string) (string, error) {
	images, err := r.Images(ctx, defaultImage, architecture)
	for _, image := range images {
		if image.Reference == reference {
			return image.ConfigDigest, nil
		}
	}
	return "", err
}

// unregistered are the references the image the runtime holds as
// reference is yet to be held under: its manifest pinned by digest, which
// keeps it removable once the tag moves on, and the other spellings of the
// tag, which the runtime keeps apart but boots alike.
func (r *Runtime) unregistered(ctx context.Context, reference string, held []*msb.ImageHandle) ([]string, error) {
	if DigestReference(reference) {
		return nil, nil
	}
	tag, err := name.ParseReference(reference)
	if err != nil {
		return nil, err
	}
	detail, err := r.inspectCache(ctx, reference, true)
	if err != nil {
		return nil, err
	}
	manifest := detail.ManifestDigest()
	repository := reference
	if at := strings.LastIndexByte(reference, ':'); at > strings.LastIndexByte(reference, '/') {
		repository = reference[:at]
	}
	holds := map[string]string{}
	for _, image := range held {
		holds[image.Reference()] = image.ManifestDigest()
	}
	var extra []string
	if pin := repository + "@" + manifest; holds[pin] != manifest {
		extra = append(extra, pin)
	}
	for alias, at := range holds {
		if alias == reference || DigestReference(alias) || at == manifest {
			continue
		}
		if spelled, err := name.ParseReference(alias); err == nil && spelled.Name() == tag.Name() {
			extra = append(extra, alias)
		}
	}
	return extra, nil
}

// PullImage fetches reference from its registry anonymously, for Linux on
// this device's CPU, and loads it as LoadImage does, so the runtime also
// holds it by its digest and the tag's other spellings.
func (r *Runtime) PullImage(ctx context.Context, reference string) error {
	lock, err := r.holdImages(ctx)
	if err != nil {
		return failure("pull_failed", err, "reference", reference)
	}
	defer lock.Release()
	return r.PullImageHeld(ctx, reference)
}

// PullImageHeld pulls reference as PullImage does, under ImageLock, which the
// caller holds exclusively. The image goes through an OCI layout, which keeps the
// registry's manifest, named by the reference.
func (r *Runtime) PullImageHeld(ctx context.Context, reference string) error {
	pulled := func(err error) error { return failure("pull_failed", err, "reference", reference) }
	ref, err := name.ParseReference(reference)
	if err != nil {
		return pulled(err)
	}
	image, err := remote.Image(ref, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous),
		remote.WithPlatform(v1.Platform{OS: "linux", Architecture: runtime.GOARCH}))
	if err != nil {
		return pulled(err)
	}
	// Under ImageLock, what is here is what a stopped pull left.
	dir := filepath.Join(r.home, "pull")
	if err := os.RemoveAll(dir); err != nil {
		return pulled(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return pulled(err)
	}
	defer os.RemoveAll(dir)
	archive := filepath.Join(dir, "image.tar")
	if err := writeLayout(archive, reference, image); err != nil {
		return pulled(err)
	}
	if _, err := r.LoadImageHeld(ctx, archive, nil); err != nil {
		return pulled(err)
	}
	return nil
}

// writeLayout writes at path an OCI layout archive of image, its index
// naming it reference.
func writeLayout(path, reference string, image v1.Image) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closed := file.Close(); err == nil {
			err = closed
		}
	}()
	w := tar.NewWriter(file)
	add := func(name string, size int64, content io.Reader) error {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := io.Copy(w, content)
		return err
	}
	blob := func(digest v1.Hash, size int64, content io.Reader) error {
		return add("blobs/"+digest.Algorithm+"/"+digest.Hex, size, content)
	}
	manifest, err := image.RawManifest()
	if err != nil {
		return err
	}
	digest, err := image.Digest()
	if err != nil {
		return err
	}
	mediaType, err := image.MediaType()
	if err != nil {
		return err
	}
	config, err := image.RawConfigFile()
	if err != nil {
		return err
	}
	configName, err := image.ConfigName()
	if err != nil {
		return err
	}
	index, err := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": []any{map[string]any{
		"mediaType": mediaType, "digest": digest.String(), "size": len(manifest),
		"annotations": map[string]string{"org.opencontainers.image.ref.name": reference},
	}}})
	if err != nil {
		return err
	}
	layout := []byte(`{"imageLayoutVersion":"1.0.0"}`)
	if err := add("oci-layout", int64(len(layout)), bytes.NewReader(layout)); err != nil {
		return err
	}
	if err := add("index.json", int64(len(index)), bytes.NewReader(index)); err != nil {
		return err
	}
	if err := blob(digest, int64(len(manifest)), bytes.NewReader(manifest)); err != nil {
		return err
	}
	if err := blob(configName, int64(len(config)), bytes.NewReader(config)); err != nil {
		return err
	}
	layers, err := image.Layers()
	if err != nil {
		return err
	}
	for _, layer := range layers {
		if err := writeLayer(layer, blob); err != nil {
			return err
		}
	}
	return w.Close()
}

// writeLayer adds layer's compressed blob, as the manifest names it.
func writeLayer(layer v1.Layer, blob func(v1.Hash, int64, io.Reader) error) error {
	digest, err := layer.Digest()
	if err != nil {
		return err
	}
	size, err := layer.Size()
	if err != nil {
		return err
	}
	content, err := layer.Compressed()
	if err != nil {
		return err
	}
	defer content.Close()
	return blob(digest, size, content)
}

// LoadedImage is an image an archive loaded: its reference and the digest
// of its configuration.
type LoadedImage struct {
	Reference    string
	ConfigDigest string
}

// LoadImage imports the uncompressed image archive at path into the
// runtime's images, without booting a microVM, with the extra tags on its
// first image. The returned images are what the runtime holds under each
// reference, read back: reloading a tag is a load like any other.
func (r *Runtime) LoadImage(ctx context.Context, path string, tags []string) ([]LoadedImage, error) {
	lock, err := r.holdImages(ctx)
	if err != nil {
		return nil, failure("load_failed", err, "path", path)
	}
	defer lock.Release()
	return r.LoadImageHeld(ctx, path, tags)
}

// LoadImageHeld loads as LoadImage does, under ImageLock, which the caller
// holds exclusively, and registers each reference the first image loads under the
// references it is yet to be held under: extra tags go on the first image
// only.
func (r *Runtime) LoadImageHeld(ctx context.Context, path string, tags []string) ([]LoadedImage, error) {
	loadFailed := func(err error) error { return failure("load_failed", err, "path", path) }
	handles, err := msb.Image.Load(ctx, path, tags...)
	if err != nil {
		return nil, loadFailed(err)
	}
	if len(handles) == 0 {
		return nil, failure("nothing_loaded", nil, "path", path)
	}
	held, err := msb.Image.List(ctx)
	if err != nil {
		return nil, loadFailed(err)
	}
	manifests := map[string]string{}
	for _, image := range held {
		manifests[image.Reference()] = image.ManifestDigest()
	}
	var extra []string
	for _, handle := range handles {
		if manifests[handle.Reference()] != manifests[handles[0].Reference()] {
			continue
		}
		more, err := r.unregistered(ctx, handle.Reference(), held)
		if err != nil {
			return nil, loadFailed(err)
		}
		extra = append(extra, more...)
	}
	if len(extra) > 0 {
		if _, err := msb.Image.Load(ctx, path, append(slices.Clip(tags), extra...)...); err != nil {
			return nil, loadFailed(err)
		}
	}
	loaded := make([]LoadedImage, 0, len(handles))
	for _, handle := range handles {
		detail, err := r.inspectCache(ctx, handle.Reference(), true)
		if err != nil {
			return nil, loadFailed(err)
		}
		if detail.Config == nil || detail.Config.Digest == "" {
			return nil, failure("no_config_digest", nil, "reference", handle.Reference())
		}
		loaded = append(loaded, LoadedImage{handle.Reference(), detail.Config.Digest})
	}
	return loaded, nil
}

// ImageDetail is an image the runtime holds: the reference it holds it
// under, its CPU, the digests of its manifest and of its configuration
// (empty when it has none), its size when the runtime knows it, and when
// it was first held.
type ImageDetail struct {
	Reference      string
	Architecture   string
	ManifestDigest string
	ConfigDigest   string
	SizeBytes      *int64
	CreatedAt      time.Time
}

// ImageReferences are the references the runtime holds images under, its
// pins by digest included.
func (r *Runtime) ImageReferences(ctx context.Context) ([]string, error) {
	handles, err := msb.Image.List(ctx)
	references := make([]string, len(handles))
	for i, handle := range handles {
		references[i] = handle.Reference()
	}
	return references, err
}

// InspectImage is the image the runtime holds as reference, nil when it
// holds none by that spelling.
func (r *Runtime) InspectImage(ctx context.Context, reference string, requireOCI bool) (*ImageDetail, error) {
	detail, err := r.inspectCache(ctx, reference, requireOCI)
	if msb.IsKind(err, msb.ErrImageNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	held := &ImageDetail{
		Reference: detail.Reference(), Architecture: detail.Architecture(),
		ManifestDigest: detail.ManifestDigest(), SizeBytes: detail.SizeBytes(), CreatedAt: detail.CreatedAt(),
	}
	if detail.Config != nil {
		held.ConfigDigest = detail.Config.Digest
	}
	return held, nil
}
