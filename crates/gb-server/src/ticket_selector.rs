//! Ticket selection and settlement, shared by patrol and one-off commands.
use crate::{dispatcher::DispatchFailure, service::Pending, work_stops::WorkStop};
use branvil::agent::port::{MoveLane, RecordedRun, RunHistory, Task};
use branvil::agent::{CodeAgent, TicketAgent};
use chrono::{DateTime, Utc};
use gb_base::service::{ServiceError, WorkflowStatus, parse_timestamp};
use gb_observability::{Diagnostics, Trace, runs::RunRecord};
use gb_wire::{CommandReply, WorkflowInvocation};
use serde_json::{Value, json};
use std::collections::BTreeMap;

pub const COMMAND: &str = "workflows/ticket_driven_workflow";
pub const REVIEW_LIMIT: &str = "pull_request_review_limit";

struct ReviewSettlement<'a> {
    trace: Trace,
    task: &'a Task,
    runner: &'a dyn Runner,
    draft: Option<Value>,
    ended: bool,
    /// The review rounds the limit counted (`Task::review_rounds`).
    count: u32,
}
impl ReviewSettlement<'_> {
    fn payload(&self, error: &str) -> serde_json::Map<String, Value> {
        serde_json::from_value(json!({"run_id":self.trace.id(), "pull_request":{"url":self.task.pull_request_url,"label":self.task.label,"title":self.task.title},"count":self.count,"error":error})).unwrap()
    }
    fn finish(&mut self, event: &str) {
        self.ended = true;
        self.trace.event(
            event,
            self.payload(if event == "review_limit.failed" {
                "ServiceError"
            } else {
                ""
            }),
        );
    }
    fn drafted(&mut self, comment_url: &str, error: &str) {
        if let Some(mut fact) = self.draft.take() {
            fact["comment_url"] = json!(comment_url);
            fact["comment_error"] = json!(error);
            self.runner
                .activity(&self.trace, "pull_request.review_limit", fact.clone());
            self.trace.event(
                "pull_request.review_limit",
                serde_json::from_value(fact).expect("review limit fact"),
            );
        }
    }
}
impl Drop for ReviewSettlement<'_> {
    fn drop(&mut self) {
        if !self.ended {
            let error = if std::thread::panicking() {
                "panic"
            } else {
                "CancelledError"
            };
            self.drafted("", error);
            self.trace.event("review_limit.failed", self.payload(error));
        }
    }
}

/// Commands run under the caller's existing trace and execution lease.
pub trait Runner: Send + Sync {
    fn run<'a>(
        &'a self,
        invocation: WorkflowInvocation,
        trace: &'a Trace,
    ) -> Pending<'a, Result<CommandReply, DispatchFailure>>;
    fn say<'a>(
        &'a self,
        text: &'a str,
        invocation: &'a WorkflowInvocation,
        trace: &'a Trace,
    ) -> Pending<'a, Option<String>>;
    fn evidence(&self, run_id: &str, kind: &str, payload: Value) -> anyhow::Result<()>;
    fn record(&self, run_id: &str) -> anyhow::Result<Option<RunRecord>>;
    /// The member's runs.
    fn records(&self) -> anyhow::Result<Vec<RunRecord>>;
    /// Record a hold no run of the member left: the review limit could not
    /// draft the pull request outside any run. `payload` is its evidence.
    fn held(&self, trace: &Trace, task: &Task, source: &str, payload: Value) -> anyhow::Result<()>;
    fn activity(&self, trace: &Trace, kind: &str, payload: Value);
    fn notify<'a>(&'a self, stop: WorkStop, trace: &'a Trace) -> Pending<'a, ()>;
    fn completed<'a>(
        &'a self,
        task: &'a Task,
        run_id: &'a str,
        trace: &'a Trace,
    ) -> Pending<'a, ()>;
}

#[derive(Clone, Debug, serde::Serialize)]
pub struct PullRequestLoad {
    pub count: usize,
    pub limit: u8,
    pub deferred: bool,
}

pub struct PullRequestQuota {
    limit: u8,
    last: std::sync::Mutex<Option<PullRequestLoad>>,
}
impl PullRequestQuota {
    pub fn new(limit: u8) -> Self {
        Self {
            limit,
            last: std::sync::Mutex::new(None),
        }
    }
    pub fn snapshot(&self) -> Option<PullRequestLoad> {
        self.last.lock().unwrap().clone()
    }
    async fn observe(&self, code: &CodeAgent) -> bool {
        let count = match code.authored_open_pull_requests().await {
            Ok(pulls) => pulls.len(),
            Err(error) => {
                *self.last.lock().unwrap() = None;
                tracing::warn!(
                    ?error,
                    "Could not count authored open PRs; deferring new ready work"
                );
                return true;
            }
        };
        let deferred = count >= usize::from(self.limit);
        *self.last.lock().unwrap() = Some(PullRequestLoad {
            count,
            limit: self.limit,
            deferred,
        });
        deferred
    }
}

pub struct Selector<'a> {
    pub diagnostics: &'a Diagnostics,
    pub person: &'a str,
    pub roster: &'a [gb_member::context::PublicMember],
    pub source: &'a str,
    pub language: &'a str,
    pub ticket: &'a TicketAgent,
    pub code: Option<&'a CodeAgent>,
    pub runner: &'a dyn Runner,
    pub quota: Option<&'a PullRequestQuota>,
}

impl Selector<'_> {
    /// Refresh selected work for the
    /// caller's execution boundary. An idle patrol opens neither a trace nor a run.
    pub async fn next(&self) -> Result<Option<(Task, WorkflowInvocation)>, ServiceError> {
        for candidate in self.candidates().await? {
            if let Some(invocation) = self.refresh(&candidate).await? {
                let task = serde_json::from_value(invocation.payload["task"].clone())
                    .map_err(|_| ServiceError::InvalidResult)?;
                return Ok(Some((task, invocation)));
            }
        }
        Ok(None)
    }
    pub async fn candidates(&self) -> Result<Vec<Task>, ServiceError> {
        if let (Some(quota), Some(code)) = (self.quota, self.code) {
            quota.observe(code).await;
        }
        let records = self.records()?;
        let history = history(self.person, &records);
        let mut candidates = Vec::new();
        if let Some(code) = self.code {
            for task in code.pull_request_candidates(&history).await? {
                if task.trigger_reason.as_deref() == Some(REVIEW_LIMIT) {
                    self.hand_over(&task).await;
                } else {
                    candidates.push(task);
                }
            }
        }
        candidates.extend(self.ticket.candidates(&history).await?);
        let completions = MentionCompletions::read(&candidates, self.person, &records);
        candidates.retain(|task| !completions.is_processed(task));
        candidates.sort_by_key(|task| !task.repair);
        Ok(candidates)
    }

    pub async fn refresh(&self, task: &Task) -> Result<Option<WorkflowInvocation>, ServiceError> {
        let records = self.records()?;
        let history = history(self.person, &records);
        let task = if task.pull_request_url.is_some() {
            self.code
                .ok_or(ServiceError::Unsupported)?
                .refresh_pull_request(task, &history)
                .await?
        } else {
            self.ticket.refresh(task, &history).await?
        };
        let Some(task) = task else { return Ok(None) };
        let completions =
            MentionCompletions::read(std::slice::from_ref(&task), self.person, &records);
        if completions.is_processed(&task) {
            return Ok(None);
        }
        if task.trigger_reason.as_deref() == Some(REVIEW_LIMIT) {
            self.hand_over(&task).await;
            return Ok(None);
        }
        if self.defer_ready(&task).await {
            return Ok(None);
        }
        let mut invocation = self.invocation(&task)?;
        if task.resumes.is_none() && task.trigger_reason.as_deref() == Some("pull_request_feedback")
        {
            let code = self.code.ok_or(ServiceError::Unsupported)?;
            let url = task
                .pull_request_url
                .as_deref()
                .ok_or(ServiceError::InvalidResult)?;
            if let Some(ticket) = crate::member::repository::author_ticket(code, self.ticket, url)
                .await
                .unwrap_or(None)
            {
                invocation.work = Some(
                    serde_json::from_value(json!({"kind":"ticket", "identity":ticket}))
                        .map_err(|_| ServiceError::InvalidResult)?,
                );
            }
        }
        Ok(Some(invocation))
    }

    /// Patrol decides on the member's runs; a record it cannot read is never
    /// taken for the absence of one.
    fn records(&self) -> Result<Vec<RunRecord>, ServiceError> {
        self.runner.records().map_err(|error| {
            tracing::warn!(?error, "Could not read the member's run records");
            ServiceError::Failed
        })
    }

    async fn defer_ready(&self, task: &Task) -> bool {
        if !task.repair
            && self.source != "manual"
            && task.trigger_reason.as_deref() == Some("ready_lane")
            && let (Some(quota), Some(code)) = (self.quota, self.code)
        {
            return quota.observe(code).await;
        }
        false
    }

    pub fn invocation(&self, task: &Task) -> Result<WorkflowInvocation, ServiceError> {
        let url = task.url.as_deref().ok_or(ServiceError::InvalidResult)?;
        let (kind, identity, awaited_id, summary) = if let Some(resumes) = &task.resumes {
            let summary = self
                .runner
                .record(&resumes.run_id)
                .ok()
                .flatten()
                .map(|r| r.safe_summary)
                .unwrap_or_default();
            (
                resumes.work_kind.as_str(),
                resumes.work_identity.as_str(),
                resumes.run_id.as_str(),
                summary,
            )
        } else {
            (
                if task.pull_request_url.is_some() {
                    if task.trigger_reason.as_deref() == Some("pull_request_feedback") {
                        "pull_request"
                    } else {
                        "pull_request_review"
                    }
                } else if task.assignee.as_deref() != Some(self.person)
                    && task.trigger_reason.as_deref() == Some("issue_mention")
                {
                    "ticket_mention"
                } else {
                    "ticket"
                },
                url,
                "",
                String::new(),
            )
        };
        serde_json::from_value(json!({"command":COMMAND,"person_id":self.person,"source":self.source,"trigger_type":"ticket",
            "work":{"kind":kind,"identity":identity},"payload":{"task":task,"ticket_url":url,
            "pull_request_url":task.pull_request_url.as_deref().unwrap_or(""),"trigger_reason":task.trigger_reason.as_deref().unwrap_or(""),
            "awaited_run_id":awaited_id,"awaited_summary":summary}})).map_err(|_|ServiceError::InvalidResult)
    }

    pub async fn run(
        &self,
        task: &Task,
        mut invocation: WorkflowInvocation,
        trace: &Trace,
        attempts: usize,
    ) -> Result<CommandReply, DispatchFailure> {
        let trace = task_trace(trace.clone(), task);
        let trace = &trace;
        invocation.run_id = trace.id().into();
        invocation
            .payload
            .insert("max_completion_attempts".into(), json!(attempts.max(1)));
        if self.defer_ready(task).await {
            return Ok(CommandReply::default());
        }
        let result = async {
            let mention = invocation
                .work
                .as_ref()
                .is_some_and(|work| work.kind == "ticket_mention");
            if !mention && task.status == "ready" && task.id.is_some() {
                self.ticket
                    .move_ticket(task, MoveLane::InProgress)
                    .await
                    .map_err(DispatchFailure::Service)?;
            }
            if task.resumes.is_some() {
                self.runner
                    .evidence(
                        trace.id(),
                        "checks_resumed",
                        json!({"target":{"kind":"pull_request","url":task.url}}),
                    )
                    .map_err(|error| DispatchFailure::Journal(format!("{error:#}")))?;
            }
            if task.trigger_reason.as_deref() == Some("pull_request_feedback")
                && let (Some(code), Some(url)) = (self.code, task.pull_request_url.as_deref())
            {
                let fact = match code.yield_pull_request_checks(url).await {
                    Ok(0) | Err(ServiceError::Unsupported) => None,
                    Ok(count) => Some((
                        "checks_yielded",
                        json!({"target":{"kind":"pull_request","url":url},"count":count}),
                    )),
                    Err(error) => Some((
                        "checks_yield_failed",
                        json!({"target":{"kind":"pull_request","url":url},"error":error.to_string()}),
                    )),
                };
                if let Some((kind, payload)) = fact {
                    let _ = self.runner.evidence(trace.id(), kind, payload);
                }
            }
            self.runner.run(invocation.clone(), trace).await
        }
        .await;
        if self
            .runner
            .record(trace.id())
            .ok()
            .flatten()
            .is_some_and(|record| {
                record
                    .attributes
                    .get("runner_lost_checkout")
                    .is_some_and(|value| value == "true")
            })
        {
            self.runner_notice(task, trace, "cli.server.member_runner_checkout_moved")
                .await;
        }
        match result {
            Ok(reply) => {
                if self.source != "manual" {
                    self.runner.completed(task, trace.id(), trace).await;
                }
                Ok(reply)
            }
            Err(DispatchFailure::Interrupted) => {
                self.runner_notice(task, trace, "cli.server.member_runner_interrupted")
                    .await;
                Err(DispatchFailure::Interrupted)
            }
            Err(error)
                if matches!(error, DispatchFailure::Cancelled) || error.deferred(self.source) =>
            {
                Err(error)
            }
            Err(error) => {
                if let Some(body) = self.settle_failure(task, &invocation, trace, &error).await {
                    Ok(CommandReply {
                        text_output: body,
                        ..CommandReply::default()
                    })
                } else {
                    Err(error)
                }
            }
        }
    }

    async fn runner_notice(&self, task: &Task, trace: &Trace, key: &str) {
        if let Some(url) = task.url.as_deref() {
            let body = crate::i18n::t(self.language, key, &[]);
            let notice = status("notice", self.person, trace.id(), url, "", "");
            let _ = self.comment(task, &body, &notice).await;
        }
    }

    async fn comment(
        &self,
        task: &Task,
        body: &str,
        status: &WorkflowStatus,
    ) -> Result<String, ServiceError> {
        let url = task.url.as_deref().ok_or(ServiceError::InvalidResult)?;
        let written = if task.pull_request_url.is_some() {
            self.code
                .ok_or(ServiceError::Unsupported)?
                .comment(url, body, Some(status))
                .await?
        } else {
            self.ticket.comment(url, body, Some(status)).await?
        };
        Ok(written.view.url)
    }

    async fn settle_failure(
        &self,
        task: &Task,
        invocation: &WorkflowInvocation,
        trace: &Trace,
        error: &DispatchFailure,
    ) -> Option<String> {
        let details = match error {
            DispatchFailure::Guest(failure) => failure.cli_agent_result.as_ref(),
            _ => None,
        };
        let category = details
            .and_then(|v| v.get("error_category"))
            .and_then(Value::as_str)
            .unwrap_or("");
        let limited = category == "rate_limited";
        let text = |key: &str| {
            details
                .and_then(|v| v.get("error_details"))
                .and_then(|v| v.get(key))
                .and_then(Value::as_str)
                .unwrap_or("")
        };
        let retry_at = text("retry_after_at");
        let retry_text = text("retry_after_text");
        let body = if let DispatchFailure::RunnerCapacity(reason) = error {
            reason.render(self.language)
        } else if limited {
            rate_limit_notice(self.language, retry_at, retry_text, false)
        } else {
            let text = crate::i18n::t(
                self.language,
                if category == "timeout" {
                    "drivers.task_scheduler.turn_timeout"
                } else {
                    "drivers.task_scheduler.task_error"
                },
                &[("hours", "3")],
            );
            self.runner
                .say(&text, invocation, trace)
                .await
                .filter(|s| !s.is_empty())
                .unwrap_or(text)
        };
        let status = status(
            if limited { "rate_limited" } else { "failed" },
            self.person,
            trace.id(),
            task.url.as_deref().unwrap_or(""),
            retry_at,
            retry_text,
        );
        // The hold is the run's record whether or not the notice could be
        // posted; only a posted notice gives it a comment to link.
        let comment = self.comment(task, &body, &status).await;
        let url = comment.as_deref().unwrap_or_default();
        if let Err(error) = self
            .runner
            .evidence(trace.id(), HELD, held(task, &status, url))
        {
            tracing::warn!("cannot record the failed run's hold: {error:#}");
        }
        if comment.is_ok() && !limited && !task.repair && self.source != "manual" {
            self.runner
                .notify(WorkStop::of(task, "failed", trace.id(), url), trace)
                .await;
        }
        if limited {
            let trace = rate_limit_attributes(retry_at, retry_text)
                .into_iter()
                .fold(trace.clone(), |trace, (key, value)| {
                    trace.attribute(&key, value)
                });
            self.runner.activity(&trace,"workflow.rate_limited",json!({"category":"rate_limited","retry_after_at":retry_at,"retry_after_text":retry_text,"run_id":trace.id(),"subject_id":task.url,"source_event_id":""}));
            trace.event("workflow.rate_limited", serde_json::from_value(json!({"category":"rate_limited","retry_after_at":retry_at,"retry_after_text":retry_text,"run_id":trace.id(),"subject_id":task.url,"source_event_id":""})).unwrap());
        }
        limited.then_some(body)
    }

    async fn hand_over(&self, task: &Task) {
        let trace = task_trace(
            Trace::open(self.diagnostics, "review_limit")
                .person(self.person)
                .command("pull_request_review_limit"),
            task,
        );
        let (Some(url), Some(code)) = (&task.pull_request_url, self.code) else {
            return;
        };
        let mut settlement = ReviewSettlement {
            trace: trace.clone(),
            task,
            runner: self.runner,
            draft: None,
            ended: false,
            count: task.review_rounds.unwrap_or_default(),
        };
        trace.event("review_limit.started", settlement.payload(""));
        let (reason, key) = match code.convert_pull_request_to_draft(url).await {
            Ok(false) => {
                settlement.finish("review_limit.finished");
                return;
            }
            Err(error) if error.is_unavailable() => {
                settlement.finish("review_limit.deferred");
                return;
            }
            Err(_) => (
                "failed",
                "integrations.pull_request_patrol.review_limit_draft_failed",
            ),
            Ok(true) => (
                "review_limit",
                "integrations.pull_request_patrol.review_limit_reached",
            ),
        };
        let count = settlement.count;
        if reason == "review_limit" {
            settlement.draft = Some(
                json!({"run_id":trace.id(),"reason":"review_limit","action":"draft","count":count,
            "pull_request":{"url":url,"label":task.label,"title":task.title},"error":""}),
            );
        }
        let body = crate::i18n::t(self.language, key, &[("count", &count.to_string())]);
        let notice = status(reason, self.person, trace.id(), url, "", "");
        let comment = code.comment(url, &body, Some(&notice)).await;
        let comment_failed = comment.is_err();
        let comment_url = comment.map(|c| c.view.url).unwrap_or_default();
        if reason == "failed"
            && let Err(error) =
                self.runner
                    .held(&trace, task, self.source, held(task, &notice, &comment_url))
        {
            tracing::warn!("cannot record the review limit's hold: {error:#}");
        }
        if reason == "review_limit" {
            settlement.drafted(
                &comment_url,
                if comment_failed { "ServiceError" } else { "" },
            );
        }
        self.runner
            .notify(WorkStop::of(task, reason, trace.id(), &comment_url), &trace)
            .await;
        settlement.finish(if reason == "failed" {
            "review_limit.failed"
        } else {
            "review_limit.finished"
        });
    }
}

/// The latest completed mention run per ticket for one member.
pub(crate) struct MentionCompletions(BTreeMap<String, DateTime<Utc>>);

impl MentionCompletions {
    pub(crate) fn read(tasks: &[Task], person: &str, records: &[RunRecord]) -> Self {
        let mut latest = BTreeMap::new();
        if !tasks.iter().any(|task| task.mention_at.is_some()) {
            return Self(latest);
        }
        for record in records {
            if record.member_id == person
                && record.work_kind == "ticket_mention"
                && record.result.is_some()
                && let Some(url) = record
                    .work_identity
                    .as_ref()
                    .and_then(|identity| identity.get("ticket_url"))
                && let Some(started_at) = parse_timestamp(&record.started_at)
            {
                let previous = latest.entry(url.clone()).or_insert(started_at);
                *previous = started_at.max(*previous);
            }
        }
        Self(latest)
    }

    pub(crate) fn is_processed(&self, task: &Task) -> bool {
        task.mention_at
            .zip(task.url.as_deref())
            .is_some_and(|(mentioned_at, url)| {
                self.0
                    .get(url)
                    .is_some_and(|started_at| *started_at >= mentioned_at)
            })
    }
}

/// The evidence of a failure or rate limit that holds the ticket or pull
/// request until someone else speaks or the limit is over.
pub const HELD: &str = "work_held";

/// `comment_url` is the notice's, empty when it could not be posted.
fn held(task: &Task, status: &WorkflowStatus, comment_url: &str) -> Value {
    let mut held = json!({"target":{"kind":if task.pull_request_url.is_some() {"pull_request"} else {"ticket"},
        "url":task.url},"status":status.payload()});
    if !comment_url.is_empty() {
        held["url"] = json!(comment_url);
    }
    held
}

/// What the member's run records say about each ticket and pull request:
/// the results, `ticket_work` outcomes, `checks_awaited` waits and holds.
pub fn history(person: &str, records: &[RunRecord]) -> RunHistory {
    let status = |payload: &Value| WorkflowStatus::from_payload(payload);
    RunHistory::new(
        records
            .iter()
            .filter(|record| record.member_id == person)
            .map(|record| RecordedRun {
                run_id: record.run_id.clone(),
                url: record
                    .work_identity
                    .as_ref()
                    .and_then(|identity| identity.get("ticket_url"))
                    .cloned()
                    .unwrap_or_default(),
                started_at: parse_timestamp(&record.started_at),
                completed: record.result.is_some(),
                states: record
                    .provider_evidence
                    .iter()
                    .filter_map(|item| {
                        let payload = &item["payload"];
                        let (url, state) = match item["type"].as_str()? {
                            "ticket_work" => (
                                &payload["status"]["work_identity"],
                                status(&payload["status"]),
                            ),
                            "checks_awaited" => {
                                (&payload["target"]["url"], status(&payload["meta"]))
                            }
                            HELD => (&payload["target"]["url"], status(&payload["status"])),
                            _ => return None,
                        };
                        Some((url.as_str()?.to_owned(), state?))
                    })
                    .collect(),
            })
            .collect(),
    )
}

pub fn task_attributes(task: &Task) -> serde_json::Map<String, Value> {
    [
        ("target.provider", task.provider.as_str()),
        ("target.label", task.label.as_str()),
        (
            "target.kind",
            if task.pull_request_url.is_some() {
                "pull_request"
            } else {
                "ticket"
            },
        ),
        ("target.title", task.title.as_str()),
        ("target.url", task.url.as_deref().unwrap_or("")),
    ]
    .into_iter()
    .map(|(key, value)| (key.into(), json!(value)))
    .collect()
}
pub fn task_trace(mut trace: Trace, task: &Task) -> Trace {
    for (key, value) in task_attributes(task) {
        trace = trace.attribute(&key, value);
    }
    trace
}

fn status(
    reason: &str,
    person: &str,
    run: &str,
    url: &str,
    retry_at: &str,
    retry_text: &str,
) -> WorkflowStatus {
    serde_json::from_value(json!({"reason":reason,"person_id":person,"run_id":run,"subject":url,"retry_after_at":retry_at,"retry_after_text":retry_text})).expect("known status")
}

pub fn rate_limit_notice(language: &str, retry_at: &str, retry_text: &str, chat: bool) -> String {
    rate_limit_notice_display(language, retry_at, retry_text, chat, |time| {
        time.with_timezone(&chrono::Local)
            .format("%Y-%m-%d %H:%M:%S%:z")
            .to_string()
    })
}
fn rate_limit_notice_display(
    language: &str,
    retry_at: &str,
    retry_text: &str,
    chat: bool,
    display: impl FnOnce(chrono::DateTime<chrono::FixedOffset>) -> String,
) -> String {
    let reset = chrono::DateTime::parse_from_rfc3339(retry_at.trim())
        .ok()
        .map(display);
    let suffix = if reset.is_some() {
        "_with_reset"
    } else if !retry_text.is_empty() {
        "_with_hint"
    } else {
        ""
    };
    let guidance = crate::i18n::t(
        language,
        &format!(
            "commands.workflows.common.{}",
            if chat {
                "rate_limited_retry_chat"
            } else if reset.is_some() {
                "rate_limited_retry_at"
            } else {
                "rate_limited_retry_ticket"
            }
        ),
        &[],
    );
    crate::i18n::t(
        language,
        &format!("commands.workflows.common.rate_limited_escalation{suffix}"),
        &[
            ("retry_after", reset.as_deref().unwrap_or(retry_text)),
            ("retry_guidance", &guidance),
        ],
    )
}

pub fn max_attempts(raw: &str) -> usize {
    raw.trim()
        .parse::<i64>()
        .map(|n| n.max(1) as usize)
        .unwrap_or(5)
}

#[cfg(test)]
mod tests;

fn rate_limit_attributes(at: &str, hint: &str) -> serde_json::Map<String, Value> {
    crate::member::events::rate_limited("", "", "", at, hint)["attributes"]
        .as_object()
        .unwrap()
        .clone()
}
