package branviltest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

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
