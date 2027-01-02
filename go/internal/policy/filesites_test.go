package policy

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fileCalls are the calls that reach files past base.Area, and so follow the
// links below a .guildbotics, by package.
var fileCalls = map[string][]string{
	"os": {
		"Chmod", "Chtimes", "CopyFS", "Create", "CreateTemp", "DirFS", "Link", "Lstat", "Mkdir", "MkdirAll", "MkdirTemp",
		"Open", "OpenFile", "OpenInRoot", "OpenRoot", "ReadDir", "ReadFile", "Readlink", "Remove", "RemoveAll", "Rename",
		"Stat", "Symlink", "Truncate", "WriteFile",
	},
	"filepath": {"EvalSymlinks", "Glob", "Walk", "WalkDir"},
	"base":     {"AtomicWrite", "AtomicWriteMode", "HoldLock", "OpenDeletable", "PrivateDirectory", "ReadIfPresent", "ReadRegular", "RequestFile", "TryLock"},
}

// fileSite is the file call node makes, or the name of the managed directory
// it spells to make a path of.
func fileSite(node ast.Node) string {
	switch node := node.(type) {
	case *ast.SelectorExpr:
		if from, ok := node.X.(*ast.Ident); ok && slices.Contains(fileCalls[from.Name], node.Sel.Name) {
			return from.Name + "." + node.Sel.Name
		}
	case *ast.BasicLit:
		if node.Kind == token.STRING && strings.Contains(node.Value, ".guildbotics") {
			return "path"
		}
	}
	return ""
}

// TestFilesOfTheManagedDirectoryAreReachedThroughTheirArea finds file calls
// and paths of the managed directory that are new to the inventory.
func TestFilesOfTheManagedDirectoryAreReachedThroughTheirArea(t *testing.T) {
	// These neither know a workspace's settings and records nor are given one.
	apart := []string{"branvil", "policy", "protocol", "runner", "vm", "wire"}
	checkInventory(t, "file-sites.tsv", callSites(t, func(file string) bool {
		name, internal := strings.CutPrefix(file, "go/internal/")
		layer, _, _ := strings.Cut(name, "/")
		return internal && !slices.Contains(apart, layer)
	}, fileSite), "component", "managed", "device", "image", "clone", "transfer", "named", "asset", "fixture")
}

// callSites counts what named names in the production Go files that covered
// tells of, by "<file> <function> <name>".
func callSites(t *testing.T, covered func(file string) bool, named func(ast.Node) string) map[string]int {
	t.Helper()
	root := repoRoot(t)
	sites := make(map[string]int)
	if err := filepath.WalkDir(filepath.Join(root, "go"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !covered(rel) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if ast.IsGenerated(f) {
			return nil
		}
		for _, decl := range f.Decls {
			name := "<package>"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
				if fn.Recv != nil {
					receiver := fn.Recv.List[0].Type
					if ptr, ok := receiver.(*ast.StarExpr); ok {
						receiver = ptr.X
					}
					if typ, ok := receiver.(*ast.Ident); ok {
						name = typ.Name + "." + name
					}
				}
			}
			for node := range ast.Preorder(decl) {
				if found := named(node); found != "" {
					sites[rel+" "+name+" "+found]++
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return sites
}

// checkInventory compares sites with the inventory file in testdata, whose
// rows are "<category>\t<site> x<count>".
func checkInventory(t *testing.T, file string, sites map[string]int, categories ...string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		category, site, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("invalid inventory entry %q", line)
		}
		if !slices.Contains(categories, category) {
			t.Errorf("unrecognized classification %q for %s", category, site)
		}
		key, _, ok := strings.Cut(site, " x")
		if !ok || fmt.Sprintf("%s x%d", key, sites[key]) != site {
			t.Errorf("stale classification %s (found %d calls)", site, sites[key])
		}
		delete(sites, key)
	}
	for site, n := range sites {
		t.Errorf("unclassified call: %s x%d", site, n)
	}
}
