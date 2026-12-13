package workspace

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"guildbotics/go/internal/runner/ci"
)

// stage stages image, holding data bytes, and must keep it.
func stage(t *testing.T, c *Cache, attempt, key string, o *ci.CacheOwner, image string, data, maxBytes uint64) {
	t.Helper()
	kept, _, err := c.Stage(attempt, key, o, image, data, maxBytes)
	if err != nil || !kept {
		t.Fatalf("staging %s: %v %v", attempt, kept, err)
	}
}

// restored restores the entry key into into and says what it holds; ""
// when none was restored.
func restored(t *testing.T, c *Cache, key, into string) (string, uint64) {
	t.Helper()
	size, ok, err := c.restore(key, into)
	must(t, err)
	if !ok {
		return "", 0
	}
	content := read(t, into)
	must(t, os.Remove(into))
	return content, size
}

// makeEntry is an entry key in root holding data, of the job of repo r,
// used at used.
func makeEntry(t *testing.T, root, key, data, job string, used time.Time) string {
	t.Helper()
	entry := filepath.Join(root, key)
	must(t, os.Mkdir(entry, 0o777))
	write(t, filepath.Join(entry, "data"), data)
	markOwner(t, entry, "r", job)
	recordUse(t, entry, used)
	return entry
}

func sizes(root string, keys ...string) uint64 {
	var total uint64
	for _, key := range keys {
		total += treeSize(filepath.Join(root, key))
	}
	return total
}

func TestSupersededImagesMakeRoomForPendingBeforeCurrentImages(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	first, second := owner("repo", "first"), owner("repo", "second")
	for i, key := range []string{"previous", "current"} {
		stage(t, cache, key, key, first, packed(t, dir, key), 30, 100)
		publish := at(int64(i + 1))
		must(t, cache.Settle(key, &publish, 100))
	}
	into := filepath.Join(dir, "restored")
	if size, ok, err := cache.restore("previous", into); err != nil || !ok || size != 30 {
		t.Fatal(size, ok, err)
	}
	link, err := os.Stat(into)
	must(t, err)
	published, err := os.Stat(filepath.Join(cache.root, "previous", imageFile))
	must(t, err)
	if !os.SameFile(link, published) {
		t.Fatal("the restore is not a link of the published image")
	}

	stage(t, cache, "next", "next", second, packed(t, dir, "pending"), 50, 100)
	if pending, err := cache.Pending(); err != nil || !slices.Equal(pending, []string{"next"}) {
		t.Fatal(pending, err)
	}
	if exists(filepath.Join(cache.root, "previous")) {
		t.Fatal("the superseded image was kept")
	}
	if got := read(t, into); got != "previous" {
		t.Fatal(got)
	}
	must(t, os.Remove(into))
	if content, _ := restored(t, cache, "previous", into); content != "" {
		t.Fatal(content)
	}
	if content, size := restored(t, cache, "current", into); content != "current" || size != 30 {
		t.Fatal(content, size)
	}

	publish := at(3)
	must(t, cache.Settle("next", &publish, 100))
	if content, size := restored(t, cache, "current", into); content != "current" || size != 30 {
		t.Fatal(content, size)
	}
	if content, size := restored(t, cache, "next", into); content != "pending" || size != 50 {
		t.Fatal(content, size)
	}
}

func TestALowerLimitLeavesCurrentDataIntactDuringStagingAndPublication(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	o := owner("repo", "job")
	stage(t, cache, "first", "key", o, packed(t, dir, "original"), 20, 100)
	publish := at(1)
	must(t, cache.Settle("first", &publish, 100))
	// A lowered budget may already be smaller than the published image.
	if kept, _, err := cache.Stage("small", "key", o, packed(t, dir, "small"), 5, 15); err != nil || kept {
		t.Fatal(kept, err)
	}
	stage(t, cache, "second", "key", o, packed(t, dir, "newer"), 70, 100)
	publish = at(2)
	must(t, cache.Settle("second", &publish, 50))
	if content, size := restored(t, cache, "key", filepath.Join(dir, "restored")); content != "original" || size != 20 {
		t.Fatal(content, size)
	}
	if pending, err := cache.Pending(); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
}

func TestPendingImagesCannotBeRestoredAndAreEvictedBeforeSavedImages(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	o := owner("repo", "job")
	image, into := filepath.Join(dir, "image"), filepath.Join(dir, "restored")
	write(t, image, "merged")
	_, _, err := cache.Stage("att_1", "first", o, image, 10, 20)
	must(t, err)
	if groups, ok, err := cache.PublishedGroups(); err != nil || !ok || len(groups) != 0 {
		t.Fatal(groups, ok, err)
	}
	if _, _, ok, err := cache.RestoreGeneration("first", o, into); err != nil || ok {
		t.Fatal(ok, err)
	}
	publish := at(0)
	must(t, cache.Settle("att_1", &publish, 20))
	if groups, ok, err := cache.PublishedGroups(); err != nil || !ok || !slices.Equal(groups, []string{o.Fingerprint()}) {
		t.Fatal(groups, ok, err)
	}
	write(t, image, "unmerged")
	_, _, err = cache.Stage("att_2", "second", o, image, 11, 20)
	must(t, err)
	if pending, err := cache.Pending(); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	if key, size, ok, err := cache.RestoreGeneration("second", o, into); err != nil || !ok || key != "first" || size != 10 {
		t.Fatal(key, size, ok, err)
	}
	if got := read(t, into); got != "merged" {
		t.Fatal(got)
	}
}

func TestCacheLookupPrefersExactThenLatestCompatibleKey(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	o := owner("repo", "job")
	for _, c := range []struct {
		attempt, key string
		at           int64
	}{{"a", "old", 1}, {"b", "new", 2}, {"c", "retired", 3}} {
		stage(t, cache, c.attempt, c.key, o, packed(t, dir, c.key), 10, 100)
		var publish *time.Time
		if c.at != 3 {
			when := at(c.at)
			publish = &when
		}
		must(t, cache.Settle(c.attempt, publish, 100))
	}
	restore := func(key string, o *ci.CacheOwner) string {
		into := filepath.Join(dir, "lookup-"+key)
		generation, size, ok, err := cache.RestoreGeneration(key, o, into)
		must(t, err)
		if !ok {
			return ""
		}
		if got := read(t, into); got != generation || size != 10 {
			t.Fatalf("%s holds %q, %d bytes", generation, got, size)
		}
		must(t, os.Remove(into))
		return generation
	}
	for key, want := range map[string]string{"old": "old", "missing": "new", "retired": "new"} {
		if got := restore(key, o); got != want {
			t.Errorf("%s: %q", key, got)
		}
	}
	for _, incompatible := range []ci.CacheOwner{
		{Repo: o.Repo, Job: o.Job, User: o.User + 1, Paths: o.Paths},
		{Repo: o.Repo, Job: o.Job, User: o.User, Paths: []string{"other"}},
		{Repo: "other", Job: o.Job, User: o.User, Paths: o.Paths},
		{Repo: o.Repo, Job: "other", User: o.User, Paths: o.Paths},
	} {
		if got := restore("old", &incompatible); got != "" {
			t.Errorf("%+v: %q", incompatible, got)
		}
	}
}

func TestCacheEntriesOfAnEarlierFormAreNotRestoredAndAreRemoved(t *testing.T) {
	d := t.TempDir()
	cache := newTestCache(filepath.Join(d, "cache"))
	_, err := cache.saveTaken("new", owner("r", "j"), packed(t, d, "new"), 1<<20)
	must(t, err)
	tree := filepath.Join(d, "cache", "tree")
	must(t, os.MkdirAll(filepath.Join(tree, "paths", "target"), 0o777))
	write(t, filepath.Join(tree, "paths", "target", "file"), "old")
	archive := filepath.Join(d, "cache", "archive")
	must(t, os.MkdirAll(archive, 0o777))
	write(t, filepath.Join(archive, "cache.tar"), "old")
	for _, old := range []string{tree, archive} {
		markOwner(t, old, "r", "old")
		markSaved(t, old, cache.now())
		into := filepath.Join(d, "old.raw")
		if content, _ := restored(t, cache, filepath.Base(old), into); content != "" || exists(into) {
			t.Fatal(content)
		}
	}
	// A save that was stopped left its image aside.
	aside := filepath.Join(d, "cache", ".new.abcdef")
	must(t, os.MkdirAll(aside, 0o777))
	write(t, filepath.Join(aside, imageFile), "part")
	must(t, cache.RemoveEarlierForms())
	if exists(tree) || exists(archive) || exists(aside) {
		t.Fatal("an earlier form was kept")
	}
	if content, _ := restored(t, cache, "new", filepath.Join(d, "new.raw")); content != "new" {
		t.Fatal(content)
	}
}

func TestCacheRoundTripAndEviction(t *testing.T) {
	const image = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	dir := t.TempDir()
	work, root := filepath.Join(dir, "work"), filepath.Join(dir, "cache")
	must(t, os.MkdirAll(filepath.Join(work, "target"), 0o777))
	write(t, filepath.Join(work, "go.sum"), "v1")
	write(t, filepath.Join(work, "target", "a.o"), "object")
	job := &ci.JobDef{Name: "t"}
	def := &ci.CacheDef{Paths: []string{"target"}, KeyFiles: []string{"go.sum"}}
	k1 := CacheKey("acme/demo", job, image, def, 2048, work)
	if k1 == CacheKey("acme/demo", job, strings.ReplaceAll(image, "1", "2"), def, 2048, work) {
		t.Fatal("the image's digest is not in the key")
	}
	if k1 == CacheKey("acme/demo", job, image, def, 1024, work) {
		t.Fatal("the work quota is not in the key")
	}
	o := owner("acme/demo", job.Name)
	now := testClock()
	archive := packed(t, dir, "object")
	_, err := NewCache(root, now).saveTaken(k1, o, archive, 1<<20)
	must(t, err)
	// Staging moves the original image out of the attempt directory.
	// Reusing that path does not affect the published image.
	if exists(archive) {
		t.Fatal("the image was not moved")
	}
	write(t, archive, "changed")
	fresh := filepath.Join(dir, "fresh")
	must(t, os.MkdirAll(fresh, 0o777))
	write(t, filepath.Join(fresh, "go.sum"), "v1")
	if CacheKey("acme/demo", job, image, def, 2048, fresh) != k1 {
		t.Fatal("the key depends on more than the key files' content")
	}
	into := filepath.Join(fresh, "cache.raw")
	for range 2 {
		if content, size := restored(t, NewCache(root, now), k1, into); content != "object" || size != taken(t, dir, "object") {
			t.Fatal(content, size)
		}
	}
	write(t, filepath.Join(fresh, "go.sum"), "v2")
	// What the saving VM measured its file system holds is what a restore
	// says, whatever the image takes.
	_, err = NewCache(root, now).save(k1, o, packed(t, dir, "object"), 200<<20, 1<<30)
	must(t, err)
	if _, size := restored(t, NewCache(root, now), k1, into); size != 200<<20 {
		t.Fatal(size)
	}
	k2 := CacheKey("acme/demo", job, image, def, 2048, fresh)
	if k1 == k2 {
		t.Fatal("the key files are not in the key")
	}
	// A limit that fits only one entry keeps the newest.
	_, err = NewCache(root, now).saveTaken(k2, o, packed(t, dir, "object"), sizes(root, k1))
	must(t, err)
	if exists(filepath.Join(root, k1)) || !exists(filepath.Join(root, k2)) {
		t.Fatal("the newest entry is not the one kept")
	}
}

func TestCacheEvictionRemovesSupersededGenerationsBeforeOtherRepositoriesAndJobs(t *testing.T) {
	for _, other := range []*ci.CacheOwner{owner("r2", "build"), owner("r1", "tests")} {
		d := t.TempDir()
		store := newTestCache(filepath.Join(d, "cache"))
		first := owner("r1", "build")
		_, err := store.saveTakenAt("k1", first, packed(t, d, "object"), math.MaxUint64, at(1))
		must(t, err)
		_, err = store.saveTakenAt("other", other, packed(t, d, "object"), math.MaxUint64, at(2))
		must(t, err)
		// Restoring an old generation makes it newer by use than the other
		// group's only entry. Plain LRU would evict that current entry.
		recordUse(t, filepath.Join(store.root, "k1"), at(3))
		budget := entrySize(filepath.Join(store.root, "k1")) + entrySize(filepath.Join(store.root, "other"))
		_, err = store.saveTakenAt("k2", first, packed(t, d, "object"), budget, at(4))
		must(t, err)
		if exists(filepath.Join(store.root, "k1")) || !exists(filepath.Join(store.root, "other")) ||
			!exists(filepath.Join(store.root, "k2")) {
			t.Fatalf("%+v: the superseded generation was not the one evicted", other)
		}
	}
}

func TestADelayedSaveDoesNotEvictANewerGeneration(t *testing.T) {
	d := t.TempDir()
	store := newTestCache(filepath.Join(d, "cache"))
	o := owner("r", "j")
	_, err := store.saveTakenAt("later", o, packed(t, d, "object"), math.MaxUint64, at(20))
	must(t, err)
	budget := entrySize(filepath.Join(store.root, "later"))
	_, err = store.saveTakenAt("saved", o, packed(t, d, "object"), budget, at(10))
	must(t, err)
	if !exists(filepath.Join(store.root, "later")) || exists(filepath.Join(store.root, "saved")) {
		t.Fatal("a delayed save evicted a newer generation")
	}
}

func TestCacheEvictionSelectsOtherGroupsBySaveTimeThenKey(t *testing.T) {
	for _, c := range []struct {
		aSaved, bSaved int64 // 0: never saved
		current        string
	}{{3, 2, "a"}, {2, 3, "b"}, {2, 2, "b"}, {0, 2, "b"}, {2, 0, "a"}} {
		root := t.TempDir()
		for key, saved := range map[string]int64{"a": c.aSaved, "b": c.bSaved, "saved": 1} {
			job := "j"
			if key == "saved" {
				job = "other"
			}
			// The superseded entry has the most recent use; save time and
			// key order, rather than use, must select the current one.
			used := at(10)
			if key == c.current {
				used = at(1)
			}
			entry := makeEntry(t, root, key, "object", job, used)
			if saved != 0 {
				markSaved(t, entry, at(saved))
			}
		}
		superseded := "a"
		if c.current == "a" {
			superseded = "b"
		}
		must(t, evict(root, sizes(root, c.current, "saved"), filepath.Join(root, "saved")))
		if !exists(filepath.Join(root, c.current)) || exists(filepath.Join(root, superseded)) ||
			!exists(filepath.Join(root, "saved")) {
			t.Errorf("%+v: the wrong entry was evicted", c)
		}
	}
}

func TestCacheEvictionOrdersSupersededEntriesByUseThenKey(t *testing.T) {
	for _, tied := range []bool{false, true} {
		root := t.TempDir()
		// No save timestamps: all are superseded even though each has a
		// different owner. Size never breaks timestamp ties.
		for _, e := range []struct {
			key     string
			size    int
			seconds int64
		}{{"a", 4, 3}, {"b", 1, 2}, {"c", 2, 1}} {
			used := at(e.seconds)
			if tied {
				used = at(1)
			}
			makeEntry(t, root, e.key, strings.Repeat("\x00", e.size), e.key, used)
		}
		must(t, evict(root, sizes(root, "a", "b", "c")-1, filepath.Join(root, "none")))
		evicted := "c"
		if tied {
			evicted = "a"
		}
		for _, key := range []string{"a", "b", "c"} {
			if exists(filepath.Join(root, key)) != (key != evicted) {
				t.Errorf("tied %v: %s", tied, key)
			}
		}
	}
}

func TestCacheSaveRemovesUngroupableEntriesAndContinuesEnforcingTheBudget(t *testing.T) {
	for _, badOwner := range []string{"missing", "empty", "malformed", "missing-job", "wrong-type", "directory"} {
		for _, budget := range []uint64{math.MaxUint64, 0} {
			dir := t.TempDir()
			root := filepath.Join(dir, "cache")
			invalid := filepath.Join(root, "invalid")
			must(t, os.MkdirAll(invalid, 0o777))
			write(t, filepath.Join(invalid, imageFile), "old")
			markSaved(t, invalid, at(1))
			switch badOwner {
			case "missing":
			case "directory":
				must(t, os.Mkdir(filepath.Join(invalid, ownerFile), 0o777))
			default:
				write(t, filepath.Join(invalid, ownerFile), map[string]string{
					"empty": "", "malformed": "{", "missing-job": `{"repo":"r"}`, "wrong-type": `{"repo":"r","job":1}`,
				}[badOwner])
			}
			store := newTestCache(root)
			// The invalid entry must not poison this or a later save.
			for _, key := range []string{"new", "next"} {
				what := fmt.Sprintf("owner: %s, budget: %d", badOwner, budget)
				saved, err := store.saveTaken(key, owner("r", "j"), packed(t, dir, "object"), budget)
				if err != nil || saved != taken(t, dir, "object") {
					t.Fatal(what, saved, err)
				}
				if exists(invalid) {
					t.Fatal(what, "the invalid entry was kept")
				}
				content, size := restored(t, store, key, filepath.Join(dir, "restore-"+key+".raw"))
				if budget != 0 && (content != "object" || size != taken(t, dir, "object")) || budget == 0 && content != "" {
					t.Fatal(what, content, size)
				}
			}
		}
	}
}

func TestCacheEvictionFallsBackToCurrentLruAfterRemovingAllSupersededEntries(t *testing.T) {
	root := t.TempDir()
	for _, e := range []struct {
		key, job string
		used     int64
	}{{"old", "j", 3}, {"new", "j", 4}, {"other", "other", 1}} {
		entry := makeEntry(t, root, e.key, "object", e.job, at(e.used))
		saved := at(0)
		if e.key == "new" {
			saved = at(1)
		}
		markSaved(t, entry, saved)
	}
	must(t, evict(root, sizes(root, "new"), filepath.Join(root, "new")))
	if exists(filepath.Join(root, "old")) || exists(filepath.Join(root, "other")) || !exists(filepath.Join(root, "new")) {
		t.Fatal("the saved entry is not the only one kept")
	}
}

// makeLRU makes entries of distinct jobs (no superseded generations, so
// eviction is LRU) of the sizes given, used at the times given.
func makeLRU(t *testing.T, root string, sizes map[string]int, used map[string]time.Time) {
	for key, size := range sizes {
		entry := makeEntry(t, root, key, strings.Repeat("\x00", size), key, used[key])
		markSaved(t, entry, at(0))
	}
}

func TestCacheEvictionBreaksTimestampTiesByKeyNotSize(t *testing.T) {
	root := t.TempDir()
	used := at(1_000_000)
	makeLRU(t, root, map[string]int{"a": 4, "b": 1, "c": 2}, map[string]time.Time{"a": used, "b": used, "c": used})
	must(t, evict(root, sizes(root, "a", "b", "c")-1, filepath.Join(root, "c")))
	if exists(filepath.Join(root, "a")) || !exists(filepath.Join(root, "b")) || !exists(filepath.Join(root, "c")) {
		t.Fatal("equal timestamps do not evict by key")
	}
}

func TestCacheSaveAfterRestoreKeepsTheSaveWhenTimestampsTie(t *testing.T) {
	d := t.TempDir()
	root := filepath.Join(d, "cache")
	_, err := newTestCache(root).saveTaken("z-old", owner("r", "old"), packed(t, d, "object"), math.MaxUint64)
	must(t, err)
	if _, size := restored(t, newTestCache(root), "z-old", filepath.Join(d, "restored.raw")); size != taken(t, d, "object") {
		t.Fatal(size)
	}
	// Fix the restored entry's use time so the test never depends on how
	// far the clock advances between restore and save.
	restoredAt := at(1_000_000)
	recordUse(t, filepath.Join(root, "z-old"), restoredAt)

	// Simulate a coarse clock: the save has exactly the restore's
	// timestamp, and its key sorts before the restored entry's key.
	saved, err := newTestCache(root).saveTakenAt("a-new", owner("r", "new"), packed(t, d, "object"),
		entrySize(filepath.Join(root, "z-old")), restoredAt)
	if err != nil || saved != taken(t, d, "object") {
		t.Fatal(saved, err)
	}
	if exists(filepath.Join(root, "z-old")) || read(t, filepath.Join(root, "a-new", imageFile)) != "object" {
		t.Fatal("the restored entry was kept over the save")
	}
	if info, err := os.Stat(filepath.Join(root, "a-new", usedFile)); err != nil || !info.ModTime().Equal(restoredAt) {
		t.Fatal("save explicitly records the same clock as restore", err)
	}

	// The saved entry is still evicted when it cannot fit the budget.
	must(t, evict(root, 5, filepath.Join(root, "a-new")))
	if exists(filepath.Join(root, "a-new")) {
		t.Fatal("the saved entry was kept beyond the budget")
	}
}

func TestCacheEvictionOrdersDistinctTimestampsBeforeKeysAndSize(t *testing.T) {
	root := t.TempDir()
	makeLRU(t, root, map[string]int{"a": 1, "b": 2, "c": 4}, map[string]time.Time{"a": at(3), "b": at(2), "c": at(1)})
	must(t, evict(root, sizes(root, "a", "b", "c")-1, filepath.Join(root, "c")))
	if !exists(filepath.Join(root, "a")) || !exists(filepath.Join(root, "b")) || exists(filepath.Join(root, "c")) {
		t.Fatal("timestamp does not precede save preference")
	}
}

// The jobs a runner runs at once share its cache: a restore while a save
// replaces the same entry gets the old archive or the new one, whole, and
// keeps it when a later save replaces the entry; saves of one key leave no
// temporary directory behind.
func TestConcurrentRestoresAndSavesOfOneKeySeeWholeEntries(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Go(func() {
			for range 10 {
				archive := packed(t, dir, strings.Repeat(fmt.Sprintf("v%d", n), 1000))
				if _, err := cache.saveTaken("k", owner("r", "j"), archive, 1<<30); err != nil {
					t.Error(err)
				}
			}
		})
	}
	for n := range 4 {
		wg.Go(func() {
			var kept []string
			for i := range 20 {
				into := filepath.Join(dir, fmt.Sprintf("fresh%d-%d.raw", n, i))
				if _, ok, err := cache.restore("k", into); err != nil {
					t.Error(err)
				} else if ok {
					kept = append(kept, into)
				}
			}
			for _, into := range kept {
				content, err := os.ReadFile(into)
				if err != nil || string(content) != strings.Repeat(string(content[:2]), 1000) {
					t.Errorf("%s: %v", into, err)
				}
			}
		})
	}
	wg.Wait()
	entries, err := os.ReadDir(filepath.Join(dir, "cache"))
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != "k" {
		t.Fatal(entries)
	}
}
