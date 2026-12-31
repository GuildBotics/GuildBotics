package branvil

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"

	"guildbotics/go/internal/runner/ci"
)

// CICheck is one check of a commit, as the checks endpoint returns it.
type CICheck struct {
	PathSkip *PathSkip `json:"path_skip,omitzero"`
	Name     string    `json:"name"`
	// Status is `queued`, `in_progress`, or `completed`.
	Status string `json:"status"`
	// Conclusion is, when completed, `success`, `failure`, `cancelled`,
	// `timed_out`, `skipped`, or `startup_failure`.
	Conclusion *string `json:"conclusion"`
	AttemptID  *string `json:"attempt_id,omitzero"`
	Attempt    *uint64 `json:"attempt,omitzero"`
	// Runner claimed this attempt, if any.
	Runner         *string         `json:"runner"`
	RunnerRecovery *RunnerRecovery `json:"runner_recovery,omitzero"`
	RetryDecision  *RetryDecision  `json:"retry_decision,omitzero"`
	RetryWait      *RetryWait      `json:"retry_wait,omitzero"`
	DetailsURL     *string         `json:"details_url,omitzero"`
	// Details are why the check is where it is (a failure reason,
	// "superseded", "no runner", "waiting for room in the queue", ...).
	Details           *string    `json:"details,omitzero"`
	CIDisabledRunners []string   `json:"ci_disabled_runners,omitempty"`
	Notices           []CINotice `json:"notices,omitempty"`
	// AwaitedRunners are the disconnected runners a queued check waits for.
	AwaitedRunners []string    `json:"awaited_runners,omitempty"`
	ArtifactNames  []string    `json:"artifact_names"`
	ReusedFrom     *ReusedFrom `json:"reused_from,omitzero"`
	// StartedAt and FinishedAt are when its attempt started and finished.
	StartedAt  *string `json:"started_at,omitzero"`
	FinishedAt *string `json:"finished_at,omitzero"`
	// ExpectedSecs is the median duration of up to 20 recent successes.
	ExpectedSecs *float64 `json:"expected_secs,omitzero"`
}

// ReusedFrom is where a reused result was actually executed (including its
// log and artifacts).
type ReusedFrom struct {
	AttemptID string   `json:"attempt_id"`
	URL       string   `json:"url"`
	SHA       string   `json:"sha"`
	Basis     ci.Basis `json:"basis"`
}

// The reasons a retry waits for a runner.
const (
	RetryWaitOffline     = "offline"
	RetryWaitUnavailable = "unavailable"
	RetryWaitResources   = "resources"
	RetryWaitBusy        = "busy"
	RetryWaitWaiting     = "waiting"
	RetryWaitPreferOther = "prefer_other"
)

// RetryWait is why a queued retry waits: tagged by "reason", with the
// ResourceWait of `resources` and the Until of `prefer_other`.
type RetryWait struct {
	Reason    string
	Resources ResourceWait
	Until     string
}

// MarshalJSONTo writes serde's internally tagged enum.
func (w RetryWait) MarshalJSONTo(enc *jsontext.Encoder) error {
	switch w.Reason {
	case RetryWaitResources:
		return json.MarshalEncode(enc, struct {
			Reason string       `json:"reason"`
			Wait   ResourceWait `json:",embed"`
		}{w.Reason, w.Resources})
	case RetryWaitPreferOther:
		return json.MarshalEncode(enc, struct {
			Reason string `json:"reason"`
			Until  string `json:"until"`
		}{w.Reason, w.Until})
	}
	return json.MarshalEncode(enc, struct {
		Reason string `json:"reason"`
	}{w.Reason})
}

// MergeCheck is the check as a merge records it.
func (c *CICheck) MergeCheck() MergeCheck {
	return MergeCheck{Name: c.Name, Status: c.Status, Conclusion: c.Conclusion, AttemptID: c.AttemptID,
		Attempt: c.Attempt, PathSkip: c.PathSkip}
}

// Recorded is that the check has an attempt (as opposed to a placeholder
// for a required check the run does not have yet).
func (c *CICheck) Recorded() bool { return c.AttemptID != nil }

// Succeeded is a completed success.
func (c *CICheck) Succeeded() bool {
	return c.Status == "completed" && c.Conclusion != nil && *c.Conclusion == "success"
}

// HeadSatisfied is that a required head check accepts it, the service's
// path selection included.
func (c *CICheck) HeadSatisfied() bool {
	return c.Succeeded() || c.Status == "completed" && c.Conclusion != nil && *c.Conclusion == "skipped" && c.PathSkip != nil
}

func placeholder(name, status string, conclusion *string, details string) CICheck {
	return CICheck{Name: name, Status: status, Conclusion: conclusion, Details: &details, ArtifactNames: []string{}}
}

// CIChecks are a commit's checks.
type CIChecks struct {
	// RunRegistered is whether this commit has a locally registered CI run.
	RunRegistered bool      `json:"run_registered"`
	Checks        []CICheck `json:"checks"`
	// ChecksExpected is true when the commit has a pipeline or the
	// repository has required checks: no checks then means "not registered
	// yet", never "no checks".
	ChecksExpected bool `json:"checks_expected"`
}

// RunChecks are run's checks from its latest attempts (checkOf makes each
// one's check), with a placeholder for an invalid pipeline and for every
// job without an attempt; queueMax is the queue's size, as a waiting
// run's placeholders say.
func RunChecks(run *Run, latest []Attempt, queueMax int, checkOf func(*Attempt) CICheck) CIChecks {
	// A formerly skipped job now waiting for capacity is pending, not a
	// satisfied check left over from the old base snapshot.
	var current []*Attempt
	for i := range latest {
		if run.Includes(&latest[i]) {
			current = append(current, &latest[i])
		}
	}
	checks := []CICheck{}
	if run.Pipeline.State == PipelineInvalid {
		checks = append(checks, placeholder("pipeline", "completed", ptr("failure"),
			fmt.Sprintf("The %s of %s is invalid: %s", PipelinePath, run.SHA, run.Pipeline.Message)))
	}
	for _, a := range current {
		checks = append(checks, checkOf(a))
	}
	for _, j := range run.Pipeline.JobList() {
		if slices.ContainsFunc(current, func(a *Attempt) bool { return a.Job.Name == j.Name }) {
			continue
		}
		switch {
		case run.SupersededBy != nil:
			checks = append(checks, placeholder(j.Name, "completed", ptr("cancelled"),
				fmt.Sprintf("Superseded by %s before it was queued.", *run.SupersededBy)))
		case run.Waiting:
			checks = append(checks, placeholder(j.Name, "queued", nil,
				fmt.Sprintf("Waiting for room in the CI queue (%d attempts at most).", queueMax)))
		default:
			checks = append(checks, placeholder(j.Name, "queued", nil,
				"Not queued yet; the reconciler queues it within a minute."))
		}
	}
	return CIChecks{RunRegistered: true, Checks: checks, ChecksExpected: run.Pipeline.State != PipelineAbsent}
}
