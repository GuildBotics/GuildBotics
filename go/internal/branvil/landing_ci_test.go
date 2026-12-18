package branvil_test

import (
	"net/http"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/branviltest"
)

// Landing conditions that read the pull request's required checks.

// readyPull is pull request n once its landing has checked its current head
// and base.
func readyPull(w *branviltest.World, n int) branviltest.J {
	w.T.Helper()
	at := landPath(w, n)
	branviltest.Eventually(w.T, "landing pair checked", func() bool {
		p := w.OK(at, w.Owner)
		return p.S("landing", "head_sha") == p.S("head_sha") && p.S("landing", "base_sha") == p.S("base_sha")
	})
	return w.OK(at, w.Owner)
}

// landingBlocker is p's landing blocker with code, failing the test without
// one.
func landingBlocker(t *testing.T, p branviltest.J, code string) branviltest.J {
	t.Helper()
	for _, b := range p.Items("landing", "blockers") {
		if b.S("code") == code {
			return b
		}
	}
	t.Fatalf("no %s blocker: %v", code, p)
	return branviltest.J{}
}

func TestApprovalsAndChecksAreReportedByTheSharedConditionFunction(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("feature", "1.txt", "feature")
	w.OpenPull("feature", []any{})
	for _, c := range []struct {
		approvals int
		code      string
	}{{1, "approvals"}, {0, "head_checks"}} {
		requireApprovals(w, c.approvals)
		if c.code == "head_checks" {
			// The base now requires a job this head's commit has no run of.
			w.Land("require", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("test")}}, nil)
		}
		blocker := landingBlocker(t, readyPull(w, 1), c.code)
		if c.code == "approvals" {
			if blocker.N("count") != 0 || blocker.N("required") != 1 {
				t.Errorf("approvals blocker %v", blocker)
			}
		} else if !branviltest.Same(blocker.At("jobs"), `["test"]`) {
			t.Errorf("head_checks blocker %v", blocker)
		}
		for _, method := range []string{"merge", "squash"} {
			input := mergeInputFor(w.OK(landPath(w, 1), w.Owner))
			input["method"] = method
			body := w.Want(http.StatusConflict, "POST", landPath(w, 1)+"/merge", w.Owner, input)
			if !strings.Contains(body.S("error", "message"), c.code) {
				t.Errorf("%s with %s: %v", method, c.code, body)
			}
		}
	}
}

func TestHeadCheckBlockerJobsOnlyListUnmetRequiredChecks(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	runner := branviltest.NewParallelRunner(w, "landing-runner")
	w.Land("setup", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("failed", "running", "passed")}}, runner)
	w.PushChange("feature", "f.txt", "feature")
	n := int(w.OpenPull("feature", []any{}).N("number"))
	for _, name := range []string{"failed", "running", "passed"} {
		claim := runner.NextClaim()
		if got := claim.S("job", "name"); got != name {
			t.Fatalf("claimed %s, want %s", got, name)
		}
		if name == "running" {
			continue
		}
		conclusion := map[bool]string{true: "failure", false: "success"}[name == "failed"]
		if status, v := runner.Finish(claim, conclusion); status != http.StatusOK {
			t.Fatalf("finish %s: %d %v", name, status, v)
		}
	}
	jobs := landingBlocker(t, readyPull(w, n), "head_checks").At("jobs")
	if !branviltest.Same(jobs, `["failed","running"]`) {
		t.Errorf("jobs %v", jobs)
	}
}

// A pull request whose base branch is gone keeps the `pipeline` check
// required in its landing (the record the queue reads is saved from it):
// the base can no longer say what it requires.
func TestAGoneBaseLeavesThePipelineCheckRequired(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	w.PushChange("release", "r.txt", "release")
	w.Git("checkout", "-q", "main")
	w.PushChange("feature", "f.txt", "feature")
	n := int(w.Want(http.StatusCreated, "POST", w.RepoPath()+"/pulls", w.Mira, map[string]any{
		"head": "feature", "base": "release", "title": "PR feature", "body": "body", "tickets": []any{},
		"public_text": map[string]any{"title": "PR feature", "body": "body"},
	}).N("pull", "number"))
	readyPull(w, n)
	w.PushTo(branviltest.Repo, ":refs/heads/release")
	branviltest.Eventually(t, "the gone base's required checks", func() bool {
		landing := w.OK(landPath(w, n), w.Owner).At("landing")
		return landing.S("base_sha") == "" && branviltest.Same(landing.At("required_jobs"), `["pipeline"]`)
	})
}
