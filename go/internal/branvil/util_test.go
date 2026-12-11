package branvil

import (
	"strings"
	"testing"
)

func TestNamesFollowTheContract(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"demo": true, "a.b-c_d": true, "": false, ".": false, "..": false, "demo.git": false,
		"-": false, "demo.GIT": false, "a b": false, strings.Repeat("x", 65): false,
	} {
		if validName(name) != want {
			t.Errorf("validName(%q) is not %v", name, want)
		}
	}
	for path, want := range map[string]bool{
		"acme/demo": true, "acme/team/demo": false, "demo": false, "acme//demo": false, "acme/../demo": false,
	} {
		if (validatePath(path) == nil) != want {
			t.Errorf("validatePath(%q) is not %v", path, want)
		}
	}
}

func TestTimesAreNormalized(t *testing.T) {
	t.Parallel()
	if got, err := parseTime("2026-10-14T19:41:20+09:00"); err != nil || got != "2026-10-14T10:41:20.000Z" {
		t.Errorf("parsed %q, %v", got, err)
	}
	if _, err := parseTime("yesterday"); err == nil {
		t.Error("yesterday parsed")
	}
}
