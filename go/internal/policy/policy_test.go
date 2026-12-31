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
	"licenses":      {},
	"hubtask":       {},
	"taskprocess":   {},
	"loopbackauth":  {"base"},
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
	"branvil":       {"loopbackauth", "base", "runner", "protocol"},
	"client":        nil,
	"server":        nil,
	"cli":           nil,
	"hubcli":        nil,
}

var except = map[string][]string{
	"client": {"branvil", "server", "hubcli", "hubtask"},
	"server": {"client", "hubcli"},
	"cli":    {"branvil", "server", "hubcli", "hubtask"},
	"hubcli": {},
}

// nativeJobs runs the jobs of the machine's own OS.
const nativeJobs = internal + "runner/native"

// hubOnly are the package trees the client build must not contain.
var hubOnly = []string{"branvil", "server", "hubcli", "hubtask", "environment/host"}

// entries are where the process environment may be read: the commands and
// the command line. Everything else but the test supports takes it as values,
// and only the entries import the command line.
var entries = []string{"go/cmd", "go/internal/cli", "go/internal/hubcli"}

// targets are the builds checked: the Hub's, and the clients'.
var targets = []string{"darwin/arm64", "linux/arm64", "linux/amd64", "windows/amd64"}

// clientTargets are the client builds.
var clientTargets = []string{"linux/amd64", "windows/amd64", "darwin/arm64"}

func isEntry(path string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool {
		entry = module + "/" + entry
		return path == entry || strings.HasPrefix(path, entry+"/")
	})
}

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

// goList runs `go list -json` for one target, GOOS/GOARCH, in the repository.
func goList(t *testing.T, target string, args ...string) []pkg {
	t.Helper()
	goos, goarch, _ := strings.Cut(target, "/")
	cmd := exec.Command("go", append([]string{"list", "-e", "-json"}, args...)...)
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v (%s): %v\n%s", args, target, err, stderrOf(err))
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
	if from == nativeJobs && toLayer == "vm" {
		return "runner/native does not use the Linux microVMs"
	}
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

// runtimeImportProblem says why from may not import to outside its tests, or "".
func runtimeImportProblem(from, to string) string {
	switch {
	case isSupport(from) || isEntry(from):
		return ""
	case isSupport(to):
		return "only tests import the test supports"
	case isEntry(to):
		return "only the entry points import the command line"
	case to == "os/exec" && from != internal+"base":
		return "child processes start through base.Command"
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
	for _, target := range targets {
		for _, p := range goList(t, target, "./go/...", ".") {
			check := func(imports []string, test bool) {
				for _, to := range imports {
					why := importProblem(p.ImportPath, to)
					if why == "" && !test {
						why = runtimeImportProblem(p.ImportPath, to)
					}
					if why != "" {
						t.Errorf("%s (%s) imports %s: %s", p.ImportPath, target, to, why)
					}
				}
			}
			check(p.Imports, false)
			check(p.TestImports, true)
			check(p.XTestImports, true)
		}
	}
}

// runner/native takes the types of runner/executor and the scripts the two
// share, and nothing of the microVM implementation in the same package.
func TestNativeJobsUseNothingOfTheMicroVMExecutor(t *testing.T) {
	parse := func(path string) *ast.File {
		t.Helper()
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	runner := filepath.Join(repoRoot(t), "go/internal/runner")
	shared := map[string]bool{}
	for _, name := range []string{"executor.go", "scripts.go"} {
		for name := range parse(filepath.Join(runner, "executor", name)).Scope.Objects {
			shared[name] = true
		}
	}
	files, err := filepath.Glob(filepath.Join(runner, "native", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, path := range files {
		ast.Inspect(parse(path), func(n ast.Node) bool {
			if use, ok := n.(*ast.SelectorExpr); ok {
				if from, ok := use.X.(*ast.Ident); ok && from.Name == "executor" && !shared[use.Sel.Name] {
					t.Errorf("%s uses executor.%s of the microVM executor", filepath.Base(path), use.Sel.Name)
				}
			}
			return true
		})
	}
}

// The client build leaves out Branvil, the Hub and the microVM runtime the
// Hub embeds, keeping the VM for the runner on all client platforms.
func TestTheClientBuildHasNoHubPackages(t *testing.T) {
	for _, target := range clientTargets {
		tags := ""
		if target == "darwin/arm64" {
			tags = "client_keychain"
		}
		deps := goList(t, target, "-tags", tags, "-deps", "./go/cmd/guildbotics-client")
		files := map[string][]string{}
		for _, p := range deps {
			files[p.ImportPath] = p.GoFiles
		}
		if files[internal+"vm"] == nil {
			t.Errorf("missing runner VM dependency for %s", target)
		}
		// The embedded runtime is a build tag: it must select nothing here.
		for _, p := range goList(t, target, "-tags", strings.TrimSpace(tags+" embed_runtime"), "-deps", "./go/cmd/guildbotics-client") {
			if !slices.Equal(files[p.ImportPath], p.GoFiles) {
				t.Errorf("embed_runtime changes %s of the %s client build", p.ImportPath, target)
			}
		}
		if target == "windows/amd64" {
			// The distribution also includes a separately built supervisor.
			// go list only needs a file for go:embed, not the compiled image.
			overlay := filepath.Join(t.TempDir(), "overlay.json")
			const image = `{"Replace":{"go/internal/client/runner-supervisor.exe":"go/cmd/runner-supervisor/main_windows.go"}}`
			if err := os.WriteFile(overlay, []byte(image), 0600); err != nil {
				t.Fatal(err)
			}
			deps = append(deps, goList(t, target, "-overlay", overlay, "-tags", "embed_supervisor", "-deps",
				"./go/cmd/guildbotics-client", "./go/cmd/runner-supervisor")...)
		}
		for _, p := range deps {
			layer, below := layerOf(p.ImportPath)
			for _, hub := range hubOnly {
				if path := strings.TrimSuffix(layer+"/"+below, "/"); path == hub ||
					strings.HasPrefix(path, hub+"/") {
					t.Errorf("the %s client build contains %s", target, p.ImportPath)
				}
			}
		}
	}
}

// environmentReads are the names whose every use reads the process's
// environment variables, HOME or working directory, or starts a process that
// may inherit them. Formatting times in the local zone reads TZ too; that is
// left to review, as only types tell a local time from a UTC one.
var environmentReads = map[string][]string{
	"os": {"Getenv", "LookupEnv", "Environ", "ExpandEnv", "Getwd",
		"UserHomeDir", "UserCacheDir", "UserConfigDir", "TempDir", "StartProcess", "ProcAttr"},
	"os/user":       {"Current"},
	"path/filepath": {"Abs"},
	"syscall": {"Getenv", "Environ", "Getwd", "ForkExec", "StartProcess", "Exec",
		"GetEnvironmentVariable", "GetEnvironmentStrings", "GetCurrentDirectory",
		"GetFullPathName", "CreateProcess", "CreateProcessAsUser"},
	"net/http": {"ProxyFromEnvironment", "DefaultTransport", "DefaultClient",
		"Get", "Head", "Post", "PostForm"},
	"time": {"Local", "LoadLocation"},
	"C":    {"getenv", "secure_getenv", "getcwd"},
}

// environmentCalls read it with some arguments: an empty directory is
// TMPDIR's, and a relative path is the working directory's.
var environmentCalls = map[string]map[string]func([]ast.Expr) bool{
	"os": {
		"MkdirTemp": emptyArgument, "CreateTemp": emptyArgument,
		"Open": relativeArgument(0), "OpenFile": relativeArgument(0),
		"Create": relativeArgument(0), "ReadFile": relativeArgument(0),
		"WriteFile": relativeArgument(0), "ReadDir": relativeArgument(0),
		"Stat": relativeArgument(0), "Lstat": relativeArgument(0),
		"Mkdir": relativeArgument(0), "MkdirAll": relativeArgument(0),
		"Remove": relativeArgument(0), "RemoveAll": relativeArgument(0),
		"Readlink": relativeArgument(0), "Chmod": relativeArgument(0),
		"Chtimes": relativeArgument(0), "Truncate": relativeArgument(0),
		"DirFS": relativeArgument(0), "Chdir": relativeArgument(0),
		"Rename": relativeArgument(0, 1), "Link": relativeArgument(0, 1),
	},
	"io/ioutil": {"TempDir": emptyArgument, "TempFile": emptyArgument},
	"path/filepath": {
		"EvalSymlinks": relativeArgument(0), "Glob": relativeArgument(0),
		"Walk": relativeArgument(0), "WalkDir": relativeArgument(0),
	},
}

// stringArgument is the value of the string literal args[i], if it is one.
func stringArgument(args []ast.Expr, i int) (string, bool) {
	if i >= len(args) {
		return "", false
	}
	lit, ok := args[i].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

func emptyArgument(args []ast.Expr) bool {
	value, ok := stringArgument(args, 0)
	return ok && value == ""
}

func relativeArgument(indexes ...int) func([]ast.Expr) bool {
	return func(args []ast.Expr) bool {
		for _, i := range indexes {
			value, ok := stringArgument(args, i)
			absolute := strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\`) ||
				len(value) > 2 && value[1] == ':' && (value[2] == '/' || value[2] == '\\')
			if ok && !absolute {
				return true
			}
		}
		return false
	}
}

// fileImports resolves the file's names of the packages above, imported by
// name or with a dot.
type fileImports struct {
	named map[string]string
	dot   []string
}

func importsOf(file *ast.File) fileImports {
	imports := fileImports{named: map[string]string{}}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		_, read := environmentReads[path]
		_, call := environmentCalls[path]
		if !read && !call {
			continue
		}
		switch {
		case spec.Name == nil:
			imports.named[filepath.Base(path)] = path
		case spec.Name.Name == ".":
			imports.dot = append(imports.dot, path)
		default:
			imports.named[spec.Name.Name] = path
		}
	}
	return imports
}

// resolve is the package and name expr refers to, if it is one of theirs.
func (f fileImports) resolve(expr ast.Expr) (string, string) {
	switch expr := expr.(type) {
	case *ast.SelectorExpr:
		if ident, ok := expr.X.(*ast.Ident); ok && f.named[ident.Name] != "" {
			return f.named[ident.Name], expr.Sel.Name
		}
	case *ast.Ident:
		for _, path := range f.dot {
			_, call := environmentCalls[path][expr.Name]
			if call || slices.Contains(environmentReads[path], expr.Name) {
				return path, expr.Name
			}
		}
	}
	return "", ""
}

// environmentReadsIn lists file:line: what, for each read of the process's
// environment, HOME or working directory in the file.
func environmentReadsIn(fset *token.FileSet, file *ast.File) []string {
	imports := importsOf(file)
	var found []string
	report := func(node ast.Node, what string) {
		found = append(found, fset.Position(node.Pos()).String()+": "+what)
	}
	fields := map[*ast.Ident]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr, *ast.Ident:
			if sel, ok := node.(*ast.SelectorExpr); ok {
				fields[sel.Sel] = true
			} else if fields[node.(*ast.Ident)] {
				return true
			}
			path, name := imports.resolve(node.(ast.Expr))
			if slices.Contains(environmentReads[path], name) {
				report(node, path+"."+name+" reads the process environment")
			}
		case *ast.CallExpr:
			path, name := imports.resolve(node.Fun)
			if read, ok := environmentCalls[path][name]; ok && read(node.Args) {
				report(node, path+"."+name+" reads the process environment with these arguments")
			}
		}
		return true
	})
	return found
}

func TestOnlyEntriesReadTheEnvironment(t *testing.T) {
	fset := token.NewFileSet()
	seen := map[string]bool{}
	for _, target := range targets {
		for _, p := range goList(t, target, "./go/...", ".") {
			if isSupport(p.ImportPath) || isEntry(p.ImportPath) {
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
					t.Errorf("%s; take it as a value from the entry", read)
				}
			}
		}
	}
}

func TestEnvironmentReadsAreFoundInEveryForm(t *testing.T) {
	const reads = "reads the process environment"
	const with = reads + " with these arguments"
	for _, c := range []struct {
		name, source string
		want         []string // line: part of the message
	}{
		{"a call", `import "os"
var home = os.Getenv("HOME")`, []string{"2: os.Getenv " + reads}},
		{"a function value", `import "os"
var get = os.LookupEnv`, []string{"2: os.LookupEnv " + reads}},
		{"a renamed import", `import system "os"
var dir, _ = system.UserConfigDir()`, []string{"2: os.UserConfigDir " + reads}},
		{"a dot import", `import . "os"
var home = Getenv("HOME")`, []string{"2: os.Getenv " + reads}},
		{"another type's field of the same name", `import . "os"
func get(c config) string { return c.Getenv }`, nil},
		{"a relative path made absolute", `import "path/filepath"
var here, _ = filepath.Abs(".")`, []string{"2: path/filepath.Abs " + reads}},
		{"a relative path", `import "os"
var a, _ = os.ReadFile("config.toml")
var b, _ = os.ReadFile("/etc/hosts")
var c, _ = os.ReadFile(` + "`C:\\\\x`" + `)
var d, _ = os.ReadFile(path)
var e = os.Rename("/a", "b")`, []string{"2: os.ReadFile " + with, "6: os.Rename " + with}},
		{"the temporary directory", `import ("os"; "io/ioutil")
var a, _ = os.MkdirTemp("", "x")
var b, _ = os.CreateTemp(` + "``" + `, "x")
var c, _ = ioutil.TempDir("", "x")
var d, _ = os.MkdirTemp(dir, "x")`, []string{"2: os.MkdirTemp " + with, "3: os.CreateTemp " + with,
			"4: io/ioutil.TempDir " + with}},
		{"the user", `import "os/user"
var me, _ = user.Current()`, []string{"2: os/user.Current " + reads}},
		{"the proxy", `import "net/http"
var response, _ = http.Get(url)
var transport = &http.Transport{Proxy: http.ProxyFromEnvironment}`,
			[]string{"2: net/http.Get " + reads, "3: net/http.ProxyFromEnvironment " + reads}},
		{"the local time zone", `import "time"
var zone = time.Local`, []string{"2: time.Local " + reads}},
		{"a process started without os/exec", `import ("os"; "syscall")
var p, _ = os.StartProcess(git, args, &os.ProcAttr{})
var dir, _ = syscall.Getwd()`, []string{"2: os.StartProcess " + reads, "2: os.ProcAttr " + reads,
			"3: syscall.Getwd " + reads}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "x.go", "package x\n"+c.source, 0)
			if err != nil {
				t.Fatal(err)
			}
			got := environmentReadsIn(fset, file)
			if len(got) != len(c.want) {
				t.Fatalf("found %q, want %q", got, c.want)
			}
			for i, want := range c.want {
				line, what, _ := strings.Cut(want, ": ")
				prefix := "x.go:" + strconv.Itoa(mustAtoi(t, line)+1) + ":"
				if !strings.HasPrefix(got[i], prefix) || !strings.Contains(got[i], what) {
					t.Errorf("found %q, want line %s with %q", got[i], line, what)
				}
			}
		})
	}
}

func mustAtoi(t *testing.T, s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOnlyEntriesBaseAndSupportsReachTheirRuntimeImports(t *testing.T) {
	for _, c := range []struct{ from, to, want string }{
		{internal + "vm", "os/exec", "child processes start through base.Command"},
		{internal + "base", "os/exec", ""},
		{internal + "cli", "os/exec", ""},
		{module + "/go/cmd/guildbotics", "os/exec", ""},
		{internal + "server", internal + "cli", "only the entry points import the command line"},
		{internal + "hubcli", internal + "cli", ""},
		{internal + "vm", internal + "base/basetest", "only tests import the test supports"},
		{internal + "config/configtest", internal + "base/basetest", ""},
	} {
		if got := runtimeImportProblem(c.from, c.to); got != c.want {
			t.Errorf("%s imports %s: got %q, want %q", c.from, c.to, got, c.want)
		}
	}
}
