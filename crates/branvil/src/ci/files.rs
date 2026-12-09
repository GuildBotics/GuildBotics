//! CI logs and artifacts on disk: `<data>/ci/logs/<attempt id>.log` and
//! `<data>/ci/artifacts/<attempt id>/<name>.zip`. redb only records which
//! artifacts an attempt has; the bytes never enter the database.

use std::{collections::BTreeSet, path::PathBuf, sync::Arc};

use tokio::io::{AsyncReadExt, AsyncSeekExt, AsyncWriteExt};

use super::Ci;
use super::queue;
use crate::app::App;
use crate::error::{AppError, AppResult};
use crate::model::Repo;
use crate::store::{self, Rd};
use crate::util;

/// An attempt id as Branvil makes them (`att_` + ULID), so it is safe as a
/// file name.
pub use gb_runner::ci::files::valid_attempt_id;

impl Ci {
    /// These attempts never reach a runner. Reconciliation also repairs a
    /// log missed if the process stopped after the queue transaction.
    pub(super) async fn write_skip_logs(
        &self,
        repo: &crate::model::Repo,
        sha: &str,
    ) -> AppResult<()> {
        let (id, sha) = (repo.id.clone(), sha.to_string());
        let attempts = self
            .inner
            .store
            .read(move |r| queue::attempts_of(r, &id, &sha))
            .await?;
        for a in attempts {
            if !a.logs_pruned
                && let Some(skip) = a.path_skip
            {
                let path = self.log_path(&a.id);
                if !tokio::fs::try_exists(&path)
                    .await
                    .map_err(AppError::internal)?
                {
                    tokio::fs::create_dir_all(self.inner.layout.ci_logs())
                        .await
                        .map_err(AppError::internal)?;
                    let temporary = path.with_extension("tmp");
                    tokio::fs::write(
                        &temporary,
                        format!("[guildbotics] skipped: {}\n", skip.reason()),
                    )
                    .await
                    .map_err(AppError::internal)?;
                    tokio::fs::rename(temporary, path)
                        .await
                        .map_err(AppError::internal)?;
                }
            }
        }
        Ok(())
    }
    pub fn log_path(&self, id: &str) -> PathBuf {
        self.inner.layout.ci_logs().join(format!("{id}.log"))
    }

    pub fn artifact_dir(&self, id: &str) -> PathBuf {
        self.inner.layout.ci_artifacts().join(id)
    }

    pub fn artifact_path(&self, id: &str, name: &str) -> PathBuf {
        self.artifact_dir(id).join(format!("{name}.zip"))
    }

    fn log_max(&self) -> u64 {
        self.inner.config.log_max_mib << 20
    }

    pub fn artifact_max(&self) -> u64 {
        self.inner.config.artifact_max_mib << 20
    }

    /// Appends to an attempt's log up to the per-attempt limit; past it, one
    /// truncation notice is written and later bytes are dropped. Returns the
    /// log size and whether it was truncated.
    pub async fn append_log(&self, id: &str, bytes: &[u8]) -> AppResult<(u64, bool)> {
        let _serial = self.inner.log_lock.lock().await;
        let path = self.log_path(id);
        let current = tokio::fs::metadata(&path)
            .await
            .map(|m| m.len())
            .unwrap_or(0);
        let max = self.log_max();
        let notice = format!("\n[guildbotics] log truncated at {max} bytes\n");
        if current >= max {
            return Ok((current, true));
        }
        let mut file = tokio::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(&path)
            .await
            .map_err(AppError::internal)?;
        let room = (max - current) as usize;
        let truncated = bytes.len() > room;
        if truncated {
            file.write_all(&bytes[..room])
                .await
                .map_err(AppError::internal)?;
            file.write_all(notice.as_bytes())
                .await
                .map_err(AppError::internal)?;
        } else {
            file.write_all(bytes).await.map_err(AppError::internal)?;
        }
        file.flush().await.map_err(AppError::internal)?;
        let size = file.metadata().await.map_err(AppError::internal)?.len();
        Ok((size, truncated))
    }

    pub async fn log_size(&self, id: &str) -> u64 {
        tokio::fs::metadata(self.log_path(id))
            .await
            .map(|m| m.len())
            .unwrap_or(0)
    }

    /// The last `tail` bytes of the log (lossy UTF-8) and its full size.
    pub async fn log_tail(&self, id: &str, tail: u64) -> AppResult<(String, u64)> {
        let path = self.log_path(id);
        let mut file = match tokio::fs::File::open(&path).await {
            Ok(f) => f,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                return Ok((String::new(), 0));
            }
            Err(e) => return Err(AppError::internal(e)),
        };
        let size = file.metadata().await.map_err(AppError::internal)?.len();
        let start = size.saturating_sub(tail);
        file.seek(std::io::SeekFrom::Start(start))
            .await
            .map_err(AppError::internal)?;
        let mut buf = Vec::with_capacity((size - start) as usize);
        file.take(size - start)
            .read_to_end(&mut buf)
            .await
            .map_err(AppError::internal)?;
        Ok((String::from_utf8_lossy(&buf).into_owned(), size))
    }
}

/// Deletes log and artifact files that belong to no attempt (left by a crash
/// between writing a file and recording it, or by a removed record).
pub async fn collect_orphans(app: &App) -> AppResult<usize> {
    let mut removed = 0;
    let logs = app.layout.ci_logs();
    let arts = app.layout.ci_artifacts();
    let mut candidates = Vec::new();
    for (dir, is_log) in [(logs, true), (arts, false)] {
        let Ok(entries) = std::fs::read_dir(&dir) else {
            continue;
        };
        for e in entries.flatten() {
            let name = e.file_name().to_string_lossy().into_owned();
            let id = if is_log {
                name.strip_suffix(".log").unwrap_or("").to_string()
            } else {
                name.clone()
            };
            candidates.push((e.path(), id, is_log));
        }
    }
    for (path, id, is_log) in candidates {
        let known = if valid_attempt_id(&id) {
            let i = id.clone();
            app.store
                .read(move |r| {
                    Ok(queue::get_attempt(r, &i)?.is_some_and(|a| {
                        if is_log {
                            !a.logs_pruned
                        } else {
                            !a.artifacts_pruned
                        }
                    }))
                })
                .await?
        } else {
            false
        };
        if !known {
            let _ = if path.is_dir() {
                std::fs::remove_dir_all(&path)
            } else {
                std::fs::remove_file(&path)
            };
            removed += 1;
        }
    }
    Ok(removed)
}

/// Deletes the artifacts of attempts finished more than
/// `ci.artifact_retention_days` ago, and their logs after
/// `ci.retention_days`. The attempt records stay (their checks keep their
/// conclusions); their log reads come back empty. The attempts of each
/// repository's latest release and of the commits newer than it, or before a
/// first release of its newest verified commit, keep their files (an
/// artifact job reuses results only of its own commit): a Hub
/// updates to a release with its artifacts however long ago it was
/// verified. A repository whose releases cannot be read keeps its files
/// until a later pass.
pub async fn apply_retention(app: &App) -> AppResult<usize> {
    let config = app.ci.config();
    let now = util::now();
    let artifacts = queue::earlier(&now, config.artifact_retention_days * 86_400);
    let logs = queue::earlier(&now, config.retention_days * 86_400);
    let (mut kept, mut skipped) = (BTreeSet::new(), BTreeSet::new());
    for repo in app
        .store
        .read(|r| r.prefix_all::<Repo>(store::REPOS, &[]))
        .await?
    {
        match super::release::latest_and_newer(app, &repo).await {
            Ok(commits) => kept.extend(commits.into_iter().map(|sha| (repo.id.clone(), sha))),
            Err(e) => {
                tracing::warn!("CI: retention keeps the files of {}: {e}", repo.path);
                skipped.insert(repo.id);
            }
        }
    }
    let (kept, skipped) = (Arc::new(kept), Arc::new(skipped));
    let mut done = 0;
    loop {
        let (a, l) = (artifacts.clone(), logs.clone());
        let (k, s) = (kept.clone(), skipped.clone());
        let batch = app
            .store
            .read(move |r| queue::prunable(r, &a, &l, &k, &s, 256))
            .await?;
        if batch.is_empty() {
            return Ok(done);
        }
        for a in batch {
            // During a backup it leaves the rest to the next pass.
            let Ok(_deletions) = app.file_deletions.try_read() else {
                return Ok(done);
            };
            let before = |cutoff: &str| a.finished_at.as_deref().is_some_and(|f| f < cutoff);
            let old_artifacts = a.has_artifacts() && before(&artifacts);
            let old_log = !a.logs_pruned && before(&logs);
            if old_artifacts {
                let _ = std::fs::remove_dir_all(app.ci.artifact_dir(&a.id));
            }
            if old_log {
                let _ = std::fs::remove_file(app.ci.log_path(&a.id));
            }
            let id = a.id.clone();
            app.store
                .write(move |w| queue::mark_pruned(w, &id, old_artifacts, old_log))
                .await?;
            done += 1;
        }
    }
}

/// The newest attempt of `sha` that has an artifact named `name`.
pub fn artifact_attempt(
    r: &impl store::Rd,
    repo: &str,
    sha: &str,
    name: &str,
) -> AppResult<Option<queue::Attempt>> {
    let mut attempts = queue::attempts_of(r, repo, sha)?;
    attempts.sort_by(|a, b| (&b.created_at, b.seq).cmp(&(&a.created_at, a.seq)));
    for a in attempts {
        if a.purpose != queue::Purpose::Check {
            continue;
        }
        let source = queue::result_attempt(r, &a)?;
        if !source.artifacts_pruned && source.artifacts.iter().any(|x| x.name == name) {
            return Ok(Some(source));
        }
    }
    Ok(None)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn attempt_ids_are_file_safe() {
        assert!(valid_attempt_id("att_01JABCDEFGHJKMNPQRSTVWXYZ0"));
        assert!(!valid_attempt_id("att_../../etc/passwd"));
        assert!(!valid_attempt_id("cmt_01JABCDEFGHJKMNPQRSTVWXYZ0"));
        assert!(!valid_attempt_id("att_01JA"));
    }
}
