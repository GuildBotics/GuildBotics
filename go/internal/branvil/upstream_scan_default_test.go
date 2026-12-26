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
	mainRef  = "refs/heads/main"
	alertURL = "https://github.test/octo/demo/security/code-scanning/"
)

// dailyWorld is a repository whose main is analyzed once a day and has
// open.go. Alert 7 is about it.
type dailyWorld struct {
	*scanWorld
	run, attempt int
}

func newDailyWorld(t *testing.T) *dailyWorld {
	t.Helper()
	s := newScanHost(t, "daily=true\n", branviltest.File{Path: "open.go", Content: scanOpenFile}, branviltest.File{Path: "open_test.go", Content: scanTestFile})
	s.drain()
	d := &dailyWorld{scanWorld: s}
	d.alerts("open", dailyAlert(7, "high"))
	return d
}

func dailyAlert(number int, security string) map[string]any {
	alert := codeQLAlert(number, "error", security, "open.go")
	alert["html_url"], alert["state"], alert["updated_at"] = fmt.Sprintf("%s%d", alertURL, number), "open", "2025-01-01T00:00:00Z"
	return alert
}

func (d *dailyWorld) alerts(state string, alerts ...map[string]any) {
	list := []any{}
	for _, alert := range alerts {
		alert["state"] = state
		list = append(list, alert)
		d.gh.Checks(fmt.Sprintf("alert/%v", alert["number"]), alert)
	}
	key := "base_alerts"
	if state != "open" {
		key += "_" + state
	}
	d.gh.Checks(key, list)
}

// analyze reports the results of a run that succeeded.
func (d *dailyWorld) analyze(ref, commit, code string, sources ...string) {
	d.t.Helper()
	d.run, d.attempt = d.run+10, 1
	d.scanWorld.analyze(ref, commit, code, sources...)
	d.gh.Checks("daily_runs", []any{map[string]any{"id": d.run, "head_sha": commit, "event": "schedule", "status": "completed", "conclusion": "success",
		"run_attempt": 1, "created_at": base.FormatUTC(time.Now(), time.RFC3339Nano)}})
}

func (d *dailyWorld) main() string { return d.Git("rev-parse", mainRef) }

// job is a job of the workflow, named as the matrix names it.
func dailyJob(id int, category, status, conclusion, runner string) map[string]any {
	job := map[string]any{"id": id, "name": "Analyze (" + category + ")", "status": status, "conclusion": nil, "runner_name": runner, "run_attempt": id / 10}
	if conclusion != "" {
		job["conclusion"] = conclusion
	}
	return job
}

// started shows a run of the workflow on commit; a new attempt keeps its start.
func (d *dailyWorld) started(commit, status string, at time.Time, jobs ...any) {
	run := map[string]any{"id": d.run, "head_sha": commit, "event": "schedule", "status": status, "run_attempt": d.attempt,
		"created_at": base.FormatUTC(at, time.RFC3339Nano)}
	// A push, which the workflow skips, and a fork's main are no analyses.
	skipped := map[string]any{"id": d.run + 1, "head_sha": commit, "event": "push", "status": "completed", "conclusion": "skipped", "run_attempt": 1,
		"created_at": run["created_at"]}
	fork := map[string]any{"id": d.run + 2, "head_sha": commit, "event": "pull_request", "status": "in_progress", "run_attempt": 1,
		"created_at": run["created_at"]}
	d.gh.Checks("daily_runs", []any{fork, skipped, run})
	d.gh.Checks("daily_jobs", jobs)
}

func (d *dailyWorld) read(agent *branvil.Agent, resource branvil.Resource, query string, out any) error {
	d.t.Helper()
	page, err := agent.Read(d.t.Context(), resource, branviltest.Repo, jsontext.Value(query), "")
	if err != nil {
		return err
	}
	data, err := json.Marshal(page.Items)
	if err == nil {
		err = json.Unmarshal(data, out)
	}
	return err
}

func (d *dailyWorld) status() branvil.ScanStatus {
	d.t.Helper()
	var out []branvil.ScanStatus
	if err := d.read(d.author, branvil.CodeScanningStatus, `{}`, &out); err != nil {
		d.t.Fatal(err)
	}
	return out[0]
}

func (d *dailyWorld) analyzeMain(commit, want string) {
	d.t.Helper()
	out, err := d.author.AnalyzeDefaultBranch(d.t.Context(), branviltest.Repo, commit)
	if err != nil || out.Action != want {
		d.t.Fatalf("analysis: %+v %v, want %s", out, err, want)
	}
}

func (d *dailyWorld) states(want ...string) branvil.ScanStatus {
	d.t.Helper()
	v := d.status()
	var got []string
	for _, c := range v.Configurations {
		got = append(got, c.State)
	}
	if !slices.Equal(got, want) {
		d.t.Fatalf("configurations %q, want %q", got, want)
	}
	return v
}

// waits reads alert 7 on main and checks whom it waits for.
func (d *dailyWorld) waits(agent *branvil.Agent, want string) branvil.ScanAlertView {
	d.t.Helper()
	refreshGitHub(d.World)
	var out []branvil.ScanAlertView
	if err := d.read(agent, branvil.CodeScanningAlert, `{"id":"7"}`, &out); err != nil {
		d.t.Fatal(err)
	}
	if out[0].Awaits != want {
		d.t.Fatalf("the alert waits for %s (%+v), want %s", out[0].Awaits, out[0].Problem, want)
	}
	return out[0]
}

func (d *dailyWorld) falsePositive() branvil.ScanOpinion {
	d.t.Helper()
	return d.answer(d.waits(d.author, "author").Evidence.Entries)
}

func (d *dailyWorld) give(agent *branvil.Agent, o branvil.ScanOpinion) error {
	d.t.Helper()
	body, err := json.Marshal(o)
	if err != nil {
		d.t.Fatal(err)
	}
	var out []branvil.ScanAlertView
	if err = d.read(agent, branvil.CodeScanningAlert, `{"id":"7"}`, &out); err != nil {
		d.t.Fatal(err)
	}
	_, err = agent.JudgeDefaultAlert(d.t.Context(), branviltest.Repo, 7, out[0].Head, string(body))
	return err
}

func (d *dailyWorld) gives(agent *branvil.Agent, o branvil.ScanOpinion) {
	d.t.Helper()
	if err := d.give(agent, o); err != nil {
		d.t.Fatal(err)
	}
	refreshGitHub(d.World)
}

func (d *dailyWorld) listed(state string) []branvil.ScanListed {
	d.t.Helper()
	var out []branvil.ScanListed
	if err := d.read(d.author, branvil.CodeScanningAlerts, `{"state":"`+state+`"}`, &out); err != nil {
		d.t.Fatal(err)
	}
	return out
}

func (d *dailyWorld) tickets(state string) []branviltest.J {
	d.t.Helper()
	return d.OK(d.RepoPath()+"/tickets?state="+state, d.Mira).Items("items")
}

// calls are the comments on ticket that mention who.
func (d *dailyWorld) calls(ticket branviltest.J, who string) int {
	d.t.Helper()
	n := 0
	for _, c := range d.OK(d.RepoPath()+"/tickets/"+ticket.S("key")+"/comments", d.Mira).Items("items") {
		if strings.HasPrefix(c.S("body"), "@"+who+" ") {
			n++
		}
	}
	return n
}

// lands changes a file of main on GitHub.
func (d *dailyWorld) lands(file, content string) string {
	d.t.Helper()
	d.Git("checkout", "-q", "main")
	d.Commit(file, content)
	return d.follow()
}

func (d *dailyWorld) Commit(file, content string) {
	d.t.Helper()
	d.Git("checkout", "-q", "-B", "landing", "main")
	d.PushChange("landing", file, content)
	d.Git("checkout", "-q", "main")
	d.Git("merge", "-q", "--ff-only", "landing")
}

func TestDailyAnalysisCompletesOnlyWhatIsMissing(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.alerts("open")
	head := d.main()
	if v := d.states("not_run", "not_run"); !v.Overdue || v.Complete || v.Run != nil {
		t.Fatalf("status %+v", v)
	}
	d.analyzeMain("", "started")
	// GitHub does not show the run at once.
	d.analyzeMain("", "running")

	at := time.Now().Add(-time.Minute)
	// The same commit had results before this run: they are not its results.
	d.analyze(mainRef, head, scanOpenFile)
	d.run, d.attempt = 10, 1
	d.edit(mainRef, func(a map[string]any) { a["created_at"] = "2026-01-01T00:00:00Z" })
	d.started(head, "in_progress", at, dailyJob(11, "go", "queued", "", ""), dailyJob(12, "python", "in_progress", "", "r"))
	d.states("running", "running")
	d.analyzeMain("", "running")

	// One result arrived; the other job never got a runner.
	fresh := func(category string) func(map[string]any) {
		return func(a map[string]any) {
			if a["category"] != category {
				a["created_at"] = "2026-01-01T00:00:00Z"
			}
		}
	}
	d.edit(mainRef, fresh("/language:go"))
	d.started(head, "completed", at, dailyJob(11, "go", "completed", "success", "r"), dailyJob(12, "python", "completed", "cancelled", ""))
	if v := d.states("reported", "cancelled"); v.Complete || len(v.OpenAlerts) != 0 || *v.Configurations[1].Assigned {
		t.Fatalf("status %+v", v)
	}
	d.analyzeMain("", "retried")
	d.analyzeMain("", "running")

	// The retry succeeds but its result is missing, and then fails for good.
	d.attempt = 2
	d.started(head, "completed", at, dailyJob(11, "go", "completed", "success", "r"), dailyJob(12, "python", "completed", "cancelled", ""),
		dailyJob(22, "python", "completed", "success", "r"))
	d.states("reported", "missing_result")
	d.analyzeMain("", "retried")
	d.attempt = 4
	d.started(head, "completed", at, dailyJob(11, "go", "completed", "success", "r"), dailyJob(42, "python", "completed", "failure", "r"))
	d.states("reported", "failed")
	d.analyzeMain("", "exhausted")
	want := []string{"codeql.yml/dispatches main 1000", "runs/10/rerun-failed-jobs", "jobs/22/rerun"}
	if got := d.gh.Dispatches(); !slices.Equal(got, want) {
		t.Fatalf("requests %q, want %q", got, want)
	}

	// A job that fails after it uploaded its results did not extract everything.
	d.edit(mainRef, func(map[string]any) {})
	d.states("reported", "failed")
	d.started(head, "completed", at, dailyJob(11, "go", "completed", "success", "r"), dailyJob(42, "python", "completed", "success", "r"))
	if v := d.states("reported", "reported"); !v.Complete || v.Overdue {
		t.Fatalf("status %+v", v)
	}
	d.analyzeMain("", "none")
	d.analyzeMain(head, "none")
	// A fix landed after the analysis.
	fixed := d.lands("open.go", scanOpenFile+"\n// fixed\n")
	d.analyzeMain(fixed, "started")
	if _, err := d.author.AnalyzeDefaultBranch(t.Context(), branviltest.Repo, strings.Repeat("a", 40)); err == nil {
		t.Fatal("a commit that main lacks was accepted")
	}

	// What cannot be read is a failure, not an empty result.
	for _, key := range []string{"daily_runs", "daily_jobs", "analyses/" + mainRef, "base_alerts"} {
		d.gh.Checks(key+"_status", 403)
		var out []branvil.ScanStatus
		if err := d.read(d.author, branvil.CodeScanningStatus, `{}`, &out); err == nil {
			t.Fatalf("%s: %+v", key, out)
		}
		d.gh.Checks(key+"_status", nil)
	}
}

func TestDailyAlertsShowTheWorkOnThem(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.alerts("open", dailyAlert(7, "medium"), dailyAlert(71, "critical"), dailyAlert(8, "medium"))
	person := dailyAlert(9, "high")
	person["dismissed_by"], person["dismissed_reason"], person["dismissed_comment"] = map[string]string{"login": "alice-gh"}, "won't fix", "accepted"
	d.alerts("dismissed", person)
	d.PushChange("codeql", "note.txt", "one\n")
	d.Want(201, "POST", d.RepoPath()+"/pulls", d.Mira, map[string]any{"head": "codeql", "title": "Fix", "tickets": []any{},
		"body":        "Fixes " + alertURL + "71 and [#8](" + alertURL + "8).",
		"public_text": map[string]any{"title": "Fix", "body": "Fix"}})

	var got []string
	for _, item := range d.listed("open") {
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		var v struct {
			Number uint64
			Pulls  []struct{ State, Author string }
		}
		if err = json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprint(v.Number, v.Pulls))
	}
	if want := []string{"71 [{open mira}]", "7 []", "8 [{open mira}]"}; !slices.Equal(got, want) {
		t.Fatalf("alerts %q, want %q", got, want)
	}
	if v := d.listed("dismissed"); len(v) != 1 || v[0].Dismissal == nil || v[0].Dismissal.By != "alice-gh" || v[0].Dismissal.Verified {
		t.Fatalf("dismissed %+v", v)
	}
	if v := d.listed("fixed"); len(v) != 0 {
		t.Fatalf("fixed %+v", v)
	}
	first := agentResult[branvil.ReadPage](t)(d.author.Read(t.Context(), branvil.CodeScanningAlerts, branviltest.Repo, jsontext.Value(`{"page_size":2}`), ""))
	second := agentResult[branvil.ReadPage](t)(d.author.Read(t.Context(), branvil.CodeScanningAlerts, branviltest.Repo, jsontext.Value(`{"page_size":2}`), *first.Continuation))
	if len(first.Items) != 2 || len(second.Items) != 1 || second.Continuation != nil {
		t.Fatalf("pages %d %d", len(first.Items), len(second.Items))
	}
}

func TestDailyFalsePositiveIsJudgedByTwoMembersAndWatched(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	// Nothing is judged before every configuration reported.
	d.waits(d.author, "analysis")
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	o := d.falsePositive()
	d.gives(d.author, o)
	tickets := d.tickets("open")
	if len(tickets) != 1 || tickets[0].At("assignee").S("name") != "rowan" || d.calls(tickets[0], "rowan") != 1 {
		t.Fatalf("tickets %v", tickets)
	}
	if v := d.waits(d.rowan, "reviewer"); len(v.Judgements) != 0 || v.Hidden != 1 {
		t.Fatalf("the reviewer saw the first judgement: %+v", v)
	}
	if err := d.give(d.author, o); err == nil {
		t.Fatal("a member judged twice")
	}
	d.gives(d.rowan, o)

	// main moves on and is analyzed again meanwhile: the judgements still hold.
	next := d.lands("other.txt", "one\n")
	d.analyze(mainRef, next, scanOpenFile, "func first")
	if v := d.waits(d.rowan, "reviewer"); v.Head != next || len(v.Judgements) != 2 {
		t.Fatalf("after another analysis: %+v", v)
	}
	d.changes()
	d.gives(d.rowan, o)
	d.changes("7 dismissed")
	if open := d.tickets("open"); len(open) != 0 {
		t.Fatalf("the ticket stays open: %v", open)
	}

	// Commits that are not analyzed yet leave it dismissed; one that takes the
	// protection away reopens it.
	d.lands("other.txt", "two\n")
	d.changes("7 dismissed")
	weaker := strings.Replace(scanOpenFile, `name == "notes"`, `name != ""`, 1)
	d.analyze(mainRef, d.lands("open.go", weaker), weaker, "func first")
	refreshGitHub(d.World)
	d.changes("7 dismissed", "7 open")
	if v := d.waits(d.author, "author"); len(v.Accepted) != 1 {
		t.Fatalf("reopened %+v", v)
	}
	if v := d.listed("open"); len(v) != 1 || len(v[0].Reopened) == 0 {
		t.Fatalf("listed %+v", v)
	}
	// The protection is back: the same grounds dismiss it again.
	d.analyze(mainRef, d.lands("open.go", scanOpenFile), scanOpenFile, "func first")
	refreshGitHub(d.World)
	d.changes("7 dismissed", "7 open", "7 dismissed")
}

func TestDailyDismissalIsComparedWithEachAnalysis(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	o := d.falsePositive()
	d.gives(d.author, o)
	d.gives(d.rowan, o)
	d.gives(d.rowan, o)
	d.changes("7 dismissed")
	// The tip was not analyzed: the newest analysis is compared all the same.
	d.lands("other.txt", "one\n")
	d.yesterday()
	refreshGitHub(d.World)
	d.changes("7 dismissed")
	d.version = "2.28.0"
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	d.yesterday()
	refreshGitHub(d.World)
	d.changes("7 dismissed", "7 open")
}

func TestDailyDisputeReachesTheOwnerOnce(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	o := d.falsePositive()
	doubt := branvil.ScanOpinion{Verdict: "undecided", Reason: "No test on Windows."}
	for range 2 {
		d.gives(d.author, o)
		d.gives(d.rowan, doubt)
		if v := d.waits(d.author, "author"); !strings.Contains(v.Again, "No test on Windows") {
			t.Fatalf("the dispute is not shown: %+v", v)
		}
	}
	d.gives(d.author, o)
	d.gives(d.rowan, doubt)
	d.waits(d.author, "owner")
	tickets := d.tickets("open")
	owner := d.OK("/me", d.Owner).S("name")
	if len(tickets) != 1 || d.calls(tickets[0], owner) != 1 {
		t.Fatalf("tickets %v", tickets)
	}
	// The next day's analysis does not ask again.
	d.analyze(mainRef, d.lands("other.txt", "one\n"), scanOpenFile, "func first")
	d.waits(d.author, "owner")
	if n := d.calls(tickets[0], owner); n != 1 {
		t.Fatalf("the owner was called %d times", n)
	}
	d.Want(201, "POST", d.RepoPath()+"/tickets/"+tickets[0].S("key")+"/comments", d.Owner, map[string]any{"body": "Windows is not affected."})
	d.waits(d.author, "author")
	// The owner dismisses it after all: GuildBotics leaves that alone.
	d.gh.SetAlert(7, "dismissed", "alice-gh", "accepted")
	refreshGitHub(d.World)
	if open := d.tickets("open"); len(open) != 0 {
		t.Fatalf("the ticket stays open: %v", open)
	}
	d.changes()
}

func TestDailyReviewerIsCalledAgainAfterADay(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	d.gives(d.author, d.falsePositive())
	refreshGitHub(d.World)
	ticket := d.tickets("open")[0]
	if n := d.calls(ticket, "rowan"); n != 1 {
		t.Fatalf("called %d times", n)
	}
	next := d.lands("other.txt", "one\n")
	d.Server.Stop()
	branviltest.EditRecords(t, branvil.Layout(d.Data).DB(), store.Landing, func(v map[string]any) {
		if scan, ok := v["code_scanning"].(map[string]any); ok {
			scan["since"] = base.FormatUTC(time.Now().Add(-25*time.Hour), time.RFC3339)
		}
	})
	d.Server = branviltest.Start(t, d.Data, d.Vault)
	// Another analysis meanwhile does not start the day anew.
	d.analyze(mainRef, next, scanOpenFile, "func first")
	refreshGitHub(d.World)
	refreshGitHub(d.World)
	if n := d.calls(ticket, "rowan"); n != 2 {
		t.Fatalf("called %d times", n)
	}
}

func TestDailyJudgementsOutliveAnUnrelatedFailure(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	d.gives(d.author, d.falsePositive())
	d.report = scanReport("TestScope", `<testcase classname="example.com/demo" name="TestScope"><failure/></testcase>`)
	d.lands("other.txt", "one\n")
	d.drain()
	if v := d.waits(d.rowan, "reviewer"); v.Rounds != 0 || v.Hidden != 1 {
		t.Fatalf("the judgement is gone: %+v", v)
	}
}

func TestTurningTheDailyModeOffClosesItsTicket(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	d.gives(d.author, d.falsePositive())
	if n := len(d.tickets("open")); n != 1 {
		t.Fatalf("%d tickets", n)
	}
	d.Server.Stop()
	file := branvil.Layout(d.Data).ConfigFile()
	text, err := os.ReadFile(file)
	if err == nil {
		err = os.WriteFile(file, []byte(strings.Replace(string(text), "daily=true", "daily=false", 1)), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	d.Server = branviltest.Start(t, d.Data, d.Vault)
	refreshGitHub(d.World)
	if open := d.tickets("open"); len(open) != 0 {
		t.Fatalf("the ticket stays open: %v", open)
	}
}

func TestDailyFixIsConfirmedByTheNextAnalysis(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	d.waits(d.author, "author")
	fixed := strings.Replace(scanOpenFile, "os.ReadFile(name)", `os.ReadFile("notes")`, 1)
	d.analyze(mainRef, d.lands("open.go", fixed), fixed)
	refreshGitHub(d.World)
	var out []branvil.ScanAlertView
	var refusal *base.ServiceError
	if err := d.read(d.author, branvil.CodeScanningAlert, `{"id":"7"}`, &out); !errors.As(err, &refusal) || !strings.Contains(fmt.Sprintf("%+v", *refusal), "code_scanning_absent") {
		t.Fatalf("the fixed alert is still judged: %+v %v", out, err)
	}
	d.changes()
}

func TestDailyAlertWaitsForAnAnalysisThatIsWhole(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	old := d.main()
	d.limit = 2
	d.analyze(mainRef, old, scanOpenFile, "func first", "func second")
	// Reading asks for nothing.
	d.waits(d.author, "analysis")
	d.limit = 8
	next := d.lands("other.txt", "one\n")
	d.analyze(mainRef, next, scanOpenFile, "func first", "func second", "func third")
	run := func(id int, commit, conclusion string) any {
		return map[string]any{"id": id, "head_sha": commit, "event": "schedule", "status": "completed", "conclusion": conclusion, "run_attempt": 1,
			"created_at": base.FormatUTC(time.Now(), time.RFC3339Nano)}
	}
	// Its results arrived, but a job failed after that.
	d.gh.Checks("daily_runs", []any{run(90, next, "failure")})
	d.waits(d.author, "analysis")
	// A rerun of an earlier commit that ends later does not replace it.
	d.gh.Checks("daily_runs", []any{run(80, old, "success"), run(90, next, "success")})
	if v := d.waits(d.author, "author"); v.Head != next || len(v.Evidence.Flows) != 3 {
		t.Fatalf("view %+v", v)
	}
	if got := d.gh.Dispatches(); len(got) != 0 {
		t.Fatalf("reading asked for %q", got)
	}
}

func TestDailyModeKeepsPullRequestsOutOfIt(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")
	o := d.falsePositive()
	d.gives(d.author, o)
	d.gives(d.rowan, o)
	d.gives(d.rowan, o)
	d.changes("7 dismissed")
	// The pull request has no analysis and changes what the dismissal rests on.
	d.Git("checkout", "-q", "-B", "weaker", "main")
	d.push("weaker", "open.go", strings.Replace(scanOpenFile, `name == "notes"`, `name != ""`, 1))
	path := landPath(d.World, int(d.OpenPull("weaker", []any{}).N("number")))
	d.drain()
	d.publish(path, "weaker")
	refreshGitHub(d.World)
	refreshGitHub(d.World)
	d.changes("7 dismissed")
	if codes := landingCodes(d.OK(path, d.Mira).Items("landing", "blockers")); slices.Contains(codes, "code_scanning") {
		t.Fatalf("the pull request waits for an analysis: %v", codes)
	}
	if got := d.gh.Dispatches(); len(got) != 0 {
		t.Fatalf("a pull request started %q", got)
	}
}
