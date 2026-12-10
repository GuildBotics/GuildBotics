package environment

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"guildbotics/go/internal/vm"
)

func TestLinksAreMadeInTheMicroVMHomeWithTheirDirectories(t *testing.T) {
	t.Parallel()
	for link, want := range map[Link]string{
		{Name: "Documents/GuildBotics", Target: "/Users/me/Documents/GuildBotics"}: "mkdir -p -- /opt/guildbotics/home/Documents\nln -sT -- /Users/me/Documents/GuildBotics /opt/guildbotics/home/Documents/GuildBotics",
		{Name: ".cache/uv", Target: "/c/Users/me/.cache/my uv"}:                    "mkdir -p -- /opt/guildbotics/home/.cache\nln -sT -- '/c/Users/me/.cache/my uv' /opt/guildbotics/home/.cache/uv",
	} {
		if got := linkScript(link); got != want {
			t.Errorf("%q", got)
		}
	}
}

func TestCancellingBeforeWriteBackLeavesTheHostCopyUntouched(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	c, err := NewWorktreeCopy(root, "/work", nil, filepath.Join(t.TempDir(), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	changes := []byte(`{"path":"new-file","content":"b2s="}`)
	var cancelled RunCancellation
	cancelled.Cancel()
	cancelledFailure := func(err error) bool {
		f, ok := err.(*vm.Failure)
		return ok && f.Key == "app_api.errors.command_cancelled_by_user"
	}
	if err := returnWorktree(t.Context(), c, nil, changes, cancelled.Finish); !cancelledFailure(err) {
		t.Errorf("%v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "new-file")); err == nil {
		t.Error("a cancelled run wrote back")
	}
	upload, err := CaptureWorktreeUpload(clientGit(t), t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	uploaded := ReceivedWorktreeCopy("/work", upload, &WorktreeReturned{})
	if err := returnWorktree(t.Context(), uploaded, nil, changes, cancelled.Finish); !cancelledFailure(err) {
		t.Errorf("%v", err)
	}
	if _, ok := uploaded.Returned.Get(); ok {
		t.Error("a cancelled run returned its changes")
	}
	var finishing RunCancellation
	if err := returnWorktree(t.Context(), c, nil, changes, func() bool {
		if !finishing.Finish() || finishing.Cancel() {
			t.Error("a finishing run was cancelled")
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "new-file")); string(got) != "ok" {
		t.Errorf("%q", got)
	}
}

func TestAWorktreeTheHostCopiesIsBoundReadOnlyWhereTheGuestCopiesItFrom(t *testing.T) {
	t.Parallel()
	given := []vm.Mount{{Guest: "/work", QuotaMiB: CloneQuotaMiB}}
	copied := bootOf(Entry{Boot: vm.Boot{Mounts: given}, Worktree: &WorktreeCopy{Host: "/host/work", Guest: "/work"}})
	if want := append(slices.Clone(given), vm.Mount{Guest: WorktreeSource, Host: "/host/work", Readonly: true}); !slices.Equal(copied.Mounts, want) {
		t.Errorf("mounts %+v", copied.Mounts)
	}
	if len(given) != 1 {
		t.Errorf("the entry's mounts changed: %+v", given)
	}
	// An upload is the client's: nothing of the host is bound for it.
	uploaded := bootOf(Entry{Boot: vm.Boot{Mounts: given}, Worktree: &WorktreeCopy{Guest: "/work", Upload: &WorktreeUpload{}}})
	if !slices.Equal(uploaded.Mounts, given) {
		t.Errorf("mounts %+v", uploaded.Mounts)
	}
}
