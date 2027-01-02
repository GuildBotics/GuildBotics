package branvil

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ciGit is a bare repository acme/demo (repo_1) of an App, written to
// without a work tree.
type ciGit struct {
	t    *testing.T
	app  *App
	repo *Repo
	dir  string
}

func newCIGit(t *testing.T) *ciGit {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	a := NewApp(&Config{ConfigFile: defaultConfigFile(), DataDir: t.TempDir()}, "http://127.0.0.1:7878", openStore(t), &MemoryVault{}, program)
	if err := a.Layout.Create(); err != nil {
		t.Fatal(err)
	}
	repo := &Repo{ID: "repo_1", Path: "acme/demo", Workspace: "ws_1", DefaultBranch: "main", ProtectedBranches: []string{},
		RequiredApprovals: 1, ReviewRounds: 3, Labels: []string{}, Revision: 1}
	g := &ciGit{t: t, app: a, repo: repo, dir: a.Layout.RepoDir(repo.Path)}
	if err := a.git.initBare(t.Context(), g.dir, "main"); err != nil {
		t.Fatal(err)
	}
	return g
}

// run runs git on the repository and gives its trimmed output.
func (g *ciGit) run(env []string, input string, args ...string) string {
	g.t.Helper()
	out, err := g.app.git.runInput(g.t.Context(), g.dir, env, strings.NewReader(input), args...)
	if err != nil || !out.ok() {
		g.t.Fatalf("git %v: %v %s", args, err, out.Stderr)
	}
	return strings.TrimSpace(out.text())
}

// gitFile is a file of a commit: its mode (100644 when empty) and content.
type gitFile struct{ mode, content string }

// commit writes a commit of files with parents and gives its sha.
func (g *ciGit) commit(files map[string]gitFile, parents ...string) string {
	g.t.Helper()
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(g.t.TempDir(), "index")}
	g.run(index, "", "read-tree", "--empty")
	for _, path := range slices.Sorted(func(yield func(string) bool) {
		for path := range files {
			if !yield(path) {
				return
			}
		}
	}) {
		f := files[path]
		mode := f.mode
		if mode == "" {
			mode = "100644"
		}
		blob := g.run(nil, f.content, "hash-object", "-w", "--stdin")
		g.run(index, "", "update-index", "--add", "--cacheinfo", mode+","+blob+","+path)
	}
	tree := g.run(index, "", "write-tree")
	args := []string{"commit-tree", tree, "-m", "commit"}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	env := []string{"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@localhost",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@localhost"}
	return g.run(env, "", args...)
}

func jobsOf(t *testing.T, text string) PipelineState {
	t.Helper()
	p, why := parsePipeline(text)
	if p == nil {
		t.Fatal(why)
	}
	return PipelineState{State: PipelineJobs, Jobs: p.jobs}
}

// inputsPipeline is lint with paths and test without.
func inputsPipeline(paths string) string {
	return "[[jobs]]\nname = 'lint'\nimage = 'alpine'\ncommands = ['true']\npaths = [" + paths + "]\n\n" +
		"[[jobs]]\nname = 'test'\nimage = 'alpine'\ncommands = ['true']\n"
}

func TestPathsWithoutAMergeBaseRunEveryJob(t *testing.T) {
	t.Parallel()
	g := newCIGit(t)
	base, head := g.commit(nil), g.commit(map[string]gitFile{"unrelated": {}})
	jobs := jobsOf(t, "[[jobs]]\nname='test'\nimage='alpine'\ncommands=['true']\npaths=['src/**']").Jobs
	for _, baseSHA := range []string{base, ""} {
		selection := must[*JobSelection](t)(g.app.selectBases(t.Context(), g.repo, head, jobs,
			[]SelectionBase{{Pull: 1, Base: "main", BaseSHA: baseSHA}}, []string{}))
		if len(selection.SkippedJobs) != 0 || selection.Bases[0].MergeBase != nil {
			t.Errorf("%q: %+v", baseSHA, selection)
		}
	}
}
