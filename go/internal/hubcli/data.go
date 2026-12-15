package hubcli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/ops/auth"
	"guildbotics/go/internal/workspace"
)

const (
	backupCodeHost = "code-host"
	backupManifest = "manifest.json"
)

type backup struct {
	Version int      `json:"version"`
	Roots   []string `json:"roots"`
}

type dataRoots struct {
	Files, Locations []string
}

func (e cliEntry) hubData(ctx context.Context, action string, cmd hubDataArguments) error {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	if action == "backup" {
		return e.backup(ctx, data, cmd.Backup.To, cmd.Backup.WithoutCIFiles)
	}
	if action == "restore" {
		return e.restore(ctx, cmd.Restore.From, cmd.Restore.DataDir)
	}
	var archive string
	switch action {
	case "check":
		archive = cmd.Check.DataDir
	case "upgrade":
		archive = cmd.Upgrade.DataDir
	case "reindex":
		archive = cmd.Reindex.DataDir
	}
	if archive == "" {
		lock, err := base.TryLock(filepath.Join(data, protocol.LockFile))
		if err != nil {
			return err
		}
		if lock == nil {
			return e.textError("already_running")
		}
		defer lock.Release()
	}
	codeHost := filepath.Join(archive, backupCodeHost)
	if archive == "" {
		codeHost, err = codeHostDirectory(data)
		if err != nil {
			return err
		}
	}
	if action == "transfer-key" || action == "export" || action == "import" {
		return e.transfer(ctx, action, data, codeHost, cmd)
	}
	if action == "relocate" {
		return e.relocate(data, codeHost, *cmd.Relocate)
	}
	if action == "reindex" {
		if archive != "" {
			if _, err := archivedRoots(e.language, archive); err != nil {
				return err
			}
		}
		return branvil.Reindex(codeHost, e.stdout)
	}
	var roots dataRoots
	if archive != "" {
		roots, err = archivedRoots(e.language, archive)
	} else {
		roots, err = liveRoots(data)
	}
	if err != nil {
		return err
	}
	localEdits, err := checkRecords(e.language, roots.Files, action == "upgrade")
	if err != nil {
		return err
	}
	if action == "upgrade" {
		migration, err := planWorkspaceMigration(roots)
		if err != nil {
			return err
		}
		device := config.DeviceKey{MachineRoot: filepath.Dir(data), Keychain: e.keys(filepath.Dir(data), e.language)}
		if err := upgradeIdentity(roots.Files[0], device); err != nil {
			return err
		}
		if err := migration.discardIndexes(); err != nil {
			return err
		}
		if err := branvil.Upgrade(codeHost, e.stdout); err != nil {
			return err
		}
		if err := branvil.BindExecutionRoots(codeHost, migration.roots); err != nil {
			return err
		}
		if err := migration.apply(); err != nil {
			return err
		}
		if err := replaceRecords(localEdits); err != nil {
			return err
		}
		if _, err := checkRecords(e.language, roots.Files, false); err != nil {
			return err
		}
	}
	return branvil.Check(codeHost, e.stdout)
}

func (e cliEntry) backup(ctx context.Context, data, to string, excludeCI bool) error {
	roots, err := liveRoots(data)
	if err != nil {
		return err
	}
	dest, err := base.HostDirectory(to, true)
	if err != nil {
		return err
	}
	for _, root := range roots.Files {
		if withinPath(dest, filepath.Join(root, ".guildbotics")) {
			return errors.New("backup destination is inside source data")
		}
	}
	if err := createEmpty(dest, "backup"); err != nil {
		return err
	}
	hub, token, err := e.localOwner(ctx, data)
	if err != nil {
		return err
	}
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return err
	}
	if err := auth.BackupRegistrations(data, dest, port, time.Now()); err != nil {
		return err
	}
	if err := branvil.RequestBackup(ctx, hub, token, filepath.Join(dest, backupCodeHost), excludeCI); err != nil {
		return err
	}
	if err := copyLocked(roots.Files, dest); err != nil {
		return err
	}
	return writeBackupManifest(dest, roots.Locations)
}

func (e cliEntry) restore(ctx context.Context, from, to string) error {
	roots, err := archivedRoots(e.language, from)
	if err != nil {
		return err
	}
	target, err := base.HostDirectory(to, true)
	if err != nil {
		return err
	}
	if withinPath(target, from) || withinPath(from, target) {
		return errors.New("restore destination overlaps the backup")
	}
	if err := createEmpty(target, "restore"); err != nil {
		return err
	}
	parent := filepath.Dir(target)
	stage, err := os.MkdirTemp(parent, ".guildbotics-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return err
	}
	if err := auth.RestoreRegistrations(from, stage, port); err != nil {
		return err
	}
	files := make([]string, len(roots.Files))
	for i, source := range roots.Files {
		files[i] = filepath.Join(stage, strconv.Itoa(i))
		if _, err := copyRecords(source, files[i]); err != nil {
			return err
		}
	}
	localEdits, err := checkRecords(e.language, files, true)
	if err != nil {
		return err
	}
	migration, err := planWorkspaceMigration(dataRoots{Files: files, Locations: roots.Locations})
	if err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	codeHost := filepath.Join(stage, backupCodeHost)
	var restored bytes.Buffer
	if err := branvil.Restore(ctx, filepath.Join(from, backupCodeHost), codeHost, git, &restored); err != nil {
		return err
	}
	if err := branvil.BindExecutionRoots(codeHost, migration.roots); err != nil {
		return err
	}
	if err := migration.apply(); err != nil {
		return err
	}
	if err := replaceRecords(localEdits); err != nil {
		return err
	}
	if err := writeBackupManifest(stage, roots.Locations); err != nil {
		return err
	}
	if err := createEmpty(target, "restore"); err != nil {
		return err
	}
	if err := os.Remove(target); err != nil {
		return err
	}
	if err := os.Rename(stage, target); err != nil {
		return err
	}
	fmt.Fprint(e.stdout, strings.ReplaceAll(restored.String(), stage, target))
	return nil
}

func liveRoots(data string) (dataRoots, error) {
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return dataRoots{}, err
	}
	identity, err = base.HostDirectory(identity, true)
	if err != nil {
		return dataRoots{}, err
	}
	registered, err := workspace.Registered(data)
	if err != nil {
		return dataRoots{}, err
	}
	registered = slices.DeleteFunc(registered, func(root string) bool { return root == identity })
	slices.Sort(registered)
	roots := append([]string{identity}, slices.Compact(registered)...)
	return dataRoots{Files: roots, Locations: roots}, nil
}

func archivedRoots(language, archive string) (dataRoots, error) {
	path := filepath.Join(archive, backupManifest)
	raw, found, err := base.ReadHostFileIfPresent(path)
	if err != nil {
		return dataRoots{}, err
	}
	if !found {
		return dataRoots{}, errors.New("backup manifest is missing")
	}
	var manifest backup
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return dataRoots{}, base.RecordDecodeError(language, path, err)
	}
	if manifest.Version != 2 {
		return dataRoots{}, errors.New("unsupported backup manifest")
	}
	if len(manifest.Roots) == 0 {
		return dataRoots{}, errors.New("backup has no identity root")
	}
	files := make([]string, len(manifest.Roots))
	for i := range files {
		files[i] = filepath.Join(archive, strconv.Itoa(i))
		if _, err := base.HostDirectory(filepath.Join(files[i], ".guildbotics"), false); err != nil {
			return dataRoots{}, fmt.Errorf("backup root is missing or invalid: %w", err)
		}
	}
	return dataRoots{Files: files, Locations: manifest.Roots}, nil
}

func writeBackupManifest(dest string, locations []string) error {
	content, err := base.DumpSharedJSON(backup{Version: 2, Roots: locations})
	if err != nil {
		return err
	}
	return base.AtomicWrite(filepath.Join(dest, backupManifest), []byte(content))
}

func createEmpty(path, operation string) error {
	dir, err := base.OpenHostDirectory(path, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	names, err := dir.File().Readdirnames(1)
	if len(names) != 0 {
		return fmt.Errorf("%s destination must be empty", operation)
	}
	if !errors.Is(err, io.EOF) {
		return err
	}
	return os.Chmod(path, 0o700)
}

func withinPath(path, root string) bool {
	path, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func copyLocked(roots []string, destination string) error {
	var copied []string
	err := func() error {
		identity, err := base.AcquireIdentityLock(roots[0], base.SharedWriteTimeout)
		if err != nil {
			return err
		}
		defer identity.Release()
		for i, root := range roots {
			lock, err := identity.Workspace(root, base.SharedWriteTimeout)
			if err != nil {
				return err
			}
			files, err := copyRecords(root, filepath.Join(destination, strconv.Itoa(i)))
			lock.Release()
			if err != nil {
				return err
			}
			copied = append(copied, files...)
		}
		return nil
	}()
	if err != nil {
		return err
	}
	for _, path := range copied {
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			return err
		}
	}
	return nil
}

func copyRecords(source, target string) ([]string, error) {
	root := filepath.Join(target, ".guildbotics")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	var copied []string
	err := walkRecords(source, func(path, rel string, info fs.DirEntry) error {
		dest := filepath.Join(root, filepath.FromSlash(rel))
		if info.IsDir() {
			return os.MkdirAll(dest, 0o700)
		}
		parent, err := base.OpenHostDirectory(filepath.Dir(path), false)
		if err != nil {
			return err
		}
		defer parent.Close()
		file, err := parent.OpenRegular(filepath.Base(path))
		if err != nil {
			return err
		}
		defer file.Close()
		stat, err := file.Stat()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, stat.Mode().Perm())
		if err != nil {
			return err
		}
		_, err = io.Copy(out, file)
		if err := errors.Join(err, out.Close()); err != nil {
			return err
		}
		copied = append(copied, dest)
		return nil
	})
	return copied, err
}

func walkRecords(root string, visit func(path, relative string, info fs.DirEntry) error) error {
	dir, err := base.HostDirectory(filepath.Join(root, ".guildbotics"), true)
	if err != nil {
		return err
	}
	for _, part := range []string{"config", "state", "local"} {
		start := filepath.Join(dir, part)
		err := filepath.WalkDir(start, func(path string, info fs.DirEntry, err error) error {
			if err != nil {
				if path == start && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			switch rel {
			case "local/clones", "local/cache", "local/build-cache", "local/agent_environment/snapshots", "local/msb":
				if info.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(rel, "local/run/") && rel != observability.InteractiveTraceRecord {
				if info.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if info.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("data contains a symbolic link: %s", path)
			}
			if !info.IsDir() && !info.Type().IsRegular() {
				return fmt.Errorf("data contains a special file: %s", path)
			}
			return visit(path, rel, info)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
