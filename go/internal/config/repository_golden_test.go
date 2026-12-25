package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// The expected revisions come from Python, never a second implementation.
func TestConfigDirectoryRevisionsMatchPython(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../records/golden/config_repository.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := base.ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range fixture.([]any) {
		c := item.(map[string]any)
		t.Run(c["name"].(string), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			workspace := filepath.Join(root, "workspace")
			dir := filepath.Join(workspace, ".guildbotics", "config")
			for name, text := range c["files"].(map[string]any) {
				writeRepoFile(t, filepath.Join(dir, name), text.(string))
			}
			repo, err := config.NewRepository(base.NewSharedWrites(filepath.Join(root, "identity"), workspace))
			if err != nil {
				t.Fatal(err)
			}
			expected := c["expected"].(map[string]any)
			for _, d := range c["dirs"].([]any) {
				directory := d.(string)
				revisions, err := repo.TreeRevisions(directory)
				if err != nil {
					t.Errorf("%s: %v", directory, err)
				}
				plain := map[string]any{}
				for path, revision := range revisions {
					plain[path] = revision
				}
				actual := map[string]any{"revisions": plain}
				if !reflect.DeepEqual(actual, expected[directory]) {
					t.Errorf("%s: %v, want %v", directory, actual, expected[directory])
				}
			}
		})
	}
}

func writeRepoFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o666); err != nil {
		t.Fatal(err)
	}
}
