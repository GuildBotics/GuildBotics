package branvil

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
)

func TestAgentScopeMatchesTheFrozenPathAndCaseFoldContract(t *testing.T) {
	t.Parallel()
	for _, ns := range []string{"GuildBotics", "group/nested", "a-b.c_d"} {
		a := &Agent{workspace: ns}
		for _, leaf := range []string{"repository", "a-b.c_d", "...", "0"} {
			for _, path := range []string{ns + "/" + leaf, strings.ToUpper(ns + "/" + leaf)} {
				if err := a.CheckPush(path); err != nil {
					t.Errorf("%q scope %q: %v", ns, path, err)
				}
			}
			for _, path := range []string{"other/" + leaf, ns + "/child/" + leaf, ns + "-other/" + leaf} {
				if err := a.CheckPush(path); !errors.Is(err, base.ErrServiceOutOfScope) {
					t.Errorf("%q scope %q: %v", ns, path, err)
				}
			}
		}
	}
	a := &Agent{workspace: "group"}
	for _, path := range []string{"group", "", "/group/repo", "group/repo/", "group//repo", "group/../repo", "group/./repo",
		"group/..", "group/.", "group/%2e%2e", "group/repo?x", "group/repo#x", "group/repo\\other", "group/日本",
		"group/repo\n", "group/repo\x00", "https://host/group/repo"} {
		if ValidAgentRepository(path) || !errors.Is(a.CheckPush(path), base.ErrServiceOutOfScope) {
			t.Errorf("invalid path %q was accepted", path)
		}
	}
	for _, ns := range []string{"", "/group", "group/", ".", "..", "group//nested", "group/..", "日本", "group\n"} {
		if err := (&Agent{workspace: ns}).CheckPush("group/repo"); !errors.Is(err, base.ErrServiceOutOfScope) {
			t.Errorf("malformed namespace %q: %v", ns, err)
		}
	}
	for _, test := range [][2]string{{"K", "k/repo"}, {"ſ", "s/repo"}, {"Straße", "strasse/repo"}} {
		a := &Agent{workspace: test[0]}
		if a.CheckPush(test[1]) != nil || !errors.Is(a.CheckPush(test[1]+"/child"), base.ErrServiceOutOfScope) {
			t.Errorf("case fold %q scope %q", test[0], test[1])
		}
	}
	for ch := range rune(128) {
		literal := ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || strings.ContainsRune("_.-", ch)
		leaf, parent := "group/a"+string(ch)+"b", "a"+string(ch)+"b/repo"
		if ValidAgentRepository(leaf) != (literal || ch == '/') || ValidAgentRepository(parent) != (literal || ch == '/') ||
			(a.CheckPush(leaf) == nil) != literal {
			t.Errorf("ASCII %d accepted incorrectly", ch)
		}
	}
}

func TestAgentErrorPreservesTheLocaleKeyClassAndSafeArguments(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err         error
		key         string
		args        map[string]string
		unavailable bool
	}{
		{errUnauthorized(), "authentication", map[string]string{}, false},
		{errNotFound("missing"), "not_found", map[string]string{"message": "missing"}, false},
		{errUnsupported("external"), "unsupported", map[string]string{"message": "external"}, false},
		{errClosesForeign("scope/repo", "url"), "closes_foreign", map[string]string{"repository": "scope/repo", "url": "url"}, false},
		{errConflictCode("head_moved", "private to service"), "head_moved", map[string]string{}, false},
		{errUnavailable("waiting"), "refused", map[string]string{"operation": "check", "status": "503", "code": "unavailable", "message": "waiting"}, true},
		{newError(http.StatusConflict, "unknown", strings.Repeat("語", 501)), "refused",
			map[string]string{"operation": "check", "status": "409", "code": "unknown", "message": strings.Repeat("語", 500)}, false},
	} {
		err := agentError(c.err, "check")
		var e *base.ServiceError
		if !errors.As(err, &e) || e.Key() != "integrations.branvil.api."+c.key || !reflect.DeepEqual(e.Args(), c.args) || e.IsUnavailable() != c.unavailable {
			t.Errorf("mapped error %v, want %s", err, c.key)
		}
	}
	if !errors.Is(agentError(errInvalidCursor(), "read"), base.ErrServiceInvalidContinuation) ||
		!errors.Is(agentError(context.Canceled, "read"), context.Canceled) {
		t.Fatal("a cursor error or cancellation changed class")
	}
}

func TestAgentCommentableLinesCoverBothSidesAndHunkOffsets(t *testing.T) {
	t.Parallel()
	patch := "header\n@@ -1,2 +1,2 @@\n old\n-removed\n+added\n\\ No newline at end of file\n@@ -8 +10 @@\n+next"
	got, err := commentableLines(patch)
	want := []CommentableLine{{1, "RIGHT", ptr(uint64(1)), ptr(uint64(1))}, {2, "LEFT", ptr(uint64(2)), nil},
		{2, "RIGHT", nil, ptr(uint64(2))}, {10, "RIGHT", nil, ptr(uint64(10))}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("lines %+v, error %v", got, err)
	}
}

func TestAgentLogBudgetKeepsUnicodeSuffixesAndDropsEvidenceBeforeLogs(t *testing.T) {
	t.Parallel()
	fixture := func(tail string) *Readiness {
		log := FailedLog{JobID: "1", Name: "ci", Conclusion: "failure", ArtifactNames: []string{},
			Log: tail, LogBytes: len(tail), TailLimitBytes: MaxAgentLogTail}
		return &Readiness{Target: WorkTarget{Kind: "pull_request", URL: "local:pr/1", Title: "PR 🦀", Label: "!1"},
			pullChecks: &pullChecks{Head: "head", Checks: []CICheck{}, Required: ptr(HeadChecksPassed), RequiredNames: []string{}},
			FailedLogs: ptr([]FailedLog{log, log})}
	}
	for _, tail := range []string{strings.Repeat("🦀日本\"\\\n\x00", MaxAgentLogTail), strings.Repeat("a", MaxAgentPageBytes),
		"", "line 🦀\n\"\\"} {
		result := fixture(tail)
		if err := fitAgentLogTails(result); err != nil {
			t.Fatal(err)
		}
		page, err := agentDetail(result, &result.Target)
		if err != nil {
			t.Fatal(err)
		}
		size, err := agentJSONSize(page)
		if err != nil || size > MaxAgentPageBytes {
			t.Fatalf("page size %d: %v", size, err)
		}
		for _, log := range *result.FailedLogs {
			short := len(tail) < MaxAgentLogTail
			if !strings.HasSuffix(tail, log.Log) || tail != "" && log.Log == "" ||
				log.LogBytes != len(log.Log) || short && (log.Truncated || log.Log != tail || log.TailLimitBytes != MaxAgentLogTail) ||
				!short && (!log.Truncated || log.TailLimitBytes > log.LogBytes) {
				t.Fatalf("invalid tail: %d of %d bytes, truncated=%v", log.LogBytes, len(tail), log.Truncated)
			}
		}
	}
	result := fixture("tail")
	logs := *result.FailedLogs
	logs[0].Name = strings.Repeat("🦀", MaxAgentPageBytes)
	if err := fitAgentLogTails(result); !errors.Is(err, base.ErrServiceResponseTooLarge) {
		t.Fatalf("oversized log metadata %v", err)
	}
	result = fixture("tail")
	logs = *result.FailedLogs
	logs[0].Evidence = &JobEvidence{SHA: "head", Runner: ptr(strings.Repeat("🦀", MaxAgentPageBytes/8))}
	logs[1].Evidence = &JobEvidence{SHA: "head"}
	if err := fitAgentLogTails(result); err != nil {
		t.Fatal(err)
	}
	if !logs[0].EvidenceTruncated || logs[0].Evidence != nil || logs[1].Evidence.SHA != "head" ||
		!slices.Equal([]string{logs[0].Log, logs[1].Log}, []string{"tail", "tail"}) {
		t.Fatal("large evidence displaced the log tails")
	}
}

func TestAgentRemoteAndCanonicalAddressesUseTheServiceOrigin(t *testing.T) {
	t.Parallel()
	a := &Agent{app: &App{BaseURL: "http://127.0.0.1:7878"}}
	repo := "group/a-b.c_d"
	clone, err := a.CloneURL(repo)
	if err != nil || clone != "http://127.0.0.1:7878/git/group/a-b.c_d.git" {
		t.Fatalf("clone URL %q: %v", clone, err)
	}
	for _, remote := range []string{clone, strings.TrimSuffix(clone, ".git"), " " + clone + " "} {
		if got, ok := a.RepositoryFromRemote(remote); !ok || got != repo {
			t.Errorf("remote %q gives %q, %v", remote, got, ok)
		}
	}
	for _, remote := range []string{clone + "?raw", strings.ReplaceAll(clone, "7878", "7879"), "ssh://127.0.0.1/git/group/repo.git"} {
		if got, ok := a.RepositoryFromRemote(remote); ok {
			t.Errorf("remote %q accepted as %q", remote, got)
		}
	}
	for _, key := range []string{"1", "10", "9999999999"} {
		if !canonicalAgentNumber(key) {
			t.Errorf("valid number %s", key)
		}
	}
	for _, key := range []string{"", "0", "001", "-1", "+1", "١", "10000000000"} {
		if canonicalAgentNumber(key) {
			t.Errorf("noncanonical number %s", key)
		}
	}
}

func TestAgentTicketRepairsResumeAndWaitsHold(t *testing.T) {
	t.Parallel()
	a := &Agent{workspace: "group", person: "alice"}
	at := agentTime("2026-01-03T00:00:00Z")
	ticket := &TicketView{URL: "ticket-url", Key: "1", Repository: "group/repo", State: "open", Lane: "in_progress",
		Assignee: &Assignee{Name: "alice", AssignedAt: "2026-01-01T00:00:00Z"}}
	now := *agentTime("2026-01-07T00:00:00Z")
	for _, test := range []struct {
		reason base.WorkflowStatusReason
		repair bool
		want   bool
	}{
		{base.ReasonFailed, false, false}, {base.ReasonFailed, true, true},
		{base.ReasonRateLimited, false, false}, {base.ReasonRateLimited, true, false},
	} {
		ticket.Repair = test.repair
		status, err := base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: test.reason, PersonID: "alice", RetryAfterAt: "2027-01-01T00:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		history := NewRunHistory([]RecordedRun{{URL: ticket.URL, StartedAt: at, States: []RecordedState{{URL: ticket.URL, Status: status}}}})
		task := a.selectTicket(CardView{TicketView: ticket}, true, history, now)
		if (task != nil) != test.want || task != nil && task.TriggerReason != "working_lane" {
			t.Errorf("%v: task %+v", test, task)
		}
	}
}

func TestAgentRepairPullPatrolIgnoresFailedHoldAndReviewLimit(t *testing.T) {
	t.Parallel()
	at := agentTime("2026-01-03T00:00:00Z")
	now := *agentTime("2026-01-07T00:00:00Z")
	hold, err := base.NewWorkflowStatus(base.WorkflowStatusFields{Reason: base.ReasonFailed, PersonID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	run := &RecordedRun{URL: "pull-url", StartedAt: at, States: []RecordedState{{URL: "pull-url", Status: hold}}}
	view := &PullView{URL: "pull-url", Author: "alice", HeadSHA: "tip", Unanswered: []Unanswered{{Kind: "comment"}}}
	activity := &Activity{Comments: []CommentView{{Author: "bob", CreatedAt: "2026-01-02T00:00:00Z"}}}
	for _, repair := range []bool{false, true} {
		view.Repair = repair
		want := ""
		if repair {
			want = "pull_request_feedback"
		}
		if got := pullWork(view, activity, "alice", 3, run, now); got != want {
			t.Errorf("repair=%v, author=%s, want %s", repair, got, want)
		}
	}
	view.Author = "bob"
	activity.Reviews = []ReviewView{{Author: "alice", Commit: "old-1"}, {Author: "alice", Commit: "old-2"}, {Author: "alice", Commit: "old-3"}}
	for i := range activity.Reviews {
		activity.Reviews[i].SubmittedAt = "2026-01-02T00:00:00Z"
	}
	for _, repair := range []bool{false, true} {
		view.Repair = repair
		want := "pull_request_review_limit"
		if repair {
			want = "pull_request_review"
		}
		if got := pullWork(view, activity, "alice", 3, nil, now); got != want {
			t.Errorf("repair=%v, reviewer=%s, want %s", repair, got, want)
		}
	}
}
