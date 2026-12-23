// Package licenses has the third-party software of the client builds and the
// notices they are distributed with. go/cmd/client-licenses writes both and
// checks a built client against them.
package licenses

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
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
	// ResolvedCrates is a hash of the crates resolved for it. Most leave no
	// trace in a client, so nothing else tells when one is lost by hand.
	ResolvedCrates string `json:"resolved_crates"`
	// Assets has the component every embedded file is part of, by path prefix.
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

// TextName is the name text is kept under, which tells when it is not whole.
func TextName(text []byte) string {
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:6]) + ".txt"
}

// ReadText reads the text name of files, and refuses what cannot be one.
func ReadText(files fs.FS, name string) ([]byte, error) {
	text, err := fs.ReadFile(files, "texts/"+name)
	if err != nil {
		return nil, err
	}
	// A repository can link a license file to that of another directory. Some
	// ways to download it give the path instead of the text.
	if len(bytes.Fields(text)) < 2 {
		return nil, fmt.Errorf("texts/%s has no license text: %q: restore it from Git", name, text)
	}
	if TextName(text) != name {
		return nil, fmt.Errorf("texts/%s is not the text it was added with, which its name is the hash of: restore it from Git", name)
	}
	return text, nil
}

// Write prints the notices of system's client.
func Write(w io.Writer, files fs.FS, system string) error {
	inventory, err := Load(files)
	if err != nil {
		return err
	}
	// Before anything is printed: a part of the notices could pass for all.
	texts := map[string][]byte{}
	for _, c := range inventory.In(system) {
		for _, name := range c.Texts {
			if texts[name], err = ReadText(files, name); err != nil {
				return err
			}
		}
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
		fmt.Fprintf(out, "\n%s\n%s: %s\n\n%s", strings.Repeat("=", 80), name, strings.Join(used[name], ", "), texts[name])
	}
	return out.Flush()
}
