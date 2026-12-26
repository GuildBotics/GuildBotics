package branvil

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/branvil/cifile"
	"guildbotics/go/internal/runner/ci"
)

// ConfigFile is `config.toml`. Every member is optional; a missing file
// means the defaults.
type ConfigFile struct {
	Runner   ci.RunnerConfig `toml:"runner"`
	Storage  StorageConfig   `toml:"storage"`
	Limits   LimitsConfig    `toml:"limits"`
	CI       map[string]any  `toml:"ci"`
	Upstream UpstreamConfig  `toml:"upstream"`
}

// StorageConfig is how the database is read.
type StorageConfig struct {
	// ReadConcurrency is how many read transactions run at once.
	ReadConcurrency int `toml:"read_concurrency"`
}

// LimitsConfig bounds the work of one request or command.
type LimitsConfig struct {
	// GitConcurrency is how many service-side Git commands run at once.
	GitConcurrency int `toml:"git_concurrency"`
	// GitHTTPConcurrency is how many Smart HTTP transfers (clone, fetch,
	// push) run at once. Kept apart from the service commands: a push's hook
	// waits for the service to record it, which runs service commands while
	// the push holds its transfer slot.
	GitHTTPConcurrency int `toml:"git_http_concurrency"`
	// GitHTTPTimeoutSecs is the wall-clock limit of one Smart HTTP request.
	GitHTTPTimeoutSecs uint64 `toml:"git_http_timeout_secs"`
	// GitCommandTimeoutSecs is the wall-clock limit of one service-side Git
	// command.
	GitCommandTimeoutSecs uint64 `toml:"git_command_timeout_secs"`
	// WebhookTimeoutSecs is the wall-clock limit of a webhook request sent by
	// the running service.
	WebhookTimeoutSecs uint64 `toml:"webhook_timeout_secs"`
	// GitPushMaxMiB is the largest accepted push body.
	GitPushMaxMiB uint64 `toml:"git_push_max_mib"`
	// APIBodyMaxKiB is the largest JSON request body.
	APIBodyMaxKiB int `toml:"api_body_max_kib"`
}

// UpstreamConfig is the upstream code host.
type UpstreamConfig struct {
	// PollActiveSecs is the seconds between polls while a published pull
	// request is open.
	PollActiveSecs uint64 `toml:"poll_active_secs"`
	// PollIdleSecs is the seconds between polls otherwise.
	PollIdleSecs uint64 `toml:"poll_idle_secs"`
	// ChecksRegistrationSecs is the seconds after a push or pull request
	// event within which the host may still register checks of the head.
	ChecksRegistrationSecs uint64       `toml:"checks_registration_secs"`
	GitHub                 GitHubConfig `toml:"github"`
	// CodeScanning are the repositories whose CodeQL alerts GuildBotics may
	// dismiss and reopen. There are none by default.
	CodeScanning []CodeScanningConfig `toml:"code_scanning"`
}

// CodeScanningConfig lets GuildBotics dismiss the false positives of one
// GitHub repository and reopen them when their grounds change.
type CodeScanningConfig struct {
	// Repository is `<owner>/<name>` on GitHub.
	Repository string `toml:"repository"`
	// Account is the member whose GitHub account changes the alerts.
	Account string `toml:"account"`
	// Workflow is the analysis' file name in .github/workflows. It takes the
	// input max_paths when it is dispatched, and reports the number of data
	// flows per alert it applied as the property maxPaths of its SARIF runs.
	Workflow string `toml:"workflow"`
	// Categories are the analyses that have to report on every head.
	Categories []string `toml:"categories"`
	// Daily is that the workflow analyzes only the default branch, once a day
	// and on request. Alerts are then judged there, and pull requests neither
	// wait for an analysis nor for its findings. The job of a category is named
	// "... (<name>)" for the category "/language:<name>".
	Daily bool `toml:"daily"`
}

// GitHubConfig is where GitHub is (changed only to point tests at a stand-in).
type GitHubConfig struct {
	APIURL string `toml:"api_url"`
	WebURL string `toml:"web_url"`
	// GitURL is where repositories are: `<git_url>/<owner>/<name>.git`.
	GitURL string `toml:"git_url"`
}

func defaultConfigFile() ConfigFile {
	return ConfigFile{
		Storage: StorageConfig{ReadConcurrency: 8},
		Limits: LimitsConfig{
			GitConcurrency: 8, GitHTTPConcurrency: 8, GitHTTPTimeoutSecs: 600, GitCommandTimeoutSecs: 120,
			WebhookTimeoutSecs: 10, GitPushMaxMiB: 1024, APIBodyMaxKiB: 1024,
		},
		Upstream: UpstreamConfig{
			PollActiveSecs: 60, PollIdleSecs: 900, ChecksRegistrationSecs: 60,
			GitHub: GitHubConfig{APIURL: "https://api.github.com", WebURL: "https://github.com", GitURL: "https://github.com"},
		},
	}
}

// Config is the effective configuration of one process.
type Config struct {
	ConfigFile
	DataDir string
	// ActiveAgents reads the embedding host's active roster by person ID.
	// Standalone Branvil uses the agents in its member store.
	ActiveAgents func() (map[string]string, error)
	// Failpoint is set by the recovery fixture to simulate a crash.
	Failpoint string
	// File is the configuration file: the one read, or where it would be.
	File string
}

// LoadConfig reads configPath, else the data directory's `config.toml` when
// it exists. Unknown keys are refused, and so is a data directory whose
// store is still the Rust build's, whose configuration may not read as
// this build's until the upgrade.
func LoadConfig(configPath, dataDir string) (*Config, error) {
	if err := unconverted(Layout(dataDir)); err != nil {
		return nil, err
	}
	file := configPath
	if file == "" {
		file = Layout(dataDir).ConfigFile()
	}
	cfg := &Config{ConfigFile: defaultConfigFile(), DataDir: dataDir, File: file}
	text, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) && configPath == "" {
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", file, err)
	}
	if cfg.ConfigFile, err = ParseConfigText(text); err != nil {
		return nil, fmt.Errorf("reading %s: %w", file, err)
	}
	return cfg, nil
}

// ParseConfigText reads a whole configuration text as LoadConfig reads its
// file: unknown keys are refused, and so is a `[ci]` table the service could
// not start with.
func ParseConfigText(text []byte) (ConfigFile, error) {
	file := defaultConfigFile()
	dec := toml.NewDecoder(bytes.NewReader(text)).DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			keys := make([]string, len(strict.Errors))
			for i, e := range strict.Errors {
				keys[i] = strings.Join(e.Key(), ".")
			}
			return file, fmt.Errorf("unknown field `%s`", strings.Join(keys, "`, `"))
		}
		return file, err
	}
	if err := file.Runner.Validate(); err != nil {
		return file, err
	}
	for _, c := range file.Upstream.CodeScanning {
		if !githubRepo.MatchString(c.Repository) || c.Account == "" || len(c.Categories) == 0 ||
			c.Workflow == "" || filepath.Base(c.Workflow) != c.Workflow {
			return file, fmt.Errorf("[[upstream.code_scanning]] needs repository, account, workflow (a file name) and categories")
		}
	}
	_, err := ci.ParseConfig(file.CI)
	return file, err
}

// Layout is the data directory: where everything lives inside it.
type Layout string

func (l Layout) path(parts ...string) string {
	return filepath.Join(append([]string{string(l)}, parts...)...)
}

// ConfigFile is the data directory's configuration file.
func (l Layout) ConfigFile() string { return l.path("config.toml") }

// DB is the database.
func (l Layout) DB() string { return l.path("branvil.db") }

// Repos holds the bare repositories.
func (l Layout) Repos() string { return l.path("repos") }

// Hooks are Branvil's own hooks; every repository's core.hooksPath points here.
func (l Layout) Hooks() string { return l.path("hooks") }

// GitConfig is an empty global Git configuration for the service's Git
// processes.
func (l Layout) GitConfig() string { return l.path("git", "gitconfig") }

// Attachments holds the bytes of tickets' attachments, one file per id.
func (l Layout) Attachments() string { return l.path("attachments") }

// RepoDir is the bare repository of a repository path.
func (l Layout) RepoDir(path string) string {
	workspace, name, _ := strings.Cut(path, "/")
	return l.path("repos", workspace, name+".git")
}

// Create makes the directories, the root readable by its owner only.
func (l Layout) Create() error {
	for _, dir := range []string{string(l), l.Repos(), l.Hooks(), filepath.Dir(l.GitConfig()), l.Attachments()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
	}
	// Only the service's user reads the database, repositories, and logs.
	// (On Windows the directory inherits the user profile's ACL.)
	if err := os.Chmod(string(l), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(l.GitConfig()); errors.Is(err, os.ErrNotExist) {
		return os.WriteFile(l.GitConfig(), nil, 0o600)
	}
	return nil
}

// UpgradeRunnerLimits validates before replacing the machine configuration.
func UpgradeRunnerLimits(dir string, cpus uint8, memory uint32) error {
	path := Layout(dir).ConfigFile()
	text, _, err := base.ReadIfPresent(path)
	if err != nil {
		return err
	}
	edited, err := cifile.SplitRunnerLimits(text, cpus, memory)
	if err != nil {
		return err
	}
	if bytes.Equal(text, edited) {
		return nil
	}
	check, err := cifile.RemoveSetting(edited, []string{"storage"}, "cache_size_mib")
	if err != nil {
		return err
	}
	if _, err := ParseConfigText(check); err != nil {
		return err
	}
	return base.AtomicWriteMode(path, edited, 0o600)
}
