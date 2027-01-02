package member

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/config/configtest"
	"guildbotics/go/internal/environment"
	"guildbotics/go/internal/environment/host"
	"guildbotics/go/internal/integrations"
	"guildbotics/go/internal/integrations/slacktest"
	capability "guildbotics/go/internal/member"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/wire"
)

func memberFixture(t *testing.T, code bool) Service {
	t.Helper()
	s, _ := memberServer(t, code)
	return s
}

// memberServer is memberFixture with its code host's server, if any.
func memberServer(t *testing.T, code bool) (Service, *branviltest.Server) {
	t.Helper()
	var server *branviltest.Server
	// macOS reaches the temporary directory through /var, which host paths spell /private/var.
	root, err := base.NormalizePath(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	s := Service{
		Workspace: filepath.Join(root, "workspace"), IdentityRoot: filepath.Join(root, "identity"), Data: filepath.Join(root, "data"),
		MachineName: "test-machine", Keychain: configtest.UntouchableKeychain(t),
		Now: func() time.Time { return time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC) },
	}
	memberFile(t, filepath.Join(s.Workspace, ".guildbotics/config/team/project.yml"), "language: en\nservices:\n  chat_service: {name: local}\n  code_hosting_service: {name: branvil}\n  ticket_service: {name: branvil}\n")
	for _, p := range []struct{ id, name, kind, account string }{
		{"alex", "Alex", "agent", ""}, {"ben", "Ben", "agent", ""}, {"casey", "Casey", "human", ""},
	} {
		memberFile(t, filepath.Join(s.Workspace, ".guildbotics/config/team/members", p.id, "member.yml"), "is_active: true\n")
		memberFile(t, filepath.Join(s.IdentityRoot, ".guildbotics/config/team/members", p.id, "identity.yml"),
			"person_id: "+p.id+"\nname: "+p.name+"\nperson_type: "+p.kind+"\nspeaking_style: concise\naccount_info: {"+p.account+"}\n")
	}
	if code {
		server = branviltest.Start(t, filepath.Join(root, "branvil"), &branvil.MemoryVault{})
		s.Branvil = server.Service.App
		if err := s.Branvil.Store.Write(func(w *store.Writer) error {
			_, err := branvil.InsertWorkspace(w, "acme", &s.Workspace)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if status, reply := server.Post("/repos", branviltest.OwnerToken, map[string]any{"path": "acme/demo"}); status != 201 {
			t.Fatalf("fixture repository: %d %v", status, reply)
		}
	}
	return s, server
}

func memberFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func ownerMember(t *testing.T, s Service, body string, arguments ...string) protocol.MemberResult {
	t.Helper()
	args := append(arguments, "--person", "alex", "--format", "json")
	if body != "" {
		args = append(args, "--content-stdin")
	}
	return s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: body}, false, nil, nil).Result
}

func memberObject(t *testing.T, code int, stdout, stderr string) map[string]any {
	t.Helper()
	var result map[string]any
	if code != 0 || json.Unmarshal([]byte(stdout), &result) != nil {
		t.Fatalf("%d %s %s", code, stdout, stderr)
	}
	return result
}

func responseObject(t *testing.T, result protocol.MemberResult) map[string]any {
	t.Helper()
	return memberObject(t, result.ExitCode, result.Stdout, result.Stderr)
}

func TestMemberContextNamesOnlyConfiguredServiceAccounts(t *testing.T) {
	s := memberFixture(t, true)
	got := responseObject(t, ownerMember(t, s, "", "context"))
	for _, key := range []string{"roles", "profile", "relationships"} {
		if _, ok := got[key]; ok {
			t.Fatal(key)
		}
	}
	if objectAt(got, "communication_style")["voice_basis"] != "concise" || got["person_id"] != "alex" || got["name"] != "Alex" {
		t.Fatal(got)
	}
	for _, raw := range got["roster"].([]any) {
		entry := asObject(raw)
		services := objectAt(entry, "services")
		account := objectAt(services, "branvil")
		switch entry["person_id"] {
		case "alex":
			if account["mention"] != "@alex" || objectAt(services, "local")["mention"] != "@local-alex" || services["slack"] != nil {
				t.Fatal(entry)
			}
		case "casey":
			if account["mention"] != "@owner" {
				t.Fatal(entry)
			}
		}
	}
}

func TestTicketCommandsUseApprovalAndRecordOnlySuccessfulWrites(t *testing.T) {
	s, server := memberServer(t, true)
	refused := ownerMember(t, s, "body", "ticket", "create", "--tracker", "acme/demo", "--title", "New", "--assignee", "unknown")
	if refused.ExitCode != 1 || refused.Stdout != "" || !strings.Contains(refused.Stderr, base.T("en", "cli.member.human_approval_required", "action", base.T("en", "cli.member.ticket_create"))) {
		t.Fatalf("%#v", refused)
	}
	readProcedure(t, s, nil, creating)
	made := responseObject(t, ownerMember(t, s, "body", "ticket", "create", "--tracker", "acme/demo", "--title", "New", "--human-approved"))
	url := made["url"].(string)
	if made["target"] != nil || made["author"] != "alex" {
		t.Fatal(made)
	}
	denied := ownerMember(t, s, "", "ticket", "update", "--url", url, "--lane", "ready", "--title", "changed")
	unchanged := server.OK("/repos/acme%2Fdemo/tickets/1", branviltest.OwnerToken)
	if denied.ExitCode == 0 || !strings.Contains(denied.Stderr, base.T("en", "cli.member.human_approval_required", "action", base.T("en", "cli.member.ticket_assignment_lane"))) || unchanged.S("title") != "New" || unchanged.S("lane") != "new" {
		t.Fatal("unapproved ticket update")
	}
	human := s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"ticket", "read", "--resource", "tickets", "--subject", url, "--person", "casey"}}, false, nil, nil).Result
	if human.ExitCode != 1 || !strings.Contains(human.Stderr, base.T("en", "cli.member.human_subject")) {
		t.Fatalf("%#v", human)
	}
	inv := host.Invocation{PersonID: "alex", RunID: "run-one", WorkKind: "ticket_mention", WorkIdentity: url}
	broker := host.NewNativeBroker(t.Context(), inv, func(ctx context.Context, args []string, body string, inv host.Invocation) host.MemberResult {
		return s.Guest(ctx, args, body, inv, nil)
	}, nil)
	t.Cleanup(broker.Settle)
	grant := broker.Activate()
	call := func(body string, args ...string) host.MemberResult {
		args = append(args, "--person", "alex", "--format", "json", "--content-stdin")
		return broker.Execute(t.Context(), host.MemberRequest{Arguments: args, Stdin: body, TurnGrant: grant})
	}
	for _, status := range []string{"asking", "blocked"} {
		without := call("Waiting", "task", "complete", "--status", status)
		if without.ExitCode != 1 || without.Stdout != "" || !strings.Contains(without.Stderr, base.T("en", "capabilities.task_runs.comment_required", "run_id", inv.RunID, "status", status)) {
			t.Fatalf("%s without a comment: %#v", status, without)
		}
	}
	comment := call("Could you check?", "ticket", "comment", "--url", url)
	if comment.ExitCode != 0 {
		t.Fatal(comment.Stderr)
	}
	foreign := inv
	foreign.PersonID = "ben"
	foreignBroker := host.NewNativeBroker(t.Context(), foreign, func(ctx context.Context, args []string, body string, inv host.Invocation) host.MemberResult {
		return s.Guest(ctx, args, body, inv, nil)
	}, nil)
	t.Cleanup(foreignBroker.Settle)
	wrongMember := foreignBroker.Execute(t.Context(), host.MemberRequest{
		Arguments: []string{"task", "complete", "--status", "blocked", "--person", "ben", "--format", "json", "--content-stdin"},
		Stdin:     "Waiting", TurnGrant: foreignBroker.Activate(),
	})
	if wrongMember.ExitCode != 1 || wrongMember.Stdout != "" || !strings.Contains(wrongMember.Stderr, base.T("en", "capabilities.task_runs.identity_changed")) {
		t.Fatalf("completion by another member: %#v", wrongMember)
	}
	open, err := observability.OpenRunStore(s.Workspace).Read(inv.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if open == nil || open.MemberID != inv.PersonID || open.Result != nil || open.FinishedAt != nil || open.SafeSummary != "" || len(open.ProviderEvidence) != 1 {
		t.Fatalf("run after the refused completion: %#v", open)
	}
	completed := call("Waiting", "task", "complete", "--status", "asking", "--waiting-for", "casey")
	value := memberObject(t, completed.ExitCode, completed.Stdout, completed.Stderr)
	if value["subject_type"] != "ticket_mention" || value["subject_url"] != url || value["status"] != "asking" || value["evidence_count"] != float64(1) {
		t.Fatal(value)
	}
	activity, err := observability.OpenActivityEvents(s.Workspace).ListBetween(s.Now().Add(-time.Second), s.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{}
	for _, row := range activity {
		kinds = append(kinds, textAt(asObject(row), "kind"))
	}
	if !slices.Contains(kinds, "ticket.item") || !slices.Contains(kinds, "ticket.comment") {
		t.Fatal(kinds)
	}
}

func TestMemberLocalChatPostsRepliesReactsAndInspects(t *testing.T) {
	s := memberFixture(t, false)
	root := responseObject(t, ownerMember(t, s, "Root text", "chat", "post", "--channel-id", "general"))
	channel := responseObject(t, ownerMember(t, s, "", "chat", "inspect", "channel", "--channel-id", "general"))
	if events := channel["messages"].([]any); len(events) != 1 || asObject(events[0])["text"] != "Root text" {
		t.Fatal(channel)
	}
	id := root["thread_id"].(string)
	reply := responseObject(t, ownerMember(t, s, "Reply @ben", "chat", "reply", "--channel-id", "general", "--thread-id", id))
	if reply["text"] != "Reply @local-ben" {
		t.Fatalf("the posted text %v", reply)
	}
	thread := responseObject(t, ownerMember(t, s, "", "chat", "inspect", "thread", "--channel-id", "general", "--thread-id", id))
	if events := thread["messages"].([]any); len(events) != 2 || asObject(events[1])["message_id"] != reply["message_id"] {
		t.Fatal(thread)
	}
	reaction := responseObject(t, ownerMember(t, s, "", "chat", "reaction", "add", "--channel-id", "general", "--message-id", reply["message_id"].(string), "--reaction", "ack"))
	if reaction["reacted"] != true {
		t.Fatal(reaction)
	}
}

func TestMemberReadOnlyGuestAndFilesStayWithinTheInvocation(t *testing.T) {
	s := memberFixture(t, true)
	inv := host.Invocation{PersonID: "alex", Cwd: "/workspace", Access: wire.CommandAccess{ReadOnly: true}}
	write := s.Guest(t.Context(), []string{"chat", "post", "--person", "alex", "--channel-id", "general", "--content-stdin"}, "text", inv, nil)
	if write.ExitCode != 1 || !strings.Contains(write.Stderr, base.T("en", "cli.member.lease.invalid_delegation")) {
		t.Fatalf("%#v", write)
	}
	guest := environment.NewGuestProcesses()
	jobs, err := guest.Take()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { jobs.Close(); jobs.Done() })
	inv.Access.ReadOnly = false
	received := make(chan vm.GuestProcess, 1)
	go func() {
		select {
		case job := <-jobs.Jobs():
			received <- job.Process
			job.Reply <- environment.GuestResult{Output: vm.Output{Stdout: []byte("not a PNG")}}
		case <-t.Context().Done():
		}
	}()
	result := s.Guest(t.Context(), []string{"ticket", "attachment", "upload", "--person", "alex", "--repo", "acme/demo", "--file", "__init__.py"}, "", inv, guest)
	file := memberObject(t, result.ExitCode, result.Stdout, result.Stderr)
	if file["media_type"] != "application/octet-stream" || file["markdown"] != "[\\_\\_init\\_\\_.py]("+file["url"].(string)+")" {
		t.Fatal(file)
	}
	readProcedure(t, s, nil, creating)
	url := responseObject(t, ownerMember(t, s, file["markdown"].(string), "ticket", "create", "--tracker", "acme/demo", "--title", "Attachment", "--human-approved"))["url"].(string)
	download := s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{
		"ticket", "attachment", "download", "--person", "ben", "--url", url, "--id", file["id"].(string), "--dest", t.TempDir(), "--format", "json",
	}}, false, nil, nil)
	if meta := responseObject(t, download.Result); meta["name"] != "__init__.py" || string(download.Payload) != "not a PNG" {
		t.Fatal(meta, download.Payload)
	}
	select {
	case request := <-received:
		checkMountedGuest(t, "attachment_upload", request.Argv)
		if !slices.Contains(request.Argv, "__init__.py") || request.Cwd != "/workspace" || !bytes.Equal(request.Stdin, nil) {
			t.Fatalf("%#v", request)
		}
	default:
		t.Fatal("upload did not read through the guest")
	}
}

func memberWithWorld(t *testing.T, world *branviltest.World) Service {
	t.Helper()
	s := memberFixture(t, false)
	s.Branvil = world.Service.App
	if err := s.Branvil.Store.Write(func(w *store.Writer) error {
		all, err := store.PrefixAll[branvil.Workspace](&w.Reader, store.Workspaces, nil)
		if err != nil {
			return err
		}
		if len(all) != 1 {
			t.Fatalf("fixture has %d workspaces", len(all))
		}
		ws := all[0]
		ws.ExecutionRoot = &s.Workspace
		return w.Put(store.Workspaces, []byte(ws.ID), ws)
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTicketCompletionAndCheckWaitSeeTheirLinkedPullRequest(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	s := memberWithWorld(t, world)
	readProcedure(t, s, nil, creating)
	ticket := responseObject(t, ownerMember(t, s, "body", "ticket", "create", "--tracker", branviltest.Repo, "--title", "New", "--human-approved"))
	url := ticket["url"].(string)
	// The ticket's default first page consists entirely of closed PRs.
	const firstPageSize = 30
	world.PushChange("closed", "closed.txt", "closed")
	for range firstPageSize {
		pull := responseObject(t, ownerMember(t, s, "body", "pr", "create", "--repo", branviltest.Repo, "--head", "closed", "--title", "Closed", "--issue-url", url))
		world.Want(http.StatusOK, "POST", world.PullPath(uint64(pull["number"].(float64)))+"/close", world.Owner, nil)
	}
	world.PushChange("unrelated", "unrelated.txt", "unrelated")
	responseObject(t, ownerMember(t, s, "body", "pr", "create", "--repo", branviltest.Repo, "--head", "unrelated", "--title", "Unrelated"))
	runner := branviltest.NewRunner(world, "member-fixture")
	world.Land("setup", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("unit")}}, runner)
	sha := world.PushChange("feature", "change.txt", "change")
	inv := host.Invocation{PersonID: "alex", RunID: "test-run", WorkKind: "ticket", WorkIdentity: url}
	call := func(body string, args ...string) protocol.MemberResult {
		args = append(args, "--person", "alex", "--format", "json")
		if body != "" {
			args = append(args, "--content-stdin")
		}
		return s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: body}, false, nil, &inv).Result
	}
	command := host.Invocation{PersonID: "alex", RunID: "command-run", WorkKind: "command", WorkIdentity: "fixture"}
	wrongKind := s.Execute(t.Context(), protocol.MemberRequest{
		Arguments: []string{"task", "complete", "--status", "done", "--work-remains", "--person", "alex", "--format", "json", "--content-stdin"},
		Stdin:     "Part one",
	}, false, nil, &command).Result
	if wrongKind.ExitCode != 1 || !strings.Contains(wrongKind.Stderr, base.T("en", "capabilities.task_runs.work_remains_status")) {
		t.Fatalf("work remains in a command run: %#v", wrongKind)
	}
	responseObject(t, call("Progress", "ticket", "comment", "--url", url))
	wrongStatus := call("Part one", "task", "complete", "--status", "asking", "--work-remains")
	if wrongStatus.ExitCode != 1 || !strings.Contains(wrongStatus.Stderr, base.T("en", "capabilities.task_runs.work_remains_status")) {
		t.Fatalf("work remains with asking status: %#v", wrongStatus)
	}
	noOpen := call("Part one", "task", "complete", "--status", "done", "--work-remains")
	if noOpen.ExitCode != 1 || !strings.Contains(noOpen.Stderr, base.T("en", "capabilities.task_runs.work_remains_open_pr")) {
		t.Fatalf("%#v", noOpen)
	}
	pr := responseObject(t, call("body", "pr", "create", "--repo", branviltest.Repo, "--head", "feature", "--title", "PR", "--issue-url", url))
	if pr["head_sha"] != sha || pr["created"] != true {
		t.Fatal(pr)
	}
	noLink := call("Done", "task", "complete", "--status", "done")
	if noLink.ExitCode != 1 || !strings.Contains(noLink.Stderr, base.T("en", "capabilities.task_runs.closing_link_required")) {
		t.Fatalf("%#v", noLink)
	}
	responseObject(t, call("", "pr", "update", "--url", pr["url"].(string), "--issue-url", url, "--closes-issue"))
	blocked := call("Done", "task", "complete", "--status", "done")
	if blocked.ExitCode != 1 || !strings.Contains(blocked.Stderr, pr["url"].(string)+": running") {
		t.Fatalf("%#v", blocked)
	}
	awaited := responseObject(t, call("Waiting", "checks", "await"))
	if awaited["status"] != "awaiting_checks" || len(awaited["pr_readiness"].([]any)) != 1 {
		t.Fatal(awaited)
	}
	read := responseObject(t, call("", "task", "status"))
	if read["status"] != "awaiting_checks" {
		t.Fatal(read)
	}
	runner.Drain("success")
	first := responseObject(t, ownerMember(t, s, "", "ticket", "read", "--resource", "ticket_pull_requests", "--subject", url))
	items := first["items"].([]any)
	cursor, _ := first["continuation"].(string)
	if len(items) != firstPageSize || cursor == "" {
		t.Fatalf("first linked PR page: %d items, continuation present: %v", len(items), cursor != "")
	}
	for _, item := range items {
		if asObject(item)["state"] != "closed" {
			t.Fatalf("first page contains a nonclosed PR: %v", item)
		}
	}
	second := responseObject(t, ownerMember(t, s, "", "ticket", "read", "--resource", "ticket_pull_requests", "--subject", url, "--continuation", cursor))
	last := second["items"].([]any)
	if len(last) != 1 || asObject(last[0])["url"] != pr["url"] || asObject(last[0])["state"] != "open" || second["continuation"] != nil {
		t.Fatalf("second linked PR page: %v", second)
	}
	inv.RunID = "next-run"
	responseObject(t, call("Part one", "ticket", "comment", "--url", url))
	partial := responseObject(t, call("Part one", "task", "complete", "--status", "done", "--work-remains"))
	readiness := partial["pr_readiness"].([]any)
	if partial["status"] != "done" || len(readiness) != 1 || asObject(readiness[0])["url"] != pr["url"] {
		t.Fatal(partial)
	}
	record, err := observability.OpenRunStore(s.Workspace).Read(inv.RunID)
	if err != nil {
		t.Fatal(err)
	}
	_, payload := evidence(record.ProviderEvidence[len(record.ProviderEvidence)-1])
	if objectAt(payload, "status")["reason"] != "work_remaining" {
		t.Fatal(payload)
	}
}

func TestChatUpdatesDeliverSortedInputBeforeWritesWithoutConsumingIt(t *testing.T) {
	s := memberFixture(t, false)
	s.Keychain = &memoryKey{}
	const summaryMarker = "secret-sentinel"
	subject := &wire.ChatSubject{Service: "local", ChannelID: "general", ThreadID: "thread", EventID: "original", SelfUserID: "local-alex"}
	inv := host.Invocation{PersonID: "alex", RunID: "chat-run", WorkKind: "chat", ChatSubject: subject}
	writes := base.NewSharedWrites(s.IdentityRoot, s.Workspace)
	secrets, err := config.NewSecretStore(writes, config.WorkspaceScope, config.DeviceKey{MachineRoot: filepath.Dir(s.Data), Keychain: s.Keychain})
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set("TEST_SENTINEL", summaryMarker); err != nil {
		t.Fatal(err)
	}
	startChatBatch(t, s, inv)
	queue := filepath.Join(s.Workspace, ".guildbotics/state/chat_state/local/alex/pending_events/general.json")
	contents := `{"events":[{"event_id":"later","message_id":"two","thread_id":"thread","occurred_at":"2026-05-01T00:00:02Z","author_id":"ben","text":"second"},{"event_id":"other","message_id":"other","thread_id":"other","occurred_at":"2026-05-01T00:00:00Z","author_id":"ben"},{"event_id":"earlier","message_id":"one","thread_id":"thread","occurred_at":"2026-05-01T00:00:01Z","author_id":"ben","text":null}]}`
	memberFile(t, queue, contents)
	call := func(body string, args ...string) protocol.MemberResult {
		args = append(args, "--person", "alex", "--format", "json")
		if body != "" {
			args = append(args, "--content-stdin")
		}
		return s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: body}, false, nil, &inv).Result
	}
	stalled := call("before checking", "chat", "post", "--channel-id", "general")
	if stalled.ExitCode != 1 || !strings.Contains(stalled.Stderr, base.T("en", "cli.member.chat_updates.not_checked")) {
		t.Fatalf("%#v", stalled)
	}
	result := responseObject(t, call("", "chat", "updates"))
	messages := result["messages"].([]any)
	if result["status"] != "new_messages" || len(messages) != 2 || asObject(messages[0])["event_id"] != "earlier" || asObject(messages[0])["text"] != "" {
		t.Fatal(result)
	}
	if raw, err := os.ReadFile(queue); err != nil || string(raw) != contents {
		t.Fatal("updates changed the pending queue", err)
	}
	if refused := call("Done too early", "chat", "complete", "--status", "done"); refused.ExitCode != 1 || !strings.Contains(refused.Stderr, base.T("en", "capabilities.task_runs.evidence_required")) {
		t.Fatalf("%#v", refused)
	}
	posted := responseObject(t, call("after checking", "chat", "post", "--channel-id", "general"))
	secondPost := responseObject(t, call("another message", "chat", "post", "--channel-id", "general"))
	for _, id := range []any{posted["message_id"], posted["message_id"], secondPost["message_id"]} {
		responseObject(t, call("", "chat", "reaction", "add", "--channel-id", "general", "--message-id", id.(string), "--reaction", "ack"))
	}
	record, err := observability.OpenRunStore(s.Workspace).Read(inv.RunID)
	if err != nil {
		t.Fatal(err)
	}
	reactions := 0
	for _, item := range record.ProviderEvidence {
		if kind, _ := evidence(item); kind == "chat_reaction" {
			reactions++
		}
	}
	if reactions != 2 {
		t.Fatalf("got %d reaction receipts for two distinct messages", reactions)
	}
	done := call("Done "+summaryMarker, "chat", "complete", "--status", "done")
	completed, err := observability.OpenRunStore(s.Workspace).Read(inv.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if completed == nil || completed.SafeSummary != "Done ***" {
		t.Fatal("the run's stored summary does not contain the expected redaction")
	}
	receipt := responseObject(t, done)
	if receipt["status"] != "done" || receipt["subject_type"] != "chat" || receipt["summary"] != "Done ***" {
		t.Fatal("unexpected completion receipt")
	}
}

type memoryKey struct{ value string }

func (k *memoryKey) Read() (string, bool, error) { return k.value, k.value != "", nil }
func (k *memoryKey) Create(value string) error   { k.value = value; return nil }

func TestMemberMemoryRunsThroughPlanAndMasksFourCharacterValues(t *testing.T) {
	s := memberFixture(t, false)
	s.Keychain = &memoryKey{}
	writes := base.NewSharedWrites(s.IdentityRoot, s.Workspace)
	secrets, err := config.NewSecretStore(writes, config.WorkspaceScope, config.DeviceKey{MachineRoot: filepath.Dir(s.Data), Keychain: s.Keychain})
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set("TEST_FOUR", "z8x4"); err != nil {
		t.Fatal(err)
	}
	args := []string{"memory", "record", "--person", "alex", "--scope", "team", "--title", "Title z8x4", "--summary", "z8x4",
		"--keyword", "z8x4", "--ticket", "z8x4", "--content-stdin"}
	planned := s.Execute(t.Context(), protocol.MemberRequest{Arguments: args}, true, nil, nil).Result
	if planned.ExitCode != 0 || planned.Metadata["plan"] == nil {
		t.Fatalf("%#v", planned)
	}
	inv := host.Invocation{PersonID: "alex", RunID: "memory-run", TraceID: "memory-trace", WorkKind: "command", WorkIdentity: "note"}
	created := s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: "Body z8x4"}, false, nil, &inv).Result
	doc := responseObject(t, created)
	id := doc["doc_id"].(string)
	got := responseObject(t, ownerMember(t, s, "", "memory", "get", "--id", id, "--team"))
	if got["title"] != "Title ***" || got["summary"] != "***" || got["body"] != "Body ***" || got["path"] != "documents/team/"+id {
		t.Fatal(got)
	}
	meta := objectAt(got, "meta")
	if meta["keywords"].([]any)[0] != "***" || asObject(meta["source"].([]any)[0])["url"] != "***" {
		t.Fatal(meta)
	}
	followup := s.Execute(t.Context(), protocol.MemberRequest{
		Arguments: []string{"memory", "update", "--person", "ben", "--id", id, "--team", "--title", "Follow-up", "--content-stdin"},
		Stdin:     "Another member's update",
	}, false, nil, nil).Result
	responseObject(t, followup)
	edited := responseObject(t, ownerMember(t, s, "", "memory", "get", "--id", id, "--team"))
	meta = objectAt(edited, "meta")
	if meta["created_by"] != "alex" || meta["updated_by"] != "ben" {
		t.Fatal(meta)
	}
	digest := responseObject(t, ownerMember(t, s, "", "context"))
	if asObject(objectAt(digest, "memory")["digest"].([]any)[0])["doc_id"] != id {
		t.Fatal(digest)
	}
	root := filepath.Join(s.Workspace, ".guildbotics/state/documents/memory_events")
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 1 {
		t.Fatalf("%v %v", files, err)
	}
	audit, err := os.ReadFile(filepath.Join(root, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(audit), "\n")
	var event map[string]any
	if err := json.Unmarshal([]byte(first), &event); err != nil {
		t.Fatal(err)
	}
	if event["run_id"] != inv.RunID || event["trace_id"] != inv.TraceID || strings.Contains(string(audit), "z8x4") || !strings.Contains(first, "documents/team/"+id) {
		t.Fatal("unexpected document audit")
	}
}

func TestMemberMemoryRefusesInvalidDeviceBeforeWriting(t *testing.T) {
	s := memberFixture(t, false)
	memberFile(t, filepath.Join(s.Data, "device.json"), `{"schema_version":5,"device_id":"../bad","display_name":"Fixture","os":"linux"}`)
	result := ownerMember(t, s, "text", "memory", "record", "--scope", "team", "--title", "Title")
	if result.ExitCode != 1 || result.Stdout != "" {
		t.Fatalf("%#v", result)
	}
	if _, err := os.Stat(filepath.Join(s.Workspace, ".guildbotics/state/documents")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestMemberMemoryPolicyNeedsApprovalAndARefusedEditKeepsTheDocument(t *testing.T) {
	s := memberFixture(t, false)
	record := []string{"memory", "record", "--scope", "team", "--title", "Policy", "--kind", "policy"}
	refused := func(result protocol.MemberResult, key string) {
		t.Helper()
		if result.ExitCode != 1 || result.Stdout != "" || !strings.Contains(result.Stderr, base.T("en", key)) {
			t.Fatalf("want %s, got %#v", key, result)
		}
	}
	refused(ownerMember(t, s, "Rules", record...), "cli.member.memory_policy_approval")
	approved := append(slices.Clone(record), "--policy-approved")
	run := host.Invocation{PersonID: "alex", RunID: "workflow-run", WorkKind: "ticket", WorkIdentity: "T-1"}
	refused(s.Execute(t.Context(), protocol.MemberRequest{
		Arguments: append(slices.Clone(approved), "--person", "alex", "--content-stdin"), Stdin: "Rules",
	}, false, nil, &run).Result, "cli.member.memory_policy_autonomous")
	id := responseObject(t, ownerMember(t, s, "Rules", approved...))["doc_id"].(string)
	refused(ownerMember(t, s, strings.Repeat("x", 1<<20+1), "memory", "update", "--id", id, "--team", "--policy-approved"), "cli.member.memory_too_large")
	if got := responseObject(t, ownerMember(t, s, "", "memory", "get", "--id", id, "--team")); got["body"] != "Rules" {
		t.Fatal("the refused edit replaced the document")
	}
}

func TestMemberInlineRangesAndPublicTextReachThePull(t *testing.T) {
	e := newGitEntry(t)
	head := e.branch("change", "note.txt", "one\ntwo\nthree\n")
	url := responseObject(t, e.operation(nil, "body", "pr", "create", "--repo", gitRepo, "--head", "change", "--title", "Change"))["url"].(string)
	readProcedure(t, e.s, nil, reviewing)
	comment := func(options ...string) protocol.MemberResult {
		return e.operation(nil, "Why?", append([]string{"pr", "review-comment", "--url", url, "--head", head, "--line", "2", "--side", "RIGHT"}, options...)...)
	}
	for _, c := range []struct {
		key     string
		options []string
	}{
		{"review_path", []string{"--path", " "}},
		{"review_range", []string{"--path", "note.txt", "--start-line", "1"}},
		{"review_range_side", []string{"--path", "note.txt", "--start-line", "1", "--start-side", "LEFT"}},
		{"review_range_order", []string{"--path", "note.txt", "--start-line", "3", "--start-side", "RIGHT"}},
	} {
		if r := comment(c.options...); r.ExitCode == 0 || !strings.Contains(r.Stderr, base.T("en", "cli.member."+c.key)) {
			t.Errorf("%s: %#v", c.key, r)
		}
	}
	responseObject(t, comment("--path", "note.txt", "--start-line", "1", "--start-side", "RIGHT"))
	threads := responseObject(t, e.operation(nil, "", "pr", "read", "--subject", url, "--resource", "pull_request_threads"))["items"].([]any)
	if len(threads) != 1 || asObject(threads[0])["start_line"] != float64(1) || asObject(threads[0])["line"] != float64(2) {
		t.Fatalf("threads %v", threads)
	}

	update := func(content string) protocol.MemberResult {
		return e.operation(nil, content, "pr", "update", "--url", url, "--content-json", "--public-title", "Public title")
	}
	if r := update(`{"unexpected":true}`); r.ExitCode == 0 || !strings.Contains(r.Stderr, base.T("en", "cli.member.public_content_json")) {
		t.Errorf("unknown member: %#v", r)
	}
	responseObject(t, update(`{"body":"本文\n","public_body":"Notes\n"}`))
	pull := e.server.OK(repoAPI(gitRepo)+"/pulls/1", branviltest.OwnerToken)
	if public := pull.At("public_text"); pull.S("body") != "本文\n" || public.S("title") != "Public title" || public.S("body") != "Notes\n" {
		t.Fatal(pull)
	}
}

func TestMemberSessionReusesTraceAndKeepsItsFirstTarget(t *testing.T) {
	s := memberFixture(t, true)
	call := func(title string) protocol.MemberResult {
		return s.Execute(t.Context(), protocol.MemberRequest{
			InteractiveHost: "codex", InteractiveThreadKey: "same-thread", Stdin: "body",
			Arguments: []string{"ticket", "create", "--tracker", "acme/demo", "--person", "alex", "--title", title, "--human-approved", "--content-stdin"},
		}, false, nil, nil).Result
	}
	wantProcedures(t, call("First"), creating)
	first := responseObject(t, call("First"))
	responseObject(t, call("Second"))
	if denied := call("bad\ntitle"); denied.ExitCode != 2 {
		t.Fatalf("%#v", denied)
	}
	records, err := observability.OpenInteractiveSessions(s.Workspace).ListBetween(s.Now().Add(-time.Second), s.Now().Add(time.Second))
	if err != nil || len(records) != 1 {
		t.Fatalf("%#v %v", records, err)
	}
	record := asObject(records[0])
	if objectAt(record, "attributes")["target.url"] != first["url"] || record["status"] != "failed" || len(record["targets"].([]any)) != 2 {
		t.Fatal(record)
	}
}

func TestChatDatesUseLocalTimeAndRejectTheMissingHour(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"2026-05-01", "2026-05-01T09:00:00", "2026-05-01 09:00:00", "2026-05-01T09:00", "2026-05-01 09:00"} {
		got, err := chatTime(value, loc)
		hour := 13
		if len(value) == 10 {
			hour = 4
		}
		if err != nil || got.Hour() != hour {
			t.Fatalf("%s -> %v %v", value, got, err)
		}
	}
	for _, invalid := range []string{"2026-03-08T02:15:00", "not a date"} {
		if _, err := chatTime(invalid, loc); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	if got, err := chatTime("2026-11-01T01:30:00", loc); err != nil || got.Hour() != 5 {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := chatTime("2026-05-01T09:00:00+09:00", loc); err != nil || got.Hour() != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestMemberRepairCannotHandOffOrFinishWithOnlyAComment(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	url := world.SeedRepair("mira").S("url")
	s := memberWithWorld(t, world)
	world.PushChange("unrelated", "other.txt", "other")
	ordinary := world.OpenPull("unrelated", nil)
	inv := host.Invocation{PersonID: "alex", RunID: "repair-run", WorkKind: "ticket", WorkIdentity: url, Repair: true}
	call := func(body string, args ...string) protocol.MemberResult {
		args = append(args, "--person", "alex", "--format", "json", "--content-stdin")
		return s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: body}, false, nil, &inv).Result
	}
	responseObject(t, call("Report", "ticket", "comment", "--url", url))
	for _, status := range []string{"asking", "blocked", "done"} {
		result := call("Report", "task", "complete", "--status", status)
		if result.ExitCode != 1 || !strings.Contains(result.Stderr, base.T("en", "capabilities.task_runs.repair_required")) {
			t.Fatalf("%s: %#v", status, result)
		}
	}
	record, err := observability.OpenRunStore(s.Workspace).Read(inv.RunID)
	if err != nil || record == nil || record.Result != nil || len(record.ProviderEvidence) != 1 {
		t.Fatalf("%#v %v", record, err)
	}
	world.PushChange("fix", "fix.txt", "fix")
	fix := world.OpenPull("fix", []any{map[string]any{"url": url, "closes": false}})
	responseObject(t, call("Report", "task", "complete", "--status", "done"))
	inv.RunID, inv.WorkKind, inv.WorkIdentity = "review", "pull_request_review", fix.S("url")
	ctx := s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"context", "--person", "alex"}}, false, nil, &inv).Result
	if ctx.ExitCode != 0 || !strings.Contains(ctx.Stdout, reference[reviewing]) || !strings.Contains(ctx.Stdout, reference[repairing]) {
		t.Fatal(ctx.Stderr)
	}
	responseObject(t, call("Verified", "pr", "review", "--url", fix.S("url"), "--event", "approve", "--head", fix.S("head_sha")))
	world.Want(http.StatusOK, "POST", world.PullPath(uint64(fix.N("number")))+"/close", world.Owner, nil)
	responseObject(t, call("Reviewed", "task", "complete", "--status", "done"))
	for name, pull := range map[string]branviltest.J{"ordinary": ordinary, "closed": fix} {
		inv.RunID, inv.WorkKind, inv.WorkIdentity = name, "pull_request", pull.S("url")
		responseObject(t, call("Report", "ticket", "comment", "--url", url))
		result := call("Report", "task", "complete", "--status", "done")
		if result.ExitCode != 1 || !strings.Contains(result.Stderr, base.T("en", "capabilities.task_runs.repair_required")) {
			t.Fatalf("%s: %#v", name, result)
		}
	}
}

func TestMemberRepairCannotFinishWithAMergedRepairOfAnotherTicket(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	runner := branviltest.NewRunner(world, "repair-fixture")
	// The tickets stay open while the merged commit waits for its verification.
	world.Land("setup", []branviltest.File{{Path: ".guildbotics-ci.toml", Content: branviltest.RequiredPipeline("unit")}}, runner)
	runner.Drain("success")
	// SeedRepair makes every ticket a repair ticket.
	key := world.Want(201, "POST", world.RepoPath()+"/tickets", world.Owner, map[string]any{"title": "Other repair", "lane": "new"}).S("key")
	url := world.SeedRepair("mira").S("url")
	runner.URL = world.URL
	s := memberWithWorld(t, world)
	other := world.OK(world.RepoPath()+"/tickets/"+key, world.Owner).S("url")
	world.PushChange("fix", "fix.txt", "fix")
	fix := world.OpenPull("fix", []any{map[string]any{"url": other, "closes": false}})
	runner.Drain("success")
	world.Want(200, "POST", world.PullPath(uint64(fix.N("number")))+"/merge", world.Owner, map[string]any{"expected_head": fix.S("head_sha"), "expected_base": fix.S("base_sha"), "method": "squash"})
	inv := host.Invocation{PersonID: "alex", RunID: "repair-run", WorkKind: "ticket", WorkIdentity: url, Repair: true}
	call := func(args ...string) protocol.MemberResult {
		args = append(args, "--person", "alex", "--format", "json", "--content-stdin")
		return s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: "Report"}, false, nil, &inv).Result
	}
	responseObject(t, call("ticket", "comment", "--url", url))
	responseObject(t, call("pr", "comment", "--url", fix.S("url")))
	if r := call("task", "complete", "--status", "done"); r.ExitCode != 1 || !strings.Contains(r.Stderr, base.T("en", "capabilities.task_runs.repair_required")) {
		t.Fatalf("%#v", r)
	}
}

func TestMemberRepairCanFinishAfterTicketCloses(t *testing.T) {
	world := branviltest.NewWorld(t, nil)
	ticket := world.SeedRepair("mira")
	url := ticket.S("url")
	s := memberWithWorld(t, world)
	world.PushChange("fix", "fix.txt", "fix")
	world.OpenPull("fix", []any{
		map[string]any{"url": "https://example.com/t/1"},
		map[string]any{"url": url, "closes": false},
	})
	inv := host.Invocation{PersonID: "alex", RunID: "repair-run", WorkKind: "ticket", WorkIdentity: url, Repair: true}
	call := func(args ...string) protocol.MemberResult {
		args = append(args, "--person", "alex", "--format", "json", "--content-stdin")
		return s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: "Report"}, false, nil, &inv).Result
	}
	responseObject(t, call("ticket", "comment", "--url", url))
	path := world.RepoPath() + "/tickets/" + ticket.S("key")
	world.Want(200, "PUT", path+"/assignee", world.Owner, map[string]any{"name": "alex"})
	if r := call("ticket", "update", "--url", url, "--state", "closed"); r.ExitCode == 0 || !strings.Contains(r.Stderr, base.T("en", "cli.member.ticket_state")) {
		t.Fatalf("closed by its assignee: %#v", r)
	}
	world.Want(200, "PATCH", path, world.Owner, map[string]any{"state": "closed"})
	responseObject(t, call("task", "complete", "--status", "done"))
}

func TestWorkflowTicketUpdateKeepsItsLaneAndRejectsInteractiveOnlyChanges(t *testing.T) {
	s := memberFixture(t, true)
	readProcedure(t, s, nil, creating)
	makeTicket := func(title string) string {
		return responseObject(t, ownerMember(t, s, "body", "ticket", "create", "--tracker", "acme/demo", "--title", title, "--human-approved"))["url"].(string)
	}
	current, other := makeTicket("Current"), makeTicket("Other")
	inv := host.Invocation{PersonID: "alex", RunID: "work", WorkKind: "ticket", WorkIdentity: current}
	for _, tc := range []struct {
		url     string
		options []string
		key     string
	}{
		{current, []string{"--assignee", "ben"}, "cli.member.ticket_update_interactive_only"},
		{other, []string{"--lane", "in_progress"}, "cli.member.ticket_update_interactive_only"},
		{other, []string{"--before", current}, "cli.member.ticket_order_workflow"},
		{current, []string{"--lane", "ready"}, "integrations.branvil.api.ticket_ready_current"},
	} {
		args := append([]string{"ticket", "update", "--person", "alex", "--url", tc.url, "--human-approved"}, tc.options...)
		result := s.Execute(t.Context(), protocol.MemberRequest{Arguments: args}, false, nil, &inv).Result
		if result.ExitCode != 1 || !strings.Contains(result.Stderr, base.T("en", tc.key)) {
			t.Fatalf("%#v", result)
		}
	}
	agent := s.Branvil.Agent("acme", "alex", "Alex", nil)
	defer agent.Close()
	for _, url := range []string{current, other} {
		view, err := agent.TicketView(t.Context(), url)
		if err != nil || view.Lane != "new" || view.Assignee != nil {
			t.Fatalf("%v %v", view, err)
		}
	}
}

func TestReceiverKeyUsesFrozenSurrogatesAndSeparators(t *testing.T) {
	if got := receiverKey("slack", "メンバー", "📝"); got != "10d73b1bcbbcb87126925c04c1abe60c04b4af26f77fe758c308c42cd9f7d8a5" {
		t.Fatal(got)
	}
}

func TestMissingCodeHostDoesNotBlockAnUnrelatedRunCompletion(t *testing.T) {
	s := memberFixture(t, false)
	read := ownerMember(t, s, "", "pr", "read", "--resource", "pull_requests", "--subject", "test")
	if read.ExitCode != 1 || !strings.Contains(read.Stderr, base.T("en", base.ErrServiceUnavailable.Key())) {
		t.Fatalf("%#v", read)
	}
	inv := host.Invocation{PersonID: "alex", RunID: "mention", WorkKind: "ticket_mention", WorkIdentity: "ticket"}
	writes := base.NewSharedWrites(s.IdentityRoot, s.Workspace)
	if err := writes.Transaction(func(w *base.Writer) error {
		_, err := observability.OpenRunStore(s.Workspace).Append(w, observability.RunRecord{
			RunID: inv.RunID, WorkKind: inv.WorkKind, MemberID: inv.PersonID, DeviceID: "fixture",
			ExecutionMode: observability.Autonomous, Status: observability.Running, StartedAt: base.FormatRFC3339(s.Now()),
		}, map[string]any{"kind": "evidence", "evidence_type": "issue_comment", "payload": map[string]any{"id": "kept"}},
			base.FormatRFC3339(s.Now()), observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result := s.Execute(t.Context(), protocol.MemberRequest{
		Arguments: []string{"task", "complete", "--person", "alex", "--status", "done", "--content-stdin"}, Stdin: "A reply was sent.",
	}, false, nil, &inv).Result
	if got := responseObject(t, result); got["status"] != "done" {
		t.Fatal(got)
	}
}

func TestWaitingRecipientsNeedAnActivePatrolAndReachableItem(t *testing.T) {
	s := memberFixture(t, true)
	prefs := filepath.Join(s.Workspace, ".guildbotics/config/team/members/ben/member.yml")
	readProcedure(t, s, nil, creating)
	url := responseObject(t, ownerMember(t, s, "body", "ticket", "create", "--tracker", "acme/demo", "--title", "Question", "--human-approved"))["url"].(string)
	inv := host.Invocation{PersonID: "alex", RunID: "waiting", WorkKind: "ticket_mention", WorkIdentity: url}
	call := func(body string, args ...string) protocol.MemberResult {
		args = append(args, "--person", "alex", "--format", "json", "--content-stdin")
		return s.Execute(t.Context(), protocol.MemberRequest{Arguments: args, Stdin: body}, false, nil, &inv).Result
	}
	responseObject(t, call("@ben can you check?", "ticket", "comment", "--url", url))
	failed := call("Waiting", "task", "complete", "--status", "asking", "--waiting-for", "ben")
	if failed.ExitCode != 1 || !strings.Contains(failed.Stderr, base.T("en", "capabilities.task_runs.waiting_item", "person", "ben")) {
		t.Fatalf("%#v", failed)
	}
	memberFile(t, prefs, "is_active: false\n")
	inactive := call("Waiting", "task", "complete", "--status", "asking", "--waiting-for", "ben")
	if inactive.ExitCode != 1 || !strings.Contains(inactive.Stderr, base.T("en", "cli.member.inactive_agent", "person", "ben")) {
		t.Fatal(inactive)
	}
	memberFile(t, prefs, "is_active: true\nroutine_commands:\n  - workflows/ticket_driven_workflow\n")
	unmet := call("Waiting", "task", "complete", "--status", "asking", "--waiting-for", "unknown")
	if unmet.ExitCode != 1 || !strings.Contains(unmet.Stderr, base.T("en", "capabilities.task_runs.waiting_member", "person", "unknown")) {
		t.Fatalf("%#v", unmet)
	}
	// The same reached ticket becomes unavailable before another turn can
	// decide to wait. The original provider failure must leave no result.
	other := s
	other.Branvil = nil
	lookup := other.Execute(t.Context(), protocol.MemberRequest{
		Arguments: []string{"task", "complete", "--person", "alex", "--status", "asking", "--waiting-for", "ben", "--content-stdin"}, Stdin: "Waiting",
	}, false, nil, &inv).Result
	if lookup.ExitCode != 1 || !strings.Contains(lookup.Stderr, base.T("en", base.ErrServiceUnavailable.Key())) {
		t.Fatalf("%#v", lookup)
	}
	record, err := observability.OpenRunStore(s.Workspace).Read(inv.RunID)
	if err != nil || record.Result != nil {
		t.Fatalf("%v %v", record, err)
	}
	accepted := responseObject(t, call("Waiting", "task", "complete", "--status", "asking", "--waiting-for", "ben"))
	waiting := accepted["waiting_for"].([]any)
	if len(waiting) != 1 || waiting[0] != "ben" {
		t.Fatal(accepted)
	}
}

func TestSimultaneousInteractiveAndBoundCommandsKeepTheirOwnRecords(t *testing.T) {
	s := memberFixture(t, true)
	readProcedure(t, s, nil, creating)
	url := responseObject(t, ownerMember(t, s, "body", "ticket", "create", "--tracker", "acme/demo", "--title", "Shared item", "--human-approved"))["url"].(string)
	inv := host.Invocation{PersonID: "alex", TraceID: "bound-trace", RunID: "bound-run", WorkKind: "ticket_mention", WorkIdentity: url}
	bound := make(chan protocol.MemberResult, 1)
	go func() {
		bound <- s.Execute(t.Context(), protocol.MemberRequest{
			Arguments: []string{"ticket", "comment", "--person", "alex", "--url", url, "--content-stdin"},
			Stdin:     "Bound",
		}, false, nil, &inv).Result
	}()
	interactive := responseObject(t, ownerMember(t, s, "Interactive", "ticket", "comment", "--url", url))
	fromBound := responseObject(t, <-bound)
	if interactive["body"] != "Interactive" || fromBound["body"] != "Bound" {
		t.Fatal(interactive, fromBound)
	}
	record, err := observability.OpenRunStore(s.Workspace).Read(inv.RunID)
	if err != nil || len(record.ProviderEvidence) != 1 {
		t.Fatalf("%v %v", record, err)
	}
	_, payload := evidence(record.ProviderEvidence[0])
	if payload["body"] != "Bound" {
		t.Fatal(payload)
	}
}

func TestMemberReadsPullFeedbackAndRepliesToTheRoot(t *testing.T) {
	e := newGitEntry(t)
	head := e.branch("change", "note.txt", "new\n")
	url := responseObject(t, e.operation(nil, "body", "pr", "create", "--repo", gitRepo, "--head", "change", "--title", "Change"))["url"].(string)
	read := func(resource string, options ...string) map[string]any {
		t.Helper()
		args := append([]string{"pr", "read", "--subject", url, "--resource", resource}, options...)
		page := responseObject(t, e.operation(nil, "", args...))
		items := page["items"].([]any)
		if len(items) != 1 || page["continuation"] != nil {
			t.Fatalf("%s: %v", resource, page)
		}
		return asObject(items[0])
	}
	pull := read("pull_requests")
	file := read("pull_request_files", "--params", `{"page_size":5}`)
	if pull["head_sha"] != head || pull["changed_files"] != float64(1) || file["patch_complete"] != true {
		t.Fatal(pull, file)
	}
	line := asObject(file["commentable_lines"].([]any)[0])
	other := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer other.Close()
	if _, err := other.ReviewComment(t.Context(), url, branvil.NewInline{
		Commit: head, Path: file["path"].(string), Line: uint64(line["line"].(float64)), Side: line["side"].(string), Body: "Why?",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Review(t.Context(), url, branvil.NewReview{Commit: head, Verdict: "comment", Body: "Review"}); err != nil {
		t.Fatal(err)
	}
	if _, err := other.CommentPull(t.Context(), url, "Question", nil); err != nil {
		t.Fatal(err)
	}
	root := asObject(read("pull_request_threads")["comments"].([]any)[0])
	if parent, ok := root["reply_to_id"]; !ok || parent != nil || root["body"] != "Why?" {
		t.Fatal(root)
	}
	feedback := objectAt(read("pull_request_readiness"), "feedback")
	for group, item := range map[string]map[string]any{
		"reviews": read("pull_request_reviews"), "comments": read("pull_request_comments"), "thread_comments": root,
	} {
		remarks := objectAt(feedback, group)
		if remarks["count"] != float64(1) || textAt(item, "id") == "" || objectAt(remarks, "latest")["id"] != item["id"] || textAt(item, "body") == "" {
			t.Fatal(group, remarks, item)
		}
	}
	readProcedure(t, e.s, nil, handling)
	readProcedure(t, e.s, nil, fixing)
	responseObject(t, e.operation(nil, "Answer", "pr", "reply", "--url", url, "--reply-target-id", root["id"].(string)))
	reply := asObject(read("pull_request_threads")["comments"].([]any)[1])
	if reply["reply_to_id"] != root["id"] || reply["body"] != "Answer" {
		t.Fatal(reply)
	}
}

func TestMemberDownloadsTheAttachmentsOfAPullBody(t *testing.T) {
	e := newGitEntry(t)
	e.branch("change", "note.txt", "new\n")
	author := e.s.Branvil.Agent("acme", "ben", "Ben", nil)
	defer author.Close()
	name := "after.png"
	file, err := author.UploadAttachment(t.Context(), gitRepo, &name, []byte("\x89PNG\r\n\x1a\nafter"))
	if err != nil {
		t.Fatal(err)
	}
	pull, err := author.CreatePull(t.Context(), gitRepo, branvil.NewPull{Head: "change", Title: "Change", Body: "![after](" + file.URL + ")"})
	if err != nil {
		t.Fatal(err)
	}
	page := responseObject(t, e.operation(nil, "", "pr", "read", "--subject", pull.View.URL, "--resource", "pull_request_attachments"))
	listed := asObject(page["items"].([]any)[0])
	dest := t.TempDir()
	download := e.s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{
		"pr", "attachment", "download", "--person", "alex", "--url", pull.View.URL, "--id", textAt(listed, "id"), "--dest", dest, "--format", "json",
	}}, false, nil, nil)
	if meta := responseObject(t, download.Result); meta["name"] != name || string(download.Payload) != "\x89PNG\r\n\x1a\nafter" {
		t.Fatal(meta, download.Payload)
	}
	target := asObject(download.Result.Metadata["download"])
	if target["destination"] != dest || !slices.Equal(target["attachment"].([]string), []string{name, file.ID}) {
		t.Fatal(target)
	}
}

func TestGuestDownloadReportsItsStartFailureWithoutOpeningHostPaths(t *testing.T) {
	s := memberFixture(t, true)
	upload := s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{
		"ticket", "attachment", "upload", "--person", "alex", "--repo", "acme/demo", "--file", "caller.png", "--format", "json",
	}, Data: map[string]any{"attachment_name": "caller.png"}}, false, bytes.NewReader([]byte("\x89PNG\r\n\x1a\nraw\x00\xff")), nil).Result
	attachment := responseObject(t, upload)
	if attachment["markdown"] != "![caller.png]("+attachment["url"].(string)+")" {
		t.Fatal(attachment)
	}
	readProcedure(t, s, nil, creating)
	url := responseObject(t, ownerMember(t, s, attachment["markdown"].(string), "ticket", "create", "--tracker", "acme/demo", "--title", "Attachment", "--human-approved"))["url"].(string)
	page := responseObject(t, ownerMember(t, s, "", "ticket", "read", "--resource", "ticket_attachments", "--subject", url))
	listed := asObject(page["items"].([]any)[0])
	if listed["id"] != attachment["id"] || listed["name"] != "caller.png" {
		t.Fatal(listed)
	}
	dest := filepath.Join(s.Workspace, "visitor-directory")
	processes := environment.NewGuestProcesses()
	jobs, err := processes.Take()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { jobs.Close(); jobs.Done() }()
	failure := &vm.Failure{Key: "capabilities.member_git.guest_start", Params: []string{"reason", "test failure"}}
	done := make(chan vm.GuestProcess, 1)
	go func() {
		select {
		case job := <-jobs.Jobs():
			done <- job.Process
			job.Reply <- environment.GuestResult{Err: failure}
		case <-t.Context().Done():
		}
	}()
	got := s.Guest(t.Context(), []string{"ticket", "attachment", "download", "--person", "alex", "--url", url, "--id", listed["id"].(string), "--dest", dest}, "",
		host.Invocation{PersonID: "alex", Cwd: "/workspace", Access: wire.CommandAccess{ReadOnly: true}}, processes)
	if got.ExitCode != 1 || got.Stderr != base.T("en", failure.Key, failure.Params...) || got.Stdout != "" {
		t.Fatalf("%#v", got)
	}
	select {
	case job := <-done:
		checkMountedGuest(t, "artifact_archive", job.Argv)
		if !slices.Contains(job.Argv, dest) || !bytes.Equal(job.Stdin, []byte("\x89PNG\r\n\x1a\nraw\x00\xff")) {
			t.Fatal(job.Argv)
		}
	default:
		t.Fatal("attachment was not sent to the guest")
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func startChatBatch(t *testing.T, s Service, inv host.Invocation) {
	t.Helper()
	now := s.Now()
	writes := base.NewSharedWrites(s.IdentityRoot, s.Workspace)
	if err := writes.Transaction(func(w *base.Writer) error {
		record := observability.RunRecord{RunID: inv.RunID, WorkKind: inv.WorkKind, MemberID: inv.PersonID,
			StartedAt: base.FormatRFC3339(now), ExecutionMode: observability.Autonomous, Status: observability.Running, DeviceID: "test-device"}
		_, err := observability.OpenRunStore(s.Workspace).Append(w, record,
			map[string]any{"kind": "evidence", "evidence_type": "chat_batch", "payload": map[string]any{"event_ids": []any{"original"}}},
			base.FormatRFC3339(now), observability.Redactor{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := NewReceiverHeartbeat(s.Workspace).Save("local", "alex", "general", "ready", now, now); err != nil {
		t.Fatal(err)
	}
}

func TestSlackRosterRetriesAndRefreshesAfterTokenChange(t *testing.T) {
	s := memberFixture(t, false)
	slack := slacktest.New(t)
	s.ChatTransport = slack.Transport
	s.ChatIdentities = &integrations.ChatIdentities{}
	memberFile(t, filepath.Join(s.Workspace, ".guildbotics/config/team/project.yml"), "language: en\nservices: {chat_service: {name: slack, base_url: "+slacktest.Base+"}}\n")
	s.Keychain = &memoryKey{}
	store, err := config.NewSecretStore(base.NewSharedWrites(s.IdentityRoot, s.Workspace), config.IdentityScope, config.DeviceKey{MachineRoot: filepath.Dir(s.Data), Keychain: s.Keychain})
	if err != nil {
		t.Fatal(err)
	}
	name := config.PersonSecretName("ben", "SLACK_BOT_TOKEN")
	if err := store.Set(name, "first"); err != nil {
		t.Fatal(err)
	}
	slack.BotUsers = map[string]string{"Bearer first": "U456", "Bearer second": "U789", "Bearer sender": "U123"}
	// calls are those made with the sender's token, or with the others.
	calls := func(sender bool) []slacktest.Call {
		return slices.DeleteFunc(slack.Calls(), func(c slacktest.Call) bool { return (c.Authorization == "Bearer sender") != sender })
	}
	check := func(want string, lookups int) {
		t.Helper()
		got := responseObject(t, ownerMember(t, s, "", "context"))
		mentions := map[string]string{}
		for _, raw := range got["roster"].([]any) {
			entry := asObject(raw)
			mentions[textAt(entry, "person_id")] = textAt(objectAt(objectAt(entry, "services"), "slack"), "mention")
		}
		if mentions["ben"] != want || len(calls(false)) != lookups {
			t.Fatalf("mentions %v, calls %v", mentions, calls(false))
		}
	}
	prefs := filepath.Join(s.Workspace, ".guildbotics/config/team/members/ben/member.yml")
	memberFile(t, prefs, "is_active: false\nmessage_channels: [{name: general, chat: {channel_id: C0GENERAL}}]\n")
	check("", 0)
	inactive := s.Execute(t.Context(), protocol.MemberRequest{Arguments: []string{"chat", "post", "--person", "ben", "--channel-id", "C01234567", "--content-stdin"}, Stdin: "Hello"}, false, nil, nil).Result
	if inactive.ExitCode != 1 || !strings.Contains(inactive.Stderr, base.T("en", "cli.member.inactive_agent", "person", "ben")) || len(slack.Calls()) != 0 {
		t.Errorf("inactive sender: %v, calls %d", inactive, len(slack.Calls()))
	}
	if err := store.Set(config.PersonSecretName("alex", "SLACK_BOT_TOKEN"), "sender"); err != nil {
		t.Fatal(err)
	}
	responseObject(t, ownerMember(t, s, "Hello @ben", "chat", "post", "--channel-id", "C01234567"))
	if sent := calls(true); len(calls(false)) != 0 || sent[len(sent)-1].Method != "chat.postMessage" || sent[len(sent)-1].Form.Get("text") != "Hello @ben" {
		t.Fatal("unexpected lookup or mention of inactive member")
	}
	memberFile(t, prefs, "is_active: true\n")
	slack.Reply("auth.test", 200, map[string]any{"ok": false, "error": "invalid_auth"})
	check("", 1)
	check("<@U456>", 2)
	check("<@U456>", 2)
	if err := store.Set(name, "second"); err != nil {
		t.Fatal(err)
	}
	check("<@U789>", 3)
}

func TestInactiveAssignee(t *testing.T) {
	s := memberFixture(t, true)
	memberFile(t, filepath.Join(s.Workspace, ".guildbotics/config/team/members/ben/member.yml"), "is_active: false\n")
	result := ownerMember(t, s, "body", "ticket", "create", "--tracker", "acme/demo", "--title", "Assignment", "--assignee", "ben", "--human-approved")
	if result.ExitCode != 1 || !strings.Contains(result.Stderr, base.T("en", "cli.member.inactive_agent", "person", "ben")) {
		t.Fatalf("assignment: %#v", result)
	}
}

func TestMemberReadsOwnerNoteChanges(t *testing.T) {
	s := memberFixture(t, false)
	result := responseObject(t, ownerMember(t, s, "Read carefully", "memory", "record", "--scope", "personal", "--title", "Instructions"))
	id := result["doc_id"].(string)
	store := capability.Memory{Root: filepath.Join(s.Workspace, ".guildbotics/state/documents"), Person: "owner", Device: "test", Now: s.Now, Writes: base.NewSharedWrites(s.IdentityRoot, s.Workspace), DecodeMetadata: config.ParseYAML}
	for _, action := range []string{"pin", "promote", "archive", "restore", "unpin"} {
		list, err := store.Notes()
		notes := list.Notes
		if err != nil || len(notes) != 1 {
			t.Fatalf("%v %v", notes, err)
		}
		if err := store.ChangeNote(capability.NoteChange{ID: id, Owner: notes[0].Owner, Revision: notes[0].Revision, Action: action}); err != nil {
			t.Fatal(err)
		}
		recall := responseObject(t, ownerMember(t, s, "", "memory", "recall", "--query", "carefully"))
		if (len(recall["results"].([]any)) == 1) != (action != "archive") {
			t.Fatalf("%s: %v", action, recall)
		}
		ctx := responseObject(t, ownerMember(t, s, "", "context"))
		found := false
		for _, row := range objectAt(ctx, "memory")["pinned"].([]any) {
			if asObject(row)["doc_id"] == id && asObject(row)["body"] == "Read carefully" {
				found = true
			}
		}
		if found != (action != "archive" && action != "unpin") {
			t.Fatalf("%s: pinned %t", action, found)
		}
	}
}
