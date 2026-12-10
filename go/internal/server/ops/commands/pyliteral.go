package commands

import (
	"errors"
	"strconv"
	"strings"
)

// pythonMetadata is the module's COMMAND_METADATA: a dictionary literal
// assigned to the name alone, once, at the top level; empty when it
// declares none. Anything this does not read for certain (an annotation,
// several targets, an expression, more than one assignment) is unreadable,
// and the command is refused: a misread declaration could run a writing
// command as read-only. gb-config reads Python's full grammar (#630).
func pythonMetadata(source string) (map[string]any, map[string]bool, error) {
	unreadable := errors.New("unreadable")
	if strings.HasPrefix(source, "\ufeff") {
		return nil, nil, unreadable
	}
	const name = "COMMAND_METADATA"
	var declared map[string]any
	tuples := map[string]bool{}
	found := 0
	for offset := 0; offset < len(source); {
		line, _, _ := strings.Cut(source[offset:], "\n")
		if rest, ok := strings.CutPrefix(line, name); ok && (rest == "" || !isNameByte(rest[0])) {
			found++
			p := &literalParser{src: source, pos: offset + len(name)}
			p.space()
			if !p.take('=') || p.peek() == '=' {
				return nil, nil, unreadable
			}
			value, err := p.value(0)
			if err != nil {
				return nil, nil, unreadable
			}
			p.space()
			if p.pos < len(p.src) && p.src[p.pos] != '\n' {
				return nil, nil, unreadable
			}
			dict, ok := value.(map[string]any)
			if !ok {
				return nil, nil, unreadable
			}
			declared = dict
			for key := range p.tuples {
				tuples[key] = true
			}
		}
		offset += len(line) + 1
	}
	if found > 1 {
		return nil, nil, unreadable
	}
	return declared, tuples, nil
}

func isNameByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || b >= 0x80
}

// literalParser reads Python literals: dictionaries with string keys,
// lists, tuples, strings, integers, True, False and None.
type literalParser struct {
	src    string
	pos    int
	tuples map[string]bool
}

var errLiteral = errors.New("not a literal this reads")

// space skips blanks, and inside brackets (depth > 0) newlines and comments
// too; at the top level a comment ends the statement.
func (p *literalParser) spaceIn(depth int) {
	for p.pos < len(p.src) {
		switch c := p.src[p.pos]; {
		case c == ' ' || c == '\t':
			p.pos++
		case c == '#':
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
		case c == '\n' && depth > 0:
			p.pos++
		default:
			return
		}
	}
}

func (p *literalParser) space() { p.spaceIn(0) }

func (p *literalParser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *literalParser) take(c byte) bool {
	if p.peek() == c {
		p.pos++
		return true
	}
	return false
}

func (p *literalParser) value(depth int) (any, error) {
	p.spaceIn(depth)
	switch c := p.peek(); {
	case c == '{':
		p.pos++
		dict := map[string]any{}
		for {
			p.spaceIn(depth + 1)
			if p.take('}') {
				return dict, nil
			}
			key, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if _, seen := dict[name]; !ok || seen {
				return nil, errLiteral
			}
			p.spaceIn(depth + 1)
			if !p.take(':') {
				return nil, errLiteral
			}
			start := p.pos
			item, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			if strings.HasPrefix(strings.TrimLeft(p.src[start:p.pos], " \t\n"), "(") {
				if p.tuples == nil {
					p.tuples = map[string]bool{}
				}
				p.tuples[name] = true
			}
			dict[name] = item
			if !p.separator(depth+1, '}') {
				return nil, errLiteral
			}
		}
	case c == '[' || c == '(':
		p.pos++
		closing := byte(']')
		if c == '(' {
			closing = ')'
		}
		items := []any{}
		for {
			p.spaceIn(depth + 1)
			if p.take(closing) {
				// A parenthesised value without a comma is no tuple.
				if c == '(' && len(items) == 1 && !strings.HasSuffix(strings.TrimRight(p.src[:p.pos-1], " \t\n"), ",") {
					return nil, errLiteral
				}
				return items, nil
			}
			item, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
			if !p.separator(depth+1, closing) {
				return nil, errLiteral
			}
		}
	case c == '"' || c == '\'':
		return p.str()
	case c == '-' || '0' <= c && c <= '9':
		start := p.pos
		p.pos++
		for p.pos < len(p.src) && '0' <= p.src[p.pos] && p.src[p.pos] <= '9' {
			p.pos++
		}
		n, err := strconv.Atoi(p.src[start:p.pos])
		if err != nil || isNameByte(p.peek()) || p.peek() == '.' {
			return nil, errLiteral
		}
		return n, nil
	default:
		start := p.pos
		for p.pos < len(p.src) && isNameByte(p.src[p.pos]) {
			p.pos++
		}
		switch p.src[start:p.pos] {
		case "True":
			return true, nil
		case "False":
			return false, nil
		case "None":
			return nil, nil
		}
		return nil, errLiteral
	}
}

// separator takes the comma after an item, or sees the closing bracket.
func (p *literalParser) separator(depth int, closing byte) bool {
	p.spaceIn(depth)
	return p.take(',') || p.peek() == closing
}

// str is a single-line string with the plainest escapes; a prefix, a
// triple quote or an implicit concatenation is not read.
func (p *literalParser) str() (any, error) {
	quote := p.src[p.pos]
	p.pos++
	if strings.HasPrefix(p.src[p.pos:], string([]byte{quote, quote})) {
		return nil, errLiteral
	}
	var b strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		p.pos++
		switch c {
		case quote:
			if next := p.peekAfterSpace(); next == '"' || next == '\'' {
				return nil, errLiteral
			}
			return b.String(), nil
		case '\n':
			return nil, errLiteral
		case '\\':
			if p.pos >= len(p.src) {
				return nil, errLiteral
			}
			escaped, ok := map[byte]byte{'\\': '\\', '\'': '\'', '"': '"', 'n': '\n', 't': '\t'}[p.src[p.pos]]
			if !ok {
				return nil, errLiteral
			}
			b.WriteByte(escaped)
			p.pos++
		default:
			b.WriteByte(c)
		}
	}
	return nil, errLiteral
}

func (p *literalParser) peekAfterSpace() byte {
	for i := p.pos; i < len(p.src); i++ {
		if c := p.src[i]; c != ' ' && c != '\t' && c != '\n' {
			return c
		}
	}
	return 0
}
