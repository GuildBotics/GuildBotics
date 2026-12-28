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
	VolumeKeys(context.Context, string) ([]string, error)
	RemoveVolume(context.Context, string) error
}

func folderRoot(runtime memberVolumes) string {
	if r, ok := runtime.(interface{ Home() string }); ok {
		return filepath.Join(r.Home(), "claude-folders")
	}
	return ""
}

func MemberVolumeKeys(ctx context.Context, runtime memberVolumes, prefix string) ([]string, error) {
	keys, err := runtime.VolumeKeys(ctx, prefix)
	root := folderRoot(runtime)
	if err != nil || root == "" {
		return keys, err
	}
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

func RemoveMemberVolume(ctx context.Context, runtime memberVolumes, name string) error {
	if err := runtime.RemoveVolume(ctx, name); err != nil {
		return err
	}
	root := folderRoot(runtime)
	if root == "" {
		return nil
	}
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

func (s *sharedClaude) track(ctx context.Context, name string) error {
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

func (s *sharedClaude) collect(ctx context.Context) error {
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

func (s *sharedClaude) reclaim(ctx context.Context, key string) (busy bool, err error) {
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
// The unsuffixed login and other tools' checkout disks stay where they are.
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
