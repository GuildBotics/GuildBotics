package membergit

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/environment"
)

// retiredCheckout prefixes the records of a runner's checkout the Hub no
// longer keeps, until its clones are deleted.
const retiredCheckout = ".retired-"

// Volumes are the microVM runtime's named disks.
type Volumes interface {
	Home() string
	VolumeKeys(ctx context.Context, prefix string) ([]string, error)
	RemoveVolume(ctx context.Context, name string) error
}

// runnerCheckoutGroups are the directories of runner checkout records of
// every member of the workspace whose managed directory is area. A link among
// them is left alone.
func runnerCheckoutGroups(area base.Area) []string {
	var groups []string
	members, _ := area.ReadDir(filepath.Join(string(area), "local", "member_git"))
	for _, member := range members {
		if !member.IsDir() {
			continue
		}
		root := filepath.Join(string(area), "local", "member_git", member.Name(), runnerCheckouts)
		entries, _ := area.ReadDir(root)
		for _, entry := range entries {
			if entry.IsDir() {
				groups = append(groups, filepath.Join(root, entry.Name()))
			}
		}
	}
	return groups
}

func checkoutHash(name string) bool {
	_, err := hex.DecodeString(name)
	return len(name) == 64 && err == nil && strings.ToLower(name) == name
}

// StageRunnerCheckoutCollection retires, in workspace, the records of the
// runner checkouts keep does not name: they stay until their clones are
// deleted (RemoveRetiredRunnerCheckouts).
func StageRunnerCheckoutCollection(log *slog.Logger, workspace string, keep map[string]bool) {
	area := base.WorkspaceArea(workspace)
	for _, group := range runnerCheckoutGroups(area) {
		key := filepath.Base(group)
		if !checkoutHash(key) || keep[key] {
			continue
		}
		if err := retireRunnerCheckout(area, group, key); err != nil {
			log.Warn("cannot retire member runner checkout", "error", err)
		}
	}
}

func retireRunnerCheckout(area base.Area, records, key string) error {
	retired := filepath.Join(filepath.Dir(records), retiredCheckout+key)
	// Upkeep may be deleting the previous generation outside the placement
	// lock.
	if _, err := area.Stat(retired); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return area.Rename(records, retired)
}

// RemoveRetiredRunnerCheckouts deletes the clones of the checkouts the Hub
// no longer keeps, then their records. Only a checkout the Hub (hub, as
// placements name it) took over from a runner has clones here: a disk of
// volumes named by the checkout's slot. Remote clones live on their
// runner. Upkeep calls it after releasing the placement and runner
// registry locks.
func RemoveRetiredRunnerCheckouts(ctx context.Context, log *slog.Logger, workspace, hub string, volumes Volumes) {
	type retired struct{ key, records string }
	var found []retired
	area := base.WorkspaceArea(workspace)
	for _, group := range runnerCheckoutGroups(area) {
		if key, ok := strings.CutPrefix(filepath.Base(group), retiredCheckout); ok && checkoutHash(key) {
			found = append(found, retired{key, group})
		}
	}
	if len(found) == 0 {
		return
	}
	slots, err := environment.MemberFolderKeys(volumes, environment.CheckoutFolderPrefix)
	if err != nil {
		log.Warn("cannot list member clones for retired runner checkouts", "error", err)
		return
	}
	for _, checkout := range found {
		// A checkout placed again at the same slot owns the disk now.
		_, err := area.Stat(filepath.Join(filepath.Dir(checkout.records), checkout.key))
		placedAgain := err == nil
		var removed error
		for _, slot := range slots {
			if !placedAgain && RunnerCheckoutKey(hub, slot) == checkout.key {
				removed = errors.Join(removed, environment.RemoveMemberFolder(ctx, volumes, environment.CheckoutFolder(slot)))
			}
		}
		if removed == nil {
			removed = area.RemoveAll(checkout.records)
		}
		if removed != nil {
			log.Warn("cannot remove retired member runner checkout", "error", removed)
		}
	}
}
