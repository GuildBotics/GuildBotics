package environment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Only names are kept on the host. The existing checkout and cache collectors
// decide when a name can go. The VM that owns the disk reclaims its blocks.
type memberVolumes interface {
	Home() string
	VolumeKeys(context.Context, string) ([]string, error)
	RemoveVolume(context.Context, string) error
}

// RetireMemberDisks discards pre-sharing disks, including numbered caches.
// New checkouts start from the branch already pushed to the code host.
func RetireMemberDisks(ctx context.Context, runtime memberVolumes) error {
	for _, prefix := range []string{CheckoutFolderPrefix, CacheFolderPrefix} {
		keys, err := runtime.VolumeKeys(ctx, prefix)
		if err != nil {
			return err
		}
		for _, key := range keys {
			if err := runtime.RemoveVolume(ctx, prefix+key); err != nil {
				return err
			}
		}
	}
	return nil
}

func folderRoot(runtime memberVolumes) string {
	return filepath.Join(runtime.Home(), "claude-folders")
}

func MemberFolderKeys(runtime memberVolumes, prefix string) ([]string, error) {
	var keys []string
	root := folderRoot(runtime)
	matches, err := folderNames(root, prefix)
	if err != nil {
		return nil, err
	}
	for _, m := range matches {
		keys = append(keys, strings.TrimPrefix(filepath.Base(m), prefix))
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

func folderNames(root, prefix string) ([]string, error) {
	contracts, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, contract := range contracts {
		if !contract.IsDir() {
			continue
		}
		dir := filepath.Join(root, contract.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if strings.HasPrefix(f.Name(), prefix) {
				names = append(names, filepath.Join(dir, f.Name()))
			}
		}
	}
	return names, nil
}

func RemoveMemberFolder(ctx context.Context, runtime memberVolumes, name string) error {
	root := folderRoot(runtime)
	lock, err := waitClaudeLock(ctx, root, "folders.lock")
	if err != nil {
		return err
	}
	defer lock.Release()
	names, err := folderNames(root, name)
	if err != nil {
		return err
	}
	for _, path := range names {
		if filepath.Base(path) != name {
			continue
		}
		if err := os.Rename(path, filepath.Join(filepath.Dir(path), "remove-"+VolumeKey(name))); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (s *sharedVM) track(ctx context.Context, name string) error {
	if filepath.Base(name) != name {
		return errInvalidPath
	}
	if err := os.MkdirAll(s.folders, 0700); err != nil {
		return err
	}
	lock, err := waitClaudeLock(ctx, filepath.Dir(s.folders), "folders.lock")
	if err != nil {
		return err
	}
	defer lock.Release()
	key := VolumeKey(name)
	if _, err := os.Lstat(filepath.Join(s.folders, "remove-"+key)); err == nil {
		busy, err := s.reclaim(ctx, key)
		if err != nil {
			return err
		}
		if busy {
			return ErrRunActive
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(filepath.Join(s.folders, name), os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return file.Close()
}

func (s *sharedVM) collect(ctx context.Context) error {
	files, err := os.ReadDir(s.folders)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range files {
		key, retired := strings.CutPrefix(f.Name(), "remove-")
		if !retired || len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
			continue
		}
		if _, err := s.reclaim(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

func (s *sharedVM) reclaim(ctx context.Context, key string) (busy bool, err error) {
	out, err := s.Capture(ctx, []string{"sh", "-ec", areaScript, "sh", "remove", key}, nil, nil, setupLimit)
	if err != nil || len(out) > 0 {
		return len(out) > 0, err
	}
	err = os.Remove(filepath.Join(s.folders, "remove-"+key))
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return false, err
}

// A former conversation disk is the login name followed by a SHA-256 key.
// Keep the unsuffixed login and shared work and cache disks.
func (g MicroVM) retireConversations(ctx context.Context, login string) error {
	keys, err := g.Runtime.VolumeKeys(ctx, login+"-")
	if err != nil {
		return err
	}
	for _, key := range keys {
		if len(key) == 64 && strings.Trim(key, "0123456789abcdef") == "" {
			if err := g.Runtime.RemoveDisk(ctx, login+"-"+key); err != nil {
				return err
			}
		}
	}
	return nil
}
