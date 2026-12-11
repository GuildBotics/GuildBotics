package branvil

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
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

// pipelineAt commits text as the pipeline on parents.
func (g *ciGit) pipelineAt(text string, parents ...string) string {
	return g.commit(map[string]gitFile{PipelinePath: {content: text}}, parents...)
}

func (g *ciGit) branch(name, sha string) { g.run(nil, "", "update-ref", "refs/heads/"+name, sha) }

func jobsOf(t *testing.T, text string) PipelineState {
	t.Helper()
	p, why := parsePipeline(text)
	if p == nil {
		t.Fatal(why)
	}
	return PipelineState{State: PipelineJobs, Jobs: p.jobs}
}

func TestTheBaseDecidesPostMergeForItsJobsAndTheHeadForTheRest(t *testing.T) {
	t.Parallel()
	g := newCIGit(t)
	job := func(name string, postMerge bool) string {
		return fmt.Sprintf("[[jobs]]\nname='%s'\nimage='alpine'\ncommands=['true']\npost_merge=%v\n\n", name, postMerge)
	}
	base := g.pipelineAt(job("lint", false) + job("rel", true))
	// The head tries to skip the base's lint and run its rel.
	head := g.pipelineAt(job("lint", true)+job("rel", false)+job("new", true), base)
	invalid := g.pipelineAt("[[jobs]]\nname='broken'\n", head)
	at := func(sha string) SelectionBase { return SelectionBase{Pull: 1, Base: "main", BaseSHA: sha} }
	for _, c := range []struct {
		bases []SelectionBase
		want  []string
	}{
		{nil, []string{"lint", "new"}},
		{[]SelectionBase{at(base)}, []string{"new", "rel"}},
		{[]SelectionBase{at(base), at(invalid)}, []string{}},
		{[]SelectionBase{at("")}, []string{"lint", "new"}},
	} {
		got := must[[]string](t)(g.app.postMergeJobs(t.Context(), g.repo, head, c.bases))
		if !slices.Equal(got, c.want) {
			t.Errorf("%v: %v", c.bases, got)
		}
	}
	if got := must[[]string](t)(g.app.postMergeJobs(t.Context(), g.repo, invalid, []SelectionBase{at(base)})); len(got) != 0 {
		t.Errorf("an invalid head: %v", got)
	}
	pipeline := must[PipelineState](t)(ReadPipeline(t.Context(), g.app.git, g.dir, head))
	selection := must[*JobSelection](t)(g.app.SelectJobs(t.Context(), g.repo, head, &pipeline, false))
	if want := []string{"lint", "new"}; !slices.Equal(selection.PostMergeJobs, want) || !slices.Equal(selection.SkippedJobs, want) {
		t.Errorf("selection %+v", selection)
	}
	if all := must[*JobSelection](t)(g.app.SelectJobs(t.Context(), g.repo, head, &pipeline, true)); all != nil {
		t.Errorf("all jobs selected %+v", all)
	}
}

// inputsPipeline is lint with paths and test without.
func inputsPipeline(paths string) string {
	return "[[jobs]]\nname = 'lint'\nimage = 'alpine'\ncommands = ['true']\npaths = [" + paths + "]\n\n" +
		"[[jobs]]\nname = 'test'\nimage = 'alpine'\ncommands = ['true']\n"
}

func TestInputsDigestExactlyTheFilesMatchingPaths(t *testing.T) {
	t.Parallel()
	g := newCIGit(t)
	files := map[string]gitFile{"src/a.txt": {content: "a"}, "src/b.sh": {content: "b"}, "other.txt": {content: "o"}}
	base := g.commit(files)
	variant := func(change func(map[string]gitFile)) string {
		changed := map[string]gitFile{}
		for path, f := range files {
			changed[path] = f
		}
		change(changed)
		return g.commit(changed, base)
	}
	variants := []struct {
		change string
		sha    string
	}{
		{"other", variant(func(f map[string]gitFile) { f["other.txt"] = gitFile{content: "o2"} })},
		{"content", variant(func(f map[string]gitFile) { f["src/a.txt"] = gitFile{content: "a2"} })},
		{"mode", variant(func(f map[string]gitFile) { f["src/b.sh"] = gitFile{"100755", "b"} })},
		{"added", variant(func(f map[string]gitFile) { f["src/c.txt"] = gitFile{content: "c"} })},
		{"deleted", variant(func(f map[string]gitFile) { delete(f, "src/b.sh") })},
		{"renamed", variant(func(f map[string]gitFile) { f["src/d.txt"] = f["src/a.txt"]; delete(f, "src/a.txt") })},
	}
	pipeline := jobsOf(t, inputsPipeline("'src/**'"))
	inputs := func(sha string, pipeline *PipelineState) string {
		t.Helper()
		got := must[map[string]string](t)(g.app.JobInputs(t.Context(), g.repo, sha, pipeline))
		if len(got) != 1 {
			t.Errorf("only jobs with paths: %v", got)
		}
		return got["lint"]
	}
	rawDigest := func(sha, path string) string {
		empty := g.run(nil, "", "hash-object", "-t", "tree", "/dev/null")
		out, err := g.app.git.run(t.Context(), g.dir, "diff-tree", "-r", "-z", "--no-renames", "--raw", empty, sha, "--", ":(glob)"+path)
		if err != nil || !out.ok() || len(out.Stdout) == 0 {
			t.Fatalf("diff-tree: %v", err)
		}
		sum := sha256.Sum256(out.Stdout)
		return hex.EncodeToString(sum[:])
	}
	digest := inputs(base, &pipeline)
	if digest != rawDigest(base, "src/**") {
		t.Errorf("digest %s", digest)
	}
	seen := []string{digest}
	for _, v := range variants {
		other := inputs(v.sha, &pipeline)
		switch {
		case v.change == "other" && other != digest:
			t.Error("a file outside paths changed the digest")
		case v.change != "other" && slices.Contains(seen, other):
			t.Errorf("%s kept a digest", v.change)
		}
		seen = append(seen, other)
	}
	// The run's digests are kept while its pipeline is the same, and
	// computed again for another one.
	registration := Registration{Repo: g.repo.ID, RepoPath: g.repo.Path, SHA: base, Branch: "main", Pipeline: pipeline,
		Inputs: map[string]string{"lint": "kept"}}
	if err := g.app.Store.Write(func(w *store.Writer) error {
		_, err := Register(w, registration, 10, now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := inputs(base, &pipeline); got != "kept" {
		t.Errorf("kept digest %s", got)
	}
	narrower := jobsOf(t, inputsPipeline("'src/a.txt'"))
	if got := inputs(base, &narrower); got != rawDigest(base, "src/a.txt") {
		t.Errorf("narrower digest %s", got)
	}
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

const (
	orderT0 = "2026-11-14T00:00:00Z"
	orderT1 = "2026-11-14T00:00:10Z"
	orderT2 = "2026-11-14T00:00:30Z"
)

// orderPipeline has the jobs a, b, c and d.
func orderPipeline() PipelineState { return ciJobs("a", "b", "c", "d") }

// orderReg is main's registration of sha, admitting c, a, d, b.
func orderReg(repo *Repo, sha string, protected bool) Registration {
	return Registration{Order: []string{"c", "a", "d", "b"}, Inputs: map[string]string{}, Repo: repo.ID,
		RepoPath: repo.Path, SHA: sha, Branch: "main", Protected: protected, Pipeline: orderPipeline()}
}

func TestHistoryOrdersNewHeads(t *testing.T) {
	t.Parallel()
	g := newCIGit(t)
	ctx, pipeline := t.Context(), orderPipeline()
	if err := g.app.Store.Write(func(w *store.Writer) error { return w.Put(store.Repos, idKey(g.repo.ID), g.repo) }); err != nil {
		t.Fatal(err)
	}
	text := ""
	for _, j := range pipeline.Jobs {
		text += fmt.Sprintf("[[jobs]]\nname='%s'\nimage='alpine'\ncommands=['true']\n", j.Name)
	}
	h1 := g.pipelineAt(text)
	gap := g.commit(map[string]gitFile{PipelinePath: {content: text}, "no-run": {}}, h1)
	h2 := g.commit(map[string]gitFile{PipelinePath: {content: text}, "h2": {}}, gap)
	g.branch("main", h2)
	if got := g.app.AdmissionOrder(ctx, g.repo, h1, &pipeline); !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Errorf("no recorded ancestor: %v", got)
	}
	if err := g.app.Store.Write(func(w *store.Writer) error {
		if _, err := Register(w, orderReg(g.repo, h1, false), 10, orderT0); err != nil {
			return err
		}
		for _, end := range []struct{ conclusion, at string }{{"failure", orderT1}, {"success", orderT2}, {"success", orderT1}} {
			c, err := claim(w, "r", 60, orderT0)
			if err != nil {
				return err
			}
			if _, err := finish(w, c, end.conclusion, ci.ResultInfo{}, end.at); err != nil {
				return err
			}
		}
		_, err := BranchLeft(w, g.repo.ID, h1, "main", "next", orderT2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, sha := range []string{h2, gap} {
		if got := g.app.AdmissionOrder(ctx, g.repo, sha, &pipeline); !slices.Equal(got, []string{"c", "b", "d", "a"}) {
			t.Errorf("%s: %v", sha, got)
		}
	}
	// A new head above a protected failure puts it in B, after b on their
	// pipeline-order tie, rather than ahead of b.
	for _, protected := range []bool{true, false} {
		if err := g.app.Store.Write(func(w *store.Writer) error {
			run, err := GetRun(&w.Reader, g.repo.ID, h1)
			if err != nil {
				return err
			}
			run.CacheScope = map[bool]string{true: "protected", false: "branch:feature"}[protected]
			return PutRun(w, run)
		}); err != nil {
			t.Fatal(err)
		}
		want := map[bool][]string{true: {"b", "c", "d", "a"}, false: {"c", "b", "d", "a"}}[protected]
		if got := g.app.AdmissionOrder(ctx, g.repo, h2, &pipeline); !slices.Equal(got, want) {
			t.Errorf("protected=%v: %v", protected, got)
		}
	}
	g.app.ci.config.QueueMax = 4
	// The default-branch registration uses the very same order.
	register := func(sha string) {
		t.Helper()
		registration := must[Registration](t)(g.app.registration(ctx, g.repo, "main", sha))
		must[bool](t)(g.app.register(ctx, g.repo, sha, registration))
	}
	attempts := func(sha string) []Attempt {
		t.Helper()
		return must[[]Attempt](t)(read(g.app.Store, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, g.repo.ID, sha) }))
	}
	bySeq := func(sha string) []string {
		all := attempts(sha)
		slices.SortFunc(all, func(x, y Attempt) int { return compareUint(x.Seq, y.Seq) })
		names := []string{}
		for _, x := range all {
			names = append(names, x.Job.Name)
		}
		return names
	}
	unread := func(why string, f func()) {
		t.Helper()
		reads := g.app.ci.historyReads.Load()
		f()
		if g.app.ci.historyReads.Load() != reads {
			t.Error(why)
		}
	}
	register(h2)
	if got := bySeq(h2); !slices.Equal(got, []string{"c", "b", "d", "a"}) {
		t.Errorf("default registration: %v", got)
	}
	before := attempts(h2)
	unread("reconciliation reads history", func() { register(h2) })
	if !slices.EqualFunc(attempts(h2), before, func(x, y Attempt) bool { return x.ID == y.ID && x.Status == y.Status }) {
		t.Error("reconciliation changed the attempts")
	}
	if err := g.app.Store.Write(func(w *store.Writer) error {
		_, err := Register(w, orderReg(g.repo, gap, false), 4, orderT2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	unread("Git history is read for runs without room", func() { g.app.admitWaiting(ctx) })
	// Reconciliation still registers the waiting run, but leaves admission
	// history to admitWaiting once there is capacity.
	unread("reconciliation of a waiting run reads history", func() {
		register(gap)
		register(gap)
	})
	run := must[*Run](t)(read(g.app.Store, func(r *store.Reader) (*Run, error) { return GetRun(r, g.repo.ID, gap) }))
	if !run.Waiting || run.CacheScope != "protected" || len(attempts(gap)) != 0 {
		t.Errorf("registration does not update the waiting run: %+v", run)
	}
	running := attempts(h2)
	if err := g.app.Store.Write(func(w *store.Writer) error {
		for _, x := range running {
			if _, err := Cancel(w, x.ID, "test", orderT2); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	g.app.admitWaiting(ctx)
	if got := bySeq(gap); !slices.Equal(got, []string{"c", "b", "d", "a"}) {
		t.Errorf("admitted: %v", got)
	}
	if g.app.JobHistory(ctx, g.repo, "missing-commit") != nil || len(g.app.AdmissionOrder(ctx, g.repo, "missing-commit", &pipeline)) != 0 {
		t.Error("a missing commit has a history")
	}
}

func TestClassificationCoversAllResultsAndProtectedFailures(t *testing.T) {
	t.Parallel()
	repo := &Repo{ID: "repo_1", Path: "acme/demo"}
	ciStore(t, func(w *store.Writer) error {
		if _, err := Register(w, orderReg(repo, "sha", false), 10, orderT0); err != nil {
			return err
		}
		a := must[[]Attempt](t)(AttemptsOf(&w.Reader, repo.ID, "sha"))[0]
		if historyGroup(false, &a) != 1 {
			t.Error("a queued attempt")
		}
		a.Status = "completed"
		for _, c := range []struct {
			result string
			group  int
		}{{"success", 2}, {"failure", 0}, {"timed_out", 0}, {"startup_failure", 0}, {"cancelled", 0}, {"skipped", 1}} {
			a.Conclusion = &c.result
			protectedGroup := map[bool]int{true: 2, false: 1}[c.result == "success"]
			if historyGroup(false, &a) != c.group || historyGroup(true, &a) != protectedGroup {
				t.Errorf("%s: %d %d", c.result, historyGroup(false, &a), historyGroup(true, &a))
			}
			a.Superseded = true
			if historyGroup(false, &a) != 1 {
				t.Errorf("superseded %s", c.result)
			}
			a.Superseded = false
		}
		a.Conclusion = ptr("failure")
		h := &JobHistory{Took: map[string]uint64{"a": 2, "b": 2}}
		jobs := orderPipeline().Jobs
		order := func(want []string, why string) {
			if got := h.order(jobs); !slices.Equal(got, want) {
				t.Errorf("%s: %v", why, got)
			}
		}
		order([]string{"a", "b", "c", "d"}, "equal estimates and unknowns are stable without a previous run")
		a.Job.Name = "d"
		h.previous = &previousRun{false, []Attempt{a}}
		order([]string{"d", "a", "b", "c"}, "new jobs are B, behind a failure")
		h.previous = &previousRun{true, []Attempt{a}}
		order([]string{"a", "b", "c", "d"}, "protected failures are B")
		a.Conclusion, a.ReusedFrom = ptr("success"), ptr("source")
		h.previous = &previousRun{false, []Attempt{a}}
		order([]string{"a", "b", "c", "d"}, "reused success is C")
		a.PathSkip = &PathSkip{Reason: SkipPaths, Paths: []string{}, Bases: []SelectionBase{}}
		if historyGroup(false, &a) != 1 {
			t.Error("a skip")
		}
		return nil
	})
}
