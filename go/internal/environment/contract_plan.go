package environment

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

const (
	// WorkDiskMiB is the capacity of the shared disk with members’
	// clones at one place, build outputs included. The host keeps only what
	// the disk's files use, so it is the most they may grow to.
	WorkDiskMiB uint32 = 256 * 1024
	// BuildCacheQuotaMiB limits the Go build caches and modules of members.
	BuildCacheQuotaMiB uint32 = 8 * 1024

	CheckoutFolderPrefix = "gb-member-clones-"
	// Keep the existing volume namespace so runners can reclaim stale disks.
	CacheFolderPrefix = "gb-member-sccache-"
)

// VolumeKey is the digest of a member's directory on the Hub, which names
// the workspace and the member: the key of its clones' or build cache's disk.
func VolumeKey(path string) string {
	digest := sha256.Sum256([]byte(base.UTF8Lossy([]byte(path))))
	return hex.EncodeToString(digest[:])
}

// CheckoutFolder is the folder holding the clones of a checkout slot.
func CheckoutFolder(key string) string { return CheckoutFolderPrefix + key }

// CacheFolder is the directory with a member's Go build cache: the
// VolumeKey of BuildCacheDir.
func CacheFolder(key string) string { return CacheFolderPrefix + key }

// BuildCacheDir names the Go build results and modules of a member's writable
// commands, so its next clone reuses its dependencies' compilation: one per
// workspace and member, so one member's results never reach another's build.
// They are on the microVM's disk, at GoCacheDir.
func BuildCacheDir(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "build-cache", person, "go-build")
}

func clonesDir(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "clones", person)
}

// cloneMount gives the run its own checkout path at the usual guest path.
func cloneMount(workspace, person string) (vm.Mount, error) {
	guest, err := GuestPath(clonesDir(workspace, person))
	if err != nil {
		return vm.Mount{}, err
	}
	return vm.Mount{Guest: guest, QuotaMiB: WorkDiskMiB}, nil
}

// RejectWindowsTempMounts refuses host sources under Windows' temporary
// directory (localAppData\Temp), which the runtime cannot mount. A private
// mount has no host source and passes.
func RejectWindowsTempMounts(mounts []vm.Mount, windows bool, localAppData string) error {
	if !windows || localAppData == "" {
		return nil
	}
	temp, err := base.NormalizePath(filepath.Join(localAppData, "Temp"), "")
	if err != nil {
		return err
	}
	temporary := protectedNames(temp)
	for _, mount := range mounts {
		if mount.Host == "" {
			continue
		}
		for _, source := range protectedNames(mount.Host) {
			if slices.ContainsFunc(temporary, func(root string) bool { return foldedWithin(source, root) }) {
				return refusal(runtimeKeys+"windows_temp_mount", "path", mount.Host, "temporary", temp)
			}
		}
	}
	return nil
}

// sortMounts orders mounts outermost first, keeping the order of a level.
func sortMounts(mounts []vm.Mount) {
	slices.SortStableFunc(mounts, func(a, b vm.Mount) int { return len(components(a.Guest)) - len(components(b.Guest)) })
}
