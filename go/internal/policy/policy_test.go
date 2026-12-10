// Package policy checks the rules of the Go module's packages: which layer
// may import which, who imports the microVM SDK and the test supports, what
// the client build leaves out, and where the process environment is read.
package policy

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	module   = "guildbotics"
	internal = module + "/go/internal/"
	sdk      = "github.com/superradcompany/microsandbox/sdk/go"
)

// layers lists, for each directory under go/internal/, the layers it may
// import besides its own. A nil entry is "all but" the layers in except.
var layers = map[string][]string{
	"base":          {},
	"loopbackauth":  {},
	"wire":          {},
	"vm":            {"base"},
	"workspace":     {"base"},
	"observability": {"base"},
	"config":        {"base", "wire"},
	"setup":         {"base", "config"},
	"integrations":  {"base", "config"},
	"environment":   {"base", "config", "vm", "wire"},
	"runner":        {"base", "vm"},
	"member":        {"base", "workspace", "observability"},
	"protocol":      {"base", "runner"},
	"branvil":       {"loopbackauth", "base", "runner"},
	"client":        nil,
	"server":        nil,
	"cli":           nil,
	"hubcli":        nil,
}

var except = map[string][]string{
	"client": {"branvil", "server", "hubcli"},
	"server": {"client", "hubcli"},
	"cli":    {"branvil", "server", "hubcli"},
	"hubcli": {},
}

// hubOnly are the package trees the client build must not contain.
var hubOnly = []string{"branvil", "server", "hubcli", "environment/host"}

// entries are where the process environment may be read: the commands, the
// command line and the test supports. Everything else takes it as values.
var entries = []string{"go/cmd/", "go/internal/cli/", "go/internal/hubcli/"}

type pkg struct {
	ImportPath, Dir, Name              string
	GoFiles, CgoFiles                  []string
	Imports, TestImports, XTestImports []string
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// goList runs `go list -json` for one target OS in the repository.
func goList(t *testing.T, goos string, args ...string) []pkg {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list", "-e", "-json"}, args...)...)
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v (%s): %v\n%s", args, goos, err, stderrOf(err))
	}
	var pkgs []pkg
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var p pkg
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

func stderrOf(err error) string {
	if exit, ok := err.(*exec.ExitError); ok {
		return string(exit.Stderr)
	}
	return ""
}

// layerOf is the layer directory and the path below it, or "" outside go/internal.
func layerOf(path string) (string, string) {
	rest, ok := strings.CutPrefix(path, internal)
	if !ok {
		return "", ""
	}
	layer, below, _ := strings.Cut(rest, "/")
	return layer, below
}

func allowed(from, to string) bool {
	if from == to {
		return true
	}
	if may := layers[from]; may != nil {
		return slices.Contains(may, to)
	}
	return !slices.Contains(except[from], to)
}

// importProblem says why from may not import to, or "".
func importProblem(from, to string) string {
	if strings.HasPrefix(to, sdk) && !strings.HasPrefix(from, internal+"vm") {
		return "only go/internal/vm imports the microVM SDK"
	}
	fromLayer, fromBelow := layerOf(from)
	toLayer, toBelow := layerOf(to)
	if fromLayer == "" || toLayer == "" {
		return ""
	}
	if !allowed(fromLayer, toLayer) {
		return "layer " + fromLayer + " may not import layer " + toLayer
	}
	if fromLayer == "server" && toLayer == "server" {
		fromPart, _, _ := strings.Cut(fromBelow, "/")
		toPart, _, _ := strings.Cut(toBelow, "/")
		if fromPart == "records" && toPart != "records" {
			return "server/records imports only server/records and the layers below"
		}
		if fromPart == "ops" && toPart == "api" {
			return "server/ops does not import server/api"
		}
	}
	return ""
}

func isSupport(path string) bool {
	return strings.HasPrefix(path, internal) && strings.HasSuffix(path, "test")
}

func TestTheLayersAreTheTable(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(repoRoot(t), "go/internal"))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "policy" {
			found = append(found, entry.Name())
		}
	}
	var want []string
	for layer := range layers {
		want = append(want, layer)
	}
	slices.Sort(want)
	if !slices.Equal(found, want) {
		t.Errorf("go/internal has %v; the layer table has %v", found, want)
	}
}

func TestImportsFollowTheLayers(t *testing.T) {
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, p := range goList(t, goos, "./go/...", ".") {
			check := func(imports []string, test bool) {
				for _, to := range imports {
					if why := importProblem(p.ImportPath, to); why != "" {
						t.Errorf("%s (%s) imports %s: %s", p.ImportPath, goos, to, why)
					}
					if !test && isSupport(to) && !isSupport(p.ImportPath) {
						t.Errorf("%s (%s) imports the test support %s outside its tests",
							p.ImportPath, goos, to)
					}
				}
			}
			check(p.Imports, false)
			check(p.TestImports, true)
			check(p.XTestImports, true)
		}
	}
}

func TestTheClientBuildHasNoHubPackages(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		for _, p := range goList(t, goos, "-deps", "./go/cmd/guildbotics-client") {
			layer, below := layerOf(p.ImportPath)
			for _, hub := range hubOnly {
				if path := strings.TrimSuffix(layer+"/"+below, "/"); path == hub ||
					strings.HasPrefix(path, hub+"/") {
					t.Errorf("the %s client build contains %s", goos, p.ImportPath)
				}
			}
		}
	}
}

// environmentReads are the calls that read the process's environment.
var environmentReads = map[string][]string{
	"os":      {"Getenv", "LookupEnv", "Environ", "ExpandEnv", "UserHomeDir", "Getwd"},
	"syscall": {"Getenv", "Environ"},
	"time":    {"Local"},
}

// environmentReadsIn lists file:line: pkg.Name for each read in the file.
func environmentReadsIn(fset *token.FileSet, file *ast.File) []string {
	names := map[string]string{}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		if _, ok := environmentReads[path]; !ok {
			continue
		}
		name := filepath.Base(path)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names[name] = path
	}
	var found []string
	ast.Inspect(file, func(node ast.Node) bool {
		sel, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if path, ok := names[ident.Name]; ok && slices.Contains(environmentReads[path], sel.Sel.Name) {
			found = append(found, fset.Position(sel.Pos()).String()+": "+path+"."+sel.Sel.Name)
		}
		return true
	})
	return found
}

func TestOnlyEntriesReadTheEnvironment(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	seen := map[string]bool{}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		for _, p := range goList(t, goos, "./go/...", ".") {
			relative, _ := filepath.Rel(root, p.Dir)
			relative = filepath.ToSlash(relative) + "/"
			if isSupport(p.ImportPath) || slices.ContainsFunc(entries, func(entry string) bool {
				return strings.HasPrefix(relative, entry)
			}) {
				continue
			}
			for _, name := range append(slices.Clone(p.GoFiles), p.CgoFiles...) {
				path := filepath.Join(p.Dir, name)
				if seen[path] {
					continue
				}
				seen[path] = true
				file, err := parser.ParseFile(fset, path, nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				for _, read := range environmentReadsIn(fset, file) {
					t.Errorf("%s reads the process environment; take it as a value from the entry", read)
				}
			}
		}
	}
}
