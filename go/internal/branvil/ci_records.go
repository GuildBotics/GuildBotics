package branvil

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/store"
	"guildbotics/go/internal/runner/ci"
)

// The CI records: runs (one per repository and commit) and attempts (one per
// try of a job), stored in ci_runs and ci_attempts with the ix_ci_* indexes.
// Their JSON is serde's of the Rust build, members in declaration order;
// Option is a pointer (written null), skip_serializing_if is omitzero, and a
// BTreeMap is a SortedMap.

// The conclusions a runner may report (`deferred` aside, which returns a
// reuse claim to its place).
var Conclusions = []string{"success", "failure", "cancelled", "timed_out", "skipped", "startup_failure"}

// MaxAutoRetries is the automatic retries of a protected check's failure.
const MaxAutoRetries uint64 = 3

// SortedMap is a map written with its keys in byte order, as Rust's
// BTreeMap.
type SortedMap[V any] map[string]V

// MarshalJSONTo writes the members sorted by key.
func (m SortedMap[V]) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, map[string]V(m), json.Deterministic(true))
}

// The states of a run's pipeline.
const (
	PipelineAbsent  = "absent"
	PipelineInvalid = "invalid"
	PipelineJobs    = "jobs"
)

// PipelineState is what a run's pipeline turned out to be: absent (the
// commit has no .guildbotics-ci.toml), invalid (Message says why), or its
// Jobs. Written as serde's internally tagged enum, {"state": ...}.
type PipelineState struct {
	State   string
	Message string
	Jobs    []ci.JobDef
}

// MarshalJSONTo writes the tag, then the variant's member.
func (p PipelineState) MarshalJSONTo(enc *jsontext.Encoder) error {
	switch p.State {
	case PipelineInvalid:
		return json.MarshalEncode(enc, struct {
			State   string `json:"state"`
			Message string `json:"message"`
		}{p.State, p.Message})
	case PipelineJobs:
		return json.MarshalEncode(enc, struct {
			State string      `json:"state"`
			Jobs  []ci.JobDef `json:"jobs"`
		}{p.State, p.Jobs})
	}
	return json.MarshalEncode(enc, struct {
		State string `json:"state"`
	}{PipelineAbsent})
}

// UnmarshalJSONFrom reads a tagged state; the variant's member is required.
func (p *PipelineState) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	var tag struct {
		State string `json:"state"`
	}
	if err := store.Decode(raw, &tag); err != nil {
		return err
	}
	switch tag.State {
	case PipelineAbsent:
		*p = PipelineState{State: PipelineAbsent}
		return nil
	case PipelineInvalid:
		var v struct {
			Message string `json:"message"`
		}
		err = store.Decode(raw, &v)
		*p = PipelineState{State: PipelineInvalid, Message: v.Message}
		return err
	case PipelineJobs:
		var v struct {
			Jobs []ci.JobDef `json:"jobs"`
		}
		err = store.Decode(raw, &v)
		*p = PipelineState{State: PipelineJobs, Jobs: v.Jobs}
		return err
	}
	return fmt.Errorf("unknown variant `%s`, expected one of `absent`, `invalid`, `jobs`", tag.State)
}

// JobList is the jobs of a pipeline that has them, none otherwise.
func (p *PipelineState) JobList() []ci.JobDef {
	if p.State != PipelineJobs {
		return nil
	}
	return p.Jobs
}

// sameJSON is Rust's PartialEq of two records: whether they are written
// the same.
func sameJSON(a, b any) bool {
	x, errX := store.Encode(a)
	y, errY := store.Encode(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// sameJob is whether two job definitions are the same definition.
func sameJob(a, b *ci.JobDef) bool { return sameJSON(a, b) }

// hasJob is whether jobs has the definition job.
func hasJob(jobs []ci.JobDef, job *ci.JobDef) bool {
	return slices.ContainsFunc(jobs, func(j ci.JobDef) bool { return sameJob(&j, job) })
}

// SelectionBase is the exact pull request and base snapshot a commit's
// jobs were selected against.
type SelectionBase struct {
	Pull      uint64  `json:"pull"`
	Base      string  `json:"base"`
	BaseSHA   string  `json:"base_sha"`
	MergeBase *string `json:"merge_base"`
}

// JobSelection is which jobs of a pull request head run.
type JobSelection struct {
	// PostMergeJobs are the jobs the pipelines of the bases and the head run
	// only after merge (App.postMergeJobs).
	PostMergeJobs []string        `json:"post_merge_jobs"`
	Bases         []SelectionBase `json:"bases"`
	SkippedJobs   []string        `json:"skipped_jobs"`
}

// SkipReason is why the service skipped a job.
type SkipReason string

const (
	SkipPaths     SkipReason = "paths"
	SkipPostMerge SkipReason = "post_merge"
)

// UnmarshalText refuses other reasons.
func (s *SkipReason) UnmarshalText(text []byte) error {
	return setVariant(s, text, SkipPaths, SkipPostMerge)
}

// PathSkip is a service decision to skip a job, never a conclusion a runner
// supplied.
type PathSkip struct {
	Reason SkipReason      `json:"reason"`
	Paths  []string        `json:"paths"`
	Bases  []SelectionBase `json:"bases"`
}

// Text is the skip's explanation, the details of its attempt.
func (s *PathSkip) Text() string {
	if s.Reason == SkipPostMerge {
		return "post-merge only"
	}
	bases := make([]string, len(s.Bases))
	for i, b := range s.Bases {
		mergeBase := "unknown"
		if b.MergeBase != nil {
			mergeBase = *b.MergeBase
		}
		bases[i] = fmt.Sprintf("%s (!%d base %s at %s)", mergeBase, b.Pull, b.Base, b.BaseSHA)
	}
	return "no file matching paths changed since " + strings.Join(bases, "; ")
}

// MergeCheck is one check as a merge or a verification recorded it.
type MergeCheck struct {
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Conclusion *string   `json:"conclusion"`
	AttemptID  *string   `json:"attempt_id,omitzero"`
	Attempt    *uint64   `json:"attempt,omitzero"`
	PathSkip   *PathSkip `json:"path_skip,omitzero"`
}

// PriorCheck is a head's check before a protected branch started verifying
// the same commit.
type PriorCheck struct {
	Result MergeCheck  `json:"result"`
	Reuse  *PriorReuse `json:"reuse,omitzero"`
}

// PriorReuse is the result a prior check reused.
type PriorReuse struct {
	AttemptID string   `json:"attempt_id"`
	SHA       string   `json:"sha"`
	Basis     ci.Basis `json:"basis"`
}

// Run is the CI of one commit of one repository.
type Run struct {
	Selection          *JobSelection `json:"selection"`
	BeforeVerification *[]PriorCheck `json:"before_verification,omitzero"`
	Repo               string        `json:"repo"`
	RepoPath           string        `json:"repo_path"`
	SHA                string        `json:"sha"`
	// Tree is the commit's tree; nil only for upgraded runs whose commit is
	// no longer in Git, which cannot supply reusable results.
	Tree      *string `json:"tree"`
	Seq       uint64  `json:"seq"`
	CreatedAt string  `json:"created_at"`
	// Branches are those whose tip this commit is and that asked for CI of
	// it. When the last one moves away, the run is superseded.
	Branches []string `json:"branches"`
	// Pipeline is the commit's own pipeline.
	Pipeline PipelineState `json:"pipeline"`
	// CacheScope is `protected` (a protected branch asked) or
	// `branch:<name>`; only the jobs of a protected run save the cache.
	CacheScope string `json:"cache_scope"`
	// Waiting is that the jobs did not fit into the queue yet; they are
	// admitted in order when room frees up.
	Waiting      bool    `json:"waiting"`
	SupersededBy *string `json:"superseded_by"`
	// ProtectedBranches asked for this run; kept when they move.
	ProtectedBranches []string `json:"protected_branches"`
	// CacheLandedAt is when this exact head was incorporated into a
	// protected branch.
	CacheLandedAt *string `json:"cache_landed_at"`
	// Inputs are the input digest of every job with paths, by job name, as
	// of the latest registration (App.jobInputs).
	Inputs SortedMap[string] `json:"inputs"`
	// Pulls are the pull requests whose head asked for CI of this commit,
	// ascending; kept when the head moves on or lands.
	Pulls []uint64 `json:"pulls"`
}

// Skips is whether the run's selection skips job name.
func (r *Run) Skips(name string) bool {
	return r.Selection != nil && slices.Contains(r.Selection.SkippedJobs, name)
}

// Includes is whether a is part of the run's current checks: a previous
// selection's skip is history once the job must actually execute.
func (r *Run) Includes(a *Attempt) bool { return a.PathSkip == nil || r.Skips(a.Job.Name) }

// ArtifactMeta is an uploaded artifact.
type ArtifactMeta struct {
	Name  string `json:"name"`
	Bytes uint64 `json:"bytes"`
}

// Purpose is why a job runs; only checks affect a commit's readiness.
type Purpose string

const (
	PurposeCheck      Purpose = "check"
	PurposeProbe      Purpose = "probe"
	PurposeHistorical Purpose = "historical"
)

// UnmarshalText refuses other purposes.
func (p *Purpose) UnmarshalText(text []byte) error {
	return setVariant(p, text, PurposeCheck, PurposeProbe, PurposeHistorical)
}

// AutoRetry places an automatic retry in the first failed attempt's retry
// budget.
type AutoRetry struct {
	RootAttempt string `json:"root_attempt"`
	Number      uint64 `json:"number"`
}

// RunnerSelection is the runner a manual retry asked for, or those it
// excludes.
type RunnerSelection struct {
	Runner         *string  `json:"runner"`
	ExcludeRunners []string `json:"exclude_runners"`
}

// UnmarshalJSONFrom refuses unknown members; a missing exclude_runners is
// none.
func (s *RunnerSelection) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	var in struct {
		Runner         *string  `json:"runner"`
		ExcludeRunners []string `json:"exclude_runners,omitzero"`
	}
	if err := base.DecodeJSON(raw, &in, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	*s = RunnerSelection(in)
	return nil
}

// IsEmpty is no selection.
func (s *RunnerSelection) IsEmpty() bool { return s.Runner == nil && len(s.ExcludeRunners) == 0 }

func (s *RunnerSelection) allows(runner string) bool {
	key := fold(runner)
	return (s.Runner == nil || fold(*s.Runner) == key) &&
		!slices.ContainsFunc(s.ExcludeRunners, func(name string) bool { return fold(name) == key })
}

// RetryDecision is who asked for a retry and where it may run.
type RetryDecision struct {
	SourceAttempt string `json:"source_attempt"`
	// RequestedBy nil is a scheduling decision by Branvil.
	RequestedBy      *string         `json:"requested_by"`
	Selection        RunnerSelection `json:"selection"`
	AfterFailure     bool            `json:"after_failure"`
	FailedRunner     *string         `json:"failed_runner"`
	PreferOtherUntil *string         `json:"prefer_other_until"`
}

func retryDecisionOf(old *Attempt, requestedBy *string, selection RunnerSelection) RetryDecision {
	d := RetryDecision{SourceAttempt: old.ID, RequestedBy: requestedBy, Selection: selection, AfterFailure: old.Failed()}
	if old.Failed() {
		d.FailedRunner = clonePtr(old.Runner)
	}
	return d
}

func (d *RetryDecision) isFailedRunner(runner string) bool {
	return d.FailedRunner != nil && fold(*d.FailedRunner) == fold(runner)
}

func (d *RetryDecision) afterInterruption() *RetryDecision {
	next := *d
	next.PreferOtherUntil = nil
	return &next
}

// RunnerRecovery is a success on another runner after a failure.
type RunnerRecovery struct {
	FailedAttempt    string `json:"failed_attempt"`
	FailedRunner     string `json:"failed_runner"`
	SuccessfulRunner string `json:"successful_runner"`
}

// CINotice is a sentence of the CI message catalog (ciMessage) and what it
// names; the GUI shows it in its own language.
type CINotice struct {
	Key    string            `json:"key"`
	Params map[string]string `json:"params"`
}

// noticeText is notices in English.
func noticeText(notices []CINotice) string {
	texts := make([]string, len(notices))
	for i, n := range notices {
		var values []string
		for name, value := range n.Params {
			values = append(values, "{{"+name+"}}", value)
		}
		texts[i] = strings.NewReplacer(values...).Replace(ciMessage(n.Key))
	}
	return strings.Join(texts, " ")
}

// registerImage is how to give a runner the image of job.
func registerImage(job *ci.JobDef) CINotice {
	return CINotice{"register_" + cmp.Or(job.OS, "linux") + "_image", map[string]string{"image": job.Image}}
}

// diagnostic is what a runner says of its machine.
func diagnostic(detail string) CINotice {
	return CINotice{"runner_diagnostic", map[string]string{"detail": cut(detail)}}
}

// Attempt is one try of one job.
type Attempt struct {
	VerifiedSHA     *string                     `json:"verified_sha"`
	PathSkip        *PathSkip                   `json:"path_skip"`
	ID              string                      `json:"id"`
	Purpose         Purpose                     `json:"purpose"`
	AutoRetry       *AutoRetry                  `json:"auto_retry"`
	RetryDecision   *RetryDecision              `json:"retry_decision"`
	RunnerDeferrals SortedMap[ResourceDeferral] `json:"runner_deferrals"`
	// WaitForRunner keeps an absence retry queued until a runner claims it.
	WaitForRunner bool      `json:"wait_for_runner"`
	Repo          string    `json:"repo"`
	RepoPath      string    `json:"repo_path"`
	SHA           string    `json:"sha"`
	Job           ci.JobDef `json:"job"`
	// ImageDigest is the configuration digest of the image the job ran on,
	// as its runner reported it.
	ImageDigest   *string              `json:"image_digest"`
	Allocation    *Allocation          `json:"allocation"`
	RunnerClaim   *RunnerClaim         `json:"runner_claim"`
	PeakMemoryMiB *uint64              `json:"peak_memory_mib"`
	Resources     *ci.AttemptResources `json:"resources"`
	Spaces        *ci.Workspaces       `json:"spaces,omitzero"`
	// ReusedFrom is the actual execution whose result this attempt reused,
	// reported at finish.
	ReusedFrom *string `json:"reused_from"`
	// CacheKey is the computed dependency-cache key of an execution.
	CacheKey *string `json:"cache_key"`
	// ReleasePoints are what the job's output printed, as its runner
	// reported them.
	ReleasePoints []string `json:"release_points"`
	// AllowReuse is false for manual and automatic retries (interruption
	// requeues included), which must execute.
	AllowReuse        bool     `json:"allow_reuse"`
	Number            uint64   `json:"number"`
	Seq               uint64   `json:"seq"`
	Status            string   `json:"status"`
	Conclusion        *string  `json:"conclusion"`
	Details           *string  `json:"details"`
	CIDisabledRunners []string `json:"ci_disabled_runners"`
	// Notices are why no runner could start it, which Details says in English.
	Notices []CINotice `json:"notices,omitempty"`
	// LeaseHash is the hex SHA-256 of the current lease (the lease itself
	// is only given to the runner that claimed the attempt).
	LeaseHash       *string `json:"lease_hash"`
	LeaseExpiresAt  *string `json:"lease_expires_at"`
	CancelRequested bool    `json:"cancel_requested"`
	Runner          *string `json:"runner"`
	CacheScope      string  `json:"cache_scope"`
	Network         bool    `json:"network"`
	CreatedAt       string  `json:"created_at"`
	StartedAt       *string `json:"started_at"`
	FinishedAt      *string `json:"finished_at"`
	// AfterInterrupt is that it was queued because the previous one was
	// interrupted.
	AfterInterrupt bool `json:"after_interrupt"`
	// Superseded is that a newer commit replaced its commit on every branch.
	Superseded bool           `json:"superseded"`
	Artifacts  []ArtifactMeta `json:"artifacts"`
	// FailedTests are the exact failing names of the declared JUnit report,
	// when it was read: sorted, once each.
	FailedTests *[]string `json:"failed_tests,omitzero"`
	// LogsPruned and ArtifactsPruned are deletions by retention.
	LogsPruned      bool `json:"logs_pruned"`
	ArtifactsPruned bool `json:"artifacts_pruned"`
	// Inputs is the run's input digest of the job when it was claimed; nil
	// for a job without paths or one claimed before its run had one.
	Inputs *string `json:"inputs"`
}

// Allocation is what a claimed execution holds of its runner.
type Allocation struct {
	CPUs              uint32 `json:"cpus"`
	VMMemoryMiB       uint64 `json:"vm_memory_mib"`
	ReservedMemoryMiB uint64 `json:"reserved_memory_mib"`
}

func (a Allocation) resources() resources {
	return resources{cpus: uint64(a.CPUs), memory: a.ReservedMemoryMiB}
}

// MachineSnapshot is a runner's machine report at a claim or deferral.
type MachineSnapshot struct {
	LogicalCPUs        uint32  `json:"logical_cpus"`
	TotalMemoryMiB     uint64  `json:"total_memory_mib"`
	AvailableMemoryMiB uint64  `json:"available_memory_mib"`
	CommitAvailableMiB *uint64 `json:"commit_available_mib"`
}

func snapshotOf(m *ci.Machine) *MachineSnapshot {
	if m == nil {
		return nil
	}
	s := &MachineSnapshot{LogicalCPUs: m.LogicalCPUs, TotalMemoryMiB: m.TotalMemoryMiB, AvailableMemoryMiB: m.AvailableMemoryMiB}
	if m.Commit != nil {
		s.CommitAvailableMiB = &m.Commit.AvailableMiB
	}
	return s
}

// RunnerClaim is what the claim saw of the runner.
type RunnerClaim struct {
	Machine *MachineSnapshot `json:"machine"`
	// MemorySamples is zero when the estimate uses the VM size, nil for a
	// reuse claim.
	MemorySamples *uint64      `json:"memory_samples"`
	Budget        *ClaimBudget `json:"budget"`
}

// ClaimBudget is what remained of the runner after the claim.
type ClaimBudget struct {
	MemoryReserveMiB   uint64  `json:"memory_reserve_mib"`
	RemainingCPUs      uint64  `json:"remaining_cpus"`
	RemainingMemoryMiB uint64  `json:"remaining_memory_mib"`
	RemainingCommitMiB *uint64 `json:"remaining_commit_mib"`
}

// ResourceWait is a queued attempt a runner could not start for want of
// resources.
type ResourceWait struct {
	AttemptID          string `json:"attempt_id"`
	Repo               string `json:"repo"`
	Job                string `json:"job"`
	CPUShortfall       uint64 `json:"cpu_shortfall"`
	MemoryShortfallMiB uint64 `json:"memory_shortfall_mib"`
	CommitShortfallMiB uint64 `json:"commit_shortfall_mib"`
}

// ResourceDeferral is a runner's ResourceWait as recorded on the attempt.
type ResourceDeferral struct {
	At      string           `json:"at"`
	Machine *MachineSnapshot `json:"machine"`
	ResourceWait
}

// MarshalJSONTo writes the wait's members after the deferral's (serde's
// flatten).
func (d ResourceDeferral) MarshalJSONTo(enc *jsontext.Encoder) error {
	type plain struct {
		At      string           `json:"at"`
		Machine *MachineSnapshot `json:"machine"`
		Wait    ResourceWait     `json:",embed"`
	}
	return json.MarshalEncode(enc, plain{d.At, d.Machine, d.ResourceWait})
}

// UnmarshalJSONFrom reads the flattened members.
func (d *ResourceDeferral) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	var v struct {
		At      string           `json:"at"`
		Machine *MachineSnapshot `json:"machine"`
		Wait    ResourceWait     `json:",embed"`
	}
	if err := store.Decode(raw, &v); err != nil {
		return err
	}
	*d = ResourceDeferral{At: v.At, Machine: v.Machine, ResourceWait: v.Wait}
	return nil
}

// Failed is a failure, a time-out or a failure to start.
func (a *Attempt) Failed() bool {
	return a.Conclusion != nil && slices.Contains([]string{"failure", "timed_out", "startup_failure"}, *a.Conclusion)
}

func (a *Attempt) concluded(conclusion string) bool {
	return a.Conclusion != nil && *a.Conclusion == conclusion
}

// AllowsRunner is whether a manual retry's selection lets runner take it.
func (a *Attempt) AllowsRunner(runner string) bool {
	return a.RetryDecision == nil || a.RetryDecision.Selection.allows(runner)
}

// RunnerRecovery is the earlier failure of the same check on another
// runner this success recovered from, if any.
func (a *Attempt) RunnerRecovery(history []Attempt) *RunnerRecovery {
	if a.Runner == nil || !a.concluded("success") || a.ReusedFrom != nil {
		return nil
	}
	for i := len(history) - 1; i >= 0; i-- {
		h := &history[i]
		if h.Purpose != PurposeCheck || !sameJob(&h.Job, &a.Job) || h.Number >= a.Number ||
			!h.Failed() && !h.concluded("success") || h.Runner == nil || h.ReusedFrom != nil {
			continue
		}
		if !h.Failed() || fold(*h.Runner) == fold(*a.Runner) {
			return nil
		}
		return &RunnerRecovery{FailedAttempt: h.ID, FailedRunner: *h.Runner, SuccessfulRunner: *a.Runner}
	}
	return nil
}

// recoveryHint is what follows a's failure: next, the attempt queued in its
// place (nil when there is none), or what is left to do.
func (a *Attempt) recoveryHint(next *Attempt) CINotice {
	switch {
	case next != nil && next.AutoRetry != nil:
		return CINotice{"automatic_retry_queued", map[string]string{"attempt": next.ID,
			"number": strconv.FormatUint(next.AutoRetry.Number, 10), "max": strconv.FormatUint(MaxAutoRetries, 10)}}
	case next != nil:
		return CINotice{"queued_again", map[string]string{"attempt": next.ID}}
	case a.Purpose == PurposeProbe:
		return CINotice{"probe_follows", map[string]string{}}
	case a.Purpose == PurposeHistorical:
		return CINotice{"historical", map[string]string{}}
	}
	return CINotice{"retry_job", map[string]string{}}
}

// explain records why no runner could start a, by notices and the runners
// with CI off, and its recovery, next being the attempt queued in its place.
func (a *Attempt) explain(notices []CINotice, next *Attempt) {
	a.Notices = append(notices, a.recoveryHint(next))
	said := a.Notices
	if len(a.CIDisabledRunners) > 0 {
		said = append([]CINotice{{"runners_disabled", map[string]string{"names": strings.Join(a.CIDisabledRunners, ", ")}}}, said...)
	}
	a.Details = ptr(cut(noticeText(said)))
}

// DisplayDetails are the details as shown: an automatic retry says which.
func (a *Attempt) DisplayDetails() *string {
	if a.AutoRetry == nil {
		return a.Details
	}
	text := fmt.Sprintf("Automatic retry %d/%d of %s.", a.AutoRetry.Number, MaxAutoRetries, a.AutoRetry.RootAttempt)
	if a.Details != nil {
		text += " " + *a.Details
	}
	return &text
}

// HasArtifacts is that it uploaded artifacts retention has not deleted.
func (a *Attempt) HasArtifacts() bool { return len(a.Artifacts) > 0 && !a.ArtifactsPruned }

// AttemptKey is an attempt's key in ci_attempts.
func AttemptKey(id string) []byte { return store.Key{}.S(id) }

// RunKey is a run's key in ci_runs.
func RunKey(repo, sha string) []byte { return store.Key{}.S(repo).S(sha) }

// pullRunKey is the ix_ci_pull key of a commit pull request pull asked CI
// of.
func pullRunKey(repo string, pull uint64, sha string) []byte {
	return store.Key{}.S(repo).U(pull).S(sha)
}

// PullSHAs are every commit pull request pull of repo asked CI of.
func PullSHAs(r *store.Reader, repo string, pull uint64) ([]string, error) {
	raws, err := r.PrefixRaw(store.IxCIPull, store.Key{}.S(repo).U(pull), nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	shas := make([]string, len(raws))
	for i, raw := range raws {
		parts, ok := store.DecodeKey(raw.Key, "sus")
		if !ok {
			return nil, errInternal("bad pull run index")
		}
		shas[i] = parts[2].Str
	}
	return shas, nil
}

// runIndex is the index entries of a run.
func runIndex(r *Run) []ixEntry {
	var out []ixEntry
	for _, pull := range r.Pulls {
		out = append(out, ixEntry{store.IxCIPull, pullRunKey(r.Repo, pull, r.SHA), RunKey(r.Repo, r.SHA)})
	}
	if r.Tree != nil {
		out = append(out, ixEntry{store.IxCITree, store.Key{}.S(r.Repo).S(*r.Tree).S(r.SHA), RunKey(r.Repo, r.SHA)})
	}
	if r.Waiting {
		out = append(out, ixEntry{store.IxCIWaiting, store.Key{}.U(r.Seq), RunKey(r.Repo, r.SHA)})
	}
	return out
}

// attemptIndex is the index entries of an attempt.
func attemptIndex(a *Attempt) []ixEntry {
	id := []byte(a.ID)
	out := []ixEntry{{store.IxCISha, store.Key{}.S(a.Repo).S(a.SHA).S(a.Job.Name).U(a.Number), id}}
	actualSuccess := a.concluded("success") && a.ReusedFrom == nil
	if a.Status == "completed" && actualSuccess && !a.LogsPruned && !a.ArtifactsPruned && a.Inputs != nil {
		out = append(out, ixEntry{store.IxCIInputs, store.Key{}.S(a.Repo).S(a.Job.Name).S(*a.Inputs).S(a.ID), id})
	}
	if actualSuccess && a.Allocation != nil && a.Resources != nil && a.Resources.GuestPeakMemoryMiB != nil &&
		a.FinishedAt != nil {
		if finished, err := base.ParseRFC3339(*a.FinishedAt); err == nil && finished.UnixMilli() >= 0 {
			key := memoryKey(a, a.Allocation.CPUs, a.Allocation.VMMemoryMiB).
				U(^uint64(0) - uint64(finished.UnixMilli())).S(a.ID)
			out = append(out, ixEntry{store.IxCIMemory, key, store.Key{}.U(*a.Resources.GuestPeakMemoryMiB)})
		}
	}
	switch a.Status {
	case "queued":
		out = append(out, ixEntry{store.IxCIPending, store.Key{}.U(a.Seq), id})
	case "in_progress":
		out = append(out, ixEntry{store.IxCIActive, store.Key{}.S(a.ID), []byte{}})
	}
	return out
}

func memoryKey(a *Attempt, cpus uint32, memoryMiB uint64) store.Key {
	return store.Key{}.S(a.Repo).S(a.Job.Name).U(uint64(cpus)).U(memoryMiB)
}

// PutRun writes a run and its index entries, when it changed.
func PutRun(w *store.Writer, run *Run) error {
	old, err := GetRun(&w.Reader, run.Repo, run.SHA)
	if err != nil {
		return err
	}
	var oldIndex []ixEntry
	if old != nil {
		if sameJSON(old, run) {
			return nil
		}
		oldIndex = runIndex(old)
	}
	return putIndexed(w, store.CIRuns, RunKey(run.Repo, run.SHA), oldIndex, run, runIndex(run))
}

// putAttempt writes an attempt (old is what it replaces, nil for a new one)
// and then its run again, as Rust does: the run's own record is unchanged.
func putAttempt(w *store.Writer, old, a *Attempt) error {
	var oldIndex []ixEntry
	if old != nil {
		oldIndex = attemptIndex(old)
	}
	if err := putIndexed(w, store.CIAttempts, AttemptKey(a.ID), oldIndex, a, attemptIndex(a)); err != nil {
		return err
	}
	run, err := GetRun(&w.Reader, a.Repo, a.SHA)
	if err != nil || run == nil {
		return err
	}
	return PutRun(w, run)
}

// GetRun is the run of repo's commit sha, nil when there is none.
func GetRun(r *store.Reader, repo, sha string) (*Run, error) {
	return getRecord[Run](r, store.CIRuns, RunKey(repo, sha))
}

// GetAttempt is the attempt id, nil when there is none.
func GetAttempt(r *store.Reader, id string) (*Attempt, error) {
	return getRecord[Attempt](r, store.CIAttempts, AttemptKey(id))
}

func getRecord[T any](r *store.Reader, table store.Table, key []byte) (*T, error) {
	var v T
	found, err := r.Get(table, key, &v)
	if err != nil || !found {
		return nil, err
	}
	return &v, nil
}

// AttemptsOf is every attempt of a commit, in (job, number) order.
func AttemptsOf(r *store.Reader, repo, sha string) ([]Attempt, error) {
	raws, err := r.PrefixRaw(store.IxCISha, store.Key{}.S(repo).S(sha), nil, store.NoLimit)
	if err != nil {
		return nil, err
	}
	var out []Attempt
	for _, raw := range raws {
		a, err := GetAttempt(r, string(raw.Value))
		if err != nil {
			return nil, err
		}
		if a != nil {
			out = append(out, *a)
		}
	}
	return out, nil
}

// CurrentAttempts is the latest attempt of every job of jobs that ran that
// very definition; attempts of another definition are history.
func CurrentAttempts(r *store.Reader, repo, sha string, jobs []ci.JobDef) ([]Attempt, error) {
	all, err := AttemptsOf(r, repo, sha)
	if err != nil {
		return nil, err
	}
	var out []Attempt
	for _, a := range all {
		if a.Purpose != PurposeCheck || !hasJob(jobs, &a.Job) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Job.Name == a.Job.Name {
			out[n-1] = a
		} else {
			out = append(out, a)
		}
	}
	return out, nil
}

// setVariant sets *v to text when it is one of variants, as serde reads a
// unit variant.
func setVariant[T ~string](v *T, text []byte, variants ...T) error {
	for _, variant := range variants {
		if string(text) == string(variant) {
			*v = variant
			return nil
		}
	}
	names := make([]string, len(variants))
	for i, variant := range variants {
		names[i] = "`" + string(variant) + "`"
	}
	expected := strings.Join(names, " or ")
	if len(names) > 2 {
		expected = "one of " + strings.Join(names, ", ")
	}
	return fmt.Errorf("unknown variant `%s`, expected %s", text, expected)
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func ptr[T any](v T) *T { return &v }
