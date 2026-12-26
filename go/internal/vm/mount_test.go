package vm

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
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

type destroyedVMs struct {
	sync.Mutex
	names []string
}

// holding is a runtime on home whose microVMs go when destroyed, telling which.
func holding(home string, destroyed *destroyedVMs, err error) *Runtime {
	return &Runtime{home: home, storage: &bootStorage{destroy: func(_ context.Context, name string) error {
		destroyed.Lock()
		defer destroyed.Unlock()
		destroyed.names = append(destroyed.names, name)
		return err
	}}}
}

func TestAMicroVMWaitsForTheOneStillHoldingItsDisksInAnyProcess(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		disk := func(guest, name string) Mount {
			return Mount{Guest: guest, QuotaMiB: 4096, Volume: name}
		}
		home := t.TempDir()
		var destroyed destroyedVMs
		// The lock belongs to the open file: two runtimes on one home contend
		// as two processes do.
		r, other := holding(home, &destroyed, os.ErrNotExist), holding(home, &destroyed, os.ErrNotExist)
		first, err := r.holdDisks(t.Context(), "vm-1", []Mount{disk("/a", "fixture-a"), disk("/b", "fixture-b")})
		if err != nil {
			t.Fatal(err)
		}
		// Another disk is free at once; a shared one waits for the stop.
		free, err := other.holdDisks(t.Context(), "vm-2", []Mount{disk("/c", "fixture-c")})
		if err != nil {
			t.Fatal(err)
		}
		free()
		next := make(chan func())
		go func() {
			list := []Mount{disk("/b", "fixture-b")}
			release, err := other.holdDisks(context.Background(), "vm-3", list)
			if err != nil || list[0].Volume != "fixture-b" {
				t.Error(list[0].Volume, err)
			}
			next <- release
		}()
		// A waiter that gives up holds nothing.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := other.holdDisks(ctx, "vm-4", []Mount{disk("/c", "fixture-c"), disk("/b", "fixture-b")}); err == nil {
			t.Fatal("a cancelled wait held the disk")
		}
		select {
		case <-next:
			t.Fatal("the disk was held twice")
		default:
		}
		again, err := r.holdDisks(t.Context(), "vm-5", []Mount{disk("/c", "fixture-c")})
		if err != nil {
			t.Fatal(err)
		}
		again()
		destroyed.Lock()
		removed := slices.Contains(destroyed.names, "vm-1")
		destroyed.Unlock()
		if removed {
			t.Fatal("the microVM that holds the disk was removed")
		}
		first()
		(<-next)()
	})
}

func TestADiskIsHeldOnlyOnceTheMicroVMAnEndedProcessLeftOnItIsGone(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	disk := []Mount{{Guest: "/a", Volume: "fixture-a"}}
	var destroyed destroyedVMs
	crashed, err := holding(home, &destroyed, nil).holdDisks(t.Context(), "vm-left", disk)
	if err != nil {
		t.Fatal(err)
	}
	// The end of a process frees its locks, whatever became of its microVM.
	crashed()
	if _, err := holding(home, &destroyed, errors.New("the microVM is busy")).holdDisks(t.Context(), "vm-2", disk); err == nil {
		t.Fatal("held a disk the microVM left there may still have")
	}
	release, err := holding(home, &destroyed, nil).holdDisks(t.Context(), "vm-3", disk)
	if err != nil {
		t.Fatal(err)
	}
	release()
	// Where any disk will do, the next one is taken instead.
	pool := []Mount{{Guest: "/a", Volume: "fixture-a", VolumePool: true}}
	free, err := holding(home, &destroyedVMs{}, errors.New("the microVM is busy")).holdDisks(t.Context(), "vm-4", pool)
	if err != nil || pool[0].Volume != "fixture-a-2" {
		t.Fatalf("%q %v", pool[0].Volume, err)
	}
	free()
	if !slices.Equal(destroyed.names, []string{"vm-left", "vm-left"}) {
		t.Errorf("destroyed %q", destroyed.names)
	}
}

func TestAMicroVMWhoseSetupFailsDoesNotStart(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		setup []string
		code  int
		key   string
	}{
		"no setup":     {nil, 0, ""},
		"a setup":      {[]string{"fixture-setup"}, 0, ""},
		"a failed one": {[]string{"fixture-setup"}, 1, runtimeKeys + "setup_failed"},
	} {
		var ran []string
		err := setUp(test.setup, func(argv []string) (int, string, error) {
			ran = append(ran, argv[0])
			if argv[0] == "fixture-setup" {
				return test.code, "bwrap is missing\n", nil
			}
			return 0, "", nil
		})
		key := ""
		if f, ok := errors.AsType[*Failure](err); ok {
			key = f.Key
			if !strings.Contains(f.Text("en"), "bwrap is missing") {
				t.Errorf("%s: %s", name, f.Text("en"))
			}
		}
		if key != test.key || !slices.Equal(ran, append([]string{"sh"}, test.setup...)) {
			t.Errorf("%s: %q after %q", name, key, ran)
		}
	}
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
	var destroyed destroyedVMs
	r := holding(t.TempDir(), &destroyed, os.ErrNotExist)
	take := func(run []Mount) func() {
		t.Helper()
		release, err := r.holdDisks(t.Context(), "fixture-guest", run)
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
