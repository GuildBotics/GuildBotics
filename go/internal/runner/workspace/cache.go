package workspace

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
)

// CacheKey is the cache key of a job: repository, job, the configuration
// digest of the image it runs on, the user it runs as (the files keep the
// owner the VM saw), the runner's work quota (a job's /work is no smaller
// than the entry's image, so a changed quota takes a new entry), cached
// paths, and the content of the key files.
func CacheKey(repo string, job *ci.JobDef, imageDigest string, cache *ci.CacheDef, workQuotaMiB uint64, work string) string {
	var h []byte
	for _, part := range []string{repo, job.Name, imageDigest, strconv.FormatUint(uint64(ci.JobUserID), 10),
		strconv.FormatUint(workQuotaMiB, 10)} {
		h = append(append(h, part...), 0)
	}
	for _, p := range cache.Paths {
		h = append(append(h, p...), 0)
	}
	for _, k := range cache.KeyFiles {
		h = append(append(h, k...), 0)
		content, err := readNoLinks(work, k)
		if err == nil {
			sum := sha256.Sum256(content)
			h = append(h, sum[:]...)
		} else {
			h = append(h, "<missing>"...)
		}
		h = append(h, 0)
	}
	sum := sha256.Sum256(h)
	return hex.EncodeToString(sum[:])
}

func readNoLinks(root, rel string) ([]byte, error) {
	path, err := NoLinksBelow(root, rel)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// treeSize is what path takes on its disk: a sparse image counts its
// blocks of data.
func treeSize(path string) uint64 {
	info, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	if !info.IsDir() {
		if n, err := Allocated(path); err == nil {
			return n
		}
		return uint64(info.Size())
	}
	entries, _ := os.ReadDir(path)
	var total uint64
	for _, e := range entries {
		total += treeSize(filepath.Join(path, e.Name()))
	}
	return total
}

const (
	usedFile    = ".branvil-used"
	savedFile   = ".branvil-saved"
	ownerFile   = ".branvil-owner"
	keyFile     = ".branvil-key"
	pendingName = ".pending"
	// dataFile holds the bytes of data the file system of an entry's image
	// holds, as the VM that kept its cached paths measured them.
	dataFile = ".branvil-data"
	// imageFile is the disk image an entry holds: a job's /work that kept
	// only the cached paths.
	imageFile = "disk.raw"
)

// setTime makes the file name in entry, empty, modified at t.
func setTime(entry, name string, t time.Time) error {
	path := filepath.Join(entry, name)
	if err := os.WriteFile(path, nil, 0o666); err != nil {
		return err
	}
	return os.Chtimes(path, t, t)
}

// Cache is the runner's dependency cache: per key, a disk image containing
// cached paths from a job's /work, which the host never mounts. The jobs a
// runner runs at once share it: a save replaces its entry and evicts others
// only while no restore reads from the cache, so a restore gets an entry
// whole, the old one or the new one. One runner uses a work directory
// (runner.lock), so a lock of the process is enough.
type Cache struct {
	root string
	lock sync.RWMutex
	// now is the clock that dates the uses of entries.
	now func() time.Time
}

// NewCache is the cache in root, dating uses by now.
func NewCache(root string, now func() time.Time) *Cache {
	return &Cache{root: root, now: now}
}

// RemoveEarlierForms removes the entries of an earlier form (a tree of the
// cached paths, an archive of them), which no restore reads, and what a save
// that was stopped left aside. Only when no save runs (at the runner's
// start).
func (c *Cache) RemoveEarlierForms() error {
	c.lock.Lock()
	defer c.lock.Unlock()
	entries, err := os.ReadDir(c.root)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.Name() == pendingName {
			continue
		}
		path := filepath.Join(c.root, e.Name())
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			continue
		}
		if _, ok := entryOwner(path); strings.HasPrefix(e.Name(), ".") || !isFile(filepath.Join(path, imageFile)) || !ok {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// isFile is whether path is a regular file, following a link.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// isDir is whether path is a directory, following a link.
func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// RestoreGeneration hard-links the exact published image, or the newest
// compatible one, to into. The link survives eviction once the read lock
// has been released. Returns the generation's key and the bytes of cached
// data it holds; false when there is none.
func (c *Cache) RestoreGeneration(key string, owner *ci.CacheOwner, into string) (string, uint64, bool, error) {
	c.lock.RLock()
	defer c.lock.RUnlock()
	exact := filepath.Join(c.root, key)
	if found, ok := entryOwner(exact); ok && sameOwner(&found, owner) {
		size, ok, err := c.restoreEntry(exact, into)
		if err != nil {
			return "", 0, false, err
		}
		if ok {
			return key, size, true, nil
		}
	}
	entries, err := dirs(c.root)
	if err != nil {
		return "", 0, false, err
	}
	var latest string
	var latestSaved time.Time
	for _, p := range entries {
		found, ok := entryOwner(p)
		if p == exact || !ok || !sameOwner(&found, owner) || !isFile(filepath.Join(p, imageFile)) {
			continue
		}
		saved, ok := savedAt(p)
		if ok && (latest == "" || saved.After(latestSaved) || saved.Equal(latestSaved) && p > latest) {
			latest, latestSaved = p, saved
		}
	}
	if latest == "" {
		return "", 0, false, nil
	}
	size, ok, err := c.restoreEntry(latest, into)
	if err != nil || !ok {
		return "", 0, false, err
	}
	return filepath.Base(latest), size, true, nil
}

// Stage puts aside a successful execution before reporting it to the Hub:
// the image (moved, not copied) and data, the bytes of cached data it
// holds. Staging can reclaim superseded and pending images. Returns whether
// the entry was kept and the bytes written to its metadata files.
func (c *Cache) Stage(attempt, key string, owner *ci.CacheOwner, image string, data, maxBytes uint64) (bool, uint64, error) {
	if data > maxBytes {
		return false, 0, nil
	}
	pending := filepath.Join(c.root, pendingName)
	if err := os.MkdirAll(pending, 0o777); err != nil {
		return false, 0, err
	}
	tmp, err := os.MkdirTemp(c.root, ".stage-")
	if err != nil {
		return false, 0, err
	}
	defer os.RemoveAll(tmp)
	metadataBytes, err := writeEntry(tmp, owner, image, data)
	if err != nil {
		return false, 0, err
	}
	if err := os.WriteFile(filepath.Join(tmp, keyFile), []byte(key), 0o666); err != nil {
		return false, 0, err
	}
	if err := setTime(tmp, usedFile, c.now()); err != nil {
		return false, 0, err
	}
	c.lock.Lock()
	defer c.lock.Unlock()
	entry := filepath.Join(pending, attempt)
	if err := os.Rename(tmp, entry); err != nil {
		return false, 0, err
	}
	if err := evict(c.root, maxBytes, ""); err != nil {
		return false, 0, err
	}
	return isDir(entry), metadataBytes + uint64(len(key)), nil
}

// Pending is the attempts whose staged entries wait for the Hub's decision.
func (c *Cache) Pending() ([]string, error) {
	c.lock.RLock()
	defer c.lock.RUnlock()
	entries, err := dirs(filepath.Join(c.root, pendingName))
	if err != nil {
		return nil, err
	}
	attempts := []string{}
	for _, path := range entries {
		if name := filepath.Base(path); utf8.ValidString(name) {
			attempts = append(attempts, name)
		}
	}
	return attempts, nil
}

// PublishedGroups is the fingerprints of the owners of the published
// entries, sorted; false when there are too many entries to report.
func (c *Cache) PublishedGroups() ([]string, bool, error) {
	c.lock.RLock()
	defer c.lock.RUnlock()
	entries, err := dirs(c.root)
	if err != nil {
		return nil, false, err
	}
	// Bound the report and the metadata reads on the polling path.
	if len(entries) > 256 {
		return nil, false, nil
	}
	groups := []string{}
	for _, path := range entries {
		if _, saved := savedAt(path); !saved || !isFile(filepath.Join(path, imageFile)) {
			continue
		}
		if owner, ok := entryOwner(path); ok {
			groups = append(groups, owner.Fingerprint())
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups), true, nil
}

// Settle publishes the entry attempt staged with the Hub's timestamp
// publish, so a delayed decision cannot replace a more recent save of the
// same key, or drops it when publish is nil. Missing images are fine.
func (c *Cache) Settle(attempt string, publish *time.Time, maxBytes uint64) error {
	c.lock.Lock()
	defer c.lock.Unlock()
	pending := filepath.Join(c.root, pendingName, attempt)
	if !isDir(pending) {
		return nil
	}
	if publish != nil && entrySize(pending) <= maxBytes {
		key, err := os.ReadFile(filepath.Join(pending, keyFile))
		if err != nil {
			return err
		}
		entry := filepath.Join(c.root, string(key))
		if saved, ok := savedAt(entry); !ok || saved.Before(*publish) {
			if err := setTime(pending, savedFile, *publish); err != nil {
				return err
			}
			if err := setTime(pending, usedFile, c.now()); err != nil {
				return err
			}
			if isDir(entry) {
				if err := os.RemoveAll(entry); err != nil {
					return err
				}
			}
			if err := os.Rename(pending, entry); err != nil {
				return err
			}
			return evict(c.root, maxBytes, entry)
		}
	}
	return os.RemoveAll(pending)
}

// dirs are the directories in root whose names do not start with a dot;
// none when root does not exist.
func dirs(root string) ([]string, error) {
	listed, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []string
	for _, item := range listed {
		if !strings.HasPrefix(item.Name(), ".") && item.IsDir() {
			found = append(found, filepath.Join(root, item.Name()))
		}
	}
	return found, nil
}

// writeEntry moves image into entry with what it holds and its owner.
// Returns the bytes of those records.
func writeEntry(entry string, owner *ci.CacheOwner, image string, data uint64) (uint64, error) {
	if info, err := os.Lstat(image); err != nil || !info.Mode().IsRegular() {
		return 0, fmt.Errorf("%s is missing", image)
	}
	// The attempt image and cache are under the same runner work directory.
	// Staging must not fall back to copying the entire image.
	if err := os.Rename(image, filepath.Join(entry, imageFile)); err != nil {
		return 0, err
	}
	text := strconv.FormatUint(data, 10)
	record, err := base.EncodeJSON(owner)
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(entry, dataFile), []byte(text), 0o666); err != nil {
		return 0, err
	}
	if err := os.WriteFile(filepath.Join(entry, ownerFile), record, 0o666); err != nil {
		return 0, err
	}
	return uint64(len(text) + len(record)), nil
}

func entryOwner(entry string) (ci.CacheOwner, bool) {
	var owner ci.CacheOwner
	data, err := os.ReadFile(filepath.Join(entry, ownerFile))
	if err != nil || base.DecodeJSON(data, &owner) != nil {
		return ci.CacheOwner{}, false
	}
	return owner, true
}

func sameOwner(a, b *ci.CacheOwner) bool {
	return a.Repo == b.Repo && a.Job == b.Job && a.User == b.User && slices.Equal(a.Paths, b.Paths)
}

func entryData(entry string) (uint64, bool) {
	text, err := os.ReadFile(filepath.Join(entry, dataFile))
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(text)), 10, 64)
	return n, err == nil
}

func entrySize(entry string) uint64 {
	if n, ok := entryData(entry); ok {
		return n
	}
	return treeSize(entry)
}

func savedAt(entry string) (time.Time, bool) {
	info, err := os.Stat(filepath.Join(entry, savedFile))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

func lastUse(entry string) time.Time {
	info, err := os.Stat(filepath.Join(entry, usedFile))
	if err != nil {
		return time.Unix(0, 0)
	}
	return info.ModTime()
}

// restoreEntry hard-links the image of entry to into and dates the use.
// Returns the bytes of cached data it holds; false when it holds no image.
func (c *Cache) restoreEntry(entry, into string) (uint64, bool, error) {
	image := filepath.Join(entry, imageFile)
	if info, err := os.Lstat(image); err != nil || !info.Mode().IsRegular() {
		return 0, false, nil
	}
	data, ok := entryData(entry)
	if !ok {
		var err error
		if data, err = Allocated(image); err != nil {
			return 0, false, err
		}
	}
	if err := os.Link(image, into); err != nil {
		return 0, false, err
	}
	if err := setTime(entry, usedFile, c.now()); err != nil {
		_ = os.Remove(into)
		return 0, false, err
	}
	return data, true, nil
}

// Eviction order: what goes first.
const (
	superseded = iota
	pendingOrder
	current
)

type evictable struct {
	owner *ci.CacheOwner
	used  time.Time
	size  uint64
	path  string
	order int
}

// evict removes entries of the cache in root until they take no more than
// maxBytes. Only publication (savedEntry, the published entry, not empty)
// may evict a current generation.
func evict(root string, maxBytes uint64, savedEntry string) error {
	pendings, err := dirs(filepath.Join(root, pendingName))
	if err != nil {
		return err
	}
	var entries []evictable
	for _, path := range pendings {
		entries = append(entries, evictable{used: lastUse(path), size: entrySize(path), path: path, order: pendingOrder})
	}
	published, err := dirs(root)
	if err != nil {
		return err
	}
	type generation struct {
		saved time.Time
		path  string
	}
	currents := map[string]generation{}
	for _, path := range published {
		owner, ok := entryOwner(path)
		if !ok {
			// Missing, unreadable, or invalid records cannot be grouped.
			// Remove the entry even below budget so it cannot stall eviction.
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			continue
		}
		if saved, ok := savedAt(path); ok {
			id := owner.Fingerprint()
			active, seen := currents[id]
			if !seen || saved.After(active.saved) || saved.Equal(active.saved) && path > active.path {
				currents[id] = generation{saved, path}
			}
		}
		entries = append(entries, evictable{owner: &owner, used: lastUse(path), size: entrySize(path), path: path})
	}
	for i := range entries {
		if owner := entries[i].owner; owner != nil {
			entries[i].order = superseded
			if currents[owner.Fingerprint()].path == entries[i].path {
				entries[i].order = current
			}
		}
	}
	// A save is the latest use when timestamps tie (e.g. on a coarse
	// filesystem). Other ties are broken by key, independently of size.
	isSaved := func(e evictable) int {
		if savedEntry != "" && e.path == savedEntry {
			return 1
		}
		return 0
	}
	slices.SortFunc(entries, func(a, b evictable) int {
		return cmp.Or(cmp.Compare(a.order, b.order), a.used.Compare(b.used),
			cmp.Compare(isSaved(a), isSaved(b)), strings.Compare(a.path, b.path))
	})
	var total uint64
	for _, e := range entries {
		total += e.size
	}
	for _, e := range entries {
		if total <= maxBytes || savedEntry == "" && e.order == current {
			break
		}
		if err := os.RemoveAll(e.path); err != nil {
			return err
		}
		total -= e.size
	}
	return nil
}
