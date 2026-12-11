package ci

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReleasePointsAreWholeLinesOfTheOutputHoweverItArrives(t *testing.T) {
	var points ReleasePoints
	for _, piece := range []string{
		"build\n::release-",
		"point:: storage 47 \xe2\x86",
		"\x92 48 \r\n  ::release-point::indented\n",
		"say ::release-point::inside\n",
	} {
		points.Read([]byte(piece))
	}
	points.Read([]byte(ReleasePointMarker + strings.Repeat("x", maxLine*2)))
	points.Read([]byte("\n::release-point::last line"))
	found := points.Finish()
	if len(found) != 3 || found[0] != "storage 47 → 48" || utf8.RuneCountInString(found[1]) != MaxReleasePointChars ||
		found[2] != "last line" {
		t.Fatalf("found %q", found)
	}
	var many ReleasePoints
	many.Read([]byte(strings.Repeat(ReleasePointMarker+"x\n", MaxReleasePoints+5)))
	if got := len(many.Finish()); got != MaxReleasePoints {
		t.Fatalf("%d release points, want %d", got, MaxReleasePoints)
	}
}
