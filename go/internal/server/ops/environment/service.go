package environment

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/config"
	env "guildbotics/go/internal/environment"
	"guildbotics/go/internal/server/ops/toollogin"
	"guildbotics/go/internal/vm"
	"guildbotics/go/internal/workspace"
)

// Service is the server's agent environment on this device: what the
// preflight says of the selected workspace, its snapshot builds and their
// output, and the images the runtime holds.
type Service struct {
	Data, IdentityRoot string
	// Home is the person's home directory.
	Home string
	// Package is the Python package, whose templates hold the recipe.
	Package string
	// Runtime is the device's microVM runtime, or why it cannot run here.
	Runtime func(ctx context.Context) (*vm.Runtime, error)
	// Resolvers are the device's IPv4 nameservers.
	Resolvers func() []string
	Log       *slog.Logger
	// StandIn reads the runtime as a test's stand-in: ready, holding the
	// workspace's snapshot.
	StandIn bool

	outputs Outputs
}

// Status is the preflight as the screens show it: the device's reading
// with the latest build's output, the AI CLI tools and the members.
type Status struct {
	env.DeviceView
	// Tools are the AI CLI tools this device runs.
	Tools   []toollogin.Status `json:"tools"`
	Members []Member           `json:"members"`
}

func (s *Service) host() (env.Host, error) {
	registered, err := workspace.Registered(s.Data)
	if err != nil {
		return env.Host{}, err
	}
	return env.Host{
		Data: s.Data, Home: s.Home, Package: s.Package, IdentityRoot: s.IdentityRoot,
		Registered: registered, Resolvers: s.Resolvers,
	}, nil
}

func (s *Service) machine() env.Machine {
	return env.Machine{Version: vm.Version(), StandIn: s.StandIn, Open: func(ctx context.Context) (env.ImageStore, error) {
		r, err := s.Runtime(ctx)
		if err != nil {
			return nil, err
		}
		return r, nil
	}}
}

func (s *Service) device(ctx context.Context, workspace string) (*env.Device, error) {
	host, err := s.host()
	if err != nil {
		return nil, err
	}
	return env.ReadDevice(ctx, host, workspace, s.machine()), nil
}

// Status is workspace's preflight in language.
func (s *Service) Status(ctx context.Context, workspace, language string) (Status, error) {
	device, err := s.device(ctx, workspace)
	if err != nil {
		return Status{}, err
	}
	view := device.View(language)
	view.Snapshot.Output = s.outputs.Lines(workspace)
	roots := config.CommandRoots{Config: filepath.Join(workspace, ".guildbotics", "config"), Templates: filepath.Join(s.Package, "templates")}
	return Status{
		DeviceView: view, Tools: []toollogin.Status{},
		Members: members(roots, workspace, s.IdentityRoot, language),
	}, nil
}

// Images are the images the runtime holds for the picker, each marked
// when workspace ("" for none) declares it; a reading that fails says why.
func (s *Service) Images(ctx context.Context, workspace, language string) Images {
	images, err := s.images(ctx, workspace)
	if err != nil {
		return Images{Architecture: env.DeviceArchitecture(), Images: []Image{}, Problem: env.Spoken(err, language)}
	}
	return images
}

func (s *Service) images(ctx context.Context, workspace string) (Images, error) {
	templates := filepath.Join(s.Package, "templates")
	recipe, err := env.LoadRecipe(templates, nil)
	if err != nil {
		return Images{}, err
	}
	var declared *config.BaseImage
	if workspace != "" {
		if declared, err = config.ReadBaseImage(filepath.Join(workspace, ".guildbotics", "config"), templates); err != nil {
			return Images{}, err
		}
	}
	r, err := s.Runtime(ctx)
	if err != nil {
		return Images{}, err
	}
	architecture := env.DeviceArchitecture()
	held, err := r.Images(ctx, recipe.Image, architecture)
	if err != nil {
		return Images{}, err
	}
	images := make([]Image, len(held))
	for i, image := range held {
		images[i] = Image{Reference: image.Reference, Digest: image.ConfigDigest}
		if image.Size != nil && *image.Size >= 0 {
			size := uint64(*image.Size)
			images[i].SizeBytes = &size
		}
	}
	return projectImages(images, declared, architecture), nil
}

// Build builds workspace's snapshot, unless it is ready and force is not
// set, telling onLine what the build prints, from one reading of the
// declaration. Once built, the images and snapshots it made unused go.
func (s *Service) Build(ctx context.Context, workspace string, force bool, language string, onLine func(string)) error {
	_, _, err := s.BuildSnapshot(ctx, workspace, force, language, onLine)
	return err
}

// BuildSnapshot reports the recipe name and whether this invocation built it.
func (s *Service) BuildSnapshot(ctx context.Context, workspace string, force bool, language string, onLine func(string)) (name string, built bool, err error) {
	r, err := s.Runtime(ctx)
	if err != nil {
		return "", false, err
	}
	configDir := filepath.Join(workspace, ".guildbotics", "config")
	templates := filepath.Join(s.Package, "templates")
	resources := config.DefaultResources()
	choices, err := env.ReadChoices(s.Data, s.Package)
	if err != nil {
		return "", false, err
	}
	recipe, err := env.LoadRecipe(templates, choices.Tools(env.HubMachine))
	if err != nil {
		return "", false, err
	}
	declared, err := config.ReadBaseImage(configDir, templates)
	if err != nil {
		return "", false, err
	}
	held := ""
	if declared != nil {
		architecture := env.DeviceArchitecture()
		if held, err = r.HeldImageDigest(ctx, declared.Reference, recipe.Image, architecture); err != nil {
			return "", false, err
		}
		status := env.CheckImage(declared, architecture, held, env.ImageLoadCommand(filepath.Dir(s.Data)))
		if status.Refusal != nil {
			return "", false, status.Refusal
		}
		if status.Warning != nil {
			onLine("[image] " + env.Spoken(status.Warning, language))
		}
	}
	name = recipe.Name(held)
	current, err := env.ReadSnapshotStatus(workspace, name)
	if err != nil {
		return "", false, err
	}
	if !force && current.State == env.SnapshotReady {
		return name, false, nil
	}
	network, _, err := env.ReadNetwork(configDir, templates, false, s.resolvers())
	if err != nil {
		return "", false, err
	}
	image, pull := recipe.Image, declared == nil
	if declared != nil {
		image = declared.Reference
	}
	if err := recipe.Build(workspace, held, func(recipe env.Recipe) error {
		_, err := env.BuildSnapshot(ctx, workspace, recipe.Name(held), language, func(ctx context.Context, dir string) (string, error) {
			return r.BuildSnapshot(ctx, vm.Build{
				Dir: dir, Steps: recipe.Steps, Name: recipe.Name, Image: image, Pull: pull,
				MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs, Nameservers: network.Nameservers,
				Home: env.GuestHome, Output: onLine, Log: s.Log,
			})
		})
		return err
	}, func(tool string) {
		onLine(base.T(language, "intelligences.agent_environment.snapshot.without_tool", "tool", tool))
	}); err != nil {
		return "", false, err
	}
	// A declared image is every version's, so its other images' recipes go.
	// The default image comes with the version: a prebuilt update's differs.
	indexed, err := s.snapshotDirs(workspace)
	if err == nil {
		if pull {
			err = r.SweepImages(ctx, indexed)
		} else {
			err = env.Retire(ctx, r, workspace, name, indexed)
		}
	}
	if err != nil {
		s.Log.Warn("removing unused environment images failed", "error", err)
	}
	return name, true, nil
}

// Prune removes unused snapshots and images once the current snapshot is ready.
func (s *Service) Prune(ctx context.Context, workspace string) error {
	device, err := s.device(ctx, workspace)
	if err != nil {
		return err
	}
	name := device.View("en").Snapshot.Name
	if _, err := env.PreparedSnapshot(workspace, name); err != nil {
		return err
	}
	runtime, err := s.Runtime(ctx)
	if err != nil {
		return err
	}
	indexed, err := s.snapshotDirs(workspace)
	if err != nil {
		return err
	}
	if _, err := env.PruneSnapshots(workspace, name, nil, func(path string) (bool, error) {
		return true, runtime.RemoveSnapshot(ctx, path)
	}); err != nil {
		return err
	}
	return runtime.SweepImages(ctx, indexed)
}

func (s *Service) resolvers() func() []string {
	if s.Resolvers == nil {
		return func() []string { return nil }
	}
	return s.Resolvers
}

// snapshotDirs are the snapshot directories of every workspace this device
// registered, workspace's, and the runtime home's, which Claude Code's own
// environment is in: an image one of them was built from stays.
func (s *Service) snapshotDirs(selected string) ([]string, error) {
	registered, err := workspace.Registered(s.Data)
	if err != nil {
		return nil, err
	}
	dirs := []string{env.SnapshotsDir(selected), env.ClaudeSnapshotsDir(filepath.Join(s.Data, "msb"))}
	for _, other := range registered {
		dirs = append(dirs, env.SnapshotsDir(other))
	}
	return dirs, nil
}

// prepareClaude has the environment of Claude Code on the images that the
// registered workspaces declare, while the person has the tool on the Hub's
// machine and signed in to it here: the login itself builds the first one.
func (s *Service) prepareClaude(ctx context.Context) error {
	home := filepath.Join(s.Data, "msb")
	choices, err := env.ReadChoices(s.Data, s.Package)
	if err != nil {
		return err
	}
	contract, _, here := choices.Claude(env.HubMachine)
	if !here {
		return nil
	}
	login, err := env.ReadClaudeLogin(home, contract)
	if err != nil || login.State != env.ClaudeReady {
		return err
	}
	recipe, err := env.ClaudeRecipe(filepath.Join(s.Package, "templates"))
	if err != nil {
		return err
	}
	runtime, err := s.Runtime(ctx)
	if err != nil {
		return err
	}
	registered, err := workspace.Registered(s.Data)
	if err != nil {
		return err
	}
	images := []env.ClaudeImage{{}}
	for _, root := range registered {
		device, err := s.device(ctx, root)
		if err != nil {
			return err
		}
		if device.Held != "" {
			images = append(images, env.ClaudeImage{Reference: device.Image.Reference, Digest: device.Held})
		}
	}
	build := env.ClaudeBuild{Home: home, Nameservers: s.resolvers()(), Runtime: runtime, Output: func(line string) { s.Log.Info(line) }, Log: s.Log}
	ready, err := build.Prepare(ctx, recipe, images)
	if err != nil || len(ready) < len(images) {
		return err
	}
	return build.Prune(ctx, ready)
}

// BeginBuild starts workspace's build output afresh, as a build the
// screens asked for starts.
func (s *Service) BeginBuild(workspace string) { s.outputs.Begin(workspace) }

// RunBuild runs build, whose output goes to workspace's: a build that
// fails says so there in language, unless ctx, the server's work, was
// cancelled.
func (s *Service) RunBuild(ctx context.Context, workspace, language string, build func(ctx context.Context, onLine func(string)) error) {
	err := build(ctx, func(line string) {
		s.Log.Info(line)
		s.outputs.Add(workspace, line)
	})
	if err != nil && ctx.Err() == nil {
		s.outputs.Add(workspace, base.T(language, "intelligences.agent_environment.snapshot.build_ended", "error", env.Spoken(err, language)))
	}
}

// Upkeep keeps the selected workspace's snapshot built until ctx is done;
// each pass keeps up the workspace selected then, and what keeps it from
// being built is told once, until it changes.
func (s *Service) Upkeep(ctx context.Context, admit func() (func(), bool), selected func() string) {
	last, lastProblem, lastClaude := "", "", ""
	env.Upkeep(ctx, func(ctx context.Context) {
		release, ok := admit()
		if !ok {
			return
		}
		defer release()
		workspace := selected()
		if workspace == "" {
			return
		}
		device, err := s.device(ctx, workspace)
		if err != nil {
			s.Log.Warn("environment upkeep", "error", err)
			return
		}
		if last != workspace {
			last, lastProblem = workspace, ""
		}
		// The other work does not wait for Claude Code's environment.
		defer func() {
			problem := env.Spoken(s.prepareClaude(ctx), "en")
			if problem != "" && problem != lastClaude && ctx.Err() == nil {
				s.Log.Warn("environment upkeep of Claude Code: " + problem)
			}
			lastClaude = problem
		}()
		build, notice := upkeepDecision(device.View("en"), &lastProblem)
		if notice != "" {
			s.Log.Warn("environment upkeep: " + notice)
			s.outputs.Add(workspace, notice)
		}
		if !build {
			return
		}
		if err := s.Build(ctx, workspace, false, "en", func(line string) {
			s.Log.Info(line)
			s.outputs.Add(workspace, line)
		}); err != nil && !errors.Is(err, context.Canceled) {
			s.Log.Warn("environment upkeep build ended", "error", err)
		}
	})
}
