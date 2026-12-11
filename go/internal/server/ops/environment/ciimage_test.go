package environment_test

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/server/ops/environment"
)

// Only a team on the embedded code host loads CI images; any other
// provider is told before anything is sent.
func TestCIImageLoadingIsOnlyOfferedForBranvil(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	team := filepath.Join(root, ".guildbotics", "config", "team")
	if err := os.MkdirAll(team, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"", "local", "slack", "github", "branvil"} {
		text, _ := json.Marshal(map[string]any{"services": map[string]any{"code_hosting_service": map[string]any{"name": provider}}})
		if err := os.WriteFile(filepath.Join(team, "project.yml"), text, 0o600); err != nil {
			t.Fatal(err)
		}
		if offered, err := environment.CIImagesOffered(root); err != nil || offered != (provider == "branvil") {
			t.Errorf("%q: %v %v", provider, offered, err)
		}
	}
}

// A load's outcome is its own only when it is a load of exactly the
// archive given.
func TestCIOperationIdentityIsTheKindAndExactArchivePath(t *testing.T) {
	t.Parallel()
	path := "/tmp/archive.tar"
	loaded, err := environment.CIImageResult(map[string]any{"kind": "load", "target": path, "state": "succeeded",
		"loaded": []any{map[string]any{"reference": "local/agent:1"}}}, path)
	if err != nil || !slices.Equal(loaded, []string{"local/agent:1"}) {
		t.Errorf("succeeded: %v %v", loaded, err)
	}
	for _, operation := range []map[string]any{
		nil,
		{"kind": "pull", "target": path, "state": "succeeded"},
		{"kind": "load", "target": "/tmp/other.tar", "state": "succeeded"},
		{"kind": "load", "target": path, "state": "failed"},
	} {
		if _, err := environment.CIImageResult(operation, path); err == nil {
			t.Errorf("%v is taken as the load's outcome", operation)
		}
	}
	if loaded, err := environment.CIImageResult(map[string]any{"kind": "load", "target": path, "state": "running"}, path); loaded != nil || err != nil {
		t.Errorf("running: %v %v", loaded, err)
	}
}
