package branvil_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"os"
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
		"run_attempt": 1, "created_at": began(time.Minute)}})
	d.gh.Checks("daily_jobs", []any{dailyJob(11, "go", "completed", "success", "r"), dailyJob(12, "python", "completed", "success", "r")})
}

// began is the time ago before now, as GitHub writes it.
func began(ago time.Duration) string { return base.FormatUTC(time.Now().Add(-ago), time.RFC3339Nano) }

func (d *dailyWorld) main() string { return d.Git("rev-parse", mainRef) }

// dailyJob is a job of the workflow, named as the matrix names it. The attempt
// is the first digit of its id; it started within the last minute.
func dailyJob(id int, category, status, conclusion, runner string) map[string]any {
	job := map[string]any{"id": id, "name": "Analyze (" + category + ")", "status": status, "conclusion": nil, "runner_name": runner, "run_attempt": id / 10,
		"started_at": began(time.Minute), "completed_at": began(-time.Minute)}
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

// The next day's run finds the pull request of each cause by its findings: one
// that takes another finding in is continued, and neither another cause nor a
// dependency update counts as work on it.
func TestDailyWorkContinuesInThePullRequestOfItsCause(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	first := []map[string]any{dailyAlert(7, "high"), dailyAlert(8, "high"), dailyAlert(71, "medium")}
	d.alerts("open", first...)
	open := func(branch, body string) string {
		t.Helper()
		d.Git("checkout", "-q", "-B", branch, "main")
		d.PushChange(branch, branch+".txt", "one\n")
		pull := d.Want(201, "POST", d.RepoPath()+"/pulls", d.Mira, map[string]any{"head": branch, "title": branch, "tickets": []any{},
			"body": body, "public_text": map[string]any{"title": branch, "body": branch}})
		return landPath(d.World, int(pull.At("pull").N("number")))
	}
	cause := open("codeql-7", "Fixes "+alertURL+"7 and "+alertURL+"8.")
	open("codeql-71", "Fixes "+alertURL+"71.")
	open("dependencies", "Updates the dependencies.")
	work := func(want ...string) {
		t.Helper()
		var got []string
		for _, item := range d.listed("open") {
			data := agentResult[[]byte](t)(json.Marshal(item))
			var v struct {
				Number uint64
				Pulls  []struct{ URL, State string }
			}
			if err := json.Unmarshal(data, &v); err != nil {
				t.Fatal(err)
			}
			line := fmt.Sprint(v.Number)
			for _, p := range v.Pulls {
				line += " " + p.URL[strings.LastIndex(p.URL, "/")+1:] + " " + p.State
			}
			got = append(got, line)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("work %q, want %q", got, want)
		}
	}
	seven := cause[strings.LastIndex(cause, "/")+1:]
	other := strconv.Itoa(agentResult[int](t)(strconv.Atoi(seven)) + 1)
	work("7 "+seven+" open", "8 "+seven+" open", "71 "+other+" open")

	// The next analysis has one more finding of the first cause.
	d.alerts("open", append(first, dailyAlert(9, "high"))...)
	work("7 "+seven+" open", "8 "+seven+" open", "9", "71 "+other+" open")
	d.Want(200, "PATCH", cause, d.Mira, map[string]any{"body": d.OK(cause, d.Mira).S("body") + " Also " + alertURL + "9."})
	work("7 "+seven+" open", "8 "+seven+" open", "9 "+seven+" open", "71 "+other+" open")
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

// A result counts only for the job that delivered it: neither the status nor a
// judgement takes one of an earlier attempt or of another run of the commit.
func TestDailyResultsBelongToTheJobThatDeliveredThem(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	head := d.main()
	d.analyze(mainRef, head, scanOpenFile, "func first")
	delivered := func(python time.Duration) {
		d.edit(mainRef, func(a map[string]any) {
			a["created_at"] = began(50 * time.Minute)
			if a["category"] == "/language:python" {
				a["created_at"] = began(python)
			}
		})
	}
	job := func(id int, category, conclusion string, ago time.Duration) any {
		job := dailyJob(id, category, "completed", conclusion, "r")
		job["started_at"], job["completed_at"] = began(ago), began(ago-15*time.Minute)
		return job
	}
	run := func(id int, conclusion string, ago time.Duration) any {
		return map[string]any{"id": id, "head_sha": head, "event": "schedule", "status": "completed", "conclusion": conclusion, "run_attempt": 1,
			"created_at": began(ago)}
	}
	first, failed := job(11, "go", "success", time.Hour), job(12, "python", "failure", time.Hour)

	// The first attempt failed after it uploaded, and the result of the second
	// is missing. The job that was not run again keeps its result.
	delivered(50 * time.Minute)
	d.gh.Checks("daily_runs", []any{run(10, "success", time.Hour)})
	d.gh.Checks("daily_jobs", []any{first, failed, job(22, "python", "success", 30*time.Minute)})
	if v := d.states("reported", "missing_result"); v.Complete {
		t.Fatalf("status %+v", v)
	}
	d.waits(d.author, "analysis")
	delivered(20 * time.Minute)
	d.states("reported", "reported")
	d.waits(d.author, "author")

	// The commit was analyzed again, without results.
	delivered(50 * time.Minute)
	d.gh.Checks("daily_runs", []any{run(20, "success", 10*time.Minute)})
	d.gh.Checks("daily_jobs", []any{job(11, "go", "success", 10*time.Minute), job(12, "python", "success", 10*time.Minute)})
	d.states("missing_result", "missing_result")
	d.waits(d.author, "analysis")

	// Results of the later run do not complete the earlier one either.
	delivered(5 * time.Minute)
	d.gh.Checks("daily_runs", []any{run(10, "success", time.Hour), run(20, "failure", 10*time.Minute)})
	d.gh.Checks("daily_jobs", []any{first, job(12, "python", "success", time.Hour)})
	d.waits(d.author, "analysis")
	// Its own do, although the later run was already waiting for it to end.
	delivered(50 * time.Minute)
	d.gh.Checks("daily_runs", []any{run(10, "success", time.Hour), run(20, "cancelled", 55*time.Minute)})
	d.waits(d.author, "author")
}

// A judged alert stays with its commit while the run of that commit is tried
// again, and a category that the settings lack is not left out.
func TestDailyJudgementWaitsForTheRetryOfItsRun(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	old := d.main()
	d.analyze(mainRef, old, scanOpenFile)
	before := d.edited
	next := d.lands("other.txt", "one\n")
	d.analyze(mainRef, next, scanOpenFile, "func first")
	d.gives(d.author, d.falsePositive())
	d.gh.Checks("analyses/"+mainRef, append(slices.Clone(before), d.edited...))
	run := func(id int, commit, status string, conclusion any, attempt int) any {
		return map[string]any{"id": id, "head_sha": commit, "event": "schedule", "status": status, "conclusion": conclusion, "run_attempt": attempt,
			"created_at": began(time.Minute)}
	}
	d.gh.Checks("daily_runs", []any{run(10, old, "completed", "success", 1), run(20, next, "in_progress", nil, 2)})
	if v := d.waits(d.rowan, "reviewer"); v.Head != next || v.Hidden != 1 {
		t.Fatalf("the judgement is gone: %+v", v)
	}

	d.gh.Checks("daily_runs", []any{run(20, next, "completed", "success", 1)})
	more := maps.Clone(d.edited[0].(map[string]any))
	more["category"] = "/language:rust"
	d.gh.Checks("analyses/"+mainRef, append(slices.Clone(d.edited), more))
	d.states("reported", "reported")
	d.gh.Checks("daily_jobs", []any{dailyJob(11, "go", "completed", "success", "r"), dailyJob(12, "python", "completed", "success", "r"),
		dailyJob(13, "rust", "completed", "failure", "r")})
	d.states("reported", "reported", "failed")
}

// The evidence is that of the run that is judged, although a later run of the
// same commit, which failed, delivered something else.
func TestDailyEvidenceIsOfTheRunThatIsWhole(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	head := d.main()
	d.analyze(mainRef, head, scanOpenFile, "func first", "func second")
	whole := d.edited
	d.analyze(mainRef, head, scanOpenFile, "func first")
	var all []any
	for i, a := range append(slices.Clone(whole), d.edited...) {
		a := a.(map[string]any)
		a["created_at"] = began(50 * time.Minute)
		if i >= len(whole) {
			a["created_at"] = began(5 * time.Minute)
		}
		all = append(all, a)
	}
	d.gh.Checks("analyses/"+mainRef, all)
	run := func(id int, conclusion string, ago time.Duration) any {
		return map[string]any{"id": id, "head_sha": head, "event": "schedule", "status": "completed", "conclusion": conclusion, "run_attempt": 1,
			"created_at": began(ago)}
	}
	d.gh.Checks("daily_runs", []any{run(10, "success", time.Hour), run(20, "failure", 10*time.Minute)})
	jobs := []any{dailyJob(11, "go", "completed", "success", "r"), dailyJob(12, "python", "completed", "success", "r")}
	for _, job := range jobs {
		job.(map[string]any)["started_at"], job.(map[string]any)["completed_at"] = began(time.Hour), began(45*time.Minute)
	}
	d.gh.Checks("daily_jobs", jobs)
	if v := d.waits(d.author, "author"); len(v.Evidence.Flows) != 2 {
		t.Fatalf("evidence %+v", v.Evidence)
	}
}

// The owner's answer about one alert says nothing about another, and an alert
// that waits for the owner does not hold up the others.
func TestDailyOwnerAnswersOneAlert(t *testing.T) {
	t.Parallel()
	d := newDailyWorld(t)
	d.alerts("open", dailyAlert(7, "high"), dailyAlert(8, "high"), dailyAlert(9, "high"))
	d.reported = []int{7, 8, 9}
	d.analyze(mainRef, d.main(), scanOpenFile, "func first")

	view := func(alert int) branvil.ScanAlertView {
		t.Helper()
		var out []branvil.ScanAlertView
		if err := d.read(d.author, branvil.CodeScanningAlert, fmt.Sprintf(`{"id":"%d"}`, alert), &out); err != nil {
			t.Fatal(err)
		}
		return out[0]
	}
	give := func(alert int, o branvil.ScanOpinion) {
		t.Helper()
		body := agentResult[[]byte](t)(json.Marshal(o))
		if _, err := d.author.JudgeDefaultAlert(t.Context(), branviltest.Repo, uint64(alert), view(alert).Head, string(body)); err != nil {
			t.Fatal(err)
		}
		refreshGitHub(d.World)
	}
	waits := func(want ...string) {
		t.Helper()
		refreshGitHub(d.World)
		if got := []string{view(7).Awaits, view(8).Awaits, view(9).Awaits}; !slices.Equal(got, want) {
			t.Fatalf("the alerts wait for %q, want %q", got, want)
		}
	}
	ask := branvil.ScanOpinion{Verdict: "undecided", Reason: "Is this file meant to be read?", OwnerDecision: true}
	give(7, d.answer(view(7).Evidence.Entries))
	give(8, ask)
	give(9, ask)
	waits("reviewer", "owner", "owner")

	owner := d.OK("/me", d.Owner).S("name")
	var asked branviltest.J
	for _, ticket := range d.tickets("open") {
		for _, c := range d.OK(d.RepoPath()+"/tickets/"+ticket.S("key")+"/comments", d.Mira).Items("items") {
			if strings.HasPrefix(c.S("body"), "@"+owner+" ") && strings.Contains(c.S("body"), alertURL+"8") {
				asked = ticket
			}
		}
	}
	d.Want(201, "POST", d.RepoPath()+"/tickets/"+asked.S("key")+"/comments", d.Owner, map[string]any{"body": "Yes, it is."})
	waits("reviewer", "author", "owner")
	if v := view(9); len(v.Judgements) != 1 {
		t.Fatalf("the judgement of the other alert is gone: %+v", v)
	}
	body := agentResult[[]byte](t)(json.Marshal(ask))
	if _, err := d.author.JudgeDefaultAlert(t.Context(), branviltest.Repo, 9, view(9).Head, string(body)); err == nil {
		t.Fatal("the other alert was judged without its answer")
	}
	// Back with a reviewer it stays on its ticket.
	give(8, d.answer(view(8).Evidence.Entries))
	waits("reviewer", "reviewer", "owner")
	if n := d.calls(asked, "rowan"); n != 1 {
		t.Fatalf("the reviewer was called %d times on the alert's ticket", n)
	}
	body = agentResult[[]byte](t)(json.Marshal(ask))
	if _, err := d.rowan.JudgeDefaultAlert(t.Context(), branviltest.Repo, 8, view(8).Head, string(body)); err != nil {
		t.Fatal(err)
	}
	// Asked again, and settled: only its own ticket closes.
	waits("reviewer", "owner", "owner")
	open := len(d.tickets("open"))
	d.gh.SetAlert(8, "dismissed", "alice-gh", "accepted")
	refreshGitHub(d.World)
	if got := len(d.tickets("open")); got != open-1 {
		t.Fatalf("%d tickets are open, want %d", got, open-1)
	}
}
