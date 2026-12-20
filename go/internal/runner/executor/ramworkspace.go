package executor

import (
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/workspace"
)

const (
	// returnMount is where the RAM workspace's job microVM returns what it
	// collected.
	returnMount = "/.branvil-ram-return"
	// probed and cacheProbed are the marks the preparing microVM leaves when
	// the image has the RAM workspace tools, and when it can also loop-mount
	// an ext4 image to save the cache.
	probed      = "ram-workspace.probed"
	cacheProbed = "ram-cache.probed"
	// cacheImage is the cache disk the host links into the return mount.
	cacheImage = "cache.raw"
)

// supervisor runs a job's commands over a RAM workspace in the guest.
//
//go:embed ram_workspace.py
var supervisor string

// vmTimeoutSecs is the time limit of the job's microVM: its commands', then
// the time collecting the cache may take in it, and a minute to spare.
func vmTimeoutSecs(commands uint64, ram *ramWorkspace) uint64 {
	var collection uint64
	if ram != nil && ram.cache {
		collection = helperSecs
	}
	return commands + collection + 60
}

// flushTime is how long a job at its deadline may flush, if at all: a
// completed command has the same cache collection budget as a disk job;
// one still running only gets the usual flush window.
func flushTime(ram *ramWorkspace, hasArtifacts bool) (time.Duration, bool) {
	if ram != nil && ram.cache {
		if code := ram.exitCode(); code != nil && *code == 0 {
			return helperSecs * time.Second, true
		}
		return timeoutFlush, true
	}
	return timeoutFlush, hasArtifacts
}

// cancelledOutcome is the end of a job stopped on request: stopping
// cache-only collection preserves a successful command outcome.
func cancelledOutcome(ram *ramWorkspace, hasArtifacts bool) Outcome {
	if !hasArtifacts && ram != nil && ram.cache {
		if code := ram.exitCode(); code != nil && *code == 0 {
			return ExitedWith(0)
		}
	}
	return Outcome{Kind: Cancelled}
}

// probe adds to the preparation script, which runs on the same image and
// guest kernel as the job, the checks of the RAM workspace's tools, and of
// saving the cache when saveCache.
func probe(script string, saveCache bool) string {
	id := strconv.FormatUint(uint64(ci.JobUserID), 10)
	script += "if command -v mount >/dev/null && command -v umount >/dev/null && " +
		"python3 -I -S -c 'import ctypes, sys, tarfile; assert sys.version_info >= (3, 8)' >/dev/null 2>&1 && " +
		"unshare --pid --fork --kill-child --mount-proc setpriv --no-new-privs " +
		"--pdeathsig=keep --reuid=" + id + " --regid=" + id + " --clear-groups /bin/true >/dev/null 2>&1; then\n  " +
		": >" + IOMount + "/" + probed + "\n"
	if saveCache {
		script += "  if python3 -I -S -c " + shellQuote(supervisor) + " --probe-cache >/dev/null 2>&1; then\n    " +
			": >" + IOMount + "/" + cacheProbed + "\n  fi\n"
	}
	return script + "fi\nsync\n"
}

// takeProbe is whether the preparation found the RAM workspace tools.
func takeProbe(job *JobRun) bool { return os.Remove(filepath.Join(job.IO, probed)) == nil }

// ramWorkspace is a job's RAM workspace.
type ramWorkspace struct {
	config   *ci.RAMWorkspace
	returned string
	quotaMiB uint64
	cache    bool
}

// selectRAM is the RAM workspace of job, or why it runs on disk.
func selectRAM(config *ci.RAMWorkspace, job *JobRun, quotaMiB uint64, cache, tools bool, machine func() *ci.Machine) (*ramWorkspace, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if !tools {
		return nil, errors.New("the guest image or kernel lacks the RAM workspace tools")
	}
	loopSupported := os.Remove(filepath.Join(job.IO, cacheProbed)) == nil
	if cache && !loopSupported {
		return nil, errors.New("the guest ext4 loop-mount probe failed (requires mkfs.ext4 and mount -o loop)")
	}
	if job.RAMLimits == nil {
		return nil, errors.New("runner memory is unknown")
	}
	capacity := machine()
	if capacity == nil {
		return nil, errors.New("runner memory is unknown")
	}
	limits := *job.RAMLimits
	if !config.MemoryAllows(job.Job.TmpfsMiB, job.MemoryMiB, limits, capacity) {
		return nil, fmt.Errorf("insufficient memory (VM %d MiB, available %d MiB, %d slots, %d%% reserve)",
			job.MemoryMiB, capacity.AvailableMemoryMiB, limits.MaxJobs, limits.MemoryReservePercent)
	}
	returned := filepath.Join(job.IO, "ram-return")
	if err := os.Mkdir(returned, 0o777); err != nil {
		return nil, fmt.Errorf("creating artifact return mount: %w", err)
	}
	// The late raw image is sparse but the return mount can account for its
	// full length. Keep room for artifacts and control files.
	if cache {
		quotaMiB *= 2
	}
	return &ramWorkspace{config: config, returned: returned, quotaMiB: quotaMiB, cache: cache}, nil
}

func (r *ramWorkspace) savingCache() bool { return r.cache && !r.usedDisk() }

// runWithCache runs run and, once the guest asks for the cache disk after
// its commands succeeded, creates it with create. Once provisioning starts
// it finishes even if the microVM stops: an interrupted volume create may
// leave an image the runtime cannot list.
func (r *ramWorkspace) runWithCache(run func() Outcome, create func() *jobDisk) (Outcome, error) {
	done := make(chan Outcome, 1)
	go func() { done <- run() }()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case outcome := <-done:
			return outcome, nil
		default:
		}
		if r.marked("cache.requested") && r.succeeded() {
			break
		}
		select {
		case outcome := <-done:
			return outcome, nil
		case <-poll.C:
		}
	}
	err := r.provideCache(create)
	return <-done, err
}

func (r *ramWorkspace) succeeded() bool {
	code := r.exitCode()
	return code != nil && *code == 0
}

// provideCache links the cache disk create makes into the return mount, or
// tells the guest there is none.
func (r *ramWorkspace) provideCache(create func() *jobDisk) error {
	err := errors.New("creating the cache volume failed")
	if disk := create(); disk != nil {
		err = os.Link(disk.path, filepath.Join(r.returned, cacheImage))
	}
	if err != nil {
		_ = os.WriteFile(filepath.Join(r.returned, "cache.unavailable"), nil, 0o666)
	}
	return err
}

// script runs the job's commands under the supervisor.
func (r *ramWorkspace) script(job *ci.JobDef) string {
	paths := make([]string, len(r.config.Paths))
	for i, p := range r.config.Paths {
		paths[i] = strings.TrimRight(p, "/")
	}
	artifacts := []string{}
	for _, a := range job.Artifacts {
		for _, p := range a.Paths {
			artifacts = append(artifacts, strings.TrimRight(p, "/"))
		}
	}
	var keep *string
	if job.Cache != nil && r.cache {
		keep = new(keepScript(cacheMount, returnMount+"/cache-result", job.Cache.Paths))
	}
	args, err := json.Marshal([]any{r.config.MaxMiB, paths, artifacts, ci.JobUserID, keep})
	if err != nil {
		panic("serializing the RAM workspace configuration: " + err.Error())
	}
	return "exec python3 -I -S -c " + shellQuote(supervisor) + " " + shellQuote(string(args)) + " " +
		shellQuote(JobScript(job.Commands))
}

func (r *ramWorkspace) usedDisk() bool { return r.marked("disk") }

func (r *ramWorkspace) active() bool { return r.marked("pid") }

func (r *ramWorkspace) marked(name string) bool {
	info, err := os.Lstat(filepath.Join(r.returned, name))
	return err == nil && info.Mode().IsRegular()
}

// exitCode is the exit code of the job's commands, once the guest wrote it.
func (r *ramWorkspace) exitCode() *int {
	if r == nil {
		return nil
	}
	file, err := workspace.OpenReturned(filepath.Join(r.returned, "exit"), 8)
	if err != nil || file == nil {
		return nil
	}
	defer file.Close()
	text, err := io.ReadAll(file)
	if err != nil {
		return nil
	}
	code, err := strconv.ParseInt(string(text), 10, 32)
	if err != nil {
		return nil
	}
	return new(int(code))
}

// flushScript ends the supervisor's commands and waits for it to finish
// collecting, or flushes when there is no supervisor.
func flushScript() string {
	return "set -e\ncd " + returnMount + " || exec sync\n[ -f pid ] || exec sync\n[ -f finished ] && exit 0\n" +
		"[ -f exit ] || kill -USR1 \"$(cat pid)\" || [ -f finished ]\n" +
		"while [ ! -f finished ]; do sleep 0.2; done\n"
}

// All upper directories share one tmpfs, even for multiple overlay paths.
func (r *ramWorkspace) usage() *ci.SpaceUsage {
	file, err := workspace.OpenReturned(filepath.Join(r.returned, "usage"), 42)
	if err != nil || file == nil {
		return nil
	}
	defer file.Close()
	var usage ci.SpaceUsage
	if _, err := fmt.Fscan(file, &usage.Peak, &usage.Limit); err != nil || usage.Limit == 0 || usage.Peak > usage.Limit {
		return nil
	}
	return &usage
}
