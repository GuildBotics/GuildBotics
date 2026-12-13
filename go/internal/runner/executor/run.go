package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"guildbotics/go/internal/runner/host"
	"guildbotics/go/internal/runner/workspace"
)

// prepareFromCache makes the qcow2 overlay over the cache entry's image
// that becomes /work: the size of /work, and how it starts from the entry.
func prepareFromCache(job *JobRun, base, overlay string, checkout uint64) (uint64, *restore, error) {
	info, err := os.Stat(base)
	if err != nil {
		return 0, nil, err
	}
	size := uint64(info.Size())
	fs, err := workspace.Ext4Bytes(base)
	if err != nil {
		return 0, nil, err
	}
	data := size
	if job.CacheData != nil {
		data = *job.CacheData
	} else if allocated, err := workspace.Allocated(base); err == nil {
		data = allocated
	}
	// Keep at least the capacity of a prior, larger work disk.
	mib := max(workDiskMiB(job.WorkQuotaMiB, checkout, data), divCeil(divCeil(size, 1<<20), groupMiB)*groupMiB)
	if err := workspace.ListMembers(filepath.Join(job.IO, Checkout), filepath.Join(job.IO, members)); err != nil {
		return 0, nil, err
	}
	type created struct {
		written uint64
		err     error
	}
	result, usage := host.CacheOperation(func() created {
		written, err := workspace.CreateWorkOverlay(overlay, mib<<20)
		return created{written, err}
	})
	if result.err != nil {
		return 0, nil, result.err
	}
	if usage.WriteBytes == nil {
		usage.WriteBytes = &result.written
	}
	job.Resources.Restore.AddUsage(usage.WriteBytes, usage.CPUMs)
	return mib, &restore{
		grow: fs < mib<<20,
		// Without growing, it still leaves the quota.
		ungrownFits: fs >= neededMiB(job.WorkQuotaMiB, checkout, data)<<20,
		fsMiB:       fs >> 20,
	}, nil
}

// keepCacheDisk keeps disk at output, as the new cache image, only after the
// guest completed and flushed it (cacheKept in returned): the bytes of data
// it holds.
func keepCacheDisk(disk, returned, output string) (uint64, error) {
	marker := filepath.Join(returned, cacheKept)
	var bytes *uint64
	if file, err := workspace.OpenReturned(marker, 64); err == nil && file != nil {
		text, err := io.ReadAll(file)
		file.Close()
		if kib, perr := strconv.ParseUint(strings.TrimSpace(string(text)), 10, 64); err == nil && perr == nil && kib <= math.MaxUint64/1024 {
			bytes = new(kib * 1024)
		}
	}
	_ = os.Remove(marker)
	if bytes == nil {
		return 0, errors.New("copying the cached paths in the VM failed")
	}
	err := workspace.Flush(disk)
	if err == nil {
		err = os.Link(disk, output)
	}
	if err != nil {
		return 0, fmt.Errorf("keeping the cache image failed: %w", err)
	}
	return *bytes, nil
}

// Run runs the job: /work is prepared from the checkout (over the cache
// entry's image when there is one), the commands run in a microVM of their
// own, then the artifacts and the cache are collected from /work.
func (m *Microsandbox) Run(ctx context.Context, job *JobRun, log chan<- []byte) Outcome {
	// Cleanup and collection outlive a stop; helpers and the job's commands
	// end with ctx.
	lasting := context.WithoutCancel(ctx)
	// The image the tag names stays put until the job's microVM has picked
	// it, or the job ended before.
	imageLock := job.ImageLock
	job.ImageLock = nil
	defer imageLock.Release()
	var checkout uint64
	if info, err := os.Stat(filepath.Join(job.IO, Checkout)); err == nil {
		checkout = uint64(info.Size())
	}
	var cachedPaths []string
	if job.Job.Cache != nil {
		cachedPaths = job.Job.Cache.Paths
	}
	// A cached path through a link of the commit: unpacking the checkout
	// over an entry would write through it, so this run neither uses nor
	// keeps one.
	linked, isLinked := job.Tree.LinkOn(cachedPaths)
	saveCache := job.SaveCache && !isLinked && len(cachedPaths) > 0
	if isLinked {
		say(log, "the cached path "+linked+" goes through a symbolic link of the commit, which unpacking the checkout over the cache entry would write through; the job runs without the cache")
	}
	freshMiB := workDiskMiB(job.WorkQuotaMiB, checkout, 0)
	diskMiB := freshMiB
	name := m.workVolume(job.AttemptID)
	var restored *restore
	overlay := ""
	if job.CacheBase != "" && !isLinked {
		overlay = filepath.Join(filepath.Dir(job.CacheBase), "work.qcow2")
		mib, r, err := prepareFromCache(job, job.CacheBase, overlay, checkout)
		if err != nil {
			say(log, "the cache entry could not become /work ("+err.Error()+"); the job runs without it")
		} else {
			diskMiB, restored = mib, r
		}
	}
	disk := diskMount{name: name}
	if restored != nil {
		disk = diskMount{overlay: overlay}
	} else if _, err := m.createDisk(lasting, name, diskMiB); err != nil {
		m.removeVolumes(lasting, []string{name})
		return FailedToStart("Creating /work failed: " + err.Error())
	}
	// The collecting microVM may add an archive of /work's files to io.
	collectMiB := diskMiB
	freshName := freshVolume(name)
	preparing := m.now()
	prepScript := prepareScript("/work", IOMount, restored)
	if job.Job.RAMWorkspace != nil && restored != nil {
		prepScript = probe(prepScript, saveCache && !job.ExactCache)
	}
	// It writes no more than a mark.
	prepared := m.helper(ctx, job, "prep", 1, helperDisks{work: disk}, prepScript, log)
	// When preparation drops the overlay, prepare an empty named volume. The
	// attempt directory keeps the overlay and its backing file until all of
	// the microVMs have ended.
	ungrown := os.Remove(filepath.Join(job.IO, cacheUngrown)) == nil
	dropped := false
	switch {
	case prepared == nil && os.Remove(filepath.Join(job.IO, cacheDropped)) == nil:
		say(log, "the cache entry was not kept (its file system could not grow to /work, a member of the checkout is at or below a symbolic link of the entry, or the checkout did not unpack over it); the job runs without it")
		dropped = true
	case prepared != nil && prepared != errStopped && restored != nil:
		say(log, "preparing /work from the cache entry failed ("+prepared.Error()+"); the job runs without it")
		dropped = true
	}
	switch {
	case dropped && ctx.Err() != nil:
		prepared = errStopped
	case dropped:
		diskMiB = freshMiB
		if _, err := m.createDisk(lasting, freshName, diskMiB); err != nil {
			prepared = errors.New("creating a new /work: " + err.Error())
		} else {
			disk = diskMount{name: freshName}
			// A microVM of its own name too.
			prepared = m.helper(ctx, job, "prep-new", 1, helperDisks{work: disk}, prepareScript("/work", IOMount, nil), log)
		}
	case ungrown:
		var fs uint64
		if restored != nil {
			fs = restored.fsMiB
		}
		say(log, fmt.Sprintf("the image has no resize2fs: /work keeps the cache entry's file system, %d MiB rather than %d MiB", fs, diskMiB))
	}
	fromCache := restored != nil && !dropped && prepared == nil
	usedExactCache := job.ExactCache && fromCache
	cacheName := m.cacheVolume(job.AttemptID)
	makeCache := func() *jobDisk {
		path, err := m.createDisk(lasting, cacheName, diskMiB)
		if err != nil {
			say(log, "cache save skipped: creating the cache volume failed: "+err.Error())
			return nil
		}
		return &jobDisk{cacheName, path}
	}
	var ram *ramWorkspace
	var outcome Outcome
	switch {
	case prepared == errStopped:
		imageLock.Release()
		outcome = Outcome{Kind: Cancelled}
	case prepared != nil:
		imageLock.Release()
		outcome = FailedToStart("Preparing /work failed: " + prepared.Error())
	default:
		say(log, "/work prepared in "+millis(m.now, preparing)+" ms")
		if config := job.Job.RAMWorkspace; config != nil && fromCache {
			tools := takeProbe(job)
			if imageLock != nil && imageLock.digest != "" {
				m.noteRAMTools(imageLock.digest, tools)
			}
			selected, err := selectRAM(config, job, collectMiB, saveCache && !usedExactCache, tools, m.Machine)
			if err != nil {
				say(log, "RAM workspace disabled: "+err.Error()+"; using disk")
			} else {
				ram = selected
			}
		} else if job.Job.RAMWorkspace != nil {
			say(log, "RAM workspace disabled: no cache was restored; using disk")
		}
		running := func() Outcome { return m.runJob(ctx, job, disk, ram, imageLock, log) }
		if ram != nil && ram.savingCache() {
			var provisioned error
			outcome, provisioned = ram.runWithCache(running, makeCache)
			if provisioned != nil {
				say(log, "cache save skipped: preparing the cache image failed: "+provisioned.Error())
			}
		} else {
			outcome = running()
		}
	}
	removing := m.now()
	// The job's microVM has ended; only then is /work collected, so that
	// nothing it left running changes what is packed.
	if ram != nil && outcome.Kind == Exited && !ram.active() && !ram.usedDisk() {
		outcome = FailedToStart(fmt.Sprintf("RAM workspace setup exited with code %d before starting the job", outcome.Code))
	}
	var artifacts []string
	if outcome.returnsArtifacts() {
		for _, a := range job.Job.Artifacts {
			artifacts = append(artifacts, a.Paths...)
		}
	}
	ramArchive := ""
	if ram != nil && !ram.usedDisk() {
		ramArchive = filepath.Join(ram.returned, Artifacts)
	}
	saving := outcome.savesCache(saveCache, usedExactCache)
	if outcome == ExitedWith(0) && saveCache && usedExactCache {
		say(log, "cache save skipped: /work used the exact key")
	}
	var cache *jobDisk
	if saving && ramArchive == "" {
		cache = makeCache()
	}
	// Only what the collecting microVM writes counts: nothing an earlier
	// microVM with io left there.
	for _, name := range []string{Artifacts, cacheKept} {
		for _, suffix := range []string{"", ".part", ".packed"} {
			_ = os.Remove(filepath.Join(job.IO, name+suffix))
		}
	}
	checkArchive := ramArchive != ""
	if ramArchive == "" && (len(artifacts) > 0 || cache != nil) {
		checkArchive = m.collect(ctx, job, disk, cache, artifacts, cachedPaths, collectMiB, &outcome, log)
	}
	var keptDisk, keptIn string
	switch {
	case ramArchive != "" && saving && ctx.Err() == nil:
		if ram.savingCache() {
			if path := filepath.Join(ram.returned, cacheImage); regularFile(path) {
				keptDisk, keptIn = path, ram.returned
			}
		}
	case ramArchive == "" && cache != nil:
		keptDisk, keptIn = cache.path, job.IO
	}
	if keptDisk != "" && checkArchive {
		if bytes, err := keepCacheDisk(keptDisk, keptIn, job.CacheDisk); err != nil {
			say(log, "cache save skipped: "+err.Error())
		} else {
			job.KeptData = &bytes
		}
	}
	// The volumes outlive their microVMs.
	m.removeVolumes(lasting, []string{m.tmpVolume(job.AttemptID), name, freshName, cacheName})
	say(log, "sandbox removed in "+millis(m.now, removing)+" ms")
	// The work directory holds what came back, and nothing of the checkout:
	// a path the job did not leave has no artifact.
	if len(artifacts) > 0 {
		returned := ramArchive
		if returned == "" {
			returned = filepath.Join(job.IO, Artifacts)
		}
		// The archive is published only as a whole regular file. An empty
		// archive is valid; an absent file or a link is not.
		if checkArchive && !regularFile(returned) {
			say(log, "packing "+Artifacts+" failed")
		}
		notes, err := host.MeasureFilesystem(func() ([]string, uint64, error) {
			if err := os.RemoveAll(job.Work); err != nil {
				return nil, 0, err
			}
			if err := os.Mkdir(job.Work, 0o777); err != nil {
				return nil, 0, err
			}
			return workspace.UnpackReturned(returned, collectMiB<<20, job.Work)
		}, &job.Resources.Save)
		if err != nil {
			say(log, "artifacts: unpacking failed: "+err.Error())
			notes = nil
		}
		for _, note := range notes {
			say(log, "artifacts: "+note)
		}
	}
	return outcome
}

// collect runs the collecting microVM over /work: the artifacts' archive
// and the cache disk. Whether it ran to its end; a stop while artifacts
// were collected makes outcome Cancelled.
func (m *Microsandbox) collect(ctx context.Context, job *JobRun, disk diskMount, cache *jobDisk,
	artifacts, cachedPaths []string, collectMiB uint64, outcome *Outcome, log chan<- []byte) bool {
	collecting := m.now()
	var save *cacheSave
	if cache != nil {
		save = &cacheSave{disk: cacheMount, paths: cachedPaths}
	}
	script := collectScript("/work", IOMount, artifacts, save)
	// As for the job's microVM: the image the tag names stays put until the
	// microVM has picked it. A stop does not wait for a load that holds the
	// cache.
	lock, err := m.LockImages(ctx, false, nil)
	if err == nil {
		err = m.helper(ctx, job, "collect", collectMiB, helperDisks{work: disk, cache: cache}, script, log)
		lock.Release()
	} else if ctx.Err() != nil {
		err = errStopped
	}
	if err == nil {
		say(log, "/work collected in "+millis(m.now, collecting)+" ms")
		return true
	}
	// A stop while only the cache was collected leaves the job's end as it
	// was.
	if err == errStopped && len(artifacts) > 0 {
		*outcome = Outcome{Kind: Cancelled}
	}
	say(log, "collecting /work failed: "+err.Error())
	// The artifacts' archive is named only once it was packed whole: what
	// failed later (the cache's steps) leaves it.
	_ = os.Remove(filepath.Join(job.IO, cacheKept))
	return false
}

// regularFile is whether path is a regular file, not through a link.
func regularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// createDisk creates the named disk of mib for a job.
func (m *Microsandbox) createDisk(ctx context.Context, name string, mib uint64) (string, error) {
	r, err := m.backend()
	if err != nil {
		return "", err
	}
	return r.CreateDisk(ctx, name, uint32(mib))
}
