package store

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.etcd.io/bbolt"
)

// fixture is the Rust build's store of schema version 58, as a backup of a
// service the Rust tests drove through every table, and the listing of its
// tables those tests checked it against.
const fixture = "../testdata/schema-58"

// listing is every table of the fixture's store: name → [hex key, hex value].
func listing(t *testing.T) map[string][][2]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "tables.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tables map[string][][2]string
	if err := json.Unmarshal(raw, &tables); err != nil {
		t.Fatal(err)
	}
	return tables
}

// fixtureCopy is a copy of the fixture's store that a test may change.
func fixtureCopy(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "backup", "branvil.redb"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "branvil.redb")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFromRedbCopiesEveryTableByteForByte(t *testing.T) {
	t.Parallel()
	want := listing(t)
	redb := fixtureCopy(t)
	// The fixture covers every table, and its trees have branch pages and
	// pages longer than one page size.
	d, err := OpenRedb(redb)
	if err != nil {
		t.Fatal(err)
	}
	branches, long := 0, 0
	for _, table := range d.Tables() {
		if table.root != nil {
			if table.root.page>>59 > 0 {
				long++
			}
			page, err := d.page(table.root.page)
			if err != nil {
				t.Fatal(err)
			}
			if page[0] == redbBranch {
				branches++
			}
		}
	}
	_ = d.Close()
	if branches == 0 || long == 0 {
		t.Errorf("of the fixture's tables, %d have a branch page and %d a long page", branches, long)
	}
	later := []Table{Registered, Notices, IxNoticeKeys, IxNoticesUnsent}
	for _, table := range append(PrimaryTables[:len(PrimaryTables):len(PrimaryTables)], IndexTables...) {
		if !slices.Contains(later, table) && len(want[string(table)]) == 0 {
			t.Errorf("the fixture has no entry in %s", table)
		}
	}

	path := filepath.Join(t.TempDir(), "branvil.db")
	dropped, err := FromRedb(redb, path)
	if err != nil || !slices.Equal(dropped, []string{"ix_repair_unnotified"}) {
		t.Fatalf("dropped %v: %v", dropped, err)
	}
	delete(want, "ix_repair_unnotified")
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got := map[string][][2]string{}
	if err := db.View(func(tx *bbolt.Tx) error {
		return tx.ForEach(func(name []byte, b *bbolt.Bucket) error {
			return b.ForEach(func(k, v []byte) error {
				got[string(name)] = append(got[string(name)], [2]string{hex.EncodeToString(k), hex.EncodeToString(v)})
				return nil
			})
		})
	}); err != nil {
		t.Fatal(err)
	}
	// Only the version changes, and the upgrade marks the store unchecked.
	meta := func(key []byte, value string) [2]string {
		return [2]string{hex.EncodeToString(key), hex.EncodeToString([]byte(value))}
	}
	if !slices.Contains(want[string(Meta)], meta(versionKey(), "58")) {
		t.Fatalf("fixture meta: %v", want[string(Meta)])
	}
	want[string(Meta)] = []([2]string){meta(versionKey(), "59"), meta(uncheckedKey(), "true")}
	slices.SortFunc(want[string(Meta)], func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	for name, entries := range want {
		if !slices.Equal(got[name], entries) {
			t.Errorf("table %s: %d entries, want %d", name, len(got[name]), len(entries))
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d tables, want %d", len(got), len(want))
	}
}

func TestRedbRefusesAFileItsWriterDidNotClose(t *testing.T) {
	t.Parallel()
	redb := fixtureCopy(t)
	raw, err := os.ReadFile(redb)
	if err != nil {
		t.Fatal(err)
	}
	raw[9] |= 2
	if err := os.WriteFile(redb, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "branvil.db")
	if _, err := FromRedb(redb, path); err == nil || !strings.Contains(err.Error(), "did not close") {
		t.Fatalf("unclosed file: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("a refused file left %s: %v", path, err)
	}
}

func TestRedbRefusesAPageThatDoesNotMatchItsChecksum(t *testing.T) {
	t.Parallel()
	redb := fixtureCopy(t)
	d, err := OpenRedb(redb)
	if err != nil {
		t.Fatal(err)
	}
	// Change the first byte of the first key of the tickets' root page.
	i := slices.IndexFunc(d.Tables(), func(table RedbTable) bool { return table.Name == string(Tickets) })
	root := d.Tables()[i].root
	page, err := d.page(root.page)
	if err != nil {
		t.Fatal(err)
	}
	keys := 4 + 8*int(binary.LittleEndian.Uint16(page[2:]))
	if page[0] == redbBranch {
		keys = 8 + 28*int(binary.LittleEndian.Uint16(page[2:])) + 24
	}
	at, _, err := d.offset(root.page)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	f, err := os.OpenFile(redb, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{page[keys] ^ 1}, int64(at)+int64(keys)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	path := filepath.Join(t.TempDir(), "branvil.db")
	if _, err := FromRedb(redb, path); err == nil || !strings.Contains(err.Error(), "does not match its checksum") {
		t.Fatalf("changed page: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("a refused file left %s: %v", path, err)
	}
}
