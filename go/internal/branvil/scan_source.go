package branvil

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// maxScanFlows is the most data flows per alert an analysis is asked for.
const maxScanFlows = 1000

// maxScanEntries bounds the entries of one alert that members have to judge.
// Beyond it the alert is not judged automatically: a cut list would hide one.
const maxScanEntries = 200

// scanPlace is a declaration of a file: a function (Type.Method for a
// method), or the whole file when Symbol is empty.
type scanPlace struct {
	Path   string `json:"path"`
	Symbol string `json:"symbol,omitempty"`
}

func (p scanPlace) String() string { return p.Path + "#" + p.Symbol }

// ScanEntry is one way into the operation of an alert: a source of its data
// flows, or a reference to a function that leads to the operation.
type ScanEntry struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	Place scanPlace `json:"place"`
	Line  uint64    `json:"line"`
	Text  string    `json:"text"`
	// Flows is how many data flows start at a source.
	Flows int `json:"flows,omitempty"`
}

const (
	scanSourceEntry    = "source"
	scanReferenceEntry = "reference"
)

func newScanEntry(kind, name string, f *scanFile, line uint64) ScanEntry {
	place := scanPlace{name, f.symbolAt(line)}
	return ScanEntry{ID: kind + ":" + place.String() + ":" + scanHash(f.identify(line))[:12], Kind: kind, Place: place, Line: line, Text: strings.TrimSpace(f.line(line))}
}

func scanHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// scanSource reads the code of one commit, or of the tree a merge would have,
// from the service's own repository, never from what a member or the analysis
// says about it.
type scanSource struct {
	git      *Git
	dir, sha string
	files    map[string]*scanFile
}

type scanFile struct {
	text  string
	lines []string
	// fset and tree are nil for a file that is not Go.
	fset *token.FileSet
	tree *ast.File
}

func (a *App) scanSource(repo *Repo, sha string) *scanSource {
	return &scanSource{git: a.git, dir: a.Layout.RepoDir(repo.Path), sha: sha, files: map[string]*scanFile{}}
}

// goPackage is the import path of the Go package in dir; "" outside a module.
func (s *scanSource) goPackage(ctx context.Context, dir string) (string, error) {
	for root := dir; ; root = path.Dir(root) {
		mod, err := s.file(ctx, path.Join(root, "go.mod"))
		if err != nil {
			return "", err
		}
		if mod != nil {
			return path.Join(modfile.ModulePath([]byte(mod.text)), strings.TrimPrefix(dir, root)), nil
		}
		if root == "." {
			return "", nil
		}
	}
}

// file is the file at name, nil when the commit has none.
func (s *scanSource) file(ctx context.Context, name string) (*scanFile, error) {
	if f, ok := s.files[name]; ok {
		return f, nil
	}
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "../") {
		return nil, nil
	}
	out, err := s.git.run(ctx, s.dir, "ls-tree", "-z", s.sha, "--", ":(literal)"+name)
	if err != nil {
		return nil, err
	}
	if !out.ok() {
		return nil, errInternal("git ls-tree: " + strings.TrimSpace(out.Stderr))
	}
	if !bytes.HasPrefix(out.Stdout, []byte("100")) {
		s.files[name] = nil
		return nil, nil
	}
	out, err = s.git.run(ctx, s.dir, "cat-file", "blob", s.sha+":"+name)
	if err != nil {
		return nil, err
	}
	if !out.ok() || out.Truncated {
		return nil, errInternal("cannot read " + name + " of " + s.sha)
	}
	f := &scanFile{text: string(out.Stdout)}
	f.lines = strings.Split(f.text, "\n")
	if strings.HasSuffix(name, ".go") {
		f.fset = token.NewFileSet()
		if f.tree, err = parser.ParseFile(f.fset, name, f.text, parser.ParseComments|parser.SkipObjectResolution); err != nil {
			f.fset, f.tree = nil, nil
		}
	}
	s.files[name] = f
	return f, nil
}

func (f *scanFile) line(n uint64) string {
	if n == 0 || n > uint64(len(f.lines)) {
		return ""
	}
	return f.lines[n-1]
}

// identify names a line within its declaration by its text, and by a count
// where the text repeats: one of two equal calls may be guarded, the other not.
func (f *scanFile) identify(n uint64) string {
	text, symbol, before := strings.TrimSpace(f.line(n)), f.symbolAt(n), 0
	for i := uint64(1); i < n; i++ {
		if strings.TrimSpace(f.line(i)) == text && f.symbolAt(i) == symbol {
			before++
		}
	}
	if before > 0 {
		text += fmt.Sprintf("\x00%d", before)
	}
	return text
}

// declared names a top-level declaration, with the identifiers that name it.
func declared(decl ast.Decl) (string, []*ast.Ident) {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return d.Name.Name, []*ast.Ident{d.Name}
		}
		kind := d.Recv.List[0].Type
		for {
			switch x := kind.(type) {
			case *ast.StarExpr:
				kind = x.X
				continue
			case *ast.IndexExpr:
				kind = x.X
				continue
			case *ast.IndexListExpr:
				kind = x.X
				continue
			case *ast.Ident:
				return x.Name + "." + d.Name.Name, []*ast.Ident{d.Name}
			}
			return d.Name.Name, []*ast.Ident{d.Name}
		}
	case *ast.GenDecl:
		var names []*ast.Ident
		for _, spec := range d.Specs {
			switch x := spec.(type) {
			case *ast.ValueSpec:
				names = append(names, x.Names...)
			case *ast.TypeSpec:
				names = append(names, x.Name)
			}
		}
		if len(names) > 0 {
			return names[0].Name, names
		}
	}
	return "", nil
}

// symbolAt is the declaration around a line, or the whole file.
func (f *scanFile) symbolAt(line uint64) string {
	if f.tree == nil {
		return ""
	}
	for _, decl := range f.tree.Decls {
		if uint64(f.fset.Position(decl.Pos()).Line) <= line && line <= uint64(f.fset.Position(decl.End()).Line) {
			name, _ := declared(decl)
			return name
		}
	}
	return ""
}

// symbol is the text of a declaration; false when the file has none. Several
// declarations may share a name such as init or _: all of them count.
func (f *scanFile) symbol(name string) (string, bool) {
	if name == "" {
		return f.text, true
	}
	if f.tree == nil {
		return "", false
	}
	var texts []string
	for _, decl := range f.tree.Decls {
		if got, _ := declared(decl); got == name {
			texts = append(texts, f.text[f.fset.Position(decl.Pos()).Offset:f.fset.Position(decl.End()).Offset])
		}
	}
	return strings.Join(texts, "\n"), len(texts) > 0
}

// fingerprint identifies the code of a place; "" when the commit lacks it.
func (s *scanSource) fingerprint(ctx context.Context, place scanPlace) (string, error) {
	f, err := s.file(ctx, place.Path)
	if err != nil || f == nil {
		return "", err
	}
	text, ok := f.symbol(place.Symbol)
	if !ok {
		return "", nil
	}
	return scanHash(text), nil
}

var errTooManyScanEntries = &scanProblem{fmt.Sprintf("More than %d entries lead to the operation.", maxScanEntries)}

// references are the places outside tests that name a function. They come
// from the code, so that a caller no data flow showed is among them. A Go
// method is matched by its name alone, since an interface may call it; a file
// in another language by the name other files refer to it with.
func (s *scanSource) references(ctx context.Context, place scanPlace) ([]ScanEntry, error) {
	name := place.Symbol[strings.LastIndexByte(place.Symbol, '.')+1:]
	specs := []string{"*.go", ":(exclude)*_test.go"}
	if golang := strings.HasSuffix(place.Path, ".go"); golang && name == "" {
		return nil, &scanProblem{fmt.Sprintf("The operation in %s is in no declaration whose callers can be followed.", place.Path)}
	} else if golang && !ast.IsExported(name) {
		dir := path.Dir(place.Path)
		specs = []string{":(glob)" + dir + "/*.go", ":(exclude)*_test.go"}
		if dir == "." {
			specs[0] = ":(glob)*.go"
		}
	} else if !golang {
		name = strings.TrimSuffix(path.Base(place.Path), path.Ext(place.Path))
		specs = []string{".", ":(exclude,literal)" + place.Path}
	}
	args := append([]string{"grep", "-I", "-n", "-w", "-F", "-z", "-e", name, s.sha, "--"}, specs...)
	out, err := s.git.run(ctx, s.dir, args...)
	if err != nil {
		return nil, err
	}
	if out.Status > 1 || out.Truncated {
		return nil, errInternal("git grep: " + strings.TrimSpace(out.Stderr))
	}
	var entries []ScanEntry
	seen := map[string]bool{}
	for hit := range strings.Lines(out.text()) {
		file, rest, _ := strings.Cut(strings.TrimPrefix(hit, s.sha+":"), "\x00")
		number, _, ok := strings.Cut(rest, "\x00")
		line, err := strconv.ParseUint(number, 10, 64)
		if !ok || err != nil {
			return nil, errInternal("git grep: unreadable result")
		}
		f, err := s.file(ctx, file)
		if err != nil {
			return nil, err
		}
		if f == nil || f.tree != nil && !f.uses(name, line) {
			continue
		}
		entry := newScanEntry(scanReferenceEntry, file, f, line)
		if seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		if entries = append(entries, entry); len(entries) > maxScanEntries {
			return nil, errTooManyScanEntries
		}
	}
	return entries, nil
}

// uses is whether line refers to name in code, other than to declare it.
func (f *scanFile) uses(name string, line uint64) bool {
	declares := map[*ast.Ident]bool{}
	for _, decl := range f.tree.Decls {
		_, names := declared(decl)
		for _, ident := range names {
			declares[ident] = true
		}
	}
	found := false
	ast.Inspect(f.tree, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && ident.Name == name && !declares[ident] && uint64(f.fset.Position(ident.Pos()).Line) == line {
			found = true
		}
		return !found
	})
	return found
}

// scanBasis is what a dismissal rests on. It is compared with the code of a
// later commit: any difference needs a new judgement.
type scanBasis struct {
	// Rule identifies the rule's definition.
	Rule string    `json:"rule"`
	Sink scanPlace `json:"sink"`
	// Watched are the operation, its safeguards, its callers and the cited
	// tests, with the fingerprints of their code.
	Watched map[string]string `json:"watched"`
	Places  []scanPlace       `json:"places"`
	// Followed are the functions whose references are all in Entries.
	Followed []scanPlace `json:"followed"`
	Entries  []string    `json:"entries"`
	// Flows are the judged data flows, and Configuration how they were found.
	Flows         []string `json:"flows"`
	Configuration []string `json:"configuration"`
	// The rest records why the alert was dismissed.
	Head       string           `json:"head_sha"`
	Pull       uint64           `json:"pull"`
	At         string           `json:"at"`
	Analyses   []githubAnalysis `json:"analyses"`
	Judgements []scanJudgement  `json:"judgements"`
	// Jobs are the attempts that ran the cited tests for the last dismissal.
	Jobs []string `json:"jobs"`
}

// broken lists what of the basis the commit no longer has as it was judged.
func (b *scanBasis) broken(ctx context.Context, s *scanSource) ([]string, error) {
	var out []string
	for _, place := range b.Places {
		now, err := s.fingerprint(ctx, place)
		if err != nil {
			return nil, err
		}
		if now != b.Watched[place.String()] {
			out = append(out, place.String())
		}
	}
	for _, place := range b.Followed {
		entries, err := s.references(ctx, place)
		if problem := (*scanProblem)(nil); errors.As(err, &problem) {
			out = append(out, place.String())
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, b.unknown(entries)...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// outdated lists what a later analysis has that nobody judged: entries, data
// flows, or another definition of the rule or of the analysis.
func (b *scanBasis) outdated(e *scanEvidence) []string {
	out := b.unknown(e.Entries)
	for _, flow := range e.Flows {
		if slices.Contains(b.Entries, flow.Entry) && !slices.Contains(b.Flows, flow.ID) {
			out = append(out, flow.Entry+" (data flow "+flow.ID+")")
		}
	}
	if b.Rule != e.Rule {
		out = append(out, e.Rule)
	}
	for _, pair := range [][2][]string{{e.Configuration, b.Configuration}, {b.Configuration, e.Configuration}} {
		for _, item := range pair[0] {
			if !slices.Contains(pair[1], item) {
				out = append(out, item)
			}
		}
	}
	return out
}

// unknown are the entries nobody judged.
func (b *scanBasis) unknown(entries []ScanEntry) (out []string) {
	for _, entry := range entries {
		if !slices.Contains(b.Entries, entry.ID) {
			out = append(out, entry.ID)
		}
	}
	return out
}
