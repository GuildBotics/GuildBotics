package ci

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/base"
)

// RunnerMode is the legacy Hub switch of `[ci] runner`.
type RunnerMode string

const (
	RunnerOff  RunnerMode = "off"
	RunnerAuto RunnerMode = "auto"
)

// UnmarshalText refuses other modes.
func (m *RunnerMode) UnmarshalText(text []byte) error {
	return setVariant(m, text, RunnerOff, RunnerAuto)
}

// Config is the `[ci]` table of config.toml: service-side limits, runner
// settings, and the executor settings read by `guildbotics runner`. Read
// it with ParseConfig; every key is optional and unknown keys are refused.
type Config struct {
	// Runner is the legacy Hub switch, used until a per-runner value is saved.
	Runner *RunnerMode `toml:"runner,omitempty"`
	// QueueMax is the admission limit: classes 1–3 count only their queued
	// attempts; 4a/4b count all queued attempts. Waiting runs enter in class
	// then seq order. Total queued work can approach twice this limit,
	// excluding bypasses. Manual retries count against their class after
	// replacing the failure.
	QueueMax uint64 `toml:"queue_max"`
	// LeaseSecs is the lease length of a claimed attempt; the runner renews
	// it by heartbeat.
	LeaseSecs uint64 `toml:"lease_secs"`
	// RunnerAbsentSecs: queued attempts conclude `startup_failure` when no
	// runner has contacted the service for this long.
	RunnerAbsentSecs uint64 `toml:"runner_absent_secs"`
	// StopWaitSecs is how long a stopping service (SIGTERM) waits for the
	// running jobs to finish; the ones still running then are queued again
	// in their place.
	StopWaitSecs uint64 `toml:"stop_wait_secs"`
	// LogMaxMiB is the log size kept per attempt.
	LogMaxMiB uint64 `toml:"log_max_mib"`
	// ArtifactMaxMiB is the size of one artifact.
	ArtifactMaxMiB uint64 `toml:"artifact_max_mib"`
	// RetentionDays: logs and artifacts of attempts finished longer ago are
	// deleted.
	RetentionDays uint64 `toml:"retention_days"`
	// ArtifactRetentionDays: artifacts of attempts finished longer ago are
	// deleted; their logs stay for RetentionDays.
	ArtifactRetentionDays uint64         `toml:"artifact_retention_days"`
	Executor              ExecutorConfig `toml:"executor"`
	// RunnerLimits are `[ci.runner_limits.<runner>]`, read by hand.
	RunnerLimits map[string]RunnerSettings `toml:"-"`
}

// DefaultConfig is the `[ci]` table when config.toml gives none.
func DefaultConfig() Config {
	return Config{
		QueueMax:              256,
		LeaseSecs:             60,
		RunnerAbsentSecs:      120,
		StopWaitSecs:          3600,
		LogMaxMiB:             16,
		ArtifactMaxMiB:        64,
		RetentionDays:         30,
		ArtifactRetentionDays: 7,
		Executor:              DefaultExecutorConfig(),
	}
}

// RunnerSettings is one runner's switches and job resources. A switch-only
// entry (Limits nil) keeps inheriting the default job resources.
type RunnerSettings struct {
	CIEnabled         *bool
	MemberRunsEnabled *bool
	Limits            *JobLimits
}

// ExecutorConfig is what the runner gives every job.
type ExecutorConfig struct {
	// MaxCPUs and MaxMemoryMiB are the CPUs and memory of every job's microVM.
	MaxCPUs      uint32 `toml:"max_cpus"`
	MaxMemoryMiB uint64 `toml:"max_memory_mib"`
	// WorkQuotaMiB is what a job may add to its work directory (`/work`)
	// beyond what it holds when the job starts (the checkout and the
	// restored cache).
	WorkQuotaMiB uint64 `toml:"work_quota_mib"`
	// MaxJobs is the jobs run at once, each in its own microVM.
	MaxJobs              uint32 `toml:"max_jobs"`
	MemoryReservePercent uint32 `toml:"memory_reserve_percent"`
	MaxMemberRuns        uint32 `toml:"max_member_runs"`
	MemberCPUs           uint8  `toml:"member_cpus"`
	MemberMemoryMiB      uint32 `toml:"member_memory_mib"`
	// MaxTimeoutSecs is the time limit of a job that gives none, and the cap
	// of a pipeline's `timeout_secs`.
	MaxTimeoutSecs uint64 `toml:"max_timeout_secs"`
	// CacheMaxMiB is the total dependency-cache data. Size it for pending
	// images as well as at least one published generation of all cached jobs.
	CacheMaxMiB uint64 `toml:"cache_max_mib"`
	// ArtifactsMaxMiB is the total size of one attempt's artifacts before
	// zipping.
	ArtifactsMaxMiB uint64 `toml:"artifacts_max_mib"`
}

const defaultMemoryReservePercent = 10

// DefaultExecutorConfig is `[ci.executor]` when config.toml gives none.
func DefaultExecutorConfig() ExecutorConfig {
	return ExecutorConfig{
		MaxCPUs:              4,
		MaxMemoryMiB:         4096,
		WorkQuotaMiB:         16384,
		MaxJobs:              1,
		MaxMemberRuns:        1,
		MemberCPUs:           2,
		MemberMemoryMiB:      4096,
		MemoryReservePercent: defaultMemoryReservePercent,
		MaxTimeoutSecs:       3600,
		CacheMaxMiB:          16384,
		ArtifactsMaxMiB:      64,
	}
}

// JobLimits are the job resources sent by the Hub, independent of where
// the runner works.
type JobLimits struct {
	MaxCPUs              uint32 `json:"max_cpus"`
	MaxMemoryMiB         uint64 `json:"max_memory_mib"`
	WorkQuotaMiB         uint64 `json:"work_quota_mib"`
	MaxTimeoutSecs       uint64 `json:"max_timeout_secs"`
	CacheMaxMiB          uint64 `json:"cache_max_mib"`
	MaxJobs              uint32 `json:"max_jobs"`
	MemoryReservePercent uint32 `json:"memory_reserve_percent"`
	MaxMemberRuns        uint32 `json:"max_member_runs"`
	MemberCPUs           uint8  `json:"member_cpus"`
	MemberMemoryMiB      uint32 `json:"member_memory_mib"`
}

// jobLimitsInput is JobLimits as read: the memory reserve may be missing.
type jobLimitsInput struct {
	MaxCPUs              uint32 `json:"max_cpus"`
	MaxMemoryMiB         uint64 `json:"max_memory_mib"`
	WorkQuotaMiB         uint64 `json:"work_quota_mib"`
	MaxTimeoutSecs       uint64 `json:"max_timeout_secs"`
	CacheMaxMiB          uint64 `json:"cache_max_mib"`
	MaxJobs              uint32 `json:"max_jobs"`
	MemoryReservePercent uint32 `json:"memory_reserve_percent,omitzero"`
	MaxMemberRuns        uint32 `json:"max_member_runs"`
	MemberCPUs           uint8  `json:"member_cpus"`
	MemberMemoryMiB      uint32 `json:"member_memory_mib"`
}

// UnmarshalJSONFrom refuses unknown members; a missing memory reserve is
// 10 percent.
func (l *JobLimits) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	in := jobLimitsInput{MemoryReservePercent: defaultMemoryReservePercent}
	if err := decodeDenying(dec, &in); err != nil {
		return err
	}
	*l = JobLimits(in)
	return nil
}

// MemoryReserveMiB is the memory kept back of totalMiB, rounded up.
func (l JobLimits) MemoryReserveMiB(totalMiB uint64) uint64 {
	product := saturatingMul(totalMiB, uint64(l.MemoryReservePercent))
	return product/100 + min(product%100, 1)
}

// Limits are the job resources of the executor settings.
func (c *ExecutorConfig) Limits() JobLimits {
	return JobLimits{
		MaxCPUs:              c.MaxCPUs,
		MaxMemoryMiB:         c.MaxMemoryMiB,
		WorkQuotaMiB:         c.WorkQuotaMiB,
		MaxTimeoutSecs:       c.MaxTimeoutSecs,
		CacheMaxMiB:          c.CacheMaxMiB,
		MaxJobs:              c.MaxJobs,
		MemoryReservePercent: c.MemoryReservePercent,
		MaxMemberRuns:        c.MaxMemberRuns,
		MemberCPUs:           c.MemberCPUs,
		MemberMemoryMiB:      c.MemberMemoryMiB,
	}
}

// ErrRunnerPaths stops both services before either uses an unintended disk.
var ErrRunnerPaths = errors.New(base.T("en", "cli.server.runner_data_migration"))

func RunnerError(err error, language string) error {
	if errors.Is(err, ErrRunnerPaths) {
		return errors.New(strings.Replace(err.Error(), ErrRunnerPaths.Error(), base.T(language, "cli.server.runner_data_migration"), 1))
	}
	return err
}

// ParseConfig reads the `[ci]` table of config.toml, as go-toml decodes a
// table into a map (nil for none). Missing keys take their defaults and
// unknown keys are refused. Existing files may still name the retired
// `[ci.microsandbox] msb_path`, which is ignored.
func ParseConfig(table map[string]any) (Config, error) {
	for section, key := range map[string]string{"executor": "work_dir", "microsandbox": "home"} {
		fields, _ := table[section].(map[string]any)
		if _, exists := fields[key]; exists {
			return Config{}, ErrRunnerPaths
		}
	}
	config := DefaultConfig()
	rest := maps.Clone(table)
	runners, err := takeTable(rest, "runner_limits")
	if err != nil {
		return Config{}, err
	}
	if sandbox, ok := rest["microsandbox"].(map[string]any); ok {
		delete(rest, "microsandbox")
		for key := range sandbox {
			if key != "msb_path" {
				return Config{}, fmt.Errorf("unknown field `ci.microsandbox.%s`", key)
			}
		}
	}
	if err := decodeTOML(rest, &config); err != nil {
		return Config{}, err
	}
	// go-toml sets a string type without its UnmarshalText.
	if config.Runner != nil {
		if err := new(RunnerMode).UnmarshalText([]byte(*config.Runner)); err != nil {
			return Config{}, fmt.Errorf("invalid value for `ci.runner`: %w", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(runners)) {
		settings, err := parseRunnerSettings(runners[name])
		if err != nil {
			return Config{}, fmt.Errorf("`ci.runner_limits.%s`: %w", name, err)
		}
		if config.RunnerLimits == nil {
			config.RunnerLimits = map[string]RunnerSettings{}
		}
		config.RunnerLimits[name] = settings
	}
	return config, nil
}

// parseRunnerSettings reads a runner's two switches; the other keys, when
// there are any, are its JobLimits.
func parseRunnerSettings(value any) (RunnerSettings, error) {
	table, ok := value.(map[string]any)
	if !ok {
		return RunnerSettings{}, errors.New("invalid type: expected a table")
	}
	table = maps.Clone(table)
	var settings RunnerSettings
	for _, field := range []struct {
		key  string
		dest **bool
	}{{"ci_enabled", &settings.CIEnabled}, {"member_runs_enabled", &settings.MemberRunsEnabled}} {
		if value, present := table[field.key]; present {
			enabled, ok := value.(bool)
			if !ok {
				return RunnerSettings{}, fmt.Errorf("invalid type for `%s`: expected a boolean", field.key)
			}
			*field.dest = &enabled
			delete(table, field.key)
		}
	}
	if len(table) == 0 {
		return settings, nil
	}
	raw, err := json.Marshal(table)
	if err != nil {
		return RunnerSettings{}, err
	}
	settings.Limits = new(JobLimits)
	return settings, settings.Limits.UnmarshalJSONFrom(jsontext.NewDecoder(bytes.NewReader(raw)))
}

// takeTable removes the `[ci]` table at key from table: nil when there is
// none.
func takeTable(table map[string]any, key string) (map[string]any, error) {
	value, present := table[key]
	if !present {
		return nil, nil
	}
	delete(table, key)
	inner, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("invalid type for `ci.%s`: expected a table", key)
	}
	return inner, nil
}

// decodeTOML decodes the `[ci]` table into v, which holds the defaults,
// refusing unknown keys. Errors name the TOML keys, not Go's fields.
func decodeTOML(table map[string]any, v any) error {
	text, err := toml.Marshal(table)
	if err != nil {
		return err
	}
	err = toml.NewDecoder(bytes.NewReader(text)).DisallowUnknownFields().Decode(v)
	var strict *toml.StrictMissingError
	var decode *toml.DecodeError
	switch {
	case errors.As(err, &strict):
		return fmt.Errorf("unknown field `%s`", tomlKey(strict.Errors[0].Key()))
	case errors.As(err, &decode):
		message, _, _ := strings.Cut(strings.TrimPrefix(decode.Error(), "toml: "), " into struct field")
		return fmt.Errorf("invalid value for `%s`: %s", tomlKey(decode.Key()), message)
	}
	return err
}

func tomlKey(key []string) string {
	return strings.Join(append([]string{"ci"}, key...), ".")
}

// PendingCommitMiB budgets the VM and its runtime until both appear in
// the host sample. Round the observed ~75 MiB extra per 8 GiB VM up to
// 1/64 of guest memory. The host reserve covers drift between samples.
func PendingCommitMiB(vm uint64) uint64 {
	return saturatingAdd(vm, vm/64+min(vm%64, 1))
}
