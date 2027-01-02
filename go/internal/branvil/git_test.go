package branvil

import (
	"reflect"
	"testing"
)

func TestBranchNames(t *testing.T) {
	for name, want := range map[string]bool{
		"main": true, "ticket/3": true,
		"a..b": false, "-x": false, "a b": false, "x.lock": false, "a/.hidden": false, "": false,
	} {
		if validBranch(name) != want {
			t.Errorf("validBranch(%q) != %v", name, want)
		}
	}
}

func TestNumstatHandlesRenamesAndBinaries(t *testing.T) {
	raw := []byte("1\t2\ta.txt\x00-\t-\tbin.png\x000\t0\t\x00old.txt\x00new.txt\x00")
	want := []numstat{{added: 1, deleted: 2}, {binary: true}, {}}
	if got := parseNumstat(raw); !reflect.DeepEqual(got, want) {
		t.Fatalf("numstat %+v", got)
	}
	files := parseNameStatus([]byte("M\x00a.txt\x00A\x00bin.png\x00R100\x00old.txt\x00new.txt\x00"))
	if len(files) != 3 {
		t.Fatalf("files %+v", files)
	}
	renamed := files[2]
	if renamed.Status != "renamed" || renamed.PreviousPath == nil || *renamed.PreviousPath != "old.txt" || renamed.Path != "new.txt" {
		t.Fatalf("rename %+v", renamed)
	}
}

func TestHunksStartAtTheFirstAtLine(t *testing.T) {
	chunk := "diff --git a/x b/x\nindex 1..2\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n"
	if got := hunksOf(chunk); got != "@@ -1 +1 @@\n-a\n+b\n" {
		t.Fatalf("hunks %q", got)
	}
	if got := hunksOf("diff --git a/x b/x\nrename from x\n"); got != "" {
		t.Fatalf("hunks %q", got)
	}
}
