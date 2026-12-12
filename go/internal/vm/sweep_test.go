package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"guildbotics/go/internal/base"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

// names are the entries of dir, sorted.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func touch(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyStaleDisksOfMicroVMsAndTheNameLocksOfGoneOnesAreRemoved(t *testing.T) {
	t.Parallel()
	volumes := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old, recent := now.Add(-staleAfter-time.Second), now.Add(-time.Minute)
	const (
		stale    = "guildbotics-0123456789ab-0"
		fresh    = "guildbotics-0123456789ac-0"
		directed = "guildbotics-0123456789ad-0"
		orphan   = "guildbotics-0123456789ae-1"
		held     = "guildbotics-0123456789af-0"
		stored   = "guildbotics-0123456789b0-0"
		job      = "bv-job-att_01-0"
		shared   = "guildbotics-shared-test-1"
		// The disks of a microVM a crash left, of one that runs, of one
		// whose state cannot be read, and of one that cannot be removed.
		crashed = "guildbotics-0123456789b2-0"
		running = "guildbotics-0123456789b3-0"
		unread  = "guildbotics-0123456789b4-0"
		kept    = "guildbotics-0123456789b5-0"
	)
	listed := []storedVolume{
		{stale, true, old}, {fresh, true, recent}, {directed, false, old},
		{job, true, old}, {shared, true, old}, {"guildbotics-0123456789b1-0", true, time.Time{}},
		{crashed, true, old}, {running, true, old}, {unread, true, old}, {kept, true, old},
	}
	for _, v := range listed {
		if err := os.MkdirAll(filepath.Join(volumes, v.name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// What lost its catalog row keeps its storage, and its name.
	if err := os.MkdirAll(filepath.Join(volumes, stored), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{stale, fresh, directed, orphan, held, stored, job, shared, crashed, running, unread, kept} {
		touch(t, filepath.Join(volumes, ".locks", name+".lock"), old)
	}
	holder, err := base.TryLock(filepath.Join(volumes, ".locks", held+".lock"))
	if err != nil || holder == nil {
		t.Fatal(holder, err)
	}
	defer holder.Release()
	// A disk is not removed while its microVM is there.
	machines := map[string]msb.SandboxStatus{"guildbotics-0123456789b2": msb.SandboxStatusCrashed,
		"guildbotics-0123456789b3": msb.SandboxStatusRunning, "guildbotics-0123456789b5": msb.SandboxStatusStopped}
	var removed, destroyed []string
	store := volumeStore{
		list: func(context.Context) ([]storedVolume, error) { return listed, nil },
		// Unlike the runtime, the stand-in removes a disk whatever holds it.
		remove: func(_ context.Context, name string) error {
			removed = append(removed, name)
			return os.RemoveAll(filepath.Join(volumes, name))
		},
		status: func(_ context.Context, name string) (msb.SandboxStatus, error) {
			if name+"-0" == unread {
				return "", errors.New("the runtime's database is busy")
			}
			if status, ok := machines[name]; ok {
				return status, nil
			}
			return "", os.ErrNotExist
		},
		destroy: func(_ context.Context, name string) error {
			if name+"-0" == kept {
				return errors.New("the microVM is busy")
			}
			destroyed = append(destroyed, name)
			delete(machines, name)
			return nil
		},
	}
	removeStaleDisks(t.Context(), store, volumes, now, discard())
	if !slices.Equal(removed, []string{stale, crashed}) || !slices.Equal(destroyed, []string{"guildbotics-0123456789b2"}) {
		t.Errorf("removed %q, destroyed %q", removed, destroyed)
	}
	want := []string{fresh, directed, held, stored, job, shared, running, unread, kept}
	for i, name := range want {
		want[i] = name + ".lock"
	}
	slices.Sort(want)
	if got := names(t, filepath.Join(volumes, ".locks")); !slices.Equal(got, want) {
		t.Errorf("locks left: %q", got)
	}
}

func TestOnlyStaleClonesThatNoMicroVMUsesAreRemoved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Now()
	old := now.Add(-staleAfter - time.Second)
	const live = "guildbotics-0123456789ac"
	for name, at := range map[string]time.Time{
		"guildbotics-0123456789aa.raw":           old,
		"guildbotics-0123456789ab" + cloneSuffix: old, live + cloneSuffix: old,
		"guildbotics-0123456789ad" + cloneSuffix: now.Add(-time.Minute),
		"guildbotics-shared" + cloneSuffix:       old, "guildbotics-0123456789ae.img": old,
	} {
		touch(t, filepath.Join(dir, name), at)
	}
	removeStaleClones(dir, func(name string) bool { return name == live }, now, discard())
	want := []string{"guildbotics-0123456789ac" + cloneSuffix, "guildbotics-0123456789ad" + cloneSuffix,
		"guildbotics-0123456789ae.img", "guildbotics-shared" + cloneSuffix}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Errorf("left %q", got)
	}
}
