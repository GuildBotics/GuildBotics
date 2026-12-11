package branviltest

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guildbotics/go/internal/branvil/store"
)

// The pipelines, landing blockers and pull requests of the CI entry tests
// of required checks, the merge gate, stops and backups.

// MarkRequired is text with its jobs names marked `required = true`.
func MarkRequired(text string, names ...string) string {
	for _, name := range names {
		line := fmt.Sprintf("name = %q\n", name)
		text = strings.ReplaceAll(text, line, line+"required = true\n")
	}
	return text
}

// RequiredPipeline is a pipeline whose jobs are all required of the pull
// requests into its branch.
func RequiredPipeline(jobs ...string) string { return MarkRequired(Pipeline(jobs...), jobs...) }

// ArtifactPipeline is Pipeline whose jobs upload the artifact report (the
// directory out/).
func ArtifactPipeline(jobs ...string) string {
	return strings.ReplaceAll(Pipeline(jobs...), "\ncommands =",
		"\nartifacts = [{name = \"report\", paths = [\"out/\"]}]\ncommands =")
}

// PullPath is the API path of pull request n.
func (w *World) PullPath(n uint64) string { return fmt.Sprintf("%s/pulls/%d", w.RepoPath(), n) }

// PullWith opens a pull request as mira with the fields of body.
func (w *World) PullWith(body map[string]any) J {
	w.T.Helper()
	return w.Want(http.StatusCreated, "POST", w.RepoPath()+"/pulls", w.Mira, body).At("pull")
}

// Blocker is the landing blocker of pull request n with code, as the owner
// reads it; nil when there is none.
func (w *World) Blocker(n uint64, code string) *J {
	w.T.Helper()
	for _, b := range w.OK(w.PullPath(n), w.Owner).Items("landing", "blockers") {
		if b.S("code") == code {
			return &b
		}
	}
	return nil
}

// CommitChecks are the checks of commit sha, as mira reads them.
func (w *World) CommitChecks(sha string) J {
	w.T.Helper()
	return w.OK(fmt.Sprintf("%s/commits/%s/checks", w.RepoPath(), sha), w.Mira)
}

// Job is the job view of attempt id, as mira reads it.
func (w *World) Job(id string) J {
	w.T.Helper()
	return w.OK(fmt.Sprintf("%s/jobs/%s", w.RepoPath(), id), w.Mira)
}

// Diagnostics are the owner's diagnostics.
func (w *World) Diagnostics() J {
	w.T.Helper()
	return w.OK("/admin/diagnostics", w.Owner)
}

// Artifact downloads artifact name of commit sha as token; it returns the
// status and the body.
func (w *World) Artifact(sha, name, token string) (int, []byte) {
	w.T.Helper()
	req, err := http.NewRequest("GET", fmt.Sprintf("%s/api/v1%s/commits/%s/artifacts/%s", w.URL, w.RepoPath(), sha, name), nil)
	if err != nil {
		w.T.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.T.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		w.T.Fatal(err)
	}
	return resp.StatusCode, body
}

// TableCounts are the entry counts of every table of the database db, read
// from a copy (opening a database file may write to it).
func TableCounts(t testing.TB, db string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "counted.db")
	if err := os.WriteFile(copied, data, 0o600); err != nil {
		t.Fatal(err)
	}
	counts := map[string]any{}
	edit(t, copied, func(s *store.Store) error {
		return s.Read(func(r *store.Reader) error {
			n, err := r.Counts()
			for name, count := range n {
				counts[name] = float64(count)
			}
			return err
		})
	})
	return counts
}
