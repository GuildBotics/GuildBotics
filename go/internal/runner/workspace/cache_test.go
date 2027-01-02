package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// publish stages and publishes an image of job holding its key and 30 bytes
// of data, as saved at saved, in a cache of at most maxBytes from then on.
func publish(t *testing.T, c *Cache, dir, key, job string, saved time.Time, maxBytes uint64) {
	t.Helper()
	stage(t, c, key, key, owner("repo", job), packed(t, dir, key), 30, 1000)
	must(t, c.Settle(key, &saved, maxBytes))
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
	publish(t, cache, d, "new", "j", at(1), 100)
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

func TestTheCacheKeyFollowsTheImageTheQuotaAndTheKeyFiles(t *testing.T) {
	const image = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	job := &ci.JobDef{Name: "t"}
	def := &ci.CacheDef{Paths: []string{"target"}, KeyFiles: []string{"go.sum"}}
	// work is a work directory whose key file holds sum, beside another file.
	work := func(sum string) string {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "go.sum"), sum)
		write(t, filepath.Join(dir, "other"), dir)
		return dir
	}
	key := CacheKey("acme/demo", job, image, def, 2048, work("v1"))
	if CacheKey("acme/demo", job, image, def, 2048, work("v1")) != key {
		t.Error("the key depends on more than the key files' content")
	}
	for changed, other := range map[string]string{
		"image":     CacheKey("acme/demo", job, strings.ReplaceAll(image, "1", "2"), def, 2048, work("v1")),
		"quota":     CacheKey("acme/demo", job, image, def, 1024, work("v1")),
		"key files": CacheKey("acme/demo", job, image, def, 2048, work("v2")),
	} {
		if other == key {
			t.Errorf("the %s is not in the key", changed)
		}
	}
}

func TestAPublishedImageMakesRoomByTheLeastUsedOne(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	publish(t, cache, dir, "a", "a", at(1), 100)
	publish(t, cache, dir, "b", "b", at(2), 100)
	// Its restore makes the image saved first the one used last.
	if content, _ := restored(t, cache, "a", filepath.Join(dir, "restored")); content != "a" {
		t.Fatal(content)
	}
	publish(t, cache, dir, "c", "c", at(3), 60)
	for key, kept := range map[string]bool{"a": true, "b": false, "c": true} {
		if exists(filepath.Join(cache.root, key)) != kept {
			t.Errorf("%s: kept %v", key, !kept)
		}
	}
}

// A coarse clock dates a publication as the last use of another image.
func TestAPublishedImageStaysWhenTheClockStandsStill(t *testing.T) {
	dir := t.TempDir()
	cache := NewCache(filepath.Join(dir, "cache"), func() time.Time { return at(5) })
	publish(t, cache, dir, "z-old", "old", at(1), 100)
	publish(t, cache, dir, "a-new", "new", at(2), 30)
	if exists(filepath.Join(cache.root, "z-old")) || !exists(filepath.Join(cache.root, "a-new")) {
		t.Fatal("the earlier image was kept over the published one")
	}
}

func TestADelayedPublicationDoesNotEvictANewerGeneration(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	publish(t, cache, dir, "later", "job", at(20), 100)
	publish(t, cache, dir, "delayed", "job", at(10), 30)
	if !exists(filepath.Join(cache.root, "later")) || exists(filepath.Join(cache.root, "delayed")) {
		t.Fatal("a delayed publication evicted a newer generation")
	}
}

func TestAnEntryWithADamagedOwnerIsRemovedByTheNextSave(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	publish(t, cache, dir, "damaged", "job", at(1), 100)
	write(t, filepath.Join(cache.root, "damaged", ownerFile), "{")
	publish(t, cache, dir, "next", "job", at(2), 100)
	if exists(filepath.Join(cache.root, "damaged")) {
		t.Fatal("the damaged entry was kept")
	}
	if content, _ := restored(t, cache, "next", filepath.Join(dir, "restored")); content != "next" {
		t.Fatal(content)
	}
}

// The jobs a runner runs at once share its cache: a restore while a save
// replaces the same entry gets the old image or the new one, whole, and
// keeps it when a later save replaces the entry; saves of one key leave no
// temporary directory behind.
func TestConcurrentRestoresAndSavesOfOneKeySeeWholeEntries(t *testing.T) {
	dir := t.TempDir()
	cache := newTestCache(filepath.Join(dir, "cache"))
	o := owner("r", "j")
	var saves atomic.Int64
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Go(func() {
			for i := range 10 {
				image := packed(t, dir, strings.Repeat(fmt.Sprintf("v%d", n), 1000))
				attempt := fmt.Sprintf("att_%d_%d", n, i)
				if kept, _, err := cache.Stage(attempt, "k", o, image, 2000, 1<<30); err != nil || !kept {
					t.Errorf("staging %s: %v %v", attempt, kept, err)
				}
				saved := at(saves.Add(1))
				if err := cache.Settle(attempt, &saved, 1<<30); err != nil {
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
				if _, _, ok, err := cache.RestoreGeneration("k", o, into); err != nil {
					t.Error(err)
				} else if ok {
					kept = append(kept, into)
				}
			}
			for _, into := range kept {
				content, err := os.ReadFile(into)
				if err != nil || len(content) != 2000 || string(content) != strings.Repeat(string(content[:2]), 1000) {
					t.Errorf("%s: %d bytes, %v", into, len(content), err)
				}
			}
		})
	}
	wg.Wait()
	entries, err := os.ReadDir(cache.root)
	must(t, err)
	if pending, err := cache.Pending(); err != nil || len(pending) != 0 || len(entries) != 2 || entries[0].Name() != pendingName || entries[1].Name() != "k" {
		t.Fatal(entries, pending, err)
	}
}
