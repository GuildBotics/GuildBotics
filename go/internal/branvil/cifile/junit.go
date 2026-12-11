package cifile

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The failures of a JUnit report, read while the attempt's declared report
// artifact is there. The service records them (`ci_test_failures`).

const (
	maxReportBytes       = 8 << 20
	maxReportNodes       = 250_000
	maxFailuresPerReport = 256
	maxTestNameBytes     = 512
)

// ValidTestName is a test name the service records and looks up: not blank,
// at most 512 bytes, without control characters.
func ValidTestName(name string) bool {
	return strings.TrimSpace(name) != "" && len(name) <= maxTestNameBytes &&
		!strings.ContainsFunc(name, unicode.IsControl)
}

// attributeSpaces normalizes attribute values as XML does (3.3.3): each
// tab, newline and carriage return, after a CR LF became one newline, is a
// space; a character reference to one stays what it names. Go's decoder
// keeps them, so the document is normalized before it is read; outside
// attribute values the report's text is not used.
var attributeSpaces = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ")

// testCase is an open test case directly in a test suite.
type testCase struct {
	order  int
	name   string
	failed bool
}

// FailedNames are the names of the test cases of a JUnit report that have a
// failure or an error: the cases directly in a `testsuite`, of a report
// whose root is `testsuite` or `testsuites`, the first 256 distinct names in
// document order, sorted. The document is read as a whole and refused, as
// the Rust service refused it, when it is not well-formed, has a DTD, or
// has more than 250,000 nodes as roxmltree counts them (the document, its
// elements, text, comments and processing instructions; not the XML
// declaration nor whitespace outside the root). A leading byte order mark
// is skipped, as roxmltree skips it. Unlike roxmltree, an undeclared
// namespace prefix or a repeated attribute is not refused.
func FailedNames(report string) ([]string, error) {
	report = strings.TrimPrefix(report, "\uFEFF")
	decoder := xml.NewDecoder(strings.NewReader(attributeSpaces.Replace(report)))
	// The declared encoding is not looked at: the report is UTF-8.
	decoder.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	// path holds the local names of the open elements, and cases the test
	// case each of them is, if any.
	var path []string
	var cases []*testCase
	var failed []testCase
	rootSeen, junit := false, false
	for tokens, nodes := 0, 1; ; tokens++ {
		token, err := decoder.Token()
		if err == io.EOF && rootSeen {
			break
		}
		if err == io.EOF {
			return nil, errors.New("the report has no root element")
		}
		if err != nil {
			return nil, err
		}
		if countsAsNode(token, len(path) == 0) {
			if nodes++; nodes > maxReportNodes {
				return nil, errors.New("the report has too many nodes")
			}
		}
		switch token := token.(type) {
		case xml.Directive:
			return nil, errors.New("the report has a DTD")
		case xml.CharData:
			if len(path) == 0 && strings.Trim(string(token), " \t\r\n") != "" {
				return nil, errors.New("the report has text outside its root element")
			}
		case xml.StartElement:
			local := token.Name.Local
			var current *testCase
			switch {
			case len(path) == 0 && rootSeen:
				return nil, errors.New("the report has a second root element")
			case len(path) == 0:
				rootSeen, junit = true, local == "testsuite" || local == "testsuites"
			case local == "testcase" && path[len(path)-1] == "testsuite":
				current = &testCase{order: tokens}
				for _, attribute := range token.Attr {
					if attribute.Name.Space == "" && attribute.Name.Local == "name" {
						current.name = attribute.Value
					}
				}
			case (local == "failure" || local == "error") && cases[len(cases)-1] != nil:
				cases[len(cases)-1].failed = true
			}
			path, cases = append(path, local), append(cases, current)
		case xml.EndElement:
			if current := cases[len(cases)-1]; current != nil && current.failed && ValidTestName(current.name) {
				failed = append(failed, *current)
			}
			path, cases = path[:len(path)-1], cases[:len(cases)-1]
		}
	}
	var names []string
	if !junit {
		return names, nil
	}
	slices.SortFunc(failed, func(a, b testCase) int { return a.order - b.order })
	for _, c := range failed {
		if len(names) < maxFailuresPerReport && !slices.Contains(names, c.name) {
			names = append(names, c.name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// countsAsNode is whether roxmltree makes a node of token, read outside
// every element when outside.
func countsAsNode(token xml.Token, outside bool) bool {
	switch token := token.(type) {
	case xml.EndElement:
		return false
	case xml.ProcInst:
		return token.Target != "xml"
	case xml.CharData:
		return !outside
	}
	return true
}

// ReadReport is FailedNames of the report entry of the zip archive, an
// entry named exactly so: a regular file of at most 8 MiB of UTF-8.
func ReadReport(archive, entry string) ([]string, error) {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	// The last entry of the name, as the zip crate's name index keeps it.
	index := -1
	for i, f := range r.File {
		if f.Name == entry {
			index = i
		}
	}
	if index < 0 {
		return nil, fs.ErrNotExist
	}
	file := r.File[index]
	if mode := file.Mode(); mode.IsDir() || mode&fs.ModeSymlink != 0 || file.UncompressedSize64 > maxReportBytes {
		return nil, errors.New("the report is no file of at most 8 MiB")
	}
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxReportBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReportBytes || !utf8.Valid(data) {
		return nil, errors.New("the report is no UTF-8 text of at most 8 MiB")
	}
	return FailedNames(string(data))
}
