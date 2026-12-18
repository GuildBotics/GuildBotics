package cifile

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
	"maps"
)

// A TOML document edited in place: values are set and keys removed by
// changing only their own bytes, so that comments and every other setting
// stay as they were written. A table is wherever TOML lets it be: a
// `[table]` header, dotted keys, or an inline table.

// tomlEntry is a key or a table header of the document.
type tomlEntry struct {
	// path is the full key path: the header's, or the key's within the
	// document.
	path   []string
	header bool
	// array is a `[[table]]` header.
	array bool
	// section is the header a top-level key is under (-1 for none), and
	// parent the key whose inline table holds an inline key (-1 for none).
	section, parent int
	// start and end are the lines of a top-level key or header, the bytes
	// of an inline key; value those of a key's value.
	start, end   int
	value        [2]int
	inlineTable  bool
	sectionDepth int
}

type tomlDocument struct {
	text    []byte
	entries []tomlEntry
}

func parseTOML(text []byte) (*tomlDocument, error) {
	d := &tomlDocument{text: text}
	var p unstable.Parser
	p.Reset(text)
	section, sectionPath := -1, []string(nil)
	for p.NextExpression() {
		expression := p.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			path, first, last := keyPath(expression.Key(), nil)
			d.entries = append(d.entries, tomlEntry{
				path: path, header: true, array: expression.Kind == unstable.ArrayTable, section: -1, parent: -1,
				start: lineStart(text, first), end: lineEnd(text, last),
			})
			section, sectionPath = len(d.entries)-1, path
		case unstable.KeyValue:
			d.addKey(expression, sectionPath, section, -1)
		}
	}
	return d, p.Error()
}

// RemoveSetting removes key, and everything under it, from the table at
// path of a TOML text and keeps every other byte as it was.
func RemoveSetting(text []byte, path []string, key string) ([]byte, error) {
	doc, err := parseTOML(text)
	if err != nil {
		return nil, err
	}
	table, err := doc.table(path)
	if err == nil {
		err = table.remove(key)
	}
	return doc.text, err
}

// keyPath is the key's parts after prefix, and where the key starts and
// ends.
func keyPath(key unstable.Iterator, prefix []string) (path []string, start, end int) {
	path = slices.Clone(prefix)
	start = -1
	for key.Next() {
		node := key.Node()
		path = append(path, string(node.Data))
		if start < 0 {
			start = int(node.Raw.Offset)
		}
		end = int(node.Raw.Offset + node.Raw.Length)
	}
	return path, start, end
}

// addKey adds the key-value node, under the path prefix, and the keys of
// its inline table.
func (d *tomlDocument) addKey(node *unstable.Node, prefix []string, section, parent int) {
	path, start, keyEnd := keyPath(node.Key(), prefix)
	end := int(node.Raw.Offset + node.Raw.Length)
	valueStart := keyEnd + strings.IndexByte(string(d.text[keyEnd:end]), '=') + 1
	for d.text[valueStart] == ' ' || d.text[valueStart] == '\t' {
		valueStart++
	}
	entry := tomlEntry{
		path: path, section: section, parent: parent, start: start, end: end, value: [2]int{valueStart, end},
		inlineTable: node.Value().Kind == unstable.InlineTable, sectionDepth: len(prefix),
	}
	if parent < 0 {
		entry.start, entry.end = lineStart(d.text, start), lineEnd(d.text, end)
	}
	d.entries = append(d.entries, entry)
	index := len(d.entries) - 1
	if entry.inlineTable {
		children := node.Value().Children()
		for children.Next() {
			if child := children.Node(); child.Kind == unstable.KeyValue {
				d.addKey(child, path, -1, index)
			}
		}
	}
}

func lineStart(text []byte, offset int) int {
	return strings.LastIndexByte(string(text[:offset]), '\n') + 1
}

func lineEnd(text []byte, offset int) int {
	if i := strings.IndexByte(string(text[offset:]), '\n'); i >= 0 {
		return offset + i + 1
	}
	return len(text)
}

// under is whether path is prefix or under it.
func under(path, prefix []string) bool {
	return len(path) >= len(prefix) && slices.Equal(path[:len(prefix)], prefix)
}

// tomlTable is the table at path of the document.
type tomlTable struct {
	doc  *tomlDocument
	path []string
}

// table is the table at path, which need not be there yet; an error when a
// key on the way is something else.
func (d *tomlDocument) table(path []string) (tomlTable, error) {
	for _, e := range d.entries {
		if under(path, e.path) && (e.array || !e.header && !e.inlineTable) {
			return tomlTable{}, fmt.Errorf("%s is not a table", strings.Join(path, "."))
		}
	}
	return tomlTable{d, path}, nil
}

// has is whether the table has key.
func (t tomlTable) has(key string) bool {
	path := append(slices.Clone(t.path), key)
	return slices.ContainsFunc(t.doc.entries, func(e tomlEntry) bool { return under(e.path, path) })
}

// empty is whether the table has no key.
func (t tomlTable) empty() bool {
	return !slices.ContainsFunc(t.doc.entries, func(e tomlEntry) bool {
		return len(e.path) > len(t.path) && under(e.path, t.path)
	})
}

// set gives key the value, written as TOML: in place of the value it has,
// else as a new key of the table.
func (t tomlTable) set(key string, value any) error {
	text := fmt.Sprint(value)
	path := append(slices.Clone(t.path), key)
	d := t.doc
	if i := slices.IndexFunc(d.entries, func(e tomlEntry) bool { return !e.header && slices.Equal(e.path, path) }); i >= 0 {
		return d.replace(d.entries[i].value[0], d.entries[i].value[1], text)
	}
	// The innermost inline table holding the table takes the key, dotted.
	inline := -1
	for i, e := range d.entries {
		if e.inlineTable && under(t.path, e.path) && (inline < 0 || len(e.path) > len(d.entries[inline].path)) {
			inline = i
		}
	}
	if inline >= 0 {
		holder := d.entries[inline]
		assignment := dottedKey(path[len(holder.path):]) + " = " + text
		last := -1
		for _, e := range d.entries {
			if e.parent == inline {
				last = max(last, e.end)
			}
		}
		if last < 0 {
			return d.replace(holder.value[0], holder.value[1], "{ "+assignment+" }")
		}
		return d.replace(last, last, ", "+assignment)
	}
	// A header of the table takes it after its last key.
	if header := slices.IndexFunc(d.entries, func(e tomlEntry) bool { return e.header && slices.Equal(e.path, t.path) }); header >= 0 {
		end := d.entries[header].end
		for _, e := range d.entries {
			if e.section == header {
				end = max(end, e.end)
			}
		}
		return d.insertLine(end, dottedKey([]string{key})+" = "+text)
	}
	// Dotted keys that make the table take it after the last of them.
	last := -1
	for i, e := range d.entries {
		if e.parent < 0 && !e.header && len(e.path) > len(t.path) && under(e.path, t.path) && e.sectionDepth < len(t.path) {
			last = i
		}
	}
	if last >= 0 {
		e := d.entries[last]
		return d.insertLine(e.end, dottedKey(path[e.sectionDepth:])+" = "+text)
	}
	return d.insertLine(len(d.text), "["+dottedKey(t.path)+"]\n"+dottedKey([]string{key})+" = "+text)
}

// remove removes key and everything under it from the table.
func (t tomlTable) remove(key string) error {
	path := append(slices.Clone(t.path), key)
	d := t.doc
	var spans [][2]int
	for i, e := range d.entries {
		switch {
		case !under(e.path, path):
		case e.header:
			end := e.end
			for _, k := range d.entries {
				if k.section == i {
					end = max(end, k.end)
				}
			}
			spans = append(spans, [2]int{e.start, end})
		case e.parent < 0:
			spans = append(spans, [2]int{e.start, e.end})
		default:
			spans = append(spans, d.inlineSpan(e))
		}
	}
	if len(spans) == 0 {
		return nil
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
	text := d.text[:spans[0][0]:spans[0][0]]
	end := spans[0][1]
	for _, span := range spans[1:] {
		if span[0] > end {
			text = append(text, d.text[end:span[0]]...)
		}
		end = max(end, span[1])
	}
	return d.reparse(append(text, d.text[end:]...))
}

// inlineSpan is the bytes of an inline key with the comma that separates
// it from the one before it, else from the one after it.
func (d *tomlDocument) inlineSpan(e tomlEntry) [2]int {
	before := strings.TrimRight(string(d.text[:e.start]), " \t\r\n")
	if strings.HasSuffix(before, ",") {
		return [2]int{len(before) - 1, e.end}
	}
	after := strings.TrimLeft(string(d.text[e.end:]), " \t\r\n")
	if strings.HasPrefix(after, ",") {
		rest := strings.TrimLeft(after[1:], " \t")
		return [2]int{e.start, len(d.text) - len(rest)}
	}
	return [2]int{e.start, e.end}
}

func (d *tomlDocument) replace(start, end int, text string) error {
	return d.reparse(slices.Concat(d.text[:start], []byte(text), d.text[end:]))
}

// insertLine puts line at offset, which starts a line or ends the text.
func (d *tomlDocument) insertLine(offset int, line string) error {
	if offset > 0 && d.text[offset-1] != '\n' {
		line = "\n" + line
	}
	return d.replace(offset, offset, line+"\n")
}

func (d *tomlDocument) reparse(text []byte) error {
	edited, err := parseTOML(text)
	if err != nil {
		return err
	}
	*d = *edited
	return nil
}

// dottedKey is the key path as TOML writes it, each part bare when it can
// be and quoted otherwise.
func dottedKey(path []string) string {
	parts := make([]string, len(path))
	for i, part := range path {
		parts[i] = part
		if part == "" || strings.ContainsFunc(part, func(r rune) bool {
			return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		}) {
			parts[i] = quoteKey(part)
		}
	}
	return strings.Join(parts, ".")
}

func quoteKey(key string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range key {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// SplitRunnerLimits upgrades only tables with independent limits. Switch-only
// runners continue to inherit the executor, including its new member limits.
func SplitRunnerLimits(text []byte, cpus uint8, memory uint32) ([]byte, error) {
	var cfg struct {
		CI struct {
			Executor map[string]any
			Runners  map[string]map[string]any `toml:"runner_limits"`
		}
	}
	if err := toml.Unmarshal(text, &cfg); err != nil {
		return nil, err
	}
	doc, err := parseTOML(text)
	if err != nil {
		return nil, err
	}
	update := func(path []string, fields map[string]any) error {
		table, err := doc.table(path)
		if err != nil {
			return err
		}
		if err := table.remove("cpu_multiplier_percent"); err != nil {
			return err
		}
		if table.has("max_member_runs") {
			return nil
		}
		jobs, ok := fields["max_jobs"]
		if !ok {
			jobs = 1
		}
		if err := table.set("max_member_runs", jobs); err != nil {
			return err
		}
		if err := table.set("member_cpus", cpus); err != nil {
			return err
		}
		return table.set("member_memory_mib", memory)
	}
	if cfg.CI.Executor != nil || cpus != 2 || memory != 4096 {
		if err := update([]string{"ci", "executor"}, cfg.CI.Executor); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.CI.Runners)) {
		fields := cfg.CI.Runners[name]
		if _, ok := fields["max_jobs"]; ok {
			if err := update([]string{"ci", "runner_limits", name}, fields); err != nil {
				return nil, err
			}
		}
	}
	return doc.text, nil
}
