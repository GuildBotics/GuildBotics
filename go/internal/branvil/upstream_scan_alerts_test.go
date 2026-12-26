package branvil_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

import "testing"

func TestScope(t *testing.T)    {}
func TestLinks(t *testing.T)    {}
func TestSystem(t *testing.T)   {}
func TestIdentity(t *testing.T) {}
func TestFailure(t *testing.T)  {}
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
	// limit is the number of data flows per alert the analyses apply, and
	// version their CodeQL.
	limit   int
	version string
	edited  []any
	// reported are the alerts that the analyses report, all in one place.
	reported []int
	// report is what the job test says of the tests it ran.
	report string
	// through is a line that every data flow passes on its way, if any.
	through string
}

// scanReport is a JUnit report of the tests of open_test.go, without those
// whose names are given and with the additional cases.
func scanReport(without, more string) string {
	report := "<testsuites><testsuite>"
	for _, name := range []string{"TestScope", "TestLinks", "TestSystem", "TestIdentity", "TestFailure"} {
		if name != without {
			report += fmt.Sprintf(`<testcase classname="example.com/demo" name="%s"/>`, name)
		}
	}
	return report + more + "</testsuite></testsuites>"
}

func newScanWorld(t *testing.T) *scanWorld {
	t.Helper()
	s := newScanHost(t, "")
	w, gh := s.World, s.gh
	w.Git("checkout", "-q", "-b", "feature")
	w.PushChange("feature", "open.go", scanOpenFile)
	w.PushChange("feature", "open_test.go", scanTestFile)
	w.OpenPull("feature", []any{})
	s.drain()
	gh.Checks("mergeable_state", "blocked")
	s.publish(s.path, "feature")
	s.url = w.OK(s.path, w.Mira).S("url")
	alert := codeQLAlert(7, "error", "high", "open.go")
	alert["state"], alert["updated_at"] = "open", "2025-01-01T00:00:00Z"
	gh.Checks("alert/7", alert)
	gh.Checks("pull_alerts", []any{alert})
	gh.Checks("branch_rules", codeQLRule("errors", "high_or_higher"))
	gh.Checks("check_runs", codeQLCheck("completed", "failure"))
	return s
}

// newScanHost is a repository that GuildBotics follows on GitHub and whose
// alerts it may dismiss, with more settings and files of main.
func newScanHost(t *testing.T, more string, files ...branviltest.File) *scanWorld {
	t.Helper()
	gh := branviltest.NewGitHub(t)
	w := branviltest.NewWorld(t, func(data string) {
		gh.Configure(data)
		file := branvil.Layout(data).ConfigFile()
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text = append(text, "[ci]\nqueue_max=2\n[[upstream.code_scanning]]\nrepository='octo/demo'\naccount='mira'\nworkflow='codeql.yml'\ncategories=['/language:go','/language:python']\n"+more...)
		if err = os.WriteFile(file, text, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	w.Land("base", append(files, []branviltest.File{{Path: ".github/workflows/codeql.yml", Content: "run: --max-paths\n"},
		{Path: "go.mod", Content: "module example.com/demo\n"},
		{Path: ".guildbotics-ci.toml", Content: strings.ReplaceAll(branviltest.RequiredPipeline("test", "lint"), "\ncommands =",
			"\nartifacts = [{name = \"tests\", paths = [\"junit.xml\"], junit = \"junit.xml\"}]\ncommands =")}}...), nil)
	gh.Seed(w)
	gh.Account(fixtureReader, "alice-gh")
	gh.Account(fixtureWriter, "mira-bot")
	configureUpstream(w)
	setAuthorGitHubAccount(w)
	s := &scanWorld{World: w, t: t, gh: gh, runner: branviltest.NewRunner(w, "runner"), path: landPath(w, 2),
		limit: 20, version: "2.27.7", reported: []int{7}, report: scanReport("", "")}
	s.author = w.Service.Agent(branviltest.WS, "mira", "Mira", nil)
	s.rowan = w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	t.Cleanup(s.author.Close)
	t.Cleanup(s.rowan.Close)
	return s
}

// drain lets every queued job succeed; test uploads its report.
func (s *scanWorld) drain() {
	s.t.Helper()
	for c := s.runner.Claim(); c != nil; c = s.runner.Claim() {
		if c.At("job").S("name") == "test" {
			var archive bytes.Buffer
			z := zip.NewWriter(&archive)
			f, err := z.Create("junit.xml")
			if err == nil {
				_, err = f.Write([]byte(s.report))
			}
			if err = errors.Join(err, z.Close()); err != nil {
				s.t.Fatal(err)
			}
			if status, body := s.runner.Raw("PUT", *c, "artifacts/tests", archive.Bytes()); status != 200 {
				s.t.Fatalf("artifact: %d %s", status, body)
			}
		}
		if status, v := s.runner.Finish(*c, "success"); status != 200 {
			s.t.Fatalf("finish: %d %v", status, v)
		}
	}
}

func (s *scanWorld) push(branch, file, content string) string {
	s.t.Helper()
	head := s.PushChange(branch, file, content)
	s.drain()
	return head
}

func (s *scanWorld) publish(path, branch string) {
	s.t.Helper()
	s.Want(200, "POST", path+"/publish", s.Owner, mergeInputFor(s.OK(path, s.Owner)))
}

// analyze reports the alerts in open.go with a data flow from each of the lines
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
		steps := []any{}
		for _, text := range []string{source, s.through, "os.ReadFile"} {
			if text != "" {
				steps = append(steps, map[string]any{"location": at(text)})
			}
		}
		flows = append(flows, map[string]any{"threadFlows": []any{map[string]any{"locations": steps}}})
	}
	results := []any{}
	for _, number := range s.reported {
		if len(sources) > 0 {
			results = append(results, map[string]any{"ruleId": "go/path-injection", "properties": map[string]any{"github/alertNumber": number},
				"locations": []any{at("os.ReadFile")}, "codeFlows": flows})
		}
	}
	var analyses []any
	for i, category := range []string{"/language:go", "/language:python"} {
		s.analyses++
		analyses = append(analyses, map[string]any{"id": s.analyses, "category": category, "commit_sha": commit,
			"created_at": base.FormatUTC(time.Now(), time.RFC3339Nano), "results_count": len(results), "analysis_key": "codeql.yml:analyze", "environment": "{}", "tool": map[string]string{"version": s.version}})
		if i > 0 {
			results = []any{}
		}
		s.gh.Checks(fmt.Sprintf("sarif/%d", s.analyses), map[string]any{"runs": []any{map[string]any{"results": results,
			"properties": map[string]string{"maxPaths": strconv.Itoa(s.limit)}}}})
	}
	s.edited = analyses
	s.gh.Checks("analyses/"+ref, analyses)
}

// edit changes every analysis reported last, on ref.
func (s *scanWorld) edit(ref string, change func(map[string]any)) {
	var analyses []any
	for _, analysis := range s.edited {
		next := maps.Clone(analysis.(map[string]any))
		change(next)
		analyses = append(analyses, next)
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
	return s.answer(s.view(s.author).Evidence.Entries)
}

func (s *scanWorld) answer(entries []branvil.ScanEntry) branvil.ScanOpinion {
	s.t.Helper()
	o := branvil.ScanOpinion{Verdict: "false_positive", Reason: "allowed() admits one name.", Entries: map[string]branvil.ScanEntryOpinion{},
		Checks: map[string]branvil.ScanCheckOpinion{}, Counterexamples: map[string]branvil.ScanCounterexample{}}
	if err := json.Unmarshal([]byte(`[{"path":"open.go","symbol":"allowed"}]`), &o.Protections); err != nil {
		s.t.Fatal(err)
	}
	for _, entry := range entries {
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
	s.drain()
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
	s.drain()
	s.changes("7 dismissed")
	return merged
}

// yesterday makes the last comparison with the default branch's analysis old.
func (s *scanWorld) yesterday() {
	s.t.Helper()
	s.Server.Stop()
	branviltest.EditRecords(s.t, branvil.Layout(s.Data).DB(), store.Landing, func(v map[string]any) {
		if scan, ok := v["code_scanning"].(map[string]any); ok {
			scan["checked_at"] = base.FormatUTC(time.Now().Add(-25*time.Hour), time.RFC3339)
		}
	})
	s.Server = branviltest.Start(s.t, s.Data, s.Vault)
	s.runner.URL = s.URL
}

func TestCodeQLFalsePositiveIsDismissedOnlyOnCompleteAgreedEvidence(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.limit = 2
	// The analysis shows as many data flows as it may, so the alert is not
	// judged until one with a higher limit shows them all.
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first", "func second")
	s.awaits("analysis")
	if got := s.gh.Dispatches(); !slices.Equal(got, []string{"codeql.yml/dispatches feature 8"}) {
		t.Fatal(got)
	}
	head := s.OK(s.path, s.Mira).S("head_sha")
	// Another run of the workflow ended first, with the limit of before.
	s.analyze("refs/heads/feature", head, scanOpenFile, "func first", "func second")
	s.awaits("analysis")
	if got := s.gh.Dispatches(); len(got) != 1 {
		t.Fatalf("the analysis was asked for again: %q", got)
	}
	s.limit = 8
	s.analyze("refs/heads/feature", head, scanOpenFile, "func first", "func second", "func third")
	v := s.awaits("author")
	if len(v.Evidence.Flows) != 3 || len(v.Evidence.Steps) != 4 || len(v.Evidence.Entries) != 6 {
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
	s.drain()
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
	s.analyze("refs/heads/main", merged, scanOpenFile, "func first")
	s.yesterday()
	refreshGitHub(s.World)
	s.changes("7 dismissed")
	// The code is the same, but CodeQL now finds another way in.
	s.analyze("refs/heads/main", merged, scanOpenFile, "func second")
	s.yesterday()
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
}

// Whatever an analysis of the default branch does differently, the judgement
// was not about it.
func TestCodeQLAnotherAnalysisReopensTheAlert(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(s *scanWorld, merged string){
		"version": func(s *scanWorld, merged string) {
			s.version = "2.28.0"
			s.analyze("refs/heads/main", merged, scanOpenFile, "func first")
		},
		"configuration": func(s *scanWorld, merged string) {
			s.analyze("refs/heads/main", merged, scanOpenFile, "func first")
			s.edit("refs/heads/main", func(analysis map[string]any) { analysis["environment"] = `{"goflags":"-tags=extra"}` })
		},
		"workflow": func(s *scanWorld, _ string) {
			s.Git("checkout", "-q", "main")
			if err := os.WriteFile(filepath.Join(s.Work, ".github/workflows/codeql.yml"), []byte("run: --max-paths, without tests\n"), 0o600); err != nil {
				s.t.Fatal(err)
			}
			s.Git("commit", "-qam", "workflow")
			s.analyze("refs/heads/main", s.follow(), scanOpenFile, "func first")
		},
		"way through": func(s *scanWorld, merged string) {
			s.through = "func third"
			s.analyze("refs/heads/main", merged, scanOpenFile, "func first")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScanWorld(t)
			s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
			s.agree()
			s.awaits("nothing")
			merged := s.merge()
			change(s, merged)
			s.yesterday()
			refreshGitHub(s.World)
			s.changes("7 dismissed", "7 open")
		})
	}
}

// An alert that must not stay dismissed is opened as soon as GitHub allows it.
func TestCodeQLReopeningIsRepeatedUntilGitHubTakesIt(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	s.gh.RepoGit("branch", "old", "main")
	s.gh.Checks("after_alert", map[string]any{"alert_patch": 429, "instances": []any{map[string]string{"ref": "refs/heads/old", "state": "dismissed"}}})
	s.agree()
	s.awaits("host")
	s.gh.SetPull("mergeable_state", "clean")
	refreshGitHub(s.World)
	if codes := landingCodes(s.OK(s.path, s.Mira).Items("landing", "blockers")); !slices.Contains(codes, "code_scanning") {
		t.Fatalf("the head may land before the alert is open again: %v", codes)
	}
	s.gh.Checks("alert_patch", nil)
	refreshGitHub(s.World)
	refreshGitHub(s.World)
	s.awaits("owner")
	got := s.gh.AlertChanges()
	if got[0] != "7 dismissed" || slices.Contains(got[1:], "7 dismissed") {
		t.Fatalf("alert changes %q", got)
	}
}

// Earlier judgements dismiss the alert again only with what a first dismissal
// needs: the cited tests passed on this head, and the base has the grounds.
func TestCodeQLEarlierJudgementsAreProvenAgainOnTheHead(t *testing.T) {
	t.Parallel()
	baseMoved := func(s *scanWorld) {
		// GitHub analyzed the head merged into the base of before.
		s.Git("checkout", "-q", "main")
		s.gh.Checks("merge_base", s.Git("rev-parse", "HEAD"))
		if err := os.WriteFile(filepath.Join(s.Work, "caller.go"), []byte("package demo\n\nfunc fifth(input string) { open(input) }\n"), 0o600); err != nil {
			s.t.Fatal(err)
		}
		s.Git("add", "caller.go")
		s.Git("commit", "-qm", "caller")
		s.follow()
	}
	for name, test := range map[string]struct {
		before func(*scanWorld)
		why    string
		// verdict is what the author says before the base has the grounds again.
		verdict string
	}{
		"test not run":          {before: func(s *scanWorld) { s.report = scanReport("TestIdentity", "") }, why: "did not run open_test.go#TestIdentity"},
		"base moved, defect":    {baseMoved, "The base changed what was judged", "defect"},
		"base moved, undecided": {baseMoved, "The base changed what was judged", "undecided"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScanWorld(t)
			s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
			s.agree()
			s.awaits("nothing")
			fourth := scanOpenFile + "\nfunc fourth(input string) { open(input) }\n"
			s.push("feature", "open.go", fourth)
			s.analyze(scanMerge, "merge-1", fourth, "func fourth")
			refreshGitHub(s.World)
			s.changes("7 dismissed", "7 open")

			test.before(s)
			s.Git("checkout", "-q", "feature")
			s.push("feature", "note.txt", "new\n")
			// The jobs of this head wait for those of another pull request.
			s.Git("checkout", "-q", "-b", "busy", "main")
			s.PushChange("busy", "busy.txt", "new\n")
			s.OpenPull("busy", []any{})
			s.Git("checkout", "-q", "feature")
			s.PushChange("feature", "open.go", scanOpenFile)
			s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
			s.awaits("analysis")
			waitForLanding(t, s.World, func() bool {
				s.drain()
				return !slices.Contains(landingCodes(s.OK(s.path, s.Mira).Items("landing", "blockers")), "head_checks")
			})
			s.awaits("author")
			refreshGitHub(s.World)
			if got := s.comments(test.why); got != 1 {
				t.Fatalf("the author was told %d times why the alert stays open", got)
			}
			if test.verdict != "" {
				// The new judgement of the head counts, not the earlier ones.
				s.accept(s.author, branvil.ScanOpinion{Verdict: test.verdict, Reason: "Another name gets through."})
				refreshGitHub(s.World)
				s.Git("checkout", "-q", "main")
				s.Git("revert", "--no-edit", "HEAD")
				s.follow()
				refreshGitHub(s.World)
			}
			s.changes("7 dismissed", "7 open")
		})
	}
}

// A pull request that removes the alert does not show that it was false on the
// default branch, whose analysis raised the doubt.
func TestCodeQLFixOfAReopenedAlertDoesNotDismissIt(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	s.agree()
	s.awaits("nothing")
	merged := s.merge()
	s.through = "func third"
	s.analyze("refs/heads/main", merged, scanOpenFile, "func first")
	s.yesterday()
	refreshGitHub(s.World)
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
	ticket := s.OK(s.RepoPath()+"/tickets", s.Mira).Items("items")[0]
	s.Git("checkout", "-q", "-b", "fix")
	s.push("fix", "open.go", "package demo\n")
	n := int(s.OpenPull("fix", []any{map[string]any{"url": ticket.S("url"), "closes": false}}).N("number"))
	s.drain()
	s.gh.Checks("mergeable_state", "clean")
	s.publish(landPath(s.World, n), "fix")
	s.analyze("refs/pull/2/merge", "merge-2", "package demo\n")
	refreshGitHub(s.World)
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
}

// A pull request that no longer has the alert leaves it to the default branch,
// whose own jobs have to show that the cited tests passed.
func TestCodeQLDefaultBranchProvesAnAlertThatAPullRequestLost(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	s.agree()
	s.awaits("nothing")
	s.merge()
	s.report = scanReport("TestIdentity", "")
	if err := os.WriteFile(filepath.Join(s.Work, "note.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Git("add", "note.txt")
	s.Git("commit", "-qm", "note")
	s.follow()
	s.Git("checkout", "-q", "-b", "weaker")
	s.push("weaker", "open.go", strings.Replace(scanOpenFile, `name == "notes"`, `name != ""`, 1))
	n := int(s.OpenPull("weaker", []any{}).N("number"))
	s.drain()
	s.gh.Checks("mergeable_state", "clean")
	s.publish(landPath(s.World, n), "weaker")
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
	s.push("weaker", "open.go", "package demo\n")
	s.analyze("refs/pull/2/merge", "merge-2", "package demo\n")
	refreshGitHub(s.World)
	refreshGitHub(s.World)
	s.changes("7 dismissed", "7 open")
}

// Two equal lines of a function are two ways in: only one may be guarded.
func TestCodeQLEqualCallsAreJudgedApart(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	twice := scanOpenFile + "\nfunc twice(input string) {\n\tif allowed(input) {\n\t\topen(input)\n\t}\n\topen(input)\n}\n"
	s.push("feature", "open.go", twice)
	s.analyze(scanMerge, "merge-1", twice, "func first")
	found := 0
	for _, entry := range s.awaits("author").Evidence.Entries {
		if entry.Text == "open(input)" {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("%d of 2 calls", found)
	}
}

// What changed while the members judged the alert, or while GitHub took the
// dismissal, is not covered by their judgement.
func TestCodeQLJudgementDoesNotOutliveWhatItWasAbout(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before func(*scanWorld)
		want   []string
		awaits string
		asked  int
		// told is how often the author is told to judge again.
		told int
	}{
		"another way in": {before: func(s *scanWorld) { s.analyze(scanMerge, "merge-1", scanOpenFile, "func second") }, awaits: "author", told: 1},
		"the same analysis again": {before: func(s *scanWorld) { s.analyze(scanMerge, "merge-1", scanOpenFile, "func first") },
			want: []string{"7 dismissed"}, awaits: "nothing"},
		"opened again by someone": {before: func(s *scanWorld) {
			s.gh.SetAlert(7, "dismissed", "alice-gh", "accepted")
			s.gh.SetAlert(7, "open", "alice-gh", "")
		}, awaits: "owner", asked: 1},
		"another branch after the dismissal": {before: func(s *scanWorld) {
			s.gh.RepoGit("branch", "old", "main")
			s.gh.Checks("after_alert", map[string]any{"instances": []any{map[string]string{"ref": "refs/heads/old", "state": "dismissed"}}})
		}, want: []string{"7 dismissed", "7 open"}, awaits: "owner", asked: 1},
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
			refreshGitHub(s.World)
			refreshGitHub(s.World)
			s.awaits(test.awaits)
			s.changes(test.want...)
			if got := s.comments("@alice"); got != test.asked {
				t.Fatalf("the owner was asked %d times, want %d", got, test.asked)
			}
			if got := s.comments("changed since it was judged"); got != test.told {
				t.Fatalf("the author was told %d times, want %d", got, test.told)
			}
		})
	}
}

// A job that succeeded proves only the tests its report says it ran.
func TestCodeQLJudgementNeedsTheCitedTestsToHaveRun(t *testing.T) {
	t.Parallel()
	identity := `<testcase classname="example.com/demo%s" name="TestIdentity%s">%s</testcase>`
	for name, test := range map[string]struct{ report, job, why string }{
		"not run":            {scanReport("TestIdentity", ""), "test", "did not run"},
		"of another package": {scanReport("TestIdentity", fmt.Sprintf(identity, "/other", "", "")), "test", "did not run"},
		"skipped":            {scanReport("TestIdentity", fmt.Sprintf(identity, "", "", "<skipped/>")), "test", "skipped or failed"},
		"skipped in part":    {scanReport("", fmt.Sprintf(identity, "", "/replaced", "<skipped/>")), "test", "skipped or failed"},
		"another job":        {scanReport("", ""), "lint", "no JUnit report"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScanWorld(t)
			s.report = test.report
			s.push("feature", "note.txt", "new\n")
			s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
			s.awaits("author")
			o := s.opinion()
			o.Checks["identity"].Tests[0].Job = test.job
			s.accept(s.author, o)
			refreshGitHub(s.World)
			if s.comments(test.why) != 1 {
				t.Fatalf("the author was not told that the test %s", test.why)
			}
			s.awaits("author")
			s.changes()
		})
	}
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

// A report that does not say what it covers calls the author instead: no run,
// a run without results, no limit of data flows, no version of CodeQL, or an
// alert without the data flows it was found by.
func TestCodeQLAnalysisThatMayBeCutIsNotJudged(t *testing.T) {
	t.Parallel()
	limit := map[string]string{"maxPaths": "20"}
	// flows is a report of the alert at its place, with these data flows.
	flows := func(flows ...any) any {
		at := map[string]any{"physicalLocation": map[string]any{"artifactLocation": map[string]string{"uri": "open.go"}, "region": map[string]int{"startLine": 11}}}
		return map[string]any{"runs": []any{map[string]any{"properties": limit, "results": []any{map[string]any{"ruleId": "go/path-injection",
			"properties": map[string]any{"github/alertNumber": 7}, "locations": []any{at}, "codeFlows": append([]any{}, flows...)}}}}}
	}
	for name, test := range map[string]struct {
		report any
		why    string
	}{
		"no run":     {map[string]any{"runs": []any{}}, "has no runs"},
		"no results": {map[string]any{"runs": []any{map[string]any{"properties": limit}}}, "has no results"},
		"no limit":   {map[string]any{"runs": []any{map[string]any{"results": []any{}}}}, "maxPaths"},
		"no version": {nil, "version of CodeQL"},
		"no flow":    {flows(), "without a data flow"},
		"empty flow": {flows(map[string]any{"threadFlows": []any{}}), "without a data flow"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScanWorld(t)
			if test.report == nil {
				s.version = ""
			}
			s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
			if test.report != nil {
				s.gh.Checks(fmt.Sprintf("sarif/%d", s.analyses), test.report)
			}
			s.awaits("people")
			waitForLanding(t, s.World, func() bool { return s.comments(test.why) == 1 })
			s.changes()
		})
	}
}

func TestCodeQLJudgementNeedsTheWholeCurrentAnalysis(t *testing.T) {
	t.Parallel()
	s := newScanWorld(t)
	s.analyze(scanMerge, "merge-1", scanOpenFile, "func first")
	missing := []any{map[string]any{"id": 1, "category": "/language:go", "commit_sha": "merge-1"}}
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
