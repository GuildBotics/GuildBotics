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

// The inventory classifies production decoders before they can acquire a
// generic error or accidentally turn unreadable data into an empty result.
func TestDecodeSitesAreClassified(t *testing.T) {
	checkInventory(t, "decode-sites.tsv", callSites(t, func(string) bool { return true }, func(node ast.Node) string {
		if call, ok := node.(*ast.CallExpr); ok {
			return decoderName(call.Fun)
		}
		return ""
	}), "diagnostic", "propagated", "fallback", "input", "component", "fixture", "protected")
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

func decoderName(expr ast.Expr) string {
	var name string
	switch x := expr.(type) {
	case *ast.IndexExpr:
		return decoderName(x.X)
	case *ast.SelectorExpr:
		name = x.Sel.Name
		if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "wire" && name == "Read" {
			return "wire.Read"
		}
	case *ast.Ident:
		name = x.Name
	}
	switch name {
	case "DecodeJSON", "ParseJSON", "ParseYAML", "ParseMapping", "ReadValue",
		"Unmarshal", "UnmarshalRead", "UnmarshalDecode", "Decode",
		"decodeRecord", "decodeValue", "decodeDenying", "parseYAMLOrdered", "githubDecode", "hubJSON":
		return name
	default:
		return ""
	}
}
