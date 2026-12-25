package branvil_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

const (
	scanOpenFile = `package demo

import "os"

func allowed(name string) bool { return name == "notes" }

func open(name string) ([]byte, error) {
	if !allowed(name) {
		return nil, os.ErrPermission
	}
	return os.ReadFile(name)
}

func first(input string)  { open(input) }
func second(input string) { open(input) }
func third(input string)  { open(input) }
`
	scanTestFile = `package demo

func TestScope()    {}
func TestLinks()    {}
func TestSystem()   {}
func TestIdentity() {}
func TestFailure()  {}
`
	scanMerge = "refs/pull/1/merge"
)

// scanWorld is mira's published pull request, which adds open.go and whose
// CodeQL alert 7 blocks it. GuildBotics may dismiss alerts, and the analysis
// reports two data flows per alert by default.
type scanWorld struct {
	*branviltest.World
	t             *testing.T
	gh            *branviltest.GitHub
	runner        *branviltest.Runner
	path, url     string
	author, rowan *branvil.Agent
	analyses      int
}

func newScanWorld(t *testing.T) *scanWorld {
	t.Helper()
	gh := branviltest.NewGitHub(t)
	w := branviltest.NewWorld(t, func(data string) {
		gh.Configure(data)
		file := branvil.Layout(data).ConfigFile()
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text = append(text, "[[upstream.code_scanning]]\nrepository='octo/demo'\naccount='mira'\nworkflow='codeql.yml'\ncategories=['go','python']\nmax_paths=2\n"...)
		if err = os.WriteFile(file, text, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	w.Land("base", []branviltest.File{{Path: ".github/workflows/codeql.yml", Content: "run: --max-paths\n"},
		{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("test")}}, nil)
	gh.Seed(w)
	gh.Account(fixtureReader, "alice-gh")
	gh.Account(fixtureWriter, "mira-bot")
	configureUpstream(w)
	setAuthorGitHubAccount(w)
	s := &scanWorld{World: w, t: t, gh: gh, runner: branviltest.NewRunner(w, "runner"), path: landPath(w, 2)}
	w.Git("checkout", "-q", "-b", "feature")
	w.PushChange("feature", "open.go", scanOpenFile)
	w.PushChange("feature", "open_test.go", scanTestFile)
	w.OpenPull("feature", []any{})
	s.runner.Drain("success")
	gh.Checks("mergeable_state", "blocked")
	s.publish(s.path, "feature")
	s.url = w.OK(s.path, w.Mira).S("url")
	s.author = w.Service.Agent(branviltest.WS, "mira", "Mira", nil)
	s.rowan = w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	t.Cleanup(s.author.Close)
	t.Cleanup(s.rowan.Close)
	alert := codeQLAlert(7, "error", "high", "open.go")
	alert["state"], alert["updated_at"] = "open", "2025-01-01T00:00:00Z"
	gh.Checks("alert/7", alert)
	gh.Checks("pull_alerts", []any{alert})
	gh.Checks("branch_rules", codeQLRule("errors", "high_or_higher"))
	gh.Checks("check_runs", codeQLCheck("completed", "failure"))
	return s
}

func (s *scanWorld) push(branch, file, content string) string {
	s.t.Helper()
	head := s.PushChange(branch, file, content)
	s.runner.Drain("success")
	return head
}

func (s *scanWorld) publish(path, branch string) {
	s.t.Helper()
	s.Want(200, "POST", path+"/publish", s.Owner, mergeInputFor(s.OK(path, s.Owner)))
}

// analyze reports alert 7 in open.go with a data flow from each of the lines
// of sources, in the analyses of commit on ref.
func (s *scanWorld) analyze(ref, commit, code string, sources ...string) {
	s.t.Helper()
	at := func(text string) any {
		line := 1 + strings.Count(code[:strings.Index(code, text)], "\n")
		return map[string]any{"message": map[string]string{"text": "step"}, "physicalLocation": map[string]any{
			"artifactLocation": map[string]string{"uri": "open.go"}, "region": map[string]int{"startLine": line}}}
	}
	flows := []any{}
	for _, source := range sources {
		flows = append(flows, map[string]any{"threadFlows": []any{map[string]any{"locations": []any{
			map[string]any{"location": at(source)}, map[string]any{"location": at("os.ReadFile")}}}}})
	}
	results := []any{}
	if len(sources) > 0 {
		results = append(results, map[string]any{"ruleId": "go/path-injection", "properties": map[string]any{"github/alertNumber": 7},
			"locations": []any{at("os.ReadFile")}, "codeFlows": flows})
	}
	var analyses []any
	for i, category := range []string{"go", "python"} {
		s.analyses++
		analyses = append(analyses, map[string]any{"id": s.analyses, "category": category, "commit_sha": commit})
		if i > 0 {
			results = []any{}
		}
		s.gh.Checks(fmt.Sprintf("sarif/%d", s.analyses), map[string]any{"runs": []any{map[string]any{"results": results}}})
	}
	s.gh.Checks("analyses/"+ref, analyses)
}

func (s *scanWorld) view(agent *branvil.Agent) branvil.ScanAlertView {
	s.t.Helper()
	page := agentResult[branvil.ReadPage](s.t)(agent.Read(s.t.Context(), branvil.CodeScanningAlert, s.url, jsontext.Value(`{"id":"7"}`), ""))
	var v branvil.ScanAlertView
	if err := json.Unmarshal(page.Items[0], &v); err != nil {
		s.t.Fatal(err)
	}
	return v
}

func (s *scanWorld) awaits(want string) branvil.ScanAlertView {
	s.t.Helper()
	refreshGitHub(s.World)
	v := s.view(s.author)
	if v.Awaits != want {
		problem := ""
		if v.Problem != nil {
			problem = *v.Problem
		}
		s.t.Fatalf("the alert waits for %s (%s), want %s", v.Awaits, problem, want)
	}
	return v
}

// opinion answers everything the evidence asks, as a false positive.
func (s *scanWorld) opinion() branvil.ScanOpinion {
	s.t.Helper()
	o := branvil.ScanOpinion{Verdict: "false_positive", Reason: "allowed() admits one name.", Entries: map[string]branvil.ScanEntryOpinion{},
		Checks: map[string]branvil.ScanCheckOpinion{}, Counterexamples: map[string]branvil.ScanCounterexample{}}
	if err := json.Unmarshal([]byte(`[{"path":"open.go","symbol":"allowed"}]`), &o.Protections); err != nil {
		s.t.Fatal(err)
	}
	for _, entry := range s.view(s.author).Evidence.Entries {
		o.Entries[entry.ID] = branvil.ScanEntryOpinion{Disposition: "guarded", Reason: "open() checks it."}
	}
	tests := map[string]string{"scope": "TestScope", "links": "TestLinks", "identity": "TestIdentity", "os": "TestSystem", "failure": "TestFailure"}
	for _, check := range []string{"scope", "links", "identity", "other_entries", "os", "failure"} {
		answer := branvil.ScanCheckOpinion{Reason: "Shown by the test."}
		if name := tests[check]; name != "" {
			answer.Tests = []branvil.ScanTest{{Path: "open_test.go", Name: name, Job: "test"}}
		}
		o.Checks[check] = answer
		o.Counterexamples[check] = branvil.ScanCounterexample{Condition: "Another name.", Result: "Refused."}
	}
	return o
}

func (s *scanWorld) judge(agent *branvil.Agent, o branvil.ScanOpinion) error {
	s.t.Helper()
	body, err := json.Marshal(o)
	if err != nil {
		s.t.Fatal(err)
	}
	_, err = agent.JudgeScanAlert(s.t.Context(), s.url, 7, s.view(s.author).Head, string(body))
	return err
}

func (s *scanWorld) accept(agent *branvil.Agent, o branvil.ScanOpinion) {
	s.t.Helper()
	if err := s.judge(agent, o); err != nil {
		s.t.Fatal(err)
	}
}

func (s *scanWorld) refuse(agent *branvil.Agent, o branvil.ScanOpinion, why string) {
	s.t.Helper()
	var refusal *base.ServiceError
	if err := s.judge(agent, o); !errors.As(err, &refusal) || !strings.Contains(fmt.Sprintf("%+v", *refusal), why) {
		s.t.Fatalf("judgement: %+v, want a refusal about %s", err, why)
	}
}

// agree gives the judgements that let GuildBotics dismiss the alert.
func (s *scanWorld) agree() {
	s.t.Helper()
	s.awaits("author")
	o := s.opinion()
	s.accept(s.author, o)
	s.awaits("reviewer")
	s.accept(s.rowan, o)
	s.accept(s.rowan, o)
}

func (s *scanWorld) changes(want ...string) {
	s.t.Helper()
	if got := s.gh.AlertChanges(); !slices.Equal(got, want) {
		s.t.Fatalf("alert changes %q, want %q", got, want)
	}
}

// comments are the host's comments on the pull request that contain text.
func (s *scanWorld) comments(text string) int {
	s.t.Helper()
	n := 0
	for _, c := range s.OK(s.path+"/comments", s.Mira).Items("items") {
		if c.S("author") == "branvil" && strings.Contains(c.S("body"), text) {
			n++
		}
	}
	return n
}

// follow brings the work clone's main to GitHub and lets the service follow.
func (s *scanWorld) follow() string {
	s.t.Helper()
	s.gh.RepoGit("fetch", "-q", s.Work, "+refs/heads/main:refs/heads/main")
	refreshGitHub(s.World)
	return s.Git("rev-parse", "refs/heads/main")
}

// merge lands the pull request on GitHub and returns the merge.
func (s *scanWorld) merge() string {
	s.t.Helper()
	s.gh.Checks("pull_alerts", []any{})
	s.Git("checkout", "-q", "main")
	s.Git("merge", "-q", "--no-ff", "-m", "merge", "feature")
	merged := s.Git("rev-parse", "HEAD")
	s.gh.RepoGit("fetch", "-q", s.Work, "+refs/heads/main:refs/heads/main")
	for key, value := range map[string]any{"state": "closed", "merged": true, "merged_at": "2026-01-02T00:00:00Z", "merge_commit_sha": merged} {
		s.gh.SetPull(key, value)
	}
	refreshGitHub(s.World)
	refreshGitHub(s.World)
	s.changes("7 dismissed")
	return merged
}

func TestCodeQLFalsePositiveIsDismissedOnlyOnCompleteAgreedEvidence(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	// The analysis shows as many data flows as it may, so the alert is not
	// judged until one with a higher limit shows them all.
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first", "func second")
	s.awaits("analysis")
	if got := s.gh.Dispatches(); !slices.Equal(got, []string{"codeql.yml/dispatches feature 8"}) {
		t.Fatal(got)
	}
	head := s.OK(s.path, s.Mira).S("head_sha")
	s.analyze("refs/heads/feature", head, scanOpenFile, "func first", "func second", "func third")
	v := s.awaits("author")
	if v.Evidence.Flows != 3 || len(v.Evidence.Entries) != 6 {
		t.Fatalf("evidence %+v", v.Evidence)
	}

	o := s.opinion()
	missing := s.opinion()
	hidden := slices.IndexFunc(v.Evidence.Entries, func(e branvil.ScanEntry) bool { return e.Kind == "reference" && strings.Contains(e.Text, "third") })
	delete(missing.Entries, v.Evidence.Entries[hidden].ID)
	s.refuse(s.author, missing, "third")
	shared := s.opinion()
	shared.Checks["identity"] = shared.Checks["scope"]
	s.refuse(s.author, shared, "identity")
	s.refuse(s.rowan, o, "author")
	s.accept(s.author, o)

	s.awaits("reviewer")
	if hidden := s.view(s.rowan); len(hidden.Judgements) != 0 || hidden.Hidden != 1 {
		t.Fatalf("the reviewer saw the author's judgement: %+v", hidden)
	}
	s.accept(s.rowan, o)
	if shown := s.view(s.rowan); len(shown.Judgements) != 2 {
		t.Fatalf("judgements %+v", shown.Judgements)
	}
	unchallenged := s.opinion()
	unchallenged.Counterexamples = nil
	s.refuse(s.rowan, unchallenged, "counterexamples")
	s.changes()
	s.accept(s.rowan, o)
	s.awaits("nothing")
	s.changes("7 dismissed")
	s.gh.SetPull("mergeable_state", "clean")
	refreshGitHub(s.World)
	s.changes("7 dismissed")

	// A new way in, which GitHub does not report again for a dismissed alert.
	fourth := scanOpenFile + "\nfunc fourth(input string) { open(input) }\n"
	s.push("feature", "open.go", fourth)
	s.analyze(scanMerge, "merge-1", fourth, "func fourth")
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
	refreshGitHub(s.World)
	if codes := landingCodes(s.OK(s.path, s.Mira).Items("landing", "blockers")); !slices.Contains(codes, "code_scanning") {
		t.Fatalf("the changed head may land: %v", codes)
	}
	waitForLanding(t, s.World, func() bool { return s.comments("fourth") == 1 })
	s.push("feature", "open.go", scanOpenFile)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open", "7 dismissed")
}

func TestCodeQLDismissalIsWatchedAfterLanding(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	s.agree()
	s.awaits("nothing")
	merged := s.merge()

	// Another pull request weakens the protection.
	weaker := strings.Replace(scanOpenFile, `name == "notes"`, `name != ""`, 1)
	s.Git("checkout", "-q", "-b", "weaker")
	s.push("weaker", "open.go", weaker)
	n := int(s.OpenPull("weaker", []any{}).N("number"))
	s.runner.Drain("success")
	s.gh.Checks("mergeable_state", "clean")
	s.publish(landPath(s.World, n), "weaker")
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
	if codes := landingCodes(s.OK(landPath(s.World, n), s.Mira).Items("landing", "blockers")); !slices.Contains(codes, "code_scanning") {
		t.Fatalf("the weaker protection may land: %v", codes)
	}

	// It is closed: the default branch still has the grounds.
	s.analyze("refs/heads/main", merged, scanOpenFile, "func first")
	s.Want(200, "POST", landPath(s.World, n)+"/close", s.Mira, nil)
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open", "7 dismissed")

	// The change reaches the default branch all the same: a member gets it.
	s.Git("checkout", "-q", "main")
	s.Git("merge", "-q", "--no-ff", "-m", "merge", "weaker")
	s.analyze("refs/heads/main", s.follow(), weaker, "func first")
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open", "7 dismissed", "7 open")
	tickets := s.OK(s.RepoPath()+"/tickets", s.Mira).Items("items")
	if len(tickets) != 1 || !strings.Contains(tickets[0].S("title"), "#7") || tickets[0].S("lane") != "ready" {
		t.Fatalf("tickets %v", tickets)
	}
}

func TestCodeQLAnalysisOfTheDefaultBranchReopensAnUnjudgedSource(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	s.agree()
	s.awaits("nothing")
	merged := s.merge()
	yesterday := func() {
		s.Server.Stop()
		branviltest.EditRecords(t, branvil.Layout(s.Data).DB(), store.Landing, func(v map[string]any) {
			if scan, ok := v["code_scanning"].(map[string]any); ok {
				scan["checked_at"] = base.FormatUTC(time.Now().Add(-25*time.Hour), time.RFC3339)
			}
		})
		s.Server = branviltest.Start(t, s.Data, s.Vault)
		s.runner.URL = s.URL
	}
	s.analyze("refs/heads/main", merged, scanOpenFile, "func first")
	yesterday()
	refreshGitHub(s.World)
	s.changes("7 dismissed")
	// The code is the same, but CodeQL now finds another way in.
	s.analyze("refs/heads/main", merged, scanOpenFile, "func second")
	yesterday()
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
}

func TestCodeQLAlertIsLeftAloneWithoutProof(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before func(*scanWorld)
		want   []string
		awaits string
		asked  bool
	}{
		"no permission": {before: func(s *scanWorld) { s.gh.Checks("alert_patch", 403) }, want: []string{"7 dismissed"}, awaits: "owner", asked: true},
		"lost answer":   {before: func(s *scanWorld) { s.gh.Checks("lost_alert", true) }, want: []string{"7 dismissed"}, awaits: "nothing"},
		"decided by someone": {before: func(s *scanWorld) { s.gh.SetAlert(7, "dismissed", "alice-gh", "accepted") },
			want: nil, awaits: "people"},
		"another branch without the protection": {before: func(s *scanWorld) {
			s.gh.RepoGit("branch", "old", "main")
			s.gh.Checks("instances", []any{map[string]string{"ref": "refs/heads/old", "state": "open"}})
		}, want: nil, awaits: "owner", asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScanWorld(t)
			s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
			s.awaits("author")
			o := s.opinion()
			s.accept(s.author, o)
			s.awaits("reviewer")
			s.accept(s.rowan, o)
			test.before(s)
			s.accept(s.rowan, o)
			s.awaits(test.awaits)
			refreshGitHub(s.World)
			s.changes(test.want...)
			asked := 0
			if test.asked {
				asked = 1
			}
			if got := s.comments("@alice"); got != asked {
				t.Fatalf("the owner was asked %d times, want %d", got, asked)
			}
		})
	}
}

func TestCodeQLDataFlowsThatMayBeCutCallTheAuthorInstead(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	flows := []string{"func first", "func first", "func first", "func first"}
	s.analyze(scanMerge, "merge-1", scanOpenFile, flows...)
	s.awaits("analysis")
	// As many as CodeQL reports when it does not take the higher limit.
	s.analyze("refs/heads/feature", s.OK(s.path, s.Mira).S("head_sha"), scanOpenFile, flows...)
	s.awaits("people")
	waitForLanding(t, s.World, func() bool { return s.comments("default of 4 data flows") == 1 })
	s.changes()
}

func TestCodeQLJudgementNeedsTheWholeCurrentAnalysis(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	missing := []any{map[string]any{"id": 1, "category": "go", "commit_sha": "merge-1"}}
	s.gh.Checks("analyses/"+scanMerge, missing)
	s.awaits("analysis")
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	s.awaits("author")
	o := s.opinion()
	old := s.view(s.author).Head
	// A job that did not succeed on the head proves nothing.
	s.PushChange("feature", "note.txt", "new\n")
	body, _ := json.Marshal(o)
	if _, err := s.author.JudgeScanAlert(t.Context(), s.url, 7, old, string(body)); err == nil {
		t.Fatal("a judgement of an earlier head was accepted")
	}
	s.runner.Drain("failure")
	for round := range 3 {
		s.awaits("author")
		s.accept(s.author, s.opinion())
		refreshGitHub(s.World)
		if got := s.comments("@alice"); got != round/2 {
			t.Fatalf("round %d: the owner was asked %d times", round, got)
		}
	}
	// The owner's answer lets the members go on; nothing was changed so far.
	s.refuse(s.author, s.opinion(), "owner")
	s.Want(201, "POST", s.path+"/comments", s.Owner, map[string]string{"body": "Look again."})
	s.accept(s.author, s.opinion())
	s.changes()
}
