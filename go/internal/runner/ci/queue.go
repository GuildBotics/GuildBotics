package ci

import (
	"encoding/json/jsontext"
	"strings"
	"unicode/utf8"

	"guildbotics/go/internal/base"
)

// CommitDeferred returns a claimed execution before any job command ran.
// It is a finish request, never a stored conclusion.
const CommitDeferred = "commit_deferred"

// Reuse is a successful execution the runner may reuse after checking its
// image.
type Reuse struct {
	AttemptID   string `json:"attempt_id"`
	SHA         string `json:"sha"`
	ImageDigest string `json:"image_digest"`
	Basis       Basis  `json:"basis"`
}

// Basis is what makes a result reusable: the same tree, or the same input
// digest of the job's paths. Never stored: a reused attempt's basis follows
// from its run's tree and its source's.
type Basis string

const (
	BasisTree  Basis = "tree"
	BasisPaths Basis = "paths"
)

// UnmarshalText refuses other bases.
func (b *Basis) UnmarshalText(text []byte) error {
	return setVariant(b, text, BasisTree, BasisPaths)
}

// AttemptResources are the observations from the three intervals of one
// execution.
type AttemptResources struct {
	Spaces             *Workspaces    `json:"spaces,omitzero"`
	Restore            PhaseResources `json:"restore"`
	Commands           PhaseResources `json:"commands"`
	Save               PhaseResources `json:"save"`
	GuestPeakMemoryMiB *uint64        `json:"guest_peak_memory_mib"`
}

// UnmarshalJSONFrom refuses unknown members.
func (r *AttemptResources) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain AttemptResources
	return decodeDenying(dec, (*plain)(r))
}

// PhaseResources are the sampled process usage and system-wide CPU load
// (in basis points) of one interval.
type PhaseResources struct {
	DiskWriteBytes    *uint64 `json:"disk_write_bytes"`
	CPUTimeMs         *uint64 `json:"cpu_time_ms"`
	HostCPUAverageBps *uint32 `json:"host_cpu_average_bps"`
	HostCPUPeakBps    *uint32 `json:"host_cpu_peak_bps"`
	// HostCPUBusyTicks and HostCPUTotalTicks are the sampler's running
	// totals, never sent.
	HostCPUBusyTicks  uint64 `json:"-"`
	HostCPUTotalTicks uint64 `json:"-"`
}

// UnmarshalJSONFrom refuses unknown members.
func (p *PhaseResources) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain PhaseResources
	return decodeDenying(dec, (*plain)(p))
}

// AddUsage adds the observed disk writes and CPU time; nil is not observed
// and leaves its total as it is.
func (p *PhaseResources) AddUsage(writes, cpu *uint64) {
	p.DiskWriteBytes = addObserved(p.DiskWriteBytes, writes)
	p.CPUTimeMs = addObserved(p.CPUTimeMs, cpu)
}

func addObserved(total, observed *uint64) *uint64 {
	if observed == nil {
		return total
	}
	sum := *observed
	if total != nil {
		sum = saturatingAdd(*total, sum)
	}
	return &sum
}

// ResultInfo is the execution metadata reported by the runner at finish.
type ResultInfo struct {
	ImageDigest   *string           `json:"image_digest"`
	PeakMemoryMiB *uint64           `json:"peak_memory_mib"`
	Resources     *AttemptResources `json:"resources"`
	ReusedFrom    *string           `json:"reused_from"`
	CacheKey      *string           `json:"cache_key"`
	// ImageMissing is that the job did not start for want of its image in
	// the runner's cache; the Hub words the reason.
	ImageMissing bool `json:"image_missing"`
}

// ReleasePointMarker is what a line of a job's output starts with to make
// the commit a release point when the job is part of a passing
// default-branch verification; the rest of the line says why.
const ReleasePointMarker = "::release-point::"

const (
	// MaxReleasePoints is the most release points a job reports.
	MaxReleasePoints = 10
	// MaxReleasePointChars is the longest message kept, in characters.
	MaxReleasePointChars = 200
	// maxLine is the longest line looked at; longer lines are cut there.
	maxLine = 4096
)

// ReleasePointMessage is a release point's message as reported and kept:
// trimmed, and cut to MaxReleasePointChars characters.
func ReleasePointMessage(text string) string {
	text = strings.TrimSpace(text)
	end, chars := 0, 0
	for end < len(text) && chars < MaxReleasePointChars {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
		chars++
	}
	return text[:end]
}

// ReleasePoints are the release points of a job's whole output, read as
// it arrives in pieces of any size, including what its log does not keep.
type ReleasePoints struct {
	line  []byte
	found []string
}

// Read reads the next piece of the output.
func (p *ReleasePoints) Read(piece []byte) {
	for _, b := range piece {
		if b == '\n' {
			p.endLine()
		} else if len(p.line) < maxLine {
			p.line = append(p.line, b)
		}
	}
}

func (p *ReleasePoints) endLine() {
	line := strings.TrimRight(base.UTF8Lossy(p.line), "\r")
	if message, ok := strings.CutPrefix(line, ReleasePointMarker); ok && len(p.found) < MaxReleasePoints {
		p.found = append(p.found, ReleasePointMessage(message))
	}
	p.line = p.line[:0]
}

// Finish is the messages found, the output's last line included.
func (p *ReleasePoints) Finish() []string {
	if len(p.line) > 0 {
		p.endLine()
	}
	return p.found
}

// Workspaces holds only filesystems actually measured by the job VM.
type Workspaces struct {
	Tmp  *SpaceUsage `json:"tmp,omitzero"`
	Work *SpaceUsage `json:"work,omitzero"`
	RAM  *SpaceUsage `json:"ram,omitzero"`
}

type SpaceUsage struct {
	Peak  uint64 `json:"peak"`
	Limit uint64 `json:"limit"`
}
