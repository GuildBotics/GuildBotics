// Package executor defines where a job's commands run, and implements it
// with microsandbox (one Linux microVM per job), driven through the SDK in
// go/internal/vm. Package native runs the jobs of the machine's own OS.
// There is no host executor: when the executor is unusable, jobs conclude
// startup_failure.
package executor

import (
	"context"
	"os"
	"strconv"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/host"
	"guildbotics/go/internal/runner/workspace"
)

// ImageTransfer is how long pulling or loading an image may take (a
// GiB-sized archive).
const ImageTransfer = 1800 * time.Second

// ImageInfo is an image in the runtime's cache.
type ImageInfo struct {
	Reference    string `json:"reference"`
	Architecture string `json:"-"`
	// Digest is the manifest digest, which `docker save` and `msb load`
	// re-encode.
	Digest string `json:"digest"`
	// ConfigDigest is the configuration digest, which survives saving and
	// loading: it tells which version of a tag a job ran on.
	ConfigDigest string `json:"config_digest"`
	SizeBytes    uint64 `json:"size_bytes"`
	CreatedAt    string `json:"created_at"`
}

// Health is whether the executor can run jobs, and why not.
type Health struct {
	Ready  bool
	Detail string
}

// Inventory is what the image cache holds that a job can name, and what
// could not be inspected.
type Inventory struct {
	Images []ci.Image
	Detail string
}

// ImageMissing is the error of resolving an image the machine does not have,
// saying what else its owner needs to know ("" is nothing).
type ImageMissing string

func (m ImageMissing) Error() string { return string(m) }

// OutcomeKind is how a job's commands ended.
type OutcomeKind uint8

const (
	// Exited is the commands ran; Code is the exit code of the first
	// failing one (or 0).
	Exited OutcomeKind = iota
	TimedOut
	Cancelled
	// StartupFailure is the commands never started; Reason tells why.
	StartupFailure
	// CommitDeferred returns work before the commands start.
	CommitDeferred
)

// Outcome is how a job ended.
type Outcome struct {
	Kind   OutcomeKind
	Code   int
	Reason string
}

// ExitedWith is the outcome of commands that exited with code.
func ExitedWith(code int) Outcome { return Outcome{Kind: Exited, Code: code} }

// FailedToStart is the outcome of commands that never started, for reason.
func FailedToStart(reason string) Outcome { return Outcome{Kind: StartupFailure, Reason: reason} }

func (o Outcome) returnsArtifacts() bool { return o.Kind == Exited || o.Kind == TimedOut }

func (o Outcome) savesCache(requested, usedExactCache bool) bool {
	return o == ExitedWith(0) && requested && !usedExactCache
}

// ImageLock is a lock of the image cache (Microsandbox.LockImages): the
// zero value and nil hold nothing.
type ImageLock struct {
	lock     *base.FileLock
	digest   string
	released sync.Once
}

// Release releases the lock, once, from any goroutine.
func (l *ImageLock) Release() {
	if l != nil && l.lock != nil {
		l.released.Do(l.lock.Release)
	}
}

// JobRun is one job, with the CPUs, memory, and time limit the runner gives
// it. Run fills the fields marked out.
type JobRun struct {
	AttemptID string
	// PeakMemoryMiB (in and out) is the most memory the job was seen using.
	PeakMemoryMiB *uint64
	// Resources (out) is what each phase of the job used.
	Resources ci.AttemptResources
	// Job runs by its Image, the tag Executor.ResolveImage checked.
	Job *ci.JobDef
	// ImageDigest is the digest ResolveImage found for Image.
	ImageDigest string
	// ImageLock came with the image's check; it is held until the microVM
	// has picked the image.
	ImageLock *ImageLock
	CPUs      uint32
	MemoryMiB uint64
	RAMLimits *ci.JobLimits
	// WorkQuotaMiB is what the job may write to /work beyond what it holds
	// at the start.
	WorkQuotaMiB uint64
	TimeoutSecs  uint64
	// IO is a host directory of this job only that carries archives between
	// the host and /work, a disk of the job's own: it holds Checkout and
	// receives Artifacts. Never mounted where the job's commands run.
	IO string
	// CacheBase is a hard link to the published cache file, which is only
	// read; "" is none. Its format is the executor's own: microsandbox keeps
	// a raw disk image.
	CacheBase string
	// CacheDisk is a host path for the new cache file when the job saves one.
	CacheDisk string
	// Tree is what the commit tracks, as its index records it.
	Tree *workspace.Tree
	// CacheData is the bytes of data the file system of the cache entry's
	// image holds, when known.
	CacheData *uint64
	// ExactCache is whether the restored generation matched the requested
	// key. Reusing it skips saving only if preparation actually made it into
	// /work.
	ExactCache bool
	// KeptData (out) is the bytes of data the file system of the image left
	// at CacheDisk holds, as the microVM that kept the cached paths measured
	// them, once there is one.
	KeptData *uint64
	// SaveCache is whether to keep the job's cached paths for the cache.
	SaveCache bool
	// Work is the host directory of the checkout; once the job ended, it
	// holds what the job left at its artifacts' paths.
	Work    string
	Network bool
	// Env is the environment of the job's commands (no secrets: CI
	// metadata only).
	Env map[string]string
}

// Executor runs jobs. Log is where a job's output goes: the receiver reads
// it until the call that was given it returns.
type Executor interface {
	Name() string
	// Machine is the machine's capacity, nil when unknown.
	Machine() *ci.Machine
	// RAMUnsupportedImages are the configuration digests, among images,
	// whose RAM workspace check failed lately, sorted.
	RAMUnsupportedImages(images []ci.Image) []string
	Inventory(ctx context.Context) (Inventory, error)
	Health(ctx context.Context) Health
	// ResolveImage is the configuration digest of the image the cache holds
	// under the job's image, or ImageMissing when it holds none (telling log when it
	// waits for a pull or a load). The lock that comes with the answer keeps
	// the cache from re-pointing the tag until Run has started the job, so
	// that the job runs the image of that digest. It ends when ctx does.
	ResolveImage(ctx context.Context, job *ci.JobDef, log chan<- []byte) (string, *ImageLock, error)
	// Run runs the job; output goes to log, and ctx ending stops it.
	Run(ctx context.Context, job *JobRun, log chan<- []byte) Outcome
	// Sweep removes leftovers of earlier runs of this runner.
	Sweep(ctx context.Context)
}

// TakeArtifacts replaces the checkout at Work with the contents of archive,
// what the job left at its artifacts' paths: a path it did not leave has no
// artifact. An archive of more than max bytes is refused.
func (j *JobRun) TakeArtifacts(archive string, max uint64, log chan<- []byte) {
	notes, err := host.MeasureFilesystem(func() ([]string, uint64, error) {
		if err := os.RemoveAll(j.Work); err != nil {
			return nil, 0, err
		}
		if err := os.Mkdir(j.Work, 0o777); err != nil {
			return nil, 0, err
		}
		return workspace.UnpackReturned(archive, max, j.Work)
	}, &j.Resources.Save)
	if err != nil {
		say(log, "artifacts: unpacking failed: "+err.Error())
		notes = nil
	}
	for _, note := range notes {
		say(log, "artifacts: "+note)
	}
}

// say sends text to log as a line of the runner.
func say(log chan<- []byte, text string) { log <- []byte("[guildbotics] " + text + "\n") }

// logPeakMemory tells log the job's peak memory, when one was sampled.
func logPeakMemory(log chan<- []byte, mib uint64) *uint64 {
	if mib == 0 {
		return nil
	}
	say(log, "peak memory: "+strconv.FormatUint(mib, 10)+" MiB")
	return &mib
}

// millis is the milliseconds since start, for the log.
func millis(now func() time.Time, start time.Time) string {
	return strconv.FormatInt(now().Sub(start).Milliseconds(), 10)
}
