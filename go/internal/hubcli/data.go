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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/config"
	"guildbotics/go/internal/observability"
	"guildbotics/go/internal/protocol"
	"guildbotics/go/internal/server/branvilvault"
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

func (e cliEntry) hubData(ctx context.Context, action string, cmd hubDataArguments) (result error) {
	data, err := base.DataDir(os.LookupEnv)
	if err != nil {
		return err
	}
	if action == "backup" {
		return e.backup(ctx, data, cmd.Backup.To, cmd.Backup.WithoutCIFiles, os.Getenv("GUILDBOTICS_HUB_LINK_CI_ARTIFACTS") == "1")
	}
	if action == "restore" {
		to := cmd.Restore.DataDir
		if to == nil {
			if cmd.Restore.LinkCIArtifacts {
				return e.textError("restore_link_requires_directory")
			}
			return e.restoreHub(ctx, data, *cmd.Restore)
		}
		// Present but empty, as from an unset script variable, still names
		// a directory and so is refused rather than restoring into the Hub.
		if cmd.Restore.FromCodeHost != "" || len(cmd.Restore.Workspace) != 0 {
			return e.textError("relocation_invalid")
		}
		return e.restore(ctx, cmd.Restore.From, *to, cmd.Restore.LinkCIArtifacts)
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
		codeHost, err = codeHostDirectory(os.LookupEnv, data)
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
		roots = distinctRoots(roots)
	}
	if err != nil {
		return err
	}
	if action == "upgrade" && len(upgradePath) > 0 {
		var files upgradeFiles
		defer func() { result = errors.Join(result, files.finish(result != nil)) }()
		if err := files.upgrade(roots, codeHost); err != nil {
			return err
		}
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
		git, err := exec.LookPath("git")
		if err != nil {
			// An identity-only upgrade has no repository data to read.
			layout := branvil.Layout(codeHost)
			for _, path := range []string{layout.DB(), layout.Redb()} {
				if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
					return err
				}
			}
		}
		if err := branvil.UpgradeRunnerLimits(codeHost, migration.member.CPUs, migration.member.MemoryMiB); err != nil {
			return err
		}
		device := config.DeviceKey{MachineRoot: filepath.Dir(data), Keychain: e.keys(filepath.Dir(data), e.language)}
		if err := upgradeIdentity(roots.Files[0], device); err != nil {
			return err
		}
		if err := migration.discardIndexes(); err != nil {
			return err
		}
		if err := branvil.Upgrade(codeHost, git, e.stdout); err != nil {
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
	for _, root := range roots.Files[1:] {
		declaration, _, err := legacyDeclaration(root)
		if err != nil {
			return err
		}
		if declaration != nil {
			return errors.New(e.sentence("runner_limits_upgrade", "path", filepath.Join(root, ".guildbotics/config", config.AgentEnvironmentPath)))
		}
	}
	if _, err := branvil.LoadConfig("", codeHost); err != nil {
		return err
	}
	return branvil.Check(codeHost, e.stdout)
}

func (e cliEntry) backup(ctx context.Context, data, to string, excludeCI, link bool) error {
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
	if err := branvil.RequestBackup(ctx, hub, token, filepath.Join(dest, backupCodeHost), excludeCI, link); err != nil {
		return err
	}
	if err := copyLocked(roots.Files, dest); err != nil {
		return err
	}
	return writeBackupManifest(dest, roots.Locations)
}

func (e cliEntry) restore(ctx context.Context, from, to string, link bool) error {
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
	for i := range files {
		files[i] = filepath.Join(stage, strconv.Itoa(i))
	}
	var restored bytes.Buffer
	excluded, err := e.restoreRecords(ctx, from, roots, files, filepath.Join(stage, backupCodeHost), filepath.Join(target, backupCodeHost), &restored, link)
	if err != nil {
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
	e.excludedAccounts(excluded)
	return nil
}

// restoreRecords copies, checks and upgrades the backup's roots into files
// and restores its code host into host, with the roots at their old
// locations. It answers the upstream credentials the code host left out.
func (e cliEntry) restoreRecords(ctx context.Context, from string, roots dataRoots, files []string, host, finalHost string, out io.Writer, link bool) ([]branvil.BackupAccount, error) {
	for i, source := range roots.Files {
		if _, err := copyRecords(source, files[i]); err != nil {
			return nil, err
		}
	}
	copied := dataRoots{Files: files, Locations: roots.Locations}
	localEdits, err := checkCopiedRecords(e.language, copied, true)
	if err != nil {
		return nil, err
	}
	migration, err := planWorkspaceMigration(copied)
	if err != nil {
		return nil, err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	excluded, err := branvil.RestoreWithLimits(ctx, filepath.Join(from, backupCodeHost), host, finalHost, git, out, migration.member.CPUs, migration.member.MemoryMiB, link)
	if err != nil {
		return nil, err
	}
	if err := branvil.BindExecutionRoots(host, migration.roots); err != nil {
		return nil, err
	}
	if err := migration.apply(); err != nil {
		return nil, err
	}
	return excluded, replaceRecords(localEdits)
}

func (e cliEntry) excludedAccounts(accounts []branvil.BackupAccount) {
	for _, a := range accounts {
		fmt.Fprintln(e.stdout, e.sentence("restore_account", "provider", a.Provider, "member", a.Member))
	}
}

// restoreHub restores a backup into the Hub's own locations, which must hold
// no records yet: the identity root, the code host directory, the server's
// registrations and each workspace, at its old location unless moved.
func (e cliEntry) restoreHub(ctx context.Context, data string, args restoration) error {
	invalid := e.textError("relocation_invalid")
	roots, err := archivedRoots(e.language, args.From)
	if err != nil {
		return err
	}
	if data, err = base.HostDirectory(data, true); err != nil {
		return err
	}
	lock, err := base.TryLock(filepath.Join(data, protocol.LockFile))
	if err != nil {
		return err
	}
	if lock == nil {
		return e.textError("already_running")
	}
	defer lock.Release()
	port, err := protocol.ParsePort(os.Getenv(protocol.PortEnv), e.language)
	if err != nil {
		return err
	}
	identity, err := base.IdentityRoot(os.LookupEnv)
	if err != nil {
		return err
	}
	host, err := codeHostDirectory(os.LookupEnv, data)
	if err != nil {
		return err
	}
	if host, err = base.HostDirectory(host, true); err != nil {
		return err
	}
	oldHost := host
	if args.FromCodeHost != "" {
		if oldHost, err = base.NormalizePath(args.FromCodeHost, ""); err != nil {
			return err
		}
	}
	moves := map[string]string{}
	for _, pair := range args.Workspace {
		old, next, ok := strings.Cut(pair, "=")
		if !ok {
			return invalid
		}
		if old, err = base.NormalizePath(old, ""); err != nil {
			return err
		}
		if !slices.Contains(roots.Locations[1:], old) || moves[old] != "" {
			return invalid
		}
		if moves[old], err = base.HostDirectory(next, true); err != nil {
			return err
		}
	}
	server := protocol.CredentialsDir(data, port)
	targets := make([]string, len(roots.Locations))
	for i, location := range roots.Locations {
		target := moves[location]
		if i == 0 {
			target = identity
		}
		if target == "" {
			target = location
		}
		if target, err = base.HostDirectory(target, true); err != nil {
			return err
		}
		if same := slices.IndexFunc(targets[:i], func(other string) bool { return base.SamePath(other, target) }); same >= 0 {
			return errors.New(e.sentence("restore_same", "path", location, "other", roots.Locations[same]))
		}
		if i > 0 {
			if target, err = workspace.Spelled(data, target); err != nil {
				return err
			}
		}
		moves[location], targets[i] = target, target
	}
	// Staging writes into each workspace and beside the code host, so no
	// destination may lie inside another before anything is written.
	destinations := []string{host, server}
	for _, target := range targets {
		destinations = append(destinations, filepath.Join(target, ".guildbotics"))
	}
	for i, path := range append(slices.Clone(destinations), targets...) {
		for j, other := range destinations {
			if i != j && withinPath(path, other) {
				return errors.New(e.sentence("restore_overlap", "path", path, "other", other))
			}
		}
	}
	for _, path := range destinations[1:] {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return errors.New(e.sentence("restore_target", "path", path))
		}
	}
	if entries, err := os.ReadDir(host); len(entries) != 0 {
		return errors.New(e.sentence("restore_target", "path", host))
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	home := filepath.Dir(data)
	// Restored stores open only with the key this machine seals with.
	device := config.DeviceKey{MachineRoot: home, Keychain: e.keys(home, e.language)}
	if err := device.Ensure(); err != nil {
		return fmt.Errorf("%w %s", err, e.sentence("restore_device_key"))
	}
	// Beside data/server, so that installing the registrations renames.
	stage, err := os.MkdirTemp(data, ".hub-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := auth.RestoreRegistrations(args.From, stage, port); err != nil {
		return err
	}
	// Stage each part beside its destination, so that installing it renames.
	files := make([]string, len(targets))
	for i, target := range targets {
		if err := os.MkdirAll(target, 0o700); err != nil {
			return err
		}
		if files[i], err = os.MkdirTemp(target, ".guildbotics-restore-"); err != nil {
			return err
		}
		defer os.RemoveAll(files[i])
	}
	if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
		return err
	}
	hostStage, err := os.MkdirTemp(filepath.Dir(host), ".code-host-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(hostStage)
	staged := filepath.Join(hostStage, backupCodeHost)
	var restored bytes.Buffer
	excluded, err := e.restoreRecords(ctx, args.From, roots, files, staged, host, &restored, false)
	if err != nil {
		return err
	}

	unsealed := make([][]string, len(files))
	sealed := make([]bool, len(files))
	for i, root := range files {
		if unsealed[i], sealed[i], err = resetSealedSecrets(files[0], root, i == 0, device); err != nil {
			return err
		}
	}
	if !sealed[0] {
		// The webhook is optional to the rename, so another name would be
		// left behind unnoticed.
		secrets, err := config.NewSecretStore(base.NewSharedWrites(files[0], ""), config.IdentityScope, device)
		if err != nil {
			return err
		}
		names, err := secrets.Keys()
		if err != nil {
			return err
		}
		webhook := "branvil_" + branvil.NewSecrets(nil, oldHost).Webhook()
		for _, name := range names {
			if strings.HasPrefix(name, "branvil_webhook_") && name != webhook {
				return e.textError("restore_code_host")
			}
		}
	}
	rename := branvilvault.New(files[0], home, device.Keychain).Rename
	if sealed[0] {
		// The upstream credentials went with the identity's store.
		rename = func(map[string]string, string) error { return nil }
	}
	if err := branvil.Relocate(staged, oldHost, host, moves, rename, invalid); err != nil {
		if errors.Is(err, config.ErrSecretMissing) {
			return e.textError("relocation_missing")
		}
		if errors.Is(err, config.ErrSecretConflict) {
			return e.textError("relocation_conflict")
		}
		return err
	}
	// CI work directories are this machine's, as after an import.
	if err := resetRunnerPaths(staged); err != nil {
		return err
	}
	if err := branvil.Check(staged, io.Discard); err != nil {
		return err
	}
	executed, err := executionRoots(staged)
	if err != nil {
		return err
	}

	// A failure after the first record moves puts back what moved, so that
	// nothing is left to clear before a retry.
	var moved [][2]string
	var registered, added []string
	publish := func() error {
		if err := createEmpty(host, "restore"); err != nil {
			return err
		}
		if err := os.Remove(host); err != nil {
			return err
		}
		steps := [][2]string{{staged, host}}
		if _, err := os.Lstat(filepath.Join(stage, "server")); err == nil {
			if err := os.MkdirAll(filepath.Dir(server), 0o700); err != nil {
				return err
			}
			steps = append(steps, [2]string{protocol.CredentialsDir(stage, port), server})
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for i, target := range targets {
			steps = append(steps, [2]string{filepath.Join(files[i], ".guildbotics"), filepath.Join(target, ".guildbotics")})
		}
		for _, step := range steps {
			if err := os.Rename(step[0], step[1]); err != nil {
				return err
			}
			moved = append(moved, step)
		}
		for i, target := range targets {
			// The identity's root is a workspace too when the code host runs there.
			if i > 0 || slices.Contains(executed, target) {
				// Registered before is not this restore's to forget.
				fresh, err := workspace.Add(data, target)
				if err != nil {
					return err
				}
				if fresh {
					added = append(added, target)
				}
				registered = append(registered, target)
			}
		}
		if len(registered) == 1 {
			return workspace.WriteActive(data, registered[0])
		}
		return nil
	}
	if err := publish(); err != nil {
		for _, target := range added {
			_, _ = workspace.Unregister(data, target)
		}
		for i := len(moved) - 1; i >= 0; i-- {
			_ = os.Rename(moved[i][1], moved[i][0])
		}
		return err
	}

	fmt.Fprint(e.stdout, strings.ReplaceAll(restored.String(), staged, host))
	if sealed[0] {
		e.excludedAccounts(excluded)
	}
	for i, names := range unsealed {
		scope := "--identities"
		if i > 0 {
			scope = "--workspace " + targets[i]
		}
		for _, name := range names {
			if i > 0 || !strings.HasPrefix(name, "branvil_") {
				fmt.Fprintln(e.stdout, e.sentence("restore_secret", "name", name, "scope", scope))
			} else if strings.HasPrefix(name, "branvil_webhook_") {
				fmt.Fprintln(e.stdout, e.sentence("restore_webhook"))
			}
		}
	}
	fmt.Fprintln(e.stdout, e.sentence("restore_logins"))
	fmt.Fprintln(e.stdout, e.sentence("restore_ci_images"))
	if len(registered) > 1 {
		fmt.Fprintln(e.stdout, e.sentence("restore_select"))
	}
	fmt.Fprintln(e.stdout, e.sentence("restore_machines"))
	return nil
}

// resetSealedSecrets empties a restored store that this machine's device key
// cannot open (another machine sealed it), answering the names it held.
func executionRoots(host string) ([]string, error) {
	db, err := store.Open(branvil.Layout(host).DB(), 1)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return (&branvil.App{Store: db}).ExecutionRoots()
}

func resetSealedSecrets(identity, root string, isIdentity bool, device config.DeviceKey) ([]string, bool, error) {
	scope, workspace := config.IdentityScope, ""
	if !isIdentity {
		scope, workspace = config.WorkspaceScope, root
	}
	secrets, err := config.NewSecretStore(base.NewSharedWrites(identity, workspace), scope, device)
	if err != nil {
		return nil, false, err
	}
	if _, err = secrets.Keys(); !errors.Is(err, config.ErrSecretAuthentication) {
		return nil, false, err
	}
	records := filepath.Join(root, ".guildbotics")
	names, err := config.ReadSecretIndex(filepath.Join(records, "config"))
	if err != nil {
		return nil, false, err
	}
	for _, file := range []string{"local/secrets.enc.json", "local/secrets.json", "config/secrets.yml"} {
		if err := os.Remove(filepath.Join(records, filepath.FromSlash(file))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, false, err
		}
	}
	return names, true, nil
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

// distinctRoots are the live roots to lock and change in place, each directory
// once. A copy keeps every registered spelling instead: Windows can hold one
// directory in two cases, and the code host assigns workspaces by spelling.
func distinctRoots(live dataRoots) dataRoots {
	var roots []string
	for _, root := range live.Files {
		if !slices.ContainsFunc(roots, func(other string) bool { return base.SamePath(other, root) }) {
			roots = append(roots, root)
		}
	}
	return dataRoots{Files: roots, Locations: roots}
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
	return base.PathWithin(path, root)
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
	flags := os.O_RDONLY
	if runtime.GOOS == "windows" {
		flags = os.O_WRONLY // FlushFileBuffers requires write access.
	}
	for _, path := range copied {
		file, err := os.OpenFile(path, flags, 0)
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
		// Windows needs the original writable handle to flush read-only copies.
		if runtime.GOOS == "windows" && stat.Mode().Perm()&0o200 == 0 {
			return errors.Join(err, out.Sync(), out.Close())
		}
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
