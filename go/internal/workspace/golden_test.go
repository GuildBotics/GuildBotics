package workspace

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

// The workspace's files are written and read as the Python version wrote
// and read them: records/golden/files.json, a frozen specification.

type files struct {
	Registry struct {
		Register []string `json:"register"`
		Text     string   `json:"text"`
	} `json:"registry"`
	ActiveWorkspace   string `json:"active_workspace"`
	WorkspaceIdentity string `json:"workspace_identity"`
	DeviceIdentity    string `json:"device_identity"`
}

func fixture(t *testing.T) files {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "..", "..", "records", "golden", "files.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f files
	if err := json.Unmarshal(text, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// inJSON is value as a JSON string spells it, without the quotes.
func inJSON(t *testing.T, value string) string {
	t.Helper()
	quoted, err := base.CompactJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	return quoted[1 : len(quoted)-1]
}

// spelled is text with each value replaced by <name>, as the fixture names
// it; values come in name, value pairs.
func spelled(t *testing.T, text string, values ...string) string {
	t.Helper()
	for i := 0; i+1 < len(values); i += 2 {
		text = strings.ReplaceAll(text, inJSON(t, values[i+1]), "<"+values[i]+">")
	}
	return text
}

// goldenMachine is a machine root, the home holding its data and the
// identities, and that data.
func goldenMachine(t *testing.T) (root, home, data string) {
	t.Helper()
	dir, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(dir, "home")
	return filepath.Join(dir, "machine"), home, filepath.Join(home, ".guildbotics", "data")
}

func TestTheWorkspaceFilesAreWrittenAsTheFixtureHasThem(t *testing.T) {
	t.Parallel()
	f := fixture(t)
	root, home, data := goldenMachine(t)
	for _, name := range f.Registry.Register {
		if err := Register(data, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	registry, err := os.ReadFile(filepath.Join(data, registryFile))
	wantRegistry := strings.ReplaceAll(f.Registry.Text, "<root>/", inJSON(t, root+string(filepath.Separator)))
	if err != nil || string(registry) != wantRegistry {
		t.Errorf("registry %s: %v", registry, err)
	}

	selected := filepath.Join(root, "selected")
	mkdir(t, selected)
	identity, err := EnsureWorkspaceIdentity(home, selected, created)
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(WorkspaceIdentityPath(selected))
	if err != nil || spelled(t, string(text), "workspace_id", identity.WorkspaceID, "created_at", identity.CreatedAt) != f.WorkspaceIdentity {
		t.Errorf("workspace identity %s: %v", text, err)
	}

	device, err := EnsureDeviceIdentity(data, "fernhill", created)
	if err != nil {
		t.Fatal(err)
	}
	text, err = os.ReadFile(filepath.Join(data, "device.json"))
	if err != nil || spelled(t, string(text), "device_id", device.DeviceID, "display_name", device.DisplayName, "os", device.OS) != f.DeviceIdentity {
		t.Errorf("device identity %s: %v", text, err)
	}
}

func TestTheFixtureFilesAreRead(t *testing.T) {
	t.Parallel()
	f := fixture(t)
	root, home, data := goldenMachine(t)
	selected := filepath.Join(root, "selected")
	mkdir(t, selected)
	mkdir(t, data)
	active := strings.NewReplacer(
		"<root>/selected/.guildbotics/config", inJSON(t, filepath.Join(selected, ".guildbotics", "config")),
		"<root>/selected", inJSON(t, selected),
	).Replace(f.ActiveWorkspace)
	write(t, filepath.Join(data, ActiveFile), active)
	if opened, err := Restore(data, "", ""); err != nil || opened != selected {
		t.Errorf("opened %q: %v", opened, err)
	}

	const id = "01a0951c-4e6e-7747-a845-11a5ec9ff682"
	path := WorkspaceIdentityPath(selected)
	mkdir(t, filepath.Dir(path))
	write(t, path, strings.NewReplacer("<workspace_id>", id, "<created_at>", "2026-11-02T00:00:00.000000Z").Replace(f.WorkspaceIdentity))
	if identity, err := EnsureWorkspaceIdentity(home, selected, created); err != nil || identity.WorkspaceID != id {
		t.Errorf("read %+v: %v", identity, err)
	}
}
