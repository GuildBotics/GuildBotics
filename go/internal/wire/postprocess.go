//go:build ignore

// Postprocess finishes the generated wire types:
//   - Free-form JSON, which the generator types as interface{}, becomes
//     jsontext.Value in type declarations, so a payload the host passes
//     through keeps its own text, numbers included.
//   - The decoders use encoding/json/v2, which matches member names exactly
//     as the Python version does; the generator writes v1's, which
//     ignores case.
//   - A type the generator declared twice under X and X_<n>, because two
//     schemas carry the same definition, is declared once.
//   - closed_gen.go lists the types whose schema refuses members it does not
//     name (additionalProperties: false), found by walking each root schema
//     alongside the Go types generated for it.
//
// Usage: go run postprocess.go -- <generated file> <schema>...
package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type schema = map[string]any

func main() {
	args := os.Args[slices.Index(os.Args, "--")+1:]
	path, roots := args[0], args[1:]
	source, err := os.ReadFile(path)
	if err != nil {
		log.Fatal(err)
	}
	source = rawJSON(source)
	types := parse(source)
	marks := map[string]map[string]bool{}
	for _, root := range roots {
		data, err := os.ReadFile(root)
		if err != nil {
			log.Fatal(err)
		}
		var s schema
		if err := json.Unmarshal(data, &s); err != nil {
			log.Fatal(err)
		}
		defs, _ := s["$defs"].(schema)
		w := walker{types: types, defs: defs, marks: marks, seen: map[string]bool{}}
		w.walk(s, ast.NewIdent(strings.TrimSuffix(filepath.Base(root), ".json")+"Json"), "")
	}
	source = mergeDuplicates(source, marks)
	if source, err = format.Source(source); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, source, 0o644); err != nil {
		log.Fatal(err)
	}
	writeClosed(filepath.Join(filepath.Dir(path), "closed_gen.go"), marks)
}

func parse(source []byte) map[string]ast.Expr {
	file, err := parser.ParseFile(token.NewFileSet(), "", source, 0)
	if err != nil {
		log.Fatal(err)
	}
	types := map[string]ast.Expr{}
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
			for _, spec := range gen.Specs {
				types[spec.(*ast.TypeSpec).Name.Name] = spec.(*ast.TypeSpec).Type
			}
		}
	}
	return types
}

// rawJSON types the empty interfaces of type declarations as jsontext.Value
// and decodes with encoding/json/v2.
func rawJSON(source []byte) []byte {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", source, parser.ParseComments)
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
		source = slices.Replace(source, span[0], span[1], []byte("jsontext.Value")...)
	}
	v1 := []byte("import \"encoding/json\"\n")
	if bytes.Count(source, v1) != 1 {
		log.Fatal("the generated file does not import encoding/json once")
	}
	return bytes.Replace(source, v1, []byte("import (\n\t\"encoding/json/jsontext\"\n\t\"encoding/json/v2\"\n)\n"), 1)
}

// walker marks, for each place a root schema reaches a Go type, whether the
// schema there is closed: a place is the parent type and member ("" at a root).
type walker struct {
	types map[string]ast.Expr
	defs  schema
	marks map[string]map[string]bool
	seen  map[string]bool
}

// resolve follows a reference, a single-schema allOf, and a nullable anyOf
// to the schema the value has.
func (w walker) resolve(s schema) schema {
	for {
		if ref, ok := s["$ref"].(string); ok {
			s = w.defs[strings.TrimPrefix(ref, "#/$defs/")].(schema)
			continue
		}
		var branches []schema
		for _, key := range []string{"allOf", "anyOf", "oneOf"} {
			list, _ := s[key].([]any)
			for _, b := range list {
				if b := b.(schema); b["type"] != "null" {
					branches = append(branches, b)
				}
			}
		}
		if len(branches) != 1 {
			return s
		}
		s = branches[0]
	}
}

// walk walks the value of schema s as Go type expr, at place.
func (w walker) walk(s schema, expr ast.Expr, place string) {
	s = w.resolve(s)
	switch e := expr.(type) {
	case *ast.StarExpr:
		w.walk(s, e.X, place)
	case *ast.ArrayType:
		if items, ok := s["items"].(schema); ok {
			w.walk(items, e.Elt, place)
		}
	case *ast.MapType:
		if values, ok := s["additionalProperties"].(schema); ok {
			w.walk(values, e.Value, place)
		}
	case *ast.Ident:
		def, ok := w.types[e.Name]
		if !ok {
			return
		}
		properties, object := s["properties"].(schema)
		if object {
			if w.marks[e.Name] == nil {
				w.marks[e.Name] = map[string]bool{}
			}
			w.marks[e.Name][place] = s["additionalProperties"] == false
		}
		// A struct's members are walked once for each schema it is read as;
		// another type passes on the place it is read at.
		st, isStruct := def.(*ast.StructType)
		key := fmt.Sprintf("%s %p", e.Name, properties)
		if !isStruct {
			key = fmt.Sprintf("%s %p %s", e.Name, s, place)
		}
		if !w.seen[key] {
			w.seen[key] = true
			if isStruct {
				w.members(s, st, e.Name)
			} else {
				w.walk(s, def, place)
			}
		}
	}
}

func (w walker) members(s schema, st *ast.StructType, parent string) {
	properties, _ := s["properties"].(schema)
	for _, field := range st.Fields.List {
		if field.Tag == nil {
			continue
		}
		tag, _ := strconv.Unquote(field.Tag.Value)
		name, _, _ := strings.Cut(reflectTag(tag, "json"), ",")
		if property, ok := properties[name].(schema); ok {
			w.walk(property, field.Type, parent+"."+name)
		}
	}
}

func reflectTag(tag, key string) string {
	for tag != "" {
		name, rest, _ := strings.Cut(tag, ":")
		value, rest, _ := strings.Cut(rest[1:], `"`)
		if strings.TrimSpace(name) == key {
			return value
		}
		tag = strings.TrimSpace(rest)
	}
	return ""
}

var duplicate = regexp.MustCompile(`^(\w+)_\d+$`)

// mergeDuplicates declares X_<n> as X when its declaration and methods are
// X's under another name; the places that read X_<n> then read X.
func mergeDuplicates(source []byte, marks map[string]map[string]bool) []byte {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", source, parser.ParseComments)
	if err != nil {
		log.Fatal(err)
	}
	owner := func(decl ast.Decl) string {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.TYPE {
				return d.Specs[0].(*ast.TypeSpec).Name.Name
			}
		case *ast.FuncDecl:
			if d.Recv != nil {
				recv := d.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				return recv.(*ast.Ident).Name
			}
		}
		return ""
	}
	// The code of each type's declarations, without comments, to compare.
	code := map[string][]string{}
	for _, decl := range file.Decls {
		if name := owner(decl); name != "" {
			var text bytes.Buffer
			if err := format.Node(&text, token.NewFileSet(), stripped(decl)); err != nil {
				log.Fatal(err)
			}
			code[name] = append(code[name], text.String())
		}
	}
	// The generator can emit a decoder before or after its type.
	for _, declarations := range code {
		slices.Sort(declarations)
	}
	merged := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(code)) {
		m := duplicate.FindStringSubmatch(name)
		if m == nil || code[m[1]] == nil || len(code[name]) != len(code[m[1]]) {
			continue
		}
		renamed := regexp.MustCompile(`\b` + name + `\b`)
		same := true
		for i, text := range code[name] {
			same = same && renamed.ReplaceAllString(text, m[1]) == code[m[1]][i]
		}
		if same {
			merged[name] = m[1]
			for place, closed := range marks[name] {
				if marks[m[1]] == nil {
					marks[m[1]] = map[string]bool{}
				}
				marks[m[1]][place] = closed
			}
			delete(marks, name)
		}
	}
	// A place in a merged type is the same place in the type it became.
	for _, places := range marks {
		for place, closed := range places {
			parent, member, ok := strings.Cut(place, ".")
			if to, merged := merged[parent]; ok && merged {
				delete(places, place)
				places[to+"."+member] = closed
			}
		}
	}
	var kept []ast.Decl
	var dropped [][2]token.Pos
	for _, decl := range file.Decls {
		if _, ok := merged[owner(decl)]; ok {
			from := decl.Pos()
			if doc := docOf(decl); doc != nil {
				from = doc.Pos()
			}
			dropped = append(dropped, [2]token.Pos{from, decl.End()})
			continue
		}
		kept = append(kept, decl)
	}
	file.Decls = kept
	file.Comments = slices.DeleteFunc(file.Comments, func(c *ast.CommentGroup) bool {
		return slices.ContainsFunc(dropped, func(span [2]token.Pos) bool { return c.Pos() >= span[0] && c.End() <= span[1] })
	})
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if to, ok := merged[id.Name]; ok {
				id.Name = to
			}
		}
		return true
	})
	var out bytes.Buffer
	if err := format.Node(&out, fset, file); err != nil {
		log.Fatal(err)
	}
	return out.Bytes()
}

func docOf(decl ast.Decl) *ast.CommentGroup {
	switch d := decl.(type) {
	case *ast.GenDecl:
		return d.Doc
	case *ast.FuncDecl:
		return d.Doc
	}
	return nil
}

// stripped is decl reprinted without its comments.
func stripped(decl ast.Decl) ast.Decl {
	var text bytes.Buffer
	if err := format.Node(&text, token.NewFileSet(), decl); err != nil {
		log.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "", "package p\n"+text.String(), 0)
	if err != nil {
		log.Fatal(err)
	}
	return file.Decls[0]
}

// writeClosed writes the types closed wherever a schema reaches them, and
// for a type closed in some places only, the members that read it closed.
func writeClosed(path string, marks map[string]map[string]bool) {
	var types, members []string
	for _, name := range slices.Sorted(maps.Keys(marks)) {
		places := marks[name]
		all := true
		for _, closed := range places {
			all = all && closed
		}
		if all {
			types = append(types, fmt.Sprintf("\treflect.TypeFor[%s](): true,\n", name))
			continue
		}
		for _, place := range slices.Sorted(maps.Keys(places)) {
			if parent, member, ok := strings.Cut(place, "."); ok && places[place] {
				members = append(members, fmt.Sprintf("\t{reflect.TypeFor[%s](), %q}: true,\n", parent, member))
			}
		}
	}
	var b strings.Builder
	b.WriteString("// Code generated by postprocess.go; DO NOT EDIT.\n\npackage wire\n\nimport \"reflect\"\n\n")
	b.WriteString("// closed are the types whose schema refuses members it does not name\n// (additionalProperties: false) wherever a schema reads them. The generator\n// reads every type as open.\nvar closed = map[reflect.Type]bool{\n")
	b.WriteString(strings.Join(types, ""))
	b.WriteString("}\n\n// closedAt are the members that read a type closed which other schemas\n// read open.\nvar closedAt = map[member]bool{\n")
	b.WriteString(strings.Join(members, ""))
	b.WriteString("}\n")
	source, err := format.Source([]byte(b.String()))
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, source, 0o644); err != nil {
		log.Fatal(err)
	}
}
