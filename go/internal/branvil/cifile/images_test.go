package cifile

import (
	"archive/tar"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/runner/ci"
)

// dockerArchive writes a docker-save archive of one image for architecture
// under the tag test/image:dev, its configuration differing by version.
func dockerArchive(t *testing.T, architecture, version string) string {
	t.Helper()
	config, err := json.Marshal(map[string]any{
		"architecture": architecture, "os": "linux", "version": version,
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{}}, "config": map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal([]map[string]any{{"Config": "config.json", "RepoTags": []string{"test/image:dev"}, "Layers": []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.tar")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	w := tar.NewWriter(file)
	for _, entry := range [][2]string{{"manifest.json", string(manifest)}, {"config.json", string(config)}} {
		header := &tar.Header{Name: entry[0], Mode: 0o644, Size: int64(len(entry[1])), Format: tar.FormatGNU}
		if err := w.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entry[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRegistryAliasesUseTheExecutorsReferenceParser(t *testing.T) {
	image := ci.Image{Reference: "docker.io/library/alpine:latest", Architecture: "arm64", Digest: "sha256:test"}
	if !image.Supports("alpine") || !image.Supports("alpine:latest") {
		t.Error("an alias of the image's reference is not supported")
	}
	if image.Supports("other.example/library/alpine:latest") {
		t.Error("another registry's image is supported")
	}
}

func TestArchitecturesAndReplacementAreIndependent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	saveImage := func(architecture, version string) (ci.Archive, error) {
		t.Helper()
		source, err := os.Open(dockerArchive(t, architecture, version))
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()
		return SaveImage(t.Context(), root, source)
	}
	save := func(architecture, version string) ci.Archive {
		t.Helper()
		archive, err := saveImage(architecture, version)
		if err != nil {
			t.Fatal(err)
		}
		return archive
	}
	arm := save("arm64", "1")
	amd := save("amd64", "1")
	if arm.Images[0].Digest == amd.Images[0].Digest {
		t.Fatal("two architectures have one digest")
	}
	replacement := save("amd64", "2")
	catalog, err := ListImages(root)
	if err != nil {
		t.Fatal(err)
	}
	holds := func(images []ci.Image) bool {
		return slices.ContainsFunc(catalog, func(a ci.Archive) bool { return slices.Equal(a.Images, images) })
	}
	if len(catalog) != 2 || !holds(arm.Images) || !holds(replacement.Images) || holds(amd.Images) {
		t.Fatalf("catalog %v", catalog)
	}
	if current, err := CurrentImages(root, amd.Images); err != nil || len(current) != 0 {
		t.Errorf("replaced images are current: %v, %v", current, err)
	}
	if current, err := CurrentImages(root, replacement.Images); err != nil || !slices.Equal(current, replacement.Images) {
		t.Errorf("current images %v, %v", current, err)
	}
	if path, err := ImagePath(root, amd.ID); err != nil {
		t.Fatal(err)
	} else if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the replaced archive is kept: %v", err)
	}
	if _, err := ImagePath(root, "../../outside"); err == nil {
		t.Error("an id outside the store is accepted")
	}
	if _, err := saveImage("ppc64", "1"); err == nil {
		t.Error("a ppc64 image is accepted")
	}
}
