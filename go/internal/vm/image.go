package vm

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"

	"github.com/google/go-containerregistry/pkg/name"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// imageLock is held while an image is loaded, or until a microVM holds the
// image it boots on, so that a sweep removes neither meanwhile.
const imageLock = "images.lock"

// imageLockWait is how long an image load or a boot waits for imageLock.
const imageLockWait = 10 * time.Minute

// holdImages waits for imageLock while ctx lasts, imageLockWait at most.
func (r *Runtime) holdImages(ctx context.Context) (*base.FileLock, error) {
	path := filepath.Join(r.home, imageLock)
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

// bootHoldingImages boots m by create while holding imageLock, until the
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

// digestReference is whether reference pins a manifest digest rather than
// naming a tag.
func digestReference(reference string) bool { return strings.Contains(reference, "@sha256:") }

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
	return reference != defaultImage && !digestReference(reference) && architecture == device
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
		detail, err := msb.Image.Inspect(ctx, handle.Reference())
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
func unregistered(ctx context.Context, reference string) ([]string, error) {
	if digestReference(reference) {
		return nil, nil
	}
	tag, err := name.ParseReference(reference)
	if err != nil {
		return nil, err
	}
	detail, err := msb.Image.Inspect(ctx, reference)
	if err != nil {
		return nil, err
	}
	manifest := detail.ManifestDigest()
	repository := reference
	if at := strings.LastIndexByte(reference, ':'); at > strings.LastIndexByte(reference, '/') {
		repository = reference[:at]
	}
	held, err := msb.Image.List(ctx)
	if err != nil {
		return nil, err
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
		if alias == reference || digestReference(alias) || at == manifest {
			continue
		}
		if spelled, err := name.ParseReference(alias); err == nil && spelled.Name() == tag.Name() {
			extra = append(extra, alias)
		}
	}
	return extra, nil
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
	handles, err := msb.Image.Load(ctx, path, tags...)
	if err != nil {
		return nil, failure("load_failed", err, "path", path)
	}
	if len(handles) == 0 {
		return nil, failure("nothing_loaded", nil, "path", path)
	}
	extra, err := unregistered(ctx, handles[0].Reference())
	if err != nil {
		return nil, failure("load_failed", err, "path", path)
	}
	if len(extra) > 0 {
		if handles, err = msb.Image.Load(ctx, path, append(slices.Clip(tags), extra...)...); err != nil {
			return nil, failure("load_failed", err, "path", path)
		}
	}
	loaded := make([]LoadedImage, 0, len(handles))
	for _, handle := range handles {
		detail, err := msb.Image.Inspect(ctx, handle.Reference())
		if err != nil {
			return nil, failure("load_failed", err, "path", path)
		}
		if detail.Config == nil || detail.Config.Digest == "" {
			return nil, failure("no_config_digest", nil, "reference", handle.Reference())
		}
		loaded = append(loaded, LoadedImage{handle.Reference(), detail.Config.Digest})
	}
	return loaded, nil
}
