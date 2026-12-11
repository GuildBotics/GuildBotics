package branvil

import (
	"slices"
	"strings"
	"testing"
)

func TestRanksStayOrderedUnderRepeatedInserts(t *testing.T) {
	t.Parallel()
	ranks := []string{rankBetween("", "")}
	// Insert at the front, the back, and repeatedly between the first two.
	for i := range 300 {
		switch i % 3 {
		case 0:
			ranks = slices.Insert(ranks, 0, rankBetween("", ranks[0]))
		case 1:
			ranks = append(ranks, rankBetween(ranks[len(ranks)-1], ""))
		default:
			ranks = slices.Insert(ranks, 1, rankBetween(ranks[0], ranks[1]))
		}
		if !slices.IsSorted(ranks) || len(slices.Compact(slices.Clone(ranks))) != len(ranks) {
			t.Fatalf("order broke at insert %d: %v", i, ranks)
		}
	}
	for _, r := range ranks {
		if !strings.HasPrefix(r, "0|") || strings.HasSuffix(r, "0") {
			t.Errorf("rank %q", r)
		}
	}
}
