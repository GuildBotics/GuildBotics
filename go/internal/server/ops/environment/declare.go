package environment

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// Declare names the base image reference with digests by architecture in
// the workspace's shared declaration, nil reference for GuildBotics' own,
// compared and written within the configuration's writer. Digests already
// declared for the same reference stay unless digests names their
// architecture. It is the image the declaration then names.
func Declare(identityRoot, workspace, templates string, reference *string, digests map[string]string) (*config.BaseImage, error) {
	repository, err := config.NewRepository(base.NewSharedWrites(identityRoot, workspace))
	if err != nil {
		return nil, err
	}
	path := config.AgentEnvironmentPath
	expected := config.Revisions{}
	current, err := repository.ReadConfig(path)
	if err != nil {
		return nil, err
	}
	if current != nil {
		expected[path] = current.BlobID
	}
	var image *config.BaseImage
	_, err = repository.Write(expected, nil, func(view config.View, w *base.Writer) error {
		value, file, err := declaration(view, templates)
		if err != nil {
			return err
		}
		if err := UpdateImage(value, file, reference, digests); err != nil {
			return err
		}
		if image, err = declaredImage(value); err != nil {
			return err
		}
		target, err := view.Path(path)
		if err != nil {
			return err
		}
		return w.WriteJSON(target, value)
	}, func(view config.View) (config.Revisions, error) { return view.Revisions(path) })
	return image, err
}

// declaration is the workspace's declaration, or else the templates', and
// the file it was read from.
func declaration(view config.View, templates string) (map[string]any, string, error) {
	path := config.AgentEnvironmentPath
	snapshot, err := view.ReadConfig(path)
	if err != nil {
		return nil, "", err
	}
	var value any
	file := filepath.Join(templates, filepath.FromSlash(path))
	if snapshot != nil {
		file, _ = view.Path(path)
		value, err = snapshot.Value()
	} else {
		var data []byte
		if data, err = os.ReadFile(file); err == nil {
			value, err = config.ParseYAML(string(data))
		}
	}
	mapping, ok := value.(map[string]any)
	if err != nil || !ok {
		return nil, file, &config.DeclarationProblem{Part: config.DeclaredImage, Path: file}
	}
	return mapping, file, nil
}

func declaredImage(value map[string]any) (*config.BaseImage, error) {
	fields, ok := value["image"].(map[string]any)
	if !ok {
		return nil, nil
	}
	image := &config.BaseImage{Reference: fields["reference"].(string), Digests: map[string]string{}}
	for arch, digest := range fields["digests"].(map[string]any) {
		image.Digests[arch] = digest.(string)
	}
	return image, nil
}

// UpdateImage names reference in the declaration value read from file, or
// removes its image for nil; for the reference it already names, digests
// add to those it declares.
func UpdateImage(value map[string]any, file string, reference *string, digests map[string]string) error {
	if reference == nil {
		delete(value, "image")
		return nil
	}
	issue := func(kind config.ImageIssueKind, v string) error {
		return &config.DeclarationProblem{Part: config.DeclaredImageField, Path: file, Issue: &config.ImageIssue{Kind: kind, Value: v}}
	}
	kept := map[string]any{}
	if image, ok := value["image"].(map[string]any); ok && image["reference"] == *reference {
		if declared, ok := image["digests"].(map[string]any); ok {
			kept = maps.Clone(declared)
		}
	}
	for arch, digest := range digests {
		kept[arch] = digest
	}
	if *reference == "" || strings.HasPrefix(*reference, "-") || strings.ContainsFunc(*reference, unicode.IsSpace) {
		return issue(config.IssueReference, *reference)
	}
	if len(kept) == 0 {
		return issue(config.IssueNoDigests, "")
	}
	for _, arch := range slices.Sorted(maps.Keys(kept)) {
		if arch != "amd64" && arch != "arm64" {
			return issue(config.IssueArchitecture, arch)
		}
		digest, _ := kept[arch].(string)
		hex, ok := strings.CutPrefix(digest, "sha256:")
		if !ok || len(hex) != 64 || strings.ContainsFunc(hex, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) {
			return issue(config.IssueDigest, digest)
		}
	}
	value["image"] = map[string]any{"reference": *reference, "digests": kept}
	return nil
}

// Image is an image the runtime holds, as the image picker shows it.
type Image struct {
	Reference string  `json:"reference"`
	Digest    string  `json:"digest"`
	SizeBytes *uint64 `json:"size_bytes"`
	// Declared: it is the image the declaration names for this device's
	// architecture.
	Declared bool `json:"declared"`
}

// Images are the images the runtime holds for the picker, and why none
// could be read.
type Images struct {
	Architecture string  `json:"architecture"`
	Images       []Image `json:"images"`
	Problem      string  `json:"problem"`
}

// projectImages are held as the picker shows them for architecture: one is
// declared when declared names both its reference and its digest there.
func projectImages(held []Image, declared *config.BaseImage, architecture string) Images {
	images := make([]Image, len(held))
	for i, image := range held {
		image.Declared = declared != nil && declared.Reference == image.Reference && declared.Digests[architecture] == image.Digest
		images[i] = image
	}
	return Images{Architecture: architecture, Images: images}
}
