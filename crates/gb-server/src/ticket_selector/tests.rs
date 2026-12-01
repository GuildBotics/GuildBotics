use super::*;

// Each generated test owns its service and runtime state; nextest can schedule
// independent contracts separately instead of timing their whole product.
macro_rules! async_cases {
    ($module:ident, $helper:ident; $($case:ident($($arg:expr),*);)*) => {
        mod $module {
            $(#[tokio::test]
            async fn $case() { super::$helper($($arg),*).await; })*
        }
    };
}

#[test]
fn every_rate_limit_reset_hint_and_retry_guidance_renders_in_both_languages() {
    let tokyo = chrono::FixedOffset::east_opt(9 * 3600).unwrap();
    for language in ["en", "ja"] {
        for chat in [false, true] {
            for (at, hint, suffix, display) in [
                (
                    "2026-10-03T15:30:12+09:00",
                    "Resets in 25h57m34s",
                    "_with_reset",
                    "2026-10-03 15:30:12+09:00",
                ),
                (
                    "2026-10-03T06:30:12Z",
                    "",
                    "_with_reset",
                    "2026-10-03 15:30:12+09:00",
                ),
                (
                    "2026-07-04T02:44:00Z",
                    "11:44 AM",
                    "_with_reset",
                    "2026-07-04 11:44:00+09:00",
                ),
                (
                    "",
                    "Resets in 25h57m34s",
                    "_with_hint",
                    "Resets in 25h57m34s",
                ),
                ("", "", "", ""),
                ("invalid", "Resets in 1h", "_with_hint", "Resets in 1h"),
                ("invalid", "", "", ""),
                (
                    "2026-10-03T06:30:12",
                    "Resets in 1h",
                    "_with_hint",
                    "Resets in 1h",
                ),
                ("2026-10-03T06:30:12", "", "", ""),
            ] {
                let guidance = if chat {
                    "rate_limited_retry_chat"
                } else if suffix == "_with_reset" {
                    "rate_limited_retry_at"
                } else {
                    "rate_limited_retry_ticket"
                };
                let guidance = crate::i18n::t(
                    language,
                    &format!("commands.workflows.common.{guidance}"),
                    &[],
                );
                let expected = crate::i18n::t(
                    language,
                    &format!("commands.workflows.common.rate_limited_escalation{suffix}"),
                    &[("retry_after", display), ("retry_guidance", &guidance)],
                );
                let notice = rate_limit_notice_display(language, at, hint, chat, |time| {
                    time.with_timezone(&tokyo)
                        .format("%Y-%m-%d %H:%M:%S%:z")
                        .to_string()
                });
                assert_eq!(notice, expected);
                assert!(!notice.starts_with("commands."));
                assert!(notice.contains(&guidance));
                if suffix == "_with_reset" && !hint.is_empty() {
                    assert!(!notice.contains(hint));
                }
                if suffix != "_with_reset" {
                    assert!(notice.contains(if language == "ja" {
                        "復帰時刻は不明です"
                    } else {
                        "reset time is unknown"
                    }));
                }
            }
        }
    }
}
#[tokio::test]
async fn rate_limit_envelopes_accept_direct_and_exhausted_cli_errors_but_not_other_categories() {
    let mut f = Fixture::new().await;
    for wrapped in [false, true] {
        for category in ["rate_limited", "timeout", "unknown"] {
            let task = f.task().await;
            let mut failure = guest(category);
            if wrapped && let DispatchFailure::Guest(error) = &mut failure {
                error.type_ = "CompletionRetryExhausted".into();
            }
            *f.runner.failure.lock().unwrap() = Some(failure);
            let selector = f.selector("routine");
            let trace = f.trace("routine");
            let result = selector
                .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
                .await;
            let limited = category == "rate_limited";
            assert_eq!(result.is_ok(), limited);
            assert_eq!(
                f.runner.activity.lock().unwrap().len(),
                usize::from(limited)
            );
            assert_eq!(f.runner.stops.lock().unwrap().len(), usize::from(!limited));
            f.remove_ticket(task.url.as_deref().unwrap()).await;
            f = f.reset_case();
        }
    }
}

#[tokio::test]
async fn default_and_clamped_budgets_reach_the_turn_without_moving_in_progress_work() {
    let mut f = Fixture::new().await;
    for (raw, expected) in [("", 5), ("0", 1), ("x", 5), ("-10", 1), (" 7 ", 7)] {
        let mut task = f.task().await;
        task.status = "in_progress".into();
        f.ticket.faults.fail("move_ticket", ServiceError::Failed);
        let selector = f.selector("routine");
        let trace = f.trace("routine");
        selector
            .run(
                &task,
                selector.invocation(&task).unwrap(),
                &trace,
                max_attempts(raw),
            )
            .await
            .unwrap();
        let calls = f.runner.calls.lock().unwrap().clone();
        assert_eq!(calls.len(), 1);
        assert_eq!(calls[0].run_id, trace.id());
        assert_eq!(calls[0].payload["max_completion_attempts"], expected);
        let stored = f.stored_ticket(ticket_key(&task)).await;
        assert_eq!(stored["lane"], "ready");
        assert!(
            f.ticket
                .faults
                .calls()
                .iter()
                .all(|(operation, _)| *operation != "move_ticket")
        );
        f.remove_ticket(task.url.as_deref().unwrap()).await;
        f = f.reset_case();
    }
}

async_cases! { listing_limited_pulls_uses_distinct_traces_and_refresh_limit_still_runs_the_next_ticket_cases, listing_limited_pulls_uses_distinct_traces_and_refresh_limit_still_runs_the_next_ticket;
    manual_listing("manual", false);
    manual_refresh("manual", true);
    scheduled_listing("scheduled", false);
    scheduled_refresh("scheduled", true);
    routine_listing("routine", false);
    routine_refresh("routine", true);
}

async fn listing_limited_pulls_uses_distinct_traces_and_refresh_limit_still_runs_the_next_ticket(
    source: &str,
    at_refresh: bool,
) {
    let f = Fixture::new().await;
    let ticket = f.task().await;
    for branch in ["one", "two"] {
        f.reviewed_pull(branch).await;
    }
    let selector = f.selector(source);
    let (selected, invocation) = if at_refresh {
        // Listed for review, both reach the limit before their refresh.
        let candidates = selector.candidates().await.unwrap();
        assert_eq!(
            candidates
                .iter()
                .filter(|t| t.trigger_reason.as_deref() == Some("pull_request_review"))
                .count(),
            2
        );
        assert!(f.runner.activity.lock().unwrap().is_empty());
        for branch in ["one", "two"] {
            f.push(branch);
        }
        let mut selected = None;
        for candidate in candidates {
            if let Some(invocation) = selector.refresh(&candidate).await.unwrap() {
                selected = Some((candidate, invocation));
                break;
            }
        }
        selected.unwrap()
    } else {
        for branch in ["one", "two"] {
            f.push(branch);
        }
        selector.next().await.unwrap().unwrap()
    };
    assert_eq!(selected.url, ticket.url);
    let outer = f.trace(source);
    selector
        .run(&selected, invocation, &outer, 5)
        .await
        .unwrap();
    let activity = f.runner.activity.lock().unwrap().clone();
    assert_eq!(activity.len(), 2);
    assert_ne!(activity[0]["trace_id"], activity[1]["trace_id"]);
    assert!(
        activity
            .iter()
            .all(|e| e["trace_id"] != outer.id() && e["type"] == "pull_request.review_limit")
    );
    assert_eq!(f.runner.stops.lock().unwrap().len(), 2);
    let calls = f.runner.calls.lock().unwrap().clone();
    assert_eq!(calls.len(), 1);
    assert_eq!(
        calls[0].payload["ticket_url"],
        ticket.url.as_deref().unwrap()
    );
    for number in [1, 2] {
        let stored = f.stored_pull(number).await;
        assert_eq!(stored["draft"], true);
        assert_eq!(stored["comments"].as_array().unwrap().len(), 2);
    }
    assert!(
        gb_observability::runs::RunStore::open(f.root.path())
            .records()
            .unwrap()
            .is_empty()
    );
}
#[tokio::test]
async fn concurrent_reviewers_and_a_prior_human_draft_never_announce_a_second_conversion() {
    let mut f = Fixture::new().await;
    let mut next_pull = 0;
    for drafted_by_human in [false, true] {
        next_pull += 1;
        let mut pull = f.pull_branch(&format!("case-{next_pull}"), false).await;
        pull.trigger_reason = Some(REVIEW_LIMIT.into());
        if drafted_by_human {
            assert!(
                f.code
                    .convert_pull_request_to_draft(pull.url.as_deref().unwrap())
                    .await
                    .unwrap()
            );
        }
        let first = f.selector("routine");
        let mut second = f.selector("routine");
        second.person = "yuki";
        tokio::join!(first.hand_over(&pull), second.hand_over(&pull));
        assert_eq!(
            f.runner.activity.lock().unwrap().len(),
            usize::from(!drafted_by_human)
        );
        assert_eq!(
            f.runner.stops.lock().unwrap().len(),
            usize::from(!drafted_by_human)
        );
        let stored = f.stored_pull(pull_number(&pull)).await;
        assert_eq!(stored["draft"], true);
        assert_eq!(
            stored["comments"].as_array().unwrap().len(),
            if drafted_by_human { 1 } else { 2 }
        );
        f.close_pull(&pull).await;
        f = f.reset_case();
    }
}

#[tokio::test]
async fn move_errors_preserve_the_ready_lane_and_only_unavailable_autonomous_work_defers() {
    let mut f = Fixture::new().await;
    for source in ["manual", "scheduled", "routine"] {
        for error in [
            ServiceError::Failed,
            ServiceError::NotFound,
            ServiceError::Unsupported,
            ServiceError::Unavailable,
        ] {
            let task = f.task().await;
            f.ticket.faults.fail("move_ticket", error.clone());
            let selector = f.selector(source);
            let trace = f.trace(source);
            assert!(
                matches!(selector.run(&task,selector.invocation(&task).unwrap(),&trace,5).await,Err(DispatchFailure::Service(e)) if e==error)
            );
            assert!(f.runner.calls.lock().unwrap().is_empty());
            let stored = f.stored_ticket(ticket_key(&task)).await;
            assert_eq!(stored["lane"], "ready");
            let deferred = source != "manual" && error.is_unavailable();
            let comments = f.comments(&task).await;
            assert_eq!(comments.len(), usize::from(!deferred));
            if !deferred {
                assert_eq!(stored["comments"][0]["meta"]["reason"], "failed");
            }
            assert_eq!(
                f.runner.stops.lock().unwrap().len(),
                usize::from(!deferred && source != "manual")
            );
            f.remove_ticket(task.url.as_deref().unwrap()).await;
            f = f.reset_case();
        }
    }
}
#[tokio::test]
async fn failed_comment_delivery_keeps_rate_limit_evidence_and_an_unaddressed_failure_still_notifies()
 {
    let mut f = Fixture::new().await;
    for fail_post in [false, true] {
        for limited in [false, true] {
            let task = f.task().await;
            if fail_post {
                f.ticket.faults.fail("comment", ServiceError::Failed);
            }
            let selector = f.selector("routine");
            *f.runner.failure.lock().unwrap() =
                Some(guest(if limited { "rate_limited" } else { "unknown" }));
            let trace = f.trace("routine");
            let result = selector
                .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
                .await;
            assert_eq!(result.is_ok(), limited);
            let comments = f.comments(&task).await;
            assert_eq!(comments.len(), usize::from(!fail_post));
            assert_eq!(
                f.runner.activity.lock().unwrap().len(),
                usize::from(limited)
            );
            let stops = f.runner.stops.lock().unwrap().clone();
            assert_eq!(stops.len(), usize::from(!fail_post && !limited));
            if let Some(stop) = stops.first() {
                assert_eq!(stop.url, task.url.as_deref().unwrap());
                assert_eq!(stop.comment_url, comments[0]["url"].as_str().unwrap());
            }
            f.remove_ticket(task.url.as_deref().unwrap()).await;
            f = f.reset_case();
        }
    }
}
#[test]
fn task_trace_attributes_distinguish_ticket_and_pull_request_without_changing_the_work_kind() {
    for pull in [false, true] {
        let task = Task {
            title: "T".into(),
            url: Some("url".into()),
            pull_request_url: pull.then(|| "url".into()),
            ..Default::default()
        };
        assert_eq!(task_attributes(&task),serde_json::from_value(json!({"target.provider":"","target.label":"","target.kind":if pull {"pull_request"} else {"ticket"},"target.title":"T","target.url":"url"})).unwrap());
    }
}

use branvil::agent::port::*;
use std::sync::{Arc, Mutex};

#[derive(Default)]
struct FakeRunner {
    calls: Arc<Mutex<Vec<WorkflowInvocation>>>,
    fail_evidence: bool,
    failure: Mutex<Option<DispatchFailure>>,
    records: Mutex<Vec<RunRecord>>,
    evidence: Mutex<Vec<Value>>,
    stops: Mutex<Vec<WorkStop>>,
    said: Mutex<Vec<String>>,
    completed: Mutex<usize>,
    voice: Mutex<Option<String>>,
    activity: Mutex<Vec<Value>>,
    /// The code agent's operations called so far, as each turn began.
    observed: Option<Arc<branvil::agent::Faults>>,
    seen: Mutex<Vec<Vec<(&'static str, String)>>>,
}
impl Runner for FakeRunner {
    fn run<'a>(
        &'a self,
        invocation: WorkflowInvocation,
        _: &'a Trace,
    ) -> Pending<'a, Result<CommandReply, DispatchFailure>> {
        Box::pin(async move {
            if let Some(faults) = &self.observed {
                self.seen.lock().unwrap().push(faults.calls());
            }
            // The execution boundary records the run's start before its turn.
            let mut records = self.records.lock().unwrap();
            if !records.iter().any(|r| r.run_id == invocation.run_id) {
                records.push(
                    serde_json::from_value(json!({"run_id":invocation.run_id,"work_kind":"ticket",
                        "work_identity":{"ticket_url":invocation.payload["ticket_url"]},
                        "execution_mode":"autonomous","member_id":"aiko","device_id":"device",
                        "started_at":chrono::Utc::now().to_rfc3339()}))
                    .unwrap(),
                );
            }
            drop(records);
            self.calls.lock().unwrap().push(invocation);
            match self.failure.lock().unwrap().take() {
                Some(error) => Err(error),
                None => Ok(CommandReply::default()),
            }
        })
    }
    fn say<'a>(
        &'a self,
        text: &'a str,
        _: &'a WorkflowInvocation,
        _: &'a Trace,
    ) -> Pending<'a, Option<String>> {
        Box::pin(async move {
            self.said.lock().unwrap().push(text.into());
            self.voice.lock().unwrap().clone()
        })
    }
    fn evidence(&self, id: &str, kind: &str, payload: Value) -> anyhow::Result<()> {
        let item = json!({"type":kind,"payload":payload});
        if let Some(record) = self
            .records
            .lock()
            .unwrap()
            .iter_mut()
            .find(|r| r.run_id == id)
        {
            record.provider_evidence.push(item.clone());
        }
        self.evidence.lock().unwrap().push(item);
        if self.fail_evidence && kind.starts_with("checks_yield") {
            anyhow::bail!("journal unavailable");
        }
        Ok(())
    }
    fn record(&self, id: &str) -> anyhow::Result<Option<RunRecord>> {
        Ok(self
            .records
            .lock()
            .unwrap()
            .iter()
            .find(|r| r.run_id == id)
            .cloned())
    }
    fn records(&self) -> anyhow::Result<Vec<RunRecord>> {
        Ok(self.records.lock().unwrap().clone())
    }
    fn held(&self, trace: &Trace, task: &Task, source: &str, payload: Value) -> anyhow::Result<()> {
        self.records.lock().unwrap().push(
            serde_json::from_value(json!({"run_id":trace.id(),"work_kind":REVIEW_LIMIT,
                "work_identity":{"ticket_url":task.url},"execution_mode":"autonomous",
                "member_id":"aiko","device_id":"device","source":source,
                "started_at":chrono::Utc::now().to_rfc3339(),"status":"failed",
                "provider_evidence":[{"type":HELD,"payload":payload}]}))
            .unwrap(),
        );
        Ok(())
    }
    fn activity(&self, trace: &Trace, kind: &str, payload: Value) {
        self.activity
            .lock()
            .unwrap()
            .push(json!({"trace_id":trace.id(),"type":kind,"payload":payload}));
    }
    fn notify<'a>(&'a self, stop: WorkStop, _: &'a Trace) -> Pending<'a, ()> {
        Box::pin(async move {
            self.stops.lock().unwrap().push(stop);
        })
    }
    fn completed<'a>(&'a self, _: &'a Task, _: &'a str, _: &'a Trace) -> Pending<'a, ()> {
        Box::pin(async move {
            *self.completed.lock().unwrap() += 1;
        })
    }
}
struct Fixture {
    root: tempfile::TempDir,
    embedded: branvil::test_support::Fixture,
    ticket: Arc<TicketAgent>,
    code: Arc<CodeAgent>,
    runner: FakeRunner,
    diagnostics: Diagnostics,
}
impl Fixture {
    async fn new() -> Self {
        let root = tempfile::tempdir().unwrap();
        let embedded = branvil::test_support::Fixture::new("owner").await;
        embedded.workspace("acme").await;
        embedded.repository("acme/repo").await;
        embedded.member("yuki").await;
        embedded.member("aiko").await;
        Self::with(root, embedded)
    }

    fn with(root: tempfile::TempDir, embedded: branvil::test_support::Fixture) -> Self {
        let ticket = Arc::new(TicketAgent::new(
            embedded.data(),
            "acme".into(),
            "aiko".into(),
            "Aiko".into(),
        ));
        let code = Arc::new(CodeAgent::new(
            embedded.data(),
            "acme".into(),
            "aiko".into(),
            "Aiko".into(),
        ));
        let diagnostics = Diagnostics::open(root.path());
        let runner = FakeRunner {
            observed: Some(code.faults.clone()),
            ..Default::default()
        };
        Self {
            root,
            embedded,
            ticket,
            code,
            runner,
            diagnostics,
        }
    }
    fn reset_case(self) -> Self {
        Self::with(tempfile::tempdir().unwrap(), self.embedded)
    }

    async fn remove_ticket(&self, url: &str) {
        self.embedded
            .owner
            .tickets_delete_ticket("acme/repo", item_key(url))
            .await
            .unwrap();
    }

    async fn close_pull(&self, pull: &Task) {
        self.embedded
            .owner
            .pulls_set_open("acme/repo", pull_number(pull), false)
            .await
            .unwrap();
    }

    fn selector<'a>(&'a self, source: &'a str) -> Selector<'a> {
        Selector {
            roster: &[],
            person: "aiko",
            source,
            language: "en",
            ticket: self.ticket.as_ref(),
            code: Some(self.code.as_ref()),
            runner: &self.runner,
            quota: None,
            diagnostics: &self.diagnostics,
        }
    }
    async fn task(&self) -> Task {
        let created = self
            .ticket
            .create_ticket(CreateTicket {
                tracker: "acme/repo".into(),
                title: "Fix login".into(),
                body: String::new(),
                labels: vec![],
                interactive: false,
                assignee: Some(ActorName("aiko".into())),
                lane: Some(CreateLane::Ready),
                parent: None,
                blocked_by: vec![],
            })
            .await
            .unwrap();
        self.ticket
            .candidates(&RunHistory::default())
            .await
            .unwrap()
            .into_iter()
            .find(|task| task.url.as_deref() == Some(created.view.url.as_str()))
            .unwrap()
    }
    fn trace(&self, source: &str) -> Trace {
        Trace::open(&self.diagnostics, source).person("aiko")
    }
    async fn comments(&self, task: &Task) -> Vec<Value> {
        serde_json::to_value(
            self.ticket
                .read(
                    Resource::TicketComments,
                    task.url.as_deref().unwrap(),
                    None,
                    "",
                )
                .await
                .unwrap(),
        )
        .unwrap()["items"]
            .as_array()
            .unwrap()
            .clone()
    }

    async fn pull(&self) -> Task {
        self.pull_branch("feature", false).await
    }
    async fn pull_branch(&self, branch: &str, with_check: bool) -> Task {
        let base = self.base();
        let head = self.embedded.commit(
            "acme/repo",
            branch,
            Some(&base),
            &format!("{branch}.txt"),
            branch,
        );
        if with_check {
            self.embedded
                .commit_check_pipeline("acme/repo", branch, Some(&head));
        }
        let pull = self
            .code
            .create_pull_request(CreatePullRequest {
                repository: "acme/repo".into(),
                head: branch.into(),
                base: "main".into(),
                title: "Fix login".into(),
                body: String::new(),
                draft: false,
                tickets: vec![],
            })
            .await
            .unwrap();
        let number = pull
            .written
            .target
            .url
            .rsplit('/')
            .next()
            .unwrap()
            .parse()
            .unwrap();
        self.embedded
            .owner
            .pulls_add_comment(
                "acme/repo",
                number,
                branvil::test_support::input(json!({"body":"Please fix"})),
            )
            .await
            .unwrap();
        self.code
            .pull_request_candidates(&RunHistory::default())
            .await
            .unwrap()
            .into_iter()
            .find(|task| task.url.as_deref() == Some(&pull.written.target.url))
            .unwrap()
    }
    fn base(&self) -> String {
        let base = self.embedded.git(
            "acme/repo",
            &["for-each-ref", "--format=%(objectname)", "refs/heads/main"],
        );
        if base.is_empty() {
            self.embedded
                .commit("acme/repo", "main", None, "README.md", "base")
        } else {
            base
        }
    }
    fn head(&self, branch: &str) -> String {
        self.embedded
            .git("acme/repo", &["rev-parse", &format!("refs/heads/{branch}")])
    }
    /// A new head on `branch`, as its author pushes again.
    fn push(&self, branch: &str) -> String {
        let head = self.head(branch);
        self.embedded.commit(
            "acme/repo",
            branch,
            Some(&head),
            &format!("{branch}.txt"),
            &format!("{branch} after {head}"),
        )
    }
    /// A PR by yuki whose three heads aiko reviewed, followed by the owner's
    /// comment: aiko reviews it again until yuki pushes a fourth head, which
    /// reaches aiko's review limit.
    async fn reviewed_pull(&self, branch: &str) {
        let yuki = CodeAgent::new(
            self.embedded.data(),
            "acme".into(),
            "yuki".into(),
            "yuki".into(),
        );
        let base = self.base();
        self.embedded.commit(
            "acme/repo",
            branch,
            Some(&base),
            &format!("{branch}.txt"),
            branch,
        );
        let url = yuki
            .create_pull_request(CreatePullRequest {
                repository: "acme/repo".into(),
                head: branch.into(),
                base: "main".into(),
                title: "Fix login".into(),
                body: String::new(),
                draft: false,
                tickets: vec![],
            })
            .await
            .unwrap()
            .written
            .target
            .url;
        for round in 0..3 {
            let head = if round == 0 {
                self.head(branch)
            } else {
                self.push(branch)
            };
            self.code
                .review(&url, "Please fix", ReviewVerdict::RequestChanges, &head)
                .await
                .unwrap();
        }
        self.embedded
            .owner
            .pulls_add_comment(
                "acme/repo",
                url.rsplit('/').next().unwrap().parse().unwrap(),
                branvil::test_support::input(json!({"body":"Please fix"})),
            )
            .await
            .unwrap();
    }
    /// A check of the PR's head that a runner has started, while the owner's
    /// requested changes defer its run, so its author can yield it.
    async fn running_check_branch(&self, url: &str, branch: &str) {
        let owner = &self.embedded.owner;
        let number: u64 = url.rsplit('/').next().unwrap().parse().unwrap();
        let runner = format!("runner{number}");
        let head = self.head(branch);
        owner
            .members_create(branvil::test_support::input(
                json!({"name":runner,"kind":"runner"}),
            ))
            .await
            .unwrap();
        let token = owner
            .members_issue_token(
                runner,
                branvil::test_support::input(json!({"label":"fixture"})),
            )
            .await
            .unwrap()
            .token;
        self.embedded.check("acme/repo", branch, &head, None).await;
        let claim: Value = reqwest::Client::builder()
            .no_proxy()
            .timeout(std::time::Duration::from_secs(10))
            .build()
            .unwrap()
            .post(format!(
                "{}/api/v1/runner/claim",
                self.embedded.data().base_url()
            ))
            .bearer_auth(token)
            .json(&json!({"executor":"microsandbox","executor_state":"ready","version":gb_base::BUILD_VERSION,"max_jobs":1,"running_jobs":0,"accept":true,"architecture":"arm64", "images":[{"reference":"docker.io/library/alpine:3.22","architecture":"arm64","digest":format!("sha256:{}","a".repeat(64))}]}))
            .send()
            .await
            .unwrap()
            .error_for_status()
            .unwrap()
            .json()
            .await
            .unwrap();
        assert_eq!(claim["sha"], head);
        let revision = owner.repos_get("acme/repo").await.unwrap().revision;
        owner
            .repos_update(
                "acme/repo",
                branvil::test_support::input(json!({"revision":revision,"required_approvals":1})),
            )
            .await
            .unwrap();
        owner
            .pulls_review(
                "acme/repo",
                number,
                branvil::test_support::input(
                    json!({"verdict":"request_changes","commit":head,"body":"Fix before landing"}),
                ),
            )
            .await
            .unwrap();
    }

    async fn stored_ticket(&self, key: &str) -> Value {
        let mut value = serde_json::to_value(
            self.embedded
                .owner
                .tickets_get_ticket("acme/repo", key)
                .await
                .unwrap(),
        )
        .unwrap();
        value["assignees"] = value["assignee"]["name"]
            .as_str()
            .map(|s| json!([s]))
            .unwrap_or(json!([]));
        let page = self
            .embedded
            .owner
            .page("fixture-ticket-comments".into(), None, None)
            .unwrap();
        value["comments"] = serde_json::to_value(
            self.embedded
                .owner
                .tickets_list_comments("acme/repo", key, page)
                .await
                .unwrap()
                .items,
        )
        .unwrap();
        value
    }
    async fn stored_pull(&self, number: u64) -> Value {
        let mut value = serde_json::to_value(
            self.embedded
                .owner
                .pulls_get("acme/repo", number)
                .await
                .unwrap(),
        )
        .unwrap();
        let page = self
            .embedded
            .owner
            .page("fixture-pull-comments".into(), None, None)
            .unwrap();
        value["comments"] = serde_json::to_value(
            self.embedded
                .owner
                .pulls_list_comments("acme/repo", number, page)
                .await
                .unwrap()
                .items,
        )
        .unwrap();
        value
    }
    fn record(&self, id: &str, evidence: Vec<Value>, summary: &str) {
        self.runner.records.lock().unwrap().push(serde_json::from_value(json!({"run_id":id,"work_kind":"chat","execution_mode":"autonomous",
            "member_id":"aiko","device_id":"device","started_at":"2026-11-05T00:00:00Z","safe_summary":summary,"provider_evidence":evidence})).unwrap());
    }
}
fn item_key(url: &str) -> &str {
    url.rsplit('/').next().unwrap()
}

fn ticket_key(task: &Task) -> &str {
    item_key(task.url.as_deref().unwrap())
}

fn pull_number(task: &Task) -> u64 {
    item_key(task.pull_request_url.as_deref().unwrap())
        .parse()
        .unwrap()
}

fn guest(category: &str) -> DispatchFailure {
    DispatchFailure::Guest(Box::new(serde_json::from_value(json!({"command":false,"type":"CliAgentExecutionError","message":"private path must never appear",
        "cli_agent":"codex","cli_agent_result":{"error_category":category,"error_details":{"retry_after_at":"2027-01-01T00:00:00Z","retry_after_text":"later"}}})).unwrap()))
}

#[tokio::test]
async fn ready_ticket_moves_once_and_turn_receives_trace_identity_and_completion_budget() {
    let f = Fixture::new().await;
    let task = f.task().await;
    let selector = f.selector("routine");
    let trace = f.trace("routine");
    selector
        .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
        .await
        .unwrap();
    let calls = f.runner.calls.lock().unwrap().clone();
    assert_eq!(calls.len(), 1);
    assert_eq!(calls[0].run_id, trace.id());
    assert_eq!(calls[0].payload["max_completion_attempts"], 5);
    assert_eq!(
        calls[0].work.as_ref().unwrap().identity,
        task.url.as_deref().unwrap()
    );
    assert_eq!(
        f.ticket
            .refresh(&task, &RunHistory::default())
            .await
            .unwrap()
            .unwrap()
            .status,
        "in_progress"
    );
    assert_eq!(*f.runner.completed.lock().unwrap(), 1);
    assert!(f.comments(&task).await.is_empty());
}

#[tokio::test]
async fn mention_preserves_lane_and_assignee_and_uses_a_distinct_conversation_kind() {
    let mut f = Fixture::new().await;
    for lane in ["new", "ready", "in_progress", "done"] {
        let original = f.task().await;
        if lane == "done" {
            f.ticket
                .move_ticket(&original, MoveLane::Done)
                .await
                .unwrap();
        } else {
            f.embedded
                .owner
                .tickets_put_on_board(
                    "acme/repo",
                    ticket_key(&original),
                    branvil::test_support::input(json!({"lane":lane})),
                )
                .await
                .unwrap();
        }
        f.embedded
            .owner
            .tickets_set_assignee("acme/repo", ticket_key(&original), Some("yuki".into()))
            .await
            .unwrap();
        f.embedded
            .owner
            .tickets_add_comment(
                "acme/repo",
                ticket_key(&original),
                branvil::test_support::input(json!({"body":"@aiko Please provide context."})),
            )
            .await
            .unwrap();
        let selector = f.selector("routine");
        let trace = f.trace("routine");
        let candidates = selector.candidates().await.unwrap();
        assert_eq!(candidates.len(), 1);
        let task = &candidates[0];
        assert_eq!(task.url, original.url);
        let invocation = selector.refresh(task).await.unwrap().unwrap();
        assert_eq!(invocation.work.as_ref().unwrap().kind, "ticket_mention");
        selector.run(task, invocation, &trace, 1).await.unwrap();
        let after = f.stored_ticket(ticket_key(&original)).await;
        assert_eq!(after["lane"], lane);
        assert_eq!(after["assignees"], json!(["yuki"]));
        f.ticket
            .comment(
                task.url.as_deref().unwrap(),
                "@yuki Here is the context.",
                None,
            )
            .await
            .unwrap();
        assert!(
            !f.ticket
                .can_receive_work(task.url.as_deref().unwrap(), &RunHistory::default())
                .await
                .unwrap()
        );
        f.remove_ticket(original.url.as_deref().unwrap()).await;
        f = f.reset_case();
    }
}

#[tokio::test]
async fn workflow_status_does_not_trigger_or_consume_an_unassigned_mention() {
    let f = Fixture::new().await;
    let ticket = f
        .embedded
        .owner
        .tickets_create_ticket(
            "acme/repo",
            branvil::test_support::input(json!({"title":"Provide context"})),
        )
        .await
        .unwrap();
    let task = Task {
        url: Some(ticket.url),
        ..Task::default()
    };
    let url = task.url.as_deref().unwrap();
    f.embedded
        .owner
        .tickets_set_assignee("acme/repo", "1", Some("yuki".into()))
        .await
        .unwrap();
    let yuki = TicketAgent::new(
        f.embedded.data(),
        "acme".into(),
        "yuki".into(),
        "Yuki".into(),
    );
    let status = WorkflowStatus::from_payload(&json!({
        "kind": "workflow_error", "reason": "asking", "person_id": "yuki", "run_id": "notice"
    }))
    .unwrap();
    yuki.comment(url, "@aiko Waiting for an answer.", Some(&status))
        .await
        .unwrap();
    let selector = f.selector("routine");
    assert!(selector.next().await.unwrap().is_none());
    assert!(selector.refresh(&task).await.unwrap().is_none());
    assert!(
        !f.ticket
            .can_receive_work(url, &RunHistory::default())
            .await
            .unwrap()
    );
    assert!(f.runner.calls.lock().unwrap().is_empty());
    assert!(
        !f.root
            .path()
            .join(".guildbotics/local/run/diagnostics.jsonl")
            .exists()
    );

    f.embedded
        .owner
        .tickets_add_comment(
            "acme/repo",
            "1",
            branvil::test_support::input(json!({"body":"@aiko Please provide context."})),
        )
        .await
        .unwrap();
    yuki.comment(url, "@aiko Waiting for an answer.", Some(&status))
        .await
        .unwrap();
    // The notice calls no one, not even the human author of the ticket.
    let notice = f.comments(&task).await.pop().unwrap();
    assert_eq!(notice["body"], "@aiko Waiting for an answer.");
    f.ticket
        .comment(url, "Run interrupted.", Some(&status))
        .await
        .unwrap();
    assert!(
        f.ticket
            .can_receive_work(url, &RunHistory::default())
            .await
            .unwrap()
    );
    let (selected, invocation) = selector.next().await.unwrap().unwrap();
    assert_eq!(selected.url, task.url);
    assert_eq!(invocation.work.unwrap().kind, "ticket_mention");
}

async_cases! { mention_run_results, mention_run_result;
    reaction_only("reaction_add");
    pr_comment_only("pr_comment");
}

async fn mention_run_result(evidence: &str) {
    let f = Fixture::new().await;
    let task = f.task().await;
    let url = task.url.as_deref().unwrap();
    f.embedded
        .owner
        .tickets_set_assignee("acme/repo", "1", Some("yuki".into()))
        .await
        .unwrap();
    let mention = || {
        f.embedded.owner.tickets_add_comment(
            "acme/repo",
            "1",
            branvil::test_support::input(json!({"body":"@aiko Please provide context."})),
        )
    };
    let first = mention().await.unwrap();
    let selector = f.selector("routine");
    let (selected, _) = selector.next().await.unwrap().unwrap();
    let seed: RunRecord = serde_json::from_value(json!({
        "run_id": "mention", "work_kind": "ticket_mention", "member_id": "aiko",
        "work_identity": {"ticket_url": url}, "device_id": "device",
        "execution_mode": "autonomous", "started_at": first.created_at,
        "provider_evidence": [{"type": evidence}],
    }))
    .unwrap();
    let result: gb_observability::runs::RunResult = serde_json::from_value(json!({
        "subject_type": "ticket", "subject_id": url, "subject_url": url, "status": "done",
    }))
    .unwrap();
    {
        use gb_observability::runs::RunState::*;
        let mut records = f.runner.records.lock().unwrap();
        records.extend(
            [Failed, Cancelled, Interrupted, Deferred].map(|status| RunRecord {
                status,
                ..seed.clone()
            }),
        );
        records.extend([
            RunRecord {
                member_id: "yuki".into(),
                result: Some(result.clone()),
                ..seed.clone()
            },
            RunRecord {
                work_kind: "ticket".into(),
                result: Some(result.clone()),
                ..seed.clone()
            },
            RunRecord {
                work_identity: Some([("ticket_url".into(), format!("{url}0"))].into()),
                result: Some(result.clone()),
                ..seed.clone()
            },
        ]);
    }
    assert_eq!(selector.candidates().await.unwrap().len(), 1);
    assert!(selector.refresh(&selected).await.unwrap().is_some());

    f.runner.records.lock().unwrap().push(RunRecord {
        result: Some(result),
        ..seed
    });
    assert!(selector.candidates().await.unwrap().is_empty());
    assert!(selector.refresh(&selected).await.unwrap().is_none());

    // A later mention is eligible even when it arrived before the run finished.
    let later = mention().await.unwrap();
    assert!(later.created_at > first.created_at);
    f.ticket
        .comment(url, "Answer to the earlier mention.", None)
        .await
        .unwrap();
    f.runner
        .records
        .lock()
        .unwrap()
        .last_mut()
        .unwrap()
        .finished_at = Some(later.created_at);
    assert_eq!(selector.candidates().await.unwrap().len(), 1);
    assert!(selector.refresh(&selected).await.unwrap().is_some());
}

async_cases! { safe_failure_and_timeout_are_voiced_and_only_autonomous_failures_announce_cases, safe_failure_and_timeout_are_voiced_and_only_autonomous_failures_announce;
    en_routine("en", "routine");
    en_manual("en", "manual");
    ja_routine("ja", "routine");
    ja_manual("ja", "manual");
}

async fn safe_failure_and_timeout_are_voiced_and_only_autonomous_failures_announce(
    language: &str,
    source: &str,
) {
    let mut f = Fixture::new().await;
    for category in ["unknown", "timeout"] {
        for voice in [
            None,
            Some("Member's safe explanation".to_owned()),
            Some(String::new()),
        ] {
            let task = f.task().await;
            *f.runner.failure.lock().unwrap() = Some(guest(category));
            *f.runner.voice.lock().unwrap() = voice.clone();
            let mut selector = f.selector(source);
            selector.language = language;
            let trace = f.trace(source);
            assert!(
                selector
                    .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
                    .await
                    .is_err()
            );
            let comments = f.comments(&task).await;
            assert_eq!(comments.len(), 1);
            let body = comments[0]["body"].as_str().unwrap();
            assert!(!body.contains("private path"));
            if let Some(voice) = voice.filter(|s| !s.is_empty()) {
                assert_eq!(body, voice);
            } else {
                assert_eq!(
                    body,
                    crate::i18n::t(
                        language,
                        if category == "timeout" {
                            "drivers.task_scheduler.turn_timeout"
                        } else {
                            "drivers.task_scheduler.task_error"
                        },
                        &[("hours", "3")]
                    )
                );
            }
            assert_eq!(f.runner.said.lock().unwrap().len(), 1);
            let stops = f.runner.stops.lock().unwrap().clone();
            assert_eq!(stops.len(), usize::from(source != "manual"));
            if let Some(stop) = stops.first() {
                assert_eq!(stop.reason, "failed");
                assert_eq!(stop.url, task.url.as_deref().unwrap());
            }
            assert_eq!(*f.runner.completed.lock().unwrap(), 0);
            if category == "timeout" && source == "routine" {
                assert!(selector.candidates().await.unwrap().is_empty());
                f.embedded
                    .owner
                    .tickets_add_comment(
                        "acme/repo",
                        ticket_key(&task),
                        branvil::test_support::input(json!({"body":"Please continue."})),
                    )
                    .await
                    .unwrap();
                let resumed = selector.refresh(&task).await.unwrap().unwrap();
                assert_eq!(resumed.work, selector.invocation(&task).unwrap().work);
                assert_eq!(f.comments(&task).await.len(), 2);
                assert_eq!(f.runner.stops.lock().unwrap().len(), 1);
            }
            f.remove_ticket(task.url.as_deref().unwrap()).await;
            f = f.reset_case();
        }
    }
}

#[tokio::test]
async fn cancellation_and_unavailable_autonomous_work_leave_no_failure_comment() {
    let mut f = Fixture::new().await;
    for source in ["manual", "routine"] {
        for cancelled in [true, false] {
            let task = f.task().await;
            *f.runner.failure.lock().unwrap() = Some(if cancelled {
                DispatchFailure::Cancelled
            } else {
                DispatchFailure::Service(ServiceError::Unavailable)
            });
            let selector = f.selector(source);
            let trace = f.trace(source);
            assert!(
                selector
                    .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
                    .await
                    .is_err()
            );
            let reported = !cancelled && source == "manual";
            assert_eq!(f.comments(&task).await.len(), usize::from(reported));
            assert!(f.runner.stops.lock().unwrap().is_empty());
            f.remove_ticket(task.url.as_deref().unwrap()).await;
            f = f.reset_case();
        }
    }
}

#[tokio::test]
async fn work_interrupted_for_a_stop_leaves_no_comment_hold_notice_or_completion() {
    // The work's next run resumes it, so nothing on the ticket answers it.
    let f = Fixture::new().await;
    let task = f.task().await;
    *f.runner.failure.lock().unwrap() = Some(DispatchFailure::InterruptedForStop);
    let selector = f.selector("routine");
    let trace = f.trace("routine");
    assert!(matches!(
        selector
            .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
            .await,
        Err(DispatchFailure::InterruptedForStop)
    ));
    assert!(f.comments(&task).await.is_empty());
    assert!(f.runner.stops.lock().unwrap().is_empty());
    assert!(f.runner.said.lock().unwrap().is_empty());
    assert_eq!(*f.runner.completed.lock().unwrap(), 0);
    assert!(
        f.runner
            .evidence
            .lock()
            .unwrap()
            .iter()
            .all(|e| e["type"] != HELD)
    );
}

#[tokio::test]
async fn rate_limit_settles_without_worker_failure_or_work_stop_and_preserves_reset() {
    let f = Fixture::new().await;
    let task = f.task().await;
    *f.runner.failure.lock().unwrap() = Some(guest("rate_limited"));
    let selector = f.selector("routine");
    let trace = f.trace("routine");
    selector
        .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
        .await
        .unwrap();
    let comments = f.comments(&task).await;
    assert_eq!(comments.len(), 1);
    assert!(comments[0]["body"].as_str().unwrap().contains("2027-01-01"));
    assert!(f.runner.said.lock().unwrap().is_empty());
    assert!(f.runner.stops.lock().unwrap().is_empty());
    let activity = f.runner.activity.lock().unwrap().clone();
    assert_eq!(activity.len(), 1);
    assert_eq!(activity[0]["type"], "workflow.rate_limited");
    assert_eq!(activity[0]["trace_id"], trace.id());
    assert_eq!(
        activity[0]["payload"]["retry_after_at"],
        "2027-01-01T00:00:00Z"
    );
    assert_eq!(*f.runner.completed.lock().unwrap(), 0);
    let stored = f.stored_ticket("1").await;
    assert_eq!(stored["comments"][0]["meta"]["reason"], "rate_limited");
    assert_eq!(
        stored["comments"][0]["meta"]["retry_after_at"],
        "2027-01-01T00:00:00Z"
    );
    // The hold, with its reset, is the run's record; the notice has no
    // mention and the hold keeps the ticket until the reset.
    assert!(
        stored["comments"][0]["mentions"]
            .as_array()
            .unwrap()
            .is_empty()
    );
    let held = f
        .runner
        .evidence
        .lock()
        .unwrap()
        .iter()
        .find(|e| e["type"] == HELD)
        .cloned()
        .unwrap();
    assert_eq!(held["payload"]["status"]["reason"], "rate_limited");
    assert_eq!(
        held["payload"]["status"]["retry_after_at"],
        "2027-01-01T00:00:00Z"
    );
    assert_eq!(
        held["payload"]["target"]["url"],
        task.url.as_deref().unwrap()
    );
    assert!(selector.candidates().await.unwrap().is_empty());
}

#[test]
fn attempts_and_rate_limit_displays_preserve_default_clamp_reset_and_hint_rules() {
    for (raw, expected) in [("", 5), ("bad", 5), ("0", 1), ("-10", 1), (" 7 ", 7)] {
        assert_eq!(max_attempts(raw), expected);
    }
    for language in ["en", "ja"] {
        for (at, hint) in [
            ("2027-01-01T00:00:00Z", "hint"),
            ("2027-01-01T00:00:00", "hint"),
            ("bad", ""),
            ("", "hint"),
        ] {
            let notice = rate_limit_notice(language, at, hint, false);
            assert!(!notice.starts_with("commands."));
            assert_eq!(
                notice.contains("hint"),
                !at.ends_with('Z') && !hint.is_empty()
            );
        }
    }
}

#[tokio::test]
async fn next_takes_only_the_first_refreshed_item_and_idle_selection_creates_no_run_or_trace() {
    let f = Fixture::new().await;
    let selector = f.selector("manual");
    assert!(selector.next().await.unwrap().is_none());
    assert!(!f.root.path().join(".guildbotics/local/run").exists());
    assert!(f.runner.calls.lock().unwrap().is_empty());
    let first = f.task().await;
    let _ = f.task().await;
    let (task, invocation) = selector.next().await.unwrap().unwrap();
    assert_eq!(task.url, first.url);
    assert_eq!(
        invocation.payload["ticket_url"],
        first.url.as_deref().unwrap()
    );
    assert!(invocation.run_id.is_empty());
    let trace = f.trace("manual");
    selector.run(&task, invocation, &trace, 5).await.unwrap();
    let candidates = f.ticket.candidates(&RunHistory::default()).await.unwrap();
    assert_eq!(candidates.len(), 2);
    assert_eq!(
        candidates
            .iter()
            .filter(|t| t.status == "in_progress")
            .count(),
        1
    );
    assert_eq!(candidates.iter().filter(|t| t.status == "ready").count(), 1);
    assert_eq!(f.runner.calls.lock().unwrap().len(), 1);
}

#[tokio::test]
async fn candidates_put_pull_requests_first_and_refresh_each_from_its_own_service() {
    let f = Fixture::new().await;
    let ticket = f.task().await;
    let pull = f.pull().await;
    let selector = f.selector("routine");
    let candidates = selector.candidates().await.unwrap();
    assert_eq!(
        candidates.iter().map(|t| t.url.clone()).collect::<Vec<_>>(),
        vec![pull.url.clone(), ticket.url.clone()]
    );
    for (task, pr) in [(&pull, true), (&ticket, false)] {
        let invocation = selector.refresh(task).await.unwrap().unwrap();
        assert_eq!(
            invocation.payload["ticket_url"],
            task.url.as_deref().unwrap()
        );
        assert_eq!(
            invocation.payload["pull_request_url"],
            if pr { task.url.as_deref().unwrap() } else { "" }
        );
    }
}

#[tokio::test]
async fn failed_pull_request_runs_report_to_code_host_and_leave_the_ticket_untouched() {
    let f = Fixture::new().await;
    let ticket = f.task().await;
    let pull = f.pull().await;
    *f.runner.failure.lock().unwrap() = Some(guest("timeout"));
    let selector = f.selector("routine");
    let trace = f.trace("routine");
    assert!(
        selector
            .run(&pull, selector.invocation(&pull).unwrap(), &trace, 5)
            .await
            .is_err()
    );
    assert!(f.comments(&ticket).await.is_empty());
    let stored = f.stored_pull(1).await;
    assert_eq!(stored["comments"].as_array().unwrap().len(), 2);
    assert_eq!(stored["comments"][1]["meta"]["reason"], "failed");
    assert_eq!(
        stored["comments"][1]["meta"]["subject"],
        pull.url.as_deref().unwrap()
    );
    let stops = f.runner.stops.lock().unwrap();
    assert_eq!(stops.len(), 1);
    assert_eq!(stops[0].url, pull.url.as_deref().unwrap());
}

#[tokio::test]
async fn resumed_checks_restore_work_summary_and_post_no_settled_notice() {
    let mut f = Fixture::new().await;
    let mut next_pull = 0;
    for (trigger, resumes, completion, awaits) in [
        ("pull_request_checks", true, "done", 0),
        ("pull_request_checks", true, "asking", 0),
        ("pull_request_checks", true, "awaiting_checks", 1),
        ("pull_request_checks", true, "awaiting_checks", 2),
        ("pull_request_checks", true, "awaiting_checks", 3),
        ("pull_request_feedback", true, "done", 0),
        ("pull_request_feedback", false, "done", 0),
    ] {
        next_pull += 1;
        let mut pull = f.pull_branch(&format!("case-{next_pull}"), false).await;
        pull.trigger_reason = Some(trigger.into());
        pull.resumes = resumes.then(|| AwaitedRun {
            run_id: "old".into(),
            work_kind: "chat".into(),
            work_identity: "local:aiko:C1:T1".into(),
        });
        let selector = f.selector("routine");
        let missing = selector.invocation(&pull).unwrap();
        assert_eq!(missing.payload["awaited_summary"], "");
        f.record("old", vec![], "Report in the original chat thread.");
        let invocation = selector.invocation(&pull).unwrap();
        if resumes {
            assert_eq!(invocation.work.as_ref().unwrap().kind, "chat");
            assert_eq!(
                invocation.work.as_ref().unwrap().identity,
                "local:aiko:C1:T1"
            );
            assert_eq!(
                invocation.payload["awaited_summary"],
                "Report in the original chat thread."
            );
        } else {
            assert_eq!(invocation.payload["awaited_summary"], "");
        }
        let trace = f.trace("routine");
        let mut evidence = vec![];
        if awaits == 1 || awaits == 2 {
            evidence.push(json!({"type":"checks_awaited","payload":{"target":{"url":pull.url}}}));
        }
        if awaits == 2 || awaits == 3 {
            evidence.push(json!({"type":"checks_awaited","payload":{"target":{"url":"local://code/acme/other/pulls/9"}}}));
        }
        f.record(trace.id(), evidence, "");
        f.runner.records.lock().unwrap().last_mut().unwrap().result = Some(
            serde_json::from_value(
                json!({"subject_type":"ticket","subject_id":pull.url,"status":completion}),
            )
            .unwrap(),
        );
        selector.run(&pull, invocation, &trace, 5).await.unwrap();
        let evidence = f.runner.evidence.lock().unwrap().clone();
        assert_eq!(evidence.len(), usize::from(resumes));
        if resumes {
            assert_eq!(evidence[0]["type"], "checks_resumed");
            assert_eq!(
                evidence[0]["payload"]["target"]["url"],
                pull.url.as_deref().unwrap()
            );
        }
        // The run's record ends or keeps the wait; the pull request gets no
        // notice either way.
        let stored = f.stored_pull(pull_number(&pull)).await;
        assert_eq!(stored["comments"].as_array().unwrap().len(), 1);
        f.close_pull(&pull).await;
        f = f.reset_case();
    }
}

#[tokio::test]
async fn review_limit_conversion_elects_one_notice_in_its_own_trace_without_an_agent_run() {
    let f = Fixture::new().await;
    let ticket = f.task().await;
    let key = ticket.url.as_deref().unwrap().rsplit('/').next().unwrap();
    let mut pull = f.pull_branch(&format!("ticket/{key}"), false).await;
    pull.trigger_reason = Some(REVIEW_LIMIT.into());
    let selector = f.selector("routine");
    selector.hand_over(&pull).await;
    selector.hand_over(&pull).await;
    let stored = f.stored_pull(1).await;
    assert_eq!(stored["draft"], true);
    assert_eq!(stored["comments"].as_array().unwrap().len(), 2);
    assert_eq!(stored["comments"][1]["meta"]["reason"], "review_limit");
    let quota = PullRequestQuota::new(1);
    assert!(quota.observe(&f.code).await);
    assert_eq!(quota.snapshot().unwrap().count, 1);
    assert!(f.runner.calls.lock().unwrap().is_empty());
    let stops = f.runner.stops.lock().unwrap();
    assert_eq!(stops.len(), 1);
    assert_eq!(stops[0].reason, "review_limit");
    assert!(
        gb_observability::runs::RunStore::open(f.root.path())
            .records()
            .unwrap()
            .is_empty()
    );
    assert!(f.runner.records.lock().unwrap().is_empty());
}

#[tokio::test]
async fn review_limit_conversion_failures_notify_but_unavailability_defers_and_retries_without_an_agent()
 {
    let mut f = Fixture::new().await;
    let mut next_pull = 0;
    for error in [
        ServiceError::Failed,
        ServiceError::NotFound,
        ServiceError::Unsupported,
        ServiceError::Unavailable,
    ] {
        next_pull += 1;
        let mut pull = f.pull_branch(&format!("case-{next_pull}"), false).await;
        pull.trigger_reason = Some(REVIEW_LIMIT.into());
        f.code
            .faults
            .fail("convert_pull_request_to_draft", error.clone());
        f.selector("manual").hand_over(&pull).await;
        let stored = f.stored_pull(pull_number(&pull)).await;
        assert_eq!(stored["draft"], false);
        assert!(f.runner.calls.lock().unwrap().is_empty());
        assert!(f.runner.activity.lock().unwrap().is_empty());
        let boundaries = std::fs::read_dir(f.root.path().join(".guildbotics/local/run/sessions"))
            .unwrap()
            .flat_map(|file| {
                std::fs::read_to_string(file.unwrap().path())
                    .unwrap()
                    .lines()
                    .map(|line| serde_json::from_str::<Value>(line).unwrap())
                    .collect::<Vec<_>>()
            })
            .filter(|e| {
                e["type"]
                    .as_str()
                    .is_some_and(|t| t.starts_with("review_limit."))
            })
            .collect::<Vec<_>>();
        assert_eq!(boundaries.first().unwrap()["type"], "review_limit.started");
        assert_eq!(
            boundaries.last().unwrap()["type"],
            if error.is_unavailable() {
                "review_limit.deferred"
            } else {
                "review_limit.failed"
            }
        );
        if error == ServiceError::Unavailable {
            assert_eq!(stored["comments"].as_array().unwrap().len(), 1);
            assert!(f.runner.stops.lock().unwrap().is_empty());
            f.code.faults.clear();
            f.selector("manual").hand_over(&pull).await;
            assert_eq!(f.runner.stops.lock().unwrap()[0].reason, "review_limit");
            assert!(f.runner.records.lock().unwrap().is_empty());
        } else {
            assert_eq!(stored["comments"].as_array().unwrap().len(), 2);
            assert_eq!(stored["comments"][1]["meta"]["reason"], "failed");
            assert_eq!(f.runner.stops.lock().unwrap()[0].reason, "failed");
            // The failure holds the pull request through a run record, and
            // the reviewer is not selected again until someone speaks.
            let records = f.runner.records.lock().unwrap().clone();
            assert_eq!(records.len(), 1);
            let held = &records[0].provider_evidence[0];
            assert_eq!(held["type"], HELD);
            assert_eq!(held["payload"]["status"]["reason"], "failed");
            assert_eq!(
                held["payload"]["target"]["url"],
                pull.url.as_deref().unwrap()
            );
            assert_eq!(held["payload"]["url"], stored["comments"][1]["url"]);
            let run = &history("aiko", &records)
                .of(pull.url.as_deref().unwrap())
                .count();
            assert_eq!(*run, 1);
        }
        f.close_pull(&pull).await;
        f = f.reset_case();
    }
}
#[tokio::test]
async fn review_limit_notice_and_activity_count_the_repository_rounds() {
    let f = Fixture::new().await;
    let owner = &f.embedded.owner;
    let revision = owner.repos_get("acme/repo").await.unwrap().revision;
    owner
        .repos_update(
            "acme/repo",
            branvil::test_support::input(json!({"revision":revision,"review_rounds":7})),
        )
        .await
        .unwrap();
    let mut pull = f.pull().await;
    assert_eq!(pull.review_rounds, Some(7));
    pull.trigger_reason = Some(REVIEW_LIMIT.into());
    f.selector("routine").hand_over(&pull).await;
    let activity = f.runner.activity.lock().unwrap().clone();
    assert_eq!(activity.len(), 1);
    assert_eq!(activity[0]["payload"]["count"], 7);
    let stored = f.stored_pull(pull_number(&pull)).await;
    assert_eq!(stored["draft"], true);
    let notice = stored["comments"].as_array().unwrap().last().unwrap();
    assert_eq!(notice["meta"]["reason"], "review_limit");
    let body = notice["body"].as_str().unwrap();
    assert!(
        body.contains("automatic re-review limit of 7 reviewed heads"),
        "{body}"
    );
    // The count is the repository's limit, which can be below the heads a
    // member already reviewed once the owner lowers it: both notices name the
    // limit, never a number of reviews.
    for key in [
        "integrations.pull_request_patrol.review_limit_reached",
        "integrations.pull_request_patrol.review_limit_draft_failed",
    ] {
        for (language, says) in [("en", "limit of 2 reviewed heads"), ("ja", "上限の 2 回")] {
            let text = crate::i18n::t(language, key, &[("count", "2")]);
            assert!(text.contains(says), "{key} {language}: {text}");
            assert!(
                !text.contains("I have reviewed"),
                "{key} {language}: {text}"
            );
        }
    }
}

#[tokio::test]
async fn review_limit_failed_pr_notice_still_records_and_notifies_with_the_pr_address() {
    let f = Fixture::new().await;
    let mut pull = f.pull().await;
    pull.trigger_reason = Some(REVIEW_LIMIT.into());
    f.code.faults.fail("comment", ServiceError::Failed);
    f.selector("routine").hand_over(&pull).await;
    let activity = f.runner.activity.lock().unwrap();
    assert_eq!(activity.len(), 1);
    assert_eq!(activity[0]["type"], "pull_request.review_limit");
    assert_eq!(activity[0]["payload"]["comment_error"], "ServiceError");
    let stops = f.runner.stops.lock().unwrap();
    assert_eq!(stops.len(), 1);
    assert_eq!(stops[0].reason, "review_limit");
    assert_eq!(stops[0].url, pull.pull_request_url.unwrap());
    assert!(stops[0].comment_url.is_empty());
}

#[tokio::test]
async fn cancelled_review_limit_conversion_and_comment_close_the_trace_and_record_any_completed_draft()
 {
    let mut f = Fixture::new().await;
    let mut next_pull = 0;
    for phase in ["convert_pull_request_to_draft", "comment"] {
        next_pull += 1;
        let mut pull = f.pull_branch(&format!("case-{next_pull}"), false).await;
        pull.trigger_reason = Some(REVIEW_LIMIT.into());
        let entered = f.code.faults.block(phase);
        let selector = f.selector("manual");
        let mut run = Box::pin(selector.hand_over(&pull));
        tokio::select! {()=entered.notified()=>(),()=&mut run=>panic!("operation did not wait")}
        drop(run);
        let activity = f.runner.activity.lock().unwrap().clone();
        assert_eq!(activity.len(), usize::from(phase == "comment"));
        if phase == "comment" {
            assert_eq!(activity[0]["payload"]["comment_error"], "CancelledError");
        }
        let index = std::fs::read_to_string(
            f.root
                .path()
                .join(".guildbotics/local/run/diagnostics.jsonl"),
        )
        .unwrap();
        let pointer = index
            .lines()
            .map(|line| serde_json::from_str::<Value>(line).unwrap())
            .find(|e| e["type"] == "session.pointer")
            .unwrap();
        let events = std::fs::read_to_string(
            f.root
                .path()
                .join(".guildbotics/local/run/sessions")
                .join(format!("{}.jsonl", pointer["trace_id"].as_str().unwrap())),
        )
        .unwrap()
        .lines()
        .map(|line| serde_json::from_str::<Value>(line).unwrap())
        .filter(|e| {
            e["type"].as_str().is_some_and(|kind| {
                kind.starts_with("review_limit.") || kind == "pull_request.review_limit"
            })
        })
        .collect::<Vec<_>>();
        assert_eq!(events.first().unwrap()["type"], "review_limit.started");
        assert_eq!(events.last().unwrap()["type"], "review_limit.failed");
        assert_eq!(events.last().unwrap()["payload"]["error"], "CancelledError");
        for event in &events {
            assert_eq!(event["command"], "pull_request_review_limit");
            if event["type"] != "pull_request.review_limit" {
                assert_eq!(event["payload"]["run_id"], event["trace_id"]);
                assert_eq!(event["payload"]["count"], 3);
                assert_eq!(
                    event["payload"]["pull_request"]["url"],
                    pull.pull_request_url.clone().unwrap()
                );
                assert_eq!(event["payload"]["pull_request"]["title"], pull.title);
            }
        }
        assert!(
            events
                .iter()
                .all(|e| e["trace_id"] == events[0]["trace_id"])
        );
        assert!(f.runner.calls.lock().unwrap().is_empty());
        assert!(
            gb_observability::runs::RunStore::open(f.root.path())
                .records()
                .unwrap()
                .is_empty()
        );
        f.close_pull(&pull).await;
        f = f.reset_case();
    }
}

#[tokio::test]
async fn author_feedback_uses_the_only_open_owned_ticket_and_preserves_resumes() {
    let mut f = Fixture::new().await;
    let task = f.task().await;
    let second = f
        .ticket
        .create_ticket(CreateTicket {
            tracker: "acme/repo".into(),
            title: "Second".into(),
            body: String::new(),
            labels: vec![],
            interactive: false,
            assignee: Some(ActorName("aiko".into())),
            lane: Some(CreateLane::Ready),
            parent: None,
            blocked_by: vec![],
        })
        .await
        .unwrap();
    for count in 0..=2 {
        let pull = f.pull_branch(&format!("case-{count}"), false).await;
        let url = pull.url.as_deref().unwrap();
        let urls = [task.url.as_deref().unwrap(), second.target.url.as_str()];
        f.code
            .update_pull_request(
                url,
                UpdatePullRequest {
                    tickets: Some(
                        urls[..count]
                            .iter()
                            .map(|u| TicketLink {
                                url: (*u).into(),
                                closes: false,
                            })
                            .collect(),
                    ),
                    ..Default::default()
                },
            )
            .await
            .unwrap();
        let selector = f.selector("routine");
        let selected = selector.refresh(&pull).await.unwrap().unwrap();
        let work = selected.work.unwrap();
        assert_eq!(
            work.kind,
            if count == 1 { "ticket" } else { "pull_request" }
        );
        assert_eq!(work.identity, if count == 1 { urls[0] } else { url });
        if count == 1 {
            assert_eq!(Some(work), selector.invocation(&task).unwrap().work);
        }
        f.close_pull(&pull).await;
        f = f.reset_case();
    }
}

#[tokio::test]
async fn unreadable_author_links_keep_pr_work_selectable() {
    let mut f = Fixture::new().await;
    let mut next_pull = 0;
    for missing_ticket in [false, true] {
        next_pull += 1;
        let pull = f.pull_branch(&format!("case-{next_pull}"), false).await;
        let url = pull.url.clone().unwrap();
        let linked = if missing_ticket {
            Some(f.task().await.url.unwrap())
        } else {
            None
        };
        let (faults, operation, subject) = if let Some(ticket) = &linked {
            // Readable, the linked ticket would own the work instead.
            f.code
                .update_pull_request(
                    &url,
                    UpdatePullRequest {
                        tickets: Some(vec![TicketLink {
                            url: ticket.clone(),
                            closes: false,
                        }]),
                        ..Default::default()
                    },
                )
                .await
                .unwrap();
            f.ticket.faults.fail("ticket_view", ServiceError::NotFound);
            (&f.ticket.faults, "ticket_view", ticket.clone())
        } else {
            f.code
                .faults
                .fail("linked_tickets", ServiceError::Unavailable);
            (&f.code.faults, "linked_tickets", url.clone())
        };
        let selected = f.selector("routine").next().await.unwrap().unwrap().1;
        assert_eq!(selected.work.unwrap().identity, url);
        assert!(faults.calls().contains(&(operation, subject)));
        f.close_pull(&pull).await;
        f = f.reset_case();
    }
}

#[tokio::test]
async fn collecting_draft_leaves_room_to_start_ready_work_until_marked_ready() {
    let f = Fixture::new().await;
    let parent = f.task().await;
    let parent_url = parent.url.as_ref().unwrap();
    let key = parent_url.rsplit('/').next().unwrap();
    f.ticket
        .create_ticket(CreateTicket {
            tracker: "acme/repo".into(),
            title: "Child".into(),
            body: String::new(),
            labels: vec![],
            interactive: false,
            assignee: None,
            lane: Some(CreateLane::Ready),
            parent: Some(parent_url.clone()),
            blocked_by: vec![],
        })
        .await
        .unwrap();
    let ready = f.task().await;
    f.pull_branch("feature", false).await;
    let branch = format!("ticket/{key}");
    f.embedded.commit(
        "acme/repo",
        &branch,
        Some(&f.base()),
        "parent.txt",
        "parent",
    );
    let collection = f
        .code
        .create_pull_request(CreatePullRequest {
            repository: "acme/repo".into(),
            head: branch,
            base: "main".into(),
            title: "Collect children".into(),
            body: String::new(),
            draft: true,
            tickets: vec![],
        })
        .await
        .unwrap()
        .written
        .view;
    let quota = PullRequestQuota::new(2);
    let mut selector = f.selector("routine");
    selector.quota = Some(&quota);
    let invocation = selector.refresh(&ready).await.unwrap().unwrap();
    selector
        .run(&ready, invocation, &f.trace("routine"), 5)
        .await
        .unwrap();
    assert_eq!(f.runner.calls.lock().unwrap().len(), 1);
    let load = quota.snapshot().unwrap();
    assert_eq!((load.count, load.limit, load.deferred), (1, 2, false));

    f.embedded
        .owner
        .pulls_update(
            "acme/repo",
            collection.number,
            branvil::test_support::input(json!({"draft":false})),
        )
        .await
        .unwrap();
    let next = f.task().await;
    assert!(selector.refresh(&next).await.unwrap().is_none());
    let load = quota.snapshot().unwrap();
    assert_eq!((load.count, load.limit, load.deferred), (2, 2, true));
}

#[tokio::test]
async fn open_pr_limit_is_rechecked_before_moving_ready_work_and_does_not_stop_other_work() {
    for source in ["routine", "scheduled", "manual"] {
        let f = Fixture::new().await;
        let quota = PullRequestQuota::new(2);
        let mut selector = f.selector(source);
        selector.quota = Some(&quota);
        let first = f.task().await;
        let second = f.task().await;
        let third = f.task().await;
        let candidates = selector.candidates().await.unwrap();
        assert_eq!(quota.snapshot().unwrap().count, 0);
        assert!(candidates.iter().any(|t| t.url == third.url));
        f.pull_branch("one", false).await;
        f.pull_branch("two", false).await;
        assert_eq!(
            selector.refresh(&third).await.unwrap().is_none(),
            source != "manual"
        );
        // PR feedback still wins selection while ready tickets are deferred.
        assert!(
            selector
                .next()
                .await
                .unwrap()
                .unwrap()
                .0
                .pull_request_url
                .is_some()
        );
        selector
            .run(
                &third,
                selector.invocation(&third).unwrap(),
                &f.trace(source),
                5,
            )
            .await
            .unwrap();
        assert_eq!(
            f.runner.calls.lock().unwrap().len(),
            usize::from(source == "manual")
        );
        let detail = f
            .ticket
            .read(Resource::Tickets, third.url.as_deref().unwrap(), None, "")
            .await
            .unwrap();
        assert_eq!(
            detail.items()[0]["lane"],
            if source == "manual" {
                "in_progress"
            } else {
                "ready"
            }
        );
        if source != "manual" {
            assert!(quota.snapshot().unwrap().deferred);
            for reason in [
                "working_lane",
                "issue_comment",
                "issue_mention",
                "pull_request_feedback",
                "pull_request_review",
                "pull_request_checks",
            ] {
                let mut work = first.clone();
                work.status = "in_progress".into();
                work.trigger_reason = Some(reason.into());
                selector
                    .run(
                        &work,
                        selector.invocation(&work).unwrap(),
                        &f.trace(source),
                        5,
                    )
                    .await
                    .unwrap();
            }
            assert_eq!(f.runner.calls.lock().unwrap().len(), 6);
            f.embedded
                .owner
                .pulls_set_open("acme/repo", 1, false)
                .await
                .unwrap();
            selector
                .run(
                    &second,
                    selector.invocation(&second).unwrap(),
                    &f.trace(source),
                    5,
                )
                .await
                .unwrap();
            assert_eq!(f.runner.calls.lock().unwrap().len(), 7);
            assert_eq!(quota.snapshot().unwrap().count, 1);
        }
    }
}

async_cases! { quota_read_errors_defer_only_new_ready_work_and_clear_the_display_cases, quota_read_errors_defer_only_new_ready_work_and_clear_the_display;
    routine("routine");
    scheduled("scheduled");
    manual("manual");
}

async fn quota_read_errors_defer_only_new_ready_work_and_clear_the_display(source: &str) {
    for error in [
        ServiceError::NotFound,
        ServiceError::Failed,
        ServiceError::Unavailable,
    ] {
        let f = Fixture::new().await;
        let ready = f.task().await;
        let pull = f.pull().await;
        let quota = PullRequestQuota::new(2);
        let mut selector = f.selector(source);
        selector.quota = Some(&quota);
        selector.candidates().await.unwrap();
        assert!(quota.snapshot().is_some());
        f.code
            .faults
            .fail("authored_open_pull_requests", error.clone());
        assert!(!selector.candidates().await.unwrap().is_empty());
        assert!(quota.snapshot().is_none());
        assert_eq!(selector.next().await.unwrap().unwrap().0.url, pull.url);
        assert_eq!(
            selector.refresh(&ready).await.unwrap().is_none(),
            source != "manual"
        );
        selector
            .run(
                &ready,
                selector.invocation(&ready).unwrap(),
                &f.trace(source),
                5,
            )
            .await
            .unwrap();
        assert_eq!(
            f.runner.calls.lock().unwrap().len(),
            usize::from(source == "manual")
        );
        for reason in [
            "working_lane",
            "issue_comment",
            "issue_mention",
            "pull_request_feedback",
            "pull_request_review",
            "pull_request_checks",
        ] {
            let mut task = ready.clone();
            task.status = "in_progress".into();
            task.trigger_reason = Some(reason.into());
            selector
                .run(
                    &task,
                    selector.invocation(&task).unwrap(),
                    &f.trace(source),
                    5,
                )
                .await
                .unwrap();
        }
        assert_eq!(
            f.runner.calls.lock().unwrap().len(),
            6 + usize::from(source == "manual")
        );
        let working = f.task().await;
        f.ticket
            .move_ticket(&working, MoveLane::InProgress)
            .await
            .unwrap();
        // Without the PR's feedback, only ready and working tickets remain.
        f.embedded
            .owner
            .pulls_set_open("acme/repo", 1, false)
            .await
            .unwrap();
        if source != "manual" {
            assert_eq!(selector.next().await.unwrap().unwrap().0.url, working.url);
        }
        f.code.faults.clear();
        selector.candidates().await.unwrap();
        assert!(quota.snapshot().is_some());
    }
}

async_cases! { feedback_yields_once_before_author_runs_and_failures_are_best_effort_cases, feedback_yields_once_before_author_runs_and_failures_are_best_effort;
    initial(false);
    resumed(true);
}

async fn feedback_yields_once_before_author_runs_and_failures_are_best_effort(resumes: bool) {
    check_yields(&["pull_request_feedback"], &[resumes]).await;
}

#[tokio::test]
async fn other_triggers_never_yield_checks() {
    check_yields(
        &[
            "pull_request_checks",
            "ready_lane",
            "pull_request_review",
            "issue_mention",
        ],
        &[false, true],
    )
    .await;
}

async fn check_yields(triggers: &[&str], resume_values: &[bool]) {
    let mut f = Fixture::new().await;
    let feedback = triggers == ["pull_request_feedback"];
    let original = if feedback { None } else { Some(f.pull().await) };
    let cases: &[_] = if feedback {
        &[
            (Ok(1), false),
            (Ok(1), true),
            (Ok(0), false),
            (Err(ServiceError::Unsupported), false),
            (Err(ServiceError::Unavailable), false),
            (Err(ServiceError::Unavailable), true),
        ]
    } else {
        &[(Ok(0), false), (Err(ServiceError::Unavailable), false)]
    };
    let mut case = 0;
    for &trigger in triggers {
        for &resumes in resume_values {
            for (result, fail_evidence) in cases.iter().cloned() {
                f.runner.fail_evidence = fail_evidence;
                case += 1;
                let branch = format!("case-{case}");
                let mut task = if trigger == "pull_request_feedback" {
                    f.pull_branch(&branch, result == Ok(1)).await
                } else {
                    original.clone().unwrap()
                };
                let url = task.pull_request_url.clone().unwrap();
                match &result {
                    // Only feedback yields: other work leaves the checks as they are.
                    Ok(0) => {}
                    Ok(_) if !feedback => {}
                    Ok(_) => f.running_check_branch(&url, &branch).await,
                    Err(error) => f
                        .code
                        .faults
                        .fail("yield_pull_request_checks", error.clone()),
                }
                task.trigger_reason = Some(trigger.into());
                task.resumes = resumes.then(|| AwaitedRun {
                    run_id: "old".into(),
                    work_kind: "pull_request".into(),
                    work_identity: "pull".into(),
                });
                let selector = f.selector("routine");
                let trace = f.trace("routine");
                selector
                    .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
                    .await
                    .unwrap();
                assert_eq!(f.runner.calls.lock().unwrap().len(), 1);
                let yields = |calls: &[(&'static str, String)]| {
                    calls
                        .iter()
                        .filter(|(operation, _)| *operation == "yield_pull_request_checks")
                        .map(|(_, url)| url.clone())
                        .collect::<Vec<_>>()
                };
                let expected = if feedback { vec![url.clone()] } else { vec![] };
                // The yield happened once, before the author's turn began.
                assert_eq!(yields(&f.code.faults.calls()), expected);
                assert_eq!(yields(&f.runner.seen.lock().unwrap()[0]), expected);
                let evidence = f.runner.evidence.lock().unwrap().clone();
                let yielded = evidence
                    .iter()
                    .filter(|e| e["type"] == "checks_yielded")
                    .collect::<Vec<_>>();
                let failed = evidence
                    .iter()
                    .filter(|e| e["type"] == "checks_yield_failed")
                    .count();
                assert_eq!(yielded.len(), usize::from(feedback && result == Ok(1)));
                assert_eq!(
                    failed,
                    usize::from(feedback && result == Err(ServiceError::Unavailable))
                );
                if let Some(fact) = yielded.first() {
                    assert_eq!(fact["payload"]["count"], 1);
                    assert_eq!(fact["payload"]["target"]["url"], url);
                }
                if feedback {
                    f.close_pull(&task).await;
                    assert!(
                        f.code
                            .pull_request_candidates(&RunHistory::default())
                            .await
                            .unwrap()
                            .is_empty()
                    );
                }
                f = f.reset_case();
            }
        }
    }
}

#[tokio::test]
async fn failed_repairs_keep_the_failure_comment_without_a_work_stop() {
    let mut f = Fixture::new().await;
    for repair in [false, true] {
        let mut task = f.task().await;
        task.repair = repair;
        *f.runner.failure.lock().unwrap() = Some(guest("timeout"));
        let selector = f.selector("routine");
        assert!(
            selector
                .run(
                    &task,
                    selector.invocation(&task).unwrap(),
                    &f.trace("routine"),
                    5
                )
                .await
                .is_err()
        );
        assert_eq!(f.runner.stops.lock().unwrap().len(), usize::from(!repair));
        let comments = f.comments(&task).await;
        assert_eq!(comments.len(), 1);
        f.remove_ticket(task.url.as_deref().unwrap()).await;
        f = f.reset_case();
    }
}

#[tokio::test]
async fn ready_repairs_bypass_the_quota_during_refresh_and_run() {
    let f = Fixture::new().await;
    let mut task = f.task().await;
    task.repair = true;
    let quota = PullRequestQuota::new(0);
    let mut selector = f.selector("routine");
    selector.quota = Some(&quota);
    assert!(!selector.defer_ready(&task).await);
    selector
        .run(
            &task,
            selector.invocation(&task).unwrap(),
            &f.trace("routine"),
            5,
        )
        .await
        .unwrap();
    assert_eq!(f.runner.calls.lock().unwrap().len(), 1);
    task.repair = false;
    assert!(selector.defer_ready(&task).await);
}

#[test]
fn history_reads_the_states_runs_recorded_with_and_without_notices() {
    let ticket = "local://tickets/acme/repo/1";
    let pull = "local://code/acme/repo/pulls/1";
    let wait = json!({"kind":"workflow_error","routing":"suppress","reason":"awaiting_checks",
        "person_id":"aiko","run_id":"r","work_kind":"ticket","work_identity":ticket,"head":"h1"});
    let outcome = json!({"kind":"workflow_error","routing":"suppress","reason":"completed",
        "person_id":"aiko","run_id":"r","work_kind":"ticket","work_identity":ticket});
    let held = json!({"kind":"workflow_error","routing":"suppress","reason":"rate_limited",
        "person_id":"aiko","run_id":"r","retry_after_at":"2999-01-01T00:00:00Z"});
    let record = |member: &str, evidence: Value| -> RunRecord {
        serde_json::from_value(json!({"run_id":"r","work_kind":"ticket","member_id":member,
            "work_identity":{"ticket_url":ticket},"device_id":"d","execution_mode":"autonomous",
            "started_at":"2026-11-01T00:00:00Z","provider_evidence":evidence,
            "result":{"subject_type":"ticket","subject_id":ticket,"status":"awaiting_checks"}}))
        .unwrap()
    };
    // Runs that ended before the update posted the states as comments and
    // recorded each comment; runs after it record the states alone.
    let before = json!([
        {"type":"checks_awaited","payload":{"id":"c1","author":"aiko","body":"Waiting",
            "meta":wait,"created_at":"2026-11-01T00:01:00.000Z","reactions":[],"url":"p#c1",
            "target":{"kind":"pull_request","url":pull,"title":"","label":""}}},
        {"type":"ticket_work","payload":{"url":"t#c2","status":outcome}},
    ]);
    let after = json!([
        {"type":"checks_awaited","payload":{"target":{"kind":"pull_request","url":pull},"meta":wait}},
        {"type":"ticket_work","payload":{"status":outcome}},
        {"type":"pr_comment","payload":{"target":{"kind":"pull_request","url":pull}}},
        {"type":HELD,"payload":{"target":{"kind":"ticket","url":ticket},"status":held,"url":"t#c3"}},
    ]);
    for evidence in [before, after.clone()] {
        let history = history("aiko", &[record("aiko", evidence)]);
        let run = history.of(pull).next().unwrap();
        assert!(run.completed);
        assert_eq!(run.url, ticket);
        let awaited = run
            .state(pull, &[WorkflowStatusReason::AwaitingChecks])
            .unwrap();
        assert_eq!(awaited.payload(), wait);
        assert_eq!(
            run.state(ticket, &[WorkflowStatusReason::Completed])
                .unwrap()
                .payload(),
            outcome
        );
    }
    let history = history("aiko", &[record("aiko", after.clone())]);
    let run = history.of(ticket).next().unwrap();
    assert_eq!(run.hold(ticket).unwrap().payload(), held);
    assert!(run.hold(pull).is_none());
    // Another member's runs are not this member's history.
    assert!(
        super::history("aiko", &[record("yuki", after)])
            .of(ticket)
            .next()
            .is_none()
    );
}

#[tokio::test]
async fn a_completed_run_answers_the_comments_before_it_whatever_it_wrote() {
    let f = Fixture::new().await;
    let task = f.task().await;
    f.embedded
        .owner
        .tickets_put_on_board(
            "acme/repo",
            ticket_key(&task),
            branvil::test_support::input(json!({"lane":"in_progress"})),
        )
        .await
        .unwrap();
    let comment = || {
        f.embedded.owner.tickets_add_comment(
            "acme/repo",
            ticket_key(&task),
            branvil::test_support::input(json!({"body":"Any news?"})),
        )
    };
    comment().await.unwrap();
    let selector = f.selector("routine");
    let candidates = selector.candidates().await.unwrap();
    assert_eq!(candidates.len(), 1);
    assert_eq!(
        candidates[0].trigger_reason.as_deref(),
        Some("issue_comment")
    );
    // The run answers with a reaction only and records its result.
    let trace = f.trace("routine");
    tokio::time::sleep(std::time::Duration::from_millis(5)).await;
    selector
        .run(
            &candidates[0],
            selector.invocation(&candidates[0]).unwrap(),
            &trace,
            5,
        )
        .await
        .unwrap();
    f.runner
        .records
        .lock()
        .unwrap()
        .iter_mut()
        .find(|r| r.run_id == trace.id())
        .unwrap()
        .result = Some(
        serde_json::from_value(
            json!({"subject_type":"ticket","subject_id":task.url,"status":"done"}),
        )
        .unwrap(),
    );
    assert!(selector.candidates().await.unwrap().is_empty());
    assert!(selector.refresh(&candidates[0]).await.unwrap().is_none());
    // Neither the outcome nor the run added a comment.
    assert_eq!(f.comments(&task).await.len(), 1);
    // A comment after the run started is new input.
    tokio::time::sleep(std::time::Duration::from_millis(5)).await;
    comment().await.unwrap();
    let candidates = selector.candidates().await.unwrap();
    assert_eq!(candidates.len(), 1);
    assert_eq!(
        candidates[0].trigger_reason.as_deref(),
        Some("issue_comment")
    );
}

#[tokio::test]
async fn a_failure_notice_calls_no_one_and_holds_only_its_member() {
    let f = Fixture::new().await;
    // Another member wrote the ticket the assignee fails on.
    let yuki = TicketAgent::new(
        f.embedded.data(),
        "acme".into(),
        "yuki".into(),
        "Yuki".into(),
    );
    let url = yuki
        .create_ticket(CreateTicket {
            tracker: "acme/repo".into(),
            title: "Fix login".into(),
            body: String::new(),
            labels: vec![],
            interactive: false,
            assignee: Some(ActorName("aiko".into())),
            lane: Some(CreateLane::Ready),
            parent: None,
            blocked_by: vec![],
        })
        .await
        .unwrap()
        .view
        .url;
    let selector = f.selector("routine");
    let (task, invocation) = selector.next().await.unwrap().unwrap();
    assert_eq!(task.url.as_deref(), Some(url.as_str()));
    *f.runner.failure.lock().unwrap() = Some(guest("unknown"));
    let trace = f.trace("routine");
    assert!(selector.run(&task, invocation, &trace, 5).await.is_err());
    let comments = f.comments(&task).await;
    assert_eq!(comments.len(), 1);
    assert_eq!(comments[0]["meta"]["reason"], "failed");
    assert!(!comments[0]["body"].as_str().unwrap().contains("@yuki"));
    assert!(comments[0]["mentions"].as_array().unwrap().is_empty());
    assert_eq!(f.runner.stops.lock().unwrap().len(), 1);
    // The author is not called, and the assignee is held by its run.
    assert!(
        yuki.candidates(&RunHistory::default())
            .await
            .unwrap()
            .is_empty()
    );
    assert!(selector.next().await.unwrap().is_none());
}

#[tokio::test]
async fn a_hold_is_recorded_even_when_its_notice_cannot_be_posted() {
    let mut f = Fixture::new().await;
    for category in ["unknown", "rate_limited"] {
        let task = f.task().await;
        f.ticket.faults.fail("comment", ServiceError::Failed);
        *f.runner.failure.lock().unwrap() = Some(guest(category));
        let selector = f.selector("routine");
        let trace = f.trace("routine");
        let _ = selector
            .run(&task, selector.invocation(&task).unwrap(), &trace, 5)
            .await;
        f.ticket.faults.clear();
        assert!(f.comments(&task).await.is_empty());
        // Nothing was posted, so no one is told; the hold still holds.
        assert!(f.runner.stops.lock().unwrap().is_empty());
        let held = f
            .runner
            .evidence
            .lock()
            .unwrap()
            .iter()
            .find(|e| e["type"] == HELD)
            .cloned()
            .unwrap();
        assert_eq!(
            held["payload"]["status"]["reason"],
            if category == "unknown" {
                "failed"
            } else {
                category
            }
        );
        assert_eq!(
            held["payload"]["target"]["url"],
            task.url.as_deref().unwrap()
        );
        assert!(held["payload"].get("url").is_none());
        assert!(
            selector.candidates().await.unwrap().is_empty(),
            "{category}"
        );
        f.remove_ticket(task.url.as_deref().unwrap()).await;
        f = f.reset_case();
    }
    // The review limit's draft conversion fails and so does its notice.
    let mut pull = f.pull().await;
    pull.trigger_reason = Some(REVIEW_LIMIT.into());
    f.code
        .faults
        .fail("convert_pull_request_to_draft", ServiceError::Failed);
    f.code.faults.fail("comment", ServiceError::Failed);
    f.selector("routine").hand_over(&pull).await;
    f.code.faults.clear();
    let records = f.runner.records.lock().unwrap().clone();
    assert_eq!(records.len(), 1);
    let held = &records[0].provider_evidence[0];
    assert_eq!(held["type"], HELD);
    assert_eq!(held["payload"]["status"]["reason"], "failed");
    assert!(held["payload"].get("url").is_none());
    let history = history("aiko", &records);
    let run = history.of(pull.url.as_deref().unwrap()).next().unwrap();
    assert!(run.hold(pull.url.as_deref().unwrap()).is_some());
}
