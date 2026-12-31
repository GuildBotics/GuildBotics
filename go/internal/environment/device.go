package environment

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"guildbotics/go/internal/base"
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
	// the workspace's snapshot, so no local image is needed.
	StandIn bool
}

// runtimeHome is where the runtime of the machine whose data directory is
// data lives, with its state.
func runtimeHome(data string) string { return filepath.Join(data, "msb") }

// Device is the preflight of a workspace on this device.
type Device struct {
	Resources config.Resources
	// Image is the declared base image, nil for the recipe's own.
	Image *config.BaseImage
	// Held is that image here, "" for the recipe's own or none.
	Held string
	// Warning is what a command runs on that the declaration does not name.
	Warning error

	// refusal is why what the workspace asks for is not ready, nil when it is
	// at snapshot; parts are ready with only some of its AI CLI tools.
	// unbuilt is when only that snapshot is not.
	refusal    error
	unbuilt    bool
	snapshot   string
	parts      []Part
	partial    error
	view       DeviceView
	dnsProblem error
	// claude is the snapshot of Claude Code's own environment, or why it is
	// not ready.
	claude func() (string, error)
}

// Boot is the snapshot a command that needs the AI CLI tools named boots on,
// or why it cannot start here. While the snapshot with every tool chosen is
// not ready, one without a tool the command does not need does.
func (d *Device) Boot(tools []string) (string, error) {
	if slices.Contains(tools, ClaudeTool) && d.claude != nil {
		if err := d.Elsewhere(tools); err != nil {
			return "", err
		}
		return d.claude()
	}
	if d.refusal == nil {
		return d.snapshot, nil
	}
	for _, p := range d.parts {
		if p.Recipe.has(tools) {
			return p.Path, nil
		}
	}
	return "", d.refusal
}

// Elsewhere is why a command that needs the AI CLI tools named starts on no other
// machine either. Claude Code's environment is each machine's own.
func (d *Device) Elsewhere(tools []string) error {
	if slices.Contains(tools, ClaudeTool) && (d.unbuilt || d.refusal == nil) {
		return nil
	}
	if d.refusal == nil || slices.ContainsFunc(d.parts, func(p Part) bool { return p.Recipe.has(tools) }) {
		return nil
	}
	return d.refusal
}

// refuse makes err, unless nil, the refusal unless there is one already,
// with the setting that has to change.
func (d *Device) refuse(err error, setting string) {
	if err != nil && d.refusal == nil {
		d.refusal = err
		d.view.ProblemSetting = setting
	}
}

// View is the preflight in language.
func (d *Device) View(language string) DeviceView {
	view := d.view
	refusal, warning := Spoken(d.refusal, language), Spoken(d.Warning, language)
	view.Problem = refusal
	view.Snapshot.Partial = Spoken(d.partial, language)
	if d.dnsProblem != nil {
		view.DNS.Problem = Spoken(d.dnsProblem, language)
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
	if problem, ok := errors.AsType[*base.PathProblem](err); ok {
		return problem.Text(language)
	}
	if refusal, ok := errors.AsType[*NotAllowed](err); ok {
		return refusal.Text(language)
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
// the declaration (recipe, base image, network), the image the
// runtime holds, and the snapshot. The
// first problem is the refusal; a snapshot that is not ready keeps a
// command from starting, but only a snapshot problem leaves it buildable.
func ReadDevice(ctx context.Context, host Host, workspace string, m Machine) *Device {
	home := runtimeHome(host.Data)
	templates := filepath.Join(host.Package, "templates")
	configDir := filepath.Join(workspace, ".guildbotics", "config")
	choices, unreadable := ReadChoices(host.Data, host.Package)
	var tools []string
	if unreadable == nil {
		tools = choices.Tools(HubMachine)
	}
	if m.StandIn {
		return standInDevice(home, templates, tools)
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
	d.refuse(unreadable, "snapshot")
	recipe, err := LoadRecipe(templates, tools)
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
	if _, network, err := ReadNetwork(configDir, templates, host.resolvers()); err != nil {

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
		if d.refusal == nil {
			held, err = images.HeldImageDigest(ctx, declared.Reference, recipe.Image, architecture)
			d.refuse(err, "image")
		}
		d.view.Image.Held = held
		status := CheckImage(declared, architecture, held, command)
		d.view.Image.Present = status.Refusal == nil && status.Warning == nil
		d.Warning = status.Warning
		d.refuse(status.Refusal, "image")
	}
	d.Image, d.Held = declared, held
	d.claude = func() (string, error) {
		recipe, err := ClaudeRecipe(templates)
		if err != nil {
			return "", err
		}
		status, err := ReadSnapshotStatus(claudeSnapshots(home), recipe.Name(held))
		if err == nil && (status.State == SnapshotMissing || status.State == SnapshotBuilding) {
			err = &vm.Failure{Key: claudeKeys + "preparing"}
		}
		if err != nil {
			return "", err
		}
		return status.Ready()
	}
	d.unbuilt = d.refusal == nil
	d.readSnapshot(workspace, recipe, held)
	d.unbuilt = d.unbuilt && d.refusal != nil
	return d
}

// readSnapshot reads the workspace's snapshot of recipe on the image held. A
// failed or missing snapshot is built again only when nothing else keeps a
// command from starting.
func (d *Device) readSnapshot(workspace string, recipe Recipe, held string) {
	buildable, name := d.refusal == nil, recipe.Name(held)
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
		if buildable {
			d.parts = recipe.Parts(workspace, held)
			if len(d.parts) > 0 {
				d.partial = &vm.Failure{Key: snapshotKeys + "partial", Params: []string{"tools", recipe.missing(d.parts[0].Recipe)}}
			}
		}
		for _, tool := range recipe.Tools {
			if d.Elsewhere([]string{tool}) != nil {
				d.view.Snapshot.WaitingTools = append(d.view.Snapshot.WaitingTools, tool)
			}
		}
		return
	}
	d.snapshot = path
}

// standInDevice is the preflight over a test's stand-in runtime under home:
// ready, with its snapshot.
func standInDevice(home, templates string, tools []string) *Device {
	recipe, err := LoadRecipe(templates, tools)
	if err != nil {
		panic("a stand-in runtime reads the recipe: " + err.Error())
	}
	return &Device{Resources: config.DefaultResources(),
		snapshot: filepath.Join(home, "snapshot"),
		view:     DeviceView{Snapshot: SnapshotView{State: SnapshotReady.String(), Name: recipe.Name("")}},
	}
}
