package environment

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

const (
	// CloneVolumeMiB is the capacity of the named disk with a member's
	// clones at one place, build outputs included. The host keeps only what
	// the disk's files use, so it is the most they may grow to.
	CloneVolumeMiB uint32 = 256 * 1024
	// BuildCacheQuotaMiB limits the member's Go build cache.
	BuildCacheQuotaMiB uint32 = 8 * 1024

	CloneVolumePrefix = "gb-member-clones-"
	// Keep the existing volume namespace so runners can reclaim stale disks.
	BuildCacheVolumePrefix = "gb-member-sccache-"
)

// VolumeKey is the digest of a member's directory on the Hub, which names
// the workspace and the member: the key of its clones' or build cache's disk.
func VolumeKey(path string) string {
	digest := sha256.Sum256([]byte(base.UTF8Lossy([]byte(path))))
	return hex.EncodeToString(digest[:])
}

// CloneVolume is the named disk with the clones of a checkout slot.
func CloneVolume(key string) string { return CloneVolumePrefix + key }

// BuildCacheVolume is the named disk with a member's Go build cache: the
// VolumeKey of BuildCacheDir.
func BuildCacheVolume(key string) string { return BuildCacheVolumePrefix + key }

// BuildCacheOwner is the key of the member who owns this cache disk.
func BuildCacheOwner(key string) string {
	owner, _, _ := strings.Cut(key, "-")
	return owner
}

// LegacyCloneKey identifies a per-member clone disk from before checkouts had their own disks.
func LegacyCloneKey(workspace, person string) string {
	return VolumeKey(clonesDir(workspace, person))
}

// BuildCacheDir is where a member's writable commands find Go build results,
// so its next clone reuses its dependencies' compilation: one per workspace
// and member, so one member's results never reach another's build.
func BuildCacheDir(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "build-cache", person, "go-build")
}

func clonesDir(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "clones", person)
}

// cloneMount gives the run its own clone disk at the usual guest path.
func cloneMount(workspace, person string) (vm.Mount, error) {
	guest, err := GuestPath(clonesDir(workspace, person))
	if err != nil {
		return vm.Mount{}, err
	}
	return vm.Mount{Guest: guest, QuotaMiB: CloneVolumeMiB}, nil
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
