package ci

import (
	"encoding/json/jsontext"
	"errors"
	"time"

	"guildbotics/go/internal/base"
)

// MemberLeaseSecs is the lease length of a claimed member run.
const MemberLeaseSecs = 60

// MemberInventory is what a runner holds for member runs.
type MemberInventory struct {
	Darwin bool `json:"darwin,omitzero"`
	// Snapshots may be missing: none.
	Snapshots   []string          `json:"snapshots,omitzero"`
	Checkouts   []string          `json:"checkouts"`
	Preparation *PreparationState `json:"preparation"`
	// Claude is how Claude Code's own login on the machine stood when the
	// person last did something with it; nil on one not chosen for the tool.
	Claude *ClaudeLogin `json:"claude,omitzero"`
}

// ClaudeLogin is what a machine tells of Claude Code's own login there, which
// stays there: the contract, its state, the operation that found it and the
// disk it is on.
type ClaudeLogin struct {
	UsageFailedAt time.Time         `json:"usage_failed_at,omitzero"`
	Usage         *base.ClaudeUsage `json:"usage,omitzero"`
	Contract      string            `json:"contract"`
	State         string            `json:"state"`
	ID            string            `json:"id"`
	Disk          string            `json:"disk"`
}

// PreparationKind is the step a runner's member-run preparation is at.
type PreparationKind string

const (
	PreparationPreparing PreparationKind = "preparing"
	PreparationReady     PreparationKind = "ready"
	PreparationFailed    PreparationKind = "failed"
)

// UnmarshalText refuses other steps.
func (k *PreparationKind) UnmarshalText(text []byte) error {
	return setVariant(k, text, PreparationPreparing, PreparationReady, PreparationFailed)
}

// PreparationState is {"state": "preparing"}, {"state": "ready"} or
// {"state": "failed", "reason": <failure>}: Reason is set only when failed.
type PreparationState struct {
	State  PreparationKind    `json:"state"`
	Reason PreparationFailure `json:"reason,omitzero"`
}

// UnmarshalJSONFrom reads the state with the reason a failure needs.
func (s *PreparationState) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain PreparationState
	if err := decodeValue(dec, (*plain)(s)); err != nil {
		return err
	}
	if s.State != PreparationFailed {
		s.Reason = ""
	} else if s.Reason == "" {
		return errors.New("missing field `reason`")
	}
	return nil
}

// PreparationFailure is why a member-run preparation failed.
type PreparationFailure string

const (
	FailureCheck             PreparationFailure = "check"
	FailureRuntime           PreparationFailure = "runtime"
	FailurePackage           PreparationFailure = "package"
	FailureImageMissing      PreparationFailure = "image_missing"
	FailureImageMismatch     PreparationFailure = "image_mismatch"
	FailureImageArchitecture PreparationFailure = "image_architecture"
	FailureSnapshot          PreparationFailure = "snapshot"
)

// UnmarshalText refuses other failures.
func (f *PreparationFailure) UnmarshalText(text []byte) error {
	return setVariant(f, text, FailureCheck, FailureRuntime, FailurePackage, FailureImageMissing,
		FailureImageMismatch, FailureImageArchitecture, FailureSnapshot)
}

// MemberClaim is a claimed member run.
type MemberClaim struct {
	ID        string `json:"id"`
	Lease     string `json:"lease"`
	LeaseSecs uint64 `json:"lease_secs"`
}

// MemberPreparation is what the Hub asks a runner to prepare for member runs.
type MemberPreparation struct {
	ReadClaudeUsage bool    `json:"read_claude_usage,omitzero"`
	Version         string  `json:"version"`
	Enabled         bool    `json:"enabled"`
	Snapshot        *string `json:"snapshot"`
	// Tools are the AI CLI tools chosen for the runner: it gets no other.
	Tools  []string `json:"tools"`
	Images []Image  `json:"images"`
	// Claude is present when the Hub could read the person's choices, whether
	// or not the runner takes member runs.
	Claude *ClaudeChoice `json:"claude"`
	// BuildCaches is present when the Hub could read the workspace and
	// member registry.
	BuildCaches *[]string `json:"build_caches"`
}

// ClaudeChoice is what the person chose for Claude Code, which signs in by
// itself on each machine: the contract it uses, whether they chose the tool
// for any machine, and whether this runner is one of them.
type ClaudeChoice struct {
	Contract string `json:"contract"`
	Chosen   bool   `json:"chosen"`
	Here     bool   `json:"here"`
}

// WorkKind is the work a member-run claim hands out.
type WorkKind string

const (
	WorkMember WorkKind = "member"
	WorkIdle   WorkKind = "idle"
)

// UnmarshalText refuses other work.
func (k *WorkKind) UnmarshalText(text []byte) error {
	return setVariant(k, text, WorkMember, WorkIdle)
}

// ClaimedWork is {"work": "member", "claim": ..., "keep": [...]} or
// {"work": "idle", "keep": [...]}: Claim is set only for WorkMember. Keep
// is the checkouts the runner keeps.
type ClaimedWork struct {
	Work  WorkKind     `json:"work"`
	Claim *MemberClaim `json:"claim,omitzero"`
	Keep  []string     `json:"keep"`
}

// UnmarshalJSONFrom reads the work with the claim a member run needs.
func (w *ClaimedWork) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain ClaimedWork
	if err := decodeValue(dec, (*plain)(w)); err != nil {
		return err
	}
	if w.Work != WorkMember {
		w.Claim = nil
	} else if w.Claim == nil {
		return errors.New("missing field `claim`")
	}
	return nil
}
