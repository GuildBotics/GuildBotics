// Package native runs the CI jobs of the machine's own OS, each in a
// disposable environment of its own: on a Mac, a macOS virtual machine run by
// Tart, whose network Softnet restricts. Each repository builds and registers
// the images of its own jobs.
package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/host"
)

const (
	// maxVMs is how many macOS virtual machines macOS runs at once.
	maxVMs = 2
	// jobPrefix starts the name of a job's VM, and imagePrefix that of an
	// image's, followed by the 64 hexadecimal digits of its digest.
	jobPrefix   = "job-"
	imagePrefix = "image-"
	// shared is where macOS mounts the transfer directory, read-only.
	shared = "/Volumes/My Shared Files/io"
	// cacheFile is the cache entry in the transfer directory: an archive of
	// the cached paths.
	cacheFile = "cache.tar"
	// controlLimit, bootLimit and copyLimit are how long a Tart command, the
	// start of a VM, and each copy into or out of the work directory may take.
	controlLimit = 2 * time.Minute
	bootLimit    = 5 * time.Minute
	copyLimit    = 10 * time.Minute
)

// Options are what a Tart runs jobs with. The programs are absolute paths.
type Options struct {
	// Home holds the images and VMs, apart from the user's own.
	Home string
	// UserHome is the home directory of the runner's user, where tart finds
	// the login keychain macOS needs to run a macOS VM.
	UserHome                  string
	Tart, Softnet, Caffeinate string
	// Privileged is whether the program at path runs as root, which Softnet
	// needs.
	Privileged func(path string) bool
	// Language is the language of what is told to the owner.
	Language string
	Log      *slog.Logger
}

// Tart runs each job in a macOS VM of its own.
type Tart struct {
	Options
	slots chan struct{}
}

// New is the Tart of o.
func New(o Options) *Tart { return &Tart{Options: o, slots: make(chan struct{}, maxVMs)} }

// TartHome is the TART_HOME of the images and VMs.
func (t *Tart) TartHome() string { return filepath.Join(t.Home, "tart") }

// environment is the whole environment of tart.
func (t *Tart) environment() []string {
	return []string{
		"HOME=" + t.UserHome, "PATH=" + filepath.Dir(t.Softnet) + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"TART_HOME=" + t.TartHome(), "TART_NO_AUTO_PRUNE=1",
	}
}

// control runs tart with args, a command that does not wait for a job, and
// returns what it printed.
func (t *Tart) control(ctx context.Context, args ...string) (string, error) {
	limited, cancel := context.WithTimeout(ctx, controlLimit)
	defer cancel()
	var stderr bytes.Buffer
	cmd := base.Command(limited, t.Tart, args, t.environment(), t.Home)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return string(out), explained("tart "+args[0], err, &stderr)
}

// explained is err of what with the text the process left.
func explained(what string, err error, text *bytes.Buffer) error {
	if err == nil {
		return nil
	}
	if said := strings.TrimSpace(text.String()); said != "" {
		return fmt.Errorf("%s: %w: %s", what, err, said)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// readImages returns the digests registered by the image builder.
func readImages(home string) (map[string]string, error) {
	images := map[string]string{}
	data, err := os.ReadFile(filepath.Join(home, "images.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return images, nil
	}
	if err == nil {
		err = base.DecodeJSON(data, &images)
	}
	return images, err
}

// registered are the registered images whose VM exists.
func (t *Tart) registered() ([]ci.Image, error) {
	recorded, err := readImages(t.Home)
	var images []ci.Image
	for _, reference := range slices.Sorted(maps.Keys(recorded)) {
		digest := recorded[reference]
		_, err := os.Stat(filepath.Join(t.TartHome(), "vms", imageVM(digest)))
		if err == nil && ci.ValidDigest(digest) {
			images = append(images, ci.Image{Reference: reference, OS: ci.MacOS, Architecture: ci.Architecture(), Digest: digest})
		}
	}
	return images, err
}

// usable are the images jobs can run on, and what is missing for a job to
// run at all.
func (t *Tart) usable() ([]ci.Image, error) {
	var problems []string
	missing := func(key string, params ...string) {
		problems = append(problems, base.T(t.Language, "cli.server.runner_macos_"+key, params...))
	}
	if info, err := os.Stat(t.Tart); err != nil || !info.Mode().IsRegular() {
		missing("tart", "path", t.Tart)
	}
	if info, err := os.Stat(t.Softnet); err != nil || !info.Mode().IsRegular() {
		missing("softnet", "path", t.Softnet)
	} else if !t.Privileged(t.Softnet) {
		missing("softnet_permission", "path", t.Softnet)
	}
	images, err := t.registered()
	if err != nil {
		missing("images_unreadable", "path", t.Home, "reason", err.Error())
	} else if len(images) == 0 {
		missing("no_image", "path", t.Home)
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, " "))
	}
	return images, nil
}

// imageVM is the name of the VM that is the image of digest.
func imageVM(digest string) string { return imagePrefix + strings.TrimPrefix(digest, "sha256:") }

// OS is macOS.
func (t *Tart) OS() string { return ci.MacOS }

func (t *Tart) Location() (string, string, string) { return "macOS VM", t.Home, t.TartHome() }

// Inventory is the images jobs can run on, or why none can.
func (t *Tart) Inventory() executor.Inventory {
	images, err := t.usable()
	if err != nil {
		return executor.Inventory{Detail: err.Error()}
	}
	return executor.Inventory{Images: images}
}

// ResolveImage is the digest of the image of job. It needs no lock: an
// image's VM is named after its digest, which Run starts from.
func (t *Tart) ResolveImage(job *ci.JobDef) (string, error) {
	runs := func(image ci.Image) bool { return image.Runs(job) }
	images, err := t.usable()
	if i := slices.IndexFunc(images, runs); i >= 0 {
		return images[i].Digest, nil
	}
	if err != nil {
		if registered, unread := t.registered(); unread != nil || slices.ContainsFunc(registered, runs) {
			return "", err
		}
	}
	return "", executor.ImageMissing(base.T(t.Language, "cli.server.runner_macos_image", "image", job.Image, "path", t.Home))
}

// Sweep removes the VMs earlier runs of this runner left.
func (t *Tart) Sweep(ctx context.Context) {
	if _, err := os.Stat(t.TartHome()); err != nil {
		return
	}
	names, err := t.control(ctx, "list", "--source", "local", "--quiet")
	if err != nil {
		t.Log.Warn("listing leftover macOS VMs failed: " + err.Error())
		return
	}
	for name := range strings.Lines(names) {
		if name = strings.TrimSpace(name); strings.HasPrefix(name, jobPrefix) {
			// Fails for a VM that no longer runs.
			_, _ = t.control(ctx, "stop", "--timeout", "1", name)
			t.remove(ctx, name)
		}
	}
}

func (t *Tart) remove(ctx context.Context, name string) {
	if _, err := t.control(ctx, "delete", name); err != nil {
		t.Log.Warn("removing the macOS VM " + name + " failed: " + err.Error())
	}
}

// network is the options of `tart run` for the network of a job. Softnet
// lets a VM reach public IPv4 addresses and the Mac, and nothing else. Only
// the Mac's DNS resolver stays reachable, as public names need it.
func network(public bool) []string {
	if !public {
		return []string{"--net-softnet-block=0.0.0.0/0,@host"}
	}
	return []string{
		"--net-softnet-block=@host",
		"--net-softnet-allow=out proto udp @host port 53,out proto tcp @host port 53",
	}
}

// machine is a running VM.
type machine struct {
	t    *Tart
	name string
	// ended is closed once the VM stopped; output is then what Tart said.
	ended  chan struct{}
	output bytes.Buffer
}

// start starts the VM name, which stops when ctx ends, and keeps the Mac
// from sleeping while the VM runs.
func (t *Tart) start(ctx context.Context, name string, job *executor.JobRun) (*machine, error) {
	m := &machine{t: t, name: name, ended: make(chan struct{})}
	args := append([]string{"run", "--no-graphics", "--no-audio", "--no-clipboard", "--no-usb-accessories",
		"--dir=io:" + job.IO + ":ro"}, network(job.Network)...)
	cmd := base.Command(ctx, t.Tart, append(args, name), t.environment(), t.Home)
	cmd.Stdout, cmd.Stderr = &m.output, &m.output
	// Tart stops the VM and Softnet on an interrupt.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		_ = cmd.Wait()
		close(m.ended)
	}()
	awake := base.Command(context.WithoutCancel(ctx), t.Caffeinate, []string{"-i", "-w", strconv.Itoa(cmd.Process.Pid)}, []string{}, t.Home)
	if err := awake.Start(); err != nil {
		t.Log.Warn("the Mac may sleep during the job: " + err.Error())
	} else {
		go func() { _ = awake.Wait() }()
	}
	return m, nil
}

// answers is whether the VM runs probe, which succeeds in it.
func (m *machine) answers(ctx context.Context, probe string) bool {
	limited, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return m.sh(limited, nil, probe, nil, nil) == nil
}

// sh runs script in the VM with env, its output going to stdout and stderr.
func (m *machine) sh(ctx context.Context, env map[string]string, script string, stdout, stderr io.Writer) error {
	args := []string{"exec", m.name, "/usr/bin/env"}
	for _, name := range slices.Sorted(maps.Keys(env)) {
		args = append(args, name+"="+env[name])
	}
	cmd := base.Command(ctx, m.t.Tart, append(args, "/bin/sh", "-c", script), m.t.environment(), m.t.Home)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}

// copy runs script, which copies into or out of the work directory, with
// its output going to out.
func (m *machine) copy(ctx context.Context, script string, out io.Writer) error {
	limited, cancel := context.WithTimeout(ctx, copyLimit)
	defer cancel()
	var stderr bytes.Buffer
	return explained("sh", m.sh(limited, nil, "set -e\n"+script, out, &stderr), &stderr)
}

// booted waits until the VM answers and has mounted the transfer directory.
func (m *machine) booted(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, bootLimit)
	defer cancel()
	for {
		if m.answers(limited, "test -f "+inShared(executor.Checkout)) {
			return nil
		}
		select {
		case <-m.ended:
			return explained("the macOS VM", errors.New("stopped by itself"), &m.output)
		case <-limited.Done():
			return errors.New("the macOS VM did not answer in time")
		case <-time.After(time.Second):
		}
	}
}

func inShared(name string) string { return "'" + shared + "/" + name + "'" }

// enter is the shell command that starts a script in the work directory,
// which is relative to the home directory of the image's user.
const enter = "cd \"$HOME/work\"\n"

// prepare makes the work directory from the checkout, over the cache entry
// when there is one: whether the entry is in it.
func (m *machine) prepare(ctx context.Context, cached bool, log chan<- []byte) (bool, error) {
	const fresh = "rm -rf \"$HOME/work\"\nmkdir \"$HOME/work\"\n" + enter
	checkout := "tar -xpf " + inShared(executor.Checkout) + "\n"
	if cached {
		// The checkout wins where both have a file.
		err := m.copy(ctx, fresh+"tar -xpf "+inShared(cacheFile)+"\n"+checkout, nil)
		if err == nil || ctx.Err() != nil {
			return err == nil, err
		}
		say(log, "the cache entry could not be unpacked ("+err.Error()+"); the job runs without it")
	}
	return false, m.copy(ctx, fresh+checkout, nil)
}

// pack writes an archive of those of paths the work directory has to the
// host file path, which is empty when it has none: its size. A failure
// leaves no file.
func (m *machine) pack(ctx context.Context, paths []string, path string, max uint64) (uint64, error) {
	file, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	out := &bounded{file: file, left: max}
	// Neither extended attributes nor the files macOS keeps them in.
	err = m.copy(ctx, enter+executor.PickPaths(paths)+
		"if [ $# -gt 0 ]; then COPYFILE_DISABLE=1 tar --no-xattrs -cf - \"$@\"; fi\n", out)
	err = errors.Join(err, file.Sync(), file.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return max - out.left, err
}

// bounded is a file that takes no more than left bytes.
type bounded struct {
	file *os.File
	left uint64
}

func (b *bounded) Write(p []byte) (int, error) {
	if uint64(len(p)) > b.left {
		return 0, errors.New("the job left more than its work quota")
	}
	n, err := b.file.Write(p)
	b.left -= uint64(n)
	return n, err
}

// output sends a job's output to its log.
type output chan<- []byte

func (o output) Write(p []byte) (int, error) {
	o <- bytes.Clone(p)
	return len(p), nil
}

// say sends text to log as a line of the runner.
func say(log chan<- []byte, text string) { log <- []byte("[guildbotics] " + text + "\n") }

// Run runs the job in a clone of its image: the checkout and the cache go in
// through a read-only directory, and the artifacts and the cache come out as
// archives, before the clone is deleted.
func (t *Tart) Run(ctx context.Context, job *executor.JobRun, log chan<- []byte) executor.Outcome {
	select {
	case t.slots <- struct{}{}:
	default:
		say(log, fmt.Sprintf("waiting for another macOS VM to end (macOS runs %d at once)", maxVMs))
		select {
		case t.slots <- struct{}{}:
		case <-ctx.Done():
			return executor.Outcome{Kind: executor.Cancelled}
		}
	}
	defer func() { <-t.slots }()
	failed := func(what string, err error) executor.Outcome {
		if ctx.Err() != nil {
			return executor.Outcome{Kind: executor.Cancelled}
		}
		return executor.FailedToStart(what + " failed: " + err.Error())
	}
	// Removing the VM and collecting from it outlive a stop.
	lasting := context.WithoutCancel(ctx)
	started := time.Now()
	name := jobPrefix + strings.ToLower(job.AttemptID)
	defer t.remove(lasting, name)
	if _, err := t.control(ctx, "clone", imageVM(job.ImageDigest), name); err != nil {
		return failed("Cloning the image", err)
	}
	if _, err := t.control(ctx, "set", name, "--cpu", strconv.FormatUint(uint64(job.CPUs), 10),
		"--memory", strconv.FormatUint(job.MemoryMiB, 10)); err != nil {
		return failed("Setting the macOS VM's CPUs and memory", err)
	}
	var cachedPaths []string
	if job.Job.Cache != nil {
		cachedPaths = job.Job.Cache.Paths
	}
	linked, isLinked := job.Tree.LinkOn(cachedPaths)
	if isLinked {
		say(log, "the cached path "+linked+" goes through a symbolic link of the commit; the job runs without the cache")
	}
	cached := job.CacheBase != "" && !isLinked
	if cached {
		if err := os.Link(job.CacheBase, filepath.Join(job.IO, cacheFile)); err != nil {
			return failed("Handing over the cache", err)
		}
	}
	running, stop := context.WithCancel(lasting)
	m, err := t.start(running, name, job)
	if err != nil {
		stop()
		return failed("Starting the macOS VM", err)
	}
	defer func() {
		stop()
		<-m.ended
	}()
	var fromCache bool
	err = host.ObserveHost(func() error {
		if err := m.booted(ctx); err != nil {
			return err
		}
		fromCache, err = m.prepare(ctx, cached, log)
		return err
	}, &job.Resources.Restore)
	if err != nil {
		return failed("Starting the macOS VM", err)
	}
	say(log, fmt.Sprintf("macOS VM prepared in %d ms", time.Since(started).Milliseconds()))
	outcome := host.ObserveHost(func() executor.Outcome {
		return m.commands(ctx, job, started, log)
	}, &job.Resources.Commands)
	collecting := time.Now()
	maxBytes := job.WorkQuotaMiB << 20
	var artifacts []string
	if outcome.Kind == executor.Exited || outcome.Kind == executor.TimedOut {
		for _, artifact := range job.Job.Artifacts {
			artifacts = append(artifacts, artifact.Paths...)
		}
	}
	if len(artifacts) > 0 {
		archive := filepath.Join(job.IO, executor.Artifacts)
		_, err := m.pack(ctx, artifacts, archive, maxBytes)
		if ctx.Err() != nil {
			outcome = executor.Outcome{Kind: executor.Cancelled}
		} else if err != nil {
			say(log, "packing the artifacts failed: "+err.Error())
		}
		job.TakeArtifacts(archive, maxBytes, log)
	}
	if job.SaveCache && len(cachedPaths) > 0 && !isLinked && outcome == executor.ExitedWith(0) {
		if job.ExactCache && fromCache {
			say(log, "cache save skipped: the job used the exact key")
		} else if size, err := m.pack(ctx, cachedPaths, job.CacheDisk, maxBytes); err != nil {
			say(log, "cache save skipped: "+err.Error())
		} else if size > 0 {
			job.KeptData = &size
		}
	}
	say(log, fmt.Sprintf("artifacts and cache collected in %d ms", time.Since(collecting).Milliseconds()))
	return outcome
}

// exitError is a process that ended with an exit code.
type exitError interface {
	error
	ExitCode() int
}

// commands runs the job's commands until its time limit, which counts from
// started.
func (m *machine) commands(ctx context.Context, job *executor.JobRun, started time.Time, log chan<- []byte) executor.Outcome {
	limited, cancel := context.WithDeadline(ctx, started.Add(time.Duration(job.TimeoutSecs)*time.Second))
	defer cancel()
	out := output(log)
	err := m.sh(limited, job.Env, enter+executor.JobScript(job.Job.Commands), out, out)
	if ctx.Err() != nil {
		return executor.Outcome{Kind: executor.Cancelled}
	}
	if limited.Err() != nil {
		return executor.Outcome{Kind: executor.TimedOut}
	}
	// tart fails with an exit code of its own when the VM is gone.
	if err != nil && !m.answers(ctx, "true") {
		return executor.FailedToStart("the macOS VM stopped during the job: " + err.Error())
	}
	if exit, ok := errors.AsType[exitError](err); ok {
		return executor.ExitedWith(exit.ExitCode())
	}
	if err != nil {
		return executor.FailedToStart(err.Error())
	}
	return executor.ExitedWith(0)
}
