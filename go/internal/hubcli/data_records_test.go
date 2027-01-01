package hubcli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/base/basetest"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/server/ops/membergit"
)

func TestHubDataUpgradesOldCheckoutRecords(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	archive := filepath.Join(env.Home, "archive")
	identity, workspace := filepath.Join(env.Home, "identity"), filepath.Join(env.Home, "work")
	checkout := "local/member_git/fixture/checkouts/first.json"
	runner := "local/member_git/fixture/runner-checkouts/runner/second.json"
	old := `{"repository":"fixture/demo","owner":"fixture","branch":"ticket/12"}`
	first := filepath.Join(archive, "0", ".guildbotics", checkout)
	second := filepath.Join(archive, "1", ".guildbotics", runner)
	writeFixture(t, first, old, 0o600)
	writeFixture(t, second, strings.Replace(old, "}", `,"discarded":true}`, 1), 0o600)
	if err := writeBackupManifest(archive, []string{identity, workspace}); err != nil {
		t.Fatal(err)
	}
	launch := func(action, file, reason string) {
		t.Helper()
		out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", action, "--data-dir", archive).CombinedOutput()
		if reason == "" {
			if err != nil {
				t.Fatalf("%s: %v\n%s", action, err, out)
			}
		} else if err == nil || !strings.Contains(string(out), file) || !strings.Contains(string(out), reason) {
			t.Fatalf("%s: %v\n%s", action, err, out)
		}
	}
	launch("check", first, "schema_version")
	writeFixture(t, second, `{"repository":false}`, 0o600)
	launch("upgrade", second, "Go string")
	writeFixture(t, second, `{@"synthetic-marker"}`, 0o600)
	launch("upgrade", second, "Invalid JSON syntax near byte")
	if data, err := os.ReadFile(first); err != nil || string(data) != old {
		t.Fatalf("upgrade changed the first root despite the invalid second root: %v", err)
	}
	writeFixture(t, second, strings.Replace(old, "}", `,"discarded":true}`, 1), 0o600)
	launch("upgrade", "", "")
	launch("upgrade", "", "")
	launch("check", "", "")
	for file, discarded := range map[string]string{first: "false", second: "true"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := membergit.CheckCheckout(data); err != nil {
			t.Fatalf("normal reader refused %s: %v", file, err)
		}
		if !strings.Contains(string(data), `"discarded":`+discarded) || !strings.Contains(string(data), `"removed":false`) {
			t.Fatalf("%s: wrong checkout flags: %s", file, data)
		}
	}
	// A version stamp alone cannot make an old shape readable.
	writeFixture(t, first, fmt.Sprintf(`{"schema_version":%d,"repository":"fixture/demo","owner":"fixture","branch":"ticket/12","discarded":false}`, base.LocalRecordSchemaVersion), 0o600)
	launch("check", first, "removed")
	launch("upgrade", first, "removed")
}

func TestHubDataChecksSavedRecordKinds(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	archive := filepath.Join(env.Home, "archive")
	root := filepath.Join(archive, "0", ".guildbotics")
	if err := writeBackupManifest(archive, []string{filepath.Join(env.Home, "identity")}); err != nil {
		t.Fatal(err)
	}

	// Workspace selection and command execution no longer read either file.
	for _, scope := range []string{"config/intelligences", "local"} {
		writeFixture(t, filepath.Join(root, scope, "cli_agent_filesystem_grants.yml"), "documents: [", 0o600)
	}
	out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", "check", "--data-dir", archive).CombinedOutput()
	if err != nil {
		t.Fatalf("obsolete grant files prevented checking the archive: %v\n%s", err, out)
	}

	t.Run("localized", func(t *testing.T) {
		const chat = "local/services/chat/channel.jsonl"
		const firstMessage = `{"message_id":"message","occurred_at":"2026-12-13T00:00:00Z"}` + "\n"
		const invalidReaction = firstMessage + `{"message_id":false,"reaction":"ack"}` + "\n"
		const invalidTimestamp = firstMessage + `{"message_id":"second","occurred_at":"fixture-invalid-time"}` + "\n"
		for _, fixture := range []struct{ file, data, language, reason string }{
			{"local/secrets.json", "{", "ja", "JSON が途中で終わっています"},
			{"config/settings.jsonl", "{}\n{@\n", "ja", "2 行目: JSON の"},
			{chat, invalidReaction, "en", "line 2: Expected message_id to be a string"},
			{chat, invalidTimestamp, "en", "line 2: Expected occurred_at to be an RFC3339 timestamp"},
			{chat, invalidReaction, "ja", "2 行目: message_id は文字列である必要があります"},
			{chat, invalidTimestamp, "ja", "2 行目: occurred_at は RFC3339 形式の日時である必要があります"},
		} {
			record := filepath.Join(root, filepath.FromSlash(fixture.file))
			writeFixture(t, record, fixture.data, 0o600)
			out, err := basetest.Command(t, "guildbotics", env.With("LANGUAGE", fixture.language),
				"server", "hub-data", "check", "--data-dir", archive).CombinedOutput()
			if err == nil || !strings.Contains(string(out), fixture.reason) || strings.Count(string(out), record) != 1 ||
				strings.Contains(string(out), "fixture-invalid-time") {
				t.Errorf("check did not safely localize %s (%s): %v\n%s", fixture.file, fixture.language, err, out)
			}
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
		}
	})

	cases := []struct{ file, data, reason string }{
		{"local/member_git/member/checkouts/record.json", "null", "invalid type"},
		{"local/member_git/member/runner-checkouts/slot/record.json", "null", "invalid type"},
		{"local/service.yml", "routine_interval_minutes: 0", "invalid service settings values"},
		{"local/schedules/fixture.json", "{}", "invalid schedule state"},
		{"local/agent-runtime/conversations/member/adapter/work.json", `{"version":2}`, "conversation record version"},
		{"local/services/chat/channel.jsonl", `{"message_id":"message","occurred_at":"2026-12-13T00:00:00Z"}` + "\n{@\n", "line 2: Invalid JSON syntax near byte"},
		{"local/chat-receivers/record.json", "{}", "requires state and checked_at"},
		{"local/chat-cache/local/member/threads/channel/thread.json", "null", "record object"},
		{"local/run/interactive_trace_state.json", "{}", "interactive sessions object"},
		{"local/secrets.json", "{}", "missing store_id"},
		{"config/team/members/mira/identity.yml", "relationships: peers", "hub-data upgrade"},
		{"config/team/members/mira/member.yml", "profile: {roles: {}}", "hub-data upgrade"},
		{"config/secrets.yml", "{}", "must contain only keys"},
		{"local/secrets.enc.json", "{}", "missing field `version`"},
		{"local/debug.env", "\xff", "invalid UTF-8"},
		{"state/task-runs/example/result.json", "{}", "run_id"},
		{"state/schema.json", `{"schema_version":0}`, "unsupported record schema"},
		{"state/workspace.json", "{}", "workspace_id"},
		{"state/events/2026/12/example.json", "null", "record object"},
		{"state/sessions/conversation.json", "null", "record object"},
		{"state/chat_state/local/member/receive_cutoff.json", "null", "record object"},
		{"state/chat_state/local/member/channels/channel.json", "null", "record object"},
		{"state/chat_state/local/member/pending_events/channel.json", "null", "record object"},
		{"state/chat_state/local/member/threads/channel/thread.json", "null", "record object"},
		{"state/documents/memory_events/device.jsonl", "{}\nnull\n", "line 2: expected a record object"},
		{"state/documents/team/example/body.md", "\xff", "invalid UTF-8"},
		{"state/documents/recency/device.json", "null", "record object"},
		{"state/documents/team/example/meta.yml", "- invalid", "record mapping"},
		{"local/new-kind/entry.db", "{}", "unclassified saved record"},
		{"state/new-kind/entry.yml", "{}", "unclassified saved record"},
	}
	for _, kind := range recordKinds {
		for _, pattern := range kind.patterns {
			count := 0
			for _, fixture := range cases {
				if matchesRecord(pattern, fixture.file) {
					count++
				}
			}
			if count != 1 {
				t.Errorf("record pattern %s has %d test cases, want one", pattern, count)
			}
		}
	}
	for _, fixture := range cases {
		t.Run(fixture.file, func(t *testing.T) {
			record := filepath.Join(root, filepath.FromSlash(fixture.file))
			writeFixture(t, record, fixture.data, 0o600)
			out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", "check", "--data-dir", archive).CombinedOutput()
			if err == nil || !strings.Contains(string(out), record) || !strings.Contains(string(out), fixture.reason) {
				t.Fatalf("check accepted or failed to diagnose %s: %v\n%s", fixture.file, err, out)
			}
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHubDataChecksEveryBranvilTable(t *testing.T) {
	t.Parallel()
	env := cliTestEnv(t).With("LANGUAGE", "en")
	archive := filepath.Join(env.Home, "archive")
	if err := os.MkdirAll(filepath.Join(archive, "0", ".guildbotics"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeBackupManifest(archive, []string{filepath.Join(env.Home, "identity")}); err != nil {
		t.Fatal(err)
	}
	layout := branvil.Layout(filepath.Join(archive, backupCodeHost))
	if err := layout.Create(); err != nil {
		t.Fatal(err)
	}
	db := layout.DB()
	mutate := func(t *testing.T, edit func(*store.Writer) error) {
		t.Helper()
		s, err := store.Open(db, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Write(edit); err != nil {
			s.Close()
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	tables := append(append([]store.Table{}, store.PrimaryTables...), store.IndexTables...)
	for _, table := range tables {
		t.Run(string(table), func(t *testing.T) {
			key := store.Key{}.S("broken")
			mutate(t, func(w *store.Writer) error { return w.PutRaw(table, key, []byte("broken")) })
			out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", "check", "--data-dir", archive).CombinedOutput()
			if err == nil || !strings.Contains(string(out), string(table)) || !strings.Contains(string(out), fmt.Sprintf("%x", key)) {
				t.Fatalf("check accepted or failed to identify %s: %v\n%s", table, err, out)
			}
			mutate(t, func(w *store.Writer) error {
				_, err := w.Del(table, key)
				return err
			})
		})
	}

	key := store.Key{}.S("schema_version")
	const badVersion = "synthetic-private-version"
	mutate(t, func(w *store.Writer) error {
		return w.PutRaw(store.Meta, key, []byte(`"`+badVersion+`"`))
	})
	out, err := basetest.Command(t, "guildbotics", env, "server", "hub-data", "check", "--data-dir", archive).CombinedOutput()
	if err == nil || !strings.Contains(string(out), fmt.Sprintf("%x", key)) ||
		!strings.Contains(string(out), "Go uint64") || strings.Contains(string(out), badVersion) {
		t.Fatalf("check did not safely diagnose metadata: %v\n%s", err, out)
	}
}
