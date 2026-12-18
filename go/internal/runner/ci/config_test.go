package ci

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loadText loads text as the configuration file named on the command line.
func loadText(t *testing.T, text string) (ConfigFile, error) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(file, dir)
}

func TestRetiredBinarySetting(t *testing.T) {
	if _, err := loadText(t, "[ci.microsandbox]\nmsb_path = '/missing/old-msb'\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := loadText(t, "[ci.microsandbox]\nhom = '/typo'\n"); err == nil || !strings.Contains(err.Error(), "unknown field `ci.microsandbox.hom`") {
		t.Fatalf("a misspelled key: %v", err)
	}
}

func TestRunnerSettingsReadTheSwitchesApartFromTheJobResources(t *testing.T) {
	loaded, err := loadText(t, `[other]
ignored = true
[ci.executor]
max_cpus = 2
[ci.runner_limits.switch-only]
member_runs_enabled = false
[ci.runner_limits."own.limits"]
ci_enabled = true
max_cpus = 8
max_memory_mib = 8192
work_quota_mib = 1024
max_timeout_secs = 600
cache_max_mib = 2048
max_jobs = 2
max_member_runs=3
member_cpus=2
member_memory_mib=4096
`)
	if err != nil {
		t.Fatal(err)
	}
	executor := DefaultExecutorConfig()
	executor.MaxCPUs = 2
	if loaded.CI.Executor != executor {
		t.Fatalf("executor %+v", loaded.CI.Executor)
	}
	switchOnly := loaded.CI.RunnerLimits["switch-only"]
	if switchOnly.CIEnabled != nil || switchOnly.MemberRunsEnabled == nil || *switchOnly.MemberRunsEnabled || switchOnly.Limits != nil {
		t.Fatalf("switch-only %+v", switchOnly)
	}
	own := loaded.CI.RunnerLimits["own.limits"]
	want := JobLimits{MaxCPUs: 8, MaxMemoryMiB: 8192, WorkQuotaMiB: 1024, MaxTimeoutSecs: 600, CacheMaxMiB: 2048, MaxJobs: 2, MaxMemberRuns: 3, MemberCPUs: 2, MemberMemoryMiB: 4096, MemoryReservePercent: 10}
	if own.CIEnabled == nil || !*own.CIEnabled || own.MemberRunsEnabled != nil || own.Limits == nil || *own.Limits != want {
		t.Fatalf("own limits %+v", own)
	}
	if _, err := loadText(t, "[ci.runner_limits.partial]\nci_enabled = true\nmember_cpus = 2\n"); err == nil ||
		!strings.Contains(err.Error(), "missing field `max_cpus`") {
		t.Fatalf("partial limits: %v", err)
	}
	if _, err := loadText(t, "[ci]\nrunner = 'on'\n"); err == nil || !strings.Contains(err.Error(), "unknown variant `on`") {
		t.Fatalf("an unknown runner mode: %v", err)
	}
}
