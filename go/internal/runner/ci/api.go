// Package ci holds the wire and record types the runner shares with
// Branvil's CI, the `[ci]` table of config.toml, and the checks of the
// pipeline's values.
//
// JSON members are those Rust's serde wrote and read. A type Rust declares
// deny_unknown_fields refuses unknown members by itself, whatever options
// its reader passes; the types inside it keep their own rule. Sets that are
// Rust's BTreeSet are []string, written sorted and without duplicates.
package ci

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"time"

	"guildbotics/go/internal/base"
)

// LeaseHeader carries a claimed attempt's or member run's lease.
const LeaseHeader = "x-branvil-lease"

// CacheDecisionBatch is the most cache images asked about in one request.
const CacheDecisionBatch = 128

// CacheDecisionKind is what the Hub decided for a pending cache image.
type CacheDecisionKind string

const (
	CacheKeep    CacheDecisionKind = "keep"
	CacheDiscard CacheDecisionKind = "discard"
	CachePublish CacheDecisionKind = "publish"
)

// CacheDecision is "keep", "discard" or {"publish": <time>}: At is the
// publication time of a CachePublish.
type CacheDecision struct {
	Kind CacheDecisionKind
	At   time.Time
}

// MarshalJSONTo writes the decision as Rust's externally tagged enum.
func (d CacheDecision) MarshalJSONTo(enc *jsontext.Encoder) error {
	if d.Kind != CachePublish {
		return enc.WriteToken(jsontext.String(string(d.Kind)))
	}
	at := base.FormatRFC3339Opts(d.At.UTC(), base.FractionAuto, true)
	return json.MarshalEncode(enc, map[string]string{string(CachePublish): at})
}

// UnmarshalJSONFrom reads "keep", "discard" or {"publish": <RFC 3339 time>}.
func (d *CacheDecision) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() == '"' {
		var kind CacheDecisionKind
		if err := json.UnmarshalDecode(dec, &kind); err != nil {
			return err
		}
		if err := setVariant(&kind, []byte(kind), CacheKeep, CacheDiscard); err != nil {
			return err
		}
		*d = CacheDecision{Kind: kind}
		return nil
	}
	var publish map[string]string
	if err := json.UnmarshalDecode(dec, &publish); err != nil {
		return err
	}
	at, ok := publish[string(CachePublish)]
	if len(publish) != 1 || !ok {
		return errors.New("expected a cache decision")
	}
	t, err := base.ParseRFC3339(at)
	if err != nil {
		return err
	}
	*d = CacheDecision{Kind: CachePublish, At: t.UTC()}
	return nil
}

// RunnerHealth is the Hub's `/runner/health`.
type RunnerHealth struct {
	Version string `json:"version"`
	// MaxJobs and CacheMaxMiB may be missing: a Hub from a different build
	// may only return the version.
	MaxJobs     *uint32 `json:"max_jobs"`
	CacheMaxMiB *uint64 `json:"cache_max_mib"`
}

// RunnerReport is what the runner reports with every claim.
type RunnerReport struct {
	Version        string        `json:"version"`
	MaxJobs        uint32        `json:"max_jobs"`
	Architecture   string        `json:"architecture"`
	Executor       string        `json:"executor"`
	ExecutorState  ExecutorState `json:"executor_state"`
	ExecutorDetail *string       `json:"executor_detail"`
	// NativeDetail is the diagnostic of the jobs for the machine's own OS;
	// ExecutorDetail is of the Linux ones.
	NativeDetail *NativeDetail `json:"native_detail,omitzero"`
	Images       []Image       `json:"images"`
	Accept       bool          `json:"accept"`
	RunningJobs  uint64        `json:"running_jobs"`
	Machine      *Machine      `json:"machine"`
	// CacheGroups are the fingerprints of cache groups with a published
	// generation. Nil means the inventory was unavailable, while an empty
	// inventory means no cache.
	CacheGroups *[]string `json:"cache_groups,omitzero"`
	// RAMUnsupportedImages are the image digests whose guest tool probe
	// failed on this executor.
	RAMUnsupportedImages []string         `json:"ram_unsupported_images,omitempty"`
	MemberRuns           *MemberInventory `json:"member_runs,omitzero"`
}

// UnmarshalJSONFrom refuses unknown members.
func (r *RunnerReport) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain RunnerReport
	return decodeDenying(dec, (*plain)(r))
}

// MatchesHubVersion is whether the report comes from this build.
func (r *RunnerReport) MatchesHubVersion() bool { return r.Version == base.BuildVersion() }

// NativeDetail is the diagnostic of the jobs for OS, a JobDef's.
type NativeDetail struct {
	OS     string `json:"os"`
	Detail string `json:"detail"`
}

// DetailFor is the diagnostic of the jobs for os ("" is Linux).
func (r *RunnerReport) DetailFor(os string) *string {
	if os == "" {
		return r.ExecutorDetail
	}
	if r.NativeDetail == nil || r.NativeDetail.OS != os {
		return nil
	}
	return &r.NativeDetail.Detail
}

// Detail is the diagnostics of the jobs for every OS.
func (r *RunnerReport) Detail() *string {
	switch {
	case r.NativeDetail == nil:
		return r.ExecutorDetail
	case r.ExecutorDetail == nil:
		return &r.NativeDetail.Detail
	}
	return new(*r.ExecutorDetail + "; " + r.NativeDetail.Detail)
}

// CanRun is whether the runner can run this build's jobs.
func (r *RunnerReport) CanRun() bool {
	return r.MatchesHubVersion() && r.ExecutorState == ExecutorReady
}

// Disk measures the filesystem holding the VM volumes. Available excludes reserved blocks.
type Disk struct {
	Total      uint64    `json:"total"`
	Used       uint64    `json:"used"`
	Available  uint64    `json:"available"`
	MeasuredAt time.Time `json:"measured_at"`
}

// Machine is the capacity of the runner's machine.
type Machine struct {
	Disk               *Disk         `json:"disk,omitzero"`
	LogicalCPUs        uint32        `json:"logical_cpus"`
	TotalMemoryMiB     uint64        `json:"total_memory_mib"`
	AvailableMemoryMiB uint64        `json:"available_memory_mib"`
	Commit             *CommitMemory `json:"commit,omitzero"`
}

// UnmarshalJSONFrom refuses unknown members.
func (m *Machine) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain Machine
	return decodeDenying(dec, (*plain)(m))
}

// CommitMemory is the memory the machine can still commit.
type CommitMemory struct {
	AvailableMiB uint64 `json:"available_mib"`
	// StartedAttempts and StartedMemberRuns identify active work already reflected in this
	// sample.
	StartedAttempts   []string `json:"started_attempts"`
	StartedMemberRuns []string `json:"started_member_runs,omitzero"`
}

// UnmarshalJSONFrom refuses unknown members.
func (c *CommitMemory) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain CommitMemory
	return decodeDenying(dec, (*plain)(c))
}

// Usage is the slots, CPUs and memory that work holds or a runner offers.
type Usage struct {
	Slots     uint64
	CPUs      uint64
	MemoryMiB uint64
}

// Plus is u and other together, saturating.
func (u Usage) Plus(other Usage) Usage {
	return Usage{
		Slots:     saturatingAdd(u.Slots, other.Slots),
		CPUs:      saturatingAdd(u.CPUs, other.CPUs),
		MemoryMiB: saturatingAdd(u.MemoryMiB, other.MemoryMiB),
	}
}

func (l JobLimits) MemberAllocation() Usage {
	return Usage{Slots: 1, CPUs: uint64(l.MemberCPUs), MemoryMiB: uint64(l.MemberMemoryMiB)}
}

// Capacity bounds member runs by their own slots and shared memory.
func Capacity(machine *Machine, limits JobLimits) Usage {
	reserve := limits.MemoryReserveMiB(machine.TotalMemoryMiB)
	return Usage{
		Slots:     uint64(limits.MaxMemberRuns),
		MemoryMiB: saturatingSub(machine.TotalMemoryMiB, reserve),
	}
}

// Within checks slots and memory. CPU count is per VM.
func (u Usage) Within(capacity Usage) bool {
	return u.Slots <= capacity.Slots && u.MemoryMiB <= capacity.MemoryMiB
}

// Fits is whether u fits in what a runner with limits offers on machine.
func (u Usage) Fits(machine *Machine, limits JobLimits) bool {
	return u.Within(Capacity(machine, limits))
}

// ExecutorState is whether the runner's executor can run jobs.
type ExecutorState string

const (
	ExecutorReady       ExecutorState = "ready"
	ExecutorUnavailable ExecutorState = "unavailable"
)

// UnmarshalText refuses other states.
func (s *ExecutorState) UnmarshalText(text []byte) error {
	return setVariant(s, text, ExecutorReady, ExecutorUnavailable)
}

// ExecutionLimits are the job resources and artifact limit a claim carries.
type ExecutionLimits struct {
	Limits          JobLimits `json:"limits"`
	ArtifactsMaxMiB uint64    `json:"artifacts_max_mib"`
}
