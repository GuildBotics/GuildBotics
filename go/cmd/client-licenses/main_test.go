package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
	data, err := encode(inventory)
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
	binary, err := os.ReadFile(client)
	if err != nil {
		t.Fatal(err)
	}
	// Include the GCC 15 marker even on Bookworm. The CLI below also
	// checks the original client built by the host compiler.
	binary = append(binary, "\x00GCC: (Ubuntu 15.2.0-16ubuntu1) 15.2.0\x00"...)
	built, err := read(binary, os.DirFS(inventoryDir))
	if err != nil {
		t.Fatal(err)
	}
	// The changed inventories are looked for in what the client embeds of this
	// one. Going through the whole client takes the race detector long.
	embedded, err := os.ReadFile(filepath.Join(inventoryDir, "components.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names(t, inventoryDir) {
		text, err := licenses.ReadText(os.DirFS(inventoryDir), name)
		if err != nil {
			t.Fatal(err)
		}
		embedded = append(embedded, text...)
	}
	checkCopy := func(dir string) error {
		inventory, err := licenses.Load(os.DirFS(dir))
		if err != nil {
			return err
		}
		return check(built, embedded, inventory, os.DirFS(dir), io.Discard)
	}
	if err := checkCopy(inventoryCopy(t, func(*licenses.Inventory) {})); err != nil {
		t.Fatal(err)
	}
	var report strings.Builder
	if err := run([]string{"check", client}, inventoryDir, &report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"module github.com/alecthomas/kong ", "\tlinked Go module\t",
		"crate tokio ", "\tsource path in the microsandbox library\t", "other Rust standard library ", "\tfound GCC: ",
		"asset go/internal/base/time_zones.txt\tIANA Time Zone Database\n", "excluded msb and libkrunfw\t",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("the report lacks %q", want)
		}
	}

	// Each change is to another component, and each problem names its own.
	version := func(c *licenses.Component) string { return c.Name + " " + c.Version }
	var wants []string
	want := func(message string) { wants = append(wants, message) }
	err = checkCopy(inventoryCopy(t, func(i *licenses.Inventory) {
		at := func(name string) *licenses.Component { return component(t, i, name) }
		kong := *at("github.com/alecthomas/kong")
		// The parts of the client and the list differ.
		want("the client has another inventory")
		c := at("github.com/coder/websocket")
		want(c.Name + " v0.0.1 is listed, but the client has " + c.Version)
		c.Version = "v0.0.1"
		want("the client has the unlisted Go module " + kong.Name + " " + kong.Version)
		want("example.com/gone " + kong.Version + " is listed, but not in the client")
		at(kong.Name).Name = "example.com/gone"
		want("the client has the unlisted Rust crate tokio-")
		want("the crates are not those update resolved")
		remove(i, "tokio")
		want("code of an unlisted compiler or C library: GCC: 15")
		remove(i, "GCC runtime library (libgcc)")
		want("code of an unlisted compiler or C library: /lib64/ld-linux")
		remove(i, "GNU C Library startup code")
		want("the Rust crates are listed for microsandbox v0.0.1")
		i.NativeSDK = "v0.0.1"
		want("the embedded file go/internal/base/time_zones.txt is of no listed component")
		remove(i, "IANA Time Zone Database")
		want("the embedded file hub-update.json is of no listed component")
		delete(i.Assets, "hub-update.json")
		// The licenses are not reviewed, or not shown.
		c = at("go.yaml.in/yaml/v3")
		want(version(c) + ` has no reviewed license: ""`)
		c.License = ""
		c = at("github.com/pelletier/go-toml/v2")
		want(version(c) + ` has no reviewed license: "SSPL-1.0"`)
		c.License = "SSPL-1.0"
		c = at("webpki-roots")
		want(version(c) + ` has no reviewed license: "CDLA-Permissive-2.0"`)
		i.Licenses[c.License] = " "
		c = at("github.com/sirupsen/logrus")
		want(version(c) + " has no license text")
		c.Texts = nil
		c = at("option-ext")
		want(version(c) + ": no text has the terms of MPL-2.0")
		c.Texts = kong.Texts
		c = at("enum_dispatch")
		want(version(c) + ": no text has the terms of Apache-2.0")
		c.License = c.Declared
		c = at("msb_krun")
		want(version(c) + ": no text has the terms of Apache-2.0, BSD-3-Clause")
		c.Texts = kong.Texts
		// The entries hide a component.
		c = at("golang.org/x/net")
		want(version(c) + " is listed for unknown systems: []")
		c.Systems = nil
		c = at("golang.org/x/sys")
		want(version(c) + ` is listed for unknown systems: ["Linux"]`)
		c.Systems = []string{"Linux"}
		c = at("anyhow")
		want("creat " + version(c) + " has no known kind, name, version or source")
		c.Kind = "creat"
		c = at("golang.org/x/text")
		want(version(c) + " has no known kind, name, version or source")
		c.Source = ""
		c = at("golang.org/x/sync")
		want(version(c) + " is listed twice")
		i.Components = append(i.Components, *c)
	}))
	for _, want := range wants {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no problem has %q:\n%v", want, err)
		}
	}

	// Only the notices that refer to the Apache license are left.
	err = checkCopy(inventoryCopy(t, func(i *licenses.Inventory) {
		i.Components = slices.DeleteFunc(i.Components, func(c licenses.Component) bool { return c.Name != "md5" })
	}))
	if err == nil || !strings.Contains(err.Error(), "no text is the Apache license") {
		t.Error(err)
	}

	// Damaged texts: a client built with them contains them too.
	wants = nil
	dir := inventoryCopy(t, func(*licenses.Inventory) {})
	inventory, err := licenses.Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]struct {
		text func(whole string) string
		want string
	}{
		"github.com/alecthomas/kong":      {func(string) string { return "" }, "has no license text"},
		"github.com/coder/websocket":      {func(string) string { return "\n \n" }, "has no license text"},
		"github.com/pelletier/go-toml/v2": {func(whole string) string { return whole[:len(whole)/2] }, "is not the text it was added with"},
		"github.com/google/uuid":          {strings.ToUpper, "is not the text it was added with"},
	} {
		text := component(t, &inventory, name).Texts[0]
		path := filepath.Join(dir, "texts", text)
		whole, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want("texts/" + text + " " + damage.want)
		if err := os.WriteFile(path, []byte(damage.text(string(whole))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed := component(t, &inventory, "option-ext").Texts[0]
	want(removed + ": no such file")
	other := []byte("Other terms\n")
	want("no component uses texts/" + licenses.TextName(other))
	if err := errors.Join(os.Remove(filepath.Join(dir, "texts", removed)), os.WriteFile(filepath.Join(dir, "texts", licenses.TextName(other)), other, 0o600)); err != nil {
		t.Fatal(err)
	}
	notBuilt := []byte("A text the client was built without\n")
	want("the client does not contain texts/" + licenses.TextName(notBuilt))
	component(t, &inventory, "github.com/zalando/go-keyring").Texts = []string{licenses.TextName(notBuilt)}
	if err := os.WriteFile(filepath.Join(dir, "texts", licenses.TextName(notBuilt)), notBuilt, 0o600); err != nil {
		t.Fatal(err)
	}
	err = check(built, embedded, inventory, os.DirFS(dir), io.Discard)
	for _, want := range wants {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no problem has %q:\n%v", want, err)
		}
	}
}

// Most crates leave no trace in a client.
func TestACrateLostOrChangedByHandIsNoticed(t *testing.T) {
	for name, change := range map[string]func(*licenses.Inventory){
		"lost":            func(i *licenses.Inventory) { remove(i, "option-ext") },
		"another version": func(i *licenses.Inventory) { component(t, i, "option-ext").Version = "0.1.0" },
		"fewer systems":   func(i *licenses.Inventory) { component(t, i, "option-ext").Systems = []string{"linux"} },
	} {
		inventory, err := licenses.Load(licenses.Files())
		if err != nil {
			t.Fatal(err)
		}
		if problems := invalid(inventory); len(problems) != 0 {
			t.Fatal(problems)
		}
		change(&inventory)
		if len(invalid(inventory)) != 1 {
			t.Errorf("%s: %v", name, invalid(inventory))
		}
	}
}

// The committed inventory is that of the modules every client links now, so
// a pull request needs no build of each system to show a changed module.
func TestUpdateKeepsTheReviewOfUnchangedComponentsOnly(t *testing.T) {
	t.Chdir("../../..")
	const kong, yaml = "github.com/alecthomas/kong", "go.yaml.in/yaml/v3"
	want, err := licenses.Load(os.DirFS(inventoryDir))
	if err != nil {
		t.Fatal(err)
	}
	// Kong is reviewed with the same text in another version, and YAML with
	// another text.
	dir := inventoryCopy(t, func(i *licenses.Inventory) {
		component(t, i, kong).Version = "v1.0.0"
		component(t, i, kong).Note = "Found in v1.0.0"
		component(t, i, yaml).Texts = component(t, i, kong).Texts
	})
	if err := run([]string{"update"}, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	got, err := licenses.Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	if c := component(t, &got, kong); c.License != "MIT" {
		t.Errorf("the same text of another version needs no review: %+v", c)
	}
	if c := component(t, &got, yaml); c.License != "" {
		t.Errorf("another text needs a review: %+v", c)
	}
	component(t, &got, yaml).License = component(t, &want, yaml).License
	component(t, &got, yaml).Note = component(t, &want, yaml).Note
	if !reflect.DeepEqual(got, want) {
		t.Error("the inventory is not up to date: run go run ./go/cmd/client-licenses update")
	}
	if !slices.Equal(names(t, dir), names(t, inventoryDir)) {
		t.Error("the texts are not up to date: run go run ./go/cmd/client-licenses update")
	}
	for _, name := range names(t, dir) {
		if _, err := licenses.ReadText(os.DirFS(dir), name); err != nil {
			t.Error(err)
		}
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
	dir := inventoryCopy(t, func(i *licenses.Inventory) {
		i.Components = slices.DeleteFunc(i.Components, func(c licenses.Component) bool { return c.Kind != "crate" })
	})
	inventory, err := licenses.Load(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	// The Go modules are the subject of the test above, and take long to read.
	u := newUpdater(inventory, dir)
	if err := errors.Join(u.crates(source), u.write()); err != nil {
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
	if problems := invalid(updated); len(problems) != 0 {
		t.Error(problems)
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

// Every accepted license has a phrase to find its text by.
func TestEveryAcceptedLicenseHasItsTerms(t *testing.T) {
	inventory, err := licenses.Load(licenses.Files())
	if err != nil {
		t.Fatal(err)
	}
	shown := ""
	for _, phrase := range terms {
		shown += words([]byte(phrase))
	}
	for license := range inventory.Licenses {
		if missing := missingTerms(license, shown); len(missing) != 0 {
			t.Errorf("%s: no terms for %q", license, missing)
		}
	}
	if missing := missingTerms("(MIT OR Apache-2.0) AND AFL-2.1", words([]byte(terms["Apache-2.0"]))); !slices.Equal(missing, []string{"MIT", "AFL-2.1"}) {
		t.Errorf("%q", missing)
	}
}
