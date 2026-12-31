package branvil

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// CI logs and artifacts on disk: `<data>/ci/logs/<attempt id>.log` and
// `<data>/ci/artifacts/<attempt id>/<name>.zip`. The store only records
// which artifacts an attempt has; the bytes never enter the database.

// CILogs holds the attempts' logs.
func (l Layout) CILogs() string { return l.path("ci", "logs") }

// CIArtifacts holds the attempts' artifacts, a directory per attempt.
func (l Layout) CIArtifacts() string { return l.path("ci", "artifacts") }

// LogPath is attempt id's log.
func (a *App) LogPath(id string) string { return filepath.Join(a.Layout.CILogs(), id+".log") }

// ArtifactDir holds attempt id's artifacts.
func (a *App) ArtifactDir(id string) string { return filepath.Join(a.Layout.CIArtifacts(), id) }

// ArtifactPath is attempt id's artifact name.
func (a *App) ArtifactPath(id, name string) string {
	return filepath.Join(a.ArtifactDir(id), name+".zip")
}

func (a *App) logMax() uint64 { return a.ci.config.LogMaxMiB << 20 }

// ArtifactMax is the size of one artifact.
func (a *App) ArtifactMax() uint64 { return a.ci.config.ArtifactMaxMiB << 20 }

// writeSkipLogs writes the log of sha's skipped attempts, which never reach
// a runner. Reconciliation also repairs a log missed if the process stopped
// after the queue transaction.
func (a *App) writeSkipLogs(repo *Repo, sha string) error {
	attempts, err := read(a.Store, func(r *store.Reader) ([]Attempt, error) { return AttemptsOf(r, repo.ID, sha) })
	if err != nil {
		return err
	}
	for _, x := range attempts {
		if x.LogsPruned || x.PathSkip == nil {
			continue
		}
		path := a.LogPath(x.ID)
		if _, err := os.Stat(path); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return errInternal(err)
		}
		if err := os.MkdirAll(a.Layout.CILogs(), 0o700); err != nil {
			return errInternal(err)
		}
		temporary := strings.TrimSuffix(path, ".log") + ".tmp"
		if err := os.WriteFile(temporary, fmt.Appendf(nil, "[guildbotics] skipped: %s\n", x.PathSkip.Text()), 0o600); err != nil {
			return errInternal(err)
		}
		if err := os.Rename(temporary, path); err != nil {
			return errInternal(err)
		}
	}
	return nil
}

// AppendLog appends to attempt id's log up to the per-attempt limit; past
// it, one truncation notice is written and later bytes are dropped. Returns
// the log size and whether it was truncated.
func (a *App) AppendLog(id string, data []byte) (uint64, bool, error) {
	a.ci.logMu.Lock()
	defer a.ci.logMu.Unlock()
	path := a.LogPath(id)
	current := uint64(0)
	if info, err := os.Stat(path); err == nil {
		current = uint64(info.Size())
	}
	limit := a.logMax()
	if current >= limit {
		return current, true, nil
	}
	if err := os.MkdirAll(a.Layout.CILogs(), 0o700); err != nil {
		return 0, false, errInternal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, false, errInternal(err)
	}
	defer file.Close()
	room := limit - current
	truncated := uint64(len(data)) > room
	if truncated {
		data = append(data[:room:room], fmt.Sprintf("\n[guildbotics] log truncated at %d bytes\n", limit)...)
	}
	if _, err := file.Write(data); err != nil {
		return 0, false, errInternal(err)
	}
	info, err := file.Stat()
	if err != nil {
		return 0, false, errInternal(err)
	}
	return uint64(info.Size()), truncated, nil
}

// LogSize is the size of attempt id's log, 0 without one.
func (a *App) LogSize(id string) uint64 {
	info, err := os.Stat(a.LogPath(id))
	if err != nil {
		return 0
	}
	return uint64(info.Size())
}

// LogTail is the last tail bytes of attempt id's log (lossy UTF-8) and its
// full size.
func (a *App) LogTail(id string, tail uint64) (string, uint64, error) {
	file, err := base.OpenDeletable(a.LogPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, errInternal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", 0, errInternal(err)
	}
	size := uint64(info.Size())
	start := size - min(size, tail)
	data, err := io.ReadAll(io.NewSectionReader(file, int64(start), int64(size-start)))
	if err != nil {
		return "", 0, errInternal(err)
	}
	return base.UTF8Lossy(data), size, nil
}

// CollectOrphans deletes the log and artifact files that belong to no
// attempt (left by a crash between writing a file and recording it, or by a
// removed record).
func (a *App) CollectOrphans() (int, error) {
	type candidate struct {
		path, id string
		log      bool
	}
	var candidates []candidate
	for _, dir := range []struct {
		path string
		log  bool
	}{{a.Layout.CILogs(), true}, {a.Layout.CIArtifacts(), false}} {
		entries, err := os.ReadDir(dir.path)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			id := name
			if dir.log {
				id, _ = strings.CutSuffix(name, ".log")
				if id == name {
					id = ""
				}
			}
			candidates = append(candidates, candidate{filepath.Join(dir.path, name), id, dir.log})
		}
	}
	removed := 0
	for _, c := range candidates {
		known := false
		if ci.ValidAttemptID(c.id) {
			var err error
			known, err = read(a.Store, func(r *store.Reader) (bool, error) {
				x, err := GetAttempt(r, c.id)
				if x == nil {
					return false, err
				}
				if c.log {
					return !x.LogsPruned, err
				}
				return !x.ArtifactsPruned, err
			})
			if err != nil {
				return removed, err
			}
		}
		if !known {
			_ = os.RemoveAll(c.path)
			removed++
		}
	}
	return removed, nil
}

// ApplyRetention deletes the artifacts of attempts finished more than
// `ci.artifact_retention_days` ago, and their logs after
// `ci.retention_days`. The attempt records stay (their checks keep their
// conclusions); their log reads come back empty. The attempts of each
// repository's latest release and of the commits newer than it keep their
// files. A repository whose releases cannot
// be read keeps its files until a later pass.
func (a *App) ApplyRetention() (int, error) {
	config := a.ci.config
	at := now()
	artifacts := Earlier(at, config.ArtifactRetentionDays*86_400)
	logs := Earlier(at, config.RetentionDays*86_400)
	repos, err := read(a.Store, func(r *store.Reader) ([]Repo, error) { return store.PrefixAll[Repo](r, store.Repos, nil) })
	if err != nil {
		return 0, err
	}
	kept, skipped := map[[2]string]bool{}, map[string]bool{}
	for _, repo := range repos {
		commits, err := a.releaseLatestAndNewer(&repo)
		if err != nil {
			slog.Warn(fmt.Sprintf("CI: retention keeps the files of %s: %s", repo.Path, appError(err).Message))
			skipped[repo.ID] = true
			continue
		}
		for _, sha := range commits {
			kept[[2]string{repo.ID, sha}] = true
		}
	}
	done := 0
	for {
		batch, err := read(a.Store, func(r *store.Reader) ([]Attempt, error) {
			return Prunable(r, artifacts, logs, kept, skipped, 256)
		})
		if err != nil || len(batch) == 0 {
			return done, err
		}
		for _, x := range batch {
			// During a backup it leaves the rest to the next pass.
			if !a.FileDeletions.TryRLock() {
				return done, nil
			}
			before := func(cutoff string) bool { return x.FinishedAt != nil && *x.FinishedAt < cutoff }
			oldArtifacts := x.HasArtifacts() && before(artifacts)
			oldLog := !x.LogsPruned && before(logs)
			if oldArtifacts {
				_ = os.RemoveAll(a.ArtifactDir(x.ID))
			}
			if oldLog {
				_ = os.Remove(a.LogPath(x.ID))
			}
			err := a.Store.Write(func(w *store.Writer) error { return MarkPruned(w, x.ID, oldArtifacts, oldLog) })
			a.FileDeletions.RUnlock()
			if err != nil {
				return done, err
			}
			done++
		}
	}
}

// artifactAttempt is the newest attempt of sha that has an artifact named
// name.
func artifactAttempt(r *store.Reader, repo, sha, name string) (*Attempt, error) {
	attempts, err := AttemptsOf(r, repo, sha)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(attempts, func(x, y Attempt) int {
		if c := strings.Compare(y.CreatedAt, x.CreatedAt); c != 0 {
			return c
		}
		return compareUint(y.Seq, x.Seq)
	})
	for i := range attempts {
		if attempts[i].Purpose != PurposeCheck {
			continue
		}
		source, err := ResultAttempt(r, &attempts[i])
		if err != nil {
			return nil, err
		}
		if !source.ArtifactsPruned && slices.ContainsFunc(source.Artifacts, func(x ArtifactMeta) bool { return x.Name == name }) {
			return source, nil
		}
	}
	return nil, nil
}

// The JUnit failure history (`ci_test_failures`), by (repository, test name).

// maxAttemptsPerTest is how many failing attempts a test's history keeps.
const maxAttemptsPerTest = 20

// TestFailure is one failing attempt of a test.
type TestFailure struct {
	AttemptID  string `json:"attempt_id"`
	Job        string `json:"job"`
	SHA        string `json:"sha"`
	Runner     string `json:"runner"`
	FinishedAt string `json:"finished_at"`
}

// testHistory is the failures of test name in repo, newest first.
func testHistory(r *store.Reader, repo, name string) ([]TestFailure, error) {
	failures := []TestFailure{}
	_, err := r.Get(store.CITestFailures, store.Key{}.S(repo).S(name), &failures)
	return failures, err
}

func recordTestFailure(w *store.Writer, repo, name string, failure *TestFailure) error {
	failures, err := testHistory(&w.Reader, repo, name)
	if err != nil || slices.ContainsFunc(failures, func(x TestFailure) bool { return x.AttemptID == failure.AttemptID }) {
		return err
	}
	failures = append(failures, *failure)
	slices.SortFunc(failures, func(x, y TestFailure) int {
		if c := strings.Compare(y.FinishedAt, x.FinishedAt); c != 0 {
			return c
		}
		return strings.Compare(y.AttemptID, x.AttemptID)
	})
	return w.Put(store.CITestFailures, store.Key{}.S(repo).S(name), failures[:min(len(failures), maxAttemptsPerTest)])
}

// recordTestFailures records the failing tests names of a finished attempt.
func recordTestFailures(w *store.Writer, x *Attempt, names []string) error {
	if x.Runner == nil || x.FinishedAt == nil {
		return nil
	}
	row := TestFailure{AttemptID: x.ID, Job: x.Job.Name, SHA: x.SHA, Runner: *x.Runner, FinishedAt: *x.FinishedAt}
	for _, name := range names {
		if err := recordTestFailure(w, x.Repo, name, &row); err != nil {
			return err
		}
	}
	return nil
}

// readJUnit is the failing test names of the JUnit report x's job declares
// (sorted, unique), nil when there is none to read.
func (a *App) readJUnit(x *Attempt) *[]string {
	cases, ok := a.testCases(x)
	if !ok {
		return nil
	}
	return ptr(cifile.FailedNames(cases))
}

// testCases are the results in the JUnit report x's job declares; false when
// it declares none or it cannot be read (logged).
func (a *App) testCases(x *Attempt) ([]cifile.Case, bool) {
	var artifact, report string
	for _, def := range x.Job.Artifacts {
		if def.JUnit != nil {
			artifact, report = def.Name, *def.JUnit
			break
		}
	}
	if artifact == "" || x.ArtifactsPruned || !slices.ContainsFunc(x.Artifacts, func(m ArtifactMeta) bool { return m.Name == artifact }) {
		return nil, false
	}
	cases, err := cifile.ReadReport(a.ArtifactPath(x.ID, artifact), report)
	if err != nil {
		slog.Warn("Could not read the declared JUnit report", "attempt", x.ID)
		return nil, false
	}
	return cases, true
}
