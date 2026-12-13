package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

func TestAJobCapturesBootLogsBeforeRemovingTheFailedSandboxAndItsDisk(t *testing.T) {
	t.Parallel()
	const name = "bv-job-fixture"
	const disk = "bv-tmp-fixture"
	const work = "bv-work-fixture"
	reason := errors.New("relay not available")
	root := t.TempDir()
	logs := filepath.Join(root, "sandboxes", name, "logs")
	var steps []string
	r := &Runtime{home: root, storage: &bootStorage{
		createDisk: func(_ context.Context, name string, mib uint32) (string, error) {
			if name != disk || mib != tmpMiB {
				t.Errorf("creating disk %s (%d MiB)", name, mib)
			}
			steps = append(steps, "create disk")
			return "", nil
		},
		create: func(_ context.Context, id string, options ...msb.SandboxOption) (*msb.Sandbox, error) {
			steps = append(steps, "create sandbox")
			var config msb.SandboxConfig
			for _, option := range options {
				option(&config)
			}
			if id != name || config.Ephemeral || config.Volumes["/tmp"].NamedMode != "ensure-exists" || config.Volumes["/work"].Named != work {
				t.Errorf("sandbox would not retain boot logs: name=%q ephemeral=%t mounts=%v", id, config.Ephemeral, config.Volumes)
				return nil, reason
			}
			if err := os.MkdirAll(logs, 0o700); err != nil {
				return nil, err
			}
			for file, contents := range map[string]string{
				"runtime.log": strings.Repeat("outside byte limit\n", 600) + "outside line limit\n" + strings.Repeat("recent\n", 7) + "runtime tail\n",
				"kernel.log":  "kernel tail",
				"exec.log":    "exec fixture",
			} {
				if err := os.WriteFile(filepath.Join(logs, file), []byte(contents), 0o600); err != nil {
					return nil, err
				}
			}
			return nil, reason
		},
		destroy: func(_ context.Context, id string) error {
			if id != name {
				t.Errorf("destroying sandbox %q", id)
			}
			steps = append(steps, "destroy sandbox")
			return os.RemoveAll(filepath.Dir(logs))
		},
		removeDisk: func(_ context.Context, name string) error {
			if name != disk {
				t.Errorf("removing disk %q", name)
			}
			steps = append(steps, "remove disk")
			return nil
		},
	}}
	_, err := r.StartJob(t.Context(), Job{Name: name, Log: discard(), Mounts: []JobMount{
		{Guest: "/work", Kind: MountVolume, Source: work},
		{Guest: "/tmp", Kind: MountNewDisk, Source: disk, MiB: tmpMiB},
	}})
	if !errors.Is(err, reason) || err.Error() != reason.Error() {
		t.Fatalf("error %v", err)
	}
	wantSteps := []string{"create disk", "create sandbox", "destroy sandbox", "remove disk"}
	if !slices.Equal(steps, wantSteps) {
		t.Errorf("boot steps %v", steps)
	}
	got := BootLogs(err)
	if len(got) != 2 || got["kernel.log"] != "kernel tail" || got["runtime.log"] != strings.Repeat("recent\n", 7)+"runtime tail" {
		t.Errorf("boot diagnostics %v", got)
	}
}

func TestAJobWithAPartlyProvisionedBootRemovesOnlyTheDiskItCreated(t *testing.T) {
	t.Parallel()
	reason := errors.New("disk preparation failed")
	var removed []string
	r := &Runtime{home: t.TempDir(), storage: &bootStorage{
		createDisk: func(_ context.Context, name string, _ uint32) (string, error) {
			if name == "fixture-tmp" {
				return "", reason
			}
			return "", nil
		},
		create: func(context.Context, string, ...msb.SandboxOption) (*msb.Sandbox, error) {
			t.Error("sandbox creation followed a failed disk preparation")
			return nil, reason
		},
		destroy: func(context.Context, string) error {
			t.Error("destroying a sandbox this boot did not create")
			return nil
		},
		removeDisk: func(_ context.Context, name string) error {
			removed = append(removed, name)
			return nil
		},
	}}
	_, err := r.StartJob(t.Context(), Job{Name: "bv-job-fixture", Log: discard(), Mounts: []JobMount{
		{Guest: "/tmp", Kind: MountNewDisk, Source: "fixture-tmp", MiB: tmpMiB},
		{Guest: "/scratch", Kind: MountNewDisk, Source: "fixture-scratch", MiB: tmpMiB},
	}})
	if !errors.Is(err, reason) || !slices.Equal(removed, []string{"fixture-scratch"}) {
		t.Errorf("failed with %v, removed %v", err, removed)
	}
}

// built is the configuration j's microVM is created with.
func built(j Job) msb.SandboxConfig {
	var config msb.SandboxConfig
	for _, option := range j.options() {
		option(&config)
	}
	config.Volumes = j.volumes()
	return config
}

func TestAJobMountsTheDisksItIsGivenAndAnExecutableTmp(t *testing.T) {
	t.Parallel()
	config := built(Job{Name: "bv-job-x", Image: "img:dev", User: "1000:1000", Mounts: []JobMount{
		{Guest: "/work", Kind: MountVolume, Source: "work"},
		{Guest: "/overlay", Kind: MountOverlay, Source: "/attempt/work.qcow2"},
		{Guest: "/.io", Kind: MountBind, Source: "/attempt/io", MiB: 7},
		{Guest: "/.return", Kind: MountBind, Source: "/attempt/return", MiB: 9, RootOwned: true},
		{Guest: "/tmp", Kind: MountMemory, MiB: 2048},
		{Guest: "/disk", Kind: MountNewDisk, Source: "bv-tmp-fixture-attempt", MiB: 4096},
	}})
	volumes := config.Volumes
	if work := volumes["/work"]; work.Kind() != msb.MountKindNamed || work.Named != "work" || work.NamedMode != "" {
		t.Errorf("work %+v", work)
	}
	if overlay := volumes["/overlay"]; overlay.Kind() != msb.MountKindDisk || overlay.Disk != "/attempt/work.qcow2" ||
		overlay.Format != "qcow2" || overlay.Fstype != "ext4" {
		t.Errorf("overlay %+v", overlay)
	}
	if io := volumes["/.io"]; io.Kind() != msb.MountKindBind || io.Bind != "/attempt/io" || io.QuotaMiB != 7 || io.Owner != nil {
		t.Errorf("io %+v", io)
	}
	if back := volumes["/.return"]; back.QuotaMiB != 9 || back.Owner == nil || *back.Owner != (msb.MountOwner{}) {
		t.Errorf("return %+v", back)
	}
	if tmp := volumes["/tmp"]; tmp.Kind() != msb.MountKindTmpfs || tmp.SizeMiB != 2048 || tmp.Noexec || tmp.Readonly {
		t.Errorf("tmp %+v", tmp)
	}
	if disk := volumes["/disk"]; disk.Kind() != msb.MountKindNamed || disk.Named != "bv-tmp-fixture-attempt" ||
		disk.NamedMode != "create" || disk.NamedKind != "disk" || disk.SizeMiB != 4096 {
		t.Errorf("disk %+v", disk)
	}
	if config.PullPolicy != msb.PullPolicyNever || config.RegistryAuth != nil || config.User != "1000:1000" {
		t.Errorf("%+v", config)
	}
}

func TestAJobReachesThePublicNetworkOnlyWhenAllowed(t *testing.T) {
	t.Parallel()
	closed := built(Job{MaxDuration: time.Minute}).Network
	if closed.DefaultEgress != msb.PolicyActionDeny || len(closed.Rules) != 0 {
		t.Errorf("closed %+v", closed)
	}
	open := built(Job{PublicNetwork: true}).Network
	public := false
	for _, rule := range open.Rules {
		switch {
		case rule.Destination == "public" && rule.Action == msb.PolicyActionAllow:
			public = true
		case rule.Destination == "host" && rule.Port == "53":
			// The gateway's DNS.
		default:
			t.Errorf("rule %+v", rule)
		}
	}
	if open.DefaultEgress != msb.PolicyActionDeny || !public {
		t.Errorf("public %+v", open)
	}
}
