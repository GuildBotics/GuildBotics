package branvil

import (
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/branvil/store"
)

func TestScanPrefixesPagesAcrossPrefixesAndSkipsWhatLiesBetween(t *testing.T) {
	t.Parallel()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	err = s.Write(func(w *store.Writer) error {
		for lane := range uint64(4) {
			for n := range uint64(3) {
				if err := w.Put(store.IxCards, store.Key{}.S("b").U(lane).U(n), lane*10+n); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	prefixes := [][]byte{store.Key{}.S("b").U(1), store.Key{}.S("b").U(3)}
	var seen, visited []uint64
	cursor := ""
	for {
		page, err := newPageReq([]byte("k"), "cards", 2, true, cursor)
		if err != nil {
			t.Fatal(err)
		}
		var got Page[uint64]
		err = s.Read(func(r *store.Reader) (err error) {
			got, err = scanPrefixes(page, r, store.IxCards, prefixes, func(_, v []byte) (*uint64, error) {
				var n uint64
				if err := store.Decode(v, &n); err != nil {
					return nil, err
				}
				visited = append(visited, n)
				if n%10 == 1 {
					return nil, nil
				}
				return &n, nil
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, got.Items...)
		if got.NextCursor == nil {
			break
		}
		cursor = *got.NextCursor
	}
	if !slices.Equal(seen, []uint64{10, 12, 30, 32}) {
		t.Errorf("seen %v", seen)
	}
	for _, n := range visited {
		if n/10 != 1 && n/10 != 3 {
			t.Fatalf("entries of other lanes were read: %v", visited)
		}
	}
}
