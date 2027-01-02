package branvil_test

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/branviltest"
	"guildbotics/go/internal/branvil/store"
)

// schema58 is a backup the Rust build (schema version 58) took of a
// service its tests drove through every table, the listing of that
// backup's tables, and what its API answered then.
const schema58 = "testdata/schema-58"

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
	if _, err := branvil.Restore(t.Context(), filepath.Join(schema58, "backup"), data, branviltest.GitPath(t), &b); err != nil {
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

// record is the JSON record of a hex value.
func record(t *testing.T, value string) (j branviltest.J) {
	t.Helper()
	raw, err := hex.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &j.V); err != nil {
		t.Fatal(err)
	}
	return j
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
	svc, err := branvil.Open(t.Context(), cfg, &branvil.MemoryVault{}, "http://127.0.0.1:9", branviltest.GitPath(t))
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
	if err := branvil.Upgrade(data, branviltest.GitPath(t), &out); err != nil || !strings.Contains(out.String(), "upgraded") {
		t.Fatalf("upgrade: %v, %s", err, out.String())
	}
	// The configuration loses only the setting of the Rust store.
	if got, err := os.ReadFile(layout.ConfigFile()); err != nil || string(got) != "[storage]\nread_concurrency = 4\n\n[ci]\nqueue_max = 9\n" {
		t.Fatalf("configuration: %q %v", got, err)
	}
	// The Rust store is kept as it was, and its place holds the file the
	// previous build refuses.
	if string(keptRedb(t, data)) != string(fixtureFile(t, "backup/branvil.redb")) {
		t.Error("the kept Rust store differs from the store upgraded")
	}
	if got, err := os.ReadFile(layout.Redb()); err != nil || string(got) != string(fixtureFile(t, "moved-branvil.redb")) {
		t.Errorf("the Rust store's place: %q %v", got, err)
	}
	out.Reset()
	if err := branvil.Upgrade(data, branviltest.GitPath(t), &out); err != nil || !strings.Contains(out.String(), "already has schema version") {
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
	if err := branvil.Upgrade(data, branviltest.GitPath(t), io.Discard); err != nil {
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
	if err := branvil.Upgrade(data, branviltest.GitPath(t), io.Discard); err == nil || !strings.Contains(err.Error(), "the server still reads it with the Rust build") {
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
	if err := branvil.Upgrade(data, branviltest.GitPath(t), io.Discard); err != nil {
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
	for what, err := range map[string]error{"upgrade": branvil.Upgrade(data, branviltest.GitPath(t), io.Discard), "start": startError(t, data)} {
		if err == nil || !strings.Contains(err.Error(), "is missing") {
			t.Errorf("%s without branvil.db: %v", what, err)
		}
	}
}

func TestRestoringABackupOfTheRustBuildKeepsEveryRecord(t *testing.T) {
	t.Parallel()
	data, out := restoreSchema58(t)
	if !strings.Contains(out, "upgraded the backup from schema version 58 to 62") {
		t.Errorf("restore: %s", out)
	}
	// Every record is as the Rust build wrote it, and the restore's check
	// passed.
	var want map[string][][2]string
	fixtureJSON(t, "tables.json", &want)
	want["meta"] = [][2]string{{hex.EncodeToString(store.Key{}.S("schema_version")), hex.EncodeToString([]byte("62"))}}
	got := tables(t, branvil.Layout(data).DB())
	// The notice of its repair, which the webhook did not have, is a record of
	// its own.
	delete(want, "ix_repair_unnotified")
	want["counters"] = slices.Insert(want["counters"], 2, [2]string{hex.EncodeToString(store.Key{}.S("notice")), hex.EncodeToString([]byte("1"))})
	moved := 0
	for i, entry := range want["tickets"] {
		if old := record(t, entry[1]); !old.Null("repair", "notice") {
			moved++
			delete(old.At("repair").V.(map[string]any), "notice")
			if !reflect.DeepEqual(record(t, got["tickets"][i][1]), old) {
				t.Errorf("the repair: %s", record(t, got["tickets"][i][1]))
			}
			want["tickets"][i] = got["tickets"][i]
		}
	}
	if moved != 1 || len(got["notices"]) != 1 {
		t.Fatalf("%d repairs had a notice, %d are kept", moved, len(got["notices"]))
	}
	if n := record(t, got["notices"][0][1]); n.S("title") != "Main verification failed: acme/ops main 70025ac (verify)" ||
		n.S("url") != "http://127.0.0.1:64023/workspaces/acme/repos/ops/tickets/1" || !n.B("unsent") {
		t.Errorf("the notice: %s", n)
	}
	for name, entries := range want {
		if !reflect.DeepEqual(got[name], entries) {
			t.Errorf("table %s: %d entries, want %d", name, len(got[name]), len(entries))
		}
	}
	if string(keptRedb(t, data)) != string(fixtureFile(t, "backup/branvil.redb")) {
		t.Error("the kept Rust store differs from the backup's")
	}
	// The service answers as the Rust build did before its backup, on the
	// backup's clock: some answers are of the time they are asked at, such
	// as the next release's name, of that day.
	var manifest struct {
		BaseURL   string    `json:"base_url"`
		CreatedAt time.Time `json:"created_at"`
	}
	fixtureJSON(t, "backup/manifest.json", &manifest)
	var answers map[string]any
	fixtureJSON(t, "api.json", &answers)
	// The Rust build predates reservations.
	releases := answers["/repos/acme%2Fdemo/releases"].(map[string]any)
	releases["reserved"] = []any{}
	// The first release also contains the initial commit in the restored history.
	releases["releases"].([]any)[0].(map[string]any)["has_other_commits"] = true
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(manifest.CreatedAt))
		s := branviltest.StartAs(t, data, &branvil.MemoryVault{}, manifest.BaseURL)
		for path, answer := range answers {
			if got := s.OK(path, branviltest.OwnerToken); !reflect.DeepEqual(got.V, answer) {
				t.Errorf("%s:\n%s\nwant\n%v", path, got.String(), answer)
			}
		}
	})
}

// Schema 59 had no release plan in the repository.
func TestUpgradeReleaseSchedules(t *testing.T) {
	t.Parallel()
	w := branviltest.NewWorld(t, nil)
	path := w.RepoPath()
	w.PushChange("old", branvil.PipelinePath, "[release]\nschedule=['08:00','*:35']\ntime_zone='Asia/Tokyo'\n"+branviltest.Pipeline("test"))
	w.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": w.OK(path, w.Owner).N("revision"), "default_branch": "old"})
	w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": "acme/manual", "default_branch": "main"})
	w.PushTo("acme/manual", "main")
	broken := map[string]string{
		"badtime":   "[release]\nschedule=['noon']\n" + branviltest.Pipeline("test"),
		"syntax":    "[release",
		"badjob":    "[release]\nschedule=['08:00']\n[[jobs]]\nname='bad'\n",
		"emptyzone": "[release]\ntime_zone=''\nschedule=['*:30']\n" + branviltest.Pipeline("test"),
	}
	for name, content := range broken {
		repo := "acme/" + name
		w.Want(201, "POST", "/repos", w.Owner, map[string]any{"path": repo, "default_branch": "main"})
		w.PushChange(name, branvil.PipelinePath, content)
		w.PushTo(repo, name+":main")
	}
	backup := filepath.Join(w.Dir, "backup")
	w.Want(200, "POST", "/admin/backup", w.Owner, map[string]any{"to": backup})
	w.Stop()
	for _, data := range []string{w.Data, backup} {
		branviltest.Downgrade(t, data, 59, func(*store.Writer) error { return nil })
	}
	dir := branvil.Layout(w.Data).RepoDir(branviltest.Repo)
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	err := branvil.Upgrade(w.Data, branviltest.GitPath(t), io.Discard)
	if err == nil {
		t.Fatal("missing repository accepted")
	}
	old, err := store.Open59(branvil.Layout(w.Data).DB())
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	if err = os.Rename(dir+".away", dir); err != nil {
		t.Fatal(err)
	}
	var report strings.Builder
	if err = branvil.Upgrade(w.Data, branviltest.GitPath(t), &report); err != nil {
		t.Fatal(err)
	}
	for name := range broken {
		if !strings.Contains(report.String(), "acme/"+name) {
			t.Fatal(report.String())
		}
	}
	if err = branvil.Check(w.Data, io.Discard); err != nil {
		t.Fatal(err)
	}
	verify := func(data string) {
		t.Helper()
		if _, err := store.Open59(branvil.Layout(data).DB()); err == nil {
			t.Fatal("old reader accepted upgraded database")
		}
		s := branviltest.Start(t, data, &branvil.MemoryVault{})
		for name := range broken {
			v := s.OK("/repos/"+branviltest.Encode("acme/"+name)+"/releases", w.Owner)
			if len(v.Items("schedule")) != 0 || !v.Null("next_at") {
				t.Fatal(v)
			}
		}
		got := s.OK(path+"/releases", w.Owner)
		if got.S("schedule", 0) != "08:00" || got.S("schedule", 1) != "*:35" || got.S("time_zone") != "Asia/Tokyo" {
			t.Fatal(got)
		}
		if manual := s.OK("/repos/"+branviltest.Encode("acme/manual")+"/releases", w.Owner); len(manual.Items("schedule")) != 0 || !manual.Null("next_at") {
			t.Fatal(manual)
		}
		s.Want(200, "PATCH", path, w.Owner, map[string]any{"revision": s.OK(path, w.Owner).N("revision"), "release_plan": releasePlanInput("09:45", "UTC")})
		s.Stop()
		if err := branvil.Upgrade(data, branviltest.GitPath(t), io.Discard); err != nil {
			t.Fatal(err)
		}
		s = branviltest.Start(t, data, &branvil.MemoryVault{})
		defer s.Stop()
		if got := s.OK(path+"/releases", w.Owner); got.S("schedule", 0) != "09:45" {
			t.Fatal(got)
		}
	}
	verify(w.Data)
	if err = os.RemoveAll(w.Data); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(w.Dir, "restored")
	if _, err = branvil.Restore(t.Context(), backup, restored, branviltest.GitPath(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	verify(restored)
}
