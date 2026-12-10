package environment

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guildbotics/go/internal/vm"
)

// Preflight fixtures hold no runtime: a stand-in answers which images the
// device holds, and none boots a microVM.

const declarationFile = ".guildbotics/config/intelligences/agent_environment.yml"

// heldImages are the digests a stand-in runtime holds, by reference.
type heldImages map[string]string

func (h heldImages) HeldImageDigest(_ context.Context, reference, _, _ string) (string, error) {
	return h[reference], nil
}

// unavailable is a runtime that cannot run on the device.
var unavailable = &vm.Failure{Key: runtimeKeys + "not_placed", Params: []string{"home", "/msb"}, Cause: errors.New("not a directory"), Runtime: true}

// deviceMachine is a runtime holding no image, or one failing with health.
func deviceMachine(health error) Machine {
	return Machine{Version: "0.7.14", Open: func(context.Context) (ImageStore, error) {
		if health != nil {
			return nil, health
		}
		return heldImages{}, nil
	}}
}

// deviceFixture is a host with this repository's package and a workspace
// declaring explicit nameservers.
func deviceFixture(t *testing.T) (Host, string) {
	t.Helper()
	root := hostRoot(t)
	pkg, err := filepath.Abs(filepath.Join("..", "..", "..", "guildbotics"))
	if err != nil {
		t.Fatal(err)
	}
	host := Host{
		Data: filepath.Join(root, "data"), Home: filepath.Join(root, "home"), Package: pkg,
		IdentityRoot: filepath.Join(root, "identity"), Resolvers: noResolvers(t),
	}
	mkdirs(t, host.Home)
	workspace := filepath.Join(root, "workspace")
	put(t, workspace, declarationFile, "dns: {nameservers: [1.1.1.1]}")
	return host, workspace
}

func readDevice(t *testing.T, host Host, workspace string, m Machine) *Device {
	t.Helper()
	return ReadDevice(t.Context(), host, workspace, m)
}

// defaultSnapshot is the snapshot name of the package's own recipe.
func defaultSnapshot(t *testing.T, host Host) string {
	t.Helper()
	recipe, err := LoadRecipe(filepath.Join(host.Package, "templates"))
	if err != nil {
		t.Fatal(err)
	}
	return recipe.Name("")
}

// ageFailure dates the failure marker of the snapshot name past its first
// retry delay.
func ageFailure(t *testing.T, workspace, name string) {
	t.Helper()
	old := time.Now().Add(-601 * time.Second)
	if err := os.Chtimes(filepath.Join(SnapshotsDir(workspace), name+failedSuffix), old, old); err != nil {
		t.Fatal(err)
	}
}

func jsonText(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestDeviceSnapshotRefusalPrecedesFilesystemAndReadySnapshotExposesFilesystemProblem(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	put(t, workspace, sharedGrants, "documents:\n  - path: .ssh\n    access: read\n")
	missing := readDevice(t, host, workspace, deviceMachine(nil))
	if view := missing.View("en"); view.ProblemSetting != "snapshot" || missing.Refusal == nil {
		t.Errorf("%+v", view)
	}
	mkdirs(t, filepath.Join(SnapshotsDir(workspace), defaultSnapshot(t, host)))
	ready := readDevice(t, host, workspace, deviceMachine(nil))
	view := ready.View("en")
	failure, ok := errors.AsType[*vm.Failure](ready.Refusal)
	if view.ProblemSetting != "filesystem" || !ok || !strings.HasPrefix(failure.Key, "safe_paths.protected") {
		t.Fatalf("%+v: %v", view, ready.Refusal)
	}
	if view.Access.Problem != failure.Text("en") || !refused(failure) {
		t.Error(view.Access.Problem)
	}
}

func TestDeviceDNSRefusalPrecedesMissingImageAndSnapshot(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	put(t, workspace, declarationFile, "dns:\n  nameservers: [not-ipv4]\nimage:\n  reference: local/custom:1\n  digests:\n    arm64: sha256:"+strings.Repeat("a", 64)+"\n")
	view := readDevice(t, host, workspace, deviceMachine(nil)).View("en")
	if view.ProblemSetting != "declaration" || !strings.Contains(view.DNS.Problem, "IPv4") {
		t.Errorf("%+v", view)
	}
}

func TestDeviceDeclarationPrecedesSnapshotAndAccessPreviewKeepsDocumentRows(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	put(t, workspace, declarationFile, "resources: {cpus: false}")
	if view := readDevice(t, host, workspace, deviceMachine(nil)).View("en"); view.ProblemSetting != "declaration" {
		t.Errorf("%+v", view)
	}
	put(t, workspace, declarationFile, "dns: {nameservers: [1.1.1.1]}")
	access := readDevice(t, host, workspace, deviceMachine(nil)).View("en").Access
	if documents, paths := jsonText(t, access.Documents), jsonText(t, access.Paths); documents != "[]" || paths != "[]" {
		t.Errorf("%s %s", documents, paths)
	}
	if exists(filepath.Join(host.Home, "Documents")) {
		t.Error("a preview created a granted directory")
	}
}

func TestDeviceWarningIsSharedWithImageAndRuntimeRefusalStaysFirst(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	put(t, workspace, declarationFile, "resources: {cpus: false}")
	device := readDevice(t, host, workspace, deviceMachine(unavailable))
	device.Warning = errors.New("different image")
	view := device.View("en")
	if view.ProblemSetting != "runtime" || view.Runtime.Available || view.Runtime.Reason != view.Problem || view.Problem != unavailable.Text("en") {
		t.Errorf("%+v", view)
	}
	if view.Image.Warning != view.Warning || view.Warning != "different image" {
		t.Errorf("%+v", view)
	}
}

func TestDeviceStatusPreservesTheDeclaredNetworkAndDNSWireFields(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	for _, network := range []string{
		`{"mode":"deny","allowed_domains":[],"allow_local_network":true}`,
		`{"mode":"allowlist","allowed_domains":["api.example.test"],"allow_local_network":true}`,
		`{"mode":"unrestricted","allowed_domains":[],"allow_local_network":true}`,
	} {
		put(t, workspace, declarationFile, `{"network":`+network+`,"dns":{"nameservers":["1.1.1.1","8.8.8.8"]}}`)
		view := readDevice(t, host, workspace, deviceMachine(nil)).View("en")
		if got := jsonText(t, view.Network); got != network {
			t.Errorf("%s, want %s", got, network)
		}
		if view.DNS.Declared != "1.1.1.1, 8.8.8.8" || jsonText(t, view.DNS.Nameservers) != `["1.1.1.1","8.8.8.8"]` {
			t.Errorf("%+v", view.DNS)
		}
	}
}

func TestDeviceFailedSnapshotExposesItsDeadlineAndOnlyBecomesBuildableWhenDue(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	name := defaultSnapshot(t, host)
	if _, err := BuildSnapshot(t.Context(), workspace, name, "en", fails("outage")); err == nil {
		t.Fatal("the build succeeded")
	}
	waiting := readDevice(t, host, workspace, deviceMachine(nil)).View("en").Snapshot
	if waiting.State != "failed" || waiting.NextRetryAt == nil || waiting.BuildDue {
		t.Errorf("%+v", waiting)
	}
	ageFailure(t, workspace, name)
	due := readDevice(t, host, workspace, deviceMachine(nil)).View("en").Snapshot
	if !due.BuildDue || due.Detail != "outage" {
		t.Errorf("%+v", due)
	}
}

func TestDeviceAutomaticBuildScheduleRequiresBuildPrerequisitesForEveryBuildableState(t *testing.T) {
	t.Parallel()
	for _, blocker := range []string{"", "runtime", "image", "declaration", "resources", "home"} {
		for _, state := range []string{"missing", "stale", "failed"} {
			t.Run(blocker+"/"+state, func(t *testing.T) {
				t.Parallel()
				host, workspace := deviceFixture(t)
				custom := blocker == "image" || blocker == "home"
				if custom {
					put(t, workspace, declarationFile, `{"dns":{"nameservers":["1.1.1.1"]},"image":{"reference":"local/custom:1","digests":{"`+DeviceArchitecture()+`":"sha256:`+strings.Repeat("a", 64)+`"}}}`)
				}
				name := defaultSnapshot(t, host)
				directory := SnapshotsDir(workspace)
				mkdirs(t, directory)
				switch state {
				case "stale":
					mkdirs(t, filepath.Join(directory, "guildbotics-1111111111111111"))
				case "failed":
					put(t, directory, name+failedSuffix, "outage")
					ageFailure(t, workspace, name)
				}
				machine := deviceMachine(nil)
				switch blocker {
				case "runtime":
					machine = deviceMachine(unavailable)
				case "declaration":
					put(t, workspace, declarationFile, "dns: {nameservers: [not-ipv4]}")
				case "home":
					host.Home = "relative"
				case "resources":
					put(t, workspace, declarationFile, "resources: {cpus: false}")
				}
				view := readDevice(t, host, workspace, machine).View("en")
				eligible := blocker == ""
				if view.Snapshot.BuildDue != eligible || (view.Snapshot.NextRetryAt != nil) != (eligible && state == "failed") {
					t.Errorf("%+v", view.Snapshot)
				}
				setting := blocker
				switch {
				case blocker == "resources":
					setting = "declaration"
				case blocker == "home":
					setting = "image"
				case eligible:
					setting = "snapshot"
				}
				if view.ProblemSetting != setting {
					t.Errorf("%s: %s", view.ProblemSetting, view.Problem)
				}
			})
		}
	}
}

func TestDeviceDNSProblemIsRenderedEvenWhenRuntimeHealthTakesPrecedence(t *testing.T) {
	t.Parallel()
	problem := &vm.Failure{Key: declarationKeys + "no_device_resolver", Params: []string{"where", "/config/environment.yml", "host", "host"}}
	advice := problem.Text("en")
	if !refused(problem) {
		t.Fatal(advice)
	}
	for _, setting := range []string{"runtime", "declaration"} {
		device := Device{Refusal: problem, dnsProblem: problem}
		device.view.ProblemSetting = setting
		if setting == "runtime" {
			device.Refusal = errors.New("runtime failed")
		}
		view := device.View("en")
		want := map[string]string{"runtime": "runtime failed", "declaration": advice}[setting]
		if view.DNS.Problem != advice || view.Problem != want {
			t.Errorf("%s: %+v", setting, view)
		}
	}
}

func TestStandInRuntimeHoldsAReadySnapshotWithTheDeclaredResources(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	put(t, workspace, declarationFile, "resources: {memory_mib: 2048, cpus: 1}\ndns: {nameservers: [1.1.1.1]}")
	device := readDevice(t, host, workspace, Machine{StandIn: true})
	view := device.View("en")
	if device.Refusal != nil || device.Snapshot == "" || device.Resources.MemoryMiB != 2048 || device.Resources.CPUs != 1 {
		t.Errorf("%+v", device)
	}
	if view.Snapshot.State != "ready" || view.Snapshot.Name != defaultSnapshot(t, host) || view.ProblemSetting != "" {
		t.Errorf("%+v", view)
	}
}
