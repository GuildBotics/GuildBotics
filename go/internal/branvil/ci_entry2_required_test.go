package branvil_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	bt "guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/runner/ci"
)

// Required checks and the merge gate through the service, its Git and a
// scripted runner.

const ciPipelineFile = ".guildbotics-ci.toml"

// numberOf is the pull request number of p.
func numberOf(p bt.J) uint64 { return uint64(p.N("number")) }

// requiredNames are the names pull request n requires.
func requiredNames(w *bt.World, n uint64) []string {
	return prStrings(w.Checks(n).At("required_names"))
}

// wantRequired requires pull request n to require exactly names.
func wantRequired(t *testing.T, w *bt.World, n uint64, names ...string) {
	t.Helper()
	if got := requiredNames(w, n); !slices.Equal(got, names) {
		t.Errorf("!%d requires %v, not %v", n, got, names)
	}
}

// mergeAt asks the owner to merge pull request path at head onto base.
func mergeAt(w *bt.World, path string, head, base any) (int, bt.J) {
	w.T.Helper()
	status, v := w.Post(path+"/merge", w.Owner, map[string]any{"expected_head": head, "expected_base": base})
	return status, bt.J{V: v}
}

func TestAnApprovalDoesNotCarryAHeadOverABaseThatBrokeLater(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "broken-runner")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test")}}, runner)
	w.PushChange("target", "target.txt", "1\n")
	head := w.PushChange("behind", "behind.txt", "1\n")
	n := numberOf(w.PullWith(map[string]any{"head": "behind", "base": "target", "title": "Behind"}))
	at := w.PullPath(n)
	runner.Drain("success")
	approve(w, at, w.Owner, head)
	broken := w.PushChange("target", ciPipelineFile, "not toml")

	wantRequired(t, w, n, "pipeline")
	if status, v := mergeAt(w, at, head, broken); status != 409 {
		t.Errorf("merge: %d %v", status, v)
	}
}

// A removal stays the head's own after the base moves on, and what the
// merge would leave decides: a clean merge into an invalid file does not
// land.
func TestTheMergeResultDecidesWhatAHeadRemoves(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "merge-runner")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test", "web")}}, runner)

	// The head drops `web`, then main moves on without touching the pipeline.
	dropped := w.PushChange("drop-web", ciPipelineFile, bt.RequiredPipeline("test"))
	n := numberOf(w.OpenPull("drop-web", []any{}))
	runner.Drain("success")
	wantRequired(t, w, n, "test")
	at := w.PullPath(n)
	tip := w.Land("later", []bt.File{{Path: "later.txt", Content: "1\n"}}, runner)
	runner.Drain("success")
	wantRequired(t, w, n, "test")
	if status, v := mergeAt(w, at, dropped, tip); status != 200 {
		t.Fatalf("merge: %d %v", status, v)
	}

	// Two heads each add job `dup` at opposite ends of the file: each is
	// valid and they merge cleanly, into a file that defines it twice.
	w.SyncMain()
	job := bt.RequiredPipeline("dup")
	current, err := os.ReadFile(filepath.Join(w.Work, ciPipelineFile))
	if err != nil {
		t.Fatal(err)
	}
	w.Git("checkout", "-q", "-b", "prepends")
	prepends := w.PushChange("prepends", ciPipelineFile, job+string(current))
	first := w.OpenPull("prepends", []any{})
	w.SyncMain()
	w.Land("appends", []bt.File{{Path: ciPipelineFile, Content: string(current) + job}}, runner)
	n = numberOf(first)
	pipeline := bt.Check(t, w.Checks(n), "pipeline")
	if pipeline.S("conclusion") != "failure" || !strings.Contains(pipeline.S("details"), "Merging this head would leave an invalid") {
		t.Errorf("pipeline check: %v", pipeline)
	}
	mainTip := w.OK(w.RepoPath()+"/branches/main", w.Mira).S("sha")
	if status, v := mergeAt(w, w.PullPath(n), prepends, mainTip); status != 409 {
		t.Errorf("merge: %d %v", status, v)
	}
}

// A head without a pipeline can still produce an invalid one by merging:
// here the base renamed the file the head edits.
func TestAHeadWithoutAPipelineCannotLandAnInvalidMerge(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	draft := bt.RequiredPipeline("test")
	w.Land("draft", []bt.File{{Path: "ci-draft.toml", Content: draft}}, nil)
	head := w.PushChange("edit-draft", "ci-draft.toml", draft+"not toml\n")
	w.SyncMain()
	w.Git("checkout", "-q", "-b", "renamed")
	w.Git("mv", "ci-draft.toml", ciPipelineFile)
	base := w.PushChange("renamed", "after.txt", "1\n")
	n := numberOf(w.PullWith(map[string]any{"head": "edit-draft", "base": "renamed", "title": "Edit the draft"}))
	v := w.Checks(n)
	if got := prStrings(v.At("required_names")); !slices.Equal(got, []string{"test", "pipeline"}) {
		t.Errorf("required %v: %v", got, v)
	}
	if details := bt.Check(t, v, "pipeline").S("details"); !strings.Contains(details, "Merging this head would leave an invalid") {
		t.Errorf("pipeline check: %v", v)
	}
	if status, v := mergeAt(w, w.PullPath(n), head, base); status != 409 {
		t.Errorf("merge: %d %v", status, v)
	}
}

// Each base decides: a collecting branch that drops a job leaves what main
// requires alone, and no head changes the list by editing its own file.
func TestEachBaseDecidesWhatItsPullRequestsRequire(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	openInto := func(head, base string) uint64 {
		return numberOf(w.PullWith(map[string]any{"head": head, "base": base, "title": head, "body": "body", "tickets": []any{}}))
	}
	runner := bt.NewRunner(w, "base-runner")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test", "web")}}, runner)

	// A collecting branch drops `web`: its children no longer need it.
	w.PushChange("collect", ciPipelineFile, bt.RequiredPipeline("test"))
	w.PushChange("child", "child.txt", "child\n")
	wantRequired(t, w, openInto("child", "collect"), "test")
	// Its own pull request into main still answers to main.
	wantRequired(t, w, openInto("collect", "main"), "test")

	// A pull request into main is unaffected by the collecting branch.
	w.SyncMain()
	w.PushChange("plain", "plain.txt", "plain\n")
	wantRequired(t, w, openInto("plain", "main"), "test", "web")

	// Unmarking a job drops it just as deleting it does.
	w.SyncMain()
	w.PushChange("unmarked", ciPipelineFile, bt.MarkRequired(bt.Pipeline("test", "web"), "test"))
	wantRequired(t, w, openInto("unmarked", "main"), "test")

	// What a head marks for itself adds nothing until it is in the base.
	w.SyncMain()
	w.PushChange("added", ciPipelineFile, bt.RequiredPipeline("test", "web", "more"))
	wantRequired(t, w, openInto("added", "main"), "test", "web")
}

func TestAMergeNeedsSuccessOnTheExactHeadAndRefusesAMovedBase(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	runner := bt.NewRunner(w, "runner1")
	w.Land("setup", []bt.File{{Path: ciPipelineFile, Content: bt.RequiredPipeline("test")}}, nil)
	runner.Drain("success")
	w.SyncMain()
	s1 := w.PushChange("feature", "f.txt", "1\n")
	p := w.OpenPull("feature", []any{})
	at := w.PullPath(numberOf(p))
	runner.Drain("success")
	// A new head: the old success does not carry over.
	s2 := w.PushChange("feature", "f.txt", "2\n")
	status, v := mergeAt(w, at, s2, p.S("base_sha"))
	if status != 409 || v.S("error", "code") != "not_mergeable" || !strings.Contains(v.S("error", "message"), "head_checks") {
		t.Errorf("merge a new head: %d %v", status, v)
	}
	if s1 == s2 {
		t.Fatal("the head did not move")
	}
	w.Want(200, "PATCH", at, w.Owner, map[string]any{"draft": true})
	runner.Drain("success")
	// While this pull is a draft, another pull can take the queue's front
	// and move the base after the caller read it.
	oldBase := p.S("base_sha")
	w.Land("other", []bt.File{{Path: "o.txt", Content: "o\n"}}, runner)
	w.Want(200, "PATCH", at, w.Owner, map[string]any{"draft": false})
	runner.Drain("success")
	status, v = mergeAt(w, at, s2, oldBase)
	if status != 409 || v.S("error", "code") != "base_moved" {
		t.Errorf("merge onto a moved base: %d %v", status, v)
	}
	if w.OK(at, w.Mira).B("merged") {
		t.Error("merged")
	}
}

func TestTheOwnerAloneMayOpenTheNetworkOfJobs(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	repo := w.OK(w.RepoPath(), w.Mira)
	body := map[string]any{"revision": repo.At("revision").V, "ci_network": true}
	w.Want(403, "PATCH", w.RepoPath(), w.Mira, body)
	if v := w.Want(200, "PATCH", w.RepoPath(), w.Owner, body); !v.B("ci_network") {
		t.Errorf("ci_network: %v", v)
	}
}

func pushWindowsPipeline(w *bt.World) {
	w.PushChange("windows", ciPipelineFile, bt.Pipeline("test")+"os = 'windows'\n")
}

// windowsNetworkJob queues the job of pushWindowsPipeline, with the network.
func windowsNetworkJob(t *testing.T, w *bt.World) (*bt.Runner, uint64, ci.RunnerReport) {
	t.Helper()
	r := bt.NewRunner(w, "win-ci")
	repo := w.OK(w.RepoPath(), w.Mira)
	w.Want(200, "PATCH", w.RepoPath(), w.Owner, map[string]any{"revision": repo.At("revision").V, "ci_network": true})
	n := numberOf(w.OpenPull("windows", []any{}))
	bt.Eventually(t, "Windows job is queued", func() bool {
		checks := w.Checks(n).Items("checks")
		return len(checks) == 1 && checks[0].S("status") == "queued"
	})
	report := bt.RunnerReport()
	report.Architecture = "amd64"
	report.Images[0].Architecture = report.Architecture
	report.Images[0].OS = ci.Windows
	return r, n, report
}

func TestWindowsClaimWaitsForVerifiedIsolation(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, nil)
	pushWindowsPipeline(w)
	r, _, report := windowsNetworkJob(t, w)
	if got := r.ClaimWith(report); got != nil {
		t.Fatalf("unprotected runner received a network job: %v", got)
	}
	report.Images[0].PublicNetwork = true
	if got := r.ClaimWith(report); got == nil || !got.B("network") {
		t.Fatalf("protected runner did not receive the network job: %v", got)
	}
}

func TestWindowsNetworkFailureReportsIsolationDiagnostic(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 2}) })
	pushWindowsPipeline(w)
	w.OnTestClock(t, func(t *testing.T, w *bt.World) {
		r, n, report := windowsNetworkJob(t, w)
		report.NativeDetail = &ci.NativeDetail{OS: ci.Windows, Detail: "dedicated NAT is missing"}
		// Another ready runner lacks the image, as the Hub's own does.
		other, without := bt.NewRunner(w, "linux-ci"), bt.RunnerReport()
		without.Images = without.Images[:0]
		bt.Every(t, time.Second, "a Windows job without isolation shows the runner diagnostic", func() bool {
			if got := r.ClaimWith(report); got != nil {
				t.Fatalf("unexpected claim: %v", got)
			}
			if got := other.ClaimWith(without); got != nil {
				t.Fatalf("unexpected claim without the image: %v", got)
			}
			return testCheck(t, w, n).S("conclusion") == "startup_failure"
		})
		check := testCheck(t, w, n)
		if details := check.S("details"); !strings.Contains(details, report.NativeDetail.Detail) {
			t.Errorf("startup failure: %s", details)
		}
		var missing []string
		advice := bt.J{}
		for _, notice := range check.Items("notices") {
			switch key := notice.S("key"); {
			case key == "runner_image_missing":
				missing = append(missing, notice.S("params", "runner"))
			case key == "check_windows_network":
				advice = notice
			case strings.HasPrefix(key, "register_"):
				t.Errorf("told to register an image that is registered: %v", notice)
			}
		}
		if !slices.Equal(missing, []string{"linux-ci"}) || advice.V == nil || advice.S("params", "runners") != "win-ci" {
			t.Errorf("without the image %v, advice %v: %v", missing, advice, check)
		}
	})
}

// What keeps a runner that has the image from the job is named; the image
// needs no registration.
func TestARunnerWithTheImageIsNotToldToRegisterIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		version string
		ciOff   bool
		says    string
	}{
		"another version": {"another-build", false, "runner_unavailable"},
		"CI off":          {bt.RunnerReport().Version, true, "runner_ci_off"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 2}) })
			w.PushChange("feature", ciPipelineFile, bt.Pipeline("test"))
			w.OnTestClock(t, func(t *testing.T, w *bt.World) {
				r, report := bt.NewRunner(w, "with-image"), bt.RunnerReport()
				report.Version = tc.version
				if tc.ciOff {
					w.Want(200, "PUT", "/admin/ci/runners/with-image/ci", w.Owner, map[string]any{"enabled": false})
					// The runner that would take the job disconnects.
					bt.NewRunner(w, "gone").ClaimWith(bt.RunnerReport())
				}
				n := numberOf(w.OpenPull("feature", []any{}))
				bt.Every(t, time.Second, "the job fails to start", func() bool {
					if got := r.ClaimWith(report); got != nil {
						t.Fatalf("unexpected claim: %v", got)
					}
					checks := w.Checks(n).Items("checks")
					return len(checks) == 1 && checks[0].S("conclusion") == "startup_failure"
				})
				var keys []string
				for _, notice := range testCheck(t, w, n).Items("notices") {
					keys = append(keys, notice.S("key"))
				}
				if want := []string{"image_unavailable", tc.says, "retry_job"}; !slices.Equal(keys, want) {
					t.Errorf("notices %v, want %v", keys, want)
				}
			})
		})
	}
}

func TestOnlyJobsWithoutAUsableImageExpire(t *testing.T) {
	t.Parallel()
	w := bt.NewWorld(t, func(data string) { bt.SetCIConfig(t, data, map[string]any{"runner_absent_secs": 2}) })
	w.PushChange("feature", ciPipelineFile, bt.Pipeline("test")+strings.Replace(bt.Pipeline("missing"), bt.RunnerImage, "absent", 1))
	w.OnTestClock(t, func(t *testing.T, w *bt.World) {
		r, report := bt.NewRunner(w, "linux-ci"), bt.RunnerReport()
		other, down := bt.NewRunner(w, "offline-executor"), bt.RunnerReport()
		syncError, runtimeError := "image synchronization failed: disk full", "msb was not found"
		report.ExecutorDetail = &syncError
		down.Architecture, down.Images[0].Architecture = "ppc64", "ppc64"
		n := numberOf(w.OpenPull("feature", []any{}))
		bt.Eventually(t, "both jobs queued", func() bool {
			checks := w.Checks(n).Items("checks")
			return len(checks) == 2 && checks[0].S("status") == "queued" && checks[1].S("status") == "queued"
		})
		attempt := testCheck(t, w, n).S("attempt_id")
		if other.ClaimWith(down) != nil {
			t.Fatal("unsupported image claimed a job")
		}
		// The runner is not accepting work until after the sweep.
		report.Accept = false
		down.ExecutorState, down.ExecutorDetail = ci.ExecutorUnavailable, &runtimeError
		bt.Every(t, time.Second, "only the missing image expires", func() bool {
			r.ClaimWith(report)
			other.ClaimWith(down)
			return bt.Check(t, w.Checks(n), "missing").S("conclusion") == "startup_failure"
		})
		details := bt.Check(t, w.Checks(n), "missing").S("details")
		for _, want := range []string{"linux-ci (CPU arm64)", "runner pull absent", syncError, runtimeError} {
			if !strings.Contains(details, want) {
				t.Errorf("missing %q in %s", want, details)
			}
		}
		report.Accept = true
		if got := r.ClaimWith(report); got == nil || got.S("attempt_id") != attempt {
			t.Fatalf("expected attempt %s with the available image", attempt)
		}
	})
}
