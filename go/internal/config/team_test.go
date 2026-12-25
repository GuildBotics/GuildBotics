package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// putFile writes text at path, making its directories.
func putFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableConfigRetainsFileReasonAndIOSource(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	config := filepath.Join(root, "config")
	path := filepath.Join(config, "team", "project.yml")
	_, err := LoadTeam(config, filepath.Join(root, "identity"))
	file, ok := errors.AsType[*FileError](err)
	if !ok || file.Path != path || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%#v", err)
	}
	var source error = err
	for errors.Unwrap(source) != nil {
		source = errors.Unwrap(source)
	}
	if err.Error() != path+": cannot read configuration: "+source.Error() {
		t.Error(err)
	}
}

func TestConfigErrorsIdentifyTheFileAndValidationReasonOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ target, content, reason string }{
		{"project", "language: 3", "language must be a string"},
		{"project", "default_person_id: []", "default_person_id must be a string"},
		{"project", "[", "not a YAML mapping"},
		{"identity", "[", "not a YAML mapping"},
		{"identity", "person_id: tamo\nname: Tamo\nprofile: []", "profile is not a YAML mapping"},
		{"identity", "person_id: tamo\nname: Tamo\nis_active: true", "fields that belong in the other file: is_active"},
		{"identity", "person_id: 3\nname: Tamo", "person_id must be a string"},
		{"identity", "person_id: other\nname: Tamo", "ID is not its directory's name"},
		{"identity", "person_id: tamo", "name is required"},
		{"identity", "person_id: tamo\nname: Tamo\nperson_type: []", "person_type must be a string"},
		{"participation", "[", "not a YAML mapping"},
		{"participation", "name: Tamo", "fields that belong in the other file: name"},
		// Misplaced fields are named in the file's order.
		{"participation", "zeta: 1\nname: Tamo", "fields that belong in the other file: zeta, name"},
		{"participation", "is_active: []", "is_active must be true or false"},
	} {
		dir := t.TempDir()
		config, identity := filepath.Join(dir, "config"), filepath.Join(dir, "identity")
		paths := map[string]string{
			"project":       filepath.Join(config, "team", "project.yml"),
			"participation": filepath.Join(config, "team", "members", "tamo", "member.yml"),
			"identity":      filepath.Join(identity, ".guildbotics", "config", "team", "members", "tamo", "identity.yml"),
		}
		putFile(t, paths["project"], "language: en")
		putFile(t, paths["participation"], "is_active: true")
		putFile(t, paths["identity"], "person_id: tamo\nname: Tamo")
		path := paths[c.target]
		putFile(t, path, c.content)
		_, err := LoadTeam(config, identity)
		file, ok := errors.AsType[*FileError](err)
		if !ok || file.Path != path {
			t.Errorf("%s %q: %v", c.target, c.content, err)
			continue
		}
		if message := err.Error(); !strings.Contains(message, c.reason) || strings.Count(message, path) != 1 {
			t.Errorf("%s %q: %s", c.target, c.content, message)
		}
	}
}

func TestAMemberIDIsADirectoryNameEverywhere(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{"tamo", "a_b-1", "com0", "lpt10"} {
		if !ValidPersonID(valid) {
			t.Errorf("%q", valid)
		}
	}
	for _, invalid := range []string{"", "Tamo", "a b", "../x", "con", "com1", "lpt9"} {
		if ValidPersonID(invalid) {
			t.Errorf("%q", invalid)
		}
	}
	// The frozen version's values: none is an ID, and only the reserved
	// names can still be addressed to repair what is stored under them.
	reserved := []string{"con", "nul", "aux", "prn", "com1", "lpt1"}
	escaping := []string{"/private/keys", "../../.ssh", "a/b", `a\b`, `C:\keys`, "a\n", "", ".", ".."}
	for _, value := range slices.Concat(reserved, escaping) {
		if ValidPersonID(value) {
			t.Errorf("%q is an ID", value)
		}
	}
	for _, value := range slices.Concat(reserved, []string{"Alice", "alice.bak", "alice backup", "あいこ"}) {
		if !ValidMemberDirectoryName(value) {
			t.Errorf("%q is no directory name", value)
		}
	}
	for _, value := range slices.Concat(escaping, []string{"a.", "a ", "a\u00a0b", "a\u200bb", "a\ue000"}) {
		if ValidMemberDirectoryName(value) {
			t.Errorf("%q is a directory name", value)
		}
	}
}

func storeIdentity(t *testing.T, root, name string) {
	t.Helper()
	putFile(t, filepath.Join(root, ".guildbotics", "config", "team", "members", name, "identity.yml"), "person_id: "+name+"\n")
}

func TestPersonSecretPrefixFormatIsShared(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for id, prefix := range map[string]string{
		"alice-bak": "ALICE_BAK_", "alice_bak": "ALICE_BAK_", "Alice": "ALICE_", "alıce": "ALICE_", "tamo_1-2": "TAMO_1_2_",
	} {
		if got, err := PersonSecretPrefix(root, id); err != nil || got != prefix {
			t.Errorf("%s: %q %v", id, got, err)
		}
		if got := PersonSecretName(id, "TOKEN"); got != prefix+"TOKEN" {
			t.Errorf("%s: %q", id, got)
		}
	}
}

func TestPersonSecretPrefixRefusesASharedNamespace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	storeIdentity(t, root, "alice-bak")
	// A directory without an identity, or one under no valid name, owns no
	// keys.
	if err := os.MkdirAll(filepath.Join(root, ".guildbotics", "config", "team", "members", "alice_bak"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := PersonSecretPrefix(root, "alice-bak"); err != nil || got != "ALICE_BAK_" {
		t.Errorf("%q %v", got, err)
	}
	_, err := PersonSecretPrefix(root, "alice_bak")
	if conflict, ok := errors.AsType[*PrefixConflict](err); !ok || conflict.PersonID != "alice_bak" ||
		!slices.Equal(conflict.Conflicting, []string{"alice-bak"}) {
		t.Errorf("%v", err)
	}
	// Nor does a file.
	putFile(t, filepath.Join(root, ".guildbotics", "config", "team", "members", "bob-bak"), "stray")
	if got, err := PersonSecretPrefix(root, "bob_bak"); err != nil || got != "BOB_BAK_" {
		t.Errorf("%q %v", got, err)
	}
	// A repair name counts as well, so the collision appears for both.
	storeIdentity(t, root, "Alice")
	_, err = PersonSecretPrefix(root, "alice")
	if conflict, ok := errors.AsType[*PrefixConflict](err); !ok || !slices.Equal(conflict.Conflicting, []string{"Alice"}) {
		t.Errorf("%v", err)
	}
}

func TestTheLanguageIsTheCodeOfTheTag(t *testing.T) {
	t.Parallel()
	for tag, code := range map[string]string{"ja": "ja", "ja-JP": "ja", "EN": "en", "": "en", "日本語": "en"} {
		if got := LanguageCode(tag); got != code {
			t.Errorf("%q: %q", tag, got)
		}
	}
}
