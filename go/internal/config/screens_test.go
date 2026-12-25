package config

import (
	"path/filepath"
	"reflect"
	"testing"
)

// The command files answer as the Python version answers them
// (records/golden/screens.json), localized and shadowed files included.
func TestCommandFilesMatchPython(t *testing.T) {
	t.Parallel()
	fixture := goldenRecord(t, "screens.json")
	root := t.TempDir()
	for name, content := range fixture["config"].(map[string]any) {
		putFile(t, filepath.Join(root, filepath.FromSlash(name)), content.(string))
	}
	identity := filepath.Join(root, "identity")
	for name, content := range fixture["identity"].(map[string]any) {
		putFile(t, filepath.Join(identity, filepath.FromSlash(name)), content.(string))
	}
	expected := fixture["expected"].(map[string]any)
	r := CommandRoots{Config: root, Templates: templatesDir}
	team, err := LoadTeam(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	if summary, err := team.ScreenSummary(root); err != nil || !reflect.DeepEqual(summary, expected["team"]) {
		t.Errorf("team: %v %v", summary, err)
	}
	if files, err := r.SharedFiles("ja"); err != nil || !reflect.DeepEqual(files, expected["files"]) {
		t.Errorf("files: %v %v", files, err)
	}
	for _, detail := range expected["details"].([]any) {
		detail := detail.(map[string]any)
		path, err := r.SelectedFile(detail["id"].(string), "ja")
		if err != nil || path == "" {
			t.Errorf("%s: not selected: %v", detail["command"], err)
			continue
		}
		if got, err := r.FileDetail(path, "ja"); err != nil || !reflect.DeepEqual(got, detail) {
			t.Errorf("%s: %v %v", detail["command"], got, err)
		}
	}
	for _, invalid := range []string{
		"Li4vY29tbWFuZHMvbG9vay5qYS5tZA", "L2V0Yy9wYXNzd2Q", "aWdub3JlZC5tZXRhZGF0YS55bWw", "bG9vay5mci5tZA", "bG9vay5tZA", "???",
	} {
		if path, _ := r.SelectedFile(invalid, "ja"); path != "" {
			t.Errorf("%s: %s", invalid, path)
		}
	}
}
