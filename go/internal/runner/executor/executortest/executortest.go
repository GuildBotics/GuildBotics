// Package executortest stands in for the runner's executor in other
// packages' tests: an image cache that holds only what it is given
// (Double), and an executor that interprets a few words and never starts a
// microVM (Fake).
package executortest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
)

// Double is an image cache that holds Images, found by their exact
// reference, without the runtime (executor.Options.Images).
type Double struct{ Images []executor.ImageInfo }

var _ executor.Images = Double{}

// References are the references of the held images.
func (d Double) References(context.Context) ([]string, error) {
	references := make([]string, len(d.Images))
	for i, image := range d.Images {
		references[i] = image.Reference
	}
	return references, nil
}

// Inspect is the held image of reference, nil when none.
func (d Double) Inspect(_ context.Context, reference string) (*executor.ImageInfo, error) {
	for _, image := range d.Images {
		if image.Reference == reference {
			return &image, nil
		}
	}
	return nil, nil
}

// Ran is what a run of Fake got.
type Ran struct {
	Image        string
	CPUs         uint32
	MemoryMiB    uint64
	TimeoutSecs  uint64
	WorkQuotaMiB uint64
}

// Fake runs a job's commands as words: `echo ...` logs the rest, `write
// path content` writes a file of the work directory, `git ...` runs the
// host's Git there, isolated from the user's configuration, `print-env
// NAME` logs the job's variable, `exit N` ends with N, `wait` waits for a
// stop (or for Finish when Controlled), and any other word ends with 127.
// A job that saves its cache leaves "cached" as its cache image.
type Fake struct {
	Ready atomic.Bool
	// Controlled lets Finish end a waiting job.
	Controlled bool
	// SyncBlocked makes a synchronization wait for its end; SyncFailed
	// fails it.
	SyncBlocked atomic.Bool
	SyncFailed  atomic.Bool
	// HoldImages holds the image cache (as a pull or a load would): image
	// checks wait.
	HoldImages atomic.Bool
	// ChangeImageOnResolve moves the tags to new images at the next check.
	ChangeImageOnResolve atomic.Bool
	ChangedImage         atomic.Bool
	// Waiting counts the jobs that reached `wait`, after source fetching and
	// checkout; Stopped the waits that saw the stop.
	Waiting atomic.Int64
	Stopped atomic.Int64

	mu       sync.Mutex
	ran      []Ran
	finishes map[string]chan struct{}
}

var _ executor.Executor = (*Fake)(nil)

// NewFake is a ready Fake.
func NewFake() *Fake {
	f := &Fake{finishes: map[string]chan struct{}{}}
	f.Ready.Store(true)
	return f
}

// Ran is what every run got.
func (f *Fake) Ran() []Ran {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Ran(nil), f.ran...)
}

// Finish ends the controlled job of attempt id waiting at `wait`; false
// when it has not reached it.
func (f *Fake) Finish(id string) bool {
	f.mu.Lock()
	finish, ok := f.finishes[id]
	f.mu.Unlock()
	if ok {
		select {
		case finish <- struct{}{}:
		default:
		}
	}
	return ok
}

// DigestOf is the configuration digest the fake cache holds image as.
func DigestOf(image string) string {
	sum := sha256.Sum256([]byte(image))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (f *Fake) heldDigest(image string) string {
	if f.ChangedImage.Load() {
		return DigestOf("updated-" + image)
	}
	return DigestOf(image)
}

// Name is the executor's name.
func (f *Fake) Name() string { return "fake" }

// Machine is unknown.
func (f *Fake) Machine() *ci.Machine { return nil }

// RAMUnsupportedImages is none.
func (f *Fake) RAMUnsupportedImages([]ci.Image) []string { return nil }

// Inventory holds alpine.
func (f *Fake) Inventory(context.Context) (executor.Inventory, error) {
	return executor.Inventory{Images: []ci.Image{
		{Reference: "alpine", Architecture: ci.Architecture(), Digest: f.heldDigest("alpine")},
	}}, nil
}

// Synchronize does nothing, waits, or fails, as set.
func (f *Fake) Synchronize(ctx context.Context, _ func(context.Context, *executor.Microsandbox) error) error {
	if f.SyncBlocked.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	if f.SyncFailed.Load() {
		return errors.New("broken archive")
	}
	return nil
}

// Health is Ready.
func (f *Fake) Health(context.Context) executor.Health {
	if f.Ready.Load() {
		return executor.Health{Ready: true}
	}
	return executor.Health{Detail: "fake executor switched off"}
}

// ResolveImage is the digest the fake cache holds image as.
func (f *Fake) ResolveImage(ctx context.Context, image string, _ chan<- []byte) (string, *executor.ImageLock, error) {
	if f.HoldImages.Load() {
		<-ctx.Done()
		return "", nil, ctx.Err()
	}
	if f.ChangeImageOnResolve.Swap(false) {
		f.ChangedImage.Store(true)
	}
	return f.heldDigest(image), nil, nil
}

// Run interprets the job's commands.
func (f *Fake) Run(ctx context.Context, job *executor.JobRun, log chan<- []byte) executor.Outcome {
	f.mu.Lock()
	f.ran = append(f.ran, Ran{job.Job.Image, job.CPUs, job.MemoryMiB, job.TimeoutSecs, job.WorkQuotaMiB})
	f.mu.Unlock()
	for _, command := range job.Job.Commands {
		words := strings.Fields(command)
		switch {
		case len(words) > 0 && words[0] == "echo":
			log <- []byte(strings.Join(words[1:], " ") + "\n")
		case len(words) == 3 && words[0] == "write":
			path := filepath.Join(job.Work, words[1])
			must(os.MkdirAll(filepath.Dir(path), 0o777))
			must(os.WriteFile(path, []byte(words[2]), 0o666))
		case len(words) > 0 && words[0] == "git":
			log <- []byte(Git(job.Work, words[1:]...))
		case len(words) == 2 && words[0] == "print-env":
			value, ok := job.Env[words[1]]
			if !ok {
				value = "(unset)"
			}
			log <- []byte(words[1] + "=" + value + "\n")
		case len(words) == 2 && words[0] == "exit":
			code, err := strconv.Atoi(words[1])
			must(err)
			return executor.ExitedWith(code)
		case len(words) == 1 && words[0] == "wait":
			return f.wait(ctx, job.AttemptID)
		default:
			return executor.ExitedWith(127)
		}
	}
	// The image of /work the collecting microVM left for the cache.
	if job.SaveCache && job.Job.Cache != nil {
		must(os.WriteFile(job.CacheDisk, []byte("cached"), 0o666))
		job.KeptData = new(uint64(6))
	}
	return executor.ExitedWith(0)
}

func (f *Fake) wait(ctx context.Context, id string) executor.Outcome {
	f.Waiting.Add(1)
	finish := make(chan struct{}, 1)
	if f.Controlled {
		f.mu.Lock()
		f.finishes[id] = finish
		f.mu.Unlock()
	}
	select {
	case <-ctx.Done():
		f.Stopped.Add(1)
		return executor.Outcome{Kind: executor.Cancelled}
	case <-finish:
		if ctx.Err() != nil {
			f.Stopped.Add(1)
			return executor.Outcome{Kind: executor.Cancelled}
		}
		return executor.ExitedWith(0)
	}
}

// Sweep does nothing.
func (f *Fake) Sweep(context.Context) {}

// Git runs the host's Git in dir, isolated from the user's configuration
// and credentials, and returns its output; it panics when Git fails.
func Git(dir string, args ...string) string {
	home := filepath.Join(dir, "..", "git-home")
	must(os.MkdirAll(home, 0o777))
	global := filepath.Join(home, "gitconfig")
	must(os.WriteFile(global, nil, 0o666))
	git, err := exec.LookPath("git")
	must(err)
	cmd := exec.Command(git, append([]string{"-c", "credential.helper=", "-c", "core.askPass="}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + filepath.Dir(git), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + global,
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/usr/bin/false",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		panic(fmt.Sprintf("git %q: %v: %s", args, err, stderr.String()))
	}
	return string(out)
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
