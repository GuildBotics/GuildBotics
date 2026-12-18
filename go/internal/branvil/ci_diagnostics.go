package branvil

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The evidence of a job's attempt that agent failure logs and
// protected-branch repair tickets share.

const (
	evidenceAttempts    = 8
	evidenceDeferrals   = 8
	evidenceTests       = 4
	evidenceTestHistory = 4
)

// JobEvidence is what an attempt shows of its failure.
type JobEvidence struct {
	SHA                 string                      `json:"sha"`
	Attempt             uint64                      `json:"attempt"`
	Conclusion          *string                     `json:"conclusion"`
	Runner              *string                     `json:"runner"`
	Allocation          *Allocation                 `json:"allocation"`
	RunnerClaim         *RunnerClaim                `json:"runner_claim"`
	RetryDecision       *RetryDecision              `json:"retry_decision"`
	RunnerDeferralCount int                         `json:"runner_deferral_count"`
	RunnerDeferrals     SortedMap[ResourceDeferral] `json:"runner_deferrals"`
	Resources           *ci.AttemptResources        `json:"resources"`
	PeakMemoryMiB       *uint64                     `json:"peak_memory_mib"`
	OtherAttemptCount   int                         `json:"other_attempt_count"`
	OtherAttempts       []OtherAttempt              `json:"other_attempts"`
	// FailedTestCount is nil when no declared report could be read; zero
	// when it had no failing names.
	FailedTestCount *int          `json:"failed_test_count"`
	TestFailures    []TestHistory `json:"test_failures"`
}

// OtherAttempt is another attempt of the same job on the same commit.
type OtherAttempt struct {
	Attempt    uint64  `json:"attempt"`
	URL        string  `json:"url"`
	Runner     *string `json:"runner"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	Purpose    Purpose `json:"purpose"`
	ReusedFrom *string `json:"reused_from"`
}

// TestHistory is a failing test's latest failures in the repository.
type TestHistory struct {
	Name         string        `json:"name"`
	URL          string        `json:"url"`
	FailureCount int           `json:"failure_count"`
	Failures     []TestFailure `json:"failures"`
}

// JobEvidence is the evidence of attempt id, only for a local attempt of
// repo (the id of a repository the caller may read); nil for none.
func (a *App) JobEvidence(_ context.Context, repo, id string) (*JobEvidence, error) {
	if !ci.ValidAttemptID(id) {
		return nil, nil
	}
	x, err := read(a.Store, func(r *store.Reader) (*Attempt, error) {
		x, err := GetAttempt(r, id)
		if x == nil || x.Repo != repo {
			return nil, err
		}
		return x, err
	})
	if x == nil || err != nil {
		return nil, err
	}
	names := x.FailedTests
	if names == nil {
		names = a.readJUnit(x)
	}
	return read(a.Store, func(r *store.Reader) (*JobEvidence, error) {
		all, err := AttemptsOf(r, x.Repo, x.SHA)
		if err != nil {
			return nil, err
		}
		var others []Attempt
		for i := len(all) - 1; i >= 0; i-- {
			if all[i].ID != x.ID && all[i].Job.Name == x.Job.Name {
				others = append(others, all[i])
			}
		}
		e := &JobEvidence{SHA: x.SHA, Attempt: x.Number, Conclusion: x.Conclusion, Runner: x.Runner,
			Allocation: x.Allocation, RunnerClaim: x.RunnerClaim, RetryDecision: x.RetryDecision,
			RunnerDeferralCount: len(x.RunnerDeferrals), RunnerDeferrals: SortedMap[ResourceDeferral]{},
			Resources: x.Resources, PeakMemoryMiB: x.PeakMemoryMiB, OtherAttemptCount: len(others),
			OtherAttempts: []OtherAttempt{}, TestFailures: []TestHistory{}}
		for _, key := range slices.Sorted(maps.Keys(x.RunnerDeferrals))[:min(len(x.RunnerDeferrals), evidenceDeferrals)] {
			e.RunnerDeferrals[key] = x.RunnerDeferrals[key]
		}
		for _, other := range others[:min(len(others), evidenceAttempts)] {
			e.OtherAttempts = append(e.OtherAttempts, OtherAttempt{Attempt: other.Number, URL: a.jobURL(x.RepoPath, other.ID),
				Runner: other.Runner, Status: other.Status, Conclusion: other.Conclusion, Purpose: other.Purpose,
				ReusedFrom: other.ReusedFrom})
		}
		if names == nil {
			return e, nil
		}
		e.FailedTestCount = ptr(len(*names))
		history := a.BaseURL + repositoryPage(x.RepoPath) + "/test-failures"
		for _, name := range (*names)[:min(len(*names), evidenceTests)] {
			failures, err := testHistory(r, x.Repo, name)
			if err != nil {
				return nil, err
			}
			e.TestFailures = append(e.TestFailures, TestHistory{Name: name, URL: history + "?name=" + encodeSegment(name),
				FailureCount: len(failures), Failures: failures[:min(len(failures), evidenceTestHistory)]})
		}
		return e, nil
	})
}

// encodeSegment percent-encodes every byte of value but ASCII letters and
// digits.
func encodeSegment(value string) string {
	var b strings.Builder
	for _, c := range []byte(value) {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// RunningCIJobs is the number of leased CI jobs the Hub would wait for.
func (a *App) RunningCIJobs() (*int, error) {
	counts, err := read(a.Store, RunningByRunner)
	if err != nil {
		return nil, err
	}
	count := 0
	for _, jobs := range counts {
		count += len(jobs)
	}
	return &count, nil
}
