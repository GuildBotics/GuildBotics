package vm

import (
	"testing"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// built is the configuration j's microVM is created with.
func built(j Job) msb.SandboxConfig {
	var config msb.SandboxConfig
	for _, option := range j.options() {
		option(&config)
	}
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
	if config.PullPolicy != msb.PullPolicyNever || config.RegistryAuth != nil || !config.Ephemeral || config.User != "1000:1000" {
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
