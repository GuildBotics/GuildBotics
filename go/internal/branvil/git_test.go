package branvil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGitInitBareHasNoBranches(t *testing.T) {
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	temp := t.TempDir()
	layout := Layout(filepath.Join(temp, "service"))
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	git := newGit(layout, program, 2, 10*time.Second)
	ctx := context.Background()
	dir := filepath.Join(temp, "acme", "demo.git")
	if err := git.initBare(ctx, dir, "main"); err != nil {
		t.Fatal(err)
	}
	tips, err := git.branchTips(ctx, dir)
	if err != nil || len(tips) != 0 {
		t.Fatalf("branch tips %v, %v", tips, err)
	}
	if hooks, err := git.runOK(ctx, dir, "config", "core.hooksPath"); err != nil || hooks != layout.Hooks() {
		t.Fatalf("hooks path %q, %v", hooks, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "hooks")); !os.IsNotExist(err) {
		t.Fatalf("the sample hooks remain: %v", err)
	}
}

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

func TestUnrelatedConflictInspectionKeepsMergesStrict(t *testing.T) {
	t.Parallel()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	layout := Layout(t.TempDir())
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	git := newGit(layout, program, 1, 10*time.Second)
	dir := layout.RepoDir("acme/demo")
	if err := git.initBare(t.Context(), dir, "main"); err != nil {
		t.Fatal(err)
	}
	commit := func(message string) string {
		t.Helper()
		out, err := git.runInput(t.Context(), dir, nil, strings.NewReader(message), "hash-object", "-w", "--stdin")
		if err != nil || !out.ok() {
			t.Fatalf("could not write blob: %v", err)
		}
		entry := "100644 blob " + strings.TrimSpace(out.text()) + "\ta.txt\n"
		out, err = git.runInput(t.Context(), dir, nil, strings.NewReader(entry), "mktree")
		if err != nil || !out.ok() {
			t.Fatalf("could not write tree: %v", err)
		}
		env := []string{"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@localhost", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@localhost"}
		out, err = git.runEnv(t.Context(), dir, env, "commit-tree", strings.TrimSpace(out.text()), "-m", message)
		if err != nil || !out.ok() {
			t.Fatalf("could not write commit: %v", err)
		}
		return strings.TrimSpace(out.text())
	}
	one, two := commit("one"), commit("two")
	if tree, _, err := git.mergeTree(t.Context(), dir, one, two, false); err != nil || tree != "" {
		t.Fatalf("strict merge produced a tree %q: %v", tree, err)
	}
	if _, files, err := git.mergeTree(t.Context(), dir, one, two, true); err != nil || !slices.Equal(files, []string{"a.txt"}) {
		t.Errorf("conflict preview: %v %v", files, err)
	}
}
