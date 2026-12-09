//! CI endpoints: attempts, logs, retry/cancel, and artifacts for members
//! (`/api/v1/repos/{repo}/jobs/...`), and the runner API
//! (`/api/v1/runner/...`, runner-kind members only).

use axum::Router;
use axum::body::Body;
use axum::extract::State;
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use futures_util::StreamExt;
use serde::{Deserialize, Serialize};
use tokio::io::AsyncWriteExt;

use super::files::{artifact_attempt, valid_attempt_id};
use super::junit;
pub use super::junit::Failure as TestFailure;
use super::pipeline::JobDef;
use super::queue::{self, ArtifactMeta, Attempt, RunnerSelection};
use crate::app::Shared;
use crate::auth::Caller;
use crate::error::{AppError, AppResult};
use crate::http::{P as Path, Q};
use crate::model::{Member, MemberKind, Repo};
use crate::store::{self, Rd};
use crate::util;

pub use gb_runner::ci::api::LEASE_HEADER;
use gb_runner::member_run::ClaimedWork;
/// One log append request at most.
const LOG_CHUNK_MAX: usize = 1 << 20;
const MAX_ARTIFACTS_PER_ATTEMPT: usize = 16;

type R = AppResult<Response>;

fn ok<T: Serialize>(v: T) -> Response {
    axum::Json(v).into_response()
}

fn json<T: serde::de::DeserializeOwned>(bytes: &[u8]) -> AppResult<T> {
    let bytes = if bytes.is_empty() { b"{}" } else { bytes };
    serde_json::from_slice(bytes).map_err(|e| AppError::invalid(format!("Invalid JSON body: {e}")))
}

// ---------------------------------------------------------------- views

#[derive(Serialize, Clone, Debug, PartialEq)]
#[serde(tag = "reason", rename_all = "snake_case")]
pub enum RetryWait {
    Offline,
    Unavailable,
    Resources(queue::ResourceWait),
    Busy,
    Waiting,
    PreferOther { until: String },
}

#[derive(Serialize, Debug)]
pub struct AttemptView {
    pub path_skip: Option<queue::PathSkip>,
    pub id: String,
    pub retry_supported: bool,
    pub retry_runners: Vec<String>,
    pub retry_decision: Option<queue::RetryDecision>,
    pub retry_wait: Option<RetryWait>,
    pub runner_deferrals: std::collections::BTreeMap<String, queue::ResourceDeferral>,
    pub runner_recovery: Option<queue::RunnerRecovery>,
    pub url: String,
    pub repository: String,
    pub job: String,
    pub attempt: u64,
    pub runner: Option<String>,
    pub sha: String,
    pub image_digest: Option<String>,
    pub allocation: Option<queue::Allocation>,
    pub runner_claim: Option<queue::RunnerClaim>,
    pub peak_memory_mib: Option<u64>,
    pub resources: Option<queue::AttemptResources>,
    pub reused_from: Option<super::ReusedFrom>,
    pub status: String,
    pub conclusion: Option<String>,
    pub details: Option<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub ci_disabled_runners: Vec<String>,
    pub cancel_requested: bool,
    pub created_at: String,
    pub started_at: Option<String>,
    pub finished_at: Option<String>,
    pub artifact_names: Vec<String>,
    pub log_bytes: u64,
}

pub(crate) async fn view(app: &Shared, a: &Attempt) -> AppResult<AttemptView> {
    let own = a.clone();
    let ci = app.ci.clone();
    let (source, details, runners, recovery) = app
        .store
        .read(move |r| {
            let runners = match queue::get_run(r, &own.repo, &own.sha)? {
                Some(run)
                    if own.status == "completed"
                        && own.purpose == queue::Purpose::Check
                        && queue::runner_selection_supported(r, &run)? =>
                {
                    ci.matching_runners(r, &own.job.image)?
                }
                _ => Vec::new(),
            };
            let recovery = if own.number > 1 && own.conclusion.as_deref() == Some("success") {
                own.runner_recovery(&queue::attempts_of(r, &own.repo, &own.sha)?)
            } else {
                None
            };
            Ok((
                queue::source_of(r, &own)?,
                super::priority::attempt_details(r, &own)?,
                runners,
                recovery,
            ))
        })
        .await?;
    Ok(AttemptView {
        path_skip: a.path_skip.clone(),
        id: a.id.clone(),
        retry_supported: a.purpose == queue::Purpose::Check,
        retry_runners: runners,
        retry_decision: a.retry_decision.clone(),
        retry_wait: app.ci.retry_wait(a),
        runner_deferrals: a.runner_deferrals.clone(),
        runner_recovery: recovery,
        url: crate::util::item_url(&app.base_url, &a.repo_path, "jobs", &a.id),
        repository: a.repo_path.clone(),
        job: a.job.name.clone(),
        attempt: a.number,
        runner: a.runner.clone(),
        sha: a.sha.clone(),
        image_digest: a.image_digest.clone(),
        allocation: a.allocation,
        runner_claim: a.runner_claim,
        peak_memory_mib: a.peak_memory_mib,
        resources: a.resources,
        reused_from: app.ci.reused_from(a, &source),
        status: a.status.clone(),
        conclusion: a.conclusion.clone(),
        details,
        ci_disabled_runners: a.ci_disabled_runners.clone(),
        cancel_requested: a.cancel_requested,
        created_at: a.created_at.clone(),
        started_at: a.started_at.clone(),
        finished_at: a.finished_at.clone(),
        artifact_names: if source.attempt.artifacts_pruned {
            Vec::new()
        } else {
            source
                .attempt
                .artifacts
                .iter()
                .map(|x| x.name.clone())
                .collect()
        },
        log_bytes: app.ci.log_size(&a.id).await,
    })
}

// ---------------------------------------------------------------- member endpoints

/// The attempt `id` of repository `repo` as the caller may see it.
async fn attempt_of(
    app: &Shared,
    caller: &Caller,
    repo: &str,
    id: &str,
) -> AppResult<(Repo, Attempt)> {
    let repo = crate::domain::repos::visible(app, caller, repo).await?;
    let not_found = || AppError::not_found(format!("No CI attempt {id} in {}.", repo.path));
    if !valid_attempt_id(id) {
        return Err(not_found());
    }
    let i = id.to_string();
    let a = app
        .store
        .read(move |r| queue::get_attempt(r, &i))
        .await?
        .filter(|a| a.repo == repo.id)
        .ok_or_else(not_found)?;
    Ok((repo, a))
}

async fn job_get(
    State(app): State<Shared>,
    c: Caller,
    Path((repo, id)): Path<(String, String)>,
) -> R {
    let (_, a) = attempt_of(&app, &c, &repo, &id).await?;
    Ok(ok(view(&app, &a).await?))
}

/// One attempt of a commit's job, as the list of that job's attempts shows it.
#[derive(Serialize, Debug)]
pub struct AttemptSummary {
    pub id: String,
    pub job: String,
    pub sha: String,
    pub attempt: u64,
    pub runner: Option<String>,
    pub status: String,
    pub conclusion: Option<String>,
    /// When the attempt was queued: it waited for a runner until `started_at`.
    pub created_at: String,
    pub started_at: Option<String>,
    pub finished_at: Option<String>,
    pub url: String,
}

fn summary(app: &Shared, repo_path: &str, a: Attempt) -> AttemptSummary {
    AttemptSummary {
        url: util::item_url(&app.base_url, repo_path, "jobs", &a.id),
        id: a.id,
        job: a.job.name,
        sha: a.sha,
        attempt: a.number,
        runner: a.runner,
        status: a.status,
        conclusion: a.conclusion,
        created_at: a.created_at,
        started_at: a.started_at,
        finished_at: a.finished_at,
    }
}

async fn pull_attempts(
    State(app): State<Shared>,
    c: Caller,
    Path((repo, n)): Path<(String, String)>,
) -> R {
    let number = crate::http::number(&n)?;
    Ok(ok(data_pull_attempts(&app, &c, &repo, number).await?))
}

/// Every check attempt of every commit of pull request `number`, in the
/// order they were queued: each head pushed to it, with their retries, also
/// heads it has replaced since (`Run::pulls`).
pub(crate) async fn data_pull_attempts(
    app: &Shared,
    caller: &Caller,
    repo: &str,
    number: u64,
) -> AppResult<Vec<AttemptSummary>> {
    let (repo, pull, commits) =
        crate::domain::pulls::all_commits(app, caller, repo, number).await?;
    // A closed pull request that did not merge reads its commits from where
    // its branch is now, which may be another pull request's work since.
    let current = pull.state == "open" || pull.merged;
    let repo_id = repo.id.clone();
    let mut attempts = app
        .store
        .read(move |r| {
            // Its commits now, and every head it asked CI of, replaced or not.
            let mut shas: std::collections::BTreeSet<String> = commits
                .into_iter()
                .filter(|_| current)
                .map(|c| c.sha)
                .collect();
            shas.extend(queue::pull_shas(r, &repo_id, number)?);
            let mut out = Vec::new();
            for sha in &shas {
                out.extend(queue::attempts_of(r, &repo_id, sha)?);
            }
            Ok(out)
        })
        .await?;
    attempts.retain(|a| a.purpose == queue::Purpose::Check);
    attempts.sort_by(|a, b| (&a.created_at, a.seq).cmp(&(&b.created_at, b.seq)));
    Ok(attempts
        .into_iter()
        .map(|a| summary(app, &repo.path, a))
        .collect())
}

async fn job_attempts(
    State(app): State<Shared>,
    c: Caller,
    Path((repo, id)): Path<(String, String)>,
) -> R {
    Ok(ok(data_job_attempts(&app, &c, &repo, &id).await?))
}

/// Every attempt of the same commit and job as the attempt `id`, by number.
pub(crate) async fn data_job_attempts(
    app: &Shared,
    caller: &Caller,
    repo: &str,
    id: &str,
) -> AppResult<Vec<AttemptSummary>> {
    let (repo, a) = attempt_of(app, caller, repo, id).await?;
    let (repo_id, sha) = (a.repo.clone(), a.sha.clone());
    let attempts = app
        .store
        .read(move |r| queue::attempts_of(r, &repo_id, &sha))
        .await?;
    Ok(attempts
        .into_iter()
        .filter(|b| b.job.name == a.job.name)
        .map(|b| summary(app, &repo.path, b))
        .collect())
}

#[derive(Serialize)]
pub struct TestFailureView {
    #[serde(flatten)]
    pub failure: TestFailure,
    pub url: String,
}

async fn test_failures(State(app): State<Shared>, c: Caller, Path(repo): Path<String>, q: Q) -> R {
    let name = q.0.get("name").map_or("", String::as_str);
    Ok(ok(data_test_failures(&app, &c, &repo, name).await?))
}

pub(crate) async fn data_test_failures(
    app: &Shared,
    caller: &Caller,
    path: &str,
    name: &str,
) -> AppResult<Vec<TestFailureView>> {
    let repo = crate::domain::repos::visible(app, caller, path).await?;
    if !junit::valid_test_name(name) {
        return Ok(Vec::new());
    }
    let name = name.to_owned();
    let failures = app
        .store
        .read(move |r| junit::history(r, &repo.id, &name))
        .await?;
    Ok(failures
        .into_iter()
        .map(|failure| TestFailureView {
            url: util::item_url(&app.base_url, &repo.path, "jobs", &failure.attempt_id),
            failure,
        })
        .collect())
}

async fn job_log(
    State(app): State<Shared>,
    c: Caller,
    Path((repo, id)): Path<(String, String)>,
    q: Q,
) -> R {
    let tail = match q.0.get("tail_bytes") {
        Some(t) => t
            .parse::<u64>()
            .map_err(|_| AppError::invalid("tail_bytes must be a number."))?,
        None => 64 << 10,
    }
    .clamp(1, 4 << 20);
    Ok(ok(data_job_log(&app, &c, &repo, &id, tail).await?))
}

pub(crate) async fn data_job_log(
    app: &Shared,
    c: &Caller,
    repo: &str,
    id: &str,
    tail: u64,
) -> AppResult<serde_json::Value> {
    let tail = tail.clamp(1, 4 << 20);
    // A check run of the upstream host, as a published pull request's
    // checks name it.
    if let Some(v) = crate::upstream::ops::check_log(app, c, repo, id, tail).await? {
        return Ok(v);
    }
    let (_, a) = attempt_of(app, c, repo, id).await?;
    let (log, size) = app.ci.log_tail(&a.id, tail).await?;
    Ok(serde_json::json!({
        "log": log,
        "log_bytes": size,
        "truncated": size > tail,
        "pruned": a.files_pruned,
    }))
}

async fn job_retry(
    State(app): State<Shared>,
    c: Caller,
    Path((repo, id)): Path<(String, String)>,
    body: axum::body::Bytes,
) -> R {
    Ok(ok(data_job_retry(&app, &c, &repo, &id, json(&body)?).await?))
}

pub(crate) async fn data_job_retry(
    app: &Shared,
    c: &Caller,
    repo: &str,
    id: &str,
    mut selection: RunnerSelection,
) -> AppResult<AttemptView> {
    let (repo, a) = attempt_of(app, c, repo, id).await?;
    // Ref cleanup may still be cancelling work after its landing state
    // became visible. A new explicit retry must follow that cleanup.
    let who = c.name().to_string();
    let new = app
        .locked(&repo.id, move |app| async move {
            let (queue_max, now) = (app.ci.config().queue_max, util::now());
            let ci = app.ci.clone();
            app.store
                .write(move |w| {
                    crate::domain::writable_by_id(w, &a.repo)?;
                    if !selection.is_empty() {
                        let names = ci.matching_runners(w, &a.job.image)?;
                        let canonical = |name: &str| {
                            names
                                .iter()
                                .find(|candidate| util::fold(candidate) == util::fold(name))
                                .cloned()
                                .ok_or_else(|| {
                                    AppError::new(
                                        StatusCode::BAD_REQUEST,
                                        "retry_runner_ineligible",
                                        "Select a runner with the job's image and the Hub version.",
                                    )
                                })
                        };
                        selection.runner =
                            selection.runner.as_deref().map(canonical).transpose()?;
                        selection.exclude_runners = selection
                            .exclude_runners
                            .iter()
                            .map(|name| canonical(name))
                            .collect::<AppResult<_>>()?;
                        selection.exclude_runners.sort_unstable();
                        selection.exclude_runners.dedup();
                        if selection
                            .runner
                            .as_ref()
                            .is_some_and(|name| selection.exclude_runners.contains(name))
                        {
                            return Err(AppError::new(
                                StatusCode::BAD_REQUEST,
                                "retry_runner_excluded",
                                "The selected runner is also excluded.",
                            ));
                        }
                    }
                    queue::retry_selected(w, &a.id, queue_max, &now, &who, selection)
                })
                .await
        })
        .await?;
    app.events.publish("verification", &repo.path, "");
    app.events.publish("check", &repo.path, new.sha.clone());
    view(app, &new).await
}

#[derive(Serialize, Debug)]
pub struct YieldChecksView {
    pub head: String,
    pub yielded: Vec<AttemptView>,
}

pub(crate) async fn yield_pull_checks(
    app: &Shared,
    caller: &Caller,
    path: &str,
    number: u64,
) -> AppResult<YieldChecksView> {
    use crate::domain::pulls;
    let (repo, _) = pulls::visible(app, caller, path, number).await?;
    let who = caller.name().to_string();
    let r = repo.clone();
    let (head, attempts) = app
        .locked(&repo.id, move |app| async move {
            let r2 = r.clone();
            let p = app
                .store
                .read(move |tx| pulls::load_pull(tx, &r2, number))
                .await?;
            if util::fold(&who) != util::fold(&p.author) {
                return Err(AppError::forbidden(
                    "Only the pull request author may yield checks.",
                ));
            }
            let head = pulls::head_of(&p, &pulls::tips(&app, &r).await?).unwrap_or_default();
            if p.state != "open" {
                return Ok((head, Vec::new()));
            }
            let sha = head.clone();
            let attempts = app
                .store
                .write(move |w| queue::yield_checks(w, &r.id, &sha, &who, &util::now()))
                .await?;
            Ok((head, attempts))
        })
        .await?;
    if !attempts.is_empty() {
        app.events.publish("check", &repo.path, head.clone());
    }
    let mut yielded = Vec::new();
    for a in attempts {
        yielded.push(view(app, &a).await?);
    }
    Ok(YieldChecksView { head, yielded })
}

async fn job_cancel(
    State(app): State<Shared>,
    c: Caller,
    Path((repo, id)): Path<(String, String)>,
) -> R {
    let (repo, a) = attempt_of(&app, &c, &repo, &id).await?;
    let (who, now, id) = (c.name().to_string(), util::now(), a.id.clone());
    let new = app
        .store
        .write(move |w| queue::cancel(w, &id, &who, &now))
        .await?;
    app.events.publish("check", &repo.path, new.sha.clone());
    Ok(ok(view(&app, &new).await?))
}

async fn artifact_get(
    State(app): State<Shared>,
    c: Caller,
    Path((repo, sha, name)): Path<(String, String, String)>,
) -> R {
    let file = data_artifact_file(&app, &c, &repo, &sha, &name).await?;
    let len = file.metadata().await.map_err(AppError::internal)?.len();
    let stream = tokio_stream::wrappers::ReceiverStream::new(stream_file(file));
    let mut resp = Response::new(Body::from_stream(stream));
    let h = resp.headers_mut();
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/zip"),
    );
    h.insert(header::CONTENT_LENGTH, HeaderValue::from(len));
    h.insert(
        header::CONTENT_DISPOSITION,
        HeaderValue::from_str(&format!("attachment; filename=\"{name}.zip\""))
            .map_err(AppError::internal)?,
    );
    Ok(resp)
}

pub(crate) async fn data_artifact_file(
    app: &Shared,
    c: &Caller,
    repo: &str,
    sha: &str,
    name: &str,
) -> AppResult<tokio::fs::File> {
    let repo = crate::domain::repos::visible(app, c, repo).await?;
    let not_found =
        || AppError::not_found(format!("No artifact {name} of {sha} in {}.", repo.path));
    if !util::is_sha(sha) || !util::valid_name(name) {
        return Err(not_found());
    }
    let (id, s, n) = (repo.id.clone(), sha.to_lowercase(), name.to_string());
    let a = app
        .store
        .read(move |r| artifact_attempt(r, &id, &s, &n))
        .await?
        .ok_or_else(not_found)?;
    let path = app.ci.artifact_path(&a.id, name);
    let file = tokio::fs::File::open(&path)
        .await
        .map_err(|_| not_found())?;
    Ok(file)
}

/// Streams a file in 64 KiB chunks.
fn stream_file(
    mut file: tokio::fs::File,
) -> tokio::sync::mpsc::Receiver<Result<bytes::Bytes, std::io::Error>> {
    let (tx, rx) = tokio::sync::mpsc::channel(4);
    tokio::spawn(async move {
        use tokio::io::AsyncReadExt;
        let mut buf = vec![0u8; 64 << 10];
        loop {
            match file.read(&mut buf).await {
                Ok(0) => break,
                Ok(n) => {
                    if tx
                        .send(Ok(bytes::Bytes::copy_from_slice(&buf[..n])))
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
                Err(e) => {
                    let _ = tx.send(Err(e)).await;
                    break;
                }
            }
        }
    });
    rx
}

// ---------------------------------------------------------------- runner API

async fn runner_health(State(app): State<Shared>, c: Caller) -> R {
    require_runner(&c)?;
    let (limits, _) = app.ci.settings().runner_limits(c.name());
    Ok(ok(gb_runner::ci::api::RunnerHealth {
        version: gb_base::BUILD_VERSION.into(),
        max_jobs: Some(limits.max_jobs),
        cache_max_mib: Some(limits.cache_max_mib),
    }))
}

async fn runner_cache(State(app): State<Shared>, c: Caller, body: axum::body::Bytes) -> R {
    use gb_runner::ci::api::CACHE_DECISION_BATCH;
    require_runner(&c)?;
    let ids: Vec<String> = json(&body)?;
    if ids.len() > CACHE_DECISION_BATCH || ids.iter().any(|id| !valid_attempt_id(id)) {
        return Err(AppError::invalid(
            "Expected a bounded list of CI attempt IDs.",
        ));
    }
    let runner = c.name().to_string();
    let decisions = app
        .store
        .read(move |r| {
            ids.into_iter()
                .map(|id| Ok((id.clone(), queue::cache_decision(r, &runner, &id)?)))
                .collect::<AppResult<std::collections::BTreeMap<_, _>>>()
        })
        .await?;
    Ok(ok(decisions))
}

fn require_runner(c: &Caller) -> AppResult<()> {
    if c.member.kind != MemberKind::Runner {
        return Err(AppError::forbidden(
            "The runner API needs a token of a runner member (`guildbotics runner register`).",
        ));
    }
    Ok(())
}

fn lease_of(headers: &HeaderMap) -> AppResult<String> {
    headers
        .get(LEASE_HEADER)
        .and_then(|v| v.to_str().ok())
        .filter(|v| !v.is_empty())
        .map(str::to_string)
        .ok_or_else(|| AppError::invalid("The X-Branvil-Lease header is required."))
}

#[derive(Serialize)]
pub struct ClaimView {
    #[serde(flatten)]
    pub execution: gb_runner::ci::api::ExecutionLimits,
    pub attempt_id: String,
    pub lease: String,
    pub expires_at: String,
    pub lease_secs: u64,
    pub reuse_only: bool,
    pub repo: String,
    pub sha: String,
    pub attempt: u64,
    pub job: JobDef,
    pub verified_sha: Option<String>,
    pub cache_write: bool,
    pub network: bool,
    /// How long the attempt waited in the queue, in seconds.
    pub queued_secs: u64,
    pub reuse: Option<queue::Reuse>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub member_keep: Option<Vec<String>>,
}

async fn claim(State(app): State<Shared>, c: Caller, body: axum::body::Bytes) -> R {
    require_runner(&c)?;
    let mut report: gb_runner::ci::api::RunnerReport = json(&body)?;
    report
        .images
        .retain(|i| i.architecture == report.architecture);
    report.machine = report.machine.take().filter(|machine| {
        machine.logical_cpus > 0
            && machine.total_memory_mib > 0
            && machine.available_memory_mib <= machine.total_memory_mib
    });
    let admission = app.ci.machine_admission().await;
    let runner = c.name();
    let (limits, _) = app.ci.settings().runner_limits(runner);
    let host = app.host.get();
    let member_usage = host.map_or_else(Default::default, |host| host.member_usage(runner));
    let accept = super::accepts_work(&report, limits, member_usage);
    let reported_at = app
        .ci
        .report_runner(runner, &c.member.display_name, report.clone());
    let data = crate::api::DataApi::new(app.clone());
    if let Some(host) = host.filter(|_| report.member_runs.is_some()) {
        for subject in host.member_subjects(runner) {
            if data.member_subject_closed(&subject).await {
                host.member_subject_closed(&subject);
            }
        }
    }
    let can_place = accept
        && app.ci.settings().member_runs_enabled(runner)
        && !app.ci.stopping()
        && (runner == super::HUB_RUNNER || report.member_runs.is_some())
        && host.is_some_and(|host| host.member_work_waiting());
    let capacity = if can_place {
        Some(
            data.member_run_capacity_locked(runner == super::HUB_RUNNER)
                .await?,
        )
    } else {
        None
    };
    if runner == super::HUB_RUNNER
        && let Some((host, capacity)) = host.zip(capacity.as_ref())
        && host.place_hub_member_run(capacity)
    {
        return Ok(StatusCode::NO_CONTENT.into_response());
    }
    let member_keep = match host
        .filter(|_| report.member_runs.is_some())
        .and_then(|host| {
            host.member_runs_for_runner(
                runner,
                &report,
                capacity.as_ref().filter(|_| runner != super::HUB_RUNNER),
            )
        }) {
        Some(work @ ClaimedWork::Member { .. }) => return Ok(ok(work)),
        Some(ClaimedWork::Idle { keep }) => Some(keep),
        None => None,
    };
    let idle = |member_keep: Option<Vec<String>>| {
        member_keep.map_or_else(
            || StatusCode::NO_CONTENT.into_response(),
            |keep| ok(ClaimedWork::Idle { keep }),
        )
    };
    if !accept || !app.ci.settings().ci_enabled(runner) {
        return Ok(idle(member_keep));
    }
    let mut claim_runner =
        app.ci
            .claim_runner(runner, &report, limits, reported_at, member_usage)?;
    let (runner, lease_secs, now) = (
        runner.to_owned(),
        app.ci.config().lease_secs,
        chrono::Utc::now(),
    );
    let at = util::format_time(now);
    // Checked in the write: `Ci::stop` counts the running jobs in a write
    // too, so a claim it does not see gives out nothing; nor does one after
    // `Ci::delete_runner` deleted the runner, which looks for held attempts
    // in its write.
    let ci = app.ci.clone();
    let (claimed, waiting, cache_write) = app
        .finish(move |app| async move {
            let _admission = admission;
            let selection = app
                .store
                .write(move |w| {
                    if ci.stopping()
                        || !ci.settings().ci_enabled(&runner)
                        || !w.exists(store::MEMBERS, &Member::key(&runner))?
                    {
                        return Ok((None, None, false));
                    }
                    claim_runner.ram_fresh = reported_at.elapsed() <= super::RAM_REPORT_MAX_AGE;
                    let (claimed, waiting) =
                        queue::claim_images(w, claim_runner, lease_secs, &at, || {
                            ci.online_alternatives(w, &runner)
                        })?;
                    let cache_write = match claimed.as_ref() {
                        Some(claim) if limits.cache_max_mib > 0 => {
                            queue::keeps_cache(w, &claim.attempt)?
                        }
                        _ => false,
                    };
                    Ok((claimed, waiting, cache_write))
                })
                .await?;
            if let (Some(claim), _, _) = &selection {
                app.ci.sweep_changed();
                app.events
                    .publish("check", &claim.attempt.repo_path, claim.attempt.sha.clone());
            }
            AppResult::Ok(selection)
        })
        .await?;
    app.ci.report_resource_wait(c.name(), reported_at, waiting);
    let Some(cl) = claimed else {
        return Ok(idle(member_keep));
    };
    let a = &cl.attempt;
    let mut job = a.job.clone();
    // Report indexing is hub-side, and runners do not need a new wire field.
    for artifact in &mut job.artifacts {
        artifact.junit = None;
    }
    Ok(ok(ClaimView {
        execution: gb_runner::ci::api::ExecutionLimits {
            limits,
            artifacts_max_mib: app.ci.config().executor.artifacts_max_mib,
        },
        attempt_id: a.id.clone(),
        lease: cl.lease,
        expires_at: cl.expires_at,
        lease_secs,
        reuse_only: a.allocation.is_none(),
        repo: a.repo_path.clone(),
        sha: a.sha.clone(),
        attempt: a.number,
        job,
        verified_sha: a.verified_sha.clone(),
        cache_write,
        network: a.network,
        queued_secs: chrono::DateTime::parse_from_rfc3339(&a.created_at)
            .map_or(0, |t| (now - t.to_utc()).num_seconds().max(0) as u64),
        reuse: cl.reuse,
        member_keep,
    }))
}

async fn member_preparation(State(app): State<Shared>, request: axum::extract::Request) -> R {
    let caller = member_runner_caller(&app, request.method(), request.headers()).await?;
    let enabled = app.ci.settings().member_runs_enabled(caller.name());
    member_runner(
        &app,
        caller,
        crate::host::MemberRunnerRoute::Preparation { enabled },
        request,
    )
    .await
}

async fn member_package(State(app): State<Shared>, request: axum::extract::Request) -> R {
    let caller = member_runner_caller(&app, request.method(), request.headers()).await?;
    if !app.ci.settings().member_runs_enabled(caller.name()) {
        return Err(AppError::forbidden(
            "Member runs are disabled on this runner.",
        ));
    }
    member_runner(
        &app,
        caller,
        crate::host::MemberRunnerRoute::Package,
        request,
    )
    .await
}

async fn member_stream(
    State(app): State<Shared>,
    Path(id): Path<String>,
    request: axum::extract::Request,
) -> R {
    let caller = member_runner_caller(&app, request.method(), request.headers()).await?;
    member_runner(
        &app,
        caller,
        crate::host::MemberRunnerRoute::Stream(id),
        request,
    )
    .await
}

async fn member_heartbeat(
    State(app): State<Shared>,
    Path(id): Path<String>,
    request: axum::extract::Request,
) -> R {
    let caller = member_runner_caller(&app, request.method(), request.headers()).await?;
    member_runner(
        &app,
        caller,
        crate::host::MemberRunnerRoute::Heartbeat(id),
        request,
    )
    .await
}

async fn runner_client_manifest(
    State(app): State<Shared>,
    Path(target): Path<String>,
    request: axum::extract::Request,
) -> R {
    runner_client(&app, &target, false, request).await
}

async fn runner_client_binary(
    State(app): State<Shared>,
    Path(target): Path<String>,
    request: axum::extract::Request,
) -> R {
    runner_client(&app, &target, true, request).await
}

async fn runner_client(
    app: &Shared,
    target: &str,
    binary: bool,
    request: axum::extract::Request,
) -> R {
    member_runner_caller(app, request.method(), request.headers()).await?;
    let host = app.host.get().expect("runner routes require a host");
    Ok(host.runner_client(target, binary, request.headers()))
}

async fn member_runner_caller(
    app: &Shared,
    method: &axum::http::Method,
    headers: &HeaderMap,
) -> AppResult<Caller> {
    if !headers.contains_key(axum::http::header::AUTHORIZATION) {
        return Err(AppError::unauthorized());
    }
    let caller = crate::auth::authenticate(app, method, headers).await?;
    require_runner(&caller)?;
    Ok(caller)
}

async fn member_runner(
    app: &Shared,
    caller: Caller,
    route: crate::host::MemberRunnerRoute,
    request: axum::extract::Request,
) -> R {
    let host = app.host.get().expect("runner routes require a host");
    Ok(host
        .member_runner_request(caller.name().into(), route, request)
        .await)
}

async fn images(State(app): State<Shared>, c: Caller, Q(q): Q) -> R {
    require_runner(&c)?;
    let archives = super::images::list(&app.layout.root).map_err(AppError::internal)?;
    Ok(ok(archives
        .into_iter()
        .filter(|a| {
            a.images
                .iter()
                .any(|i| Some(&i.architecture) == q.get("architecture"))
        })
        .collect::<Vec<_>>()))
}
async fn image_archive(State(app): State<Shared>, c: Caller, Path(id): Path<String>) -> R {
    require_runner(&c)?;
    let path =
        super::images::path(&app.layout.root, &id).map_err(|e| AppError::invalid(e.to_string()))?;
    let file = tokio::fs::File::open(path)
        .await
        .map_err(|_| AppError::not_found("CI archive not found"))?;
    let stream = futures_util::stream::try_unfold(file, |mut file| async move {
        use tokio::io::AsyncReadExt;
        let mut bytes = vec![0; 65536];
        let n = file.read(&mut bytes).await?;
        bytes.truncate(n);
        Ok::<_, std::io::Error>((n != 0).then_some((bytes, file)))
    });
    Ok(Response::new(Body::from_stream(stream)))
}

async fn leased(app: &Shared, id: &str, lease: &str) -> AppResult<Attempt> {
    if !valid_attempt_id(id) {
        return Err(AppError::conflict(format!(
            "No current lease for attempt {id}."
        )));
    }
    let (i, l, now) = (id.to_string(), lease.to_string(), util::now());
    app.store
        .read(move |r| queue::leased(r, &i, &l, &now))
        .await
}

/// The commit as a Git bundle: its history, and the tags whose commits it
/// reaches, with the commit as the bundle's `HEAD` (a v2 bundle is its
/// header of refs and a pack of the objects they reach).
async fn source(
    State(app): State<Shared>,
    c: Caller,
    Path(id): Path<String>,
    headers: HeaderMap,
) -> R {
    require_runner(&c)?;
    let a = leased(&app, &id, &lease_of(&headers)?).await?;
    let dir = app.git.repo_dir(&a.repo_path);
    let merged = format!("--merged={}", a.sha);
    let tags = app
        .git
        .run_ok(
            Some(&dir),
            &[
                "for-each-ref",
                &merged,
                "--format=%(objectname) %(refname)",
                "refs/tags",
            ],
        )
        .await?;
    let mut header = format!("# v2 git bundle\n{} HEAD\n", a.sha);
    let mut tips = format!("{}\n", a.sha);
    for line in tags.lines() {
        header.push_str(&format!("{line}\n"));
        tips.push_str(&format!("{}\n", line.split(' ').next().unwrap_or_default()));
    }
    header.push('\n');
    let mut cmd = crate::git::base_command(&app.layout.git_config());
    cmd.arg("--git-dir")
        .arg(&dir)
        .args([
            "pack-objects",
            "--revs",
            "--stdout",
            "-q",
            "--delta-base-offset",
        ])
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::null());
    let mut child = cmd
        .spawn()
        .map_err(|e| AppError::internal(format!("cannot start git pack-objects: {e}")))?;
    let mut stdin = child.stdin.take().expect("piped stdin");
    let stdout = child.stdout.take().expect("piped stdout");
    let permits = app.transfers.clone();
    let timeout = std::time::Duration::from_secs(app.config.limits.git_http_timeout_secs);
    let (tx, rx) = tokio::sync::mpsc::channel::<Result<bytes::Bytes, std::io::Error>>(4);
    tokio::spawn(async move {
        use tokio::io::AsyncReadExt;
        let _permit = permits.acquire_owned().await;
        let work = async {
            // pack-objects reads every tip before it writes.
            stdin.write_all(tips.as_bytes()).await?;
            drop(stdin);
            if tx.send(Ok(header.into())).await.is_err() {
                return Ok(());
            }
            let mut out = stdout;
            let mut buf = vec![0u8; 64 << 10];
            loop {
                let n = out.read(&mut buf).await?;
                if n == 0 {
                    break;
                }
                if tx
                    .send(Ok(bytes::Bytes::copy_from_slice(&buf[..n])))
                    .await
                    .is_err()
                {
                    return Ok(());
                }
            }
            let status = child.wait().await?;
            if !status.success() {
                let _ = tx
                    .send(Err(std::io::Error::other("git pack-objects failed")))
                    .await;
            }
            Ok::<_, std::io::Error>(())
        };
        if tokio::time::timeout(timeout, work).await.is_err() {
            let _ = tx
                .send(Err(std::io::Error::other("git pack-objects timed out")))
                .await;
        }
    });
    let mut resp = Response::new(Body::from_stream(
        tokio_stream::wrappers::ReceiverStream::new(rx),
    ));
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/x-git-bundle"),
    );
    Ok(resp)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct LeaseInput {
    lease: String,
}

async fn heartbeat(
    State(app): State<Shared>,
    c: Caller,
    Path(id): Path<String>,
    body: axum::body::Bytes,
) -> R {
    require_runner(&c)?;
    let input: LeaseInput = json(&body)?;
    if !valid_attempt_id(&id) {
        return Err(AppError::conflict(format!(
            "No current lease for attempt {id}."
        )));
    }
    let (lease_secs, now) = (app.ci.config().lease_secs, util::now());
    let a = app
        .store
        .write(move |w| queue::heartbeat(w, &id, &input.lease, lease_secs, &now))
        .await?;
    Ok(ok(serde_json::json!({
        "cancel": a.cancel_requested,
        "expires_at": a.lease_expires_at,
    })))
}

async fn log_append(
    State(app): State<Shared>,
    c: Caller,
    Path(id): Path<String>,
    headers: HeaderMap,
    body: Body,
) -> R {
    require_runner(&c)?;
    let a = leased(&app, &id, &lease_of(&headers)?).await?;
    let bytes = axum::body::to_bytes(body, LOG_CHUNK_MAX)
        .await
        .map_err(|_| {
            AppError::too_large(format!("A log chunk is at most {LOG_CHUNK_MAX} bytes."))
        })?;
    let (size, truncated) = app.ci.append_log(&a.id, &bytes).await?;
    Ok(ok(
        serde_json::json!({"log_bytes": size, "truncated": truncated}),
    ))
}

async fn artifact_put(
    State(app): State<Shared>,
    c: Caller,
    Path((id, name)): Path<(String, String)>,
    headers: HeaderMap,
    body: Body,
) -> R {
    require_runner(&c)?;
    let lease = lease_of(&headers)?;
    let a = leased(&app, &id, &lease).await?;
    if !util::valid_name(&name) {
        return Err(AppError::invalid(format!(
            "'{name}' is not a valid artifact name."
        )));
    }
    if !a.job.artifacts.iter().any(|x| x.name == name) {
        return Err(AppError::invalid(format!(
            "Job {} declares no artifact named {name}.",
            a.job.name
        )));
    }
    if a.artifacts.len() >= MAX_ARTIFACTS_PER_ATTEMPT && !a.artifacts.iter().any(|x| x.name == name)
    {
        return Err(AppError::too_large("Too many artifacts for one attempt."));
    }
    let max = app.ci.artifact_max();
    let dir = app.ci.artifact_dir(&a.id);
    tokio::fs::create_dir_all(&dir)
        .await
        .map_err(AppError::internal)?;
    let tmp = dir.join(format!(".{name}.{}.part", util::random_secret::<8>()));
    let written = async {
        let mut file = tokio::fs::File::create(&tmp)
            .await
            .map_err(AppError::internal)?;
        let mut stream = body.into_data_stream();
        let mut size: u64 = 0;
        let mut head = Vec::new();
        while let Some(chunk) = stream.next().await {
            let chunk = chunk.map_err(|_| AppError::invalid("The artifact upload was cut off."))?;
            size += chunk.len() as u64;
            if size > max {
                return Err(AppError::too_large(format!(
                    "An artifact is at most {} MiB.",
                    max >> 20
                )));
            }
            if head.len() < 4 {
                head.extend_from_slice(&chunk[..chunk.len().min(4 - head.len())]);
            }
            file.write_all(&chunk).await.map_err(AppError::internal)?;
        }
        file.flush().await.map_err(AppError::internal)?;
        file.sync_all().await.map_err(AppError::internal)?;
        if head != b"PK\x03\x04" && head != b"PK\x05\x06" {
            return Err(AppError::invalid("An artifact must be a zip archive."));
        }
        Ok(size)
    }
    .await;
    let size = match written {
        Ok(s) => s,
        Err(e) => {
            let _ = tokio::fs::remove_file(&tmp).await;
            return Err(e);
        }
    };
    let path = app.ci.artifact_path(&a.id, &name);
    tokio::fs::rename(&tmp, &path)
        .await
        .map_err(AppError::internal)?;
    let (i, n, now) = (a.id.clone(), name.clone(), util::now());
    let recorded = app
        .store
        .write(move |w| {
            queue::add_artifact(
                w,
                &i,
                &lease,
                ArtifactMeta {
                    name: n,
                    bytes: size,
                },
                &now,
            )
        })
        .await;
    if let Err(e) = recorded {
        let _ = tokio::fs::remove_file(&path).await;
        return Err(e);
    }
    Ok(ok(serde_json::json!({"name": name, "bytes": size})))
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct FinishInput {
    lease: String,
    conclusion: String,
    #[serde(default)]
    details: Option<String>,
    #[serde(default)]
    image_digest: Option<String>,
    peak_memory_mib: Option<u64>,
    resources: Option<queue::AttemptResources>,
    reused_from: Option<String>,
    cache_key: Option<String>,
    #[serde(default)]
    release_points: Vec<String>,
}

async fn finish(
    State(app): State<Shared>,
    c: Caller,
    Path(id): Path<String>,
    body: axum::body::Bytes,
) -> R {
    require_runner(&c)?;
    let input: FinishInput = json(&body)?;
    if !valid_attempt_id(&id) {
        return Err(AppError::conflict(format!(
            "No current lease for attempt {id}."
        )));
    }
    let a = app
        .finish(move |app| async move {
            let failed_names = if input.reused_from.is_none() && input.conclusion != "deferred" {
                let leased = leased(&app, &id, &input.lease).await?;
                junit::read_attempt(&app, &leased).await
            } else {
                None
            };
            let now = util::now();
            let attempt = app
                .store
                .write(move |w| {
                    let a = queue::finish(
                        w,
                        &id,
                        &input.lease,
                        &input.conclusion,
                        input.details,
                        queue::ResultInfo {
                            image_digest: input.image_digest,
                            peak_memory_mib: input.peak_memory_mib,
                            resources: input.resources,
                            reused_from: input.reused_from,
                            cache_key: input.cache_key,
                        },
                        &now,
                    )?;
                    if let Some(names) = &failed_names {
                        junit::record_attempt(w, &a, names)?;
                    }
                    queue::record_report_results(w, a, input.release_points, failed_names)
                })
                .await?;
            app.ci.attempt_ended();
            app.events
                .publish("check", &attempt.repo_path, attempt.sha.clone());
            AppResult::Ok(attempt)
        })
        .await?;
    Ok(ok(view(&app, &a).await?))
}

// The CI routes, merged into `/api/v1`.
loopback_auth::classified_routes!(pub fn routes() -> Router<Shared>, ROUTES,
    ("/repos/{repo}/test-failures", (get, test_failures, MemberSession)),
    ("/repos/{repo}/jobs/{id}", (get, job_get, MemberSession)),
    ("/repos/{repo}/jobs/{id}/attempts", (get, job_attempts, MemberSession)),
    ("/repos/{repo}/pulls/{number}/attempts", (get, pull_attempts, MemberSession)),
    ("/repos/{repo}/jobs/{id}/log", (get, job_log, MemberSession)),
    ("/repos/{repo}/jobs/{id}/retry", (post, job_retry, MemberSession)),
    ("/repos/{repo}/jobs/{id}/cancel", (post, job_cancel, MemberSession)),
    ("/repos/{repo}/commits/{sha}/artifacts/{name}", (get, artifact_get, MemberSession)),
    ("/runner/images", (get, images, MemberSession)),
    ("/runner/images/{id}", (get, image_archive, MemberSession)),
    ("/runner/health", (get, runner_health, MemberSession)),
    ("/runner/cache", (post, runner_cache, MemberSession)),
    ("/runner/claim", (post, claim, MemberSession)),
    ("/runner/clients/{target}", (get, runner_client_manifest, RunnerBearer)),
    ("/runner/clients/{target}/binary", (get, runner_client_binary, RunnerBearer)),
    ("/runner/member-runs/preparation", (get, member_preparation, RunnerBearer)),
    ("/runner/member-runs/package", (get, member_package, RunnerBearer)),
    ("/runner/member-runs/{id}/stream", (get, member_stream, RunnerBearer)),
    ("/runner/member-runs/{id}/heartbeat", (post, member_heartbeat, RunnerBearer)),
    ("/runner/attempts/{id}/source", (get, source, MemberSession)),
    ("/runner/attempts/{id}/heartbeat", (post, heartbeat, MemberSession)),
    ("/runner/attempts/{id}/log", (post, log_append, MemberSession)),
    ("/runner/attempts/{id}/artifacts/{name}", (put, artifact_put, MemberSession)),
    ("/runner/attempts/{id}/finish", (post, finish, MemberSession)),
);

#[cfg(test)]
mod tests {
    use super::*;
    use crate::app::App;
    use crate::config::Config;
    use crate::host::MemberRunnerRoute;
    use crate::model::{self, Member};
    use crate::store::{self, Store};
    use axum::extract::Request;
    use futures_util::future::BoxFuture;
    use gb_runner::ci::config::JobLimits;
    use std::time::Duration;

    fn app_fixture() -> (tempfile::TempDir, Shared) {
        let temp = tempfile::tempdir().unwrap();
        let config = Config::load(None, temp.path()).unwrap();
        let layout = config.layout();
        layout.create().unwrap();
        let store = Store::open(&layout.db(), 1 << 20, 2).unwrap();
        let app = App::new(
            config,
            "http://127.0.0.1:7878".into(),
            store,
            std::sync::Arc::new(crate::vault::Memory::default()),
            "http://127.0.0.1:7878".into(),
        );
        (temp, app)
    }

    fn repository() -> Repo {
        Repo {
            id: "repo_1".into(),
            path: "acme/demo".into(),
            workspace: "ws_1".into(),
            default_branch: "main".into(),
            protected_branches: vec![],
            required_approvals: 0,
            auto_land: false,
            hold_while_failing: false,
            review_rounds: 3,
            ci_network: false,
            responder: None,
            labels: vec![],
            upstream: None,
            archived: false,
            revision: 1,
            created_at: util::now(),
        }
    }

    #[derive(Default)]
    struct SchedulingHost {
        members: std::sync::Mutex<MemberQueue>,
    }

    #[derive(Default)]
    struct MemberQueue {
        running: usize,
        waiting: usize,
        queued_at: Option<std::time::SystemTime>,
    }

    impl SchedulingHost {
        fn place(&self, ci: crate::api::CiAdmission, max_jobs: u32) -> bool {
            let mut members = self.members.lock().unwrap();
            if members.waiting == 0
                || members.running + ci.usage.slots >= max_jobs as usize
                || !ci.allows_member(max_jobs, members.running, members.queued_at.unwrap())
            {
                return false;
            }
            members.running += 1;
            members.waiting -= 1;
            true
        }
    }

    impl crate::host::Host for SchedulingHost {
        fn check(&self, _: &str, _: Option<&str>) -> Result<String, crate::host::Denied> {
            Err(crate::host::Denied::Unauthorized)
        }

        fn owner_token(&self, _: &str) -> bool {
            false
        }
        fn runner_client(&self, _: &str, _: bool, _: &HeaderMap) -> Response {
            unreachable!("this fixture does not serve client releases")
        }

        fn member_runner_request(
            &self,
            _: String,
            _: MemberRunnerRoute,
            _: Request,
        ) -> BoxFuture<'_, Response> {
            unreachable!("this fixture does not serve runner member requests")
        }

        fn member_usage(&self, _: &str) -> gb_runner::ci::api::Usage {
            gb_runner::ci::api::Usage {
                slots: self.members.lock().unwrap().running,
                ..Default::default()
            }
        }

        fn member_work_waiting(&self) -> bool {
            self.members.lock().unwrap().waiting > 0
        }

        fn place_hub_member_run(&self, capacity: &crate::api::MemberRunCapacity) -> bool {
            self.place(capacity.ci, capacity.limits.max_jobs)
        }

        fn member_runs_for_runner(
            &self,
            runner: &str,
            _: &gb_runner::ci::api::RunnerReport,
            capacity: Option<&crate::api::MemberRunCapacity>,
        ) -> Option<ClaimedWork> {
            let ready = capacity?
                .remote
                .iter()
                .find(|candidate| candidate.name == runner)?
                .ready
                .as_ref()?;
            self.place(ready.ci, ready.limits.max_jobs)
                .then(|| ClaimedWork::Member {
                    claim: gb_runner::member_run::Claim {
                        id: "fixture".into(),
                        lease: String::new(),
                        lease_secs: 60,
                    },
                    keep: vec![],
                })
        }
    }

    #[tokio::test]
    async fn ci_and_member_runs_share_slots_when_the_hub_or_a_remote_runner_polls() {
        use gb_runner::ci::api::{ExecutorState, Machine, RunnerReport};

        const CI_QUEUED: &str = "2026-01-02T00:00:00.000Z";
        let ci_queued: std::time::SystemTime = chrono::DateTime::parse_from_rfc3339(CI_QUEUED)
            .unwrap()
            .into();
        let day = Duration::from_secs(86400);
        let older = ci_queued - day;
        let newer = ci_queued + day;
        // (slots, running CI, running members, queued CI, queued members,
        // member enqueue time, CI image available, CI memory available, grants)
        for runner in [super::super::HUB_RUNNER, "fixture-runner"] {
            for (slots, active_ci, active_members, ci_jobs, members, age, image, memory, grants) in [
                (2, 1, 0, 2, 1, newer, true, true, "M"),
                (2, 0, 1, 1, 1, older, true, true, "C"),
                (2, 0, 0, 2, 2, older, true, true, "MC"),
                (2, 0, 0, 2, 2, newer, true, true, "CM"),
                (2, 1, 0, 10, 1, newer, true, true, "M"),
                (3, 1, 1, 2, 1, older, true, true, "M"),
                (3, 1, 1, 2, 1, newer, true, true, "C"),
                (2, 0, 0, 0, 2, newer, true, true, "MM"),
                (2, 0, 0, 2, 0, older, true, true, "CC"),
                (2, 0, 1, 1, 1, newer, false, true, "M"),
                (2, 0, 1, 1, 1, newer, true, false, "M"),
                (1, 0, 0, 1, 1, older, true, true, "C"),
            ] {
                let (_temp, app) = app_fixture();
                let host = std::sync::Arc::new(SchedulingHost::default());
                assert!(app.host.set(host.clone()).is_ok());
                let limits = JobLimits {
                    max_jobs: slots,
                    max_cpus: 1,
                    max_memory_mib: 1024,
                    ..app.ci.settings().limits()
                };
                let settings = app.ci.settings();
                settings.set_limits(Some(runner), limits).await.unwrap();
                settings.set_ci_enabled(runner, true).await.unwrap();
                settings
                    .set_member_runs_enabled(runner, true)
                    .await
                    .unwrap();
                if runner != super::super::HUB_RUNNER {
                    settings
                        .set_member_runs_enabled(super::super::HUB_RUNNER, false)
                        .await
                        .unwrap();
                }
                let member = app
                    .store
                    .write(move |w| {
                        let member = crate::domain::members::insert_member(
                            w,
                            &crate::domain::members::NewMember {
                                name: runner.into(),
                                display_name: None,
                                kind: MemberKind::Runner,
                            },
                        )?;
                        let repo = repository();
                        model::put_indexed(
                            w,
                            store::REPOS,
                            &Repo::key(&repo.id),
                            None,
                            &repo,
                            model::repo_index(&repo),
                        )?;
                        let jobs = (0..ci_jobs + active_ci)
                            .map(|n| JobDef {
                                verified_sha: false,
                                name: format!("build-{n:02}"),
                                image: "alpine".into(),
                                commands: vec!["true".into()],
                                paths: vec![],
                                timeout_secs: None,
                                tmpfs_mib: None,
                                ram_workspace: None,
                                artifacts: vec![],
                                cache: None,
                            })
                            .collect();
                        queue::register(
                            w,
                            queue::Registration {
                                order: vec![],
                                inputs: Default::default(),
                                selection: None,
                                repo: repo.id,
                                repo_path: repo.path,
                                sha: "head".into(),
                                tree: Some("tree".into()),
                                branch: "main".into(),
                                protected: false,
                                pipeline: queue::PipelineState::Jobs { jobs },
                                network: false,
                            },
                            20,
                            CI_QUEUED,
                        )?;
                        for _ in 0..active_ci {
                            assert!(queue::claim(w, runner, 60, &util::now())?.is_some());
                        }
                        Ok(member)
                    })
                    .await
                    .unwrap();
                *host.members.lock().unwrap() = MemberQueue {
                    running: active_members,
                    waiting: members,
                    queued_at: Some(age),
                };
                let report = RunnerReport {
                    version: gb_base::BUILD_VERSION.into(),
                    max_jobs: slots,
                    architecture: "amd64".into(),
                    executor: "fixture".into(),
                    executor_state: ExecutorState::Ready,
                    executor_detail: None,
                    images: image
                        .then(|| super::super::images::Image {
                            reference: "alpine".into(),
                            architecture: "amd64".into(),
                            digest: format!("sha256:{}", "1".repeat(64)),
                        })
                        .into_iter()
                        .collect(),
                    accept: true,
                    running_jobs: 0,
                    machine: Some(Machine {
                        logical_cpus: 8,
                        total_memory_mib: 16384,
                        available_memory_mib: if memory { 16384 } else { 1 },
                        commit: None,
                    }),
                    cache_groups: None,
                    ram_unsupported_images: Default::default(),
                    // The Hub's CI subprocess has no remote member worker.
                    member_runs: (runner != super::super::HUB_RUNNER).then(|| {
                        gb_runner::member_run::Inventory {
                            snapshots: ["fixture-image".into()].into(),
                            checkouts: vec![],
                            preparation: None,
                        }
                    }),
                };
                for expected in grants.chars() {
                    let before = host.members.lock().unwrap().running;
                    let response = claim(
                        State(app.clone()),
                        Caller {
                            member: member.clone(),
                        },
                        serde_json::to_vec(&report).unwrap().into(),
                    )
                    .await
                    .unwrap();
                    let after = host.members.lock().unwrap().running;
                    let actual = if after > before { 'M' } else { 'C' };
                    assert_eq!(
                        actual, expected,
                        "{runner}, expected {grants}, active CI {active_ci}, active members {active_members}"
                    );
                    if actual == 'M' && runner == super::super::HUB_RUNNER {
                        assert_eq!(response.status(), StatusCode::NO_CONTENT);
                    } else {
                        assert_eq!(response.status(), StatusCode::OK);
                        let bytes = axum::body::to_bytes(response.into_body(), 8192)
                            .await
                            .unwrap();
                        let body: serde_json::Value = serde_json::from_slice(&bytes).unwrap();
                        if actual == 'M' {
                            assert_eq!(body["work"], "member");
                        } else {
                            assert!(body["job"]["name"].as_str().unwrap().starts_with("build-"));
                        }
                    }
                }
            }
        }
    }

    #[tokio::test]
    async fn retry_waits_for_ref_cleanup_and_keeps_the_new_attempt_claimable() {
        for branch in ["gate/3", "feature"] {
            let (_temp, app) = app_fixture();
            let repo = repository();
            let c = Caller {
                member: Member {
                    name: "member1".into(),
                    display_name: "Member 1".into(),
                    kind: MemberKind::Agent,
                    accounts: vec![],
                    reviewers: vec![],
                    created_at: util::now(),
                    avatar: None,
                },
            };
            let r2 = repo.clone();
            let branch = branch.to_string();
            let b2 = branch.clone();
            let failed = app
                .store
                .write(move |w| {
                    model::put_indexed(
                        w,
                        store::REPOS,
                        &Repo::key(&r2.id),
                        None,
                        &r2,
                        model::repo_index(&r2),
                    )?;
                    let now = util::now();
                    queue::register(
                        w,
                        queue::Registration {
                            order: Vec::new(),
                            inputs: Default::default(),
                            selection: None,
                            repo: r2.id,
                            repo_path: r2.path,
                            sha: "gate-sha".into(),
                            tree: Some("gate-tree".into()),
                            branch: b2,
                            protected: false,
                            pipeline: queue::PipelineState::Jobs {
                                jobs: vec![JobDef {
                                    verified_sha: false,
                                    paths: Vec::new(),
                                    name: "build".into(),
                                    image: "alpine".into(),
                                    commands: vec!["true".into()],
                                    timeout_secs: None,
                                    tmpfs_mib: None,
                                    ram_workspace: None,
                                    artifacts: vec![],
                                    cache: None,
                                }],
                            },
                            network: false,
                        },
                        10,
                        &now,
                    )?;
                    let claim = queue::claim(w, "runner1", 60, &now)?.unwrap();
                    queue::finish(
                        w,
                        &claim.attempt.id,
                        &claim.lease,
                        "failure",
                        None,
                        queue::ResultInfo::default(),
                        &now,
                    )
                })
                .await
                .unwrap();
            let held = app.hold_lock(&repo.id).await;
            let mut retry = Box::pin(job_retry(
                State(app.clone()),
                c,
                Path((repo.path.clone(), failed.id.clone())),
                axum::body::Bytes::new(),
            ));
            assert!(
                tokio::time::timeout(Duration::from_millis(50), retry.as_mut())
                    .await
                    .is_err(),
                "retry must wait until ref cleanup has finished"
            );
            let id = repo.id.clone();
            app.store
                .write(move |w| {
                    queue::branch_left(
                        w,
                        &id,
                        "gate-sha",
                        &branch,
                        "a deletion of the branch",
                        &util::now(),
                    )
                })
                .await
                .unwrap();
            drop(held);
            let response = retry.await.unwrap();
            assert_eq!(response.status(), StatusCode::OK);
            let checks = app.ci.head_checks(&repo, "gate-sha").await.unwrap();
            assert!(checks.checks[0].details.as_deref().unwrap().contains(
                "Deferred: no branch wants this commit. It runs when no other job is queued."
            ));
            let body = axum::body::to_bytes(response.into_body(), usize::MAX)
                .await
                .unwrap();
            let value: serde_json::Value = serde_json::from_slice(&body).unwrap();
            assert!(
                value["details"]
                    .as_str()
                    .unwrap()
                    .contains("Deferred: no branch wants this commit.")
            );
            let claimed = app
                .store
                .write(|w| queue::claim(w, "runner1", 60, &util::now()))
                .await
                .unwrap()
                .expect("the accepted retry must still be claimable");
            assert_eq!(claimed.attempt.sha, "gate-sha");
            assert_eq!(claimed.attempt.number, failed.number + 1);
            assert!(!claimed.attempt.superseded);
            assert!(!claimed.attempt.allow_reuse);
            assert_eq!(claimed.attempt.cache_scope, failed.cache_scope);
        }
    }
}
