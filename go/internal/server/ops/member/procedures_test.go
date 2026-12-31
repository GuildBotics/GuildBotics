package member

import (
	"strings"
	"testing"
	"unicode/utf8"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/execution"
)

func TestMemberProcedureIndex(t *testing.T) {
	s := memberFixture(t, false)
	call := func(args ...string) protocol.MemberResult {
		return s.Execute(t.Context(), protocol.MemberRequest{Arguments: append(args, "--person", "alex")}, false, nil, nil).Result
	}
	common := responseObject(t, call("context", "--format", "json"))["capabilities"].(string)
	size := utf8.RuneCountInString(common)
	// Hold the other fields at their measured 2026-12-31 size.
	const otherFields = 39884 - 27300
	t.Logf("common: %d characters, interactive with the same roster and memory: %d", size, size+otherFields)
	if size > 16500 {
		t.Errorf("common member reference has %d characters (limit 16500). Shorten it or move task-specific steps to a procedure. Do not raise the limit.", size)
	}
	if plain := call("help"); plain.ExitCode != 0 || plain.Stdout != common {
		t.Error("help and interactive context disagree")
	}
	if !strings.Contains(common, "#### Diagnosing CI results") {
		t.Error("CI diagnosis must be available throughout the run")
	}
	bad := call("help", "--section", "unknown")
	if bad.ExitCode == 0 {
		t.Fatal("unknown section accepted")
	}
	for _, name := range []string{"Creating a ticket", "Reviewing a pull request", "Handling review feedback", "Fixing the cause of a finding", "Preparing a collecting draft PR", "Repair tickets"} {
		r := call("help", "--section", name)
		if !strings.Contains(common, "- "+name+" —") || !strings.Contains(bad.Stderr, name) {
			t.Errorf("%q missing from index or error", name)
		}
		if r.ExitCode != 0 || !strings.Contains(r.Stdout, "### "+name+"\n") || strings.Count(r.Stdout, "### ") != 1 || strings.Contains(common, "### "+name+"\n") {
			t.Errorf("%q is missing, not isolated, or already included: %s", name, r.Stderr)
		}
	}
}

func readProcedure(t *testing.T, s Service, inv *host.Invocation, name string) {
	t.Helper()
	r := s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"help", "--person", "alex", "--section", name}}, false, nil, inv).Result
	if r.ExitCode != 0 || strings.TrimSpace(r.Stdout) != strings.TrimSpace(reference[name]) {
		t.Fatalf("reading %s: %s", name, r.Stderr)
	}
}

func wantProcedures(t *testing.T, r protocol.MemberResult, names ...string) {
	t.Helper()
	_, body, _ := strings.Cut(r.Stderr, "\n\n")
	if r.ExitCode == 0 || r.Stdout != "" || strings.TrimSpace(body) != strings.TrimSpace(procedures(names)) {
		t.Fatalf("expected refusal with %v, got %d: %.200s", names, r.ExitCode, r.Stderr)
	}
}

func TestProcedureWrites(t *testing.T) {
	for _, mode := range []string{"interactive", "workflow"} {
		t.Run(mode, func(t *testing.T) {
			e := newGitEntry(t)
			e.s.Boundary = new(execution.Boundary)
			var inv *host.Invocation
			if mode == "workflow" {
				inv = &host.Invocation{PersonID: "alex", RunID: "ticket-run", WorkKind: "ticket", WorkIdentity: "work"}
			}
			write := func(names []string, args ...string) map[string]any {
				t.Helper()
				wantProcedures(t, e.operation(inv, "body", args...), names...)
				return responseObject(t, e.operation(inv, "body", args...))
			}
			ticket := write([]string{creating}, "ticket", "create", "--title", "test", "--tracker", gitRepo, "--human-approved")
			if ticket["key"] != "1" {
				t.Fatal(ticket)
			}
			e.branch("parent", "file", "parent")
			pr := write([]string{collecting}, "pr", "create", "--repo", gitRepo, "--head", "parent", "--title", "parent", "--draft", "true")
			if pr["created"] != true || pr["draft"] != true {
				t.Fatal(pr)
			}
			head := e.branch("other", "file", "other")
			other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
			defer other.Close()
			pull, err := other.CreatePull(t.Context(), gitRepo, branvil.NewPull{Title: "other", Head: "other", Base: "main"})
			if err != nil {
				t.Fatal(err)
			}
			write([]string{reviewing}, "pr", "review", "--url", pull.Target.URL, "--event", "approve", "--head", head)
			url := e.pull("own")
			if _, err = other.CommentPull(t.Context(), url, "question", nil); err != nil {
				t.Fatal(err)
			}
			write([]string{handling, fixing}, "pr", "comment", "--url", url)
		})
	}
}

func TestFeedbackBeforePublishAndPush(t *testing.T) {
	e := newGitEntry(t)
	url := e.pull("topic")
	e.s.Boundary = new(execution.Boundary)
	other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer other.Close()
	if _, err := other.CommentPull(t.Context(), url, "question", nil); err != nil {
		t.Fatal(err)
	}
	inv := host.Invocation{PersonID: "alex", RunID: "fix-run", WorkKind: "pull_request", WorkIdentity: url, Cwd: e.clones}
	processes, stop := e.vm.serve(t)
	defer stop()
	guest := func(body string, args ...string) host.MemberResult {
		return e.s.Guest(t.Context(), append(args, "--person", "alex"), body, inv, processes)
	}
	path := repoPath(t, guest("", "git", "prepare", "--pr-url", url))
	stage(t, onHost(path), "updated")
	before := gitIn(t, onHost(path), "rev-parse", "HEAD")
	publish := func() host.MemberResult {
		return guest("fix", "git", "publish", "--repo-path", path, "--content-stdin")
	}
	r := publish()
	wantProcedures(t, protocol.MemberResult{ExitCode: r.ExitCode, Stderr: r.Stderr}, handling, fixing)
	if gitIn(t, onHost(path), "rev-parse", "HEAD") != before {
		t.Fatal("refusal committed staged work")
	}
	if okGit(t, publish())["pushed"] != true {
		t.Fatal("retry did not publish")
	}
	inv.RunID = "another-run"
	push := func() host.MemberResult { return guest("", "git", "push", "--repo-path", path) }
	r = push()
	wantProcedures(t, protocol.MemberResult{ExitCode: r.ExitCode, Stderr: r.Stderr}, handling, fixing)
	okGit(t, push())

	phase := protocol.MemberKnown
	request := protocol.MemberRequest{
		Arguments:       []string{"git", "push", "--person", "alex", "--repo-path", "/caller", "--workspace-mode", "current"},
		InteractiveHost: "fixture", InteractiveThreadKey: "first", Phase: &phase,
		Data: map[string]any{"remotes": []any{e.s.Branvil.BaseURL + "/git/" + gitRepo + ".git"}, "branch": "topic", "operation_id": "test"},
	}
	check := func() protocol.MemberResult { return e.s.Execute(t.Context(), request, false, nil, nil).Result }
	wantProcedures(t, check(), handling, fixing)
	responseObject(t, check())
	request.InteractiveThreadKey = "second"
	wantProcedures(t, check(), handling, fixing)
	phase = protocol.MemberRelease
	responseObject(t, check())
}
