package branvil_test

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

// schema58 is a backup the Rust build (schema version 58) took of a
// service its tests drove through every table, the listing of that
// backup's tables, and what its API answered then.
const schema58 = "../../../crates/branvil/tests/fixtures/schema-58"

func fixtureJSON(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(schema58, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

func fixtureFile(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(schema58, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// restoreSchema58 restores the fixture's backup into a new data directory,
// which the restore upgrades.
func restoreSchema58(t *testing.T) (data, out string) {
	t.Helper()
	data = filepath.Join(t.TempDir(), "data")
	var b strings.Builder
	if err := branvil.Restore(t.Context(), filepath.Join(schema58, "backup"), data, branviltest.GitPath(t), &b); err != nil {
		t.Fatalf("restore: %v, %s", err, b.String())
	}
	return data, b.String()
}

// schema58Data is a data directory of the Rust build: the fixture's
// repositories and files, its store not upgraded.
func schema58Data(t *testing.T) string {
	t.Helper()
	data, _ := restoreSchema58(t)
	layout := branvil.Layout(data)
	kept, err := filepath.Glob(filepath.Join(data, "branvil-schema-58-*.redb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append(kept, layout.DB()) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for path, name := range map[string]string{layout.Redb(): "backup/branvil.redb", layout.ConfigFile(): "backup/config.toml"} {
		if err := os.WriteFile(path, fixtureFile(t, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return data
}

// tables are every table of the database db: name → [hex key, hex value].
func tables(t *testing.T, db string) map[string][][2]string {
	t.Helper()
	s, err := store.Open(db, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := map[string][][2]string{}
	if err := s.Read(func(r *store.Reader) error {
		for _, table := range append(store.PrimaryTables[:len(store.PrimaryTables):len(store.PrimaryTables)], store.IndexTables...) {
			entries, err := r.PrefixRaw(table, nil, nil, store.NoLimit)
			for _, e := range entries {
				out[string(table)] = append(out[string(table)], [2]string{hex.EncodeToString(e.Key), hex.EncodeToString(e.Value)})
			}
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func keptRedb(t *testing.T, data string) []byte {
	t.Helper()
	kept, err := filepath.Glob(filepath.Join(data, "branvil-schema-58-*.redb"))
	if err != nil || len(kept) != 1 {
		t.Fatalf("copies of the Rust store: %v %v", kept, err)
	}
	raw, err := os.ReadFile(kept[0])
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// startError is the error starting the service on data gives, as the
// server reads its configuration and opens the service.
func startError(t *testing.T, data string) error {
	t.Helper()
	cfg, err := branvil.LoadConfig("", data)
	if err != nil {
		return err
	}
	svc, err := branvil.Open(cfg, &branvil.MemoryVault{}, "http://127.0.0.1:9", branviltest.GitPath(t))
	if err == nil {
		err = svc.Close()
	}
	return err
}

func TestAnUpgradedStoreServesOnlyAfterACheck(t *testing.T) {
	t.Parallel()
	data := schema58Data(t)
	layout := branvil.Layout(data)
	settings := "[storage]\ncache_size_mib = 32\nread_concurrency = 4\n\n[ci]\nqueue_max = 9\n"
	if err := os.WriteFile(layout.ConfigFile(), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	refuses := func(why string) {
		t.Helper()
		if err := startError(t, data); err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("start: %v, want %q", err, why)
		}
	}
	unchecked := "has not passed `guildbotics server hub-data check` since"
	// The Rust build's data, its configuration included, is refused with
	// the upgrade named, before the configuration is read.
	upgrade := "run `guildbotics server hub-data upgrade`"
	refuses(upgrade)
	if err := branvil.Check(data, io.Discard); err == nil || !strings.Contains(err.Error(), upgrade) {
		t.Fatalf("check: %v", err)
	}
	var out strings.Builder
	if err := branvil.Upgrade(data, &out); err != nil || !strings.Contains(out.String(), "upgraded") {
		t.Fatalf("upgrade: %v, %s", err, out.String())
	}
	// The configuration loses only the setting of the Rust store.
	if got, err := os.ReadFile(layout.ConfigFile()); err != nil || string(got) != "[storage]\nread_concurrency = 4\n\n[ci]\nqueue_max = 9\n" {
		t.Fatalf("configuration: %q %v", got, err)
	}
	// The Rust store is kept as it was, and its place holds the file the
	// Rust build refuses (crates/branvil/tests/maintenance.rs).
	if string(keptRedb(t, data)) != string(fixtureFile(t, "backup/branvil.redb")) {
		t.Error("the kept Rust store differs from the store upgraded")
	}
	if got, err := os.ReadFile(layout.Redb()); err != nil || string(got) != string(fixtureFile(t, "moved-branvil.redb")) {
		t.Errorf("the Rust store's place: %q %v", got, err)
	}
	out.Reset()
	if err := branvil.Upgrade(data, &out); err != nil || !strings.Contains(out.String(), "already has schema version") {
		t.Fatalf("second upgrade: %v, %s", err, out.String())
	}
	refuses(unchecked)
	branviltest.DeleteFirst(t, layout.DB(), store.IxCards)
	if err := branvil.Check(data, io.Discard); err == nil || !strings.Contains(err.Error(), "index problem") {
		t.Fatalf("check of a broken index: %v", err)
	}
	refuses(unchecked)
	if err := branvil.Reindex(data, io.Discard); err != nil {
		t.Fatal(err)
	}
	// A reindex does not mark the database checked.
	refuses(unchecked)
	// The check reads the configuration the server reads next.
	converted, err := os.ReadFile(layout.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.ConfigFile(), append(converted, "\nunknown = 1\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := branvil.Check(data, io.Discard); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("check of an unknown setting: %v", err)
	}
	if err := os.WriteFile(layout.ConfigFile(), converted, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := branvil.Check(data, &out); err != nil || !strings.Contains(out.String(), "indexes: ok") {
		t.Fatalf("check: %v, %s", err, out.String())
	}
	checked := tables(t, layout.DB())
	if err := branvil.Upgrade(data, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tables(t, layout.DB()), checked) {
		t.Error("an upgrade of an upgraded store changed it")
	}
	s := branviltest.Start(t, data, &branvil.MemoryVault{})
	if got := s.OK("/me", branviltest.OwnerToken).S("name"); got != "alice" {
		t.Errorf("me: %q", got)
	}
}

func TestAFailedUpgradeLeavesTheRustStoreInUse(t *testing.T) {
	t.Parallel()
	data := schema58Data(t)
	layout := branvil.Layout(data)
	settings, err := os.ReadFile(layout.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	// A configuration this build could not start with stops the upgrade
	// before the store moves.
	if err := os.WriteFile(layout.ConfigFile(), []byte("[storage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := branvil.Upgrade(data, io.Discard); err == nil || !strings.Contains(err.Error(), "the server still reads it with the Rust build") {
		t.Fatalf("upgrade: %v", err)
	}
	if got, err := os.ReadFile(layout.Redb()); err != nil || string(got) != string(fixtureFile(t, "backup/branvil.redb")) {
		t.Fatalf("the Rust store changed: %v", err)
	}
	if kept, _ := filepath.Glob(filepath.Join(data, "branvil-schema-58-*")); len(kept) != 0 {
		t.Errorf("a failed upgrade kept a copy: %v", kept)
	}
	if err := branvil.Check(data, io.Discard); err == nil || !strings.Contains(err.Error(), "run `guildbotics server hub-data upgrade`") {
		t.Fatalf("check after a failed upgrade: %v", err)
	}
	// Once the configuration reads, the upgrade starts again from the Rust
	// store.
	if err := os.WriteFile(layout.ConfigFile(), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := branvil.Upgrade(data, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := branvil.Check(data, io.Discard); err != nil {
		t.Fatal(err)
	}
	if string(keptRedb(t, data)) != string(fixtureFile(t, "backup/branvil.redb")) {
		t.Error("the kept Rust store differs from the store upgraded")
	}
	// A moved store that went missing is refused, not started empty.
	if err := os.Rename(layout.DB(), layout.DB()+".away"); err != nil {
		t.Fatal(err)
	}
	for what, err := range map[string]error{"upgrade": branvil.Upgrade(data, io.Discard), "start": startError(t, data)} {
		if err == nil || !strings.Contains(err.Error(), "is missing") {
			t.Errorf("%s without branvil.db: %v", what, err)
		}
	}
}

func TestRestoringABackupOfTheRustBuildKeepsEveryRecord(t *testing.T) {
	t.Parallel()
	data, out := restoreSchema58(t)
	if !strings.Contains(out, "upgraded the backup from schema version 58 to 59") {
		t.Errorf("restore: %s", out)
	}
	// Every record is as the Rust build wrote it, and the restore's check
	// passed.
	var want map[string][][2]string
	fixtureJSON(t, "tables.json", &want)
	want["meta"] = [][2]string{{hex.EncodeToString(store.Key{}.S("schema_version")), hex.EncodeToString([]byte("59"))}}
	got := tables(t, branvil.Layout(data).DB())
	for name, entries := range want {
		if !reflect.DeepEqual(got[name], entries) {
			t.Errorf("table %s: %d entries, want %d", name, len(got[name]), len(entries))
		}
	}
	if string(keptRedb(t, data)) != string(fixtureFile(t, "backup/branvil.redb")) {
		t.Error("the kept Rust store differs from the backup's")
	}
	// The service answers as the Rust build did before its backup.
	var manifest struct {
		BaseURL string `json:"base_url"`
	}
	fixtureJSON(t, "backup/manifest.json", &manifest)
	var answers map[string]any
	fixtureJSON(t, "api.json", &answers)
	s := branviltest.StartAs(t, data, &branvil.MemoryVault{}, manifest.BaseURL)
	for path, answer := range answers {
		before := time.Now().UTC()
		got := s.OK(path, branviltest.OwnerToken)
		after := time.Now().UTC()
		if path == "/repos/acme%2Fdemo/releases" {
			// The next release's name is of the day it is asked on: it
			// continues the restored tags of the backup's day, and starts
			// at 1 on any other day, when no tag of that day was restored.
			release := answer.(map[string]any)
			taken := release["next_name"].(string)
			named := func(day time.Time) string {
				stem := "release/" + day.Format("2006-01-02") + "-"
				if strings.HasPrefix(taken, stem) {
					return taken
				}
				return stem + "1"
			}
			release["next_name"] = named(before)
			if next, _ := got.V.(map[string]any)["next_name"].(string); next == named(after) {
				release["next_name"] = next
			}
		}
		if !reflect.DeepEqual(got.V, answer) {
			t.Errorf("%s:\n%s\nwant\n%v", path, got.String(), answer)
		}
	}
}
