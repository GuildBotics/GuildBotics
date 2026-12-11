package branvil

// Branvil's Markdown references, shared by the GUI and upstream publishing.
// Only prose is rewritten: code, links, images, and HTML are left as written.

import (
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
)

// refKind is what a reference names.
type refKind int

const (
	refTicket refKind = iota
	refPull
)

// reference is one of Branvil's references: `#3`, `!3`,
// `<workspace>/<name>#3`, `<workspace>/<name>!3`, or a Branvil URL of a
// ticket or a pull request.
type reference struct {
	kind refKind
	// repository is the repository path when written ("": the pull
	// request's own).
	repository string
	number     uint64
	// url is whether it is written as a URL.
	url bool
}

// textRange is a byte range [start, end) of a Markdown source.
type textRange struct{ start, end int }

// referenceMarkdown parses with the GFM extensions Branvil renders: tables,
// strikethrough, and task lists (no linkify).
var referenceMarkdown = goldmark.New(goldmark.WithExtensions(
	extension.Table, extension.Strikethrough, extension.TaskList,
))

// prose is the byte ranges of markdown that are prose: text outside code
// spans, code blocks, links, images, and HTML. Adjacent text is merged.
func prose(markdown string) []textRange {
	source := []byte(markdown)
	doc := referenceMarkdown.Parser().Parse(text.NewReader(source))
	var out []textRange
	var html []string
	ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		// Inline HTML belongs to one Markdown block. An unclosed tag (even
		// Vec<String>) must not suppress references in later blocks. Use
		// every block boundary, including tight-list items and table cells;
		// inline formatting, links, and line breaks keep their HTML scope.
		if n.Type() == ast.TypeBlock {
			html = html[:0]
		}
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.CodeSpan, *ast.Link, *ast.Image, *ast.AutoLink:
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			var tag strings.Builder
			for i := range n.Segments.Len() {
				segment := n.Segments.At(i)
				tag.Write(segment.Value(source))
			}
			html = htmlTag(tag.String(), html)
		case *ast.Text:
			if len(html) > 0 {
				break
			}
			r := textRange{n.Segment.Start, n.Segment.Stop}
			if last := len(out) - 1; last >= 0 && out[last].end == r.start {
				out[last].end = r.end
			} else {
				out = append(out, r)
			}
		}
		return ast.WalkContinue, nil
	})
	return out
}

// htmlTag tracks inline HTML, which has no closing node. Keep its text out
// of prose too; void and self-closing tags must not hide the prose that
// follows them.
func htmlTag(tag string, stack []string) []string {
	tag, ok := strings.CutPrefix(tag, "<")
	if !ok {
		return stack
	}
	tag, closing := strings.CutPrefix(tag, "/")
	end := 0
	for end < len(tag) && (isAlnum(tag[end]) || tag[end] == '-') {
		end++
	}
	if end == 0 {
		return stack
	}
	name := strings.ToLower(tag[:end])
	if closing {
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i] == name {
				return stack[:i]
			}
		}
		return stack
	}
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link",
		"meta", "param", "source", "track", "wbr":
		return stack
	}
	if strings.HasSuffix(strings.TrimSpace(tag), "/>") {
		return stack
	}
	return append(stack, name)
}

func nameChar(c byte) bool { return isAlnum(c) || c == '_' || c == '.' || c == '-' }

// nameAt is the end of a name ([A-Za-z0-9_.-]+) at i, or -1.
func nameAt(s string, i int) int {
	end := i
	for end < len(s) && nameChar(s[end]) {
		end++
	}
	if end == i {
		return -1
	}
	return end
}

// numberAt is the digits at i that end at a word boundary, and their end.
func numberAt(s string, i int) (uint64, int, bool) {
	end := i
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == i || end < len(s) && (isAlnum(s[end]) || s[end] == '_') {
		return 0, 0, false
	}
	n, err := strconv.ParseUint(s[i:end], 10, 64)
	if err != nil || n == 0 {
		return 0, 0, false
	}
	return n, end, true
}

func kindOf(c byte) (refKind, bool) {
	switch c {
	case '#':
		return refTicket, true
	case '!':
		return refPull, true
	}
	return 0, false
}

// referenceAt is the reference starting at i and its end.
func referenceAt(s string, i int, baseURL string) (reference, int, bool) {
	_, sigil := kindOf(s[i])
	if !nameChar(s[i]) && !sigil {
		return reference{}, 0, false
	}
	// An escaped sigil deliberately stays literal. In particular, inserting
	// an HTML link after its backslash would change how Markdown is parsed.
	if (len(s[:i])-len(strings.TrimRight(s[:i], `\`)))%2 == 1 {
		return reference{}, 0, false
	}
	if i > 0 && (nameChar(s[i-1]) || s[i-1] == '/') {
		return reference{}, 0, false
	}
	prefix := baseURL + "/workspaces/"
	if strings.HasPrefix(s[i:], prefix) {
		at := i + len(prefix)
		ws := nameAt(s, at)
		if ws < 0 || !strings.HasPrefix(s[ws:], "/repos/") {
			return reference{}, 0, false
		}
		repo := ws + len("/repos/")
		name := nameAt(s, repo)
		if name < 0 {
			return reference{}, 0, false
		}
		var kind refKind
		var skip int
		switch tail := s[name:]; {
		case strings.HasPrefix(tail, "/tickets/"):
			kind, skip = refTicket, len("/tickets/")
		case strings.HasPrefix(tail, "/pulls/"):
			kind, skip = refPull, len("/pulls/")
		default:
			return reference{}, 0, false
		}
		number, end, ok := numberAt(s, name+skip)
		if !ok {
			return reference{}, 0, false
		}
		return reference{kind, s[at:ws] + "/" + s[repo:name], number, true}, end, true
	}
	// `#3` / `!3`
	if kind, ok := kindOf(s[i]); ok {
		number, end, ok := numberAt(s, i+1)
		return reference{kind: kind, number: number}, end, ok
	}
	// `<workspace>/<name>#3` / `<workspace>/<name>!3`
	ws := nameAt(s, i)
	if ws < 0 || ws >= len(s) || s[ws] != '/' {
		return reference{}, 0, false
	}
	name := nameAt(s, ws+1)
	if name < 0 || name >= len(s) {
		return reference{}, 0, false
	}
	kind, ok := kindOf(s[name])
	if !ok {
		return reference{}, 0, false
	}
	number, end, ok := numberAt(s, name+1)
	return reference{kind, s[i:name], number, false}, end, ok
}

// foundRef is a reference and its byte range.
type foundRef struct {
	textRange
	ref reference
}

// referencesIn is every reference in the prose of markdown, with its byte
// range.
func referencesIn(markdown, baseURL string) []foundRef {
	var out []foundRef
	for _, r := range prose(markdown) {
		s := markdown[:r.end]
		for i := r.start; i < r.end; {
			if ref, end, ok := referenceAt(s, i, baseURL); ok {
				out = append(out, foundRef{textRange{i, end}, ref})
				i = end
			} else {
				i++
			}
		}
	}
	return out
}

// rewriteReferences is markdown with each reference that replace answers
// replaced.
func rewriteReferences(markdown, baseURL string, replace func(reference) (string, bool)) string {
	var out strings.Builder
	out.Grow(len(markdown))
	at := 0
	for _, f := range referencesIn(markdown, baseURL) {
		if with, ok := replace(f.ref); ok {
			out.WriteString(markdown[at:f.start])
			out.WriteString(with)
			at = f.end
		}
	}
	out.WriteString(markdown[at:])
	return out.String()
}
