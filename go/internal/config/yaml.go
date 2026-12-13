package config

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"guildbotics/go/internal/base"
)

// Configuration YAML is read as the Python version reads it: yaml.v3 owns
// the syntax (quoting, folding, anchors, comments), and untagged plain
// scalars are resolved here by PyYAML's YAML 1.1 rules. Values are base's
// JSON values: nil, bool, string, int64 (negative) or uint64, float64, []any,
// and mappings, which are Mapping where document order matters and
// map[string]any otherwise.

// YAMLError is why text holds no configuration YAML. Line and Column (both
// from 1) locate a syntax error; they are 0 when the YAML holds what is no
// configuration value (a null key, an unknown tag, a non-finite number).
type YAMLError struct {
	Line, Column int
	shape        bool
}

func (e *YAMLError) Error() string { return "Invalid configuration YAML" }

func (e *YAMLError) DecodeReason(language string) string {
	if e.shape {
		if e.Line == 0 {
			return base.T(language, "runtime.decode.yaml_shape")
		}
		return base.T(language, "runtime.decode.yaml_shape_line", "line", strconv.Itoa(e.Line))
	}
	if e.Line == 0 {
		return base.T(language, "runtime.decode.yaml")
	}
	return base.T(language, "runtime.decode.yaml_line", "line", strconv.Itoa(e.Line))
}

// ParseYAML is the document text holds, mappings as map[string]any; nil when it holds none.
func ParseYAML(text string) (any, error) {
	value, err := parseYAMLOrdered(text)
	if err != nil {
		return nil, err
	}
	return plain(value), nil
}

// ParseMapping reads a YAML mapping in document order. A non-mapping
// document is returned as an empty mapping.
func ParseMapping(text string) (Mapping, error) {
	value, err := parseYAMLOrdered(text)
	data, _ := value.(Mapping)
	return data, err
}

// FileError is the configuration file whose read or validation failed, and
// why; it unwraps to the cause.
type FileError struct {
	Path string
	Err  error
}

func (e *FileError) Error() string { return e.Path + ": " + e.Err.Error() }

func (e *FileError) Unwrap() error { return e.Err }

// WrapFile attaches path to err, unless err already names its file.
func WrapFile(path string, err error) error {
	if _, ok := errors.AsType[*FileError](err); ok {
		return err
	}
	return &FileError{Path: path, Err: err}
}

// Mapping is a YAML mapping or a Python dictionary with its keys in document
// order. Keys lists each key once; Values holds the value of each.
type Mapping struct {
	Keys   []string
	Values map[string]any
}

// Get is the value of key, and whether the mapping has it.
func (m Mapping) Get(key string) (any, bool) {
	value, ok := m.Values[key]
	return value, ok
}

// Plain is the mapping with every nested Mapping as map[string]any.
func (m Mapping) Plain() map[string]any {
	values := make(map[string]any, len(m.Values))
	for key, value := range m.Values {
		values[key] = plain(value)
	}
	return values
}

// set puts value at key: a new key goes last, a known one keeps its place.
func (m *Mapping) set(key string, value any) {
	if m.Values == nil {
		m.Values = map[string]any{}
	}
	if _, ok := m.Values[key]; !ok {
		m.Keys = append(m.Keys, key)
	}
	m.Values[key] = value
}

func plain(value any) any {
	switch v := value.(type) {
	case Mapping:
		return v.Plain()
	case []any:
		items := make([]any, len(v))
		for i, item := range v {
			items[i] = plain(item)
		}
		return items
	}
	return value
}

var errYAML = &YAMLError{}

// yamlValueLimit bounds the values one document expands to through aliases.
const yamlValueLimit = 1_000_000

// parseYAMLOrdered is ParseYAML with every mapping a Mapping.
func parseYAMLOrdered(text string) (any, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, yamlSyntaxError(text, err)
	}
	var next yaml.Node
	if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, yamlSyntaxError(text, err)
		}
		return nil, errYAML
	}
	if len(document.Content) == 0 {
		return nil, nil
	}
	b := yamlBuilder{expanding: map[*yaml.Node]bool{}}
	return b.value(document.Content[0])
}

type yamlBuilder struct {
	expanding map[*yaml.Node]bool
	count     int
}

func (b *yamlBuilder) value(n *yaml.Node) (any, error) {
	if b.count++; b.count > yamlValueLimit {
		return nil, errYAML
	}
	tagged := n.Style&yaml.TaggedStyle != 0
	switch n.Kind {
	case yaml.AliasNode:
		if b.expanding[n.Alias] {
			return nil, errYAML
		}
		b.expanding[n.Alias] = true
		defer delete(b.expanding, n.Alias)
		return b.value(n.Alias)
	case yaml.ScalarNode:
		if tagged {
			return taggedScalar(n.Tag, n.Value)
		}
		if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return n.Value, nil
		}
		return plainScalar(n.Value)
	case yaml.SequenceNode:
		if tagged && n.Tag != "!!seq" {
			return nil, errYAML
		}
		items := make([]any, 0, len(n.Content))
		for _, child := range n.Content {
			item, err := b.value(child)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, nil
	case yaml.MappingNode:
		if tagged && n.Tag != "!!map" {
			return nil, errYAML
		}
		return b.mapping(n)
	}
	return nil, errYAML
}

// mapping reads n's entries; a later key wins, and keys merged with `<<`
// give way to the mapping's own wherever those stand.
func (b *yamlBuilder) mapping(n *yaml.Node) (any, error) {
	keys := make([]string, len(n.Content)/2)
	own := map[string]bool{}
	for i := range keys {
		node := n.Content[2*i]
		if isMergeKey(node) {
			continue
		}
		key, err := b.value(node)
		if err != nil {
			return nil, err
		}
		if keys[i], err = keyText(key); err != nil {
			return nil, err
		}
		own[keys[i]] = true
	}
	var m Mapping
	for i, key := range keys {
		value, err := b.value(n.Content[2*i+1])
		if err != nil {
			return nil, err
		}
		if !isMergeKey(n.Content[2*i]) {
			m.set(key, value)
			continue
		}
		sources := []any{value}
		if list, ok := value.([]any); ok {
			sources = list
		}
		for _, source := range sources {
			merged, ok := source.(Mapping)
			if !ok {
				return nil, errYAML
			}
			for _, key := range merged.Keys {
				if _, known := m.Values[key]; !known && !own[key] {
					m.set(key, merged.Values[key])
				}
			}
		}
	}
	if m.Values == nil {
		m.Values = map[string]any{}
	}
	return m, nil
}

func isMergeKey(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Value == "<<" &&
		n.Style&(yaml.TaggedStyle|yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
}

// keyText is a scalar key as a mapping key: a float as Python's repr spells
// it, a number or boolean as JSON does; null and collections are no key.
func keyText(key any) (string, error) {
	switch k := key.(type) {
	case string:
		return k, nil
	case bool:
		return strconv.FormatBool(k), nil
	case int64:
		return strconv.FormatInt(k, 10), nil
	case uint64:
		return strconv.FormatUint(k, 10), nil
	case float64:
		return pythonFloatRepr(k), nil
	}
	return "", errYAML
}

// pythonFloatRepr is Python's repr of a finite float: serde_json's digits,
// scientific below 1e-4, and a signed exponent of at least two digits.
func pythonFloatRepr(f float64) string {
	text := base.FormatFloat(f)
	sign := ""
	if rest, ok := strings.CutPrefix(text, "-"); ok {
		sign, text = "-", rest
	}
	if fraction, ok := strings.CutPrefix(text, "0.0000"); ok {
		digits := strings.TrimRight(fraction, "0")
		dot := ""
		if len(digits) > 1 {
			dot = "."
		}
		text = digits[:1] + dot + digits[1:] + "e-5"
	}
	if mantissa, exponent, ok := strings.Cut(text, "e"); ok {
		e, _ := strconv.Atoi(exponent)
		text = fmt.Sprintf("%se%+03d", mantissa, e)
	}
	return sign + text
}

var (
	yaml11Int = regexp.MustCompile(`^([-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(0|[1-9][0-9_]*)|` +
		`[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(:[0-5]?[0-9])+)$`)
	yaml11Float = regexp.MustCompile(`^([-+]?[0-9][0-9_]*\.[0-9_]*([eE][-+][0-9]+)?|` +
		`\.[0-9][0-9_]*([eE][-+][0-9]+)?|` +
		`[-+]?[0-9][0-9_]*(:[0-5]?[0-9])+\.[0-9_]*|` +
		`[-+]?\.(inf|Inf|INF)|\.(nan|NaN|NAN))$`)
	yaml12Float = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
)

// plainScalar is an untagged plain scalar as PyYAML resolves it.
func plainScalar(text string) (any, error) {
	switch text {
	case "", "~", "null", "Null", "NULL":
		return nil, nil
	case "yes", "Yes", "YES", "true", "True", "TRUE", "on", "On", "ON":
		return true, nil
	case "no", "No", "NO", "false", "False", "FALSE", "off", "Off", "OFF":
		return false, nil
	}
	clean := strings.ReplaceAll(text, "_", "")
	negative := strings.HasPrefix(clean, "-")
	unsigned := strings.TrimLeft(clean, "+-")
	if yaml11Int.MatchString(text) {
		number := new(big.Int)
		if strings.Contains(unsigned, ":") {
			for part := range strings.SplitSeq(unsigned, ":") {
				digit, ok := new(big.Int).SetString(part, 10)
				if !ok {
					return nil, errYAML
				}
				number.Mul(number, big.NewInt(60)).Add(number, digit)
			}
		} else {
			digits, radix := unsigned, 10
			if rest, ok := strings.CutPrefix(unsigned, "0b"); ok {
				digits, radix = rest, 2
			} else if rest, ok := strings.CutPrefix(unsigned, "0x"); ok {
				digits, radix = rest, 16
			} else if strings.HasPrefix(unsigned, "0") {
				radix = 8
			}
			if _, ok := number.SetString(digits, radix); !ok {
				return nil, errYAML
			}
		}
		if negative {
			number.Neg(number)
		}
		return bigInteger(number)
	}
	if yaml11Float.MatchString(text) {
		var number float64
		if strings.Contains(unsigned, ":") {
			parts := strings.Split(unsigned, ":")
			scale := 1.0
			for _, part := range slices.Backward(parts) {
				value, err := parseFloat(part)
				if err != nil {
					return nil, errYAML
				}
				number += value * scale
				scale *= 60
			}
			if negative {
				number = -number
			}
		} else {
			var err error
			if number, err = parseFloat(clean); err != nil {
				return nil, errYAML
			}
		}
		return finite(number)
	}
	return text, nil
}

// taggedScalar is a scalar with an explicit core tag, read by the YAML 1.2
// core schema with 0-led octal integers; any other tag is refused.
func taggedScalar(tag, text string) (any, error) {
	switch tag {
	case "!!str":
		return text, nil
	case "!!null":
		if text == "" || text == "~" || text == "null" || text == "Null" || text == "NULL" {
			return nil, nil
		}
	case "!!bool":
		switch text {
		case "true", "True", "TRUE":
			return true, nil
		case "false", "False", "FALSE":
			return false, nil
		}
	case "!!int":
		sign, digits := "", text
		if digits != "" && (digits[0] == '-' || digits[0] == '+') {
			sign, digits = digits[:1], digits[1:]
		}
		radix := 10
		if rest, ok := strings.CutPrefix(digits, "0x"); ok {
			digits, radix = rest, 16
		} else if rest, ok := strings.CutPrefix(digits, "0o"); ok {
			digits, radix = rest, 8
		} else if len(digits) > 1 && digits[0] == '0' {
			radix = 8
		}
		if strings.ContainsAny(digits, "+-_") {
			break
		}
		if number, ok := new(big.Int).SetString(sign+digits, radix); ok {
			return bigInteger(number)
		}
	case "!!float":
		if yaml12Float.MatchString(text) {
			if number, err := parseFloat(text); err == nil {
				return finite(number)
			}
		}
	}
	return nil, errYAML
}

// parseFloat is Rust's f64 parse: too small a number is zero.
func parseFloat(text string) (float64, error) {
	number, err := strconv.ParseFloat(text, 64)
	if err != nil && !(errors.Is(err, strconv.ErrRange) && number == 0) {
		return 0, err
	}
	return number, nil
}

func finite(number float64) (any, error) {
	if math.IsInf(number, 0) || math.IsNaN(number) {
		return nil, errYAML
	}
	return number, nil
}

// bigInteger is number as a JSON integer: int64 below zero, uint64 from zero.
func bigInteger(number *big.Int) (any, error) {
	switch {
	case number.Sign() < 0 && number.IsInt64():
		return number.Int64(), nil
	case number.Sign() >= 0 && number.IsUint64():
		return number.Uint64(), nil
	}
	return nil, errYAML
}

// jsonInteger is n as base's JSON integers are: int64 below zero, uint64
// from zero.
func jsonInteger(n int64) any {
	if n < 0 {
		return n
	}
	return uint64(n)
}

// yamlParserProblems are the problems yaml.v3's parser, rather than its
// scanner, reports; it numbers their lines from 0.
var yamlParserProblems = []string{
	"did not find expected <stream-start>", "did not find expected <document start>",
	"did not find expected node content", "did not find expected key",
	"did not find expected '-' indicator", "did not find expected ',' or ']'",
	"did not find expected ',' or '}'", "found undefined tag handle",
	"found duplicate %YAML directive", "found incompatible YAML document",
	"found duplicate %TAG directive",
}

// YAMLDecodeError retains safe location information from yaml.v3. Type errors
// can include input values or unknown keys, so only the first line number is kept.
func YAMLDecodeError(text string, err error) *YAMLError {
	if mismatch, ok := errors.AsType[*yaml.TypeError](err); ok {
		result := &YAMLError{shape: true}
		if len(mismatch.Errors) != 0 {
			if rest, ok := strings.CutPrefix(mismatch.Errors[0], "line "); ok {
				number, _, _ := strings.Cut(rest, ":")
				result.Line, _ = strconv.Atoi(number)
			}
		}
		return result
	}
	return yamlSyntaxError(text, err)
}

// yamlSyntaxError locates the syntax error yaml.v3 reported: its line (the
// problem's, or that of the construct the problem is in), and the column
// where that line's content starts after its indentation.
func yamlSyntaxError(text string, err error) *YAMLError {
	problem := strings.TrimPrefix(err.Error(), "yaml: ")
	line := 0
	if rest, ok := strings.CutPrefix(problem, "line "); ok {
		number, after, _ := strings.Cut(rest, ": ")
		line, _ = strconv.Atoi(number)
		problem = after
	}
	if line == 0 || slices.Contains(yamlParserProblems, problem) {
		line++
	}
	column := 1
	lines := strings.Split(text, "\n")
	if line <= len(lines) {
		column += len(lines[line-1]) - len(strings.TrimLeft(lines[line-1], " "))
	}
	return &YAMLError{Line: line, Column: column}
}
