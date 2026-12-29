package environment

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

// Step is one script a snapshot is built with.
type Step = vm.BuildStep

// toolLimit is how long one AI CLI tool may take to download: a provider that
// never answers does not take the time of the whole build.
const toolLimit = 10 * time.Minute

// Recipe is everything that changes a snapshot's contents, in order.
type Recipe struct {
	Image string
	Steps []Step
	// Tools are the AI CLI tools it installs, each in the step of its name.
	Tools []string

	labels map[string]string
	// domains are what each of them reaches to sign in and to infer.
	domains map[string][]string
}

// LoadRecipe reads the recipe the templates directory ships, with only the AI
// CLI tools named: a snapshot that has another one goes by another name.
func LoadRecipe(templates string, tools []string) (Recipe, error) {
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
		Name      string `json:"name"`
		Label     string `json:"label"`
		Package   string `json:"package"`
		Install   string `json:"install"`
		Provision struct {
			Domains []string `json:"api_domains"`
		} `json:"provision"`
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
	for _, tool := range tools {
		if !slices.ContainsFunc(provision, func(p provisioned) bool { return p.Name == tool }) {
			return Recipe{}, fmt.Errorf("no such AI CLI: %s", tool)
		}
	}
	provision = slices.DeleteFunc(provision, func(p provisioned) bool { return !slices.Contains(tools, p.Name) })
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
	recipe := Recipe{Image: pins.Image, labels: map[string]string{}, domains: map[string][]string{}}
	for _, p := range provision {
		script := p.Install
		if p.Package != "" {
			script = "npm install -g " + base.ShellJoin(p.Package) + "\nnpm cache clean --force"
		}
		steps = append(steps, Step{Label: p.Name, Script: script, Limit: toolLimit})
		recipe.Tools, recipe.labels[p.Name] = append(recipe.Tools, p.Name), p.Label
		recipe.domains[p.Name] = p.Provision.Domains
	}
	step("network", `if ! command -v slirp4netns >/dev/null || ! command -v ip >/dev/null; then
  command -v apt-get >/dev/null || { echo 'Install slirp4netns and iproute2 in the base image' >&2; exit 1; }
  apt-get update
  apt-get install -y --no-install-recommends slirp4netns iproute2
  rm -rf /var/lib/apt/lists/*
fi
slirp4netns --version
ip -Version
for tool in nsenter unshare mount setpriv pivot_root; do command -v "$tool" >/dev/null || exit 1; done`)
	step("git", "git --version")
	recipe.Steps = steps
	return recipe, nil
}

// With are r and what is left of it without some of its AI CLI tools, the
// most tools first, that have all the tools named.
func (r Recipe) With(tools []string) []Recipe {
	if !r.has(tools) {
		return nil
	}
	found := []Recipe{r}
	for i := 0; i < len(found); i++ {
		for _, tool := range found[i].Tools {
			part := found[i].without(tool)
			if !slices.Contains(tools, tool) && !slices.ContainsFunc(found, func(other Recipe) bool { return slices.Equal(other.Tools, part.Tools) }) {
				found = append(found, part)
			}
		}
	}
	return found
}

// has is whether r installs all the AI CLI tools named.
func (r Recipe) has(tools []string) bool {
	return !slices.ContainsFunc(tools, func(tool string) bool { return !slices.Contains(r.Tools, tool) })
}

// missing are the labels of the AI CLI tools of r that part is without.
func (r Recipe) missing(part Recipe) string {
	var labels []string
	for _, tool := range r.Tools {
		if !slices.Contains(part.Tools, tool) {
			labels = append(labels, r.labels[tool])
		}
	}
	return strings.Join(labels, ", ")
}

// Part is a ready snapshot of what is left of a recipe without some of its
// AI CLI tools.
type Part struct {
	Path   string
	Recipe Recipe
}

// Parts are the workspace's ready snapshots of what is left of r, on the
// image held, without some of its AI CLI tools, the most tools first.
func (r Recipe) Parts(workspace, held string) []Part {
	var parts []Part
	for _, left := range r.With(nil)[1:] {
		if path, err := PreparedSnapshot(workspace, left.Name(held)); err == nil {
			parts = append(parts, Part{path, left})
		}
	}
	return parts
}

// without is r without the AI CLI tool named.
func (r Recipe) without(tool string) Recipe {
	r.Steps = slices.DeleteFunc(slices.Clone(r.Steps), func(s Step) bool { return s.Label == tool })
	r.Tools = slices.DeleteFunc(slices.Clone(r.Tools), func(t string) bool { return t == tool })
	return r
}

// Build builds r's snapshot of the workspace, on the image held, with build.
// When an AI CLI tool cannot be installed, it tells failed the tool's label
// and also builds what is left without it, unless that is ready, so that only
// the runs that need the tool wait for it. The error is that of r itself.
func (r Recipe) Build(workspace, held string, build func(Recipe) error, failed func(label string)) error {
	err := build(r)
	for left, last := r, err; ; last = build(left) {
		failure, ok := errors.AsType[*vm.Failure](last)
		if !ok || !slices.Contains(left.Tools, failure.Step) {
			return err
		}
		failed(r.labels[failure.Step])
		left = left.without(failure.Step)
		if _, unready := PreparedSnapshot(workspace, left.Name(held)); unready == nil {
			return err
		}
	}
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
