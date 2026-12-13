package environment

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/vm"
)

const (
	// CloneQuotaMiB is the capacity of a private working copy: a full workspace
	// build exceeds the runtime's default.
	CloneQuotaMiB uint32 = 16 * 1024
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

// CloneVolume is the named disk with the clones of a place: a runner's
// checkout key, the slot of the Hub's checkout moved from a runner, or the
// VolumeKey of the member's Hub clones.
func CloneVolume(key string) string { return CloneVolumePrefix + key }

// BuildCacheVolume is the named disk with a member's Go build cache: the
// VolumeKey of BuildCacheDir.
func BuildCacheVolume(key string) string { return BuildCacheVolumePrefix + key }

// BuildCacheDir is where a member's writable commands find Go build results,
// so its next clone reuses its dependencies' compilation: one per workspace
// and member, so one member's results never reach another's build.
func BuildCacheDir(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "build-cache", person, "go-build")
}

func clonesDir(workspace, person string) string {
	return filepath.Join(workspace, ".guildbotics", "local", "clones", person)
}

// cloneMount is a writable command's clones: the named disk of the member's
// Hub clones, at their guest path. A read-only command has none: a disk is
// attached to one microVM at a time, and the member's writing command may
// hold it.
func cloneMount(workspace, person string) (vm.Mount, error) {
	clones := clonesDir(workspace, person)
	guest, err := GuestPath(clones)
	if err != nil {
		return vm.Mount{}, err
	}
	return vm.Mount{Guest: guest, QuotaMiB: CloneVolumeMiB, Volume: CloneVolume(VolumeKey(clones))}, nil
}

// ManagedClone is whether cwd is in one of the member's clones on the Hub.
func ManagedClone(workspace, person, cwd string) bool {
	inner, ok := below(cwd, clonesDir(workspace, person))
	return ok && len(inner) > 0 && len(inner[0]) == 64 &&
		!strings.ContainsFunc(inner[0], func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
}

// WorkingDirectory is a local command's working directory: an existing host
// directory outside every protected one.
func WorkingDirectory(cwd string, denied []string) (string, error) {
	cwd, err := base.HostDirectory(cwd, false)
	if err != nil {
		return "", err
	}
	return ValidateSource(cwd, denied, true, false)
}

// covering is the innermost grant whose host directory contains cwd, as
// contains compares them; nil for none.
func covering(grants []vm.Mount, cwd string, contains func(root, path string) bool) *vm.Mount {
	var found *vm.Mount
	for i, grant := range grants {
		if grant.Host != "" && contains(grant.Host, cwd) && (found == nil || depth(grant.Host) >= depth(found.Host)) {
			found = &grants[i]
		}
	}
	return found
}

func readOnlyCwd(cwd string) error { return refusal(runtimeKeys+"read_only_cwd", "path", cwd) }

func hostWithin(root, path string) bool { return within(path, root) }

// excludedBelow are the guest paths of mounts below guest, relative to it.
func excludedBelow(guest string, mounts ...[]vm.Mount) []string {
	var excluded []string
	for _, mount := range slices.Concat(mounts...) {
		if relative, ok := strings.CutPrefix(mount.Guest, guest+"/"); ok && relative != "" {
			excluded = append(excluded, relative)
		}
	}
	return excluded
}

// CopyPlan is the copy of the working directory cwd: never a writable copy
// of a read-only grant that covers it, and without any mount nested in it,
// neither copied nor written back.
func CopyPlan(cwd string, access *Resolved, mounts []vm.Mount, lock string) (*WorktreeCopy, error) {
	source, err := WorkingDirectory(cwd, access.Denied)
	if err != nil {
		return nil, err
	}
	if grant := covering(access.Grants, source, hostWithin); grant != nil && grant.Readonly {
		return nil, readOnlyCwd(source)
	}
	guest, err := GuestPath(source)
	if err != nil {
		return nil, err
	}
	excluded := append([]string{".git", ".guildbotics"}, excludedBelow(guest, mounts, access.Grants)...)
	slices.Sort(excluded)
	return NewWorktreeCopy(source, guest, slices.Compact(excluded), lock)
}

// ClientDirectory protects the source of a client's command where the
// client has no workspace: the home's credential stores and the registered
// workspaces' state.
func ClientDirectory(cwd, home string, registered []string) error {
	access := &Resolved{}
	for _, name := range sensitive {
		access.Denied = append(access.Denied, protectedNames(filepath.Join(home, name))...)
	}
	for _, workspace := range registered {
		access.Denied = append(access.Denied, protectedNames(filepath.Join(workspace, ".guildbotics"))...)
	}
	return ValidateClientName(cwd, access, false)
}

// clientContains compares names as the client's filesystem does: macOS and
// Windows ignore case and Unicode composition.
func clientContains(root, path string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return foldedWithin(path, root)
	}
	return within(path, root)
}

// ValidateClientName checks a client's working directory by name alone,
// without reading the client's filesystem: absolute, nameable inside the
// microVM, overlapping nothing protected, and for a writing command not in
// a read-only grant.
func ValidateClientName(cwd string, access *Resolved, readOnly bool) error {
	if !filepath.IsAbs(cwd) {
		return refusal(runtimeKeys+"not_absolute_path", "path", cwd)
	}
	cwd, err := base.NormalizePath(cwd, "")
	if err != nil {
		return err
	}
	if _, err := GuestPath(cwd); err != nil {
		return err
	}
	for _, protected := range access.Denied {
		if clientContains(protected, cwd) || clientContains(cwd, protected) {
			return exposes(cwd, protected)
		}
	}
	if grant := covering(access.Grants, cwd, clientContains); !readOnly && grant != nil && grant.Readonly {
		return readOnlyCwd(cwd)
	}
	return nil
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

// Plan is where a command works in its microVM, what is mounted there, and
// the copy of its working directory, if it has one.
type Plan struct {
	Cwd    string
	Mounts []vm.Mount
	Copy   *WorktreeCopy
}

// sortMounts orders mounts outermost first, keeping the order of a level.
func sortMounts(mounts []vm.Mount) {
	slices.SortStableFunc(mounts, func(a, b vm.Mount) int { return len(components(a.Guest)) - len(components(b.Guest)) })
}

// ReceivedPlan is the plan of a client's command, compared by the client's
// spelling of its working directory without opening it: a guest path when
// remote. The client's copy shadows only its working directory, never a
// mount the runtime owns.
func ReceivedPlan(workspace, person, cwd string, access *Resolved, mounts []vm.Mount, readOnly, remote bool,
	upload *WorktreeUpload, returned *WorktreeReturned) (*Plan, error) {
	if remote {
		if slices.ContainsFunc(strings.Split(cwd, "/"), func(name string) bool { return name == "." || name == ".." }) {
			return nil, refusal(runtimeKeys+"unnormalized_path", "path", cwd)
		}
	} else {
		client := *access
		if ManagedClone(workspace, person, cwd) {
			state := filepath.Join(workspace, ".guildbotics")
			client.Denied = slices.DeleteFunc(slices.Clone(access.Denied), func(p string) bool { return p == state })
		}
		if err := ValidateClientName(cwd, &client, readOnly); err != nil {
			return nil, err
		}
		normalized, err := base.NormalizePath(cwd, "")
		if err != nil {
			return nil, err
		}
		cwd = normalized
	}
	guest, err := GuestPath(cwd)
	if err != nil {
		return nil, err
	}
	mounts = slices.DeleteFunc(slices.Clone(mounts), func(m vm.Mount) bool { return m.Guest == guest && m.Host == "" })
	for _, mount := range mounts {
		if within(cwd, mount.Guest) && !slices.Contains(access.Grants, mount) {
			return nil, refusal(runtimeKeys+"copy_overlaps_mount", "path", cwd, "mount", mount.Guest)
		}
	}
	if !readOnly {
		clones, err := cloneMount(workspace, person)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, clones)
	}
	mounts = slices.DeleteFunc(mounts, func(m vm.Mount) bool { return m.Guest == guest })
	excluded := append([]string{".guildbotics"}, excludedBelow(guest, mounts)...)
	private := vm.Mount{Guest: guest}
	if !readOnly {
		private.QuotaMiB = CloneQuotaMiB
	}
	mounts = append(mounts, private)
	var copied *WorktreeCopy
	switch {
	case readOnly && upload != nil:
		return nil, refusal(runtimeKeys + "read_only_upload")
	case !readOnly && upload == nil:
		return nil, refusal(runtimeKeys+"missing_worktree", "path", cwd)
	case !readOnly:
		if err := upload.Validate(); err != nil {
			return nil, err
		}
		for _, file := range upload.Files {
			if err := ValidateReceivedName(file.Path, excluded); err != nil {
				return nil, err
			}
		}
		copied = ReceivedWorktreeCopy(guest, upload, returned)
		copied.Excluded = excluded
	}
	sortMounts(mounts)
	return &Plan{Cwd: guest, Mounts: mounts, Copy: copied}, nil
}

// LocalPlan resolves what a command on the device may write once, so a copy
// cannot bypass a mounted grant: in a writable grant it works there; else a
// writing command works in a copy of cwd, and a read-only one in a private
// directory unless a mount is at cwd.
func LocalPlan(workspace, person, cwd string, access *Resolved, mounts []vm.Mount, lock string, readOnly bool) (*Plan, error) {
	cwd, err := base.HostDirectory(cwd, readOnly)
	if err != nil {
		return nil, err
	}
	guest, err := GuestPath(cwd)
	if err != nil {
		return nil, err
	}
	mounts = slices.DeleteFunc(slices.Clone(mounts), func(m vm.Mount) bool { return m.Guest == guest && m.Host == "" })
	if !readOnly {
		clones, err := cloneMount(workspace, person)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(mounts, func(m vm.Mount) bool { return m.Guest == clones.Guest }) {
			mounts = append(mounts, clones)
		}
	}
	grant := covering(access.Grants, cwd, hostWithin)
	if !readOnly && grant != nil && grant.Readonly {
		return nil, readOnlyCwd(cwd)
	}
	var copied *WorktreeCopy
	if !readOnly && grant == nil {
		if copied, err = CopyPlan(cwd, access, mounts, lock); err != nil {
			return nil, err
		}
	}
	if copied != nil || readOnly && !slices.ContainsFunc(mounts, func(m vm.Mount) bool { return m.Guest == guest }) {
		private := vm.Mount{Guest: guest}
		if !readOnly {
			private.QuotaMiB = CloneQuotaMiB
		}
		mounts = append(mounts, private)
	}
	sortMounts(mounts)
	return &Plan{Cwd: guest, Mounts: mounts, Copy: copied}, nil
}
