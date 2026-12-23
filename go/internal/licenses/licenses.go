// Package licenses has the third-party software of the client builds and the
// notices they are distributed with. go/cmd/client-licenses writes both and
// checks a built client against them.
package licenses

import (
	"bufio"
	"embed"
	"encoding/json/v2"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

// Inventory is components.json.
type Inventory struct {
	// Licenses has each accepted license expression, with how the notices or
	// the build meet its terms.
	Licenses   map[string]string `json:"licenses"`
	Components []Component       `json:"components"`
	// NativeSDK is the microsandbox SDK version the crates were resolved for.
	NativeSDK string `json:"native_sdk"`
	// Assets has the origin of every embedded file, by path prefix.
	Assets map[string]string `json:"assets"`
	// Omitted has the license files not reproduced, by component and path.
	Omitted map[string]string `json:"omitted"`
	// Excluded has the software a client does not contain, with the reason.
	Excluded map[string]string `json:"excluded"`
}

// Component is one piece of software in the clients of Systems.
type Component struct {
	// Kind is module (Go), crate (Rust), or other, which is kept by hand.
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
	// Declared is the license the package itself declares, and License the
	// reviewed conclusion for what is distributed. An empty one is unreviewed.
	Declared string   `json:"declared,omitempty"`
	License  string   `json:"license"`
	Source   string   `json:"source"`
	Systems  []string `json:"systems"`
	Texts    []string `json:"texts"`
	// Marks are the strings a binary identifies an other component by.
	Marks []string `json:"marks,omitempty"`
	Note  string   `json:"note,omitempty"`
}

//go:embed components.json texts
var files embed.FS

// Files are the embedded inventory and texts.
func Files() fs.FS { return files }

// Load reads the inventory of a directory laid out as this package's.
func Load(files fs.FS) (Inventory, error) {
	var inventory Inventory
	data, err := fs.ReadFile(files, "components.json")
	if err == nil {
		err = json.Unmarshal(data, &inventory)
	}
	return inventory, err
}

// System is the name clients of goos are distributed under.
func System(goos string) string {
	if goos == "darwin" {
		return "macos"
	}
	return goos
}

// In is the components of system's client.
func (i Inventory) In(system string) []Component {
	return slices.DeleteFunc(slices.Clone(i.Components), func(c Component) bool {
		return !slices.Contains(c.Systems, system)
	})
}

// Write prints the notices of system's client.
func Write(w io.Writer, files fs.FS, system string) error {
	inventory, err := Load(files)
	if err != nil {
		return err
	}
	out := bufio.NewWriter(w)
	fmt.Fprintf(out, "Third-party software in the GuildBotics client for %s\n", system)
	used, licenses := map[string][]string{}, map[string]bool{}
	for _, c := range inventory.In(system) {
		title := c.Name + " " + c.Version
		fmt.Fprintf(out, "\n%s\n  License: %s\n  Source: %s\n  Texts: %s\n", title, c.License, c.Source, strings.Join(c.Texts, ", "))
		if c.Note != "" {
			fmt.Fprintf(out, "  Note: %s\n", c.Note)
		}
		licenses[c.License] = true
		for _, text := range c.Texts {
			used[text] = append(used[text], title)
		}
	}
	fmt.Fprint(out, "\nHow the license terms are met\n\n")
	for _, license := range slices.Sorted(maps.Keys(licenses)) {
		fmt.Fprintf(out, "%s: %s\n", license, inventory.Licenses[license])
	}
	for _, name := range slices.Sorted(maps.Keys(used)) {
		text, err := fs.ReadFile(files, "texts/"+name)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "\n%s\n%s: %s\n\n%s", strings.Repeat("=", 80), name, strings.Join(used[name], ", "), text)
	}
	return out.Flush()
}
