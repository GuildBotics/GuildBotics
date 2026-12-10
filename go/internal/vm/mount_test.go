package vm

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

const (
	// cloneQuotaMiB and cloneVolumeMiB are the sizes the environment asks
	// for a private copy of a clone and the members' clone disk.
	cloneQuotaMiB  = 16 * 1024
	cloneVolumeMiB = 256 * 1024
)

func TestOnlyAMountNamingAQuotaLetsTheGuestAddMoreThanTheRuntimeDefault(t *testing.T) {
	t.Parallel()
	host := t.TempDir()
	for _, readonly := range []bool{false, true} {
		for _, quota := range []uint32{cloneQuotaMiB, 0} {
			got := volume(Mount{Guest: "/work", Host: host, Readonly: readonly, QuotaMiB: quota}, ScratchMiB, "guildbotics-0123456789ab-1")
			if got.Kind() != msb.MountKindBind || got.Bind != host || got.QuotaMiB != quota || got.Readonly != readonly {
				t.Errorf("readonly=%v quota=%d: %+v", readonly, quota, got)
			}
		}
	}
	scratch := volume(Mount{Guest: "/work"}, ScratchMiB, "guildbotics-0123456789ab-1")
	if scratch.Kind() != msb.MountKindTmpfs || scratch.SizeMiB != ScratchMiB {
		t.Errorf("%+v", scratch)
	}
}

func TestAPrivateCopyUsesACloneSizedDiskInsteadOfGuestMemory(t *testing.T) {
	t.Parallel()
	got := volume(Mount{Guest: "/work", QuotaMiB: cloneQuotaMiB}, ScratchMiB, "guildbotics-0123456789ab-1")
	if got.Kind() != msb.MountKindNamed || got.Named != "guildbotics-0123456789ab-1" ||
		got.NamedMode != "create" || got.NamedKind != "disk" || got.SizeMiB != 16*1024 {
		t.Errorf("%+v", got)
	}
}

func TestANamedDiskIsReusedAsTheLastMicroVMLeftItAndOutlivesTheVM(t *testing.T) {
	t.Parallel()
	const vm = "guildbotics-0123456789ab"
	name := "gb-member-clones-fixture"
	volumes := mounts(vm, []Mount{{Guest: "/clones", QuotaMiB: cloneVolumeMiB, Volume: name}}, ScratchMiB)
	got := volumes["/clones"]
	if got.Kind() != msb.MountKindNamed || got.Named != name || got.NamedMode != "ensure-exists" ||
		got.NamedKind != "disk" || got.SizeMiB != 256*1024 {
		t.Errorf("%+v", got)
	}
	// Removing the microVM's own disks leaves it for the next run.
	if own := ownDisks(vm, volumes); !slices.Equal(own, []string{vm + "-0"}) {
		t.Errorf("%v", own)
	}
}

func TestCleanupSelectsEveryOwnDiskAndNoOtherMount(t *testing.T) {
	t.Parallel()
	const vm = "guildbotics-0123456789ab"
	named := func(name string) msb.MountConfig {
		return msb.Mount.NamedWith(name, msb.MountOptions{}, msb.NamedVolumeOptions{Mode: "create", Kind: "disk", SizeMiB: 4096})
	}
	volumes := map[string]msb.MountConfig{
		"/tmp":  named(vm + "-0"),
		"/copy": named(vm + "-7"),
		// A configuration read back omits how the disk was created.
		"/persisted":  msb.Mount.Named(vm+"-12", msb.MountOptions{}),
		"/another-vm": named("guildbotics-abcdef012345-7"),
		"/similar-vm": named("guildbotics-0123456789abcd-7"),
		"/bound":      msb.Mount.Bind(t.TempDir(), msb.MountOptions{}),
		"/scratch":    msb.Mount.Tmpfs(msb.TmpfsOptions{}),
	}
	if got := ownDisks(vm, volumes); !slices.Equal(got, []string{vm + "-0", vm + "-12", vm + "-7"}) {
		t.Errorf("%v", got)
	}
}

func TestAMicroVMWaitsForTheOneStillHoldingItsDisks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		disk := func(guest, name string) Mount {
			return Mount{Guest: guest, QuotaMiB: 4096, Volume: name}
		}
		first, err := holdDisks(t.Context(), []Mount{disk("/a", "fixture-a"), disk("/b", "fixture-b")})
		if err != nil {
			t.Fatal(err)
		}
		// Another disk is free at once; a shared one waits for the stop.
		other, err := holdDisks(t.Context(), []Mount{disk("/c", "fixture-c")})
		if err != nil {
			t.Fatal(err)
		}
		other()
		next := make(chan func())
		go func() {
			release, err := holdDisks(context.Background(), []Mount{disk("/b", "fixture-b")})
			if err != nil {
				t.Error(err)
			}
			next <- release
		}()
		synctest.Wait()
		select {
		case <-next:
			t.Fatal("the disk was held twice")
		default:
		}
		// A waiter that gives up holds nothing.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := holdDisks(ctx, []Mount{disk("/c", "fixture-c"), disk("/b", "fixture-b")}); err == nil {
			t.Fatal("a cancelled wait held the disk")
		}
		again, err := holdDisks(t.Context(), []Mount{disk("/c", "fixture-c")})
		if err != nil {
			t.Fatal(err)
		}
		again()
		first()
		(<-next)()
	})
}

func TestWhatAMicroVMHoldsIsReleasedOnlyOnceItIsRemoved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := &Runtime{}
		m := r.machine("guildbotics-0123456789ab", discard())
		removing, removed := make(chan struct{}), make(chan struct{})
		m.stop = func() {
			close(removing)
			<-removed
		}
		released := make(chan struct{})
		m.release = func() { close(released) }
		go m.Close()
		<-removing
		synctest.Wait()
		if fired(released) {
			t.Fatal("released while the microVM was being removed")
		}
		close(removed)
		synctest.Wait()
		if !fired(released) {
			t.Fatal("not released once removed")
		}
	})
}
