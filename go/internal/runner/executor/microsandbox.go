package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/host"
	"guildbotics/go/internal/vm"
)

// Images is the image cache of a runtime home as jobs name its images: the
// runtime's own, or a stand-in in other packages' tests
// (executortest.Double).
type Images interface {
	// References are the references the cache holds images under.
	References(ctx context.Context) ([]string, error)
	// Inspect is the image the cache holds as reference, nil when none.
	Inspect(ctx context.Context, reference string) (*ImageInfo, error)
}

// Options are what a Microsandbox runs jobs with.
type Options struct {
	// Home is the runtime home; Runtime is the runtime opened there, nil
	// when it could not be, for RuntimeError.
	Home         string
	Runtime      *vm.Runtime
	RuntimeError error
	// Runner is the label value that marks this runner's microVMs, and part
	// of its volumes' names.
	Runner string
	// Snapshots is the directory of member snapshots whose images Collect
	// keeps.
	Snapshots []string
	// Git is the git the runner checks the source out with, an absolute
	// path ("" when none was found), and GitEnv its environment
	// (runner.GitEnv).
	Git    string
	GitEnv []string
	// Images stands in for the runtime's image cache; nil is the runtime's.
	Images Images
	Log    *slog.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Microsandbox runs each job in a microVM of its own.
type Microsandbox struct {
	boot         chan struct{}
	sample       func(func() []string) *ci.Machine
	home         string
	runtime      *vm.Runtime
	runtimeError error
	snapshots    []string
	runner       string
	git          string
	gitEnv       []string
	images       Images
	log          *slog.Logger
	now          func() time.Time

	health struct {
		sync.Mutex
		at     time.Time
		cached *Health
	}
	// started are the attempts whose microVMs run, on Windows.
	started struct {
		sync.Mutex
		ids map[string]bool
	}
	// ramUnsupported are the configuration digests of images whose RAM
	// workspace check failed, and when.
	ramUnsupported struct {
		sync.Mutex
		at map[string]time.Time
	}
}

var _ Executor = (*Microsandbox)(nil)

// NewMicrosandbox is the executor of o.
func NewMicrosandbox(o Options) *Microsandbox {
	m := &Microsandbox{
		boot: make(chan struct{}, 1), sample: host.SampleMachine,
		home: o.Home, runtime: o.Runtime, runtimeError: o.RuntimeError, snapshots: o.Snapshots,
		runner: o.Runner, git: o.Git, gitEnv: o.GitEnv, images: o.Images, log: o.Log, now: o.Now,
	}
	if m.images == nil {
		m.images = runtimeImages{m: m, requireOCI: true}
	}
	if m.log == nil {
		m.log = slog.Default()
	}
	if m.now == nil {
		m.now = time.Now
	}
	m.started.ids = map[string]bool{}
	m.ramUnsupported.at = map[string]time.Time{}
	return m
}

// Home is the runtime home.
func (m *Microsandbox) Home() string { return m.home }

// backend is the runtime, or why it cannot start.
func (m *Microsandbox) backend() (*vm.Runtime, error) {
	if m.runtime != nil {
		return m.runtime, nil
	}
	cause := m.runtimeError
	if cause == nil {
		cause = errors.New("it was not opened")
	}
	return nil, errors.New("The microVM runtime cannot start: " + cause.Error())
}

// runtimeProblem is why the runtime under home cannot run, "" when it
// can: its files are missing, or are of another version than this build's.
func runtimeProblem(home string) string {
	for _, file := range vm.RuntimeFiles(home) {
		if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
			return "The microVM runtime is missing under " + home + "."
		}
	}
	placed, _, _ := base.ReadIfPresent(filepath.Join(home, "version"))
	if version := strings.TrimSpace(string(placed)); version != vm.Version() {
		return "The microVM runtime under " + home + " is version " + strconv.Quote(version) + ", expected " + vm.Version() + "."
	}
	return ""
}

// RuntimeBinary is the runtime's installed executable, shown in CI settings.
func (m *Microsandbox) RuntimeBinary() (string, error) {
	if problem := runtimeProblem(m.home); problem != "" {
		return "", errors.New(problem)
	}
	return vm.RuntimeFiles(m.home)[0], nil
}

// Inspect is the cached image reference, nil when the cache has none.
func (m *Microsandbox) Inspect(ctx context.Context, reference string) (*ImageInfo, error) {
	return m.images.Inspect(ctx, reference)
}

// Images are the images of the cache a job can name by tag.
func (m *Microsandbox) Images(ctx context.Context) ([]ImageInfo, error) {
	references, err := m.images.References(ctx)
	if err != nil {
		return nil, err
	}
	var images []ImageInfo
	for _, reference := range references {
		if vm.DigestReference(reference) {
			continue
		}
		image, err := m.Inspect(ctx, reference)
		if vm.ImageNeedsReload(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if image != nil {
			images = append(images, *image)
		}
	}
	return images, nil
}

// Collect removes the runner's images no snapshot of its members, no tag
// and no microVM uses.
func (m *Microsandbox) Collect(ctx context.Context) {
	if m.snapshots == nil {
		return
	}
	r, err := m.backend()
	if err == nil {
		err = r.SweepImages(ctx, m.snapshots)
	}
	if err != nil {
		m.log.Warn("collecting unused runner images failed: " + err.Error())
	}
}

// lockPoll is how often a wait for the image lock tries it again.
const lockPoll = 200 * time.Millisecond

// LockImages locks the image cache. The lock is a file of the runtime home
// (vm.ImageLock), so that it holds across the processes sharing the cache
// (the service, its runner, `guildbotics runner pull`). Pulls and loads
// hold it exclusively; a job holds it shared from checking its image until
// its microVM has started. Waiting polls (waiting, if set, is called once
// when it starts), so that it ends with ctx: a cancelled job or a stopping
// service leaves nothing waiting on the lock.
func (m *Microsandbox) LockImages(ctx context.Context, exclusive bool, waiting func()) (*ImageLock, error) {
	fail := func(err error) error { return fmt.Errorf("cannot lock the image cache: %w", err) }
	if err := os.MkdirAll(m.home, 0o700); err != nil {
		return nil, fail(err)
	}
	file, err := os.OpenFile(filepath.Join(m.home, vm.ImageLock), os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fail(err)
	}
	for {
		lock, err := base.TryLockWholeFile(file, !exclusive)
		if err != nil {
			file.Close()
			return nil, fail(err)
		}
		if lock != nil {
			return &ImageLock{lock: lock}, nil
		}
		if waiting != nil {
			waiting()
			waiting = nil
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// transfer runs move, a pull or a load, for ImageTransfer at most; what
// timed out says it was what.
func transfer(ctx context.Context, what string, move func(context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, ImageTransfer)
	defer cancel()
	err := move(limited)
	if err != nil && ctx.Err() == nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
		return errors.New(what + " timed out")
	}
	return err
}

// Pull pulls a tag; the caller holds the exclusive image lock.
func (m *Microsandbox) Pull(ctx context.Context, reference string) error {
	r, err := m.backend()
	if err != nil {
		return err
	}
	return transfer(ctx, "pulling "+reference, func(ctx context.Context) error {
		return r.PullImageHeld(ctx, reference)
	})
}

// Load loads a docker save or OCI archive, under the exclusive image lock,
// and returns the references it loaded.
func (m *Microsandbox) Load(ctx context.Context, archive string) ([]string, error) {
	loaded, err := m.load(ctx, archive, nil)
	references := make([]string, len(loaded))
	for i, image := range loaded {
		references[i] = image.Reference
	}
	return references, err
}

// LoadAs loads one configuration under exactly the tag reference, under
// the exclusive image lock.
func (m *Microsandbox) LoadAs(ctx context.Context, archive, reference string) error {
	_, err := m.load(ctx, archive, []string{reference})
	return err
}

func (m *Microsandbox) load(ctx context.Context, archive string, tags []string) ([]vm.LoadedImage, error) {
	r, err := m.backend()
	if err != nil {
		return nil, err
	}
	var loaded []vm.LoadedImage
	err = transfer(ctx, "loading "+archive, func(ctx context.Context) error {
		loaded, err = r.LoadImageHeld(ctx, archive, tags)
		return err
	})
	return loaded, err
}

func sandboxName(id string) string { return "bv-job-" + strings.ToLower(id) }

// tmpVolume is the volume of a job's /tmp. Volumes carry no labels, so the
// name tells this runner's apart (Sweep).
func (m *Microsandbox) tmpVolume(id string) string { return "bv-tmp-" + m.runner + "-" + id }

// workVolume is the volume of a job's /work, named like its /tmp's.
func (m *Microsandbox) workVolume(id string) string { return "bv-work-" + m.runner + "-" + id }

func (m *Microsandbox) cacheVolume(id string) string { return "bv-cache-" + m.runner + "-" + id }

// fresh is the suffix of the volume of a new /work (freshVolume).
const fresh = "-new"

// freshVolume is the name of the new /work that replaces name when the
// cache entry is dropped.
func freshVolume(name string) string { return name + fresh }

// problem is why the executor cannot run jobs, "" when it can.
func (m *Microsandbox) problem(ctx context.Context) string {
	if problem := runtimeProblem(m.home); problem != "" {
		return problem
	}
	if runtime.GOOS == "linux" {
		kvm, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			cause := err
			if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
				cause = pathErr.Err
			}
			return "Cannot open /dev/kvm: " + cause.Error()
		}
		kvm.Close()
	}
	if !filepath.IsAbs(m.git) ||
		base.Command(ctx, m.git, []string{"--version"}, append([]string{}, m.gitEnv...), filepath.Dir(m.git)).Run() != nil {
		return "git is not on the runner's PATH (the runner checks the source out with it)"
	}
	if _, err := m.backend(); err != nil {
		return err.Error()
	}
	return ""
}

// Machine is the machine's capacity, with the attempts whose microVMs it
// already includes where the host reports commit memory.
func (m *Microsandbox) Machine() *ci.Machine {
	m.started.Lock()
	defer m.started.Unlock()
	return m.sample(func() []string {
		return slices.Sorted(maps.Keys(m.started.ids))
	})
}

// ramRetry is how long a failed RAM workspace check is remembered: a
// failed probe can be transient even when the image is unchanged.
const ramRetry = 300 * time.Second

// RAMUnsupportedImages are those of images whose RAM workspace check failed
// within ramRetry.
func (m *Microsandbox) RAMUnsupportedImages(images []ci.Image) []string {
	m.ramUnsupported.Lock()
	defer m.ramUnsupported.Unlock()
	for digest, tested := range m.ramUnsupported.at {
		listed := slices.ContainsFunc(images, func(image ci.Image) bool { return image.Digest == digest })
		if m.now().Sub(tested) > ramRetry || !listed {
			delete(m.ramUnsupported.at, digest)
		}
	}
	return slices.Sorted(maps.Keys(m.ramUnsupported.at))
}

// noteRAMTools remembers whether the image of digest had the RAM workspace
// tools.
func (m *Microsandbox) noteRAMTools(digest string, tools bool) {
	m.ramUnsupported.Lock()
	defer m.ramUnsupported.Unlock()
	if tools {
		delete(m.ramUnsupported.at, digest)
	} else {
		m.ramUnsupported.at[digest] = m.now()
	}
}

// Name is the executor's name.
func (m *Microsandbox) Name() string { return "microsandbox" }

// Inventory is what the cache holds that a job can name by tag.
func (m *Microsandbox) Inventory(ctx context.Context) (Inventory, error) {
	references, err := m.images.References(ctx)
	if err != nil {
		return Inventory{}, err
	}
	var inventory Inventory
	var failures []string
	for _, reference := range references {
		if vm.DigestReference(reference) {
			continue
		}
		switch image, err := m.Inspect(ctx, reference); {
		case err != nil:
			failures = append(failures, reference+": "+err.Error())
		case image == nil:
			failures = append(failures, "Cached image "+reference+" was removed")
		default:
			inventory.Images = append(inventory.Images, ci.Image{
				Reference: image.Reference, Digest: image.ConfigDigest, Architecture: ci.Architecture(),
			})
		}
	}
	if len(failures) > 0 {
		inventory.Detail = "Cannot inspect cached images: " + strings.Join(failures, "; ")
	}
	return inventory, nil
}

// Health is whether the executor can run jobs, checked again after five
// minutes when it could, and after 30 seconds when it could not.
func (m *Microsandbox) Health(ctx context.Context) Health {
	m.health.Lock()
	defer m.health.Unlock()
	if cached := m.health.cached; cached != nil {
		fresh := 30 * time.Second
		if cached.Ready {
			fresh = 300 * time.Second
		}
		if m.now().Sub(m.health.at) < fresh {
			return *cached
		}
	}
	problem := m.problem(ctx)
	h := Health{Ready: problem == "", Detail: problem}
	m.health.at, m.health.cached = m.now(), &h
	return h
}

// ResolveImage is the configuration digest of the image held as job's,
// with the shared image lock.
func (m *Microsandbox) ResolveImage(ctx context.Context, job *ci.JobDef, log chan<- []byte) (string, *ImageLock, error) {
	lock, err := m.LockImages(ctx, false, func() {
		select {
		case log <- []byte("[guildbotics] waiting for an image pull or load to finish\n"):
		default:
		}
	})
	if err != nil {
		return "", nil, err
	}
	held, err := m.Inspect(ctx, job.Image)
	switch {
	case err != nil:
	case held == nil:
		err = ImageMissing("")
	case !ci.ValidDigest(held.ConfigDigest):
		err = fmt.Errorf("msb image inspect reports '%s' as the configuration digest of %s, not sha256:<64 hex>",
			held.ConfigDigest, job.Image)
	}
	if err != nil {
		lock.Release()
		return "", nil, err
	}
	lock.digest = held.ConfigDigest
	return lock.digest, lock, nil
}

// Sweep removes the microVMs and volumes earlier runs of this runner left.
func (m *Microsandbox) Sweep(ctx context.Context) {
	if runtimeProblem(m.home) != "" {
		return
	}
	if err := m.sweepSandboxes(ctx); err != nil {
		m.log.Warn("removing leftover sandboxes failed: " + err.Error())
		return
	}
	m.removeVolumes(ctx, nil)
}

// runtimeImages is the runtime's image cache.
type runtimeImages struct {
	m          *Microsandbox
	requireOCI bool
}

// MemberImages checks the runtime cache for the disk layout used by members.
func (m *Microsandbox) MemberImages() Images {
	return runtimeImages{m: m, requireOCI: vm.SnapshotUsesOCI}
}

func (i runtimeImages) References(ctx context.Context) ([]string, error) {
	r, err := i.m.backend()
	if err != nil {
		return nil, err
	}
	return r.ImageReferences(ctx)
}

// Inspect is the image held as reference, or under another spelling of it
// (registry, repository, tag and digest alike).
func (i runtimeImages) Inspect(ctx context.Context, reference string) (*ImageInfo, error) {
	r, err := i.m.backend()
	if err != nil {
		return nil, err
	}
	detail, err := r.InspectImage(ctx, reference, i.requireOCI)
	if err == nil && detail == nil {
		references, err := r.ImageReferences(ctx)
		if err != nil {
			return nil, err
		}
		at := slices.IndexFunc(references, func(held string) bool { return ci.SameReference(reference, held) })
		if at < 0 {
			return nil, nil
		}
		detail, err = r.InspectImage(ctx, references[at], i.requireOCI)
		if err != nil || detail == nil {
			return nil, err
		}
	}
	if err != nil {
		return nil, err
	}
	if detail.ConfigDigest == "" {
		return nil, errors.New("Missing image configuration for " + reference)
	}
	info := &ImageInfo{
		Reference: detail.Reference, Architecture: detail.Architecture, Digest: detail.ManifestDigest,
		ConfigDigest: detail.ConfigDigest,
	}
	if detail.SizeBytes != nil && *detail.SizeBytes >= 0 {
		info.SizeBytes = uint64(*detail.SizeBytes)
	}
	if !detail.CreatedAt.IsZero() {
		info.CreatedAt = base.FormatRFC3339(detail.CreatedAt.UTC())
	}
	return info, nil
}
