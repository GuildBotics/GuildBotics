package branvil

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner"
)

const backupManifestName = "manifest.json"

type backupInput struct {
	LinkCIArtifacts bool   `json:"link_ci_artifacts,omitempty"`
	To              string `json:"to"`
	WithoutCIFiles  bool   `json:"without_ci_files,omitempty"`
}

type backupManifest struct {
	Format        int               `json:"format"`
	Service       string            `json:"service"`
	Version       string            `json:"branvil_version"`
	SchemaVersion int               `json:"schema_version"`
	GitVersion    string            `json:"git_version"`
	CreatedAt     string            `json:"created_at"`
	BaseURL       string            `json:"base_url"`
	Tables        map[string]uint64 `json:"tables"`
	Repositories  []backupRepo      `json:"repositories"`
	Files         []backupFile      `json:"files"`
	Excluded      []string          `json:"excluded"`
	Accounts      []BackupAccount   `json:"account_tokens_excluded"`
}

type backupRepo struct {
	ID            string            `json:"id"`
	Path          string            `json:"path"`
	DefaultBranch string            `json:"default_branch"`
	Bundle        *string           `json:"bundle"`
	Refs          map[string]string `json:"refs"`
}

type backupFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// BackupAccount is a member's upstream credential a backup leaves out.
type BackupAccount struct {
	Member   string `json:"member"`
	Provider string `json:"provider"`
}

func (a *App) backup(ctx context.Context, c *caller, input backupInput) (*backupManifest, error) {
	if err := c.requireOwner(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(input.To) {
		return nil, errInvalid("The backup directory must be absolute.")
	}
	dest, err := base.HostDirectory(input.To, true)
	if err != nil {
		return nil, errInvalid("Cannot open the backup directory.")
	}
	data, err := base.HostDirectory(string(a.Layout), false)
	if err != nil {
		return nil, err
	}
	if base.PathWithin(dest, data) {
		return nil, errInvalid("The backup directory must be outside the data directory.")
	}

	input.To = dest
	return a.writeBackup(ctx, input)
}

// BackupOffline uses the same bundles and checksums without starting workers.
func BackupOffline(ctx context.Context, source, dest, url, git string) error {
	cfg, err := LoadConfig("", source)
	if err != nil {
		return err
	}
	if _, err := os.Stat(Layout(source).DB()); err != nil {
		return err
	}
	db, err := store.OpenExisting(Layout(source).DB(), 1)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = NewApp(cfg, url, db, nil, git).writeBackup(ctx, backupInput{To: dest})
	return err
}

func (a *App) writeBackup(ctx context.Context, input backupInput) (*backupManifest, error) {
	dest := input.To
	// A walk notices links only below the directory it starts at.
	for _, dir := range backupDirs(input.WithoutCIFiles) {
		if _, err := base.HostDirectory(a.Layout.path(dir), true); err != nil {
			return nil, errInvalid("The backup cannot copy its source: %s", err)
		}
	}
	m := &backupManifest{Format: 1, Service: "branvil", Version: base.BuildVersion(), SchemaVersion: store.SchemaVersion,
		CreatedAt: now(), BaseURL: a.BaseURL, Repositories: []backupRepo{}, Accounts: []BackupAccount{},
		Excluded: []string{"members' upstream credentials and the webhook URL", "hooks/ and git/", "Git reflogs and repository-local Git configuration"}}
	if input.WithoutCIFiles {
		m.Excluded = append(m.Excluded, "CI logs and artifacts")
	}
	err := a.Finish(ctx, func(ctx context.Context) error {
		dir, err := base.MakeHostDirectory(dest, 0o700)
		if err != nil {
			return err
		}
		defer dir.Close()
		if entries, err := dir.ReadDir(); err != nil || len(entries) != 0 {
			return errInvalid("The backup directory must be new or empty.")
		}
		const partial = "backup.partial"
		reservation, err := dir.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_ = reservation.Close()
		defer dir.Remove(partial)
		if err := a.copyBackup(ctx, dir, input, m); err != nil {
			return err
		}
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		if err := checkBackupDirectory(dir); err != nil {
			return err
		}
		return dir.WriteMode(backupManifestName, data, 0o600)
	})
	return m, err
}

// Do not report success if the caller can no longer find the reserved directory.
func checkBackupDirectory(dir *base.Dir) error {
	current, err := base.OpenHostDirectory(dir.Path(), false)
	if err != nil {
		return err
	}
	defer current.Close()
	before, err := dir.File().Stat()
	if err != nil {
		return err
	}
	after, err := current.File().Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) {
		return errInvalid("Cannot open the backup directory.")
	}
	return nil
}

func (a *App) copyBackup(ctx context.Context, dir *base.Dir, input backupInput, m *backupManifest) error {
	// Git and bbolt require pathnames. Keep their output in private storage
	// until it can be transferred through the held destination directory.
	stage, err := os.MkdirTemp(string(a.Layout), ".backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	a.FileDeletions.Lock()
	defer a.FileDeletions.Unlock()
	if err := a.backupRepos(ctx, stage, input.WithoutCIFiles, m); err != nil {
		return err
	}
	if err := checkBackupDirectory(dir); err != nil {
		return err
	}
	if err := m.copyTree(stage, dir, "", "", snapshotFiles); err != nil {
		return err
	}
	if _, err := os.Stat(a.Config.File); err == nil {
		if err := m.copyFile(a.Config.File, dir, filepath.Base(a.Layout.ConfigFile()), configFile); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if lang, err := a.Layout.ownerLanguage(); err != nil {
		return err
	} else if lang.Language != "" {
		if err := dir.WriteMode(languageFile, []byte(lang.Language), 0o600); err != nil {
			return err
		}
		if err := m.checksum(dir, languageFile); err != nil {
			return err
		}
	}
	files := liveFiles
	if input.LinkCIArtifacts {
		files = liveFilesWithLinks
	}
	for _, name := range backupDirs(input.WithoutCIFiles) {
		if err := m.copyTree(a.Layout.path(name), dir, name, name, files); err != nil {
			return err
		}
	}
	slices.SortFunc(m.Files, func(a, b backupFile) int { return strings.Compare(a.Path, b.Path) })
	return nil
}

func backupDirs(withoutCI bool) []string {
	if withoutCI {
		return []string{"attachments"}
	}
	return []string{"attachments", "ci/logs", "ci/artifacts"}
}

func (a *App) backupRepos(ctx context.Context, dest string, withoutCI bool, m *backupManifest) error {
	unlock := a.LockRepo(ctx, "<create>")
	defer unlock()
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return err
	}
	for _, repo := range repos {
		defer a.LockRepo(ctx, repo.ID)()
	}
	if err := os.Mkdir(filepath.Join(dest, "repos"), 0o700); err != nil {
		return err
	}
	m.Tables, err = a.Store.Export(Layout(dest).DB())
	if err == nil && withoutCI {
		m.Tables, err = pruneCIFiles(Layout(dest).DB())
	}
	if err != nil {
		return err
	}
	git := newGit(a.Layout, a.git.program, 1, time.Hour)
	git.lock = a.git.lock
	m.GitVersion, err = git.version(ctx)
	if err != nil {
		return err
	}
	for _, repo := range repos {
		entry, err := backupBundle(ctx, git, repo, dest)
		if err != nil {
			return err
		}
		m.Repositories = append(m.Repositories, entry)
	}
	return a.Store.Read(func(r *store.Reader) error {
		members, err := store.PrefixAll[Member](r, store.Members, nil)
		for _, member := range members {
			for _, account := range member.Accounts {
				m.Accounts = append(m.Accounts, BackupAccount{member.Name, account.Provider})
			}
		}
		return err
	})
}

func backupBundle(ctx context.Context, git *Git, repo Repo, dest string) (backupRepo, error) {
	entry := backupRepo{ID: repo.ID, Path: repo.Path, DefaultBranch: repo.DefaultBranch, Refs: map[string]string{}}
	dir := git.layout.RepoDir(repo.Path)
	refs, err := git.listRefs(ctx, dir, true)
	if err != nil || len(refs) == 0 {
		return entry, err
	}
	rel := "repos/" + repo.ID + ".bundle"
	path := filepath.Join(dest, rel)
	header, tips := runner.BundleInput(refs, slices.Sorted(maps.Keys(refs)), nil)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return entry, err
	}
	ctx, cancel := context.WithTimeout(ctx, git.timeout)
	defer cancel()
	stream, err := git.packObjects(ctx, dir, tips)
	if err == nil {
		err = stream(header, file)
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return entry, err
	}
	entry.Refs = refs
	entry.Bundle = &rel
	return entry, nil
}

func emptyDirectory(path string) error {
	files, err := os.ReadDir(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case len(files) != 0:
		return errors.New("destination is not empty")
	default:
		return nil
	}
}

type backupSource int

const (
	snapshotFiles backupSource = iota
	configFile
	liveFiles
	liveFilesWithLinks
)

func (s backupSource) live() bool { return s == liveFiles || s == liveFilesWithLinks }

func (m *backupManifest) copyFile(src string, dir *base.Dir, rel string, source backupSource) error {
	link := source == snapshotFiles || source == liveFilesWithLinks && immutableArtifact(rel)
	name := filepath.Base(rel)
	if !link || dir.Link(src, name) != nil {
		f, err := base.OpenDeletable(src)
		// A concurrent upload may have renamed its temporary file.
		if source.live() && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer f.Close()
		out, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if err := fillBackupFile(f, out); err != nil {
			return err
		}
	}
	return m.checksum(dir, rel)
}

func writeBackupFile(src io.Reader, dst string) error {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return fillBackupFile(src, f)
}

func fillBackupFile(src io.Reader, f *os.File) error {
	_, err := io.Copy(f, src)
	return errors.Join(err, f.Sync(), f.Close())
}

// Only published ZIPs are immutable. Logs and partial uploads can still change.
func immutableArtifact(name string) bool {
	ok, _ := path.Match("ci/artifacts/*/?*.zip", filepath.ToSlash(name))
	return ok
}

// copyTree links private snapshot files, and optionally immutable CI artifacts.
// Walk each destination component through its parent, never through a link.
func (m *backupManifest) copyTree(src string, parent *base.Dir, subdir, rel string, source backupSource) error {
	entries, err := os.ReadDir(src)
	if errors.Is(err, fs.ErrNotExist) && source.live() {
		return nil
	}
	if err != nil {
		return err
	}
	dir := parent
	if rel != "" {
		// The CI trees share the same parent.
		for _, part := range strings.Split(filepath.ToSlash(subdir), "/") {
			if err := dir.Mkdir(part, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			dir, err = dir.OpenDir(part)
			if err != nil {
				return err
			}
			defer dir.Close()
		}
	}
	for _, entry := range entries {
		path := filepath.Join(src, entry.Name())
		name := filepath.Join(rel, entry.Name())
		switch {
		case entry.IsDir():
			if err := m.copyTree(path, dir, entry.Name(), name, source); err != nil {
				return err
			}
		case entry.Type().IsRegular():
			if err := m.copyFile(path, dir, name, source); err != nil {
				return err
			}
		default:
			return errInvalid("The backup cannot copy %s: it is not a regular file or directory.", path)
		}
	}
	return nil
}

func (m *backupManifest) checksum(dir *base.Dir, rel string) error {
	f, err := dir.OpenRegular(filepath.Base(rel))
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err == nil {
		m.Files = append(m.Files, backupFile{filepath.ToSlash(rel), n, hex.EncodeToString(sum.Sum(nil))})
	}
	return err
}

// Restore verifies a backup before replacing a new or empty data directory
// with the restored store and repositories. It answers the upstream
// credentials the backup left out.
func Restore(ctx context.Context, from, dataDir, gitPath string, out io.Writer) ([]BackupAccount, error) {
	return RestoreWithLimits(ctx, from, dataDir, dataDir, gitPath, out, 2, 4096, false)
}

func RestoreWithLimits(ctx context.Context, from, dataDir, finalDir, gitPath string, out io.Writer, cpus uint8, memory uint32, link bool) ([]BackupAccount, error) {
	root, err := os.OpenRoot(from)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	text, err := root.ReadFile(backupManifestName)
	if err != nil {
		return nil, err
	}
	var m backupManifest
	if err := json.Unmarshal(text, &m); err != nil {
		return nil, base.RecordDecodeError("", filepath.Join(from, backupManifestName), err)
	}
	if m.Format != 1 || m.Service != "branvil" || (m.SchemaVersion < store.RedbSchemaVersion || m.SchemaVersion > store.SchemaVersion) {
		return nil, fmt.Errorf("unsupported Branvil backup format or schema (%d, %d)", m.Format, m.SchemaVersion)
	}
	// The Hub may install this staging directory under a longer name.
	if err := base.CheckGitDirectory(finalDir); err != nil {
		return nil, err
	}
	for _, repo := range m.Repositories {
		if err := base.CheckGitDirectory(Layout(finalDir).RepoDir(repo.Path)); err != nil {
			return nil, err
		}
	}
	dest, err := base.HostDirectory(dataDir, true)
	if err != nil {
		return nil, err
	}
	if err := emptyDirectory(dest); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return nil, err
	}
	// Keep the destination empty until verification and Git import succeed.
	stage, err := os.MkdirTemp(filepath.Dir(dest), ".branvil-restore-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	layout := Layout(stage)
	if err := layout.Create(); err != nil {
		return nil, err
	}
	bundles, err := restoreFiles(root, stage, &m, link)
	if err != nil {
		return nil, err
	}
	if err := UpgradeRunnerLimits(stage, cpus, memory); err != nil {
		return nil, err
	}
	if m.SchemaVersion == store.RedbSchemaVersion {
		_, config, err := upgradeRedb(layout, nil, out)
		if err == nil {
			err = config.write()
		}
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(out, "upgraded the backup from schema version %d to %d\n", store.RedbSchemaVersion, store.SchemaVersion)
	}
	if m.SchemaVersion == 60 {
		if err := convertCodeScanning(layout.DB(), layout.ConfigFile()); err != nil {
			return nil, err
		}
	}
	if m.SchemaVersion == 60 || m.SchemaVersion == 61 {
		if err := convertNotices(layout.DB()); err != nil {
			return nil, err
		}
	}
	git := newGit(layout, gitPath, 1, time.Hour)
	if err := restoreRepos(ctx, git, m.Repositories, bundles, m.SchemaVersion < 60, out); err != nil {
		return nil, err
	}
	if m.SchemaVersion < 60 {
		if _, err := upgradeSchedules(layout.DB(), git, out); err != nil {
			return nil, err
		}
	}
	if err := Check(stage, out); err != nil {
		return nil, err
	}
	if err := emptyDirectory(dest); err != nil {
		return nil, err
	}
	if err := os.Rename(stage, dest); err != nil {
		return nil, err
	}
	// initBare used the staging layout. Rebuild the hooks path at Open.
	fmt.Fprintf(out, "restored into %s\n", dest)
	return m.Accounts, nil
}

func restoreFiles(root *os.Root, stage string, m *backupManifest, link bool) (map[string]string, error) {
	db := filepath.Base(Layout(stage).DB())
	if m.SchemaVersion == store.RedbSchemaVersion {
		db = filepath.Base(Layout(stage).Redb())
	}
	bundles, seen := map[string]string{}, map[string]bool{}
	for _, f := range m.Files {
		if !fs.ValidPath(f.Path) || f.Path == "." || seen[f.Path] {
			return nil, fmt.Errorf("invalid path in backup manifest: %q", f.Path)
		}
		seen[f.Path] = true
		var dst string
		switch {
		case f.Path == db || f.Path == "config.toml" || f.Path == languageFile:
			dst = filepath.Join(stage, f.Path)
		case strings.HasPrefix(f.Path, "repos/") && strings.Count(f.Path, "/") == 1 && strings.HasSuffix(f.Path, ".bundle"):
			dst = filepath.Join(stage, "bundles", filepath.Base(f.Path))
			bundles[f.Path] = dst
		case slices.ContainsFunc(backupDirs(false), func(dir string) bool { return strings.HasPrefix(f.Path, dir+"/") }):
			dst = filepath.Join(stage, f.Path)
		default:
			return nil, fmt.Errorf("unexpected file in backup manifest: %q", f.Path)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		if err := restoreFile(root, f, dst, link); err != nil {
			return nil, err
		}
	}
	if !seen[db] {
		return nil, errors.New("backup has no database")
	}
	return bundles, nil
}

func restoreFile(root *os.Root, entry backupFile, dst string, link bool) error {
	info, err := root.Lstat(entry.Path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != entry.Bytes {
		return fmt.Errorf("%s does not match its checksum; the backup is damaged", entry.Path)
	}
	src, err := root.Open(entry.Path)
	if err != nil {
		return err
	}
	defer src.Close()
	sum := sha256.New()
	if link && immutableArtifact(entry.Path) && os.Link(filepath.Join(root.Name(), entry.Path), dst) == nil {
		// Check that the link names the file opened inside the backup root.
		opened, err := src.Stat()
		if err != nil {
			return err
		}
		linked, err := os.Lstat(dst)
		if err != nil || !os.SameFile(opened, linked) {
			return fmt.Errorf("backup file changed: %s", entry.Path)
		}
		if _, err := io.Copy(sum, src); err != nil {
			return err
		}
	} else if err := writeBackupFile(io.TeeReader(src, sum), dst); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != entry.SHA256 {
		return fmt.Errorf("%s does not match its checksum; the backup is damaged", entry.Path)
	}
	return nil
}

func restoreRepos(ctx context.Context, git *Git, repos []backupRepo, bundles map[string]string, legacy bool, out io.Writer) error {
	var s *store.Store
	var err error
	if legacy {
		s, err = store.Open59(git.layout.DB())
	} else {
		s, err = store.OpenExisting(git.layout.DB(), 1)
	}
	if err != nil {
		return err
	}
	defer s.Close()
	all, err := read(s, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return err
	}
	byID := make(map[string]Repo, len(all))
	for _, repo := range all {
		byID[repo.ID] = repo
	}
	for _, repo := range repos {
		saved, ok := byID[repo.ID]
		if !ok || repo.Path != saved.Path || repo.DefaultBranch != saved.DefaultBranch ||
			validatePath(repo.Path) != nil || !validBranch(repo.DefaultBranch) {
			return fmt.Errorf("repository record does not match the manifest: %s", repo.Path)
		}
		delete(byID, repo.ID)
		dir := git.layout.RepoDir(repo.Path)
		if err := git.initBare(ctx, dir, repo.DefaultBranch); err != nil {
			return err
		}
		if repo.Bundle != nil {
			name := *repo.Bundle
			path := bundles[name]
			if name != "repos/"+repo.ID+".bundle" || path == "" {
				return fmt.Errorf("missing bundle for %s", repo.Path)
			}
			if _, err := git.runOK(ctx, dir, "fetch", "--quiet", "--no-tags", "--update-head-ok", base.GitPath(path), "+refs/*:refs/*"); err != nil {
				return err
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			delete(bundles, name)
		}
		refs, err := git.listRefs(ctx, dir, true)
		if err != nil {
			return err
		}
		if !maps.Equal(refs, repo.Refs) {
			return fmt.Errorf("%s: restored refs differ from the manifest", repo.Path)
		}
		fmt.Fprintf(out, "repository %s: %d refs\n", repo.Path, len(refs))
	}
	if len(byID) != 0 || len(bundles) != 0 {
		return errors.New("backup repositories and bundles do not match the manifest")
	}
	if err := os.Remove(git.layout.path("bundles")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// pruneCIFiles makes the database copy of a backup without CI files hold
// what a service restored from it, by any build, can serve: the running
// jobs are interrupted, as when the service stops (their runners' leases
// end and the first interruption is queued again as a new job), and every
// job that had started has its files pruned, as retention leaves it: the
// logs read empty, the artifacts are gone, and no later check reuses them.
// Returns the copy's table counts as they now are (the queued again add
// entries).
func pruneCIFiles(db string) (map[string]uint64, error) {
	copied, err := store.Open(db, 1)
	if err != nil {
		return nil, err
	}
	defer copied.Close()
	err = copied.Write(func(w *store.Writer) error {
		if _, err := InterruptRunning(w, nil, "the backup left out CI files, so the restored service has no log or artifacts of this job", now()); err != nil {
			return err
		}
		attempts, err := store.PrefixAll[Attempt](&w.Reader, store.CIAttempts, nil)
		if err != nil {
			return err
		}
		for _, x := range attempts {
			if x.StartedAt != nil && !(x.LogsPruned && x.ArtifactsPruned) {
				if err := MarkPruned(w, x.ID, true, true); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return read(copied, func(r *store.Reader) (map[string]uint64, error) { return r.Counts() })
}
