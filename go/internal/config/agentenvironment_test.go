package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// The bundled templates, and the golden records the Python version checks.
const (
	bundledTemplates = "../../../guildbotics/templates"
	goldenRecords    = "../../../records/golden"
)

// declarationRoots are a workspace's configuration and templates of its own,
// and where the workspace's declaration is.
func declarationRoots(t *testing.T) (configDir, templates, path string) {
	t.Helper()
	configDir, templates = t.TempDir(), t.TempDir()
	path = filepath.Join(configDir, filepath.FromSlash(config.AgentEnvironmentPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	return configDir, templates, path
}

func writeDeclaration(t *testing.T, path string, declaration any) {
	t.Helper()
	text, ok := declaration.(string)
	if !ok {
		var err error
		if text, err = base.CompactJSON(declaration); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidDeclarationsNameTheComponentAndTheSelectedFile(t *testing.T) {
	t.Parallel()
	configDir, templates, path := declarationRoots(t)
	resourceError := "The resources in " + path + " must be positive integers: memory_mib and cpus."
	imageError := "The base image in " + path + " must declare a reference and SHA256 digests by architecture."
	for _, declaration := range []string{
		"resources: {cpus: 0}", "resources: {cpus: true}", "resources: {cpus: 1.5}", "resources: {cpus: '2'}",
		"resources: {memory_mib: -1}", "resources: {unknown: 1}", "resources: []", "[", "[]",
	} {
		writeDeclaration(t, path, declaration)
		if _, err := config.ReadResources(configDir, templates); err == nil || err.Error() != resourceError {
			t.Errorf("%s: %v", declaration, err)
		}
	}
	for _, declaration := range []string{"image: {}", "image: []", "[", "[]"} {
		writeDeclaration(t, path, declaration)
		if _, err := config.ReadBaseImage(configDir, templates); err == nil || err.Error() != imageError {
			t.Errorf("%s: %v", declaration, err)
		}
	}
	// An I/O failure names the same component and the fallback file.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fallback := filepath.Join(templates, filepath.FromSlash(config.AgentEnvironmentPath))
	if _, err := config.ReadResources(configDir, templates); err == nil || err.Error() != strings.Replace(resourceError, path, fallback, 1) {
		t.Errorf("resources: %v", err)
	}
	if _, err := config.ReadBaseImage(configDir, templates); err == nil || err.Error() != strings.Replace(imageError, path, fallback, 1) {
		t.Errorf("image: %v", err)
	}
}

func TestACustomImageHasAReferenceAndContentDigests(t *testing.T) {
	t.Parallel()
	configDir, templates, path := declarationRoots(t)
	digest := "sha256:" + strings.Repeat("a", 64)
	valid := func() map[string]any {
		return map[string]any{"reference": "local/agent:1", "digests": map[string]any{"arm64": digest}}
	}
	writeDeclaration(t, path, map[string]any{"image": valid()})
	read, err := config.ReadBaseImage(configDir, templates)
	if err != nil || read == nil || read.Reference != "local/agent:1" || read.Digests["arm64"] != digest {
		t.Fatalf("%+v %v", read, err)
	}
	refused := func(image map[string]any) {
		t.Helper()
		writeDeclaration(t, path, map[string]any{"image": image})
		if _, err := config.ReadBaseImage(configDir, templates); err == nil {
			t.Errorf("%v", image)
		}
	}
	for _, field := range []string{"reference", "digests"} {
		absent := valid()
		delete(absent, field)
		refused(absent)
	}
	for _, reference := range []string{"", "-option", "two words", "line\nbreak"} {
		invalid := valid()
		invalid["reference"] = reference
		refused(invalid)
	}
	for _, digests := range []map[string]any{
		{}, {"arm64": "sha256:short"}, {"arm64": "sha256:" + strings.Repeat("A", 64)},
		{"ARM": digest}, {"x86_64": digest},
	} {
		invalid := valid()
		invalid["digests"] = digests
		refused(invalid)
	}
	for _, declaration := range []map[string]any{{}, {"image": nil}} {
		writeDeclaration(t, path, declaration)
		if image, err := config.ReadBaseImage(configDir, templates); image != nil || err != nil {
			t.Errorf("%v: %+v %v", declaration, image, err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	template := filepath.Join(templates, filepath.FromSlash(config.AgentEnvironmentPath))
	if err := os.MkdirAll(filepath.Dir(template), 0o700); err != nil {
		t.Fatal(err)
	}
	writeDeclaration(t, template, map[string]any{"image": valid()})
	if image, err := config.ReadBaseImage(configDir, templates); err != nil || !reflect.DeepEqual(image, read) {
		t.Errorf("%+v %v", image, err)
	}
}

// golden is a record of records/golden.
func golden(t *testing.T, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(goldenRecords, name))
	if err != nil {
		t.Fatal(err)
	}
	value, err := base.ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	return value.(map[string]any)
}

// A declaration boots a command's microVM with the resources the Python
// version reads from it, as tests/guildbotics/test_environment_golden.py
// checks against the Python version.
func TestADeclarationBootsAsThePythonVersionReadsIt(t *testing.T) {
	t.Parallel()
	templates := t.TempDir()
	for _, c := range golden(t, "environment.json")["resources"].([]any) {
		c := c.(map[string]any)
		configDir, _, path := declarationRoots(t)
		writeDeclaration(t, path, c["declaration"].(string))
		var read any
		if resources, err := config.ReadResources(configDir, templates); err == nil {
			read = map[string]any{"memory_mib": uint64(resources.MemoryMiB), "cpus": uint64(resources.CPUs)}
		}
		expected := c["expected"]
		if c["id"] == "refused_elsewhere" {
			// Python refuses it for its missing resolvers, which a command's
			// microVM does not read.
			expected = map[string]any{"memory_mib": uint64(4096), "cpus": uint64(4)}
		}
		if !reflect.DeepEqual(read, expected) {
			t.Errorf("%s: %v", c["id"], read)
		}
	}
}

func TestWithoutItsOwnTheWorkspaceBootsAsTheTemplatesDeclare(t *testing.T) {
	t.Parallel()
	if resources, err := config.ReadResources(t.TempDir(), bundledTemplates); err != nil || resources != (config.Resources{MemoryMiB: 4096, CPUs: 2}) {
		t.Errorf("%+v %v", resources, err)
	}
}
