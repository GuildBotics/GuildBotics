package branvil

import (
	"fmt"
	"slices"
	"testing"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

func TestAttemptIDsAreFileSafe(t *testing.T) {
	t.Parallel()
	for id, valid := range map[string]bool{
		"att_01JABCDEFGHJKMNPQRSTVWXYZ0": true,
		"att_../../etc/passwd":           false,
		"cmt_01JABCDEFGHJKMNPQRSTVWXYZ0": false,
		"att_01JA":                       false,
	} {
		if ci.ValidAttemptID(id) != valid {
			t.Errorf("%s: %v", id, !valid)
		}
	}
}

func TestRetainsOnlyTheLatestDistinctAttemptsPerTestAndRepository(t *testing.T) {
	t.Parallel()
	failure := func(i int) *TestFailure {
		return &TestFailure{AttemptID: fmt.Sprintf("att_%02d", i), Job: "test", SHA: fmt.Sprintf("sha_%d", i),
			Runner: "linux", FinishedAt: fmt.Sprintf("2026-11-27T00:00:%02d.000Z", i)}
	}
	s := ciStore(t, func(w *store.Writer) error {
		for i := maxAttemptsPerTest; i >= 0; i-- {
			if err := recordTestFailure(w, "repo_1", "runner::test", failure(i)); err != nil {
				return err
			}
		}
		for _, row := range []struct {
			repo, name string
			i          int
		}{{"repo_1", "runner::test", maxAttemptsPerTest}, {"repo_1", "other", 0}, {"repo_2", "runner::test", 0}} {
			if err := recordTestFailure(w, row.repo, row.name, failure(row.i)); err != nil {
				return err
			}
		}
		return nil
	})
	history := func(repo, name string) []TestFailure {
		return must[[]TestFailure](t)(read(s, func(r *store.Reader) ([]TestFailure, error) { return testHistory(r, repo, name) }))
	}
	var shas, want []string
	for _, row := range history("repo_1", "runner::test") {
		shas = append(shas, row.SHA)
	}
	for i := maxAttemptsPerTest; i >= 1; i-- {
		want = append(want, fmt.Sprintf("sha_%d", i))
	}
	if !slices.Equal(shas, want) {
		t.Errorf("%v", shas)
	}
	if len(history("repo_1", "other")) != 1 || len(history("repo_2", "runner::test")) != 1 || len(history("repo_1", "Runner::test")) != 0 {
		t.Error("histories are not per repository and exact test name")
	}
}
