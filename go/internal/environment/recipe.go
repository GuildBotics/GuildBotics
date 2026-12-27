package environment

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// Step is one script a snapshot is built with.
type Step = vm.BuildStep

// Recipe is everything that changes a snapshot's contents, in order.
type Recipe struct {
	Image string
	Steps []Step
}

// LoadRecipe reads the recipe the templates directory ships, with every AI
// CLI it provisions.
func LoadRecipe(templates string) (Recipe, error) {
	return loadRecipe(templates, func(string) bool { return true })
}

// RecipeFor is the recipe with only the AI CLIs named: a snapshot that has
// another one goes by another name.
func RecipeFor(templates string, names ...string) (Recipe, error) {
	missing := slices.Clone(names)
	recipe, err := loadRecipe(templates, func(name string) bool {
		missing = slices.DeleteFunc(missing, func(m string) bool { return m == name })
		return slices.Contains(names, name)
	})
	if err == nil && len(missing) > 0 {
		err = fmt.Errorf("no such AI CLI: %s", strings.Join(missing, ", "))
	}
	return recipe, err
}

func loadRecipe(templates string, selected func(name string) bool) (Recipe, error) {
	dir := filepath.Join(templates, "environment")
	var pins struct {
		Image         string            `json:"image"`
		UVVersion     string            `json:"uv_version"`
		NodeVersion   string            `json:"node_version"`
		NodeSHA256    map[string]string `json:"node_sha256"`
		NodePlatforms map[string]string `json:"node_platforms"`
		PythonVersion string            `json:"python_version"`
		Venv          string            `json:"venv"`
		CodeRoot      string            `json:"code_root"`
	}
	type provisioned struct {
		Name    string `json:"name"`
		Package string `json:"package"`
		Install string `json:"install"`
	}
	var provision []provisioned
	for name, into := range map[string]any{"recipe.json": &pins, "cli_provision.json": &provision} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = json.Unmarshal(data, into)
		}
		if err != nil {
			return Recipe{}, err
		}
	}
	provision = slices.DeleteFunc(provision, func(p provisioned) bool { return !selected(p.Name) })
	requirements, err := os.ReadFile(filepath.Join(dir, "requirements.txt"))
	if err != nil {
		return Recipe{}, err
	}
	var steps []Step
	step := func(label, script string) { steps = append(steps, Step{Label: label, Script: script}) }
	// The home is in the recipe, so a snapshot names the home it was built with.
	step("home", "install -d -m 0700 "+GuestHome)
	step("uv", fmt.Sprintf("arch=\"$(uname -m)\"\ncurl -fsSL \"https://github.com/astral-sh/uv/releases/download/%s/uv-${arch}-unknown-linux-gnu.tar.gz\" | tar -xz -C /usr/local/bin --strip-components=1 \"uv-${arch}-unknown-linux-gnu/uv\" \"uv-${arch}-unknown-linux-gnu/uvx\"\nuv --version", pins.UVVersion))
	venv, python := pins.Venv, pins.PythonVersion
	step("python", fmt.Sprintf("export UV_PYTHON_INSTALL_DIR=/opt/uv/python\nuv venv --no-cache --python %[2]s %[1]s\ncat > %[1]s/requirements.txt <<'REQUIREMENTS'\n%[3]s\nREQUIREMENTS\nuv pip install --no-cache --python %[1]s -r %[1]s/requirements.txt\necho %[4]s > %[1]s/lib/python%[2]s/site-packages/guildbotics.pth",
		venv, python, strings.TrimRightFunc(string(requirements), unicode.IsSpace), pins.CodeRoot))
	// The recipe's architecture order is part of the name.
	node := "case \"$(uname -m)\" in\n"
	for _, arch := range []string{"x86_64", "aarch64"} {
		node += fmt.Sprintf("  %s) platform=%s sha256=%s ;;\n", arch, pins.NodePlatforms[arch], pins.NodeSHA256[arch])
	}
	node += "  *) echo \"unsupported architecture: $(uname -m)\" >&2; exit 1 ;;\nesac\n"
	archive := "node-v" + pins.NodeVersion + "-$platform"
	node += fmt.Sprintf("curl -fsSL \"https://nodejs.org/dist/v%[1]s/%[2]s.tar.gz\" -o /tmp/node.tar.gz\necho \"$sha256  /tmp/node.tar.gz\" | sha256sum -c -\nrm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack\ntar -xzf /tmp/node.tar.gz -C /usr/local --strip-components=1 --no-same-owner \"%[2]s/LICENSE\" \"%[2]s/bin\" \"%[2]s/include\" \"%[2]s/lib\" \"%[2]s/share\"\nrm -f /tmp/node.tar.gz\nnode --version",
		pins.NodeVersion, archive)
	step("node", node)
	var packages []string
	for _, p := range provision {
		if p.Package != "" {
			packages = append(packages, p.Package)
		}
	}
	if len(packages) > 0 {
		step("npm", "npm install -g "+base.ShellJoin(packages...)+"\nnpm cache clean --force")
	}
	for _, p := range provision {
		if p.Install != "" {
			step(p.Name, p.Install)
		}
	}
	step("git", "git --version")
	return Recipe{Image: pins.Image, Steps: steps}, nil
}

// Name is the snapshot's name: the digest of the recipe, on the image held
// under the recipe's own unless held names another.
func (r Recipe) Name(held string) string {
	image := r.Image
	if held != "" {
		image = held
	}
	steps := make([][2]string, len(r.Steps))
	for i, s := range r.Steps {
		steps[i] = [2]string{s.Label, s.Script}
	}
	// The members in key order, as the name has always been computed.
	data, err := json.Marshal(struct {
		Image string      `json:"image"`
		Steps [][2]string `json:"steps"`
	}{image, steps})
	if err != nil {
		panic(err)
	}
	digest := sha256.Sum256(data)
	return snapshotPrefix + hex.EncodeToString(digest[:8])
}
