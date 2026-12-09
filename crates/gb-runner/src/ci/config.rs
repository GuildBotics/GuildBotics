//! The `[ci]` section of `config.toml`: service-side limits, runner settings,
//! and the executor settings read by `guildbotics runner`.

use std::{collections::BTreeMap, path::PathBuf};

use serde::{Deserialize, Serialize};

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum RunnerMode {
    Off,
    Auto,
}

#[derive(Serialize, Deserialize, Clone, Debug)]
#[serde(deny_unknown_fields, default)]
pub struct CiConfig {
    /// Legacy Hub switch, used until a per-runner value is saved.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub runner: Option<RunnerMode>,
    /// Admission limit: classes 1–3 count only their queued attempts; 4a/4b
    /// count all queued attempts. Waiting runs enter in class then seq order.
    /// Total queued work can approach twice this limit, excluding bypasses.
    /// Manual retries count against their class after replacing the failure.
    pub queue_max: usize,
    /// Lease length of a claimed attempt; the runner renews it by heartbeat.
    pub lease_secs: u64,
    /// Queued attempts conclude `startup_failure` when no runner has
    /// contacted the service for this long.
    pub runner_absent_secs: u64,
    /// How long a stopping service (SIGTERM) waits for the running jobs to
    /// finish; the ones still running then are queued again in their place.
    pub stop_wait_secs: u64,
    /// Log size kept per attempt, in MiB.
    pub log_max_mib: u64,
    /// Size of one artifact, in MiB.
    pub artifact_max_mib: u64,
    /// Logs and artifacts of attempts finished longer ago are deleted.
    pub retention_days: u64,
    /// Artifacts of attempts finished longer ago are deleted; their logs
    /// stay for `retention_days`.
    pub artifact_retention_days: u64,
    pub executor: ExecutorConfig,
    pub runner_limits: BTreeMap<String, RunnerSettings>,
    pub microsandbox: MicrosandboxConfig,
}

impl Default for CiConfig {
    fn default() -> Self {
        Self {
            runner: None,
            queue_max: 256,
            lease_secs: 60,
            runner_absent_secs: 120,
            stop_wait_secs: 3600,
            log_max_mib: 16,
            artifact_max_mib: 64,
            retention_days: 30,
            artifact_retention_days: 7,
            executor: ExecutorConfig::default(),
            runner_limits: BTreeMap::new(),
            microsandbox: MicrosandboxConfig::default(),
        }
    }
}

/// A switch-only entry keeps inheriting the default job resources.
#[derive(Serialize, Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct RunnerSettings {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub ci_enabled: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub member_runs_enabled: Option<bool>,
    #[serde(flatten)]
    pub limits: Option<JobLimits>,
}

impl<'de> Deserialize<'de> for RunnerSettings {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let mut table = toml::Table::deserialize(deserializer)?;
        let ci_enabled = table
            .remove("ci_enabled")
            .map(|value| value.try_into())
            .transpose()
            .map_err(serde::de::Error::custom)?;
        let member_runs_enabled = table
            .remove("member_runs_enabled")
            .map(|value| value.try_into())
            .transpose()
            .map_err(serde::de::Error::custom)?;
        let limits = if table.is_empty() {
            None
        } else {
            Some(
                toml::Value::Table(table)
                    .try_into()
                    .map_err(serde::de::Error::custom)?,
            )
        };
        Ok(Self {
            ci_enabled,
            member_runs_enabled,
            limits,
        })
    }
}

/// What the runner gives every job.
#[derive(Serialize, Deserialize, Clone, Debug)]
#[serde(deny_unknown_fields, default)]
pub struct ExecutorConfig {
    /// Per-job work directories and the dependency cache [default: <machine root>/runner/work].
    pub work_dir: Option<PathBuf>,
    /// The CPUs and memory of every job's microVM.
    pub max_cpus: u32,
    pub max_memory_mib: u64,
    /// What a job may add to its work directory (`/work`) beyond what it
    /// holds when the job starts (the checkout and the restored cache).
    pub work_quota_mib: u64,
    /// Jobs run at once, each in its own microVM.
    pub max_jobs: u32,
    pub memory_reserve_percent: u32,
    /// Zero preserves the configured concurrency on the reported machine.
    pub cpu_multiplier_percent: u32,
    /// The time limit of a job that gives none, and the cap of a pipeline's
    /// `timeout_secs`.
    pub max_timeout_secs: u64,
    /// Total dependency-cache data. Size it for pending images as well as
    /// at least one published generation of all cached jobs.
    pub cache_max_mib: u64,
    /// Total size of one attempt's artifacts before zipping.
    pub artifacts_max_mib: u64,
}

impl Default for ExecutorConfig {
    fn default() -> Self {
        Self {
            work_dir: None,
            max_cpus: 4,
            max_memory_mib: 4096,
            work_quota_mib: 16384,
            max_jobs: 1,
            memory_reserve_percent: memory_reserve_percent(),
            cpu_multiplier_percent: 0,
            max_timeout_secs: 3600,
            cache_max_mib: 16384,
            artifacts_max_mib: 64,
        }
    }
}

/// Job resources sent by the Hub, independent of where the runner works.
#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct JobLimits {
    pub max_cpus: u32,
    pub max_memory_mib: u64,
    pub work_quota_mib: u64,
    pub max_timeout_secs: u64,
    pub cache_max_mib: u64,
    pub max_jobs: u32,
    #[serde(default = "memory_reserve_percent")]
    pub memory_reserve_percent: u32,
    #[serde(default)]
    pub cpu_multiplier_percent: u32,
}

impl JobLimits {
    pub fn memory_reserve_mib(&self, total_mib: u64) -> u64 {
        total_mib
            .saturating_mul(self.memory_reserve_percent.into())
            .div_ceil(100)
    }
}

fn memory_reserve_percent() -> u32 {
    10
}

impl From<&ExecutorConfig> for JobLimits {
    fn from(config: &ExecutorConfig) -> Self {
        Self {
            max_cpus: config.max_cpus,
            max_memory_mib: config.max_memory_mib,
            work_quota_mib: config.work_quota_mib,
            max_timeout_secs: config.max_timeout_secs,
            cache_max_mib: config.cache_max_mib,
            max_jobs: config.max_jobs,
            memory_reserve_percent: config.memory_reserve_percent,
            cpu_multiplier_percent: config.cpu_multiplier_percent,
        }
    }
}

#[derive(Serialize, Deserialize, Clone, Debug, Default)]
#[serde(deny_unknown_fields, default)]
pub struct MicrosandboxConfig {
    // Existing configuration files may still name the retired CLI override.
    #[serde(rename = "msb_path", skip_serializing)]
    _retired_binary: Option<serde::de::IgnoredAny>,
    /// SDK home for CI and member runs [default: <machine root>/runner/msb-home].
    pub home: Option<PathBuf>,
}

#[cfg(test)]
mod microsandbox_tests {
    use super::MicrosandboxConfig;
    use std::path::Path;

    #[test]
    fn a_retired_binary_setting_does_not_discard_the_existing_image_home() {
        let config: MicrosandboxConfig =
            toml::from_str("msb_path = '/missing/old-msb'\nhome = '/existing/ci-store'\n").unwrap();
        assert_eq!(
            config.home.as_deref(),
            Some(Path::new("/existing/ci-store"))
        );
        assert!(!toml::to_string(&config).unwrap().contains("msb_path"));
        assert!(toml::from_str::<MicrosandboxConfig>("hom = '/typo'").is_err());
    }
}
