package branviltest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"go.etcd.io/bbolt"

	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
)

// Records are the JSON records of table in the database db of a stopped
// server.
func Records(t testing.TB, db string, table store.Table) []any {
	t.Helper()
	var out []any
	edit(t, db, func(s *store.Store) error {
		return s.Read(func(r *store.Reader) error {
			entries, err := r.PrefixRaw(table, nil, nil, store.NoLimit)
			for _, e := range entries {
				var v any
				if err == nil {
					err = json.Unmarshal(e.Value, &v)
				}
				out = append(out, v)
			}
			return err
		})
	})
	return out
}

// EditRecords rewrites every JSON record of table in the database db of a
// stopped server with f.
func EditRecords(t testing.TB, db string, table store.Table, f func(v map[string]any)) {
	t.Helper()
	edit(t, db, func(s *store.Store) error {
		return s.Write(func(w *store.Writer) error {
			entries, err := w.PrefixRaw(table, nil, nil, store.NoLimit)
			for _, e := range entries {
				var v map[string]any
				if err == nil {
					// Numbers stay as written, and text unescaped, as serde
					// writes them.
					d := json.NewDecoder(bytes.NewReader(e.Value))
					d.UseNumber()
					err = d.Decode(&v)
				}
				if err == nil {
					f(v)
					var data bytes.Buffer
					enc := json.NewEncoder(&data)
					enc.SetEscapeHTML(false)
					if err = enc.Encode(v); err == nil {
						err = w.PutRaw(table, e.Key, bytes.TrimSuffix(data.Bytes(), []byte("\n")))
					}
				}
			}
			return err
		})
	})
}

// DeleteFirst removes the first entry of table in the database db of a
// stopped server.
func DeleteFirst(t testing.TB, db string, table store.Table) {
	t.Helper()
	edit(t, db, func(s *store.Store) error {
		return s.Write(func(w *store.Writer) error {
			entries, err := w.PrefixRaw(table, nil, nil, 1)
			if err != nil || len(entries) == 0 {
				return errors.Join(err, fmt.Errorf("%s is empty", table))
			}
			_, err = w.Del(table, entries[0].Key)
			return err
		})
	})
}

func edit(t testing.TB, db string, f func(s *store.Store) error) {
	t.Helper()
	s, err := store.Open(db, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := f(s); err != nil {
		t.Fatal(err)
	}
}

// Downgrade makes data, of a stopped server or a backup, one that a build of
// an earlier schema version left, with the records that write puts there.
func Downgrade(t testing.TB, data string, version uint64, write func(w *store.Writer) error) {
	t.Helper()
	db := branvil.Layout(data).DB()
	edit(t, db, func(s *store.Store) error {
		return s.Write(func(w *store.Writer) error {
			return errors.Join(write(w), w.Put(store.Meta, store.Key{}.S("schema_version"), version))
		})
	})
	file, err := bbolt.Open(db, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	later := []store.Table{store.Notices, store.IxNoticeKeys, store.IxNoticesUnsent}
	if version < 61 {
		later = append(later, store.Registered)
	}
	if err := errors.Join(file.Update(func(tx *bbolt.Tx) error {
		for _, table := range later {
			if err := tx.DeleteBucket([]byte(table)); err != nil {
				return err
			}
		}
		_, err := tx.CreateBucket([]byte("ix_repair_unnotified"))
		return err
	}), file.Close()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(data, "manifest.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var manifest map[string]any
	if err := errors.Join(err, json.Unmarshal(raw, &manifest)); err != nil {
		t.Fatal(err)
	}
	manifest["schema_version"] = version
	for _, item := range manifest["files"].([]any) {
		file := item.(map[string]any)
		content, err := os.ReadFile(filepath.Join(data, file["path"].(string)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		file["sha256"], file["bytes"] = hex.EncodeToString(sum[:]), len(content)
	}
	if raw, err = json.Marshal(manifest); err == nil {
		err = os.WriteFile(path, raw, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}
