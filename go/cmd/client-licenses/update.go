package main

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/licenses"
)

var (
	licenseFile = regexp.MustCompile(`(?i)^(un)?(licen[cs]e|copying|copyright|notice|patents|third[-_]party)|[-.](licen[cs]e|copying)(\.(txt|md))?$`)
	// Tests and tools of a bundled library are not built into the crate.
	notBuilt  = regexp.MustCompile(`^(tests?|testdata|vectors|googletest|wycheproof.*|examples|benches|fuzz|cmake|build|contrib|programs)$`)
	comment   = regexp.MustCompile(`(?m)(?:^[ \t]*//.*\n)+|(?s:/\*.*?\*/)`)
	copyright = regexp.MustCompile(`(?im)^.*\bcopyright\b.*(?:[0-9]{4}|authors).*$`)
	notice    = regexp.MustCompile(`(?i)\bcopyright\b.*(?:[0-9]{4}|authors)|permission is hereby granted|redistributions? of source`)
	symbols   = regexp.MustCompile(`[^\pL\pN]+`)
)

// updater collects the components of all clients anew.
type updater struct {
	old, new licenses.Inventory
	dir      string
	texts    map[string][]byte
	bundling map[string]bool // the crates with software of others in them
	// blocks are the comments with a notice in each Go or C file: most files
	// are in the clients of all systems.
	blocks map[string][][]byte
}

func newUpdater(inventory licenses.Inventory, dir string) *updater {
	u := updater{old: inventory, new: inventory, dir: dir, texts: map[string][]byte{}, bundling: map[string]bool{},
		blocks: map[string][][]byte{}}
	u.new.Components = nil
	return &u
}

func update(inventory licenses.Inventory, dir, source string) error {
	u := newUpdater(inventory, dir)
	if err := u.modules(); err != nil {
		return err
	}
	if source != "" {
		if err := u.crates(source); err != nil {
			return err
		}
	}
	for _, c := range inventory.Components {
		if c.Kind == "other" && c.Name != "Go" || c.Kind == "crate" && source == "" {
			u.add(c, nil)
		}
	}
	return u.write()
}

// add puts one component in the new inventory, keeping the reviewed license
// of an entry whose declaration and texts are still the same.
func (u *updater) add(c licenses.Component, texts map[string][]byte) {
	for i, other := range u.new.Components {
		if other.Kind == c.Kind && other.Name == c.Name && other.Version == c.Version {
			for _, system := range c.Systems {
				if !slices.Contains(other.Systems, system) {
					u.new.Components[i].Systems = append(u.new.Components[i].Systems, system)
				}
			}
			for name := range u.collect(c, texts) {
				if !slices.Contains(other.Texts, name) {
					u.new.Components[i].Texts = append(u.new.Components[i].Texts, name)
				}
			}
			return
		}
	}
	for name := range u.collect(c, texts) {
		c.Texts = append(c.Texts, name)
	}
	u.new.Components = append(u.new.Components, c)
}

// collect keeps the texts of c that are reproduced, and returns their names.
func (u *updater) collect(c licenses.Component, texts map[string][]byte) map[string]bool {
	names := map[string]bool{}
	for path, text := range texts {
		if u.new.Omitted[c.Name+"/"+path] != "" {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " \t\f")
		}
		text = []byte(strings.Trim(strings.Join(lines, "\n"), "\n") + "\n")
		name := licenses.TextName(text)
		names[name], u.texts[name] = true, text
	}
	return names
}

// review carries the reviewed fields of the previous inventory over.
func (u *updater) review(c *licenses.Component) {
	slices.Sort(c.Systems)
	slices.Sort(c.Texts)
	if c.Kind == "other" && c.Name != "Go" {
		return
	}
	// The entry of the same version comes before that of the one it replaces.
	previous := slices.Clone(u.old.Components)
	slices.SortStableFunc(previous, func(a, b licenses.Component) int {
		return cmp.Compare(min(1, len(strings.TrimPrefix(a.Version, c.Version))), min(1, len(strings.TrimPrefix(b.Version, c.Version))))
	})
	declared := !u.bundling[c.Name]
	for _, p := range previous {
		if p.Kind == c.Kind && p.Name == c.Name && p.License != p.Declared {
			declared = false
		}
		if p.Kind != c.Kind || p.Name != c.Name || p.Declared != c.Declared || p.License == "" {
			continue
		}
		if len(c.Texts) == 0 {
			// The package ships none: the texts were added by hand.
			c.Texts = p.Texts
		}
		if slices.Equal(p.Texts, c.Texts) {
			c.License = p.License
			if p.Version == c.Version {
				// What was found in one version need not hold for the next.
				c.Note = p.Note
			}
			return
		}
	}
	// An accepted declaration needs no other conclusion, unless a review came
	// to one or the crate bundles a library its declaration may leave out.
	if declared && u.new.Licenses[c.Declared] != "" {
		c.License = c.Declared
	}
}

func (u *updater) modules() error {
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return err
	}
	for _, target := range targets {
		list, err := packages(target.system)
		if err != nil {
			return err
		}
		components, texts, sources := map[string]licenses.Component{}, map[string]map[string][]byte{}, map[string][]string{}
		for _, p := range list {
			c := licenses.Component{Kind: "other", Name: "Go", Version: strings.TrimPrefix(runtime.Version(), "go"),
				Source: "https://go.dev/dl/", Marks: []string{runtime.Version()}, Systems: []string{target.system}}
			root := strings.TrimSpace(string(goroot))
			if p.Module != nil {
				if p.Module.Version == "" {
					continue
				}
				root = p.Module.Dir
				c = licenses.Component{Kind: "module", Name: p.Module.Path, Version: p.Module.Version,
					Source: "https://pkg.go.dev/" + p.Module.Path + "@" + p.Module.Version, Systems: c.Systems}
			}
			if texts[c.Name] == nil {
				components[c.Name], texts[c.Name] = c, map[string][]byte{}
			}
			// A part of a module can have a license of its own.
			for dir := p.Dir; ; dir = filepath.Dir(dir) {
				if err := licenseFiles(root, dir, texts[c.Name]); err != nil {
					return err
				}
				if dir == root || dir == filepath.Dir(dir) {
					break
				}
			}
			for _, file := range slices.Concat(p.GoFiles, p.CgoFiles, p.CFiles, p.SFiles, p.HFiles) {
				sources[c.Name] = append(sources[c.Name], filepath.Join(p.Dir, file))
			}
		}
		for name, c := range components {
			notices, err := u.sourceNotices(sources[name], texts[name])
			if err != nil {
				return err
			}
			if notices != nil {
				texts[name]["(source files)"] = notices
			}
			u.add(c, texts[name])
		}
	}
	return nil
}

// licenseFiles reads the license files in dir into texts, by the path from root.
func licenseFiles(root, dir string, texts map[string][]byte) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !licenseFile.MatchString(entry.Name()) || strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if texts[filepath.ToSlash(rel)], err = os.ReadFile(path); err != nil {
			return err
		}
	}
	return nil
}

// sourceNotices are the notices that only comments in the source files have:
// those naming a copyright holder the license files do not, or carrying terms.
func (u *updater) sourceNotices(files []string, texts map[string][]byte) ([]byte, error) {
	known := " the go authors all rights reserved "
	for _, text := range texts {
		known += words(text)
	}
	slices.Sort(files)
	var blocks [][]byte
	seen := map[string]bool{}
	for _, file := range files {
		found, done := u.blocks[file]
		if !done {
			source, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			for _, block := range comment.FindAll(source, -1) {
				if notice.Match(block) {
					found = append(found, block)
				}
			}
			u.blocks[file] = found
		}
		for _, block := range found {
			if seen[words(block)] {
				continue
			}
			seen[words(block)] = true
			unknown := bytes.Contains(bytes.ToLower(block), []byte("permission is hereby granted")) ||
				bytes.Contains(bytes.ToLower(block), []byte("redistributions of source"))
			for _, line := range copyright.FindAll(block, -1) {
				holder := strings.TrimSpace(words(line))
				unknown = unknown || !strings.Contains(holder, "the go authors") && !strings.Contains(known, holder)
			}
			if unknown {
				blocks = append(blocks, bytes.TrimSpace(block))
			}
		}
	}
	if blocks == nil {
		return nil, nil
	}
	return slices.Concat([]byte("Notices in the source files:\n\n"), bytes.Join(blocks, []byte("\n\n"))), nil
}

// crates resolves the native library as the microsandbox release builds it.
func (u *updater) crates(source string) error {
	lock, err := exec.Command("go", "list", "-m", "-f", "{{.Version}}", sdk).Output()
	if err != nil {
		return err
	}
	u.new.NativeSDK = strings.TrimSpace(string(lock))
	for _, target := range targets {
		cmd := exec.Command("cargo", "tree", "--locked", "--offline", "-p", "microsandbox-go", "--target", target.rust,
			"-e", "normal", "--prefix", "none", "--no-dedupe", "-f", "{p}")
		cmd.Dir, cmd.Stderr = source, os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("cargo tree for %s: %w", target.system, err)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		slices.Sort(lines)
		for _, line := range slices.Compact(lines) {
			name, version, ok := strings.Cut(line, " v")
			if !ok || strings.Contains(version, " (/") {
				// microsandbox's own crates are under the SDK module's license.
				continue
			}
			version, _, _ = strings.Cut(version, " ")
			if err := u.crate(filepath.Join(source, "vendor-crates", name+"-"+version), name, version, target.system); err != nil {
				return err
			}
		}
	}
	u.new.ResolvedCrates = resolved(u.new.Components)
	return nil
}

func (u *updater) crate(dir, name, version, system string) error {
	data, err := os.ReadFile(filepath.Join(dir, "Cargo.toml"))
	if err != nil {
		return err
	}
	var manifest struct {
		Package struct{ License, Repository, Links string }
	}
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	c := licenses.Component{Kind: "crate", Name: name, Version: version, Systems: []string{system},
		Declared: strings.Join(strings.Fields(strings.ReplaceAll(manifest.Package.License, "/", " OR ")), " "), Source: "https://crates.io/crates/" + name + "/" + version}
	// The commit the package was made from.
	var origin struct {
		Git  struct{ SHA1 string } `json:"git"`
		Path string                `json:"path_in_vcs"`
	}
	if data, err := os.ReadFile(filepath.Join(dir, ".cargo_vcs_info.json")); err == nil {
		if err := json.Unmarshal(data, &origin, json.MatchCaseInsensitiveNames(true)); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		if repository, ok := strings.CutPrefix(manifest.Package.Repository, "https://github.com/"); ok {
			parts := strings.SplitN(strings.TrimSuffix(repository, ".git"), "/", 3)
			c.Source = strings.TrimSuffix("https://github.com/"+strings.Join(parts[:2], "/")+"/tree/"+origin.Git.SHA1+"/"+origin.Path, "/")
		}
	}
	texts := map[string][]byte{}
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		if path != dir && notBuilt.MatchString(entry.Name()) {
			return fs.SkipDir
		}
		if entry.Name() != "LICENSES" {
			return licenseFiles(dir, path, texts)
		}
		files, err := os.ReadDir(path)
		for _, file := range files {
			if err == nil {
				texts["LICENSES/"+file.Name()], err = os.ReadFile(filepath.Join(path, file.Name()))
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	if manifest.Package.Links != "" {
		u.bundling[name] = true
	}
	for path := range texts {
		if strings.Contains(strings.TrimPrefix(path, "LICENSES/"), "/") {
			u.bundling[name] = true
		}
	}
	u.add(c, texts)
	return nil
}

func (u *updater) write() error {
	for i := range u.new.Components {
		c := &u.new.Components[i]
		u.review(c)
		for _, name := range c.Texts {
			if u.texts[name] == nil {
				text, err := licenses.ReadText(os.DirFS(u.dir), name)
				if err != nil {
					return err
				}
				u.texts[name] = text
			}
		}
	}
	slices.SortFunc(u.new.Components, func(a, b licenses.Component) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version))
	})
	data, err := encode(u.new)
	if err != nil {
		return err
	}
	names, err := textNames(os.DirFS(u.dir))
	if err != nil {
		return err
	}
	errs := []error{os.WriteFile(filepath.Join(u.dir, "components.json"), data, 0o644)}
	for _, name := range names {
		if u.texts[name] == nil {
			errs = append(errs, os.Remove(filepath.Join(u.dir, "texts", name)))
		}
	}
	for name, text := range u.texts {
		errs = append(errs, os.WriteFile(filepath.Join(u.dir, "texts", name), text, 0o644))
	}
	return errors.Join(errs...)
}

// encode is inventory as components.json.
func encode(inventory licenses.Inventory) ([]byte, error) {
	data, err := json.Marshal(inventory, jsontext.WithIndent("  "), json.Deterministic(true))
	return append(data, '\n'), err
}
