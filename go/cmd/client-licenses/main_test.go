package main

import (
	"encoding/json/v2"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/licenses"
)

// inventoryCopy is a copy of the repository's inventory after change.
func inventoryCopy(t *testing.T, change func(*licenses.Inventory)) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(inventoryDir)); err != nil {
		t.Fatal(err)
	}
	inventory, err := licenses.Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	change(&inventory)
	data, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "components.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func component(t *testing.T, inventory *licenses.Inventory, name string) *licenses.Component {
	t.Helper()
	i := slices.IndexFunc(inventory.Components, func(c licenses.Component) bool { return c.Name == name })
	if i < 0 {
		t.Fatalf("no component %s", name)
	}
	return &inventory.Components[i]
}

func remove(inventory *licenses.Inventory, name string) {
	inventory.Components = slices.DeleteFunc(inventory.Components, func(c licenses.Component) bool { return c.Name == name })
}

func TestABuiltClientIsCheckedAgainstItsNotices(t *testing.T) {
	t.Chdir("../../..")
	client := filepath.Join(t.TempDir(), "client")
	if output, err := exec.CommandContext(t.Context(), "scripts/build-client.sh", "linux", client).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	var report strings.Builder
	if err := run([]string{"check", client}, inventoryDir, &report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"module github.com/alecthomas/kong ", "\tlinked Go module\t",
		"crate tokio ", "\tsource path in the microsandbox library\t", "other Rust standard library ",
		"asset go/internal/base/time_zones.txt\tIANA Time Zone Database\n", "excluded msb and libkrunfw\t",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("the report lacks %q", want)
		}
	}

	const kong = "github.com/alecthomas/kong"
	for name, tc := range map[string]struct {
		change func(*licenses.Inventory)
		want   string
	}{
		"added module":   {func(i *licenses.Inventory) { remove(i, kong) }, "unlisted Go module " + kong},
		"removed module": {func(i *licenses.Inventory) { component(t, i, kong).Name = "example.com/gone" }, "example.com/gone v1.13.0 is listed, but not in the client"},
		"other version":  {func(i *licenses.Inventory) { component(t, i, kong).Version = "v1.0.0" }, kong + " v1.0.0 is listed, but the client has v1."},
		"added crate":    {func(i *licenses.Inventory) { remove(i, "tokio") }, "unlisted Rust crate tokio-"},
		"compiler":       {func(i *licenses.Inventory) { remove(i, "GCC runtime library (libgcc)") }, "runtime of an unlisted compiler: GCC: "},
		"other SDK":      {func(i *licenses.Inventory) { i.NativeSDK = "v0.0.1" }, "the Rust crates are listed for microsandbox v0.0.1"},
		"unreviewed":     {func(i *licenses.Inventory) { component(t, i, kong).License = "" }, kong + " v1.13.0 has no reviewed license"},
		"new terms":      {func(i *licenses.Inventory) { component(t, i, kong).License = "SSPL-1.0" }, `no reviewed license: "SSPL-1.0"`},
		"no text":        {func(i *licenses.Inventory) { component(t, i, kong).Texts = nil }, kong + " v1.13.0 has no license text"},
		"new asset":      {func(i *licenses.Inventory) { delete(i.Assets, "go/internal/base/time_zones.txt") }, "embedded file go/internal/base/time_zones.txt has no listed origin"},
	} {
		t.Run(name, func(t *testing.T) {
			err := run([]string{"check", client}, inventoryCopy(t, tc.change), io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want %q in %v", tc.want, err)
			}
		})
	}
	t.Run("texts", func(t *testing.T) {
		var texts []string
		dir := inventoryCopy(t, func(i *licenses.Inventory) { texts = component(t, i, "sea-bae").Texts })
		text := filepath.Join(dir, "texts", texts[0])
		if err := os.WriteFile(text, []byte("Other terms\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"check", client}, dir, io.Discard); err == nil || !strings.Contains(err.Error(), "the client does not contain texts/"+texts[0]) {
			t.Error(err)
		}
		if err := os.Rename(text, filepath.Join(dir, "texts", "unused.txt")); err != nil {
			t.Fatal(err)
		}
		err := run([]string{"check", client}, dir, io.Discard)
		if err == nil || !strings.Contains(err.Error(), texts[0]+": no such file") || !strings.Contains(err.Error(), "no component uses texts/unused.txt") {
			t.Error(err)
		}
	})
}

// The committed inventory is that of the modules every client links now, so
// a pull request needs no build of each system to show a changed module.
func TestUpdateKeepsTheReviewOfUnchangedComponentsOnly(t *testing.T) {
	t.Chdir("../../..")
	const kong, yaml = "github.com/alecthomas/kong", "go.yaml.in/yaml/v3"
	dir := inventoryCopy(t, func(*licenses.Inventory) {})
	if err := run([]string{"update"}, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(names(t, dir), "../components.json") {
		want, err := os.ReadFile(filepath.Join(inventoryDir, "texts", name))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "texts", name)); err != nil || string(got) != string(want) {
			t.Errorf("%s is not up to date: run go run ./go/cmd/client-licenses update (%v)", name, err)
		}
	}
	if len(names(t, dir)) != len(names(t, inventoryDir)) {
		t.Error("texts are not up to date: run go run ./go/cmd/client-licenses update")
	}

	dir = inventoryCopy(t, func(i *licenses.Inventory) {
		component(t, i, kong).Version = "v1.0.0"
		component(t, i, yaml).Texts = component(t, i, kong).Texts
	})
	if err := run([]string{"update"}, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	updated, err := licenses.Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if c := component(t, &updated, kong); c.Version == "v1.0.0" || c.License != "MIT" {
		t.Errorf("the same text of another version needs no review: %+v", c)
	}
	if c := component(t, &updated, yaml); c.License != "" {
		t.Errorf("another text needs a review: %+v", c)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	names, err := textNames(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// A crate's declaration is accepted, except where the crate has software of
// others in it: its declaration may cover the binding only.
func TestUpdateResolvesTheCratesOfTheNativeLibrary(t *testing.T) {
	t.Chdir("../../..")
	source := t.TempDir()
	const text = "Copyright (c) Example\n"
	// The image CI runs in need not have Rust. This answers as cargo tree does.
	bin := t.TempDir()
	const cargo = `#!/bin/sh
echo "microsandbox-go v0.0.0 ($PWD)"
echo "bound-sys v1.0.0"
echo "plain v1.0.0"
echo "plain v1.0.0"
case "$*" in *windows*) echo "windows-only v1.0.0" ;; esac
`
	if err := os.WriteFile(filepath.Join(bin, "cargo"), []byte(cargo), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for name, manifest := range map[string]string{
		"plain":        "license = \"MIT/Apache-2.0\"\nrepository = \"https://github.com/example/plain.git\"\n",
		"bound-sys":    "license = \"MIT\"\nlinks = \"bound\"\n",
		"windows-only": "license = \"Example-1.0\"\n",
	} {
		dir := filepath.Join(source, "vendor-crates", name+"-1.0.0")
		write(t, filepath.Join(dir, "Cargo.toml"), "[package]\nname = \""+name+"\"\nversion = \"1.0.0\"\n"+manifest)
		write(t, filepath.Join(dir, ".cargo_vcs_info.json"), `{"git":{"sha1":"abc"},"path_in_vcs":"crates/`+name+`"}`)
		write(t, filepath.Join(dir, "LICENSE-MIT"), text)
		write(t, filepath.Join(dir, "tests/LICENSE"), "Of the tests\n")
	}
	dir := inventoryCopy(t, func(*licenses.Inventory) {})
	if err := run([]string{"update", source}, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	updated, err := licenses.Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	all := []string{"linux", "macos", "windows"}
	for name, want := range map[string]struct {
		license, source string
		systems         []string
	}{
		"plain":        {"MIT OR Apache-2.0", "https://github.com/example/plain/tree/abc/crates/plain", all},
		"bound-sys":    {"", "https://crates.io/crates/bound-sys/1.0.0", all},
		"windows-only": {"", "https://crates.io/crates/windows-only/1.0.0", []string{"windows"}},
	} {
		c := component(t, &updated, name)
		if c.License != want.license || c.Source != want.source || !slices.Equal(c.Systems, want.systems) || len(c.Texts) != 1 {
			t.Errorf("%+v", c)
		} else if got, err := os.ReadFile(filepath.Join(dir, "texts", c.Texts[0])); err != nil || string(got) != text {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if slices.ContainsFunc(updated.Components, func(c licenses.Component) bool { return c.Name == "tokio" }) {
		t.Error("a crate the library no longer has is still listed")
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
