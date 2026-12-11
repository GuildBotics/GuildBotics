package environment

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"time"

	"guildbotics/go/internal/config"
	"guildbotics/go/internal/vm"
)

// One preflight reading, shared by the command runner, the CLI and the
// screens: what a workspace's commands boot with on this device, and what
// keeps one from starting.

// ImageStore is what the preflight asks of the device's microVM runtime,
// as *vm.Runtime answers it.
type ImageStore interface {
	HeldImageDigest(ctx context.Context, reference, defaultImage, architecture string) (string, error)
}

// Machine is the device's microVM runtime as the preflight reads it.
type Machine struct {
	// Version is the runtime's version.
	Version string
	// Open is the runtime, or why it cannot run here.
	Open func(ctx context.Context) (ImageStore, error)
	// StandIn is a test's stand-in for the runtime: it is ready and holds
	// the workspace's snapshot, so only the declared resources are read.
	StandIn bool
}

// runtimeHome is where the runtime of the machine whose data directory is
// data lives, with its state.
func runtimeHome(data string) string { return filepath.Join(data, "msb") }

// Device is the preflight of a workspace on this device.
type Device struct {
	Resources config.Resources
	// Snapshot is the ready snapshot's directory, "" for none.
	Snapshot string
	// Image is the declared base image, nil for the recipe's own.
	Image *config.BaseImage
	// Refusal is why no command can start here, nil when one can; Warning
	// is what a command runs on that the declaration does not name.
	Refusal, Warning error

	view                    DeviceView
	dnsProblem, accessError error
}

// refuse makes err, unless nil, the refusal unless there is one already,
// with the setting that has to change.
func (d *Device) refuse(err error, setting string) {
	if err != nil && d.Refusal == nil {
		d.Refusal = err
		d.view.ProblemSetting = setting
	}
}

// View is the preflight in language.
func (d *Device) View(language string) DeviceView {
	view := d.view
	refusal, warning := Spoken(d.Refusal, language), Spoken(d.Warning, language)
	view.Problem = refusal
	if d.dnsProblem != nil {
		view.DNS.Problem = Spoken(d.dnsProblem, language)
	}
	if d.accessError != nil {
		view.Access.Problem = Spoken(d.accessError, language)
	}
	switch view.ProblemSetting {
	case "runtime":
		view.Runtime.Reason = refusal
	case "image":
		view.Image.Problem = refusal
	}
	view.Warning, view.Image.Warning = warning, warning
	return view
}

// Spoken is err in language, "" for none.
func Spoken(err error, language string) string {
	if err == nil {
		return ""
	}
	if failure, ok := errors.AsType[*vm.Failure](err); ok {
		return failure.Text(language)
	}
	return err.Error()
}

// declarationError is a declaration's problem as a person reads it.
func declarationError(err error) error {
	if problem, ok := errors.AsType[*config.DeclarationProblem](err); ok {
		return DeclarationFailure(problem)
	}
	return err
}

// platform is the device's operating system as the screens name it.
func platform() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

// ReadDevice reads the preflight of workspace on this device: the runtime,
// the declaration (resources, recipe, base image, network), the image the
// runtime holds, the snapshot, and the filesystem the workspace grants. The
// first problem is the refusal; a snapshot that is not ready keeps a
// command from starting, but only a snapshot problem leaves it buildable.
func ReadDevice(ctx context.Context, host Host, workspace string, m Machine) *Device {
	home := runtimeHome(host.Data)
	templates := filepath.Join(host.Package, "templates")
	configDir := filepath.Join(workspace, ".guildbotics", "config")
	if m.StandIn {
		return standInDevice(home, configDir, templates)
	}
	images, health := m.Open(ctx)
	architecture := DeviceArchitecture()
	d := &Device{
		Resources: config.DefaultResources(),
		view: DeviceView{
			Platform: platform(),
			Runtime:  RuntimeView{Available: health == nil, Version: m.Version, Home: home},
			Snapshot: SnapshotView{State: SnapshotMissing.String()},
			Image:    ImageView{Architecture: architecture, Present: true},
		},
	}
	d.refuse(health, "runtime")
	resources, err := config.ReadResources(configDir, templates)
	if err != nil {
		d.refuse(declarationError(err), "declaration")
		return d
	}
	d.Resources = resources
	d.view.Resources = &ResourcesView{MemoryMiB: resources.MemoryMiB, CPUs: resources.CPUs}
	recipe, err := LoadRecipe(templates)
	if err != nil {
		dir := filepath.Join(templates, "environment")
		d.refuse(&vm.Failure{Key: declarationKeys + "unreadable_recipe", Params: []string{"path", dir}, Cause: err}, "declaration")
		return d
	}
	d.view.Image.Default = recipe.Image
	declared, err := config.ReadBaseImage(configDir, templates)
	if err != nil {
		d.refuse(declarationError(err), "declaration")
		return d
	}
	if _, network, err := ReadNetwork(configDir, templates, false, host.resolvers()); err != nil {
		d.view.Resources = nil
		d.dnsProblem = declarationError(err)
		d.refuse(d.dnsProblem, "declaration")
	} else {
		declaredNetwork := DeclaredNetwork(network.Network)
		d.view.Network = &declaredNetwork
		d.view.DNS = DNSView(network.DNS)
	}
	held := ""
	if declared != nil {
		d.view.Image.Reference = declared.Reference
		d.view.Image.Digests = declared.Digests
		d.view.Image.Digest = declared.Digests[architecture]
		command := ImageLoadCommand(filepath.Dir(host.Data))
		d.view.Image.LoadCommand = command
		if d.Refusal == nil {
			held, err = images.HeldImageDigest(ctx, declared.Reference, recipe.Image, architecture)
			d.refuse(err, "image")
		}
		d.view.Image.Held = held
		status := CheckImage(declared, architecture, held, command)
		d.view.Image.Present = status.Refusal == nil && status.Warning == nil
		d.Warning = status.Warning
		d.refuse(status.Refusal, "image")
	}
	d.Image = declared
	d.readSnapshot(workspace, recipe.Name(held))
	access, err := Resolve(Exposure{Workspace: workspace, Home: host.Home, Registered: host.Registered})
	if err != nil {
		d.accessError = err
		d.refuse(err, "filesystem")
	} else {
		d.view.Access = access.View
	}
	return d
}

// readSnapshot reads the workspace's snapshot name. A failed or missing
// snapshot is built again only when nothing else keeps a command from
// starting.
func (d *Device) readSnapshot(workspace, name string) {
	buildable := d.Refusal == nil
	status, err := ReadSnapshotStatus(workspace, name)
	if err != nil {
		d.refuse(err, "snapshot")
		return
	}
	view := SnapshotView{
		State: status.State.String(), Name: name, Path: status.Path, Detail: status.Detail,
		BuildDue: buildable && status.NeedsBuild(time.Now()),
	}
	if buildable && !status.NextRetry.IsZero() {
		at := uint64(status.NextRetry.UnixMilli())
		view.NextRetryAt = &at
	}
	d.view.Snapshot = view
	path, err := status.Ready()
	if err != nil {
		setting := "snapshot"
		if status.State == SnapshotBuilding {
			setting = "building"
		}
		d.refuse(err, setting)
		return
	}
	d.Snapshot = path
}

// standInDevice is the preflight over a test's stand-in runtime under home:
// ready, with its snapshot.
func standInDevice(home, configDir, templates string) *Device {
	recipe, err := LoadRecipe(templates)
	if err != nil {
		panic("a stand-in runtime reads the recipe: " + err.Error())
	}
	resources, err := config.ReadResources(configDir, templates)
	if err != nil {
		panic("a stand-in runtime reads a valid declaration: " + err.Error())
	}
	return &Device{
		Resources: resources,
		Snapshot:  filepath.Join(home, "snapshot"),
		view:      DeviceView{Snapshot: SnapshotView{State: SnapshotReady.String(), Name: recipe.Name("")}},
	}
}
