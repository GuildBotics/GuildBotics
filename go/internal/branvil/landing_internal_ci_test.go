package branvil

import (
	"slices"
	"testing"
)

func TestUnmetJobsExcludeSuccessAndServiceSkips(t *testing.T) {
	t.Parallel()
	required := []string{"failed", "running", "missing", "success", "paths", "post_merge", "cancelled", "skipped"}
	check := func(name, status, conclusion string) CICheck {
		c := CICheck{Name: name, Status: status}
		if conclusion != "" {
			c.Conclusion = &conclusion
		}
		return c
	}
	checks := []CICheck{
		check("failed", "completed", "failure"),
		check("running", "in_progress", ""),
		check("success", "completed", "success"),
		check("paths", "completed", "skipped"),
		check("post_merge", "completed", "skipped"),
		check("cancelled", "completed", "cancelled"),
		check("skipped", "completed", "skipped"),
		check("optional", "completed", "failure"),
	}
	checks[3].PathSkip = &PathSkip{Reason: SkipPaths, Paths: []string{}, Bases: []SelectionBase{}}
	checks[4].PathSkip = &PathSkip{Reason: SkipPostMerge, Paths: []string{}, Bases: []SelectionBase{}}
	for _, c := range []struct {
		repair bool
		want   []string
	}{
		{false, []string{"failed", "running", "missing", "cancelled", "skipped"}},
		{true, []string{"failed", "running", "missing", "paths", "post_merge", "cancelled", "skipped"}},
	} {
		if got := missingHeadChecks(required, checks, c.repair); !slices.Equal(got, c.want) {
			t.Errorf("repair %v: %v, want %v", c.repair, got, c.want)
		}
	}
	if got := missingHeadChecks(nil, checks, false); len(got) != 0 {
		t.Errorf("nothing required: %v", got)
	}
}
