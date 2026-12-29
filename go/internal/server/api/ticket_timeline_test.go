package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/envtest"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/servertest"
	"guildbotics/go/internal/wire"
)

func TestCodeHostRegistersAgentsAlreadyInTheWorkspace(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.add(t, agentSetup("sora"))
	f.API.AttachCodeHost(schedulerBranvil{world.Service})
	world.Want(201, "POST", world.RepoPath()+"/tickets", world.Owner, map[string]any{"title": "Assigned", "assignee": "sora"})
}

func TestTicketTimelineCountsInteractiveWorkWithoutReads(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	ticket := func(title string) string {
		return world.Want(201, "POST", world.RepoPath()+"/tickets", world.Owner, map[string]any{
			"title": title, "lane": "in_progress",
		}).S("url")
	}
	worked, readOnly, linked := ticket("Worked"), ticket("Read only"), ticket("Linked to PR")
	world.PushChange("feature", "work.txt", "changed\n")
	pull := world.OpenPull("feature", []map[string]any{{"url": linked}})
	day := must(time.Parse(time.RFC3339Nano, pull.S("created_at"))).UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	started := day.Add(24*time.Hour - 5*time.Minute)
	now := started
	f := newSetupFixture(t, servertest.Options{Now: func() time.Time { return now }})
	f.init(t, map[string]any{"services": map[string]any{
		"ticket_service":       map[string]any{"name": "branvil"},
		"code_hosting_service": map[string]any{"name": "branvil"},
	}})
	f.add(t, agentSetup("mira"))
	f.API.AttachCodeHost(schedulerBranvil{world.Service})
	if err := world.Service.App.RegisterExecutionRoot(f.Workspace(), branviltest.WS); err != nil {
		t.Fatal(err)
	}
	workspace := f.result(t, "GET", "/health", nil, 200)["workspace_id"].(string)
	call := func(stdin string, args ...string) {
		t.Helper()
		request := protocol.MemberRequest{
			Version: base.BuildVersion(), WorkspaceID: workspace,
			InteractiveHost: "fixture-client", InteractiveThreadKey: "conversation",
			Arguments: append(args, "--person", "mira"), Stdin: stdin,
		}
		result := memberResult(t, f.request(t, "POST", "/member/run", request, 200))
		if result.ExitCode != 0 {
			t.Fatalf("%v: %s", args, result.Stderr)
		}
	}
	read := func(day time.Time, focus string) []any {
		t.Helper()
		query := url.Values{"start": {day.Format(time.RFC3339)}, "end": {day.Add(24 * time.Hour).Format(time.RFC3339)}}
		if focus != "" {
			query.Set("ticket", focus)
		}
		return diagnosticRows(t, f.result(t, "GET", "/ticket-timeline?"+query.Encode(), nil, 200)["tickets"])
	}

	call("", "ticket", "read", "--resource", "tickets", "--subject", readOnly)
	now = now.Add(time.Minute)
	call("", "pr", "read", "--resource", "pull_requests", "--subject", pull.S("url"))
	if rows := read(day, ""); len(rows) != 0 {
		t.Errorf("tickets after read-only commands: %v", rows)
	}
	now = now.Add(time.Minute)
	call("Work on this ticket", "ticket", "comment", "--url", worked, "--content-stdin")
	lastWork := now
	now = now.Add(time.Minute)
	call("", "ticket", "read", "--resource", "tickets", "--subject", worked)

	rows := read(day, "")
	if len(rows) != 1 {
		t.Errorf("tickets after writing and rereading: %v", rows)
	}
	tomorrow := day.Add(24 * time.Hour)
	now = tomorrow.Add(time.Minute)
	other := ticket("Next day")
	call("Work after midnight", "ticket", "comment", "--url", other, "--content-stdin")
	next := read(tomorrow, "")
	if len(next) != 1 {
		t.Errorf("tickets after midnight: %v", next)
	}
	checkBar := func(rows []any, target string, from, to time.Time) {
		t.Helper()
		bars := diagnosticRows(t, diagnosticRow(t, rows, "url", target)["work"])
		if len(bars) != 1 {
			t.Fatalf("interactive work bars: %v", bars)
		}
		bar := diagnosticFields(t, bars[0])
		if bar["mode"] != "interactive" ||
			!must(time.Parse(time.RFC3339Nano, bar["started_at"].(string))).Equal(from) ||
			!must(time.Parse(time.RFC3339Nano, bar["ended_at"].(string))).Equal(to) {
			t.Errorf("work bar = %v, want interactive work from %v to %v", bar, from, to)
		}
	}
	checkBar(next, other, lastWork, now)
	checkBar(read(day, ""), worked, started, lastWork)
	checkBar(read(tomorrow, worked), worked, started, lastWork)
	for _, kind := range []string{"target.recorded", "member.command.finished"} {
		inspections := map[string]bool{}
		for _, record := range diagnostics(t, f.Fixture, kind) {
			attrs := diagnosticFields(t, record["attributes"])
			if attrs["target.action"] == "inspected" {
				inspections[attrs["target.url"].(string)] = true
			}
		}
		for _, target := range []string{readOnly, pull.S("url"), worked} {
			if !inspections[target] {
				t.Errorf("%s missing inspected target %s", kind, target)
			}
		}
	}
}

func TestTicketTimelineJoinsRunsReviewsAndCIThroughBranvil(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	now := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	f := newSetupFixture(t, servertest.Options{Now: func() time.Time { return now }})
	f.init(t, nil)
	for _, person := range []string{"mira", "rowan"} {
		f.add(t, agentSetup(person))
	}
	readPath := "/ticket-timeline"
	wantConfigCode(t, f.result(t, "GET", readPath, nil, 503), "branvil_stopped")
	// Only the timeline reader uses this git path. Background landing checks
	// run against the same store with the service's own git executable.
	git := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\n: > \"$0.called\"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(git + ".called"); !os.IsNotExist(err) {
			t.Error("timeline invoked git")
		}
	})
	reader := branvil.NewApp(world.Service.Config, world.URL, world.Service.Store, world.Vault, git)
	t.Cleanup(reader.Close)
	f.API.AttachCodeHost(schedulerBranvil{&branvil.Service{App: reader}})
	if err := reader.RegisterExecutionRoot(f.Workspace(), "acme"); err != nil {
		t.Fatal(err)
	}
	ticket := func(title, lane string) string {
		return world.Want(201, "POST", world.RepoPath()+"/tickets", world.Owner, map[string]any{
			"title": title, "lane": lane, "assignee": "mira",
		}).S("url")
	}
	first, ciOnly, unstarted := ticket("Timeline", "in_progress"), ticket("CI only", "in_progress"), ticket("Only touched", "ready")
	runner := branviltest.NewRunner(world, "runner1")
	parent := world.PushChange("parent", ".guildbotics-ci.toml", branviltest.Pipeline("test"))
	world.OpenPull("parent", []any{})
	if code, result := runner.Finish(runner.ClaimHead(parent), "failure"); code != 200 {
		t.Fatalf("%d %v", code, result)
	}
	world.PushChange("ticket/1", "first.txt", "first head\n")
	links := []map[string]any{{"url": first, "closes": true}, {"url": ciOnly, "closes": false}, {"url": unstarted, "closes": false}}
	pull := world.OpenPull("ticket/1", links)
	comment := world.Want(201, "POST", world.PullPath(2)+"/comments", world.Rowan, map[string]string{"body": "Question"})
	review := world.Want(201, "POST", world.PullPath(2)+"/reviews", world.Rowan, map[string]any{
		"verdict": "approve", "body": "checked", "commit": pull.S("head_sha"),
	})
	job := runner.ClaimHead(pull.S("head_sha"))
	if code, result := runner.Finish(job, "failure"); code != 200 {
		t.Fatalf("%d %v", code, result)
	}
	second := world.PushChange("ticket/1", "next.txt", "second head\n")
	started := now.Add(-30 * time.Minute).Format(time.RFC3339Nano)
	paused := now.Add(-20 * time.Minute).Format(time.RFC3339Nano)
	resumed := now.Add(-10 * time.Minute).Format(time.RFC3339Nano)
	finished := now.Format(time.RFC3339Nano)
	incidental := ticket("Comment only", "in_progress")
	runs := observability.OpenRunStore(f.Workspace())
	writes := base.NewSharedWrites(filepath.Join(f.Root, "identity"), f.Workspace())
	if err := writes.Transaction(func(w *base.Writer) error {
		if _, err := runs.Start(w, observability.RunRecord{RunID: "routine-run", WorkKind: "command", ExecutionMode: observability.Autonomous,
			MemberID: "mira", DeviceID: "fixture", Source: "routine", StartedAt: started, Status: observability.Running}, observability.Redactor{}); err != nil {
			return err
		}
		if _, err := observability.OpenActivityEvents(f.Workspace()).Record(w, map[string]any{"type": "ticket.comment", "trace_id": "routine-run", "timestamp": resumed, "person_id": "mira",
			"attributes": map[string]any{"target.url": incidental, "target.kind": "ticket", "target.action": "commented"}}, observability.Redactor{}); err != nil {
			return err
		}
		for _, example := range [][4]string{{"author-run", "mira", pull.S("url"), "pull_request"}, {"review-run", "rowan", pull.S("url"), "pull_request"}} {
			record, err := runs.Start(w, observability.RunRecord{RunID: example[0], WorkKind: example[3], ExecutionMode: observability.Autonomous,
				MemberID: example[1], DeviceID: "fixture", Source: "routine", StartedAt: started, Status: observability.Running,
				Attributes: map[string]string{"target.url": example[2], "target.kind": example[3], "target.label": "1", "target.title": example[0]},
			}, observability.Redactor{})
			if err != nil {
				return err
			}
			if record.RunID == "author-run" {
				if _, err := runs.Finish(w, record.RunID, observability.RunFinish{State: observability.Deferred, Now: paused}, observability.Redactor{}); err != nil {
					return err
				}
				record.StartedAt = resumed
				if _, err := runs.Start(w, record, observability.Redactor{}); err != nil {
					return err
				}
			}
			if record.RunID == "review-run" {
				_, err = runs.Finish(w, record.RunID, observability.RunFinish{State: observability.Succeeded, Now: finished}, observability.Redactor{})
				if err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"start": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "end": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	list := world.OK(world.PullPath(2)+"/attempts", world.Mira)
	if len(list.Items()) != 2 || list.S(0, "sha") != pull.S("head_sha") || list.S(1, "sha") != second {
		t.Errorf("unexpected pull attempts %v", list)
	}
	answer := f.result(t, "GET", readPath+"?"+query, nil, 200)
	summary := diagnosticFields(t, answer["summary"])
	if summary["closed_tickets"] != float64(0) || summary["merged_pulls"] != float64(0) {
		t.Fatal(summary)
	}
	rows := diagnosticRows(t, answer["tickets"])
	if len(rows) != 2 {
		t.Fatalf("tickets %v", rows)
	}
	for _, target := range []string{first, ciOnly} {
		row := diagnosticRow(t, rows, "url", target)
		focused := f.result(t, "GET", readPath+"?"+query+"&ticket="+url.QueryEscape(target), nil, 200)
		if focused["summary"] != nil || !reflect.DeepEqual(focused["tickets"], []any{row}) {
			t.Fatalf("focused timeline %v", focused)
		}
		pr := diagnosticRow(t, row["pulls"], "url", pull.S("url"))
		attempts := diagnosticRows(t, diagnosticRow(t, pr["jobs"], "name", "test")["attempts"])
		if pr["person_id"] != "mira" || len(attempts) != 2 ||
			diagnosticRow(t, attempts, "sha", pull.S("head_sha"))["runner"] != "runner1" {
			t.Fatalf("pull with CI %v", pr)
		}
		queued := diagnosticRow(t, attempts, "sha", second)
		if queued["created_at"] == nil || queued["started_at"] != nil {
			t.Fatalf("pull with CI %v", pr)
		}
		if event := diagnosticRow(t, row["events"], "kind", "comment"); event["person_id"] != "rowan" || event["url"] != comment.S("url") {
			t.Fatal(event)
		}
		if event := diagnosticRow(t, row["events"], "kind", "review"); event["verdict"] != "approve" || event["person_id"] != "rowan" || !strings.Contains(event["url"].(string), review.S("id")) {
			t.Fatal(event)
		}
		if target == first {
			work := diagnosticRows(t, pr["work"])
			if len(work) != 2 {
				t.Fatal(work)
			}
			before, after := diagnosticFields(t, work[0]), diagnosticFields(t, work[1])
			if !must(time.Parse(time.RFC3339Nano, before["ended_at"].(string))).Equal(must(time.Parse(time.RFC3339Nano, paused))) ||
				!must(time.Parse(time.RFC3339Nano, after["started_at"].(string))).Equal(must(time.Parse(time.RFC3339Nano, resumed))) ||
				before["outcome"] != "deferred" || before["running"] == true || after["running"] != true ||
				before["trace_id"] != "author-run" || after["trace_id"] != "author-run" || after["title"] != "author-run" {
				t.Fatal(work)
			}
			diagnosticRow(t, pr["reviews"], "trace_id", "review-run")
		}
	}
	for _, invalid := range []string{"", pull.S("url"), "https://example.org/tickets/1"} {
		f.result(t, "GET", readPath+"?ticket="+url.QueryEscape(invalid), nil, 422)
	}
	f.result(t, "GET", readPath+"?ticket="+url.QueryEscape(first)+"&ticket="+url.QueryEscape(ciOnly), nil, 422)
	pastEnd := must(time.Parse(time.RFC3339Nano, paused)).Add(time.Microsecond)
	pastQuery := url.Values{"start": {now.Add(-2 * time.Hour).Format(time.RFC3339Nano)}, "end": {pastEnd.Format(time.RFC3339Nano)}}.Encode()
	past := diagnosticRow(t, f.result(t, "GET", readPath+"?"+pastQuery, nil, 200)["tickets"], "url", first)
	current := diagnosticRow(t, rows, "url", first)
	if pastPull, currentPull := diagnosticRow(t, past["pulls"], "url", pull.S("url")), diagnosticRow(t, current["pulls"], "url", pull.S("url")); !reflect.DeepEqual(pastPull["work"], currentPull["work"]) {
		t.Fatal("historical window changed the wait", pastPull["work"], currentPull["work"])
	}

	wantConfigCode(t, f.result(t, "GET", readPath+"?start=2026-12-02&end=2026-12-01", nil, 400), "invalid_ticket_timeline_range")
}

func TestWorkspaceHubAndCommandChangesShareSSEWithoutReplay(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	f := newSetupFixture(t, servertest.Options{Guest: envtest.Guest(func(context.Context, environment.Entry) (wire.CommandReplyJson, error) {
		return wire.CommandReplyJson{TextOutput: "private result"}, nil
	})})
	f.init(t, nil)
	f.add(t, agentSetup("mira"))
	pkg := must(filepath.Abs("../../../../guildbotics"))
	runFixtureIn(t, f.Fixture, pkg)
	f.API.AttachCodeHost(schedulerBranvil{world.Service})
	f.result(t, "POST", "/hub-status", map[string]any{"clear": true}, 200)
	endpoint := world.URL + "/api/v1/events"
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	request := func() *http.Request {
		return must(http.NewRequestWithContext(ctx, "GET", endpoint, nil))
	}
	res, err := http.DefaultClient.Do(request())
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal(res.StatusCode)
	}
	authorized := request()
	authorized.Header.Set("Authorization", "Bearer "+world.Owner)
	res, err = http.DefaultClient.Do(authorized)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(res.Status)
	}
	// Switch away and back, then publish one device phase and one command.
	other := filepath.Join(f.Root, "other")
	replaceFixtureFile(t, filepath.Join(other, ".guildbotics", "config", "team", "project.yml"), "language: en\n")
	f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": other}, 200)
	f.result(t, "POST", "/workspace", map[string]any{"workspace_dir": f.Workspace()}, 200)
	f.result(t, "POST", "/hub-status", map[string]any{"clear": true}, 200)
	run := f.result(t, "POST", "/commands/run", map[string]any{"command": probe, "person": member}, 200)
	if run["output"] != "private result" {
		t.Fatal(run)
	}
	var got []string
	reader := bufio.NewScanner(res.Body)
	for len(got) < 5 && reader.Scan() {
		if data, ok := strings.CutPrefix(reader.Text(), "data: "); ok {
			var change struct {
				Kind, Path, ID string
				Actor          any
			}
			if err := json.Unmarshal([]byte(data), &change); err != nil || change.ID != "" || change.Actor != nil || strings.Contains(data, "private result") {
				t.Fatalf("change %s: %v", data, err)
			}
			got = append(got, fmt.Sprintf("%s:%s", change.Kind, change.Path))
		}
	}
	want := []string{"workspace.changed:workspace", "workspace.changed:workspace", "hub_status_changed:hub", "command:commands", "command:commands"}
	if !slices.Equal(got, want) {
		t.Fatalf("notices %v, want %v (%v)", got, want, reader.Err())
	}
	world.Service.Events.Close()
	for reader.Scan() {
		if strings.HasPrefix(reader.Text(), "data: ") {
			t.Fatalf("extra SSE frame %s", reader.Text())
		}
	}
	if err := reader.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestTicketTimelineShowsUpstreamChecksAndTheActualMergeWait(t *testing.T) {
	gh := branviltest.NewGitHub(t)
	world := branviltest.NewWorld(t, func(data string) {
		gh.Configure(data)
		file := branvil.Layout(data).ConfigFile()
		replaceFixtureFile(t, file, strings.Replace(string(fileBytes(t, file)), "[upstream]", "[upstream]\nchecks_registration_secs=0", 1))
	})
	gh.Seed(world)
	for _, account := range [][3]string{{"alice", "fixture-reader", "alice-gh"}, {"mira", "fixture-writer", "mira-bot"}} {
		gh.Account(account[1], account[2])
		world.Want(200, "PUT", "/members/"+account[0]+"/accounts/github", world.Owner, map[string]string{"token": account[1]})
	}
	world.Want(200, "PUT", world.RepoPath()+"/upstream", world.Owner, map[string]any{"provider": "github", "repository": branviltest.GitHubRepo})
	f := newSetupFixture(t, servertest.Options{})
	f.init(t, nil)
	f.API.AttachCodeHost(schedulerBranvil{world.Service})
	if err := world.Service.App.RegisterExecutionRoot(f.Workspace(), "acme"); err != nil {
		t.Fatal(err)
	}
	ticket := world.Want(201, "POST", world.RepoPath()+"/tickets", world.Owner, map[string]any{"title": "GitHub timeline", "lane": "in_progress"}).S("url")
	head := world.PushChange("feat", "work.txt", "changed\n")
	pull := world.OpenPull("feat", []map[string]any{{"url": ticket}})
	world.Want(200, "POST", world.PullPath(1)+"/publish", world.Owner, map[string]any{"expected_head": head, "expected_base": pull.S("base_sha")})
	published := must(time.Parse(time.RFC3339Nano, world.OK(world.PullPath(1), world.Owner).S("upstream", "published_at")))
	at := func(minute int) string {
		return published.Add(time.Duration(minute) * time.Minute).UTC().Format(time.RFC3339)
	}
	check := func(id int, result string, start, end int) map[string]any {
		return map[string]any{"id": id, "name": "clippy-macos", "status": "completed", "conclusion": result, "started_at": at(start), "completed_at": at(end)}
	}
	refresh := func() { world.Want(200, "POST", world.RepoPath()+"/upstream/refresh", world.Mira, nil) }
	read := func() map[string]any {
		q := url.Values{"start": {at(0)}, "end": {at(30)}}.Encode()
		body := f.result(t, "GET", "/ticket-timeline?"+q, nil, 200)
		row := diagnosticRow(t, body["tickets"], "url", ticket)
		return diagnosticFields(t, diagnosticRow(t, row["pulls"], "url", pull.S("url"))["upstream"])
	}
	failed := check(1, "failure", 1, 2)
	passed := check(2, "success", 4, 9)
	checkPath := "/repos/octo/demo/commits/" + head + "/check-runs?"
	gh.Checks(checkPath, []any{failed})
	refresh()
	row := read()
	if row["host"] != "GitHub" || row["merge_wait"] != nil || len(diagnosticRows(t, row["checks"])) != 1 {
		t.Fatal(row)
	}
	gh.Checks(checkPath, []any{passed})
	gh.Checks(checkPath+"all", []any{failed, passed})
	refresh()
	row = read()
	wait := diagnosticFields(t, row["merge_wait"])
	if strings.ReplaceAll(wait["started_at"].(string), "+00:00", "Z") != at(9) || wait["ended_at"] != nil {
		t.Fatal(wait)
	}
	merged := gh.RepoGit("commit-tree", gh.RepoGit("rev-parse", head+"^{tree}"), "-p", "refs/heads/main", "-m", "merged")
	gh.SetPull("merged", true)
	gh.SetPull("state", "closed")
	gh.SetPull("merged_at", at(21))
	gh.SetPull("merge_commit_sha", merged)
	gh.RepoGit("update-ref", "refs/heads/main", merged)
	refresh()
	row = read()
	wait = diagnosticFields(t, row["merge_wait"])
	if strings.ReplaceAll(wait["started_at"].(string), "+00:00", "Z") != at(9) ||
		strings.ReplaceAll(wait["ended_at"].(string), "+00:00", "Z") != at(21) || len(diagnosticRows(t, row["checks"])) != 2 {
		t.Fatal(row)
	}
}
