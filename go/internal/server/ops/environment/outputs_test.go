package environment

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuildOutputIsBoundedScopedAndProjectedWithoutLosingWarnings(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	var o Outputs
	o.Begin(workspace)
	o.Add(workspace, "[image] digest mismatch\n[step] provisioning")
	if got := o.Lines(workspace + "/."); !slices.Equal(got, []string{"[image] digest mismatch", "[step] provisioning"}) {
		t.Errorf("%q", got)
	}
	if got := o.Lines(filepath.Join(root, "other")); got == nil || len(got) != 0 {
		t.Errorf("%#v", got)
	}
	for i := range 205 {
		o.Add(workspace, fmt.Sprintf("step %d", i))
	}
	o.Add(workspace, strings.Repeat("é", 5000))
	lines := o.Lines(workspace)
	if len(lines) != 200 || lines[0] != "step 6" || utf8.RuneCountInString(lines[199]) != 4096 {
		t.Errorf("%d lines from %q, the last of %d characters", len(lines), lines[0], utf8.RuneCountInString(lines[199]))
	}
	o.Begin(workspace)
	if got := o.Lines(workspace); len(got) != 0 {
		t.Errorf("%q", got)
	}
}
