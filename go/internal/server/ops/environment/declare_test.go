package environment

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/config"
)

func ptr[T any](v T) *T { return &v }

func TestDeclarationAndPickerShareReferenceDigestAndArchitectureIdentity(t *testing.T) {
	t.Parallel()
	digest, old := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	declaration := map[string]any{"memory_mib": 2048.0, "network": map[string]any{"mode": "deny"}}
	for _, step := range []map[string]string{{"arm64": old}, {"amd64": digest}} {
		if err := UpdateImage(declaration, "declared.yml", ptr("local/base:1"), step); err != nil {
			t.Fatal(err)
		}
	}
	image, err := declaredImage(declaration)
	if err != nil || image.Digests["arm64"] != old || image.Digests["amd64"] != digest {
		t.Fatalf("%+v %v", image, err)
	}
	held := []Image{
		{Reference: "local/base:1", Digest: digest, SizeBytes: ptr[uint64](123)},
		{Reference: "local/other:1", Digest: digest},
		{Reference: "local/base:1", Digest: old},
	}
	view := projectImages(held, image, "amd64")
	if !view.Images[0].Declared || *view.Images[0].SizeBytes != 123 || view.Images[1].Declared || view.Images[2].Declared {
		t.Errorf("%+v", view.Images)
	}
	if projectImages(held, nil, "amd64").Images[0].Declared {
		t.Error("an image is declared with no declaration")
	}
	if err := UpdateImage(declaration, "declared.yml", ptr("local/new:1"), map[string]string{"amd64": digest}); err != nil {
		t.Fatal(err)
	}
	if _, ok := declaration["image"].(map[string]any)["digests"].(map[string]any)["arm64"]; ok {
		t.Error("another reference kept the old digests")
	}
	if err := UpdateImage(declaration, "declared.yml", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := declaration["image"]; ok || declaration["memory_mib"] != 2048.0 || declaration["network"] == nil {
		t.Errorf("%v", declaration)
	}
	for _, c := range []struct {
		reference, arch, digest string
		kind                    config.ImageIssueKind
	}{
		{"-invalid", "amd64", old, config.IssueReference},
		{"local/base:1", "riscv64", old, config.IssueArchitecture},
		{"local/base:1", "amd64", "invalid", config.IssueDigest},
	} {
		err := UpdateImage(declaration, "declared.yml", ptr(c.reference), map[string]string{c.arch: c.digest})
		problem, ok := errors.AsType[*config.DeclarationProblem](err)
		if !ok || problem.Issue.Kind != c.kind || problem.Path != "declared.yml" {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestADeclarationIsWrittenOverTheTemplatesIntoTheWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	templates, workspace, identity := filepath.Join(root, "templates"), filepath.Join(root, "workspace"), filepath.Join(root, "identity")
	shipped := filepath.Join(templates, filepath.FromSlash(config.AgentEnvironmentPath))
	for _, dir := range []string{filepath.Dir(shipped), filepath.Join(workspace, ".guildbotics", "config"), identity} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(shipped, []byte("memory_mib: 4096\ncpus: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("c", 64)
	image, err := Declare(identity, workspace, templates, ptr("local/base:1"), map[string]string{"arm64": digest})
	if err != nil || image.Reference != "local/base:1" || image.Digests["arm64"] != digest {
		t.Fatalf("%+v %v", image, err)
	}
	config := filepath.Join(workspace, ".guildbotics", "config")
	read, err := configImage(config, templates)
	if err != nil || read.Digests["arm64"] != digest {
		t.Fatalf("%+v %v", read, err)
	}
	if image, err = Declare(identity, workspace, templates, nil, nil); err != nil || image != nil {
		t.Fatalf("%+v %v", image, err)
	}
	if read, err = configImage(config, templates); err != nil || read != nil {
		t.Errorf("%+v %v", read, err)
	}
}

func configImage(dir, templates string) (*config.BaseImage, error) {
	return config.ReadBaseImage(dir, templates)
}
