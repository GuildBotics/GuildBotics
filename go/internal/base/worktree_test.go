package base

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// worktreeGit is Git as an entry would give it: found on PATH, with only
// the variables the test chooses.
func worktreeGit(t *testing.T, env ...string) IsolatedGit {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	return IsolatedGit{Program: program, Env: append([]string{"PATH=" + os.Getenv("PATH")}, env...)}
}

// fixtureGit runs Git in dir as the fixtures need it: apart from the
// machine's configuration.
func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderrText(err))
	}
	return string(out)
}

func stderrText(err error) string {
	if exit, ok := err.(*exec.ExitError); ok {
		return string(exit.Stderr)
	}
	return ""
}

func writeTestFiles(t *testing.T, root string, files ...string) {
	t.Helper()
	for i := 0; i+1 < len(files); i += 2 {
		writeTestFile(t, filepath.Join(root, files[i]), files[i+1])
	}
}

func listed(t *testing.T, git IsolatedGit, root string, excluded ...string) WorktreeManifest {
	t.Helper()
	manifest, err := ListWorktree(git, root, excluded)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestAPlainDirectoryKeepsEmptyParentsAndLeavesOutMounts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, dir := range []string{"empty", "child/.GIT", ".guildbotics", "mount/sub"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o777); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFiles(t, root, "child/file", "data", "child/.GIT/config", "data", ".guildbotics/private", "data",
		"mount/sub/file", "data")
	manifest := listed(t, worktreeGit(t), root, "mount")
	if manifest.Repository || !slices.Equal(manifest.Directories, []string{"child", "empty"}) ||
		!slices.Equal(manifest.Files, []string{"child/file"}) {
		t.Fatalf("listed %+v", manifest)
	}
	wire, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var decoded WorktreeManifest
	if err := DecodeJSON(wire, &decoded); err != nil || !slices.Equal(decoded.Files, manifest.Files) {
		t.Fatalf("decoded %s as %+v, %v", wire, decoded, err)
	}
}

func TestAnInvalidRepositoryIsAnErrorInsteadOfAnUnfilteredCopy(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	if err := os.Mkdir(filepath.Join(directory, ".git"), 0o777); err != nil {
		t.Fatal(err)
	}
	gitfile := t.TempDir()
	writeTestFile(t, filepath.Join(gitfile, ".git"), "gitdir: "+filepath.Join(gitfile, "nowhere")+"\n")
	for _, root := range []string{directory, gitfile} {
		if _, err := ListWorktree(worktreeGit(t), root, nil); err == nil || !strings.Contains(err.Error(), "git ls-files") {
			t.Errorf("%s listed with %v", root, err)
		}
	}
}

func TestARepositorySelectsTrackedAndUnignoredFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	writeTestFiles(t, root, ".gitignore", "target/\n*.pyc\n", "a.txt", "a", "target/kept", "k",
		"target/ignored", "i", "src/b.py", "b", "src/b.pyc", "c", "sub/.GIT/hooks/h", "x", ".guildbotics/private", "x")
	fixtureGit(t, root, "add", "-f", "--", ".gitignore", "a.txt", "target/kept")
	manifest := listed(t, worktreeGit(t), root)
	if want := []string{".gitignore", "a.txt", "src/b.py", "target/kept"}; !manifest.Repository ||
		!slices.Equal(manifest.Files, want) {
		t.Fatalf("listed %+v, want files %q", manifest, want)
	}
}

func TestALinkedWorktreeSelectsLikeARepositoryDirectory(t *testing.T) {
	t.Parallel()
	temporary := t.TempDir()
	base, linked := filepath.Join(temporary, "base"), filepath.Join(temporary, "linked")
	if err := os.Mkdir(base, 0o777); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, base, "init", "-q")
	writeTestFiles(t, base, ".gitignore", "target/\n", "a.txt", "a")
	fixtureGit(t, base, "add", ".")
	fixtureGit(t, base, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-q", "-m", "fixture")
	fixtureGit(t, base, "worktree", "add", "-q", "-b", "linked", linked)
	for _, root := range []string{base, linked} {
		writeTestFiles(t, root, "target/built", "b", "new.txt", "n")
	}
	git := worktreeGit(t)
	directory, gitfile := listed(t, git, base), listed(t, git, linked)
	if !gitfile.Repository || !slices.Equal(gitfile.Files, []string{".gitignore", "a.txt", "new.txt"}) ||
		!slices.Equal(gitfile.Files, directory.Files) || !slices.Equal(gitfile.Directories, directory.Directories) {
		t.Fatalf("the linked worktree listed %+v, its repository %+v", gitfile, directory)
	}
}

func TestTrackedFilesKeepTheirOnDiskSpelling(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ indexed, onDisk string }{
		{"README.md", "Readme.md"},
		{"Src/b.py", "src/b.py"},
		{"が.txt", "が.txt"},
		{"ぶ/c.txt", "ぶ/c.txt"},
	} {
		root := t.TempDir()
		fixtureGit(t, root, "init", "-q")
		fixtureGit(t, root, "config", "core.ignorecase", "true")
		fixtureGit(t, root, "config", "core.precomposeunicode", "false")
		ignores := "*.md\n*.txt\n"
		if dir, _, nested := strings.Cut(c.onDisk, "/"); nested {
			ignores = dir + "/\n*.txt\n"
		}
		writeTestFiles(t, root, ".gitignore", ignores, c.onDisk, "kept", "ignored.txt", "out")
		oid := strings.TrimSpace(fixtureGit(t, root, "hash-object", "-w", "--", c.onDisk))
		fixtureGit(t, root, "update-index", "--add", "--cacheinfo", "100644,"+oid+","+c.indexed)
		if got := listed(t, worktreeGit(t), root).Files; !slices.Equal(got, []string{".gitignore", c.onDisk}) {
			t.Errorf("%s indexed as %s listed %q", c.onDisk, c.indexed, got)
		}
	}
}

func TestSelectionIgnoresUserSystemAndInheritedConfiguration(t *testing.T) {
	t.Parallel()
	temp := t.TempDir()
	root := filepath.Join(temp, "repo")
	writeTestFiles(t, root, ".gitignore", "repo-ignored\n", "repo-ignored", "r", "tracked", "t",
		"user-ignored", "u", "system-ignored", "s", "injected", "i")
	fixtureGit(t, root, "init", "-q")
	at := func(name string) string { return filepath.Join(temp, name) }
	// Another index, which tracks what the repository's ignores.
	fixtureGit(t, root, "add", "-f", "--", "repo-ignored")
	if err := os.Rename(filepath.Join(root, ".git", "index"), at("other-index")); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", "--", "tracked")
	writeTestFiles(t, temp, "user-excludes", "user-ignored\n", "system-excludes", "system-ignored\n",
		"injected-excludes", "injected\n", "xdg/git/ignore", "user-ignored\n",
		"user.gitconfig", "[core]\nexcludesFile = "+at("user-excludes")+"\n",
		"system.gitconfig", "[core]\nexcludesFile = "+at("system-excludes")+"\n")
	// What the entry's own environment may hold: none of it selects.
	git := worktreeGit(t, "HOME="+temp, "XDG_CONFIG_HOME="+at("xdg"),
		"GIT_CONFIG_GLOBAL="+at("user.gitconfig"), "GIT_CONFIG_SYSTEM="+at("system.gitconfig"),
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.excludesFile", "GIT_CONFIG_VALUE_0="+at("injected-excludes"),
		"GIT_DIR="+at("elsewhere"), "GIT_WORK_TREE="+at("elsewhere"), "GIT_INDEX_FILE="+at("other-index"))
	want := []string{".gitignore", "injected", "system-ignored", "tracked", "user-ignored"}
	if got := listed(t, git, root).Files; !slices.Equal(got, want) {
		t.Fatalf("listed %q, want %q", got, want)
	}
}
