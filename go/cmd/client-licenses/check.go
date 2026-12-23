package main

import (
	"bytes"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"

	"guildbotics/go/internal/licenses"
)

const crateDir = `[/\\]([A-Za-z0-9_-]+-[0-9]+\.[0-9]+\.[0-9]+[A-Za-z0-9.+-]*)[/\\]`

var (
	// The linker puts the module list of a Go program between these. The
	// Windows client embeds a second program.
	listStart = []byte("\x30\x77\xaf\x0c\x92\x74\x08\x02\x41\xe1\xc1\x07\xe6\xd6\x18\xe6path\t")
	listEnd   = []byte("\xf9\x32\x43\x31\x86\x18\x20\x72\x00\x82\x42\x10\x41\x16\xd8\xf2")
	// Rust panic messages name the source files of the crates they are in.
	// Each expression starts with fixed text: others take seconds to search.
	crateSources = []*regexp.Regexp{
		regexp.MustCompile(`index\.crates\.io-[0-9a-f]+` + crateDir),
		regexp.MustCompile(`/rust/deps` + crateDir),
	}
	// The compilers whose runtime libraries are linked in.
	compilers = []*regexp.Regexp{
		regexp.MustCompile(`rustc[/\\][0-9a-f]{40}`),
		regexp.MustCompile(`GCC: \([^)]*\) [0-9]+`),
	}
	vendor = regexp.MustCompile(` \([^)]*\)`)
)

// contents is what a built client tells of its parts.
type contents struct {
	system  string
	modules map[string]string // the version by the module path
	crates  map[string]bool   // name-version
	marks   map[string]bool
}

func read(binary []byte) (contents, error) {
	info, err := buildinfo.Read(bytes.NewReader(binary))
	if err != nil {
		return contents{}, err
	}
	c := contents{modules: map[string]string{}, crates: map[string]bool{}, marks: map[string]bool{info.GoVersion: true}}
	for _, setting := range info.Settings {
		if setting.Key == "GOOS" {
			c.system = licenses.System(setting.Value)
		}
	}
	for _, rest := range bytes.Split(binary, listStart)[1:] {
		list, _, _ := bytes.Cut(rest, listEnd)
		program, err := debug.ParseBuildInfo("path\t" + string(list))
		if err != nil {
			return c, err
		}
		for _, module := range program.Deps {
			if module.Replace != nil {
				module = module.Replace
			}
			c.modules[module.Path] = module.Version
		}
	}
	for _, source := range crateSources {
		for _, crate := range source.FindAllSubmatch(binary, -1) {
			c.crates[string(crate[1])] = true
		}
	}
	for _, compiler := range compilers {
		for _, mark := range compiler.FindAll(binary, -1) {
			c.marks[strings.ReplaceAll(vendor.ReplaceAllString(string(mark), ""), `\`, "/")] = true
		}
	}
	return c, nil
}

func check(binary []byte, inventory licenses.Inventory, files fs.FS, stdout io.Writer) error {
	built, err := read(binary)
	if err != nil {
		return err
	}
	list, err := packages(built.system)
	if err != nil {
		return err
	}
	names, err := textNames(files)
	if err != nil {
		return err
	}
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	unlisted := maps.Clone(built.modules)
	crates, marks := map[string]bool{}, map[string]bool{}
	for _, c := range inventory.In(built.system) {
		title, evidence := c.Name+" "+c.Version, "kept by hand: "+c.Note
		switch c.Kind {
		case "module":
			evidence = "linked Go module"
			if version, ok := built.modules[c.Name]; !ok {
				problem("%s is listed, but not in the client", title)
			} else if version != c.Version {
				problem("%s is listed, but the client has %s", title, version)
			}
			delete(unlisted, c.Name)
		case "crate":
			evidence = "dependency of the microsandbox library"
			id := c.Name + "-" + c.Version
			if crates[id] = true; built.crates[id] {
				evidence = "source path in the microsandbox library"
			}
		}
		for _, mark := range c.Marks {
			marks[mark] = true
			if built.marks[mark] || built.crates[mark] {
				evidence = "found " + mark
			}
		}
		if inventory.Licenses[c.License] == "" {
			problem("%s has no reviewed license: %q (the package declares %q)", title, c.License, c.Declared)
		}
		if len(c.Texts) == 0 {
			problem("%s has no license text", title)
		}
		for _, name := range c.Texts {
			text, err := fs.ReadFile(files, "texts/"+name)
			if err != nil {
				problem("%s: %w", title, err)
			} else if !bytes.Contains(binary, text) {
				problem("%s: the client does not contain texts/%s", title, name)
			}
		}
		fmt.Fprintf(stdout, "%s %s\t%s\t%s\t%s\n", c.Kind, title, c.License, evidence, strings.Join(c.Texts, " "))
	}
	for _, path := range slices.Sorted(maps.Keys(unlisted)) {
		problem("the client has the unlisted Go module %s %s", path, unlisted[path])
	}
	for _, id := range slices.Sorted(maps.Keys(built.crates)) {
		if !crates[id] && !marks[id] {
			problem("the client has the unlisted Rust crate %s", id)
		}
	}
	for _, mark := range slices.Sorted(maps.Keys(built.marks)) {
		if !marks[mark] {
			problem("the client has the runtime of an unlisted compiler: %s", mark)
		}
	}
	if version := built.modules[sdk]; version != inventory.NativeSDK {
		problem("the Rust crates are listed for microsandbox %s, but the client has %s", inventory.NativeSDK, version)
	}
	for _, p := range list {
		for _, path := range p.assets() {
			origin := ""
			for prefix, text := range inventory.Assets {
				if strings.HasPrefix(path, prefix) {
					origin = text
				}
			}
			if origin == "" {
				problem("the embedded file %s has no listed origin", path)
			}
			fmt.Fprintf(stdout, "asset %s\t%s\n", path, origin)
		}
	}
	for _, name := range names {
		if !slices.ContainsFunc(inventory.Components, func(c licenses.Component) bool { return slices.Contains(c.Texts, name) }) {
			problem("no component uses texts/%s", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(inventory.Excluded)) {
		fmt.Fprintf(stdout, "excluded %s\t%s\n", name, inventory.Excluded[name])
	}
	if len(problems) != 0 {
		problems = append(problems, errors.New("run go run ./go/cmd/client-licenses update, and review its changes"))
	}
	return errors.Join(problems...)
}
