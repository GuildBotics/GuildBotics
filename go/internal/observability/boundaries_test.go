package observability_test

// Enumerate production trace roots, rather than sampling their callers.
//
// A root is a function that calls OpenTrace (Rust's `Trace::open`). Its
// boundaries are the methods it calls, the types it builds and the generic
// function RunCommand, which is Go's form of Rust's `run_command` method.
// ResumeTrace reopens a persisted run's trace without opening a root, as
// Rust's `Trace::resume` does, and JoinTrace joins one.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"guildbotics/go/internal/observability"
)

const observabilityImport = "guildbotics/go/internal/observability"

// roots is what a source file has: the functions that open a root trace, and
// for each function the boundaries it calls or builds. A method is named
// `Receiver.Method`; package-level initializers are the function "".
type roots struct {
	roots      map[string]bool
	boundaries map[string]map[string]bool
}

func discover(t *testing.T, fset *token.FileSet, file string, source any) roots {
	t.Helper()
	parsed, err := parser.ParseFile(fset, file, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Inside the package its own functions are called unqualified.
	own := parsed.Name.Name == "observability"
	packages := map[string]string{}
	for _, spec := range parsed.Imports {
		imported, _ := strconv.Unquote(spec.Path.Value)
		name := path.Base(imported)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		packages[name] = imported
	}
	found := roots{roots: map[string]bool{}, boundaries: map[string]map[string]bool{}}
	for _, decl := range parsed.Decls {
		function := ""
		if declared, ok := decl.(*ast.FuncDecl); ok {
			function = declared.Name.Name
			if declared.Recv != nil {
				function = typeName(declared.Recv.List[0].Type) + "." + function
			}
		}
		boundary := func(name string) {
			if found.boundaries[function] == nil {
				found.boundaries[function] = map[string]bool{}
			}
			found.boundaries[function][name] = true
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				called := ""
				switch callee := generic(ast.Unparen(node.Fun)).(type) {
				case *ast.Ident:
					if own {
						called = callee.Name
					}
				case *ast.SelectorExpr:
					imported, qualified := "", false
					if qualifier, ok := callee.X.(*ast.Ident); ok {
						imported, qualified = packages[qualifier.Name]
					}
					switch {
					case !qualified:
						boundary(callee.Sel.Name)
					case imported == observabilityImport:
						called = callee.Sel.Name
					}
				}
				switch called {
				case "OpenTrace":
					found.roots[function] = true
				case "RunCommand":
					boundary(called)
				}
			case *ast.CompositeLit:
				if name := typeName(node.Type); name != "" {
					boundary(name)
				}
			}
			return true
		})
	}
	return found
}

// generic is expr without its type arguments.
func generic(expr ast.Expr) ast.Expr {
	switch indexed := expr.(type) {
	case *ast.IndexExpr:
		return indexed.X
	case *ast.IndexListExpr:
		return indexed.X
	}
	return expr
}

// typeName is the name of a named type, possibly a pointer, qualified or
// generic; "" for any other type.
func typeName(expr ast.Expr) string {
	if pointer, ok := expr.(*ast.StarExpr); ok {
		expr = pointer.X
	}
	switch named := generic(expr).(type) {
	case *ast.Ident:
		return named.Name
	case *ast.SelectorExpr:
		return named.Sel.Name
	}
	return ""
}

// productionSource tells a production source of the Go module, by its path
// from the repository: test files, test data and test support packages are
// not.
func productionSource(file string) bool {
	return strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") &&
		!strings.Contains(file, "/testdata/") && !strings.HasSuffix(path.Dir(file), "test")
}

// ending is how a root ends: the boundary its function calls or builds; when
// that is a type the trace is handed to, the method of it that runs the trace
// through RunCommand; and the event that ends the trace.
type ending struct {
	boundary, runner, event string
}

// Every root of the Go production sources is declared with how it ends, and
// reaches that end through its declared boundary; the declared events end a
// whole execution.
func TestEveryRootDeclaresItsTerminalEventAndUsesTheCancellationSafeBoundary(t *testing.T) {
	// A root either runs a command, or hands its trace to a type that runs it.
	declared := map[[2]string]ending{
		{"go/internal/server/api/diagnostic_scenario.go", "API.diagnosticScenario"}: {"DiagnosticTerminal", "", "diagnostics.completed"},
		{"go/internal/server/api/verify.go", "API.verify"}:                          {"Event", "", "verify.completed"},
		{"go/internal/server/ops/commands/run.go", "Runner.start"}:                  {"Started", "Started.runTraced", "command.finished"},
		{"go/internal/server/ops/scheduler/worker.go", "member.reviewLimit"}:        {"ReviewLimit", "", "review_limit.finished"},
		{"go/internal/server/ops/scheduler/worker.go", "member.selectionFailed"}:    {"RunCommand", "", "command.finished"},
	}
	const tree = ".."
	fset := token.NewFileSet()
	discovered := map[[2]string]ending{}
	err := filepath.WalkDir(tree, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(tree, file)
		if err != nil {
			return err
		}
		name := "go/internal/" + filepath.ToSlash(relative)
		if !productionSource(name) {
			return nil
		}
		found := discover(t, fset, file, nil)
		for function := range found.roots {
			key := [2]string{name, function}
			end, ok := declared[key]
			if !ok {
				t.Fatalf("declare how new root %s:%s ends", name, function)
			}
			if !found.boundaries[function][end.boundary] ||
				end.runner != "" && !found.boundaries[end.runner]["RunCommand"] {
				t.Fatalf("%s:%s bypasses the boundary", name, function)
			}
			discovered[key] = end
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(discovered, declared) {
		t.Fatalf("declare how each new root ends: found %v", slices.Collect(maps.Keys(discovered)))
	}
	for _, end := range declared {
		if !slices.Contains(observability.TraceCompletedEventTypes, end.event) {
			t.Errorf("%s does not end a trace", end.event)
		}
	}
}

func sorted(set map[string]bool) []string {
	return slices.Sorted(maps.Keys(set))
}

// The scan finds a function that opens a root, whether it calls OpenTrace
// from outside the package or inside it, and not one that joins or resumes
// an existing trace.
func TestDiscoveryCatchesAnUndeclaredRootButExcludesJoining(t *testing.T) {
	for _, source := range []string{`package p
import "guildbotics/go/internal/observability"
func fresh() { t := observability.OpenTrace(d, s) }
func joined() { observability.JoinTrace(d, id) }
func resumed() { t, err := observability.ResumeTrace(d, s, id) }`, `package observability
func fresh() { t := OpenTrace(d, s) }
func joined() { JoinTrace(d, id) }`} {
		found := discover(t, token.NewFileSet(), "source.go", source)
		if got := sorted(found.roots); !slices.Equal(got, []string{"fresh"}) {
			t.Errorf("roots %v", got)
		}
		if len(found.boundaries) != 0 {
			t.Errorf("boundaries %v", found.boundaries)
		}
	}
}

// A boundary counts only for the function that calls or builds it.
// Rust's inline `mod tests` has no Go form: Go test code is in _test.go
// files, which productionSource excludes.
func TestDiscoveryKeepsEachBoundaryWithItsOwnFunction(t *testing.T) {
	found := discover(t, token.NewFileSet(), "source.go", `package p
import "guildbotics/go/internal/observability"
func (r *runtime) command() { observability.RunCommand[struct{}](ctx, trace, c, p, run) }
func manualTicket() { r.ticketTraced() }
func handOver() { guard := &ReviewSettlement{trace} }
func unguarded() { observability.OpenTrace(d, s) }`)
	for function, boundary := range map[string]string{
		"runtime.command": "RunCommand",
		"manualTicket":    "ticketTraced",
		"handOver":        "ReviewSettlement",
	} {
		if got := sorted(found.boundaries[function]); !slices.Equal(got, []string{boundary}) {
			t.Errorf("%s: boundaries %v", function, got)
		}
	}
	if _, ok := found.boundaries["unguarded"]; ok {
		t.Error("unguarded has a boundary")
	}
	if got := sorted(found.roots); !slices.Equal(got, []string{"unguarded"}) {
		t.Errorf("roots %v", got)
	}
}

// Test files, test data and test support packages are not production
// sources.
func TestProductionScanExcludesOutOfLineTestModules(t *testing.T) {
	for file, production := range map[string]bool{
		"go/internal/server/ops/commands/run_test.go": false,
		"go/internal/server/servertest/servertest.go": false,
		"go/internal/base/basetest/env.go":            false,
		"go/internal/observability/testdata/fresh.go": false,
		"go/internal/server/ops/commands/run.go":      true,
		"go/internal/observability/trace.go":          true,
		"go/internal/server/fresh.go":                 true,
	} {
		if productionSource(file) != production {
			t.Errorf("%s: production %v", file, !production)
		}
	}
}
