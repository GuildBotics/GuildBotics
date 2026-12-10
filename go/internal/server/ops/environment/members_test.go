package environment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/wire"
)

func TestMemberSlotsOnlyRepeatLocalGrantProblemsAndKeepToolGuidanceOnDevice(t *testing.T) {
	t.Parallel()
	resolved := wire.ResolvedGuestJson{Brains: wire.ResolvedGuestJsonBrains{
		"default": {Definition: wire.ResolvedBrainDefinition{"adapter": []byte(`"claude"`)}},
		"broken":  {Definition: wire.ResolvedBrainDefinition{"error": []byte(`"invalid mapping"`)}},
	}}
	slots := memberSlots(resolved, []string{"/absent/local"}, "en")
	valid, invalid := slots[1], slots[0]
	if valid.Slot != "default" || valid.Tool != "claude" || len(valid.Problems) != 1 ||
		valid.Problems[0].Setting != "grants" || !strings.Contains(valid.Problems[0].Reason, "/absent/local") {
		t.Errorf("%+v", valid)
	}
	if invalid.Slot != "broken" || invalid.Problems[0] != (Problem{"declaration", "invalid mapping"}) {
		t.Errorf("%+v", invalid)
	}
	if got := memberSlots(resolved, nil, "ja")[1].Problems; got == nil || len(got) != 0 {
		t.Errorf("%#v", got)
	}
}

func TestDiagnosticsPreservesGuestConfigFileAndParseReason(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	configDir := filepath.Join(workspace, ".guildbotics", "config")
	mapping := filepath.Join(configDir, "intelligences", "brain_mapping.yml")
	for path, content := range map[string]string{
		filepath.Join(configDir, "team", "project.yml"):                                                         "language: en",
		filepath.Join(configDir, "team", "members", "mirabel", "member.yml"):                                    "is_active: true",
		filepath.Join(root, "identity", ".guildbotics", "config", "team", "members", "mirabel", "identity.yml"): "person_id: mirabel\nname: Mirabel",
		mapping: "[",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := members(config.CommandRoots{Config: configDir, Templates: filepath.Join(root, "templates")}, workspace, filepath.Join(root, "identity"), nil, "en")
	if len(got) != 1 || got[0].PersonID != "mirabel" || got[0].Slots[0].Problems[0] != (Problem{"declaration", mapping + ": Invalid configuration YAML"}) {
		t.Errorf("%+v", got)
	}
}
