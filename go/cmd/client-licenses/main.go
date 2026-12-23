// Command client-licenses keeps the third-party notices in the client builds
// (go/internal/licenses) equal to what the builds contain.
//
//	client-licenses check BINARY
//	client-licenses update [MICROSANDBOX_SOURCE]
//
// check compares a built client with the inventory, prints what the client
// contains with the texts shown for it, and fails on a difference. update
// writes the inventory and the texts for the current dependencies. A changed
// microsandbox SDK needs its source, prepared as the update-dependencies
// skill says. Entries update leaves without a license are for review.
package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/licenses"
)

// inventoryDir is the inventory's directory in the repository.
const inventoryDir = "go/internal/licenses"

const sdk = "github.com/superradcompany/microsandbox/sdk/go"

type target struct{ system, goos, goarch, tags, rust string }

// targets are the client builds scripts/build-client.sh makes.
var targets = []target{
	{"linux", "linux", "amd64", "", "x86_64-unknown-linux-gnu"},
	{"macos", "darwin", "arm64", "client_keychain", "aarch64-apple-darwin"},
	{"windows", "windows", "amd64", "embed_supervisor", "x86_64-pc-windows-msvc"},
}

func main() {
	if err := run(os.Args[1:], inventoryDir, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, dir string, stdout io.Writer) error {
	inventory, err := licenses.Load(os.DirFS(dir))
	if err != nil {
		return err
	}
	switch {
	case len(args) == 2 && args[0] == "check":
		binary, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		built, err := read(binary, os.DirFS(dir))
		if err != nil {
			return err
		}
		return check(built, binary, inventory, os.DirFS(dir), stdout)
	case len(args) == 1 && args[0] == "update":
		return update(inventory, dir, "")
	case len(args) == 2 && args[0] == "update":
		return update(inventory, dir, args[1])
	}
	return errors.New("usage: client-licenses check BINARY | update [MICROSANDBOX_SOURCE]")
}

// goPackage is what `go list` tells of a package in a client.
type goPackage struct {
	ImportPath, Dir                                       string
	Standard                                              bool
	GoFiles, CgoFiles, CFiles, SFiles, HFiles, EmbedFiles []string
	Module                                                *struct{ Path, Version, Dir string }
}

// packages lists the packages in system's client.
func packages(system string) ([]goPackage, error) {
	for _, target := range targets {
		if target.system != system {
			continue
		}
		commands := []string{"./go/cmd/guildbotics-client"}
		if system == "windows" {
			commands = append(commands, "./go/cmd/runner-supervisor")
		}
		// The supervisor's executable exists only in the build: -e.
		cmd := exec.Command("go", append([]string{"list", "-e", "-deps", "-json", "-tags", target.tags}, commands...)...)
		cmd.Env = append(os.Environ(), "GOOS="+target.goos, "GOARCH="+target.goarch, "CGO_ENABLED=1")
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list for %s: %w", system, err)
		}
		var list []goPackage
		// One object after another, each closed at the start of a line.
		for object := range bytes.SplitAfterSeq(out, []byte("\n}\n")) {
			if len(bytes.TrimSpace(object)) == 0 {
				continue
			}
			var p goPackage
			if err := json.Unmarshal(object, &p); err != nil {
				return nil, err
			}
			list = append(list, p)
		}
		return list, nil
	}
	return nil, fmt.Errorf("no client for %q", system)
}

// assets are the paths of the files p embeds: from the repository's root, or
// from the module path in another module.
func (p goPackage) assets() []string {
	if p.Standard || p.Module == nil {
		return nil
	}
	base, _ := filepath.Rel(p.Module.Dir, p.Dir)
	if p.Module.Version != "" {
		base = p.Module.Path + "/" + base
	}
	paths := make([]string, len(p.EmbedFiles))
	for i, file := range p.EmbedFiles {
		paths[i] = strings.TrimPrefix(filepath.ToSlash(filepath.Join(base, file)), "./")
	}
	return paths
}

// textNames are the names of the texts in files.
func textNames(files fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(files, "texts")
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names, err
}
