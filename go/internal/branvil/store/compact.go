package store

import (
	"errors"
	"os"

	"go.etcd.io/bbolt"
)

// CompactOffline rebuilds a staged database with native page sizes and
// without the freed pages holding the previous execution roots.
func CompactOffline(path string) error {
	src, err := bbolt.Open(path, 0600, &bbolt.Options{ReadOnly: true, Timeout: openTimeout})
	if err != nil {
		return err
	}
	tmp := path + ".compact"
	dst, err := bbolt.Open(tmp, 0600, nil)
	if err != nil {
		src.Close()
		return err
	}
	if err := errors.Join(bbolt.Compact(dst, src, 64<<20), dst.Close(), src.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
