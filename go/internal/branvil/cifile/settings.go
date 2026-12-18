package cifile

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/runner/ci"
)

// Owner settings for CI runner admission, job resources, and the Hub's image
// cache. Config changes are persisted before applying them to claims.

// AutoRunner is the runner the Hub supervises itself.
const AutoRunner = "hub-runner"

// ErrorKind is how the service answers an Error.
type ErrorKind int

const (
	// Invalid is a request the service refuses (400 `invalid`).
	Invalid ErrorKind = iota + 1
	// Conflict is a request the state refuses (409 `conflict`).
	Conflict
	// Internal is a failure of the Hub; Message is its detail for the log.
	Internal
)

// Error is a refusal or failure of a settings operation.
type Error struct {
	Kind    ErrorKind
	Message string
}

func (e *Error) Error() string { return e.Message }

func errorf(kind ErrorKind, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// CheckLimits refuses job resources out of range. The time limit has the range of
// a pipeline's `timeout_secs`, so that any value a pipeline gives can be
// the job's own.
func CheckLimits(limits ci.JobLimits) error {
	out := func(what, valid string) error { return errorf(Invalid, "%s must be within %s.", what, valid) }
	switch {
	case limits.MaxCPUs < 1 || limits.MaxCPUs > 64:
		return out("max_cpus", "1–64")
	case limits.MaxMemoryMiB < 128 || limits.MaxMemoryMiB > 65536:
		return out("max_memory_mib", "128–65536")
	case limits.WorkQuotaMiB < 1024 || limits.WorkQuotaMiB > 1<<20:
		return out("work_quota_mib", "1024–1048576")
	case limits.MaxTimeoutSecs < 1 || limits.MaxTimeoutSecs > 86400:
		return out("max_timeout_secs", "1–86400")
	case limits.CacheMaxMiB > 1<<20:
		return out("cache_max_mib", "0–1048576")
	case limits.MaxJobs < 1 || limits.MaxJobs > 64:
		return out("max_jobs", "1–64")
	case limits.MemoryReservePercent > 100:
		return out("memory_reserve_percent", "0–100")
	case limits.MaxMemberRuns < 1 || limits.MaxMemberRuns > 64:
		return out("max_member_runs", "1–64")
	case limits.MemberCPUs == 0:
		return out("member_cpus", "1–255")
	case limits.MemberMemoryMiB == 0:
		return out("member_memory_mib", "1–4294967295")
	}
	return nil
}

// Operation is one pull or load of an image into the cache, the latest kept.
type Operation struct {
	Kind       string   `json:"kind"`
	Target     string   `json:"target"`
	State      string   `json:"state"`
	Detail     *string  `json:"detail"`
	StartedAt  string   `json:"started_at"`
	FinishedAt *string  `json:"finished_at"`
	Loaded     []Loaded `json:"loaded"`
}

// Loaded is an image an operation put into the cache.
type Loaded struct {
	Reference string `json:"reference"`
}

// LimitsSource is where a runner's job resources come from.
type LimitsSource string

const (
	LimitsDefault LimitsSource = "default"
	LimitsRunner  LimitsSource = "runner"
)

// RunnerLimits are a runner's job resources.
type RunnerLimits struct {
	Runner string
	Limits ci.JobLimits
}

var lower = cases.Lower(language.Und)

// fold is the case folding of runner names.
func fold(name string) string { return lower.String(name) }

// timeLayout is the stored form of a time.
const timeLayout = "2006-01-02T15:04:05.000Z"

// Control is the owner's CI settings: the runners' switches and job
// resources, kept in `config.toml`, and the image operation.
type Control struct {
	file string
	// validate refuses a configuration text the service could not start
	// with.
	validate func(text []byte) error

	mu        sync.Mutex
	defaults  ci.JobLimits
	runners   map[string]ci.RunnerSettings
	operation *Operation
	// writing serializes the writes of the configuration file.
	writing sync.Mutex
}

// NewControl is the settings of config, read from file, which validate
// checks again before every write: the whole configuration, as the service
// reads it.
func NewControl(file string, config ci.Config, validate func(text []byte) error) *Control {
	runners := maps.Clone(config.RunnerLimits)
	if runners == nil {
		runners = map[string]ci.RunnerSettings{}
	}
	auto := runners[AutoRunner]
	if auto.CIEnabled == nil {
		enabled := config.Runner != nil && *config.Runner == ci.RunnerAuto
		auto.CIEnabled = &enabled
	}
	runners[AutoRunner] = auto
	return &Control{file: file, validate: validate, defaults: config.Executor.Limits(), runners: runners}
}

// Limits are the default job resources.
func (c *Control) Limits() ci.JobLimits {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.defaults
}

func (c *Control) settings(name string) (ci.RunnerSettings, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	settings, ok := c.runners[fold(name)]
	return settings, ok
}

func (c *Control) update(name string, change func(*ci.RunnerSettings)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	settings := c.runners[name]
	change(&settings)
	c.runners[name] = settings
}

// CIEnabled is whether the runner takes CI jobs (on unless switched off).
func (c *Control) CIEnabled(name string) bool {
	settings, _ := c.settings(name)
	return settings.CIEnabled == nil || *settings.CIEnabled
}

// SetCIEnabled switches CI jobs for the runner.
func (c *Control) SetCIEnabled(name string, enabled bool) error {
	return c.setSwitch(name, "ci_enabled", enabled, c.CIEnabled, func(s *ci.RunnerSettings) { s.CIEnabled = &enabled })
}

// MemberRunsEnabled is whether the runner takes member runs (on for the
// Hub's own runner, off for the others, unless switched).
func (c *Control) MemberRunsEnabled(name string) bool {
	name = fold(name)
	settings, _ := c.settings(name)
	if settings.MemberRunsEnabled == nil {
		return name == AutoRunner
	}
	return *settings.MemberRunsEnabled
}

// SetMemberRunsEnabled switches member runs for the runner.
func (c *Control) SetMemberRunsEnabled(name string, enabled bool) error {
	return c.setSwitch(name, "member_runs_enabled", enabled, c.MemberRunsEnabled,
		func(s *ci.RunnerSettings) { s.MemberRunsEnabled = &enabled })
}

func (c *Control) setSwitch(name, key string, enabled bool, current func(string) bool, change func(*ci.RunnerSettings)) error {
	c.writing.Lock()
	defer c.writing.Unlock()
	name = fold(name)
	if current(name) == enabled {
		return nil
	}
	if err := c.persist([]string{"ci", "runner_limits", name}, func(t tomlTable) error { return t.set(key, enabled) }); err != nil {
		return err
	}
	c.update(name, change)
	return nil
}

// RemoteMemberRunsEnabled is whether a runner other than the Hub's own
// takes member runs.
func (c *Control) RemoteMemberRunsEnabled() bool {
	return len(c.RemoteMemberRunLimits()) > 0
}

// RemoteMemberRunLimits are the job resources of the runners other than
// the Hub's own that take member runs, by name.
func (c *Control) RemoteMemberRunLimits() []RunnerLimits {
	c.mu.Lock()
	defer c.mu.Unlock()
	var limits []RunnerLimits
	for _, name := range slices.Sorted(maps.Keys(c.runners)) {
		settings := c.runners[name]
		if name == AutoRunner || settings.MemberRunsEnabled == nil || !*settings.MemberRunsEnabled {
			continue
		}
		own := c.defaults
		if settings.Limits != nil {
			own = *settings.Limits
		}
		limits = append(limits, RunnerLimits{Runner: name, Limits: own})
	}
	return limits
}

// RunnerLimits are the runner's job resources, and whether they are its
// own or the defaults.
func (c *Control) RunnerLimits(name string) (ci.JobLimits, LimitsSource) {
	settings, _ := c.settings(name)
	if settings.Limits != nil {
		return *settings.Limits, LimitsRunner
	}
	return c.Limits(), LimitsDefault
}

// SetLimits saves the job resources of runner, of every runner without its
// own when runner is "", without changing the snapshot of any held attempt.
func (c *Control) SetLimits(runner string, limits ci.JobLimits) error {
	if err := CheckLimits(limits); err != nil {
		return err
	}
	c.writing.Lock()
	defer c.writing.Unlock()
	name := fold(runner)
	path := []string{"ci", "executor"}
	if runner != "" {
		if own, _ := c.settings(name); own.Limits != nil && *own.Limits == limits {
			return nil
		}
		path = []string{"ci", "runner_limits", name}
	} else if c.Limits() == limits {
		return nil
	}
	if err := c.persist(path, func(t tomlTable) error { return writeLimits(t, limits) }); err != nil {
		return err
	}
	if runner == "" {
		c.mu.Lock()
		c.defaults = limits
		c.mu.Unlock()
	} else {
		c.update(name, func(s *ci.RunnerSettings) { s.Limits = &limits })
	}
	return nil
}

// RemoveLimits removes the runner's own settings (`[ci.runner_limits.<name>]`)
// with the runner, which deleteRunner deletes, keeping every other setting.
// The file goes first, so that a file that cannot be written deletes
// nothing; claims and health reads keep the resources until deleteRunner
// has deleted the runner, so that a runner that comes back meanwhile, which
// deleteRunner then refuses to delete, runs its attempts with them. A
// refused deleteRunner writes them back to the file; when that fails too,
// the runner uses the defaults, as the file says.
func (c *Control) RemoveLimits(runner string, deleteRunner func() error) error {
	c.writing.Lock()
	defer c.writing.Unlock()
	name := fold(runner)
	settings, ok := c.settings(name)
	if !ok {
		return deleteRunner()
	}
	err := c.persist([]string{"ci"}, func(section tomlTable) error {
		if !section.has("runner_limits") {
			return nil
		}
		limits := tomlTable{section.doc, []string{"ci", "runner_limits"}}
		if err := limits.remove(name); err != nil || !limits.empty() {
			return err
		}
		return section.remove("runner_limits")
	})
	if err != nil {
		return err
	}
	if err := deleteRunner(); err != nil {
		restore := c.persist([]string{"ci", "runner_limits", name}, func(t tomlTable) error {
			var errs []error
			if settings.Limits != nil {
				errs = append(errs, writeLimits(t, *settings.Limits))
			}
			if settings.CIEnabled != nil {
				errs = append(errs, t.set("ci_enabled", *settings.CIEnabled))
			}
			if settings.MemberRunsEnabled != nil {
				errs = append(errs, t.set("member_runs_enabled", *settings.MemberRunsEnabled))
			}
			return errors.Join(errs...)
		})
		if restore != nil {
			// What the file says from now on, so that saving them again
			// writes them.
			c.forget(name)
			slog.Warn(fmt.Sprintf("restoring the settings of %s failed: %s", runner, restore))
		}
		return err
	}
	c.forget(name)
	return nil
}

func (c *Control) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.runners, name)
}

// persist edits the table at path of the configuration file, keeping
// comments and every other setting, and writes it back when it still reads
// as a configuration.
func (c *Control) persist(path []string, edit func(tomlTable) error) error {
	refused := func(why error) error { return errorf(Conflict, "%s cannot be updated: %v", c.file, why) }
	text, err := os.ReadFile(c.file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		text = nil
	case err != nil:
		return errorf(Internal, "reading the configuration: %v", err)
	case !utf8.Valid(text):
		return errorf(Internal, "reading the configuration: stream did not contain valid UTF-8")
	}
	doc, err := parseTOML(text)
	if err != nil {
		return refused(err)
	}
	table, err := doc.table(path)
	if err == nil {
		err = edit(table)
	}
	if err == nil && slices.Equal(path, []string{"ci", "runner_limits", AutoRunner}) && table.has("ci_enabled") {
		// The Hub's switch replaces the legacy `[ci] runner`.
		var section tomlTable
		if section, err = doc.table([]string{"ci"}); err == nil {
			err = section.remove("runner")
		}
	}
	if err == nil {
		err = c.validate(doc.text)
	}
	if err != nil {
		return refused(err)
	}
	if err := writeConfig(c.file, doc.text); err != nil {
		return errorf(Internal, "writing %s: %v", c.file, err)
	}
	return nil
}

func writeLimits(t tomlTable, limits ci.JobLimits) error {
	var errs []error
	for _, setting := range []struct {
		key   string
		value uint64
	}{
		{"max_cpus", uint64(limits.MaxCPUs)},
		{"max_jobs", uint64(limits.MaxJobs)},
		{"memory_reserve_percent", uint64(limits.MemoryReservePercent)},
		{"max_member_runs", uint64(limits.MaxMemberRuns)},
		{"member_cpus", uint64(limits.MemberCPUs)},
		{"member_memory_mib", uint64(limits.MemberMemoryMiB)},
		{"max_memory_mib", limits.MaxMemoryMiB},
		{"work_quota_mib", limits.WorkQuotaMiB},
		{"max_timeout_secs", limits.MaxTimeoutSecs},
		{"cache_max_mib", limits.CacheMaxMiB},
	} {
		errs = append(errs, t.set(setting.key, setting.value))
	}
	return errors.Join(errs...)
}

// writeConfig writes the configuration whole (a reader never sees half a
// file), where a link to it points and with the permissions it had.
func writeConfig(file string, text []byte) error {
	if target, err := base.Canonicalize(file); err == nil {
		file = target
	}
	if info, err := os.Stat(file); err == nil {
		return base.AtomicWriteMode(file, text, info.Mode().Perm())
	}
	return base.AtomicWrite(file, text)
}

// Operation is the latest image operation, nil before the first.
func (c *Control) Operation() *Operation {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.operation == nil {
		return nil
	}
	operation := *c.operation
	return &operation
}

// Begin records a new operation, refused while another one runs.
func (c *Control) Begin(kind, target string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.operation != nil && c.operation.State == "running" {
		return errorf(Conflict, "Another image operation is running; wait for it to finish.")
	}
	c.operation = &Operation{Kind: kind, Target: target, State: "running", StartedAt: base.FormatUTC(time.Now(), timeLayout),
		Loaded: []Loaded{}}
	return nil
}

// End records the end of the operation: the images it loaded, or why it
// failed.
func (c *Control) End(loaded []Loaded, failure error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.operation == nil {
		return
	}
	finished := base.FormatUTC(time.Now(), timeLayout)
	c.operation.FinishedAt = &finished
	if failure != nil {
		detail := failure.Error()
		c.operation.State, c.operation.Detail = "failed", &detail
		return
	}
	c.operation.State, c.operation.Loaded = "succeeded", append([]Loaded{}, loaded...)
}
