package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/host"
	"guildbotics/go/internal/runner/workspace"
)

// ErrVersionChanged ends a runner whose Hub is of another build, once the
// attempts it held have ended: the supervisor starts the updated binary.
var ErrVersionChanged = errors.New("runner_version_changed")

// errNoCapacity is a Hub of this build that did not say how many jobs the
// runner may take.
const errNoCapacity = message("Hub did not report runner capacity")

// MemberRuns runs the member runs a runner claims (the client's worker).
type MemberRuns interface {
	StartedRuns() []string
	// Inventory is what the runner holds for member runs, reported with
	// every claim that accepts work.
	Inventory(ctx context.Context, api *API) ci.MemberInventory
	// Retain keeps only the checkouts keys.
	RetainCheckouts(keys []string)
	// Run runs a claimed member run; ErrUnauthorized among its errors stops
	// the runner.
	Run(ctx context.Context, api *API, claim ci.MemberClaim) error
}

// DefaultIdleWait is the delay between polls that claimed nothing.
const DefaultIdleWait = 2 * time.Second

// Runner claims attempts from the Hub and runs them with an executor.
type Runner struct {
	diskRoots []string
	API       *API
	WorkDir   string
	// IdleWait is the delay between successful polls when no work was
	// claimed.
	IdleWait time.Duration
	// MemberRuns runs the member runs the runner takes; nil takes none.
	MemberRuns MemberRuns
	// SyncImages brings the image cache in line with the Hub's archives; nil
	// keeps it as it is.
	SyncImages func(ctx context.Context) error
	Log        *slog.Logger

	// git checks the source out (an absolute path).
	git   string
	cache *workspace.Cache
	// syncDetail is how the image synchronization went, "" when well.
	syncDetail struct {
		sync.Mutex
		text string
	}
}

// NewRunner is a runner of the Hub api with its work directory, checking
// the source out with git, an absolute path.
func NewRunner(api *API, workDir, git string) *Runner {
	return &Runner{
		API: api, WorkDir: workDir, IdleWait: DefaultIdleWait, Log: slog.Default(), git: git,
		cache: workspace.NewCache(filepath.Join(workDir, "cache"), time.Now),
	}
}

func (r *Runner) setSyncDetail(text string) {
	r.syncDetail.Lock()
	defer r.syncDetail.Unlock()
	r.syncDetail.text = text
}

func (r *Runner) currentSyncDetail() string {
	r.syncDetail.Lock()
	defer r.syncDetail.Unlock()
	return r.syncDetail.text
}

// Serve sweeps leftovers, then claims attempts and runs as many at once as
// the Hub lets it, until its token is refused, the Hub turns out to be of
// another build (ErrVersionChanged), or ctx ends. It claims only when it
// can start the job, so waiting attempts stay queued in the Hub; with the
// token refused or the version changed, the running attempts end on their
// own (each removing its microVM) before it returns. ctx ending is the
// process stopping: the jobs stop and nothing more is reported.
func (r *Runner) Serve(ctx context.Context, current executor.Executor) error {
	current.Sweep(ctx)
	_ = os.RemoveAll(filepath.Join(r.WorkDir, "jobs"))
	if err := r.cache.RemoveEarlierForms(); err != nil {
		r.Log.Warn("removing cache entries of an earlier form failed: " + err.Error())
	}
	type completion struct {
		err    error
		member bool
	}
	ended := make(chan completion)
	members := 0
	running := 0
	synced := make(chan error)
	syncCtx, stopSync := context.WithCancel(ctx)
	syncing := false
	nextSync := time.Now()
	backoff := 1
	versionChanged := false
	result := error(nil)
claiming:
	for ctx.Err() == nil {
		wait := r.IdleWait
		claimed, err := func() (*work, error) {
			hub, err := r.API.Health(ctx)
			if err != nil {
				return nil, err
			}
			versionChanged = hub.Version != base.BuildVersion()
			if !versionChanged && hub.CacheMaxMiB != nil {
				if err := r.reconcileCache(ctx, *hub.CacheMaxMiB<<20); err != nil {
					return nil, err
				}
			}
			if hub.MaxJobs == nil {
				if versionChanged {
					return nil, nil
				}
				return nil, errNoCapacity
			}
			if r.SyncImages != nil && !versionChanged && !syncing && !time.Now().Before(nextSync) && current.Health(ctx).Ready {
				if r.currentSyncDetail() == "" {
					r.setSyncDetail("CI image synchronization in progress")
				}
				syncing = true
				go func() { synced <- r.SyncImages(syncCtx) }()
			}
			return r.claim(ctx, current, !versionChanged, *hub.MaxJobs, running-members)
		}()
		if ctx.Err() != nil {
			break
		}
		if versionChanged {
			if err != nil {
				r.Log.Warn("could not report the runner version: " + err.Error())
			}
			result = ErrVersionChanged
			break
		}
		switch {
		case errors.Is(err, ErrUnauthorized):
			result = ErrUnauthorized
			break claiming
		case err != nil:
			r.Log.Warn(err.Error())
			wait = time.Duration(backoff) * time.Second
			backoff = min(backoff*2, 30)
		case claimed == nil:
			backoff = 1
		case claimed.attempt != nil:
			backoff = 1
			if keep := claimed.attempt.MemberKeep; r.MemberRuns != nil && keep != nil {
				r.MemberRuns.RetainCheckouts(*keep)
			}
			running++
			go func() { ended <- completion{err: r.run(ctx, current, claimed.health, claimed.attempt)} }()
			continue
		default:
			if r.MemberRuns != nil {
				r.MemberRuns.RetainCheckouts(claimed.member.Keep)
				if member := claimed.member.Claim; member != nil {
					running++
					members++
					go func() { ended <- completion{r.MemberRuns.Run(ctx, r.API, *member), true} }()
					continue
				}
			}
			backoff = 1
		}
		select {
		case done := <-ended:
			err := done.err
			if done.member {
				members--
			}
			running--
			if errors.Is(err, ErrUnauthorized) {
				result = ErrUnauthorized
				break claiming
			} else if err != nil {
				r.Log.Warn(err.Error())
			}
		case err := <-synced:
			syncing = false
			nextSync = time.Now().Add(30 * time.Second)
			switch {
			case errors.Is(err, ErrUnauthorized):
				result = ErrUnauthorized
				break claiming
			case err != nil:
				r.setSyncDetail("CI image synchronization failed: " + err.Error())
			default:
				r.setSyncDetail("")
			}
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
	stopSync()
	if syncing {
		<-synced
	}
	for ; running > 0; running-- {
		<-ended
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return result
}

// claim claims work, telling the Hub how the executor is.
func (r *Runner) claim(ctx context.Context, e executor.Executor, accept bool, maxJobs uint32, runningJobs int) (*work, error) {
	health := e.Health(ctx)
	var images []ci.Image
	if health.Ready {
		inventoryCtx, cancel := context.WithTimeout(ctx, quickLimit)
		inventory, err := e.Inventory(inventoryCtx)
		if err != nil && ctx.Err() == nil && errors.Is(inventoryCtx.Err(), context.DeadlineExceeded) {
			err = message("Image cache inventory timed out")
		}
		cancel()
		if err != nil {
			health = executor.Health{Detail: "Cannot read the image cache: " + err.Error()}
		} else {
			health.Detail = inventory.Detail
			images = inventory.Images
		}
	}
	var nativeDetail *ci.NativeDetail
	if both, ok := e.(executors); ok {
		own := both.native.Inventory()
		images = append(images, own.Images...)
		health.Ready = health.Ready || len(own.Images) > 0
		if own.Detail != "" {
			nativeDetail = &ci.NativeDetail{OS: both.native.OS(), Detail: own.Detail}
		}
	}
	if sync := r.currentSyncDetail(); health.Ready && sync != "" {
		if health.Detail != "" {
			sync += "; " + health.Detail
		}
		health.Detail = sync
	}
	report := ci.RunnerReport{
		Version: base.BuildVersion(), MaxJobs: maxJobs, Architecture: ci.Architecture(), Executor: e.Name(),
		ExecutorState: ci.ExecutorUnavailable, NativeDetail: nativeDetail, Images: images, Accept: accept, RunningJobs: uint64(runningJobs),
	}
	if health.Ready {
		report.ExecutorState = ci.ExecutorReady
		report.RAMUnsupportedImages = e.RAMUnsupportedImages(images)
	}
	if health.Detail != "" {
		report.ExecutorDetail = &health.Detail
	}
	// Snapshot runs before memory so a concurrent boot cannot be
	// treated as included in an earlier sample.
	var started []string
	if accept && r.MemberRuns != nil {
		started = r.MemberRuns.StartedRuns()
	}
	if machine := e.Machine(); machine != nil {
		sample := *machine
		if len(r.diskRoots) > 0 {
			sample.Disk = host.SampleDisk(r.diskRoots...)
		}
		if !accept {
			sample.Commit = nil
		} else if sample.Commit != nil {
			commit := *sample.Commit
			commit.StartedMemberRuns = started
			sample.Commit = &commit
		}
		report.Machine = &sample
	}
	// The Hub ranks RAM jobs using the inventories of busy runners too.
	if accept && health.Ready {
		groups, ok, err := r.cache.PublishedGroups()
		if err != nil {
			r.Log.Debug("cannot list published cache groups: " + err.Error())
		} else if ok {
			report.CacheGroups = &groups
		}
	}
	if accept && r.MemberRuns != nil {
		inventory := r.MemberRuns.Inventory(ctx, r.API)
		report.MemberRuns = &inventory
	}
	w, err := r.API.claim(ctx, &report)
	if w != nil {
		w.health = health
	}
	return w, err
}

// Once claims and runs at most one attempt: whether there was one.
func (r *Runner) Once(ctx context.Context, e executor.Executor) (bool, error) {
	hub, err := r.API.Health(ctx)
	if err != nil {
		return false, err
	}
	current := hub.Version == base.BuildVersion()
	reconcile := func() error {
		if !current || hub.CacheMaxMiB == nil {
			return nil
		}
		return r.reconcileCache(ctx, *hub.CacheMaxMiB<<20)
	}
	if err := reconcile(); err != nil {
		return false, err
	}
	if hub.MaxJobs == nil {
		return false, errNoCapacity
	}
	claimed, err := r.claim(ctx, e, current, *hub.MaxJobs, 0)
	if err != nil || claimed == nil || claimed.attempt == nil {
		return false, err
	}
	if err := r.run(ctx, e, claimed.health, claimed.attempt); err != nil {
		return false, err
	}
	if err := reconcile(); err != nil {
		return false, err
	}
	return true, nil
}

// reconcileCache publishes or drops the pending cache images as the Hub
// decided, keeping the cache within maxBytes.
func (r *Runner) reconcileCache(ctx context.Context, maxBytes uint64) error {
	ids, err := r.cache.Pending()
	if err != nil {
		r.Log.Warn("cannot list pending cache images: " + err.Error())
		return nil
	}
	for batch := range slices.Chunk(ids, ci.CacheDecisionBatch) {
		decisions, err := r.API.cacheDecisions(ctx, batch)
		if errors.Is(err, ErrUnauthorized) {
			return err
		}
		if err != nil {
			r.Log.Warn("cannot reconcile pending cache images: " + err.Error())
			return nil
		}
		for _, id := range batch {
			var publish *time.Time
			switch decision, ok := decisions[id]; {
			case ok && decision.Kind == ci.CachePublish:
				publish = &decision.At
			case !ok || decision.Kind != ci.CacheDiscard:
				continue
			}
			if err := r.cache.Settle(id, publish, maxBytes); err != nil {
				r.Log.Warn(id + ": cannot settle pending cache image: " + err.Error())
			}
		}
	}
	return nil
}

// run runs a claimed attempt with its Hub-provided resources and removes
// its directory.
func (r *Runner) run(ctx context.Context, e executor.Executor, health executor.Health, c *Claim) error {
	r.Log.Info(fmt.Sprintf("attempt %s (%s #%d of %s %s)", c.AttemptID, c.Job.Name, c.Attempt, c.Repo, c.SHA))
	err := r.attempt(ctx, e, health, c)
	_ = os.RemoveAll(r.JobDir(c))
	if errors.Is(err, ErrLost) {
		r.Log.Warn("attempt " + c.AttemptID + ": the lease was lost; result dropped")
		return nil
	}
	return err
}

// JobDir is the directory of the attempt's files.
func (r *Runner) JobDir(c *Claim) string { return filepath.Join(r.WorkDir, "jobs", c.AttemptID) }

// attempt runs the attempt while its lease is renewed and its output goes
// to its log, and reports how it ended.
func (r *Runner) attempt(ctx context.Context, e executor.Executor, health executor.Health, c *Claim) error {
	job, stop := context.WithCancel(ctx)
	defer stop()
	var lost atomic.Bool
	beating, stopBeats := context.WithCancel(ctx)
	beaten := make(chan struct{})
	go func() {
		defer close(beaten)
		r.heartbeats(beating, c, stop, &lost)
	}()
	log := make(chan []byte, 256)
	points := make(chan []string)
	go func() { points <- r.uploadLog(ctx, c, log) }()
	conclusion, details, info := r.work(ctx, job, e, health, c, log, &lost)
	close(log)
	releasePoints := <-points
	stopBeats()
	<-beaten
	if lost.Load() {
		return ErrLost
	}
	return r.API.Finish(ctx, c, conclusion, details, info, releasePoints)
}

// since is the time since start, for the log.
func since(start time.Time) string {
	return strconv.FormatInt(time.Since(start).Milliseconds(), 10) + " ms"
}

// work is everything between the claim and the finish: the conclusion, its
// details, and what the Hub records with it. The job's commands, and
// waiting for its image, stop when job ends; the requests and the
// collection outlast it.
func (r *Runner) work(ctx, job context.Context, e executor.Executor, health executor.Health, c *Claim,
	log chan<- []byte, lost *atomic.Bool) (string, *string, ci.ResultInfo) {
	say := func(text string) { log <- []byte("[guildbotics] " + text + "\n") }
	ended := func(conclusion, details string) (string, *string, ci.ResultInfo) {
		return conclusion, &details, ci.ResultInfo{}
	}
	if !health.Ready {
		why := health.Detail
		if why == "" {
			why = "the executor is not usable"
		}
		say("executor " + e.Name() + " unavailable: " + why)
		return ended("startup_failure", "The runner's executor is unavailable: "+why)
	}
	def := &c.Job
	limits := c.Execution.Limits
	maxSecs := limits.MaxTimeoutSecs
	timeoutSecs := maxSecs
	if def.TimeoutSecs != nil {
		timeoutSecs = min(*def.TimeoutSecs, maxSecs)
	}
	network := "off"
	if c.Network {
		network = "public only"
	}
	say(fmt.Sprintf("attempt %d of job %s on %s %s (image %s, %d cpu, %d MiB, timeout %d s, network %s)",
		c.Attempt, def.Name, c.Repo, c.SHA, def.Image, limits.MaxCPUs, limits.MaxMemoryMiB, timeoutSecs, network))
	say(fmt.Sprintf("queued for %d s", c.QueuedSecs))
	if t := def.TimeoutSecs; t != nil && *t > maxSecs {
		say(fmt.Sprintf("timeout_secs %d exceeds the runner limit %d; using %d", *t, maxSecs, maxSecs))
	}
	// Checked before the source is fetched; the lock that comes with the
	// check keeps a load or a pull from re-pointing the checked tag until
	// the VM has picked the image.
	digest, imageLock, err := e.ResolveImage(job, def, log)
	defer imageLock.Release()
	missing, isMissing := errors.AsType[executor.ImageMissing](err)
	switch {
	case err != nil && job.Err() != nil:
		say("job ended: cancelled while waiting for the image cache")
		return ended("cancelled", "Stopped on request.")
	case isMissing && c.ReuseOnly:
		return "deferred", nil, ci.ResultInfo{}
	case isMissing:
		say("image " + def.Image + " is not on the runner. " + missing.Error())
		var details *string
		if missing != "" {
			details = new(missing.Error())
		}
		return "startup_failure", details, ci.ResultInfo{ImageMissing: true}
	case err != nil:
		why := "Checking the image failed: " + err.Error()
		say(why)
		return ended("startup_failure", why)
	}
	say("image " + def.Image + " is " + digest)
	info := ci.ResultInfo{ImageDigest: &digest}
	switch source := c.Reuse; {
	case source == nil:
		say("reuse unavailable: no reuse offered; executing the job")
	case source.ImageDigest != digest:
		reason := fmt.Sprintf("image digest differs (source %s, current %s)", source.ImageDigest, digest)
		if c.ReuseOnly {
			say("reuse deferred: " + reason)
			return "deferred", nil, ci.ResultInfo{}
		}
		say(fmt.Sprintf("reuse declined for %s (%s): %s; executing the job", source.AttemptID, source.SHA, reason))
	default:
		same := "the same tree"
		if source.Basis == ci.BasisPaths {
			same = "the same contents of paths"
		}
		say(fmt.Sprintf("reused result of %s (%s, %s), image %s", source.AttemptID, source.SHA, same, digest))
		say("job ended: success (reused)")
		info.ReusedFrom = &source.AttemptID
		return "success", nil, info
	}
	var measurements ci.AttemptResources
	conclusion, details := r.steps(ctx, job, e, c, digest, imageLock, timeoutSecs, &measurements, &info, say, log, lost)
	if measurements != (ci.AttemptResources{}) {
		info.Resources = &measurements
	}
	return conclusion, details, info
}

// steps are the job's own: from the source to the staged cache.
func (r *Runner) steps(ctx, job context.Context, e executor.Executor, c *Claim, digest string, imageLock *executor.ImageLock,
	timeoutSecs uint64, measurements *ci.AttemptResources, info *ci.ResultInfo, say func(string), log chan<- []byte,
	lost *atomic.Bool) (string, *string) {
	failed := func(details string) (string, *string) { return "startup_failure", &details }
	// The work directory as the VM will see it: canonical (the runner's
	// directory may sit behind system links such as macOS's /var), spelled
	// as Git takes it on Windows (the names joined below it never end in a
	// dot or space, which Windows would drop), and with no link anywhere
	// below the runner's directory.
	root, err := "", os.MkdirAll(r.WorkDir, 0o777)
	if err == nil {
		root, err = base.Canonicalize(r.WorkDir)
	}
	if err == nil {
		root, err = executor.PlainPath(root, base.Canonicalize)
	}
	if err != nil {
		return failed("Cannot use the runner directory: " + err.Error())
	}
	rel, ioRel := "jobs/"+c.AttemptID+"/work", "jobs/"+c.AttemptID+"/io"
	dir := filepath.Join(root, "jobs", c.AttemptID)
	work, io := filepath.Join(root, rel), filepath.Join(root, ioRel)
	_ = os.RemoveAll(dir)
	err = os.MkdirAll(work, 0o777)
	if err == nil {
		err = os.Mkdir(io, 0o777)
	}
	if err != nil {
		return failed("Cannot create the work directory: " + err.Error())
	}
	bundle := filepath.Join(dir, "source.bundle")
	fetching := time.Now()
	type fetched struct {
		bytes uint64
		err   error
	}
	source := host.ObserveHost(func() fetched {
		bytes, err := r.API.Source(ctx, c, bundle)
		return fetched{bytes, err}
	}, &measurements.Restore)
	switch {
	case errors.Is(source.err, ErrLost):
		lost.Store(true)
		return "cancelled", nil
	case source.err != nil:
		return failed("Fetching the source failed: " + source.err.Error())
	}
	measurements.Restore.AddUsage(&source.bytes, nil)
	say(fmt.Sprintf("source fetched in %s (%d bytes)", since(fetching), source.bytes))
	checkingOut := time.Now()
	type checkedOut struct {
		bytes uint64
		tree  *workspace.Tree
		err   error
	}
	gitConfig := filepath.Join(dir, "gitconfig")
	checked := host.ObserveHost(func() checkedOut {
		bytes, tree, err := workspace.Checkout(ctx, r.git, GitEnv(gitConfig, nil), gitConfig, bundle, work,
			filepath.Join(io, executor.Checkout))
		return checkedOut{bytes, tree, err}
	}, &measurements.Restore)
	_ = os.Remove(bundle)
	if checked.err != nil {
		return failed("Checking out the source failed: " + checked.err.Error())
	}
	measurements.Restore.AddUsage(&checked.bytes, nil)
	say("checked out in " + since(checkingOut))
	// Re-check right before the VM gets the directories.
	if _, err := workspace.NoLinksBelow(root, rel); err != nil {
		return failed("Unsafe work directory: " + err.Error())
	} else if _, err := workspace.NoLinksBelow(root, ioRel); err != nil {
		return failed("Unsafe work directory: " + err.Error())
	}
	def := &c.Job
	limits := c.Execution.Limits
	var key string
	var owner ci.CacheOwner
	if def.Cache != nil {
		key = workspace.CacheKey(c.Repo, def, digest, def.Cache, limits.WorkQuotaMiB, work)
		owner = ci.CacheOwnerForJob(c.Repo, def, def.Cache)
		info.CacheKey = &key
	}
	cacheBase := filepath.Join(dir, workspace.CacheBase)
	cacheDisk := filepath.Join(dir, "cache-disk.raw")
	var cacheData *uint64
	exactCache := false
	if def.Cache != nil {
		restoring := time.Now()
		type restored struct {
			generation string
			bytes      uint64
			found      bool
		}
		// Restoring the backing image uses a hard link and writes no payload.
		entry, err := host.MeasureFilesystem(func() (restored, uint64, error) {
			generation, bytes, found, err := r.cache.RestoreGeneration(key, &owner, cacheBase)
			return restored{generation, bytes, found}, 0, err
		}, &measurements.Restore)
		switch {
		case err != nil:
			say("cache restore failed: " + err.Error() + "; the job runs without it")
		case !entry.found:
			say("no cache entry yet")
		default:
			cacheData = &entry.bytes
			exactCache = entry.generation == key
			from := "exact key " + key
			if !exactCache {
				from = "latest generation " + entry.generation + " (requested " + key + ")"
			}
			say(fmt.Sprintf("cache restored in %s (%d bytes) from %s", since(restoring), entry.bytes, from))
		}
	}
	run := &executor.JobRun{
		AttemptID: c.AttemptID, Resources: *measurements, Job: def, ImageDigest: digest, ImageLock: imageLock,
		CPUs: limits.MaxCPUs, MemoryMiB: limits.MaxMemoryMiB, RAMLimits: &limits, WorkQuotaMiB: limits.WorkQuotaMiB,
		TimeoutSecs: timeoutSecs, IO: io, CacheDisk: cacheDisk, Tree: checked.tree, CacheData: cacheData,
		ExactCache: exactCache, SaveCache: c.CacheWrite, Work: work, Network: c.Network, Env: jobEnvironment(c),
	}
	if cacheData != nil {
		run.CacheBase = cacheBase
	}
	outcome := e.Run(job, run, log)
	info.PeakMemoryMiB, *measurements = run.PeakMemoryMiB, run.Resources
	if lost.Load() {
		return "cancelled", nil
	}
	var conclusion, details string
	switch outcome.Kind {
	case executor.Exited:
		conclusion = "success"
		if outcome.Code != 0 {
			conclusion, details = "failure", fmt.Sprintf("A command exited with code %d.", outcome.Code)
		}
	case executor.TimedOut:
		conclusion, details = "timed_out", fmt.Sprintf("The job ran longer than %d s and was stopped.", timeoutSecs)
	case executor.Cancelled:
		conclusion, details = "cancelled", "Stopped on request."
	case executor.CommitDeferred:
		conclusion, details = ci.CommitDeferred, outcome.Reason
	case executor.StartupFailure:
		conclusion, details = "startup_failure", outcome.Reason
	}
	if details != "" {
		say("job ended: " + conclusion + " (" + details + ")")
	} else {
		say("job ended: " + conclusion)
	}
	if (outcome.Kind == executor.Exited || outcome.Kind == executor.TimedOut) && len(def.Artifacts) > 0 {
		if !r.uploadArtifacts(ctx, c, work, say) {
			lost.Store(true)
			return "cancelled", nil
		}
	}
	if conclusion == "success" && def.Cache != nil && run.KeptData != nil {
		saving := time.Now()
		data := *run.KeptData
		staged, err := host.MeasureFilesystem(func() (bool, uint64, error) {
			return r.cache.Stage(c.AttemptID, key, &owner, cacheDisk, data, limits.CacheMaxMiB<<20)
		}, &measurements.Save)
		switch {
		case err != nil:
			say("cache staging failed: " + err.Error())
		case staged:
			say(fmt.Sprintf("cache staged in %s (%d bytes)", since(saving), data))
		default:
			say("cache not staged: pending cache budget exhausted")
		}
	}
	if details == "" {
		return conclusion, nil
	}
	return conclusion, &details
}

// uploadArtifacts packs and uploads the job's artifacts from work; false
// when the lease turned out lost.
func (r *Runner) uploadArtifacts(ctx context.Context, c *Claim, work string, say func(string)) bool {
	collecting := time.Now()
	budget := c.Execution.ArtifactsMaxMiB << 20
	for i := range c.Job.Artifacts {
		a := &c.Job.Artifacts[i]
		var notes []string
		packed, err := workspace.Pack(work, a, &budget, &notes)
		for _, note := range notes {
			say(note)
		}
		switch {
		case err != nil:
			say("artifact " + a.Name + ": " + err.Error())
		case packed == nil:
		default:
			switch err := r.API.Artifact(ctx, c, packed.Name, packed.Data); {
			case errors.Is(err, ErrLost):
				return false
			case err != nil:
				say("artifact " + packed.Name + ": upload failed: " + err.Error())
			default:
				say(fmt.Sprintf("artifact %s uploaded (%d file(s))", packed.Name, packed.Files))
			}
		}
	}
	say("artifacts handled in " + since(collecting))
	return true
}

// heartbeats renews the lease every third of its length until ctx ends.
// The Hub asking to stop, or the lease turning out stale (or not renewable
// before it expires), stops the job.
func (r *Runner) heartbeats(ctx context.Context, c *Claim, stop context.CancelFunc, lost *atomic.Bool) {
	every := time.Duration(min(max(c.LeaseSecs/3, 1), 15)) * time.Second
	lastOK := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		cancel, err := r.API.Heartbeat(ctx, c)
		switch {
		case err == nil:
			lastOK = time.Now()
			if cancel {
				stop()
			}
		case errors.Is(err, ErrLost):
			lost.Store(true)
			stop()
			return
		case ctx.Err() != nil:
			return
		default:
			r.Log.Warn("heartbeat of " + c.AttemptID + ": " + err.Error())
			if time.Since(lastOK) > time.Duration(c.LeaseSecs)*time.Second {
				// The lease has expired by now: nobody will accept the result.
				lost.Store(true)
				stop()
				return
			}
		}
	}
}

// uploadLog sends the job's output to its log in batches (when nothing
// came for 500 ms, or 64 KiB came), until the Hub says the log is full,
// and reads it until output is closed: the release points of the whole
// output.
func (r *Runner) uploadLog(ctx context.Context, c *Claim, output <-chan []byte) []string {
	var buf []byte
	full := false
	var points ci.ReleasePoints
	quiet := time.NewTimer(0)
	for {
		quiet.Reset(500 * time.Millisecond)
		closed := false
		select {
		case piece, ok := <-output:
			closed = !ok
			if ok {
				points.Read(piece)
				if !full {
					buf = append(buf, piece...)
				}
				if len(buf) < 64<<10 {
					continue
				}
			}
		case <-quiet.C:
		}
		for len(buf) > 0 && !full {
			chunk := buf[:min(len(buf), 512<<10)]
			buf = buf[len(chunk):]
			truncated, err := r.API.Log(ctx, c, chunk)
			full = truncated
			if err != nil {
				r.Log.Warn("log of " + c.AttemptID + ": " + err.Error())
				full = true
			}
		}
		buf = buf[:0]
		if closed {
			return points.Finish()
		}
	}
}

// jobEnvironment is the job's environment: CI metadata, and the verified
// SHA only when the job declares it.
func jobEnvironment(c *Claim) map[string]string {
	env := map[string]string{
		"CI":               "true",
		"GB_CI_REPOSITORY": c.Repo,
		"GB_CI_SHA":        c.SHA,
		"GB_CI_JOB":        c.Job.Name,
		"GB_CI_ATTEMPT_ID": c.AttemptID,
		"GB_CI_ATTEMPT":    strconv.FormatUint(c.Attempt, 10),
	}
	if c.Job.VerifiedSHA {
		env["GB_CI_VERIFIED_SHA"] = ""
		if c.VerifiedSHA != nil {
			env["GB_CI_VERIFIED_SHA"] = *c.VerifiedSHA
		}
	}
	return env
}
