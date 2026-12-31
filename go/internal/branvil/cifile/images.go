// Package cifile holds the parts of the code host's CI that live in files
// and need no service state: the Hub's CI image archives, the JUnit reports
// of artifacts, and the CI settings of `config.toml`.
package cifile

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
)

// Architecture-specific CI archives, owned by the Hub and served to runners.

const maxImageMetadata = 4 << 20

func imageDirectory(root string) string { return filepath.Join(root, "ci", "images") }

// ImagePath is where the archive id is kept under the data directory root.
func ImagePath(root, id string) (string, error) {
	if len(id) != 64 || !isHex(id) {
		return "", message("Invalid archive id")
	}
	return filepath.Join(imageDirectory(root), id+".tar"), nil
}

func isHex(text string) bool {
	for i := 0; i < len(text); i++ {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(text[i])) {
			return false
		}
	}
	return true
}

// ListImages is the catalog of the archives the Hub serves.
func ListImages(root string) ([]ci.Archive, error) {
	data, err := os.ReadFile(filepath.Join(imageDirectory(root), "catalog.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var catalog []ci.Archive
	return catalog, base.DecodeJSON(data, &catalog)
}

// CurrentImages are the images that are eligible: a Hub-managed tag only at
// the currently published CPU-specific digest.
func CurrentImages(root string, images []ci.Image) ([]ci.Image, error) {
	managed, err := ListImages(root)
	if err != nil {
		return nil, err
	}
	var current []ci.Image
	for _, image := range images {
		expected := managedImage(managed, image)
		if expected == nil || expected.Digest == image.Digest {
			current = append(current, image)
		}
	}
	return current, nil
}

// managedImage is the image of the catalog with image's reference and CPU.
func managedImage(catalog []ci.Archive, image ci.Image) *ci.Image {
	for _, archive := range catalog {
		for i, m := range archive.Images {
			if sameImage(m, image) {
				return &archive.Images[i]
			}
		}
	}
	return nil
}

func sameImage(a, b ci.Image) bool {
	return a.OS == b.OS && ci.SameReference(a.Reference, b.Reference) && a.Architecture == b.Architecture
}

// metadata reads only the bounded metadata entry wanted; layers remain on
// disk.
func metadata(path, wanted string) ([]byte, error) {
	file, err := base.OpenDeletable(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	archive := tar.NewReader(file)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil, message("Archive is missing " + wanted)
		}
		if err != nil {
			return nil, err
		}
		name := header.Name
		for strings.HasPrefix(name, "./") {
			name = name[2:]
		}
		if name != wanted {
			continue
		}
		if header.Size > maxImageMetadata {
			return nil, message("Image metadata is too large")
		}
		return io.ReadAll(archive)
	}
}

// metadataJSON is the JSON of the metadata entry wanted. As serde_json
// reads a document, a repeated member keeps its last value.
func metadataJSON(path, wanted string) (any, error) {
	data, err := metadata(path, wanted)
	if err != nil {
		return nil, err
	}
	var value any
	return value, json.Unmarshal(data, &value, jsontext.AllowDuplicateNames(true))
}

// member is value's member name, nil when value is no object or lacks it.
func member(value any, name string) any {
	object, _ := value.(map[string]any)
	return object[name]
}

// ociBlob is the archive entry of an OCI descriptor's digest.
func ociBlob(digest any) (string, error) {
	text, _ := digest.(string)
	sum, ok := strings.CutPrefix(text, "sha256:")
	if !ok || len(sum) != 64 || !isHex(sum) {
		return "", message("Invalid OCI digest")
	}
	return "blobs/sha256/" + sum, nil
}

// manifests are the image manifests of a docker-save archive, else of an
// OCI one, in the docker form (`Config`, `RepoTags`).
func manifests(path string) ([]any, error) {
	if data, err := metadata(path, "manifest.json"); err == nil {
		var manifests []any
		return manifests, json.Unmarshal(data, &manifests, jsontext.AllowDuplicateNames(true))
	}
	index, err := metadataJSON(path, "index.json")
	if err != nil {
		return nil, err
	}
	items, ok := member(index, "manifests").([]any)
	if !ok {
		return nil, message("Missing OCI manifests")
	}
	var manifests []any
	for _, item := range items {
		name, err := ociBlob(member(item, "digest"))
		if err != nil {
			return nil, err
		}
		manifest, err := metadataJSON(path, name)
		if err != nil {
			return nil, err
		}
		config, err := ociBlob(member(member(manifest, "config"), "digest"))
		if err != nil {
			return nil, err
		}
		tag := member(member(item, "annotations"), "org.opencontainers.image.ref.name")
		manifests = append(manifests, map[string]any{"Config": config, "RepoTags": []any{tag}})
	}
	return manifests, nil
}

// InspectImages is the images of the archive at path: one image, for Linux
// on arm64 or amd64, under one or more valid tags.
func InspectImages(path string) ([]ci.Image, error) {
	manifests, err := manifests(path)
	if err != nil {
		return nil, err
	}
	if len(manifests) != 1 {
		return nil, message("Use one image per CI archive (multiple tags are allowed)")
	}
	var images []ci.Image
	for _, manifest := range manifests {
		config, ok := member(manifest, "Config").(string)
		if !ok {
			return nil, message("Missing image config")
		}
		data, err := metadata(path, config)
		if err != nil {
			return nil, err
		}
		var value any
		if err := json.Unmarshal(data, &value, jsontext.AllowDuplicateNames(true)); err != nil {
			return nil, err
		}
		architecture, _ := member(value, "architecture").(string)
		if member(value, "os") != "linux" || architecture != "arm64" && architecture != "amd64" {
			return nil, message("CI images must be Linux arm64 or amd64")
		}
		sum := sha256.Sum256(data)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		tags, _ := member(manifest, "RepoTags").([]any)
		for _, tag := range tags {
			reference, ok := tag.(string)
			if !ok || !ci.ValidImage(reference) {
				return nil, message("Invalid image tag")
			}
			images = append(images, ci.Image{Reference: reference, Architecture: architecture, Digest: digest})
		}
	}
	if len(images) == 0 {
		return nil, message("Archive has no tagged image")
	}
	for _, image := range images {
		if image.Architecture != images[0].Architecture {
			return nil, message("Use a separate archive for each CPU")
		}
	}
	return images, nil
}

// SaveImage adds the archive source reads to the catalog, in place of the
// images of the same references and CPU, and deletes the archives no image
// of the catalog is in any more. It copies the archive before inspecting
// it, so that the metadata describes exactly the bytes served. ctx ends the
// copy. The caller runs one SaveImage at a time.
func SaveImage(ctx context.Context, root string, source io.Reader) (ci.Archive, error) {
	dir := imageDirectory(root)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return ci.Archive{}, err
	}
	// What a process that ended during its copy left.
	if err := removeImageFiles(dir, func(name string) bool { return strings.HasPrefix(name, ".tmp") }); err != nil {
		return ci.Archive{}, err
	}
	tmp, err := os.CreateTemp(dir, ".tmp*")
	if err != nil {
		return ci.Archive{}, err
	}
	kept := false
	defer func() {
		if !kept {
			_ = os.Remove(tmp.Name())
		}
	}()
	hash := sha256.New()
	_, copied := io.Copy(io.MultiWriter(tmp, hash), readerFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return source.Read(p)
	}))
	if err := errors.Join(copied, tmp.Close()); err != nil {
		return ci.Archive{}, err
	}
	images, err := InspectImages(tmp.Name())
	if err != nil {
		return ci.Archive{}, err
	}
	archive := ci.Archive{Images: images, ID: hex.EncodeToString(hash.Sum(nil))}
	target, err := ImagePath(root, archive.ID)
	if err != nil {
		return ci.Archive{}, err
	}
	if _, err := os.Stat(target); errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(tmp.Name(), target); err != nil {
			return ci.Archive{}, err
		}
		kept = true
	}
	catalog, err := ListImages(root)
	if err != nil {
		return ci.Archive{}, err
	}
	for i := range catalog {
		catalog[i].Images = slices.DeleteFunc(catalog[i].Images, func(old ci.Image) bool {
			return slices.ContainsFunc(archive.Images, func(new ci.Image) bool { return sameImage(new, old) })
		})
	}
	catalog = slices.DeleteFunc(catalog, func(a ci.Archive) bool { return len(a.Images) == 0 })
	catalog = append(catalog, archive)
	data, err := base.EncodeJSON(catalog)
	if err != nil {
		return ci.Archive{}, err
	}
	if err := base.AtomicWrite(filepath.Join(dir, "catalog.json"), data); err != nil {
		return ci.Archive{}, err
	}
	// An already-open stream keeps its file; a stale catalog reader retries
	// on its next pass.
	return archive, removeImageFiles(dir, func(name string) bool {
		id, ok := strings.CutSuffix(name, ".tar")
		return ok && id != "" && !slices.ContainsFunc(catalog, func(a ci.Archive) bool { return a.ID == id })
	})
}

// removeImageFiles removes the files of dir whose name is unused.
func removeImageFiles(dir string, unused func(name string) bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if unused(entry.Name()) {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// message is an error whose text is a sentence shown as it is.
type message string

func (m message) Error() string { return string(m) }

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
