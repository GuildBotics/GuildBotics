package config

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"guildbotics/go/internal/base"
)

// A Python command's declaration is read as the Python version reads it
// (guildbotics/commands/metadata.py): the value of its one top-level
// COMMAND_METADATA assignment, a literal (ast.literal_eval), without running
// the module.
//
// The literals read are what metadata uses: strings (with their prefixes,
// escapes and implicit concatenation), numbers, True, False, None, and
// lists, tuples and dictionaries of them. A declaration the Python version
// refuses -- more than one, or one that is not a literal mapping with string
// keys -- is refused here too; so is one holding what is no JSON value (a
// set, bytes, a complex number, a string with a named escape), and a module
// this reader cannot read through, rather than read as declaring nothing.

const declaredName = "COMMAND_METADATA"

// Declaration is what a command declares: its metadata, and the keys whose
// value is a tuple rather than a list, which a list-valued field refuses.
type Declaration struct {
	Metadata Mapping
	Tuples   []string
}

// errUnreadable is why a module's declaration is not read.
var errUnreadable = errors.New("unreadable command declaration")

// pythonDeclaration is the module's declaration: empty when it declares none.
func pythonDeclaration(source string) (Declaration, error) {
	// A byte order mark is no character of a module Python reads as text.
	if strings.HasPrefix(source, "\ufeff") {
		return Declaration{}, errUnreadable
	}
	// Python reads a module with universal newlines.
	source = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n")
	statements, err := topStatements(source, false)
	if err != nil {
		return Declaration{}, err
	}
	var declarations []Declaration
	for _, statement := range statements {
		declared, found, err := declaredIn(statement)
		if err != nil {
			return Declaration{}, err
		}
		if found {
			declarations = append(declarations, declared)
		}
	}
	switch len(declarations) {
	case 0:
		return Declaration{}, nil
	case 1:
		return declarations[0], nil
	}
	return Declaration{}, errUnreadable
}

// declaredIn is what a top-level statement assigns to COMMAND_METADATA, and
// whether it assigns to it alone. The statement is read as Python's grammar
// has it: its target is what comes before its first `=` (or the `:` of an
// annotation) outside brackets, a declaration when that is the name alone, in
// any parentheses. Several targets, a tuple, a subscript, or an augmented
// assignment declare nothing, as in the Python version.
func declaredIn(statement string) (Declaration, bool, error) {
	lexer := pyLexer{text: statement}
	var target []pyToken
	annotated := false
	for {
		token, err := lexer.next()
		if err != nil {
			return Declaration{}, false, err
		}
		if token.kind == tokEnd || token.kind == tokNewline {
			return Declaration{}, false, nil
		}
		if token.is(tokPunct, "=") && lexer.depth == 0 {
			break
		}
		if token.is(tokPunct, ":") && lexer.depth == 0 {
			annotated = true
			break
		}
		target = append(target, token)
	}
	if !isDeclaredName(target) {
		return Declaration{}, false, nil
	}
	if annotated {
		// `NAME: annotation = value`; an annotation alone assigns nothing. A
		// lambda's parameters, up to its `:`, may hold a `=` of their own.
		inLambda := false
	annotation:
		for {
			token, err := lexer.next()
			switch {
			case err != nil:
				return Declaration{}, false, err
			case token.kind == tokEnd || token.kind == tokNewline:
				return Declaration{}, false, nil
			case lexer.depth != 0:
			case token.is(tokName, "lambda"):
				inLambda = true
			case token.is(tokPunct, ":"):
				inLambda = false
			case token.is(tokPunct, "=") && !inLambda:
				break annotation
			}
		}
	}
	value := statement[lexer.position:]
	if !annotated && assignsAgain(value) {
		return Declaration{}, false, nil
	}
	parser := pyParser{lexer: pyLexer{text: value}}
	metadata, err := parser.declaration()
	if err == nil && !parser.atEnd() {
		err = errUnreadable
	}
	if err != nil {
		return Declaration{}, true, err
	}
	return Declaration{Metadata: metadata, Tuples: parser.tuples}, true, nil
}

// isDeclaredName is whether target is the declared name alone, in any
// parentheses; the name compared as Python compares identifiers, by NFKC.
func isDeclaredName(target []pyToken) bool {
	for len(target) >= 2 && target[0].is(tokPunct, "(") && target[len(target)-1].is(tokPunct, ")") {
		target = target[1 : len(target)-1]
	}
	return len(target) == 1 && target[0].kind == tokName && norm.NFKC.String(target[0].text) == declaredName
}

// assignsAgain is whether what follows a target's `=` is another target and
// `=`: a chained assignment (`NAME = OTHER = value`), which names several
// targets.
func assignsAgain(value string) bool {
	lexer := pyLexer{text: value}
	for {
		token, err := lexer.next()
		switch {
		case err != nil:
			return false
		case token.is(tokPunct, "=") && lexer.depth == 0:
			return true
		case token.kind == tokName && !slices.Contains(expressionKeywords, token.text):
		case token.kind == tokPunct && strings.Contains("()[],.*", token.text):
		default:
			return false
		}
	}
}

// expressionKeywords start an expression, which no target is.
var expressionKeywords = []string{"lambda", "not", "await", "yield", "None", "True", "False"}

// pyOperators are Python's operators of more than one character, longest first.
var pyOperators = []string{
	"**=", "//=", ">>=", "<<=", "...", "==", "!=", "<=", ">=", ":=", "->", "+=", "-=", "*=", "/=",
	"%=", "&=", "|=", "^=", "@=", "**", "//", "<<", ">>",
}

// compoundKeywords start a compound statement, whose line holds its body
// after the colon, `;`-separated statements and all, never a top-level one.
var compoundKeywords = []string{
	"if", "elif", "else", "for", "while", "try", "except", "finally", "with", "def", "class", "async",
}

// topStatements are the module's top-level statements: those of the logical
// lines that start at the first column (a form feed resets the column),
// outside any bracket or string, split at their `;`; none of a compound
// statement's line, unless it defines a function and includeFunctions.
func topStatements(source string, includeFunctions bool) ([]string, error) {
	var statements []string
	lexer := pyLexer{text: source}
	start := 0
	top := atColumnZero(source)
	first := true
	for {
		before := lexer.position
		token, err := lexer.next()
		if err != nil {
			return nil, err
		}
		if first && token.kind == tokName && slices.Contains(compoundKeywords, token.text) &&
			!(includeFunctions && (token.text == "def" || token.text == "async")) {
			top = false
		}
		first = false
		endsLine := token.kind == tokEnd || token.kind == tokNewline
		if endsLine || token.is(tokPunct, ";") && lexer.depth == 0 {
			if top {
				statements = append(statements, strings.TrimSpace(source[start:before]))
			}
			start = lexer.position
		}
		if token.kind == tokEnd {
			return statements, nil
		}
		if endsLine {
			top = atColumnZero(source[start:])
			first = true
		}
	}
}

// atColumnZero is whether line starts at the first column: what precedes a
// form feed counts for nothing.
func atColumnZero(line string) bool {
	indentation := len(line) - len(strings.TrimLeft(line, " \t\f"))
	return indentation == strings.LastIndexByte(line[:indentation], '\f')+1
}

type pyKind int

const (
	tokEnd pyKind = iota
	tokStr
	tokNumber
	tokName
	// tokOpaque is a string that is no literal of a JSON value: bytes, an
	// f-string, a template string, or one with a named escape.
	tokOpaque
	tokPunct
	// tokOp is an operator of more than one character (`==`, `:=`, ...).
	tokOp
	tokNewline
)

type pyToken struct {
	kind pyKind
	text string
}

func (t pyToken) is(kind pyKind, text string) bool { return t.kind == kind && t.text == text }

// mainTokens are the tokens of the top-level main's parameters, read
// without importing the command; found false when it defines none.
func mainTokens(source string) ([]pyToken, bool) {
	statements, err := topStatements(source, true)
	if err != nil {
		return nil, false
	}
	for _, statement := range statements {
		lexer := pyLexer{text: statement}
		first, err := lexer.next()
		if err != nil {
			return nil, false
		}
		if first.kind == tokEnd {
			continue
		}
		if first.is(tokName, "async") {
			if first, err = lexer.next(); err != nil || first.kind == tokEnd {
				return nil, false
			}
		}
		if !first.is(tokName, "def") {
			continue
		}
		name, err := lexer.next()
		if err != nil || name.kind == tokEnd {
			return nil, false
		}
		if !name.is(tokName, "main") {
			continue
		}
		if open, err := lexer.next(); err != nil || !open.is(tokPunct, "(") {
			return nil, false
		}
		var tokens []pyToken
		for {
			token, err := lexer.next()
			if err != nil {
				return nil, false
			}
			if token.kind == tokEnd {
				break
			}
			if token.is(tokPunct, ")") && lexer.depth == 0 {
				return tokens, true
			}
			tokens = append(tokens, token)
		}
	}
	return nil, false
}

// pythonDefinesMain is whether source defines a top-level main; an error when
// it does not even read as Python's tokens.
func pythonDefinesMain(source string) (bool, error) {
	if _, err := topStatements(source, true); err != nil {
		return false, err
	}
	_, found := mainTokens(source)
	return found, nil
}

// pythonScreenArguments are the parameters of the module's main as the
// screens show them, after its context parameter; none when it has no main.
func pythonScreenArguments(source string) []any {
	tokens, ok := mainTokens(source)
	if !ok {
		return []any{}
	}
	var groups [][]pyToken
	start, depth := 0, 0
	for i, token := range tokens {
		switch {
		case token.kind != tokPunct:
		case strings.Contains("([{", token.text):
			depth++
		case strings.Contains(")]}", token.text):
			depth--
		case token.text == "," && depth == 0:
			groups = append(groups, tokens[start:i])
			start = i + 1
		}
	}
	groups = append(groups, tokens[start:])
	keyword := false
	index := 0
	args := []any{}
	for _, group := range groups {
		if len(group) == 0 || len(group) == 1 && group[0].is(tokPunct, "/") {
			continue
		}
		if group[0].is(tokPunct, "*") || group[0].is(tokOp, "**") {
			keyword = true
			continue
		}
		if group[0].kind != tokName {
			return []any{}
		}
		name := group[0].text
		var defaultValue []pyToken
		equals := slices.IndexFunc(group, func(t pyToken) bool { return t.is(tokPunct, "=") })
		if equals >= 0 {
			defaultValue = group[equals+1:]
		}
		if index == 0 && !keyword && slices.Contains([]string{"context", "ctx", "c"}, name) {
			index++
			continue
		}
		index++
		text := ""
		if len(defaultValue) == 1 {
			switch d := defaultValue[0]; {
			case d.kind == tokStr:
				text = d.text
			case d.kind == tokNumber:
				text = jsonNumberText(d.text)
			case d.kind == tokName && (d.text == "True" || d.text == "False"):
				text = d.text
			}
		}
		kind := "positional"
		if keyword {
			kind = "keyword"
		}
		args = append(args, map[string]any{"name": name, "kind": kind, "required": equals < 0, "default": text})
	}
	return args
}

// jsonNumberText is text read as a JSON number and written back as
// serde_json writes it; empty when it is no JSON number.
func jsonNumberText(text string) string {
	value, err := base.ParseJSON([]byte(text))
	if err != nil {
		return ""
	}
	switch v := value.(type) {
	case uint64:
		return strconv.FormatUint(v, 10)
	case float64:
		return base.FormatFloat(v)
	}
	return ""
}

// pythonMainDescription is the first line of the top-level main's docstring.
func pythonMainDescription(source string) string {
	statements, err := topStatements(source, true)
	if err != nil {
		return ""
	}
	for _, statement := range statements {
		lexer := pyLexer{text: statement}
		first, _ := lexer.next()
		if first.is(tokName, "async") {
			first, _ = lexer.next()
		}
		if !first.is(tokName, "def") {
			continue
		}
		if name, _ := lexer.next(); !name.is(tokName, "main") {
			continue
		}
		for {
			token, err := lexer.next()
			if err != nil || token.kind == tokEnd {
				break
			}
			if !token.is(tokPunct, ":") || lexer.depth != 0 {
				continue
			}
			// A main docstring starts the suite right after its signature,
			// on the line or in the indented suite after the statement.
			doc, err := lexer.next()
			if err != nil || doc.kind != tokStr {
				offset := max(strings.Index(source, statement), 0) + len(statement)
				body := pyLexer{text: strings.TrimLeftFunc(source[offset:], unicode.IsSpace)}
				doc, err = body.next()
			}
			if err == nil && doc.kind == tokStr {
				line, _, _ := strings.Cut(strings.TrimSpace(doc.text), "\n")
				return strings.TrimSuffix(line, "\r")
			}
			break
		}
	}
	return ""
}

type pyLexer struct {
	text     string
	position int
	depth    int
}

func (l *pyLexer) rest() string { return l.text[l.position:] }

// peek is the next character; utf8.RuneError at the end.
func (l *pyLexer) peek() (rune, bool) {
	if l.position >= len(l.text) {
		return utf8.RuneError, false
	}
	c, _ := utf8.DecodeRuneInString(l.rest())
	return c, true
}

func (l *pyLexer) bump() (rune, bool) {
	c, size := utf8.DecodeRuneInString(l.rest())
	if size == 0 {
		return utf8.RuneError, false
	}
	l.position += size
	return c, true
}

func (l *pyLexer) peekToken() (pyToken, error) {
	position, depth := l.position, l.depth
	token, err := l.next()
	l.position, l.depth = position, depth
	return token, err
}

func (l *pyLexer) next() (pyToken, error) {
	for {
		c, ok := l.peek()
		switch {
		case !ok:
			return pyToken{}, nil
		case c == ' ' || c == '\t' || c == '\f':
			l.position++
		case c == '#':
			if end := strings.IndexByte(l.rest(), '\n'); end >= 0 {
				l.position += end
			} else {
				l.position = len(l.text)
			}
		case c == '\\' && strings.HasPrefix(l.rest()[1:], "\n"):
			l.position += 2
		case c == '\n':
			l.position++
			if l.depth == 0 {
				return pyToken{kind: tokNewline}, nil
			}
		default:
			return l.token(c)
		}
	}
}

func (l *pyLexer) token(c rune) (pyToken, error) {
	// An identifier, by the characters Python's identifiers are made of.
	if isXIDStart(c) || c == '_' {
		start := l.position
		for c, ok := l.peek(); ok && isXIDContinue(c); c, ok = l.peek() {
			l.bump()
		}
		word := l.text[start:l.position]
		if c, _ := l.peek(); (c == '\'' || c == '"') && len(word) <= 2 &&
			strings.Trim(word, "rRuUbBfFtT") == "" {
			return l.str(word)
		}
		return pyToken{kind: tokName, text: word}, nil
	}
	if isASCIIDigit(c) || c == '.' && len(l.rest()) > 1 && isASCIIDigit(rune(l.rest()[1])) {
		start := l.position
		for c, ok := l.peek(); ok && (isASCIIDigit(c) || 'a' <= c|0x20 && c|0x20 <= 'z' || c == '_' || c == '.'); c, ok = l.peek() {
			l.bump()
			if next, _ := l.peek(); (c == 'e' || c == 'E') && (next == '+' || next == '-') {
				l.bump()
			}
		}
		return pyToken{kind: tokNumber, text: l.text[start:l.position]}, nil
	}
	if c == '\'' || c == '"' {
		return l.str("")
	}
	for _, op := range pyOperators {
		if strings.HasPrefix(l.rest(), op) {
			l.position += len(op)
			return pyToken{kind: tokOp, text: op}, nil
		}
	}
	l.bump()
	switch c {
	case '(', '[', '{':
		l.depth++
	case ')', ']', '}':
		if l.depth == 0 {
			return pyToken{}, errUnreadable
		}
		l.depth--
	}
	return pyToken{kind: tokPunct, text: string(c)}, nil
}

func isASCIIDigit(c rune) bool { return '0' <= c && c <= '9' }

// str is a string literal after its prefix, decoded.
func (l *pyLexer) str(prefix string) (pyToken, error) {
	prefix = strings.ToLower(prefix)
	formatted := strings.ContainsAny(prefix, "ft")
	opaque := formatted || strings.Contains(prefix, "b")
	raw := strings.Contains(prefix, "r")
	quote, _ := l.bump()
	closing := strings.Repeat(string(quote), 3)
	triple := strings.HasPrefix(l.rest(), closing[1:])
	if triple {
		l.position += 2
	}
	var value strings.Builder
	for {
		if triple && strings.HasPrefix(l.rest(), closing) || !triple && strings.HasPrefix(l.rest(), string(quote)) {
			if triple {
				l.position += 3
			} else {
				l.position++
			}
			if opaque {
				return pyToken{kind: tokOpaque}, nil
			}
			return pyToken{kind: tokStr, text: value.String()}, nil
		}
		c, ok := l.bump()
		if !ok || c == '\n' && !triple {
			return pyToken{}, errUnreadable
		}
		if formatted && c == '{' {
			if next, _ := l.peek(); next == '{' {
				l.bump()
			} else if err := l.replacementField(); err != nil {
				return pyToken{}, err
			}
			continue
		}
		if c != '\\' {
			value.WriteRune(c)
			continue
		}
		escaped, ok := l.bump()
		if !ok {
			return pyToken{}, errUnreadable
		}
		if raw {
			value.WriteByte('\\')
			value.WriteRune(escaped)
			continue
		}
		switch escaped {
		case '\n':
		case '\\', '\'', '"':
			value.WriteRune(escaped)
		case 'n':
			value.WriteByte('\n')
		case 't':
			value.WriteByte('\t')
		case 'r':
			value.WriteByte('\r')
		case 'a':
			value.WriteByte('\a')
		case 'b':
			value.WriteByte('\b')
		case 'f':
			value.WriteByte('\f')
		case 'v':
			value.WriteByte('\v')
		case 'x', 'u', 'U':
			code, err := l.codePoint(map[rune]int{'x': 2, 'u': 4, 'U': 8}[escaped])
			if err != nil {
				return pyToken{}, err
			}
			value.WriteRune(code)
		case '0', '1', '2', '3', '4', '5', '6', '7':
			code := escaped - '0'
			for range 2 {
				next, _ := l.peek()
				if next < '0' || next > '7' {
					break
				}
				l.bump()
				code = code*8 + next - '0'
			}
			value.WriteRune(code)
		case 'N':
			// A character by its Unicode name, which is not looked up.
			opaque = true
			for c, ok := l.bump(); ok && c != '}'; c, ok = l.bump() {
			}
		default:
			value.WriteByte('\\')
			value.WriteRune(escaped)
		}
	}
}

// replacementField reads an f-string's `{...}`: its expression as tokens (it
// may hold strings with the f-string's own quote, and brackets), then its
// format spec, after a `:` of the field's own, as text with fields of its own.
func (l *pyLexer) replacementField() error {
	outer := l.depth
	l.depth++
	for l.depth > outer {
		token, err := l.next()
		if err != nil {
			return err
		}
		if token.kind == tokEnd {
			return errUnreadable
		}
		// A `:` of the field's own starts its format spec, even before a
		// `=`: a walrus in a field is in parentheses.
		if (token.is(tokPunct, ":") || token.is(tokOp, ":=")) && l.depth == outer+1 {
		spec:
			for {
				c, ok := l.bump()
				switch {
				case !ok:
					return errUnreadable
				case c == '{':
					if err := l.replacementField(); err != nil {
						return err
					}
				case c == '}':
					break spec
				}
			}
			l.depth = outer
		}
	}
	return nil
}

func (l *pyLexer) codePoint(digits int) (rune, error) {
	if len(l.rest()) < digits {
		return 0, errUnreadable
	}
	code, err := strconv.ParseUint(l.rest()[:digits], 16, 32)
	if err != nil || !utf8.ValidRune(rune(code)) {
		return 0, errUnreadable
	}
	l.position += digits
	return rune(code), nil
}

// isXIDStart and isXIDContinue are Unicode's XID_Start and XID_Continue:
// ID_Start and ID_Continue (UAX #31) without the characters NFKC does not
// keep identifiers of.
func isXIDStart(c rune) bool {
	return unicode.In(c, unicode.L, unicode.Nl, unicode.Other_ID_Start) && idPattern(c) &&
		!slices.Contains(notXIDStart, c) && !notXID(c)
}

func isXIDContinue(c rune) bool {
	return (unicode.In(c, unicode.L, unicode.Nl, unicode.Other_ID_Start, unicode.Mn, unicode.Mc, unicode.Nd,
		unicode.Pc, unicode.Other_ID_Continue)) && idPattern(c) && !notXID(c)
}

func idPattern(c rune) bool {
	return !unicode.In(c, unicode.Pattern_Syntax, unicode.Pattern_White_Space)
}

// notXIDStart are ID_Start characters that only continue an XID.
var notXIDStart = []rune{0x0E33, 0x0EB3, 0xFF9E, 0xFF9F}

// notXID are ID_Continue characters of no XID.
func notXID(c rune) bool {
	switch {
	case c == 0x037A, c == 0x309B, c == 0x309C, 0xFC5E <= c && c <= 0xFC63, c == 0xFDFA, c == 0xFDFB:
		return true
	case 0xFE70 <= c && c <= 0xFE7E:
		return c%2 == 0
	}
	return false
}

type pyParser struct {
	lexer  pyLexer
	tuples []string
}

func (p *pyParser) atEnd() bool {
	token, err := p.lexer.next()
	return err == nil && (token.kind == tokEnd || token.kind == tokNewline)
}

func (p *pyParser) next() (pyToken, error) {
	token, err := p.lexer.next()
	if err == nil && token.kind == tokEnd {
		err = errUnreadable
	}
	return token, err
}

// expect takes the next token, which must be the punctuation text.
func (p *pyParser) expect(text string) error {
	token, err := p.next()
	if err == nil && !token.is(tokPunct, text) {
		err = errUnreadable
	}
	return err
}

func (p *pyParser) peekIs(text string) (bool, error) {
	token, err := p.lexer.peekToken()
	return token.is(tokPunct, text), err
}

// declaration is the declared mapping, in any parentheses: string keys, the
// keys of tuples noted.
func (p *pyParser) declaration() (Mapping, error) {
	parens := 0
	for {
		open, err := p.peekIs("(")
		if err != nil {
			return Mapping{}, err
		}
		if !open {
			break
		}
		p.lexer.next()
		parens++
	}
	if err := p.expect("{"); err != nil {
		return Mapping{}, err
	}
	metadata := Mapping{Values: map[string]any{}}
	for {
		closed, err := p.peekIs("}")
		if err != nil {
			return Mapping{}, err
		}
		if closed {
			p.lexer.next()
			break
		}
		key, _, err := p.value()
		if err != nil {
			return Mapping{}, err
		}
		name, ok := key.(string)
		if !ok {
			return Mapping{}, errUnreadable
		}
		if err := p.expect(":"); err != nil {
			return Mapping{}, err
		}
		value, tuple, err := p.value()
		if err != nil {
			return Mapping{}, err
		}
		p.tuples = slices.DeleteFunc(p.tuples, func(k string) bool { return k == name })
		if tuple {
			p.tuples = append(p.tuples, name)
		}
		metadata.set(name, value)
		token, err := p.next()
		if err != nil {
			return Mapping{}, err
		}
		if token.is(tokPunct, "}") {
			break
		}
		if !token.is(tokPunct, ",") {
			return Mapping{}, errUnreadable
		}
	}
	for range parens {
		if err := p.expect(")"); err != nil {
			return Mapping{}, err
		}
	}
	return metadata, nil
}

// value is a literal, and whether it is a tuple.
func (p *pyParser) value() (any, bool, error) {
	token, err := p.next()
	if err != nil {
		return nil, false, err
	}
	switch {
	case token.kind == tokStr:
		text := token.text
		for {
			next, err := p.lexer.peekToken()
			if err != nil || next.kind == tokOpaque {
				return nil, false, errUnreadable
			}
			if next.kind != tokStr {
				return text, false, nil
			}
			p.lexer.next()
			text += next.text
		}
	case token.kind == tokNumber:
		number, err := pythonNumber(token.text, false)
		return number, false, err
	case token.is(tokPunct, "-") || token.is(tokPunct, "+"):
		number, err := p.next()
		if err != nil || number.kind != tokNumber {
			return nil, false, errUnreadable
		}
		value, err := pythonNumber(number.text, token.text == "-")
		return value, false, err
	case token.is(tokName, "True"):
		return true, false, nil
	case token.is(tokName, "False"):
		return false, false, nil
	case token.is(tokName, "None"):
		return nil, false, nil
	case token.is(tokPunct, "["):
		items, err := p.items("]")
		return items, false, err
	case token.is(tokPunct, "("):
		if empty, err := p.peekIs(")"); err != nil || empty {
			p.lexer.next()
			return []any{}, true, err
		}
		first, tuple, err := p.value()
		if err != nil {
			return nil, false, err
		}
		after, err := p.next()
		switch {
		case err != nil:
			return nil, false, err
		case after.is(tokPunct, ")"):
			// A parenthesized value, not a tuple.
			return first, tuple, nil
		case after.is(tokPunct, ","):
			items, err := p.items(")")
			return append([]any{first}, items...), true, err
		}
	case token.is(tokPunct, "{"):
		value, err := p.mapping()
		return value, false, err
	}
	return nil, false, errUnreadable
}

// items are the items of a list or tuple up to closing, a trailing comma
// allowed.
func (p *pyParser) items(closing string) ([]any, error) {
	items := []any{}
	for {
		closed, err := p.peekIs(closing)
		if err != nil {
			return nil, err
		}
		if closed {
			p.lexer.next()
			return items, nil
		}
		item, _, err := p.value()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		token, err := p.next()
		switch {
		case err != nil:
			return nil, err
		case token.is(tokPunct, closing):
			return items, nil
		case !token.is(tokPunct, ","):
			return nil, errUnreadable
		}
	}
}

// mapping is a dictionary within the declaration, its keys spelled as JSON
// spells them (`1`, `true`, `null`); a set (`{a, b}`) is not read.
func (p *pyParser) mapping() (Mapping, error) {
	m := Mapping{Values: map[string]any{}}
	for {
		closed, err := p.peekIs("}")
		if err != nil {
			return Mapping{}, err
		}
		if closed {
			p.lexer.next()
			return m, nil
		}
		key, _, err := p.value()
		if err != nil {
			return Mapping{}, err
		}
		var name string
		switch k := key.(type) {
		case nil:
			name = "null"
		case float64:
			name = base.FormatFloat(k)
		case string, bool, int64, uint64:
			name, _ = keyText(k)
		default:
			return Mapping{}, errUnreadable
		}
		if err := p.expect(":"); err != nil {
			return Mapping{}, err
		}
		value, _, err := p.value()
		if err != nil {
			return Mapping{}, err
		}
		m.set(name, value)
		token, err := p.next()
		switch {
		case err != nil:
			return Mapping{}, err
		case token.is(tokPunct, "}"):
			return m, nil
		case !token.is(tokPunct, ","):
			return Mapping{}, errUnreadable
		}
	}
}

// pythonNumber is a decimal, hexadecimal, octal or binary integer within
// int64, or a finite float; a complex number is not read.
func pythonNumber(text string, negative bool) (any, error) {
	lower := strings.ToLower(strings.ReplaceAll(text, "_", ""))
	sign := int64(1)
	if negative {
		sign = -1
	}
	radix := map[string]int{"0x": 16, "0o": 8, "0b": 2}[lower[:min(2, len(lower))]]
	if radix != 0 {
		value, err := strconv.ParseInt(lower[2:], radix, 64)
		if err != nil {
			return nil, errUnreadable
		}
		return jsonInteger(sign * value), nil
	}
	if strings.HasSuffix(lower, "j") {
		return nil, errUnreadable
	}
	if value, err := strconv.ParseInt(lower, 10, 64); err == nil {
		return jsonInteger(sign * value), nil
	}
	value, err := parseFloat(lower)
	if err != nil {
		return nil, errUnreadable
	}
	return finite(float64(sign) * value)
}
