package native

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
	"guildbotics/go/internal/runner/executor"
	"guildbotics/go/internal/runner/host"
)

// HyperV uses registered layers and a private scratch layer per attempt.
type HyperV struct {
	Home, Language string
	Runtime        Containers
}

// Containers is the boundary with HCS and the host network. Start either
// returns an isolated guest or undoes all the work of creating one.
type Containers interface {
	Check(digest string) error
	CheckNetwork() error
	Start(context.Context, ContainerSpec) (Guest, error)
	Sweep(context.Context)
}

type ContainerSpec struct {
	Digest    string
	CPUs      uint32
	MemoryMiB uint64
	Network   bool
}

// Guest streams archives through HCS. No host directory is mounted.
type Guest interface {
	Exec(context.Context, []string, map[string]string, io.Reader, io.Writer, io.Writer) (int, error)
	Close() error
}

func (h *HyperV) OS() string                         { return ci.Windows }
func (h *HyperV) Location() (string, string, string) { return "Windows Hyper-V", h.Home, h.Home }
func (h *HyperV) Sweep(ctx context.Context)          { h.Runtime.Sweep(ctx) }
func (h *HyperV) message(key string, args ...string) string {
	return base.T(h.Language, "cli.server.runner_windows_"+key, args...)
}
func (h *HyperV) Inventory() executor.Inventory {
	registered, err := readImages(h.Home)
	if err != nil {
		return executor.Inventory{Detail: h.message("error", "reason", err.Error())}
	}
	var inv executor.Inventory
	var issues []string
	for _, ref := range slices.Sorted(maps.Keys(registered)) {
		digest := registered[ref]
		if !ci.ValidImage(ref) || !ci.ValidDigest(digest) {
			issues = append(issues, h.message("image", "image", ref, "path", h.Home))
			continue
		}
		if err := h.Runtime.Check(digest); err != nil {
			issues = append(issues, h.message("error", "reason", err.Error()))
			continue
		}
		inv.Images = append(inv.Images, ci.Image{Reference: ref, OS: ci.Windows, Architecture: ci.Architecture(), Digest: digest})
	}
	if len(inv.Images) > 0 {
		if err := h.Runtime.CheckNetwork(); err == os.ErrNotExist {
			issues = append(issues, h.message("offline"))
		} else if err != nil {
			issues = append(issues, h.message("network")+" "+err.Error())
		} else {
			for i := range inv.Images {
				inv.Images[i].PublicNetwork = true
			}
		}
	}
	if len(registered) == 0 {
		issues = append(issues, h.message("no_image", "path", h.Home))
	}
	inv.Detail = strings.Join(issues, " ")
	return inv
}

func (h *HyperV) ResolveImage(job *ci.JobDef) (string, error) {
	inv := h.Inventory()
	for _, i := range inv.Images {
		if i.Runs(job) {
			return i.Digest, nil
		}
	}
	if inv.Detail != "" {
		registered, err := readImages(h.Home)
		if err != nil || slices.ContainsFunc(slices.Collect(maps.Keys(registered)), func(ref string) bool { return ci.SameReference(ref, job.Image) }) {
			return "", errors.New(inv.Detail)
		}
	}
	return "", executor.ImageMissing(h.message("image", "image", job.Image, "path", h.Home))
}

const (
	powershell = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	winTar     = `C:\Windows\System32\tar.exe`
	guestWork  = `C:\Users\ContainerUser\work`
)

// Read the script as UTF-8 data. The host never interpolates it in a
// command line, including when it exceeds Windows' command-line limit.
func ps(script string) []string {
	return []string{powershell, "-NoLogo", "-NonInteractive", "-NoProfile", "-Command", script}
}

func windowsScript(commands []string) io.Reader {
	var s strings.Builder
	s.WriteString("$ErrorActionPreference='Stop'\n[Console]::OutputEncoding=[Text.Encoding]::UTF8\n")
	for _, command := range commands {
		s.WriteString("$global:LASTEXITCODE=0\n" + command + "\nif (!$?) { if ($LASTEXITCODE) {exit $LASTEXITCODE}; exit 1 }\nif ($LASTEXITCODE) { exit $LASTEXITCODE }\n")
	}
	return strings.NewReader(s.String())
}

func runTool(ctx context.Context, g Guest, args []string, in io.Reader, out, stderr io.Writer) error {
	code, err := g.Exec(ctx, args, nil, in, out, stderr)
	if err == nil && code != 0 {
		err = fmt.Errorf("%s: exit %d", args[0], code)
	}
	return err
}

func restore(ctx context.Context, g Guest, path string, log io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return runTool(ctx, g, []string{winTar, "-xf", "-", "-C", guestWork}, f, log, log)
}

// Use tar's file list instead of putting user-supplied paths in a command.
// The runner checks the untrusted archive again when unpacking it.
func packWindows(ctx context.Context, g Guest, paths []string, file string, max uint64, log io.Writer) (uint64, error) {
	var list strings.Builder
	for _, p := range paths {
		list.WriteString("./" + strings.TrimRight(p, "/") + "\x00")
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	out := &bounded{file: f, left: max}
	err = runTool(ctx, g, []string{winTar, "-cf", "-", "-C", guestWork, "--null", "-T", "-"}, strings.NewReader(list.String()), out, log)
	err = errors.Join(err, f.Close())
	if err != nil {
		_ = os.Remove(file)
		return 0, err
	}
	return max - out.left, nil
}

func (h *HyperV) Run(ctx context.Context, job *executor.JobRun, log chan<- []byte) (result executor.Outcome) {
	limited, cancel := context.WithTimeout(ctx, time.Duration(job.TimeoutSecs)*time.Second)
	defer cancel()
	failure := func(err error) executor.Outcome {
		if ctx.Err() != nil {
			return executor.Outcome{Kind: executor.Cancelled}
		}
		if limited.Err() != nil {
			return executor.Outcome{Kind: executor.TimedOut}
		}
		return executor.FailedToStart(h.message("error", "reason", err.Error()))
	}
	if err := limited.Err(); err != nil {
		return failure(err)
	}
	g, err := h.Runtime.Start(limited, ContainerSpec{job.ImageDigest, job.CPUs, job.MemoryMiB, job.Network})
	if err != nil {
		return failure(err)
	}
	defer func() {
		if err := g.Close(); err != nil {
			reason := h.message("cleanup", "reason", err.Error())
			say(log, reason)
			if result == executor.ExitedWith(0) {
				result = executor.FailedToStart(reason)
			}
		}
	}()
	out := output(log)
	var cached []string
	if job.Job.Cache != nil {
		if _, link := job.Tree.LinkOn(job.Job.Cache.Paths); !link {
			cached = job.Job.Cache.Paths
		}
	}
	const fresh = `$ErrorActionPreference='Stop'; $work='` + guestWork + `'; if(Test-Path -LiteralPath $work){Remove-Item -LiteralPath $work -Force -Recurse}; New-Item -ItemType Directory -Path $work | Out-Null`
	var restored bool
	err = host.ObserveHost(func() error {
		if err := runTool(limited, g, ps(fresh), nil, out, out); err != nil {
			return err
		}
		if job.CacheBase != "" && len(cached) > 0 {
			if err := restore(limited, g, job.CacheBase, out); err != nil {
				say(log, h.message("cache", "reason", err.Error()))
				if err := runTool(limited, g, ps(fresh), nil, out, out); err != nil {
					return err
				}
			} else {
				restored = true
			}
		}
		return restore(limited, g, filepath.Join(job.IO, executor.Checkout), out)
	}, &job.Resources.Restore)
	if err != nil {
		return failure(err)
	}
	result = host.ObserveHost(func() executor.Outcome {
		args := ps(`[Console]::InputEncoding=[Text.Encoding]::UTF8; Set-Location -LiteralPath '` + guestWork + `'; & ([scriptblock]::Create([Console]::In.ReadToEnd()))`)
		code, err := g.Exec(limited, args, job.Env, windowsScript(job.Job.Commands), out, out)
		if err != nil || limited.Err() != nil {
			return failure(err)
		}
		return executor.ExitedWith(code)
	}, &job.Resources.Commands)
	if result.Kind != executor.Exited {
		return result
	}
	maxBytes := job.WorkQuotaMiB << 20
	collect, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	var paths []string
	for _, artifact := range job.Job.Artifacts {
		paths = append(paths, artifact.Paths...)
	}
	if len(paths) > 0 {
		archive := filepath.Join(job.IO, executor.Artifacts)
		if _, err := packWindows(collect, g, paths, archive, maxBytes, out); err != nil {
			say(log, h.message("artifacts", "reason", err.Error()))
		}
		job.TakeArtifacts(archive, maxBytes, log)
	}
	if result == executor.ExitedWith(0) && job.SaveCache && len(cached) > 0 && !(restored && job.ExactCache) {
		if n, err := packWindows(collect, g, cached, job.CacheDisk, maxBytes, out); err != nil {
			say(log, h.message("cache", "reason", err.Error()))
		} else if n > 0 {
			job.KeptData = &n
		}
	}
	if ctx.Err() != nil {
		return executor.Outcome{Kind: executor.Cancelled}
	}
	return result
}
