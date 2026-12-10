//go:build ignore

// Rawjson rewrites the generated wire types so that free-form JSON, which
// the generator types as interface{}, is json.RawMessage: a payload the host
// passes through keeps its own text, numbers included. Only type
// declarations change; the generated method bodies keep interface{}.
//
// Usage: go run rawjson.go -- <generated file>
package main

import (
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"log"
	"os"
	"slices"
)

func main() {
	path := os.Args[len(os.Args)-1]
	source, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, source, parser.ParseComments)
	if err != nil {
		log.Fatal(err)
	}
	var spans [][2]int
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
			ast.Inspect(gen, func(n ast.Node) bool {
				if i, ok := n.(*ast.InterfaceType); ok && len(i.Methods.List) == 0 {
					spans = append(spans, [2]int{fset.Position(i.Pos()).Offset, fset.Position(i.End()).Offset})
				}
				return true
			})
		}
	}
	for _, span := range slices.Backward(spans) {
		source = slices.Replace(source, span[0], span[1], []byte("json.RawMessage")...)
	}
	if source, err = format.Source(source); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, source, 0o644); err != nil {
		log.Fatal(err)
	}
}
