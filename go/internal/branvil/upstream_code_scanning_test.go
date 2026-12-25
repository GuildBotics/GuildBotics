package branvil_test

import (
	"fmt"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
)

func codeQLCheck(status, conclusion string) []any {
	return []any{map[string]any{"id": 70, "name": "CodeQL", "status": status, "conclusion": conclusion,
		"app": map[string]string{"slug": "github-advanced-security"}}}
}

func codeQLAlert(number int, severity, security, file string) map[string]any {
	rule := map[string]any{"id": "go/path-injection", "description": "Uncontrolled path", "severity": severity}
	if security != "" {
		rule["security_severity_level"] = security
	}
	return map[string]any{"number": number, "html_url": "https://github.test/alert", "rule": rule,
		"most_recent_instance": map[string]any{"ref": "refs/pull/1/merge", "category": "go", "commit_sha": "merge",
			"message": map[string]string{"text": "Depends on user input."}, "location": map[string]any{"path": file, "start_line": 12, "end_line": 13}}}
}

func codeQLRule(alerts, security string) []any {
	return []any{map[string]any{"type": "deletion"}, map[string]any{"type": "code_scanning", "parameters": map[string]any{
		"code_scanning_tools": []any{map[string]string{"tool": "CodeQL", "alerts_threshold": alerts, "security_alerts_threshold": security}}}}}
}

// publishedToGitHub is mira's pull request, published and blocked on GitHub.
func publishedToGitHub(t *testing.T) (*branviltest.World, *branviltest.GitHub, string, *branvil.Agent) {
	t.Helper()
	w, gh := githubAutoland(t, nil)
	gh.Checks("mergeable_state", "blocked")
	path := openAutolandPull(w, "feature")
	w.Want(200, "POST", path+"/publish", w.Owner, mergeInputFor(w.OK(path, w.Owner)))
	author := w.Service.Agent(branviltest.WS, "mira", "Mira", nil)
	t.Cleanup(author.Close)
	return w, gh, path, author
}

func TestCodeQLBlockCallsTheAuthorOncePerVerdict(t *testing.T) {
	t.Parallel()
	w, gh, path, author := publishedToGitHub(t)
	ctx := t.Context()
	url := w.OK(path, w.Mira).S("url")
	verdict := func(logs bool, want string) *branvil.Readiness {
		t.Helper()
		refreshGitHub(w)
		r := agentResult[*branvil.Readiness](t)(author.Readiness(ctx, url, logs, 100))
		if r.CodeScanning == nil || r.CodeScanning.State != want || r.CodeScanning.Head != r.Head {
			t.Fatalf("verdict %+v, want %s", r.CodeScanning, want)
		}
		return r
	}
	notices := func(count int) string {
		t.Helper()
		var bodies []string
		waitForLanding(t, w, func() bool {
			bodies = nil
			for _, c := range w.OK(path+"/comments", w.Mira).Items("items") {
				if c.S("author") == "branvil" {
					bodies = append(bodies, c.S("body"))
				}
			}
			return len(bodies) >= count
		})
		if len(bodies) != count {
			t.Fatalf("%d notices, want %d: %q", len(bodies), count, bodies)
		}
		return bodies[count-1]
	}
	called := func(want bool) {
		t.Helper()
		task := agentResult[*branvil.Task](t)(author.RefreshPullRequest(ctx, url, branvil.RunHistory{}))
		if want != (task != nil && task.TriggerReason == "pull_request_feedback") {
			t.Fatalf("author's work %+v, want %t", task, want)
		}
	}
	say := func(who, body string) {
		w.Want(201, "POST", path+"/comments", who, map[string]string{"body": body})
	}

	// None of these call the author; the count of the first notice proves it.
	gh.Checks("pull_alerts", []any{codeQLAlert(7, "error", "high", "a.go")})
	gh.Checks("branch_rules", codeQLRule("errors", "high_or_higher"))
	verdict(false, "pending")
	gh.Checks("check_runs", codeQLCheck("in_progress", ""))
	verdict(false, "pending")
	gh.Checks("check_runs", codeQLCheck("completed", "failure"))
	gh.SetPull("mergeable_state", "unstable")
	verdict(false, "not_blocking")
	gh.SetPull("mergeable_state", "blocked")
	gh.Checks("branch_rules", nil)
	verdict(false, "not_blocking")
	called(false)

	// The analysis itself succeeds; only the ruleset stops the merge.
	gh.Checks("check_runs", codeQLCheck("completed", "neutral"))
	gh.Checks("branch_rules", codeQLRule("errors", "high_or_higher"))
	gh.Checks("base_alerts", []any{codeQLAlert(4, "error", "critical", "old.go")})
	gh.Checks("pull_alerts", []any{codeQLAlert(3, "error", "medium", "low.go"), codeQLAlert(4, "error", "critical", "old.go"), codeQLAlert(7, "error", "high", "a.go")})
	gh.Checks("analyses", []any{map[string]any{"id": 5, "category": "go", "commit_sha": "older"}, map[string]any{"id": 6, "category": "go", "commit_sha": "merge"}})
	step := func(file string, line int) any {
		return map[string]any{"location": map[string]any{"message": map[string]string{"text": "step"}, "physicalLocation": map[string]any{
			"artifactLocation": map[string]string{"uri": file}, "region": map[string]int{"startLine": line}}}}
	}
	gh.Checks("sarif/6", map[string]any{"runs": []any{map[string]any{"results": []any{map[string]any{"properties": map[string]any{"github/alertNumber": 7},
		"codeFlows": []any{map[string]any{"threadFlows": []any{map[string]any{"locations": []any{step("in%20put.go", 2), step("a.go", 12)}}}}}}}}}})
	r := verdict(true, "blocking")
	if len(r.CodeScanning.Alerts) != 1 {
		t.Fatalf("alerts %+v", r.CodeScanning.Alerts)
	}
	alert := r.CodeScanning.Alerts[0]
	if alert.Number != 7 || alert.Rule != "go/path-injection" || *alert.SecuritySeverity != "high" || alert.Path != "a.go" || alert.StartLine != 12 ||
		alert.Message == "" || alert.URL == "" || strings.Join(alert.BlockedBy, ",") != "ruleset" {
		t.Fatalf("alert %+v", alert)
	}
	if alert.Paths == nil || len(*alert.Paths) != 1 || len((*alert.Paths)[0].Steps) != 2 || (*alert.Paths)[0].Steps[0].Path != "in put.go" {
		t.Fatalf("paths %+v, %v", alert.Paths, alert.PathsError)
	}
	first := notices(1)
	if !strings.Contains(first, "#7") || !strings.Contains(first, "a.go:12") || !strings.Contains(first, r.Head) || strings.Contains(first, "old.go") || strings.Contains(first, "low.go") {
		t.Fatal(first)
	}
	if blockers := w.OK(path, w.Mira).Items("landing", "blockers"); len(blockers) != 2 || blockers[1].S("code") != "code_scanning" {
		t.Fatal(blockers)
	}
	called(true)
	reviewer := w.Service.Agent(branviltest.WS, "rowan", "Rowan", nil)
	defer reviewer.Close()
	if task := agentResult[*branvil.Task](t)(reviewer.RefreshPullRequest(ctx, url, branvil.RunHistory{})); task != nil {
		t.Fatalf("another member was called: %+v", task)
	}
	gh.Checks("analyses_status", 403)
	if got := verdict(true, "blocking").CodeScanning.Alerts[0]; got.Paths != nil || got.PathsError == nil {
		t.Fatalf("an unread path passed for none: %+v", got)
	}

	// The question stands until the owner answers or dismisses the alert.
	say(w.Mira, "Owner, is this a false positive?")
	verdict(false, "blocking")
	called(false)
	say(w.Owner, "Please fix it.")
	called(true)
	say(w.Mira, "On it.")
	gh.Checks("pull_alerts", []any{codeQLAlert(3, "error", "medium", "low.go")})
	verdict(false, "not_blocking")
	notices(2)
	called(true)
	if blockers := w.OK(path, w.Mira).Items("landing", "blockers"); len(blockers) != 1 || blockers[0].S("code") != "unanswered" {
		t.Fatal(blockers)
	}
	say(w.Mira, "Approval remains.")

	// The verdict of the old head never speaks for the new one.
	gh.Checks("pull_alerts", []any{codeQLAlert(7, "error", "high", "a.go")})
	verdict(false, "blocking")
	notices(3)
	say(w.Mira, "Fixing.")
	gh.Checks("check_runs", nil)
	head := w.PushChange("feature", "feature.txt", "two\n")
	refreshGitHub(w)
	if r := agentResult[*branvil.Readiness](t)(author.Readiness(ctx, url, false, 100)); r.Head != head || r.CodeScanning != nil && r.CodeScanning.State != "pending" {
		t.Fatalf("the new head has the old verdict: %+v", r.CodeScanning)
	}
	verdict(false, "pending")
	called(false)
	gh.Checks("check_runs", codeQLCheck("completed", "neutral"))
	verdict(false, "blocking")
	if again := notices(4); !strings.Contains(again, head) {
		t.Fatal(again)
	}
	called(true)
	say(w.Mira, "Fixed the cause.")
	gh.SetPull("mergeable_state", "clean")
	verdict(false, "not_blocking")
	notices(5)
	called(true)
	say(w.Mira, "Verified.")
	if next := w.OK(path, w.Mira).S("landing", "next"); next != "owner_merge_host" {
		t.Fatalf("landing did not return to its usual verdict: %s", next)
	}
}

func TestCodeQLRequiredCheckBlocksWithItsNewAlerts(t *testing.T) {
	t.Parallel()
	w, gh, path, author := publishedToGitHub(t)
	gh.Checks("protected_contexts", []string{"CodeQL"})
	gh.Checks("check_runs", codeQLCheck("completed", "failure"))
	gh.Checks("pull_alerts", []any{codeQLAlert(9, "warning", "", "b.go")})
	refreshGitHub(w)
	scan := agentResult[*branvil.Readiness](t)(author.Readiness(t.Context(), w.OK(path, w.Mira).S("url"), false, 100)).CodeScanning
	if scan == nil || scan.State != "blocking" || strings.Join(scan.Alerts[0].BlockedBy, ",") != "required_check" {
		t.Fatalf("%+v", scan)
	}
}

func TestCodeQLUnreadableVerdictIsNeverSuccess(t *testing.T) {
	t.Parallel()
	w, gh, path, author := publishedToGitHub(t)
	url := w.OK(path, w.Mira).S("url")
	alert := []any{codeQLAlert(7, "error", "high", "a.go")}
	for _, test := range []struct {
		name, state, conclusion, security string
		alerts                            []any
		status                            any
	}{
		{"permission", "unknown", "neutral", "all", alert, 403},
		{"threshold", "unknown", "neutral", "extreme", alert, nil},
		{"unexplained failure", "unknown", "failure", "all", nil, nil},
		{"no verdict", "unknown", "timed_out", "all", alert, nil},
		{"outage", "blocking", "neutral", "all", alert, nil},
		{"outage", "blocking", "neutral", "all", alert, 503},
	} {
		gh.Checks("branch_rules", codeQLRule("all", test.security))
		gh.Checks("check_runs", codeQLCheck("completed", test.conclusion))
		gh.Checks("pull_alerts", test.alerts)
		gh.Checks("pull_alerts_status", test.status)
		refreshGitHub(w)
		scan := agentResult[*branvil.Readiness](t)(author.Readiness(t.Context(), url, false, 100)).CodeScanning
		if scan == nil || scan.State != test.state || (scan.Error != nil) != (test.state == "unknown") {
			t.Errorf("%s: %+v", test.name, scan)
		}
		p := w.OK(path, w.Mira)
		if p.Null("upstream", "error") == (test.state == "unknown" || test.status != nil) || p.S("landing", "next") == "owner_merge_host" {
			t.Errorf("%s: %v", test.name, p)
		}
	}
}

func scanVerdict(t *testing.T, w *branviltest.World, path string, author *branvil.Agent) *branvil.Readiness {
	t.Helper()
	refreshGitHub(w)
	r := agentResult[*branvil.Readiness](t)(author.Readiness(t.Context(), w.OK(path, w.Mira).S("url"), false, 100))
	if r.CodeScanning == nil {
		t.Fatal("no verdict")
	}
	return r
}

func codeQLNotices(w *branviltest.World, path string) (bodies []string) {
	for _, c := range w.OK(path+"/comments", w.Mira).Items("items") {
		if c.S("author") == "branvil" {
			bodies = append(bodies, c.S("body"))
		}
	}
	return bodies
}

// blockedByRuleset is a pull request whose author was told of alert 7.
func blockedByRuleset(t *testing.T) (*branviltest.World, *branviltest.GitHub, string, *branvil.Agent) {
	t.Helper()
	w, gh, path, author := publishedToGitHub(t)
	gh.Checks("branch_rules", codeQLRule("errors", "high_or_higher"))
	gh.Checks("check_runs", codeQLCheck("completed", "neutral"))
	gh.Checks("pull_alerts", []any{codeQLAlert(7, "error", "high", "a.go")})
	if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "blocking" {
		t.Fatalf("%+v", scan)
	}
	waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) == 1 })
	return w, gh, path, author
}

func TestCodeQLAlertsOfAnotherHeadGiveNoVerdict(t *testing.T) {
	t.Parallel()
	w, gh, path, author := blockedByRuleset(t)
	old := scanVerdict(t, w, path, author).Head
	head := w.PushChange("feature", "feature.txt", "two\n")
	at := func(ref, commit string) []any {
		alert := codeQLAlert(7, "error", "high", "a.go")
		instance := alert["most_recent_instance"].(map[string]any)
		instance["ref"], instance["commit_sha"] = ref, commit
		return []any{alert}
	}
	for _, test := range []struct {
		name, ref, commit string
		merged            any
		want              string
	}{
		{"test merge of the old head", "refs/pull/1/merge", "merge", old, "pending"},
		{"old head", "refs/pull/1/head", old, nil, "pending"},
		{"unknown commit", "refs/pull/1/merge", "gone", nil, "pending"},
		{"no commit", "refs/pull/1/merge", "", nil, "pending"},
		{"another pull request", "refs/pull/11/merge", "merge", nil, "pending"},
		{"current head", "refs/pull/1/head", head, nil, "blocking"},
		{"test merge of the current head", "refs/pull/1/merge", "merge", nil, "blocking"},
	} {
		gh.Checks("merged_head", test.merged)
		gh.Checks("pull_alerts", at(test.ref, test.commit))
		r := scanVerdict(t, w, path, author)
		if r.Head != head || r.CodeScanning.State != test.want || (len(r.CodeScanning.Alerts) > 0) != (test.want == "blocking") {
			t.Errorf("%s: %+v", test.name, r.CodeScanning)
		}
		if test.want == "pending" && (r.CodeScanning.Error == nil || len(codeQLNotices(w, path)) != 1) {
			t.Errorf("%s: %+v, %q", test.name, r.CodeScanning, codeQLNotices(w, path))
		}
	}
}

func TestCodeQLJudgesTheCurrentAlertsBesideAnOutdatedOne(t *testing.T) {
	t.Parallel()
	w, gh, path, author := publishedToGitHub(t)
	old := codeQLAlert(8, "error", "critical", "old.go")
	old["most_recent_instance"].(map[string]any)["commit_sha"] = "gone"
	alerts := []any{old, codeQLAlert(9, "error", "high", "a.go")}
	gh.Checks("pull_alerts", alerts)
	gh.Checks("branch_rules", codeQLRule("errors", "high_or_higher"))
	gh.Checks("check_runs", codeQLCheck("completed", "failure"))
	for _, state := range []string{"blocked", "behind"} {
		gh.SetPull("mergeable_state", state)
		if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "blocking" || fmt.Sprint(scan.Numbers) != "[9]" {
			t.Fatalf("%s: %+v", state, scan)
		}
	}
	// Which of the two failed the check is open, so the author is told of the
	// current one as undetermined, and not again of the failed check itself.
	waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) == 1 })
	gh.Checks("branch_rules", nil)
	gh.Checks("protected_contexts", []string{"CodeQL"})
	for _, listed := range [][]any{alerts, alerts[:1]} {
		gh.Checks("pull_alerts", listed)
		if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "unknown" || len(scan.Numbers) != 0 || len(scan.Undetermined) != len(listed)-1 {
			t.Fatalf("%+v", scan)
		}
		waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) >= 2 })
	}
	if told := codeQLNotices(w, path); len(told) != 2 || !strings.Contains(told[1], "#9") || strings.Contains(told[1], "#8") {
		t.Fatalf("%q", told)
	}
}

func TestCodeQLResultsCheckWaitsForTheOtherWorkflows(t *testing.T) {
	t.Parallel()
	w, gh, path, author := publishedToGitHub(t)
	gh.Checks("protected_contexts", []string{"CodeQL"})
	gh.Checks("pull_alerts", []any{codeQLAlert(7, "error", "high", "a.go")})
	gh.Checks("check_runs", codeQLCheck("completed", "failure"))
	gh.Checks("workflow_runs", []any{map[string]any{"id": 1, "name": "slow", "status": "in_progress"}})
	if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "pending" {
		t.Fatalf("%+v", scan)
	}
	gh.Checks("workflow_runs", nil)
	if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "blocking" {
		t.Fatalf("%+v", scan)
	}
	waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) > 0 })
	if told := codeQLNotices(w, path); len(told) != 1 || !strings.Contains(told[0], "#7") {
		t.Fatalf("%q", told)
	}
}

func TestCodeQLRequiredCheckNamesOnlyTheAlertsThatFailedIt(t *testing.T) {
	t.Parallel()
	w, gh, path, author := publishedToGitHub(t)
	gh.Checks("check_runs", codeQLCheck("completed", "failure"))
	high, medium := codeQLAlert(1, "error", "high", "a.go"), codeQLAlert(2, "error", "medium", "b.go")
	note, warning := codeQLAlert(3, "note", "", "c.go"), codeQLAlert(4, "warning", "", "d.go")
	rule := codeQLRule("errors", "high_or_higher")
	for _, test := range []struct {
		name                   string
		rules, alerts          []any
		state                  string
		blocking, undetermined string
	}{
		{"both scales with a ruleset", rule, []any{high, note}, "blocking", "1:ruleset", "3"},
		{"both scales", nil, []any{high, note}, "unknown", "", "1 3"},
		{"security scale", nil, []any{high, medium}, "blocking", "1:required_check", "2"},
		{"other scale", nil, []any{note, warning}, "blocking", "4:required_check", "3"},
		{"both reasons", rule, []any{high, medium}, "blocking", "1:ruleset+required_check", "2"},
	} {
		gh.Checks("protected_contexts", []string{"CodeQL"})
		gh.Checks("branch_rules", test.rules)
		gh.Checks("pull_alerts", test.alerts)
		scan := scanVerdict(t, w, path, author).CodeScanning
		var blocking, undetermined []string
		for _, a := range scan.Alerts {
			blocking = append(blocking, fmt.Sprintf("%d:%s", a.Number, strings.Join(a.BlockedBy, "+")))
		}
		for _, a := range scan.Undetermined {
			undetermined = append(undetermined, fmt.Sprint(a.Number))
		}
		if scan.State != test.state || strings.Join(blocking, " ") != test.blocking || strings.Join(undetermined, " ") != test.undetermined ||
			len(scan.Numbers) != len(blocking) || (scan.Error != nil) != (test.state == "unknown") {
			t.Errorf("%s: %+v", test.name, scan)
		}
	}
}

func TestCodeQLUnreadableRulesNeverClearABlock(t *testing.T) {
	t.Parallel()
	w, gh, path, author := blockedByRuleset(t)
	rule := func(kind string, parameters any) []any {
		return []any{map[string]any{"type": kind, "parameters": parameters}}
	}
	for _, test := range []struct {
		name  string
		rules []any
	}{
		{"no tools", rule("code_scanning", map[string]any{})},
		{"no parameters", []any{map[string]any{"type": "code_scanning"}}},
		{"unnamed tool", rule("code_scanning", map[string]any{"code_scanning_tools": []any{map[string]string{"alerts_threshold": "all"}}})},
		{"no thresholds", rule("code_scanning", map[string]any{"code_scanning_tools": []any{map[string]string{"tool": "CodeQL"}}})},
		{"no required checks", rule("required_status_checks", map[string]any{})},
		{"unnamed required check", rule("required_status_checks", map[string]any{"required_status_checks": []any{map[string]any{}}})},
		{"untyped rule", []any{map[string]any{}}},
	} {
		gh.Checks("branch_rules", test.rules)
		if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "unknown" || scan.Error == nil {
			t.Errorf("%s: %+v", test.name, scan)
		}
	}
	// The branch's own protection is one of the rules.
	gh.Checks("branch_rules", nil)
	gh.Checks("branch_protection", map[string]any{"protected": true})
	if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "unknown" {
		t.Errorf("unreadable protection: %+v", scan)
	}
	if told := codeQLNotices(w, path); len(told) != 1 {
		t.Fatalf("an unreadable rule cleared the block: %q", told)
	}
	gh.Checks("branch_protection", map[string]any{"protected": false})
	if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "not_blocking" {
		t.Errorf("no rule: %+v", scan)
	}
	waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) == 2 })
}

func TestCodeQLClearsABlockOnlyAfterTheNewAnalysis(t *testing.T) {
	t.Parallel()
	w, gh, path, author := blockedByRuleset(t)
	w.PushChange("feature", "feature.txt", "two\n")
	gh.Checks("pull_alerts", nil)
	for _, test := range []struct {
		name, merge string
		rules       []any
		checks      []any
		state       string
	}{
		{"running, mergeable", "clean", codeQLRule("errors", "all"), codeQLCheck("in_progress", ""), "pending"},
		{"running, unstable", "unstable", codeQLRule("errors", "all"), codeQLCheck("queued", ""), "pending"},
		{"running, no rule", "blocked", nil, codeQLCheck("in_progress", ""), "pending"},
		// GitHub allows the merge, but no analysis shows the findings are gone.
		{"no verdict", "clean", codeQLRule("errors", "all"), codeQLCheck("completed", "cancelled"), "not_blocking"},
	} {
		gh.SetPull("mergeable_state", test.merge)
		gh.Checks("branch_rules", test.rules)
		gh.Checks("check_runs", test.checks)
		if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != test.state {
			t.Errorf("%s: %+v", test.name, scan)
		}
		for _, body := range codeQLNotices(w, path)[1:] {
			if !strings.HasPrefix(body, "Checks on GitHub failed") {
				t.Errorf("%s: %q", test.name, body)
			}
		}
	}
	before := len(codeQLNotices(w, path))
	// The analysis ends between the reads of the merge state and the checks.
	gh.Checks("branch_rules", codeQLRule("errors", "all"))
	gh.Checks("pull_alerts", []any{codeQLAlert(7, "error", "high", "a.go")})
	gh.Checks("check_runs", codeQLCheck("in_progress", ""))
	scanVerdict(t, w, path, author)
	gh.Checks("check_runs", codeQLCheck("completed", "neutral"))
	gh.Checks("mergeable_state_after_checks", "blocked")
	if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "blocking" {
		t.Fatalf("an earlier merge state cleared the findings: %+v", scan)
	}
	waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) == before+1 })
	before++
	gh.Checks("mergeable_state_after_checks", nil)
	gh.SetPull("mergeable_state", "clean")
	gh.Checks("pull_alerts", nil)
	gh.Checks("check_runs", codeQLCheck("completed", "success"))
	for range 3 {
		if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "not_blocking" {
			t.Fatalf("%+v", scan)
		}
	}
	waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) > before })
	if told := codeQLNotices(w, path); len(told) != before+1 {
		t.Fatalf("%q", told)
	}
}

func TestCodeQLFailureWithoutANamedCauseResumesTheAuthorOnce(t *testing.T) {
	t.Parallel()
	high, medium := codeQLAlert(1, "error", "high", "a.go"), codeQLAlert(2, "error", "medium", "b.go")
	note := codeQLAlert(3, "note", "", "c.go")
	for _, test := range []struct {
		name, conclusion string
		status           any
		// Each list of alerts is a verdict the author is told of once.
		alerts [][]any
		told   string
	}{
		{"undetermined alerts", "failure", nil, [][]any{{high, medium, note}, {medium, note}}, "a.go:12"},
		{"unreadable alerts", "failure", 403, [][]any{{high}}, "Checks on GitHub failed"},
		{"unlisted alerts", "failure", nil, [][]any{nil}, "Checks on GitHub failed"},
		{"no results", "timed_out", nil, [][]any{nil}, "Checks on GitHub failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w, gh, path, author := publishedToGitHub(t)
			url := w.OK(path, w.Mira).S("url")
			told := 0
			// verdict syncs repeatedly: one more notice calls the author once.
			verdict := func(state string) string {
				t.Helper()
				told++
				for range 3 {
					if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != state {
						t.Fatalf("%+v, want %s", scan, state)
					}
					waitForLanding(t, w, func() bool { return len(codeQLNotices(w, path)) >= told })
				}
				notices := codeQLNotices(w, path)
				if len(notices) != told {
					t.Fatalf("%d notices, want %d: %q", len(notices), told, notices)
				}
				if task := agentResult[*branvil.Task](t)(author.RefreshPullRequest(t.Context(), url, branvil.RunHistory{})); task == nil || task.TriggerReason != "pull_request_feedback" {
					t.Fatalf("the author was not called: %+v", task)
				}
				w.Want(201, "POST", path+"/comments", w.Mira, map[string]string{"body": "Owner, please decide."})
				return notices[told-1]
			}
			gh.Checks("protected_contexts", []string{"CodeQL"})
			// Another check fails first, which does not hide the failure of CodeQL.
			gh.Checks("check_runs", append(codeQLCheck("in_progress", ""), map[string]any{"id": 71, "name": "lint", "status": "completed", "conclusion": "failure"}))
			if notice := verdict("pending"); strings.Contains(notice, "CodeQL") {
				t.Fatal(notice)
			}
			gh.Checks("check_runs", codeQLCheck("completed", test.conclusion))
			gh.Checks("pull_alerts_status", test.status)
			for i, alerts := range test.alerts {
				gh.Checks("pull_alerts", alerts)
				if notice := verdict("unknown"); i == 0 && !strings.Contains(notice, test.told) {
					t.Fatal(notice)
				}
			}
			// The owner dismisses the alerts of the same head. The check follows
			// later, and the merge still waits for an approval.
			gh.Checks("pull_alerts", nil)
			if scan := scanVerdict(t, w, path, author).CodeScanning; scan.State != "unknown" {
				t.Fatalf("%+v", scan)
			}
			gh.Checks("check_runs", codeQLCheck("completed", "success"))
			if notice := verdict("not_blocking"); strings.HasPrefix(notice, "Checks on GitHub failed") {
				t.Fatal(notice)
			}
		})
	}
}
