package member

import (
	"go.yaml.in/yaml/v3"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/observability"
)

func memoryFixture(t *testing.T) Memory {
	t.Helper()
	dir := t.TempDir()
	return Memory{
		DecodeMetadata: func(raw string) (any, error) {
			var value map[string]any
			err := yaml.Unmarshal([]byte(raw), &value)
			return value, err
		},
		Root: filepath.Join(dir, ".guildbotics", "state", "documents"), Person: "alex", Device: "one",
		Writes: base.NewSharedWrites(filepath.Join(dir, "identity"), dir), Now: func() time.Time { return time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC) },
		Mask: observability.RedactorWithMinLength([]string{"z9k4"}, 4),
	}
}

func TestMemoryMasksDocumentsAndKeepsScopedRecordsAcrossDevices(t *testing.T) {
	m := memoryFixture(t)
	title, text := "First z9k4", "Straße z9k4"
	result, err := m.Record("personal", MemoryEdit{Title: &title, Body: &text}, false)
	if err != nil {
		t.Fatal(err)
	}
	id := result["doc_id"].(string)
	if _, err := m.Get("../personal/"+id, "team"); err == nil || err.Error() != "cli.member.memory_id" {
		t.Fatalf("cross-scope document: %v", err)
	}
	if result["title"] != "First ***" || result["path"] != "documents/personal/alex/"+id {
		t.Fatalf("%#v", result)
	}
	hits, err := m.Recall([]string{"STRASSE"}, false, 20)
	if err != nil {
		t.Fatal(err)
	}
	match := hits["results"].([]map[string]any)
	if len(match) != 1 || match[0]["doc_id"] != id || match[0]["snippet"] != "Straße ***" {
		t.Fatalf("%#v", hits)
	}
	second := m
	second.Device = "two"
	second.Now = func() time.Time { return m.Now().Add(-time.Hour) }
	promoted, err := second.Move(id, "", true, false)
	if err != nil || promoted["path"] != "documents/team/"+id {
		t.Fatalf("%#v %v", promoted, err)
	}
	uses, err := second.latest()
	if err != nil || uses[id] != "2026-05-01T00:00:00.000001Z" {
		t.Fatalf("%#v %v", uses, err)
	}
	archived, err := second.Move(id, "team", false, false)
	if err != nil || archived["path"] != "documents/team/archived/"+id {
		t.Fatalf("%#v %v", archived, err)
	}
	if _, err := m.Get(id, ""); err == nil || err.Error() != "cli.member.memory_missing" {
		t.Fatal(err)
	}
	journal, err := os.ReadFile(filepath.Join(m.Root, "memory_events", "one.jsonl"))
	if err != nil || strings.Contains(string(journal), "z9k4") || strings.Count(string(journal), "\n") != 2 {
		t.Fatalf("%q %v", journal, err)
	}
}

func TestMemoryPolicyAndOversizedEditDoNotReplaceSavedDocument(t *testing.T) {
	m := memoryFixture(t)
	kind, body := "policy", "Policy text"
	edit := MemoryEdit{Kind: &kind, Body: &body}
	if _, err := m.Record("team", edit, false); err == nil || err.Error() != "cli.member.memory_policy_approval" {
		t.Fatal(err)
	}
	doc, err := m.Record("personal", edit, true)
	if err != nil {
		t.Fatal(err)
	}
	id := doc["doc_id"].(string)
	tooLarge := strings.Repeat("x", memoryFileLimit+1)
	if _, err := m.Update(id, "team", MemoryEdit{Body: &tooLarge}, true); err == nil || err.Error() != "cli.member.memory_too_large" {
		t.Fatal(err)
	}
	got, err := m.Get(id, "team")
	if err != nil || got["body"] != body {
		t.Fatalf("%#v %v", got, err)
	}
	m.Autonomous = true
	if _, err := m.Record("team", edit, true); err == nil || err.Error() != "cli.member.memory_policy_autonomous" {
		t.Fatal(err)
	}
}

func TestOversizedAuditKeepsItsIdentifyingAttributes(t *testing.T) {
	m := memoryFixture(t)
	path := filepath.Join(m.Root, "memory_events", "one.jsonl")
	if err := writeAudit(m.Writes, path, map[string]any{"payload": strings.Repeat("x", 1000),
		"attributes": map[string]any{"memory.action": "get", "memory.path": "documents/team/x"}}, 800); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"attributes":{"memory.action":"get"}`) ||
		!strings.Contains(string(data), `"truncated":true`) || len(data) > 800 {
		t.Fatalf("%q %v", data, err)
	}
}

func TestConcurrentPolicyRecordsKeepOneTeamDocument(t *testing.T) {
	m := memoryFixture(t)
	kind, title, body := "policy", "Policy", "Rules"
	const writes = 4
	type result struct {
		document map[string]any
		err      error
	}
	results := make(chan result, writes)
	for range writes {
		go func() {
			d, err := m.Record("team", MemoryEdit{Kind: &kind, Title: &title, Body: &body}, true)
			results <- result{d, err}
		}()
	}
	id := ""
	for range writes {
		saved := <-results
		if saved.err != nil {
			t.Fatal(saved.err)
		}
		got := saved.document["doc_id"].(string)
		if id != "" && got != id {
			t.Fatalf("duplicate policies %s and %s", id, got)
		}
		id = got
	}
	docs, err := m.documents("team")
	if err != nil || len(docs) != 1 || docs[0].meta["pinned"] != true {
		t.Fatalf("%v %v", docs, err)
	}
}

func TestMemoryAuditFailureLeavesTheDocumentAndOtherDevicesAlone(t *testing.T) {
	m := memoryFixture(t)
	journal := filepath.Join(m.Root, "memory_events")
	if err := os.MkdirAll(filepath.Join(journal, "one.jsonl"), 0755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(journal, "two.jsonl")
	if err := os.WriteFile(other, []byte("other device\n"), 0600); err != nil {
		t.Fatal(err)
	}
	title, body := "Title", "Body"
	saved, err := m.Record("team", MemoryEdit{Title: &title, Body: &body}, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Get(saved["doc_id"].(string), "team")
	if err != nil || got["body"] != body {
		t.Fatalf("%v %v", got, err)
	}
	raw, err := os.ReadFile(other)
	if err != nil || string(raw) != "other device\n" {
		t.Fatalf("%q %v", raw, err)
	}
}
