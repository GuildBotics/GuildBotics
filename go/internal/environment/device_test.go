package environment

import (
	"context"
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
var unavailable = &vm.Failure{Key: runtimeKeys + "not_placed", Params: []string{"home", "/msb"}, Cause: errors.New("not a directory")}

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
	recipe, err := LoadRecipe(filepath.Join(host.Package, "templates"), nil)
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

func TestStandInRuntimeHoldsAReadySnapshotWithDefaultResources(t *testing.T) {
	t.Parallel()
	host, workspace := deviceFixture(t)
	put(t, workspace, declarationFile, "dns: {nameservers: [1.1.1.1]}")
	device := readDevice(t, host, workspace, Machine{StandIn: true})
	view := device.View("en")
	if snapshot, err := device.Boot([]string{"codex"}); err != nil || snapshot == "" || device.Resources.MemoryMiB != 4096 || device.Resources.CPUs != 2 {
		t.Errorf("%+v", device)
	}
	if view.Snapshot.State != "ready" || view.Snapshot.Name != defaultSnapshot(t, host) || view.ProblemSetting != "" {
		t.Errorf("%+v", view)
	}
}
