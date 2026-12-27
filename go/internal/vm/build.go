package vm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// BuildStep is one script a snapshot is built with.
type BuildStep struct {
	Label  string `json:"label"`
	Script string `json:"script"`
	// Limit is how long the step may take, 0 for as long as the build.
	Limit time.Duration `json:"-"`
}

// Build is a snapshot to build in a microVM of its own: its steps run in
// order on Image, then the stopped microVM is captured into Dir.
type Build struct {
	// Dir is the directory of snapshots it is captured into, whose build
	// lock the caller holds.
	Dir   string
	Steps []BuildStep
	// Name is the snapshot's name, given the configuration digest of the
	// image it is built on, or "" when that image is pulled.
	Name  func(held string) string
	Image string
	// Digest is the configuration digest Image must have; "" takes any.
	Digest string
	// Pull pulls Image when this device does not hold it; otherwise only an
	// image this device holds is built on.
	Pull        bool
	MemoryMiB   uint32
	CPUs        uint8
	Nameservers []string
	// Home is the guest's home directory the steps run in.
	Home string
	// Output takes each step's label as it starts, then what it prints.
	Output func(text string)
	Log    *slog.Logger
}

// BuildSnapshot builds b's snapshot in a microVM of its own and returns
// where it is. Once ctx is done, the build stops; a microVM that boots
// later is removed.
func (r *Runtime) BuildSnapshot(ctx context.Context, b Build) (string, error) {
	prefix, err := buildPrefix(b.Dir)
	if err == nil {
		err = reclaimBuilds(ctx, prefix, r.builds())
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", failure("build_failed", err)
	}
	booting := r.machine(buildName(prefix), b.Log)
	booting.stop = booting.remove
	m, err := r.bootHoldingImages(ctx, booting, func(ctx context.Context) error {
		// The microVM boots only on an image this device holds.
		held, err := msb.Image.Inspect(ctx, b.Image)
		if b.Pull && msb.IsKind(err, msb.ErrImageNotFound) {
			if err := r.PullImageHeld(ctx, b.Image); err != nil {
				return err
			}
			held, err = msb.Image.Inspect(ctx, b.Image)
		}
		if err != nil {
			return err
		}
		if b.Digest != "" && (held.Architecture() != runtime.GOARCH || held.Config == nil || held.Config.Digest != b.Digest) {
			return failure("build_image_changed", nil, "reference", b.Image)
		}
		options := buildOptions(b)
		if snapshotLayout == "flat" {
			size, err := r.flatSize(held)
			if err != nil {
				return err
			}
			options = append(options, msb.WithRootDisk(msb.RootDisk.Flat(msb.RootDiskFlatOptions{SizeMiB: size})))
		}
		sandbox, err := msb.CreateSandbox(ctx, booting.name, options...)
		if canonical, missing := missingFlat(err); missing {
			sandbox, err = r.materializeFlat(ctx, booting.name, canonical, held, options)
		}
		if err != nil {
			booting.removeFailedSandbox = !msb.IsKind(err, msb.ErrSandboxAlreadyExists)
			return err
		}
		booting.sandbox = sandbox
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", failure("build_start_failed", err,
			"memory_mib", strconv.FormatUint(uint64(b.MemoryMiB), 10), "cpus", strconv.Itoa(int(b.CPUs)))
	}
	defer m.Close()
	name, err := m.builtName(ctx, b)
	if err != nil {
		return "", failure("build_failed", err)
	}
	path, err := runRecipe(ctx, b.Steps, b.Output, func(ctx context.Context, script string) (int, error) {
		return m.RunScript(ctx, script, b.Home, b.Output)
	}, func() error {
		return m.sandbox.StopWithTimeout(ctx, stopTimeout)
	}, func() (string, error) {
		return captureSnapshot(ctx, m.log, b.Dir, name, m.name)
	})
	if _, read := errors.AsType[*Failure](err); err != nil && !read && ctx.Err() == nil {
		err = failure("build_failed", err)
	}
	return path, err
}

// buildOptions are what b's microVM is created with, on a held image only:
// an image b pulls is pulled before.
func buildOptions(b Build) []msb.SandboxOption {
	return []msb.SandboxOption{
		msb.WithReplace(), msb.WithImage(b.Image), msb.WithPullPolicy(msb.PullPolicyNever),
		msb.WithMemory(b.MemoryMiB), msb.WithCPUs(b.CPUs), msb.WithWorkdir("/"),
		msb.WithNetwork(Network{Unrestricted: true, Nameservers: b.Nameservers}.config()),
	}
}

// buildPrefix starts the names of the microVMs that build in dir, as dir
// is spelled once its links are resolved: the next build there reclaims
// what a crashed one left.
func buildPrefix(dir string) (string, error) {
	dir, err := base.Canonicalize(dir)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(dir))
	return "guildbotics-build-" + hex.EncodeToString(digest[:])[:16] + "-", nil
}

// buildName is a new generation of the microVMs that prefix starts: a
// cleanup that outlives its build never addresses a replacement.
func buildName(prefix string) string { return prefix + randomHex(16) }

// ownBuild is whether name is a microVM, or its disk, of a build that
// prefix starts: a generation of 32 lowercase hex digits follows it.
func ownBuild(prefix, name string) bool {
	generation, ok := strings.CutPrefix(name, prefix)
	generation = strings.TrimSuffix(generation, "-0")
	return ok && len(generation) == 32 && strings.Trim(generation, "0123456789abcdef") == ""
}

// buildObjects are the runtime's microVMs, a page at a time, and its
// volumes, with their removal.
type buildObjects struct {
	page         func(ctx context.Context, cursor string) (names []string, next string, err error)
	removeVM     func(ctx context.Context, name string) error
	volumes      func(ctx context.Context) ([]string, error)
	removeVolume func(ctx context.Context, name string) error
}

// builds are the microVMs and volumes of r.
func (r *Runtime) builds() buildObjects {
	return buildObjects{
		page: func(ctx context.Context, cursor string) ([]string, string, error) {
			var options []msb.SandboxListOption
			if cursor != "" {
				options = append(options, msb.WithListCursor(cursor))
			}
			page, err := msb.ListSandboxesWith(ctx, options...)
			if err != nil {
				return nil, "", err
			}
			names := make([]string, len(page.Sandboxes))
			for i, handle := range page.Sandboxes {
				names[i] = handle.Name()
			}
			next := ""
			if page.NextCursor != nil {
				next = *page.NextCursor
			}
			return names, next, nil
		},
		removeVM: func(ctx context.Context, name string) error {
			handle, err := msb.GetSandbox(ctx, name)
			if err == nil {
				err = handle.Destroy(ctx)
			}
			return err
		},
		volumes: func(ctx context.Context) ([]string, error) {
			volumes, err := sdkVolumes.list(ctx)
			names := make([]string, len(volumes))
			for i, volume := range volumes {
				names[i] = volume.name
			}
			return names, err
		},
		removeVolume: func(ctx context.Context, name string) error {
			if err := msb.RemoveVolume(ctx, name); err != nil && !gone(err) {
				return err
			}
			// The name is never used again: its lock goes too.
			if err := removeVolumeLock(r.volumes(), name); err != nil && !gone(err) {
				return err
			}
			return nil
		},
	}
}

// reclaimBuilds removes the microVMs, on every page, and their disks that
// earlier builds that prefix starts left. The caller holds the build lock
// of their directory: none of them is still building.
func reclaimBuilds(ctx context.Context, prefix string, objects buildObjects) error {
	for cursor := ""; ; {
		names, next, err := objects.page(ctx, cursor)
		if err != nil {
			return err
		}
		for _, name := range names {
			if ownBuild(prefix, name) {
				if err := objects.removeVM(ctx, name); err != nil && !gone(err) {
					return err
				}
			}
		}
		if cursor = next; cursor == "" {
			break
		}
	}
	volumes, err := objects.volumes(ctx)
	if err != nil {
		return err
	}
	for _, name := range volumes {
		if ownBuild(prefix, name) {
			if err := objects.removeVolume(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// builtName is the name of the snapshot m builds: the image it booted on
// names it unless that image is pulled, and must be the one b declares.
func (m *Machine) builtName(ctx context.Context, b Build) (string, error) {
	handle, err := msb.GetSandbox(ctx, m.name)
	if err != nil {
		return "", err
	}
	var config struct {
		ManifestDigest string `json:"manifest_digest"`
	}
	if err := json.Unmarshal([]byte(handle.ConfigJSON()), &config); err != nil || config.ManifestDigest == "" {
		return "", failure("build_no_manifest", err)
	}
	handles, err := msb.Image.List(ctx)
	if err != nil {
		return "", err
	}
	var images []listedImage
	for _, handle := range handles {
		if handle.ManifestDigest() != "" {
			images = append(images, listedImage{handle.Reference(), handle.ManifestDigest()})
		}
	}
	name, err := builtName(b, config.ManifestDigest, images, func(reference string) (string, string, error) {
		detail, err := msb.Image.Inspect(ctx, reference)
		if err != nil {
			return "", "", err
		}
		digest := ""
		if detail.Config != nil {
			digest = detail.Config.Digest
		}
		return detail.ManifestDigest(), digest, nil
	})
	if err == nil && b.Digest != "" && name != b.Name(b.Digest) {
		err = failure("build_not_declared", nil, "reference", b.Image)
	}
	return name, err
}

// listedImage is an image the runtime lists: its reference and manifest.
type listedImage struct{ reference, manifest string }

// builtName is the name of b's snapshot built on the image whose manifest
// is manifest: by the configuration digest of an image that the runtime
// holds at that manifest, read back by inspect, unless b pulls its image.
func builtName(b Build, manifest string, images []listedImage,
	inspect func(reference string) (manifest, digest string, err error)) (string, error) {
	held := ""
	for _, image := range images {
		if image.manifest != manifest {
			continue
		}
		inspected, digest, err := inspect(image.reference)
		if err != nil {
			return "", err
		}
		if inspected == manifest {
			held = digest
		}
		if held != "" {
			break
		}
	}
	if b.Pull {
		return b.Name(""), nil
	}
	if held == "" {
		return "", failure("build_image_unknown", nil, "reference", b.Image)
	}
	return b.Name(held), nil
}

// RunScript runs script in m as a build's steps run, in home, giving output
// what it prints, and returns its exit code.
func (m *Machine) RunScript(ctx context.Context, script, home string, output func(text string)) (int, error) {
	handle, err := m.sandbox.ExecStream(ctx, "sh", []string{"-ec", script},
		msb.WithExecEnv(map[string]string{"HOME": home, "DEBIAN_FRONTEND": "noninteractive"}))
	if err != nil {
		return 0, err
	}
	defer handle.Close()
	for {
		event, err := handle.Recv(ctx)
		if err != nil {
			return 0, err
		}
		switch event.Kind {
		case msb.ExecEventStdout, msb.ExecEventStderr:
			output(base.UTF8Lossy(event.Data))
		case msb.ExecEventExited:
			return event.ExitCode, nil
		case msb.ExecEventFailed:
			return 0, errors.New(event.Failure.Message)
		case msb.ExecEventDone:
			return -1, nil
		}
	}
}

// runRecipe turns the guest to IPv4 only, as the commands' microVMs are,
// runs steps in order, telling output each one's label, then stops the
// microVM and saves it: only once every step and the stop succeeded.
func runRecipe(ctx context.Context, steps []BuildStep, output func(string), run func(ctx context.Context, script string) (int, error),
	stop func() error, save func() (string, error)) (string, error) {
	code, err := run(ctx, "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6")
	if err == nil && code != 0 {
		err = failure("exit_code", nil, "code", strconv.Itoa(code))
	}
	if err != nil {
		return "", failure("ipv4_only_failed", err)
	}
	for _, step := range steps {
		output("[" + step.Label + "]")
		code, late, err := runStep(ctx, step, run)
		var failed *Failure
		switch {
		case late:
			failed = failure("build_step_timeout", nil, "step", step.Label, "minutes", strconv.Itoa(int(step.Limit.Minutes())))
		case err != nil:
			return "", err
		case code != 0:
			failed = failure("build_step_failed", nil, "step", step.Label, "code", strconv.Itoa(code))
		default:
			continue
		}
		failed.Step = step.Label
		return "", failed
	}
	if err := stop(); err != nil {
		return "", err
	}
	return save()
}

// runStep runs step with run, and tells whether it outlasted its own limit.
func runStep(ctx context.Context, step BuildStep, run func(context.Context, string) (int, error)) (code int, late bool, err error) {
	limited, stop := ctx, context.CancelFunc(func() {})
	if step.Limit > 0 {
		limited, stop = context.WithTimeout(ctx, step.Limit)
	}
	defer stop()
	code, err = run(limited, step.Script)
	return code, err != nil && limited.Err() != nil && ctx.Err() == nil, err
}
