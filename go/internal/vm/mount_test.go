package vm

import (
	"context"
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

func TestConcurrentMicroVMsReuseTheFirstFreeDiskInTheirBuildCachePool(t *testing.T) {
	t.Parallel()
	mount := func(name string) []Mount {
		return []Mount{{Guest: "/cache", QuotaMiB: 4096, Volume: name, VolumePool: true}}
	}
	names := func(run []Mount) string { return mounts("fixture-guest", run, ScratchMiB)["/cache"].Named }
	first, second, peer := mount("fixture-cache"), mount("fixture-cache"), mount("fixture-peer-cache")
	take := func(run []Mount) func() {
		t.Helper()
		release, err := holdDisks(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	freeFirst := take(first)
	freeSecond := take(second)
	defer freeSecond()
	freePeer := take(peer)
	defer freePeer()
	if names(first) != "fixture-cache" || names(second) != "fixture-cache-2" || names(peer) != "fixture-peer-cache" {
		t.Fatalf("wrong cache disks: %q %q %q", names(first), names(second), names(peer))
	}
	freeFirst()
	next := mount("fixture-cache")
	defer take(next)()
	if names(next) != names(first) {
		t.Fatalf("the next run did not reuse %q: %q", names(first), names(next))
	}
}
