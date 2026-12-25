package cifile

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func failedNames(report string) ([]string, error) {
	cases, err := Cases(report)
	return FailedNames(cases), err
}

func TestReadsOnlyFailingCasesAndPreservesTheJUnitName(t *testing.T) {
	t.Parallel()
	report := `<testsuites><testsuite name="nextest">
            <testcase classname="crate::suite" name="server::works"/>
            <testcase classname="crate::suite" name="server::skipped"><skipped/></testcase>
            <testcase classname="crate::suite" name="server::failed[1] &amp; retries">
                <failure message="assertion failed"/>
            </testcase>
            <testcase name="server::failed[1] &amp; retries"><failure/></testcase>
            <testcase name="server::errored"><error/></testcase>
            <testcase name=""><failure/></testcase>
        </testsuite></testsuites>`
	for _, c := range []struct {
		report string
		names  []string
	}{
		{report, []string{"server::errored", "server::failed[1] & retries"}},
		{`<testsuite><testcase name="単独"><failure/></testcase></testsuite>`, []string{"単独"}},
	} {
		if names, err := failedNames(c.report); err != nil || !slices.Equal(names, c.names) {
			t.Errorf("FailedNames(%q) = %q, %v; want %q", c.report, names, err, c.names)
		}
	}
	for _, unreadable := range []string{
		"<testsuite><testcase>",
		`<!DOCTYPE testsuite [<!ENTITY x "expanded">]>
                            <testsuite><testcase name="&x;"><failure/></testcase></testsuite>`,
	} {
		if names, err := failedNames(unreadable); err == nil {
			t.Errorf("FailedNames(%q) = %q, want an error", unreadable, names)
		}
	}
}

func TestCapsTheNumberOfDistinctFailedNamesPerReport(t *testing.T) {
	t.Parallel()
	var report strings.Builder
	report.WriteString("<testsuite>")
	for i := range maxFailuresPerReport + 1 {
		fmt.Fprintf(&report, `<testcase name="case%d"><failure/></testcase>`, i)
	}
	report.WriteString("</testsuite>")
	names, err := failedNames(report.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != maxFailuresPerReport || slices.Contains(names, fmt.Sprintf("case%d", maxFailuresPerReport)) {
		t.Errorf("%d names, the last case among them: %v", len(names), slices.Contains(names, "case256"))
	}
}

// A report is read as roxmltree reads it: a leading byte order mark is
// skipped, and the limit counts nodes as roxmltree does; of a zip's entries
// of one name, the last is the report.
func TestAReportIsReadAsTheRustServiceReadIt(t *testing.T) {
	failing := `<testsuite><testcase name="a"><failure/></testcase></testsuite>`
	if names, err := failedNames("\uFEFF" + failing); err != nil || !slices.Equal(names, []string{"a"}) {
		t.Errorf("with a byte order mark: %q, %v", names, err)
	}
	// The root, 130,000 empty cases and one failing case with its failure:
	// 130,003 nodes, far more than 250,000 tokens with their ends.
	many := "<testsuite>" + strings.Repeat(`<testcase name="c"/>`, 130_000) + `<testcase name="a"><failure/></testcase></testsuite>`
	if names, err := failedNames(many); err != nil || !slices.Equal(names, []string{"a"}) {
		t.Errorf("130,003 nodes: %q, %v", names, err)
	}
	// The document, the root and the cases make 250,000 nodes; the XML
	// declaration and the whitespace outside the root are none.
	limit := "<?xml version=\"1.0\"?>\n<testsuite>" + strings.Repeat("<testcase/>", 249_998) + "</testsuite>\n"
	if _, err := Cases(limit); err != nil {
		t.Errorf("250,000 nodes: %v", err)
	}
	if _, err := Cases("<testsuite>" + strings.Repeat("<testcase/>", 249_999) + "</testsuite>"); err == nil {
		t.Error("250,001 nodes were read")
	}
	archive := filepath.Join(t.TempDir(), "report.zip")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(out)
	for _, body := range []string{"<testsuite/>", failing} {
		w, err := z.Create("report.xml")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(z.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	if cases, err := ReadReport(archive, "report.xml"); err != nil || !slices.Equal(FailedNames(cases), []string{"a"}) {
		t.Errorf("of two entries: %v, %v", cases, err)
	}
}
