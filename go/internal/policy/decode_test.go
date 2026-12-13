package policy

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The inventory classifies production decoders before they can acquire a
// generic error or accidentally turn unreadable data into an empty result.
func TestDecodeSitesAreClassified(t *testing.T) {
	root := repoRoot(t)
	sites := make(map[string]int)
	if err := filepath.WalkDir(filepath.Join(root, "go"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if ast.IsGenerated(f) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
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
				call, ok := node.(*ast.CallExpr)
				if !ok {
					continue
				}
				if decoder := decoderName(call.Fun); decoder != "" {
					site := filepath.ToSlash(rel) + " " + name + " " + decoder
					sites[site]++
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/decode-sites.tsv")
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
		switch category {
		case "diagnostic", "propagated", "fallback", "input", "component", "fixture", "protected":
		default:
			t.Errorf("unrecognized classification %q for %s", category, site)
		}
		key, _, ok := strings.Cut(site, " x")
		if !ok || fmt.Sprintf("%s x%d", key, sites[key]) != site {
			t.Errorf("stale classification %s (found %d calls)", site, sites[key])
		}
		delete(sites, key)
	}
	for site, n := range sites {
		t.Errorf("unclassified decoder: %s x%d", site, n)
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
