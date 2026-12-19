package ci

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"fmt"
	"strings"

	"guildbotics/go/internal/base"
)

// JobUserID is the uid and gid jobs run as.
const JobUserID uint32 = 1000

const commandHeadroomMiB = 1024

// JobDef is one job as recorded with its attempts (the snapshot taken when
// the run was registered; retries reuse it).
type JobDef struct {
	VerifiedSHA bool   `json:"verified_sha"`
	Name        string `json:"name"`
	Image       string `json:"image"`
	// OS is what the job runs on: "" for Linux, or the OS of the machines
	// that can take it, in an image built there.
	OS       string   `json:"os,omitzero"`
	Commands []string `json:"commands"`
	// Paths are Git pathspec globs selecting PR-head jobs; empty means every
	// change.
	Paths []string `json:"paths"`
	// TimeoutSecs is the job's own time limit, when it gives one; the runner
	// lowers it to its limit and runs a job that gives none with its limit.
	TimeoutSecs *uint64 `json:"timeout_secs"`
	// TmpfsMiB is the maximum size of the job's /tmp in MiB; nil uses a
	// disk. The member is required, null included.
	TmpfsMiB *uint32 `json:"tmpfs_mib"`
	// RAMWorkspace is the selected work directories with a shared RAM limit
	// after cache restore. The member is required, null included.
	RAMWorkspace *RAMWorkspace `json:"ram_workspace"`
	Artifacts    []ArtifactDef `json:"artifacts"`
	Cache        *CacheDef     `json:"cache"`
}

// UnmarshalJSONFrom reads a job, refusing one without `tmpfs_mib` or
// `ram_workspace`: a record from before they existed.
func (j *JobDef) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	var required struct {
		TmpfsMiB     jsontext.Value `json:"tmpfs_mib"`
		RAMWorkspace jsontext.Value `json:"ram_workspace"`
	}
	if err := base.DecodeJSON(raw, &required); err != nil {
		return err
	}
	type plain JobDef
	return base.DecodeJSON(raw, (*plain)(j))
}

// RAMWorkspace is the work directories a job keeps in memory.
type RAMWorkspace struct {
	Paths  []string `json:"paths"`
	MaxMiB uint32   `json:"max_mib"`
}

// UnmarshalJSONFrom refuses unknown members.
func (w *RAMWorkspace) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain RAMWorkspace
	return decodeDenying(dec, (*plain)(w))
}

// MemoryCapacityAllows is whether the configured VM and host can support a
// RAM workspace.
func (w *RAMWorkspace) MemoryCapacityAllows(tmpfsMiB *uint32, vmMiB uint64, limits JobLimits, totalMiB uint64) bool {
	guest := uint64(w.MaxMiB)
	if tmpfsMiB != nil {
		guest += uint64(*tmpfsMiB)
	}
	return guest+commandHeadroomMiB <= vmMiB &&
		saturatingMul(vmMiB, uint64(limits.MaxJobs)) <= saturatingSub(totalMiB, limits.MemoryReserveMiB(totalMiB))
}

// MemoryAllows is the memory gate shared by admission (reported capacity)
// and VM startup (live capacity). Cache restore and guest support are
// separate checks.
func (w *RAMWorkspace) MemoryAllows(tmpfsMiB *uint32, vmMiB uint64, limits JobLimits, machine *Machine) bool {
	reserve := limits.MemoryReserveMiB(machine.TotalMemoryMiB)
	return w.MemoryCapacityAllows(tmpfsMiB, vmMiB, limits, machine.TotalMemoryMiB) &&
		vmMiB <= saturatingSub(machine.AvailableMemoryMiB, reserve) &&
		(machine.Commit == nil || vmMiB <= saturatingSub(machine.Commit.AvailableMiB, reserve))
}

// Validate checks the size and the directories.
func (w *RAMWorkspace) Validate() error {
	if w.MaxMiB < 1 || w.MaxMiB > 65_536 {
		return message("ram_workspace.max_mib must be between 1 and 65536.")
	}
	if len(w.Paths) < 1 || len(w.Paths) > 8 {
		return message("ram_workspace.paths needs 1 to 8 directories.")
	}
	var seen []string
	for _, path := range w.Paths {
		if err := CheckRelative(path); err != nil {
			return err
		}
		p := strings.TrimRight(path, "/")
		for part := range strings.SplitSeq(p, "/") {
			if part == ".git" {
				return message("ram_workspace.paths cannot include .git.")
			}
		}
		for _, other := range seen {
			if p == other || below(p, other) || below(other, p) {
				return message("ram_workspace.paths cannot overlap.")
			}
		}
		seen = append(seen, p)
	}
	return nil
}

func below(path, parent string) bool {
	rest, ok := strings.CutPrefix(path, parent)
	return ok && strings.HasPrefix(rest, "/")
}

// ArtifactDef is an artifact a job uploads.
type ArtifactDef struct {
	Name string `json:"name"`
	// Paths are files or directories, relative to the work directory.
	Paths []string `json:"paths"`
	// JUnit is a JUnit report to index on the hub, relative to the work
	// directory.
	JUnit *string `json:"junit,omitzero"`
}

// UnmarshalJSONFrom refuses unknown members.
func (a *ArtifactDef) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain ArtifactDef
	return decodeDenying(dec, (*plain)(a))
}

// CacheDef is a job's dependency cache.
type CacheDef struct {
	// Paths are directories (relative to the work directory) restored before
	// and saved after the job.
	Paths []string `json:"paths"`
	// KeyFiles are files whose content is part of the cache key
	// (`go.sum`, ...); a missing member is none.
	KeyFiles []string `json:"key_files,omitzero"`
}

// UnmarshalJSONFrom refuses unknown members.
func (c *CacheDef) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain CacheDef
	return decodeDenying(dec, (*plain)(c))
}

// CacheOwner is the group within which cache generations are
// interchangeable.
type CacheOwner struct {
	Repo  string   `json:"repo"`
	Job   string   `json:"job"`
	User  uint32   `json:"user"`
	Paths []string `json:"paths"`
}

// CacheOwnerForJob is the cache group of job in repo.
func CacheOwnerForJob(repo string, job *JobDef, cache *CacheDef) CacheOwner {
	return CacheOwner{Repo: repo, Job: job.Name, User: JobUserID, Paths: cache.Paths}
}

// Fingerprint is the hex SHA-256 of the owner's compact JSON, members in
// field order: byte for byte what Rust's serde_json hashed.
func (o CacheOwner) Fingerprint() string {
	text, err := base.EncodeJSON(o)
	if err != nil {
		panic(fmt.Sprintf("cache owner only contains strings and a uint32: %v", err))
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

// CheckRelative refuses a path that is not relative and inside the work
// directory: empty, over 512 bytes, absolute, with `\`, `:`, NUL, or an
// empty, `.` or `..` component. One trailing `/` is allowed.
func CheckRelative(path string) error {
	trimmed := strings.TrimSuffix(path, "/")
	ok := trimmed != "" && len(trimmed) <= 512 && !strings.HasPrefix(trimmed, "/") &&
		!strings.ContainsAny(trimmed, "\\\x00:")
	for component := range strings.SplitSeq(trimmed, "/") {
		ok = ok && component != "" && component != "." && component != ".."
	}
	if !ok {
		return message(fmt.Sprintf("'%s' is not a relative path inside the work directory.", path))
	}
	return nil
}

// ValidImage is whether image is an OCI reference by tag,
// `[registry/]name[:tag]` (no digest: which version runs is the image the
// runner's cache holds under the tag), of conservative characters only,
// never starting with `-` (it is passed as an argument).
func ValidImage(image string) bool {
	if image == "" || len(image) > 256 || strings.HasPrefix(image, "-") {
		return false
	}
	for _, c := range []byte(image) {
		if !isASCIIAlphanumeric(c) && !strings.ContainsRune("._-/:", rune(c)) {
			return false
		}
	}
	return true
}

// ValidDigest is whether digest is an image's configuration digest as the
// runner reports it: `sha256:<64 hex>`.
func ValidDigest(digest string) bool {
	h, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

// ValidAttemptID is whether id is `att_` and 26 ASCII letters or digits.
func ValidAttemptID(id string) bool {
	u, ok := strings.CutPrefix(id, "att_")
	if !ok || len(u) != 26 {
		return false
	}
	for _, c := range []byte(u) {
		if !isASCIIAlphanumeric(c) {
			return false
		}
	}
	return true
}

func isASCIIAlphanumeric(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}
