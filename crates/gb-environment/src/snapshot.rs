//! Compare the current recipe with the device's snapshots, without booting.

use crate::Sentence;
use gb_base::files::FileLock;
use std::path::{Path, PathBuf};
use std::time::{Duration, SystemTime};

const PREFIX: &str = "guildbotics-";
use gb_vm::SNAPSHOT_BUILD_LOCK as LOCK_FILE;
const FAILED_SUFFIX: &str = ".failed";
const RETRY_SUFFIX: &str = ".retry";

static BUILD_TASKS: std::sync::LazyLock<tokio_util::task::TaskTracker> =
    std::sync::LazyLock::new(tokio_util::task::TaskTracker::new);

/// Allow owned build tasks to stop before draining late VM cleanup.
pub async fn drain_builds() {
    BUILD_TASKS.close();
    let _ = tokio::time::timeout(std::time::Duration::from_secs(5), BUILD_TASKS.wait()).await;
}

#[derive(Debug, Clone, PartialEq)]
pub enum State {
    Missing,
    Stale,
    Building,
    Failed(String),
    Ready,
}

#[derive(Debug, Clone, PartialEq)]
pub struct Status {
    pub path: PathBuf,
    pub state: State,
    pub next_retry_at: Option<SystemTime>,
}

pub fn snapshots_dir(workspace: &Path) -> PathBuf {
    workspace.join(".guildbotics/local/agent_environment/snapshots")
}

fn named_path(workspace: &Path, name: &str) -> std::io::Result<PathBuf> {
    if !name.strip_prefix(PREFIX).is_some_and(|digest| {
        digest.len() == 16
            && digest
                .bytes()
                .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
    }) {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidInput,
            "Invalid snapshot recipe name",
        ));
    }
    Ok(snapshots_dir(workspace).join(name))
}

/// Locate an already advertised snapshot while another recipe may be building.
pub fn prepared(workspace: &Path, name: &str) -> std::io::Result<PathBuf> {
    let path = named_path(workspace, name)?;
    if !std::fs::symlink_metadata(&path)?.file_type().is_dir()
        || path
            .with_file_name(format!("{name}{FAILED_SUFFIX}"))
            .try_exists()?
    {
        return Err(std::io::Error::other(
            "The prepared snapshot is no longer ready",
        ));
    }
    Ok(path)
}

/// Only the current recipe's failure and directory affect readiness.
/// A running build takes precedence; filesystem errors are never "missing".
pub fn status(workspace: &Path, name: &str) -> std::io::Result<Status> {
    status_with_lock_file(workspace, name, std::fs::File::open)
}

fn status_with_lock_file(
    workspace: &Path,
    name: &str,
    open_lock: impl FnOnce(PathBuf) -> std::io::Result<std::fs::File>,
) -> std::io::Result<Status> {
    let path = named_path(workspace, name)?;
    let directory = snapshots_dir(workspace);
    let _read_lock = match open_lock(directory.join(LOCK_FILE)) {
        Ok(file) => match FileLock::try_whole_file(file, true)? {
            Ok(lock) => Some(lock),
            Err(_) => {
                return Ok(Status {
                    path,
                    state: State::Building,
                    next_retry_at: None,
                });
            }
        },
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => None,
        Err(error) => return Err(error),
    };
    let failed = directory.join(format!("{name}{FAILED_SUFFIX}"));
    let state = match std::fs::read_to_string(&failed) {
        Ok(detail) => State::Failed(detail.trim().to_owned()),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            if path.try_exists()? && std::fs::symlink_metadata(&path)?.file_type().is_dir() {
                State::Ready
            } else {
                let mut stale = false;
                match std::fs::read_dir(&directory) {
                    Ok(entries) => {
                        for entry in entries {
                            let entry = entry?;
                            if entry.file_name().to_string_lossy().starts_with(PREFIX)
                                && entry.file_type()?.is_dir()
                            {
                                stale = true;
                            }
                        }
                    }
                    Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
                    Err(e) => return Err(e),
                }
                if stale { State::Stale } else { State::Missing }
            }
        }
        Err(e) => return Err(e),
    };
    let next_retry_at = if matches!(state, State::Failed(_)) {
        Some(
            std::fs::metadata(&failed)?.modified()? + retry_delay(failure_count(&directory, name)?),
        )
    } else {
        None
    };
    Ok(Status {
        path,
        state,
        next_retry_at,
    })
}

impl Status {
    pub(crate) fn require_ready(self) -> Result<PathBuf, Sentence> {
        let key = match self.state {
            State::Ready => return Ok(self.path),
            State::Missing => "intelligences.agent_environment.snapshot.missing",
            State::Stale => "intelligences.agent_environment.snapshot.stale",
            State::Building => "intelligences.agent_environment.snapshot.building",
            State::Failed(detail) => {
                return Err(Sentence::Key(
                    "intelligences.agent_environment.snapshot.failed",
                    vec![("detail", detail)],
                ));
            }
        };
        Err(Sentence::key(key))
    }
}

pub fn ready(workspace: &Path, name: &str) -> Result<PathBuf, Sentence> {
    status(workspace, name)
        .map_err(|e| Sentence::Text(e.to_string()))?
        .require_ready()
}

/// A marker without a counter is the first failure. Its mtime starts the delay.
fn failure_count(directory: &Path, name: &str) -> std::io::Result<u32> {
    match std::fs::read_to_string(directory.join(format!("{name}{RETRY_SUFFIX}"))) {
        Ok(value) => value
            .trim()
            .parse::<u32>()
            .map(|count| count.max(1))
            .map_err(|e| std::io::Error::new(std::io::ErrorKind::InvalidData, e)),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(1),
        Err(e) => Err(e),
    }
}

fn retry_delay(failures: u32) -> Duration {
    Duration::from_secs((600u64 * (1u64 << failures.saturating_sub(1).min(6))).min(6 * 3600))
}

/// Missing and changed recipes build immediately; failed recipes wait.
pub fn needs_build(status: &Status, now: SystemTime) -> bool {
    matches!(status.state, State::Missing | State::Stale)
        || matches!(status.state, State::Failed(_))
            && status.next_retry_at.is_some_and(|at| at <= now)
}

/// Remove only environment snapshots and their failure markers under the build
/// lock. The caller removes each snapshot through its runtime's metadata API.
pub async fn remove<F, Fut>(workspace: &Path, mut perform: F) -> Result<Vec<String>, String>
where
    F: FnMut(PathBuf) -> Fut,
    Fut: Future<Output = Result<(), String>>,
{
    let directory = snapshots_dir(workspace);
    let _held = FileLock::try_hold(&directory.join(LOCK_FILE))
        .map_err(|e| e.to_string())?
        .ok_or("An environment build is already running")?;
    let mut removed = Vec::new();
    for entry in std::fs::read_dir(&directory).map_err(|e| e.to_string())? {
        let entry = entry.map_err(|e| e.to_string())?;
        let name = entry.file_name().to_string_lossy().into_owned();
        if !name.starts_with(PREFIX) {
            continue;
        }
        let kind = entry.file_type().map_err(|e| e.to_string())?;
        if kind.is_dir() {
            perform(entry.path()).await?;
            removed.push(name);
        } else if kind.is_file() && (name.ends_with(FAILED_SUFFIX) || name.ends_with(RETRY_SUFFIX))
        {
            std::fs::remove_file(entry.path()).map_err(|e| e.to_string())?;
        }
    }
    removed.sort();
    Ok(removed)
}

/// Delete the obsolete recipes `perform` removes (telling whether it did),
/// with every other recipe's failure, while retaining a ready recipe.
pub async fn prune<F, Fut>(
    workspace: &Path,
    name: &str,
    mut perform: F,
) -> Result<Vec<String>, String>
where
    F: FnMut(PathBuf) -> Fut,
    Fut: Future<Output = Result<bool, String>>,
{
    prune_except(workspace, name, |_| false, &mut perform).await
}

/// Retain other requested recipes and their retry state while pruning.
pub async fn prune_except<F, Fut>(
    workspace: &Path,
    name: &str,
    keep: impl Fn(&str) -> bool,
    mut perform: F,
) -> Result<Vec<String>, String>
where
    F: FnMut(PathBuf) -> Fut,
    Fut: Future<Output = Result<bool, String>>,
{
    ready(workspace, name).map_err(|e| format!("{e:?}"))?;
    let directory = snapshots_dir(workspace);
    let _held = FileLock::try_hold(&directory.join(LOCK_FILE))
        .map_err(|e| e.to_string())?
        .ok_or("An environment build is already running")?;
    // A concurrent build or removal may have finished before we acquired the lock.
    if !std::fs::symlink_metadata(directory.join(name))
        .map_err(|e| e.to_string())?
        .is_dir()
        || directory
            .join(format!("{name}{FAILED_SUFFIX}"))
            .try_exists()
            .map_err(|e| e.to_string())?
    {
        return Err("The active snapshot is not ready".into());
    }
    let mut removed = Vec::new();
    for entry in std::fs::read_dir(&directory).map_err(|e| e.to_string())? {
        let entry = entry.map_err(|e| e.to_string())?;
        let other = entry.file_name().to_string_lossy().into_owned();
        if other == name || !other.starts_with(PREFIX) {
            continue;
        }
        let recipe = other
            .strip_suffix(FAILED_SUFFIX)
            .or_else(|| other.strip_suffix(RETRY_SUFFIX))
            .unwrap_or(&other);
        if keep(recipe) {
            continue;
        }
        let kind = entry.file_type().map_err(|e| e.to_string())?;
        if kind.is_dir() {
            if !perform(entry.path()).await? {
                continue;
            }
            removed.push(other);
        } else if kind.is_file()
            && (other.ends_with(FAILED_SUFFIX) || other.ends_with(RETRY_SUFFIX))
        {
            std::fs::remove_file(entry.path()).map_err(|e| e.to_string())?;
        }
    }
    removed.sort();
    Ok(removed)
}

/// Serialize builds across processes, remember failure only for this recipe,
/// retaining other recipes for prebuilding and rollback.
pub async fn build<F, Fut>(
    workspace: &Path,
    name: &str,
    timeout_detail: String,
    perform: F,
) -> Result<Status, String>
where
    F: FnOnce(PathBuf, tokio_util::sync::CancellationToken) -> Fut + Send + 'static,
    Fut: Future<Output = Result<PathBuf, String>> + Send,
{
    owned_build(
        workspace,
        name,
        timeout_detail,
        perform,
        std::time::Duration::from_secs(30 * 60),
    )
    .await
}

async fn owned_build<F, Fut>(
    workspace: &Path,
    name: &str,
    timeout_detail: String,
    perform: F,
    timeout: std::time::Duration,
) -> Result<Status, String>
where
    F: FnOnce(PathBuf, tokio_util::sync::CancellationToken) -> Fut + Send + 'static,
    Fut: Future<Output = Result<PathBuf, String>> + Send,
{
    let workspace = workspace.to_owned();
    let name = name.to_owned();
    let cancelled = tokio_util::sync::CancellationToken::new();
    let cancel_on_drop = cancelled.clone().drop_guard();
    // The task observes caller cancellation and releases its lock independently.
    let result = BUILD_TASKS
        .spawn(async move {
            build_with_timeout(
                &workspace,
                &name,
                timeout_detail,
                perform,
                timeout,
                cancelled,
            )
            .await
        })
        .await
        .map_err(|error| error.to_string())?;
    cancel_on_drop.disarm();
    result
}

async fn build_with_timeout<F, Fut>(
    workspace: &Path,
    name: &str,
    timeout_detail: String,
    perform: F,
    timeout: std::time::Duration,
    cancelled: tokio_util::sync::CancellationToken,
) -> Result<Status, String>
where
    F: FnOnce(PathBuf, tokio_util::sync::CancellationToken) -> Fut + Send + 'static,
    Fut: Future<Output = Result<PathBuf, String>> + Send,
{
    status(workspace, name).map_err(|e| e.to_string())?;
    let directory = snapshots_dir(workspace);
    let _held = FileLock::try_hold(&directory.join(LOCK_FILE))
        .map_err(|e| e.to_string())?
        .ok_or("An environment build is already running")?;
    let marker = directory.join(format!("{name}{FAILED_SUFFIX}"));
    let failures = if marker.try_exists().map_err(|e| e.to_string())? {
        failure_count(&directory, name)
            .map_err(|e| e.to_string())?
            .saturating_add(1)
    } else {
        1
    };
    let retry = directory.join(format!("{name}{RETRY_SUFFIX}"));
    enum End {
        Cancelled,
        TimedOut,
        Finished(Result<Status, String>),
    }
    let work = async {
        let path = perform(directory.clone(), cancelled.clone()).await?;
        if path.parent() != Some(directory.as_path())
            || !std::fs::symlink_metadata(&path)
                .map_err(|e| e.to_string())?
                .is_dir()
        {
            return Err("Build returned an invalid snapshot".into());
        }
        Ok(Status {
            path,
            state: State::Ready,
            next_retry_at: None,
        })
    };
    let deadline = tokio::time::Instant::now() + timeout;
    let ended = tokio::select! {
        biased;
        _ = cancelled.cancelled() => End::Cancelled,
        _ = tokio::time::sleep_until(deadline) => End::TimedOut,
        result = work => End::Finished(result),
    };
    let reason = match ended {
        End::Cancelled => return Err("Environment build cancelled".into()),
        End::TimedOut => {
            cancelled.cancel();
            timeout_detail
        }
        End::Finished(Ok(status)) => {
            for file in [&marker, &retry] {
                match std::fs::remove_file(file) {
                    Ok(()) => {}
                    Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
                    Err(e) => return Err(e.to_string()),
                }
            }
            return Ok(status);
        }
        End::Finished(Err(reason)) => reason,
    };
    gb_base::files::atomic_write(&retry, failures.to_string().as_bytes())
        .map_err(|e| e.to_string())?;
    gb_base::files::atomic_write(&marker, format!("{reason}\n").as_bytes())
        .map_err(|e| e.to_string())?;
    Err(reason)
}

/// One interval loop owned by the server; aborting the task stops upkeep.
pub async fn upkeep<F, Fut>(mut once: F)
where
    F: FnMut() -> Fut,
    Fut: Future<Output = ()>,
{
    let mut interval = tokio::time::interval(std::time::Duration::from_secs(30));
    loop {
        interval.tick().await;
        once().await;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[cfg(unix)]
    #[test]
    fn status_releases_the_shared_lock_while_a_duplicate_remains_open() {
        let workspace = tempfile::tempdir().unwrap();
        let directory = snapshots_dir(workspace.path());
        std::fs::create_dir_all(&directory).unwrap();
        let lock_path = directory.join(LOCK_FILE);
        std::fs::write(&lock_path, []).unwrap();
        let file = std::fs::File::open(&lock_path).unwrap();
        // A child can keep this open file description alive until exec.
        let duplicate = file.try_clone().unwrap();
        let status =
            status_with_lock_file(workspace.path(), "guildbotics-0123456789abcdef", |path| {
                assert_eq!(path, lock_path);
                Ok(file)
            })
            .unwrap();
        assert_eq!(status.state, State::Missing);
        assert!(FileLock::try_hold(&lock_path).unwrap().is_some());
        drop(duplicate);
    }

    #[tokio::test]
    async fn hanging_builds_release_the_lock_on_timeout_or_caller_abort_and_allow_retry() {
        for abort in [false, true] {
            for cleanup in [false, true] {
                let root = tempfile::tempdir().unwrap();
                let name = "guildbotics-0123456789abcdef";
                let directory = snapshots_dir(root.path());
                let (started, running) = tokio::sync::oneshot::channel();
                let workspace = root.path().to_owned();
                let waiter = tokio::spawn(async move {
                    owned_build(
                        &workspace,
                        name,
                        "localized timeout".into(),
                        move |_, token| async move {
                            if cleanup {
                                crate::runtime::build_lifecycle(
                                    async move {
                                        Ok(((), move || async move {
                                            let _ = started.send(());
                                            std::future::pending().await
                                        }))
                                    },
                                    token,
                                    |_| async { Ok(PathBuf::from("unused")) },
                                )
                                .await
                            } else {
                                let _ = started.send(());
                                std::future::pending().await
                            }
                        },
                        if abort {
                            std::time::Duration::from_secs(60)
                        } else {
                            std::time::Duration::from_millis(20)
                        },
                    )
                    .await
                });
                running.await.unwrap();
                if abort {
                    waiter.abort();
                }
                let result = tokio::time::timeout(std::time::Duration::from_secs(1), waiter)
                    .await
                    .expect("build must finish within its deadline");
                if abort {
                    assert!(result.unwrap_err().is_cancelled());
                } else {
                    assert_eq!(result.unwrap(), Err("localized timeout".into()));
                }
                tokio::time::timeout(std::time::Duration::from_secs(1), async {
                    loop {
                        if FileLock::try_hold(&directory.join(LOCK_FILE))
                            .unwrap()
                            .is_some()
                        {
                            break;
                        }
                        tokio::task::yield_now().await;
                    }
                })
                .await
                .unwrap();
                let state = status(root.path(), name).unwrap().state;
                if abort {
                    assert!(needs_build(
                        &status(root.path(), name).unwrap(),
                        SystemTime::now()
                    ));
                    assert!(!directory.join(format!("{name}{FAILED_SUFFIX}")).exists());
                } else {
                    assert_eq!(state, State::Failed("localized timeout".into()));
                }
                let retried = build(
                    root.path(),
                    name,
                    "timeout".into(),
                    move |directory, _| async move {
                        let path = directory.join(name);
                        std::fs::create_dir(&path).unwrap();
                        Ok(path)
                    },
                )
                .await
                .unwrap();
                assert_eq!(retried.state, State::Ready);
            }
        }
    }
    #[tokio::test]
    async fn a_timed_out_build_records_failure_releases_its_lock_and_keeps_old_snapshots() {
        let root = tempfile::tempdir().unwrap();
        let name = "guildbotics-0123456789abcdef";
        let directory = snapshots_dir(root.path());
        let old = directory.join("guildbotics-1111111111111111");
        std::fs::create_dir_all(&old).unwrap();
        let result = owned_build(
            root.path(),
            name,
            "Environment build exceeded 30 minutes".into(),
            |_, cancelled| async move {
                cancelled.cancelled().await;
                Err("cancelled".into())
            },
            std::time::Duration::from_millis(10),
        )
        .await;
        assert_eq!(result, Err("Environment build exceeded 30 minutes".into()));
        assert_eq!(
            status(root.path(), name).unwrap().state,
            State::Failed("Environment build exceeded 30 minutes".into())
        );
        assert!(old.is_dir());
        assert!(
            FileLock::try_hold(&directory.join("build.lock"))
                .unwrap()
                .is_some()
        );
    }
}
