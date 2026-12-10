package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
)

// The expected revisions come from Python, never a second implementation.
func TestConfigDirectoryRevisionsMatchPython(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the cases are made of symbolic links")
	}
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
			outside := filepath.Join(root, "outside")
			writeRepoFile(t, filepath.Join(outside, "file"), "outside")
			for name, text := range c["files"].(map[string]any) {
				writeRepoFile(t, filepath.Join(dir, name), text.(string))
			}
			links, _ := c["links"].(map[string]any)
			for name, target := range links {
				destination := filepath.Join(dir, target.(string))
				if rest, ok := strings.CutPrefix(target.(string), "<outside>"); ok {
					destination = filepath.Join(outside, strings.TrimLeft(rest, "/"))
				}
				if err := os.Symlink(destination, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			repo, err := config.NewRepository(base.NewSharedWrites(filepath.Join(root, "identity"), workspace))
			if err != nil {
				t.Fatal(err)
			}
			expected := c["expected"].(map[string]any)
			for _, d := range c["dirs"].([]any) {
				directory := d.(string)
				var actual any
				revisions, err := repo.TreeRevisions(directory)
				if err != nil {
					if !strings.Contains(err.Error(), "config path escapes") {
						t.Errorf("%s: %v", directory, err)
					}
					actual = map[string]any{"error": "invalid_path"}
				} else {
					plain := map[string]any{}
					for path, revision := range revisions {
						plain[path] = revision
					}
					actual = map[string]any{"revisions": plain}
				}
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
