package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/base"
)

// machine is a machine root under a temporary directory, spelled as the
// registry spells it, and its data.
func machine(t *testing.T) (root, data string) {
	t.Helper()
	root, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(root, "data")
}

// selectOn writes the machine's selection of workspace.
func selectOn(t *testing.T, data, workspace string) {
	t.Helper()
	text, err := base.PrettyJSON(map[string]any{
		"workspace":  workspace,
		"config_dir": filepath.Join(workspace, ".guildbotics", "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	mkdir(t, data)
	write(t, filepath.Join(data, ActiveFile), text+"\n")
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func registered(t *testing.T, data string) []string {
	t.Helper()
	locations, err := Registered(data)
	if err != nil {
		t.Fatal(err)
	}
	return locations
}

func TestTheExplicitWorkspaceWinsOverTheSelectedOneAndIsRegistered(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	selected := filepath.Join(root, "selected")
	mkdir(t, selected)
	selectOn(t, data, selected)
	named := filepath.Join(root, "named")
	if opened, err := Restore(data, named, ""); err != nil || opened != named {
		t.Errorf("by root %q: %v", opened, err)
	}
	if opened, err := Restore(data, "", filepath.Join(named, ".guildbotics", "config")); err != nil || opened != named {
		t.Errorf("by config dir %q: %v", opened, err)
	}
	if got := registered(t, data); !slices.Equal(got, []string{named}) {
		t.Errorf("registered %v", got)
	}
}

func TestAConfigDirOfAnotherShapeNamesNoWorkspace(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	selected := filepath.Join(root, "selected")
	mkdir(t, selected)
	selectOn(t, data, selected)
	if opened, err := Restore(data, "  ", filepath.Join(root, "elsewhere", "config")); err != nil || opened != selected {
		t.Errorf("opened %q: %v", opened, err)
	}
}

func TestTheSelectedWorkspaceOpensWhileItIsADirectory(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	if opened, err := Restore(data, "", ""); err != nil || opened != "" {
		t.Errorf("nothing selected %q: %v", opened, err)
	}
	selected := filepath.Join(root, "selected")
	selectOn(t, data, selected)
	if opened, err := Restore(data, "", ""); err != nil || opened != "" {
		t.Errorf("no directory %q: %v", opened, err)
	}
	mkdir(t, selected)
	if opened, err := Restore(data, "", ""); err != nil || opened != selected {
		t.Errorf("selected %q: %v", opened, err)
	}
	if got := registered(t, data); !slices.Equal(got, []string{selected}) {
		t.Errorf("registered %v", got)
	}
	for _, broken := range []string{"", "[]", `{"workspace": 1}`, `{"workspace": " "}`} {
		write(t, filepath.Join(data, ActiveFile), broken)
		if opened, err := Restore(data, "", ""); err != nil || opened != "" {
			t.Errorf("%s opened %q: %v", broken, opened, err)
		}
	}
}

func TestTheRegistryKeepsWhatThePythonVersionWroteAndAddsOnce(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	mkdir(t, data)
	earlier := filepath.Join(root, "éarlier")
	python, err := base.CompactJSON([]any{earlier})
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(data, registryFile)
	write(t, registry, python)
	added := filepath.Join(root, "added")
	for range 2 {
		if err := Register(data, added); err != nil {
			t.Fatal(err)
		}
	}
	earlierJSON := inJSON(t, earlier)
	addedJSON := inJSON(t, added)
	if text, err := os.ReadFile(registry); err != nil || string(text) != `["`+earlierJSON+`", "`+addedJSON+`"]`+"\n" {
		t.Errorf("registry %s", text)
	}
	// A registry that does not read as the list of workspaces is refused,
	// not replaced: null reads as no list, as it does to the Rust version.
	for _, broken := range []string{`{"a": 1}`, `null`, `["` + earlierJSON + `", null]`} {
		write(t, registry, broken)
		if _, err := Registered(data); err == nil {
			t.Errorf("%s is read", broken)
		}
		if err := Register(data, added); err == nil {
			t.Errorf("%s is replaced", broken)
		}
		if text, _ := os.ReadFile(registry); string(text) != broken {
			t.Errorf("%s became %s", broken, text)
		}
	}
}

func TestTheSelectionIsWrittenAndAWorkspaceForgotten(t *testing.T) {
	t.Parallel()
	root, data := machine(t)
	kept, selected := filepath.Join(root, "kept"), filepath.Join(root, "selected")
	mkdir(t, selected)
	if err := Register(data, kept); err != nil {
		t.Fatal(err)
	}
	if err := WriteActive(data, selected); err != nil {
		t.Fatal(err)
	}
	if opened, err := Restore(data, "", ""); err != nil || opened != selected {
		t.Errorf("opened %q: %v", opened, err)
	}
	left, err := Unregister(data, selected)
	if err != nil || !slices.Equal(left, []string{kept}) || !slices.Equal(registered(t, data), left) {
		t.Errorf("left %v: %v", left, err)
	}
}
