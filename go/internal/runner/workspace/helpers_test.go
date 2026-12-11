package workspace

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
)

// at is a time n seconds after the epoch.
func at(n int64) time.Time { return time.Unix(n, 0) }

// testClock ticks a millisecond at each reading, from a fixed start.
func testClock() func() time.Time {
	var mu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	}
}

func newTestCache(root string) *Cache { return NewCache(root, testClock()) }

func owner(repo, job string) *ci.CacheOwner {
	return &ci.CacheOwner{Repo: repo, Job: job, User: ci.JobUserID, Paths: []string{"target"}}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path string, content string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(content), 0o666))
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func markOwner(t *testing.T, entry, repo, job string) {
	t.Helper()
	record, err := base.EncodeJSON(owner(repo, job))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(entry, ownerFile), record, 0o666))
}

func markSaved(t *testing.T, entry string, saved time.Time) {
	t.Helper()
	must(t, setTime(entry, savedFile, saved))
}

func recordUse(t *testing.T, entry string, used time.Time) {
	t.Helper()
	must(t, setTime(entry, usedFile, used))
}

// restore restores the entry key itself, whoever owns it.
func (c *Cache) restore(key, into string) (uint64, bool, error) {
	c.lock.RLock()
	defer c.lock.RUnlock()
	return c.restoreEntry(filepath.Join(c.root, key), into)
}

// saveAt saves image as the published entry key, saved and used at saved.
func (c *Cache) saveAt(key string, owner *ci.CacheOwner, image string, data, maxBytes uint64, saved time.Time) (uint64, error) {
	if err := os.MkdirAll(c.root, 0o777); err != nil {
		return 0, err
	}
	tmp, err := os.MkdirTemp(c.root, ".stage-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmp)
	if _, err := writeEntry(tmp, owner, image, data); err != nil {
		return 0, err
	}
	allocated, err := Allocated(filepath.Join(tmp, imageFile))
	if err != nil {
		return 0, err
	}
	if err := setTime(tmp, usedFile, saved); err != nil {
		return 0, err
	}
	if err := setTime(tmp, savedFile, saved); err != nil {
		return 0, err
	}
	c.lock.Lock()
	defer c.lock.Unlock()
	entry := filepath.Join(c.root, key)
	_ = os.RemoveAll(entry)
	if err := os.Rename(tmp, entry); err != nil {
		return 0, err
	}
	return allocated, evict(c.root, maxBytes, entry)
}

func (c *Cache) save(key string, owner *ci.CacheOwner, image string, data, maxBytes uint64) (uint64, error) {
	return c.saveAt(key, owner, image, data, maxBytes, c.now())
}

// saveTakenAt is a save of image whose file system holds what the file
// takes.
func (c *Cache) saveTakenAt(key string, owner *ci.CacheOwner, image string, maxBytes uint64, saved time.Time) (uint64, error) {
	data, _ := Allocated(image)
	return c.saveAt(key, owner, image, data, maxBytes, saved)
}

func (c *Cache) saveTaken(key string, owner *ci.CacheOwner, image string, maxBytes uint64) (uint64, error) {
	return c.saveTakenAt(key, owner, image, maxBytes, c.now())
}

var packedCount atomic.Int64

// packed is a disk image holding content, ready for a save to take.
func packed(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, fmt.Sprintf("packed-%d", packedCount.Add(1)))
	write(t, path, content)
	return path
}

// taken is what a file of content takes on the test's disk: whole blocks.
func taken(t *testing.T, dir, content string) uint64 {
	t.Helper()
	path := packed(t, dir, content)
	n, err := Allocated(path)
	must(t, err)
	must(t, os.Remove(path))
	return n
}

// rawEntry is a tar member written as its header's bytes, however odd.
type rawEntry struct {
	name, link string
	kind       byte
	mode       int64
	data       string
	// sparseSize, when not 0, makes a GNU sparse file of that size whose
	// archive holds its last bytes, data.
	sparseSize int64
}

// numeric writes v into the header field f: octal, or base-256 when it
// does not fit.
func numeric(f []byte, v int64) {
	if s := fmt.Sprintf("%0*o", len(f)-1, v); len(s) < len(f) {
		copy(f, s+"\x00")
		return
	}
	clear(f)
	binary.BigEndian.PutUint64(f[len(f)-8:], uint64(v))
	f[0] |= 0x80
}

func rawBlock(name, link string, kind byte, mode int64, size int64) []byte {
	h := make([]byte, 512)
	copy(h[0:100], name)
	numeric(h[100:108], mode)
	numeric(h[108:116], 0)
	numeric(h[116:124], 0)
	numeric(h[124:136], size)
	numeric(h[136:148], 0)
	h[156] = kind
	copy(h[157:257], link)
	copy(h[257:265], "ustar  \x00")
	return h
}

func checksum(h []byte) {
	copy(h[148:156], "        ")
	var sum int64
	for _, b := range h {
		sum += int64(b)
	}
	copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
}

func padded(data string) []byte {
	return append([]byte(data), make([]byte, (512-len(data)%512)%512)...)
}

// rawTar is a GNU archive of entries, with long names as GNU writes them.
func rawTar(entries ...rawEntry) []byte {
	var out []byte
	for _, e := range entries {
		for _, long := range []struct {
			kind  byte
			value string
		}{{'L', e.name}, {'K', e.link}} {
			if len(long.value) >= 100 {
				h := rawBlock("././@LongLink", "", long.kind, 0o644, int64(len(long.value)+1))
				checksum(h)
				out = append(append(out, h...), padded(long.value+"\x00")...)
			}
		}
		h := rawBlock(e.name, e.link, e.kind, e.mode, int64(len(e.data)))
		if e.sparseSize != 0 {
			numeric(h[386:398], e.sparseSize-int64(len(e.data)))
			numeric(h[398:410], int64(len(e.data)))
			numeric(h[483:495], e.sparseSize)
		}
		checksum(h)
		out = append(append(out, h...), padded(e.data)...)
	}
	return append(out, make([]byte, 1024)...)
}
