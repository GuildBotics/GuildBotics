//! Provider-independent ticket, PR and repository operations.
use branvil::agent::port::*;
use branvil::agent::{CodeAgent, TicketAgent};
use gb_member::{MemberError, Result, WriteGuard};
use serde::Serialize;
use serde_json::Value;
use std::collections::BTreeMap;

/// Lazy access preserves approval and chat validation before provider creation.
pub trait RepositoryServices: Send + Sync {
    fn tickets(&self) -> Result<&TicketAgent>;
    fn code(&self) -> Result<&CodeAgent>;
}
pub struct Repository<'a> {
    pub services: &'a dyn RepositoryServices,
    pub guard: &'a dyn WriteGuard,
    /// Already resolved public accounts, including human roster members.
    pub roster: &'a BTreeMap<String, ActorName>,
}

fn payload(value: impl Serialize) -> Result<Value> {
    serde_json::to_value(value).map_err(|_| ServiceError::InvalidResult.into())
}
fn cleaned(values: &mut Vec<String>) {
    *values = values
        .iter()
        .map(|v| v.trim().to_owned())
        .filter(|v| !v.is_empty())
        .collect();
}
pub fn require_human(
    approved: bool,
    action: &'static str,
    args: BTreeMap<String, String>,
) -> Result<()> {
    if approved {
        Ok(())
    } else {
        Err(MemberError::Approval { action, args })
    }
}
/// The grammar already bounds the line numbers and sides; the rest is the
/// range the two options describe together.
pub fn validate_location(request: &ReviewComment) -> Result<()> {
    let error = if request.path.trim().is_empty() {
        Some("cli.member.review_path")
    } else if request.start_line.is_some() != request.start_side.is_some() {
        Some("cli.member.review_range")
    } else if request
        .start_side
        .as_deref()
        .is_some_and(|s| s != request.side)
    {
        Some("cli.member.review_range_side")
    } else if request.start_line.is_some_and(|n| n > request.line) {
        Some("cli.member.review_range_order")
    } else {
        None
    };
    if let Some(error) = error {
        return Err(MemberError::Capability(error));
    }
    Ok(())
}
impl Repository<'_> {
    /// Services return raw bytes: the CLI transport sends these to the guest,
    /// which owns the destination. No guest-controlled path is opened here.
    pub async fn artifact(&self, url: &str, name: &str) -> Result<Download<ArtifactRef>> {
        let name = name.trim();
        if name.is_empty() {
            return Err(MemberError::Capability("cli.member.artifact_name_required"));
        }
        Ok(self
            .services
            .code()?
            .artifact(url, name, 100 * 1024 * 1024)
            .await?)
    }
    pub async fn attachment(&self, url: &str, id: &str) -> Result<Download<Attachment>> {
        Ok(self
            .services
            .tickets()?
            .attachment(url, id, 10 * 1024 * 1024)
            .await?)
    }
    pub async fn upload_attachment(
        &self,
        repository: &str,
        name: Option<String>,
        bytes: Vec<u8>,
    ) -> Result<branvil::api::attachments::AttachmentView> {
        self.guard.ensure_current()?;
        Ok(self
            .services
            .tickets()?
            .upload_attachment(repository, name, bytes)
            .await?)
    }
    pub async fn read(
        &self,
        resource: Resource,
        subject: &str,
        parameters: Option<&Value>,
        continuation: &str,
    ) -> Result<Value> {
        let page = if resource.is_ticket_service() {
            self.services
                .tickets()?
                .read(resource, subject, parameters, continuation)
                .await?
        } else {
            self.services
                .code()?
                .read(resource, subject, parameters, continuation)
                .await?
        };
        let result = payload(&page)?;
        if serde_json::to_vec(&result)
            .map_err(|_| ServiceError::InvalidResult)?
            .len()
            > MAX_PAGE_BYTES
        {
            return Err(ServiceError::ResponseTooLarge.into());
        }
        Ok(result)
    }
    pub async fn ticket_create(
        &self,
        mut request: CreateTicket,
        assignee: Option<&str>,
        approved: bool,
    ) -> Result<Value> {
        require_human(approved, "cli.member.ticket_create", BTreeMap::new())?;
        request.assignee = assignee
            .map(|id| {
                self.roster
                    .get(id)
                    .cloned()
                    .filter(|a| !a.0.is_empty())
                    .ok_or_else(|| MemberError::CapabilityArgs {
                        key: "cli.member.ticket_assignee",
                        args: [("person".into(), id.into())].into(),
                    })
            })
            .transpose()?;
        cleaned(&mut request.labels);
        cleaned(&mut request.blocked_by);
        self.guard.ensure_current()?;
        payload(self.services.tickets()?.create_ticket(request).await?)
    }
    pub async fn ticket_update(
        &self,
        url: &str,
        mut request: UpdateTicket,
        approved: bool,
    ) -> Result<Value> {
        if request.assignee.is_some() || request.lane.is_some() {
            require_human(
                approved,
                "cli.member.ticket_assignment_lane",
                BTreeMap::new(),
            )?;
        }
        request.assignee = request
            .assignee
            .map(|id| {
                self.roster
                    .get(&id.0)
                    .cloned()
                    .filter(|a| !a.0.is_empty())
                    .ok_or_else(|| MemberError::CapabilityArgs {
                        key: "cli.member.ticket_assignee",
                        args: [("person".into(), id.0)].into(),
                    })
            })
            .transpose()?;
        if request.placement.is_some() {
            require_human(approved, "cli.member.ticket_order", BTreeMap::new())?;
        }
        if request.interactive.is_some() {
            require_human(approved, "cli.member.ticket_interactive", BTreeMap::new())?;
        }
        if let Some(state) = &request.state {
            require_human(
                approved,
                "cli.member.ticket_state",
                [("state".into(), state.clone())].into(),
            )?;
        }
        cleaned(&mut request.add_labels);
        cleaned(&mut request.remove_labels);
        cleaned(&mut request.add_blocked_by);
        cleaned(&mut request.remove_blocked_by);
        if request.body.is_none()
            && request.title.is_none()
            && request.state.is_none()
            && request.parent.is_none()
            && request.interactive.is_none()
            && request.assignee.is_none()
            && request.lane.is_none()
            && request.placement.is_none()
            && request.add_labels.is_empty()
            && request.remove_labels.is_empty()
            && request.add_blocked_by.is_empty()
            && request.remove_blocked_by.is_empty()
        {
            return Err(MemberError::Capability("cli.member.ticket_update_empty"));
        }
        self.guard.ensure_current()?;
        payload(self.services.tickets()?.update_ticket(url, request).await?)
    }
    pub async fn ticket_comment(&self, url: &str, body: &str) -> Result<Value> {
        self.guard.ensure_current()?;
        payload(self.services.tickets()?.comment(url, body, None).await?)
    }
    pub async fn ticket_reaction(
        &self,
        url: &str,
        id: &str,
        reaction: SemanticReaction,
    ) -> Result<Value> {
        self.guard.ensure_current()?;
        payload(
            self.services
                .tickets()?
                .add_reaction(url, id, reaction)
                .await?,
        )
    }
    pub async fn pr_create(&self, request: CreatePullRequest) -> Result<Value> {
        self.guard.ensure_current()?;
        payload(self.services.code()?.create_pull_request(request).await?)
    }
    pub async fn pr_update(&self, url: &str, request: UpdatePullRequest) -> Result<Value> {
        if request.body.is_none()
            && request.title.is_none()
            && request.tickets.is_none()
            && request.public_text.is_none()
        {
            return Err(MemberError::Capability("cli.member.pr_update_empty"));
        }
        self.guard.ensure_current()?;
        payload(
            self.services
                .code()?
                .update_pull_request(url, request)
                .await?,
        )
    }
    pub async fn pr_comment(&self, url: &str, body: &str) -> Result<Value> {
        self.guard.ensure_current()?;
        payload(self.services.code()?.comment(url, body, None).await?)
    }
    pub async fn pr_review(
        &self,
        url: &str,
        body: &str,
        verdict: ReviewVerdict,
        head: &str,
    ) -> Result<Value> {
        self.guard.ensure_current()?;
        payload(
            self.services
                .code()?
                .review(url, body, verdict, head)
                .await?,
        )
    }
    pub async fn pr_review_comment(&self, url: &str, request: ReviewComment) -> Result<Value> {
        validate_location(&request)?;
        self.guard.ensure_current()?;
        payload(self.services.code()?.review_comment(url, request).await?)
    }
    pub async fn pr_reply(&self, url: &str, reply_to: &str, body: &str) -> Result<Value> {
        self.guard.ensure_current()?;
        payload(self.services.code()?.reply(url, reply_to, body).await?)
    }
    pub async fn pr_reaction(
        &self,
        url: &str,
        id: &str,
        reaction: SemanticReaction,
    ) -> Result<Value> {
        self.guard.ensure_current()?;
        payload(
            self.services
                .code()?
                .add_reaction(url, id, reaction)
                .await?,
        )
    }
}

/// Pull requests mentioned by writes, pushes, and resumed-check evidence.
pub fn evidence_urls(evidence: &[Value]) -> Vec<String> {
    let mut urls = Vec::new();
    for record in evidence {
        let p = &record["payload"];
        if p["target"]["kind"] == "pull_request" {
            push_url(&mut urls, &p["target"]["url"]);
        }
        for item in p["pull_requests"].as_array().into_iter().flatten() {
            push_url(&mut urls, &item["url"]);
        }
    }
    urls
}
fn push_url(urls: &mut Vec<String>, value: &Value) {
    if let Some(url) = value.as_str().filter(|s| !s.is_empty())
        && !urls.iter().any(|u| u == url)
    {
        urls.push(url.into());
    }
}
/// Only the ticket's links authorize waiting for a future PR transition.
pub async fn has_open_linked_pull(code: &CodeAgent, ticket: &str) -> Result<bool> {
    Ok(!open_linked_pulls(code, ticket).await?.is_empty())
}

/// Require closing links only on this member's open PRs linked to the ticket.
pub(super) async fn require_closing_links(code: &CodeAgent, ticket: &str) -> Result<()> {
    for link in open_linked_pulls(code, ticket).await? {
        if link["closes"] == true {
            continue;
        }
        let url = link["url"].as_str().ok_or(ServiceError::InvalidResult)?;
        let pull = code.pull_view(url).await?;
        if pull.state == "open" && code.author_type(&pull.author) == "Assistant" {
            return Err(MemberError::Capability(
                "capabilities.task_runs.closing_link_required",
            ));
        }
    }
    Ok(())
}

async fn open_linked_pulls(code: &CodeAgent, ticket: &str) -> Result<Vec<Value>> {
    let mut continuation = String::new();
    let mut open = Vec::new();
    loop {
        let page = code
            .read(Resource::TicketPullRequests, ticket, None, &continuation)
            .await?;
        open.extend(
            page.items()
                .iter()
                .filter(|pr| pr["state"] == "open")
                .cloned(),
        );
        match page.continuation().filter(|s| !s.is_empty()) {
            Some(next) => continuation = next.into(),
            None => return Ok(open),
        }
    }
}

pub async fn work_pull_request_urls(
    code: &CodeAgent,
    ticket: Option<&str>,
    evidence: &[Value],
) -> Result<Vec<String>> {
    let mut urls = Vec::new();
    if let Some(ticket) = ticket {
        match code.read(Resource::PullRequests, ticket, None, "").await {
            Ok(page) => {
                let pr = page.items().first().ok_or(ServiceError::InvalidResult)?;
                push_url(&mut urls, &pr["url"]);
            }
            Err(e) if e.is_not_found() => {
                let mut continuation = String::new();
                loop {
                    let page = match code
                        .read(Resource::TicketPullRequests, ticket, None, &continuation)
                        .await
                    {
                        Ok(page) => page,
                        Err(e) if e.is_unsupported() => break,
                        Err(e) => return Err(e.into()),
                    };
                    for item in page.items() {
                        push_url(&mut urls, &item["url"]);
                    }
                    match page.continuation().filter(|s| !s.is_empty()) {
                        Some(next) => continuation = next.into(),
                        None => break,
                    }
                }
            }
            Err(e) => return Err(e.into()),
        }
    }
    for url in evidence_urls(evidence) {
        push_url(&mut urls, &url.into());
    }
    Ok(urls)
}

pub async fn answered(
    code: &CodeAgent,
    ticket: Option<&str>,
    evidence: &[Value],
) -> Result<Vec<(Value, Readiness)>> {
    let urls = work_pull_request_urls(code, ticket, evidence).await?;
    let mut results = Vec::new();
    for url in urls {
        let page = code.read(Resource::PullRequests, &url, None, "").await?;
        let pr = page.items().first().ok_or(ServiceError::InvalidResult)?;
        if pr["state"] != "open"
            || code.author_type(pr["author"].as_str().unwrap_or("")) != "Assistant"
        {
            continue;
        }
        let checks = code.readiness(&url, false, MAX_LOG_TAIL_BYTES).await?;
        results.push((pr.clone(), checks));
    }
    Ok(results)
}
fn incomplete_checks(
    results: &[(Value, Readiness)],
) -> impl Iterator<Item = (&Readiness, RequiredChecks)> {
    results
        .iter()
        .filter_map(|(_, r)| match r.report.required_checks {
            Some(state @ (RequiredChecks::Running | RequiredChecks::Failed)) => Some((r, state)),
            _ => None,
        })
}

pub fn ensure_ready(results: &[(Value, Readiness)]) -> Result<()> {
    if incomplete_checks(results).next().is_some() {
        Err(MemberError::CapabilityArgs {
            key: "cli.member.required_checks_incomplete",
            args: [("blockers".into(), required_summary(results))].into(),
        })
    } else {
        Ok(())
    }
}
fn required_summary(results: &[(Value, Readiness)]) -> String {
    incomplete_checks(results)
        .map(|(r, state)| {
            format!(
                "{}: {}",
                r.target.url,
                serde_json::json!(state)
                    .as_str()
                    .expect("check state is a string")
            )
        })
        .collect::<Vec<_>>()
        .join("; ")
}
pub fn ensure_awaitable(results: &[(Value, Readiness)]) -> Result<Vec<&Readiness>> {
    let awaited: Vec<_> = incomplete_checks(results).collect();
    if awaited.is_empty() {
        return Err(MemberError::Capability("cli.member.checks_none"));
    }
    if awaited
        .iter()
        .any(|(_, state)| *state == RequiredChecks::Failed)
    {
        return Err(MemberError::CapabilityArgs {
            key: "cli.member.checks_not_awaitable",
            args: [("blockers".into(), required_summary(results))].into(),
        });
    }
    Ok(awaited.into_iter().map(|(r, _)| r).collect())
}

pub async fn open_pull_request_readiness(
    code: &CodeAgent,
    repository: &str,
    branch: &str,
) -> Result<Vec<Value>> {
    let mut results = Vec::new();
    for url in code.open_pull_requests(repository, branch).await? {
        let checks = code.readiness(&url, false, MAX_LOG_TAIL_BYTES).await?;
        results.push(
            serde_json::json!({"url":checks.target.url,"required_checks":checks.report.required_checks}),
        );
    }
    Ok(results)
}
/// A mention response with no PR evidence requires no code-host service.
pub async fn completion_readiness(
    services: &dyn RepositoryServices,
    ticket: Option<&str>,
    evidence: &[Value],
) -> Result<Vec<Readiness>> {
    if ticket.is_none() && evidence_urls(evidence).is_empty() {
        return Ok(vec![]);
    }
    let results = answered(services.code()?, ticket, evidence).await?;
    ensure_ready(&results)?;
    Ok(results.into_iter().map(|(_, r)| r).collect())
}
/// Author feedback shares a ticket conversation only when ownership is unambiguous.
pub async fn author_ticket(
    code: &CodeAgent,
    tickets: &TicketAgent,
    url: &str,
) -> std::result::Result<Option<String>, ServiceError> {
    let pr = code.pull_view(url).await?;
    let mut owned = std::collections::BTreeSet::new();
    for link in code.linked_tickets(url).await? {
        let ticket = tickets.ticket_view(&link.url).await?;
        if ticket.state == "open" && ticket.assignee.is_some_and(|a| a.name == pr.author) {
            owned.insert(ticket.url);
        }
    }
    Ok(if owned.len() == 1 {
        owned.into_iter().next()
    } else {
        None
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    #[test]
    fn every_reachable_inline_coordinate_branch_keeps_its_diagnosis() {
        let base = ReviewComment {
            body: "body".into(),
            head: "head".into(),
            path: "file".into(),
            line: 4,
            side: "RIGHT".into(),
            start_line: None,
            start_side: None,
        };
        assert!(validate_location(&base).is_ok());
        let ranged = ReviewComment {
            start_line: Some(2),
            start_side: Some("RIGHT".into()),
            ..base.clone()
        };
        assert!(validate_location(&ranged).is_ok());
        for (request, key) in [
            (
                ReviewComment {
                    path: " ".into(),
                    ..base.clone()
                },
                "review_path",
            ),
            (
                ReviewComment {
                    start_line: Some(2),
                    ..base
                },
                "review_range",
            ),
            (
                ReviewComment {
                    start_side: Some("LEFT".into()),
                    ..ranged.clone()
                },
                "review_range_side",
            ),
            (
                ReviewComment {
                    start_line: Some(5),
                    ..ranged
                },
                "review_range_order",
            ),
        ] {
            assert_eq!(
                validate_location(&request).unwrap_err().to_string(),
                format!("cli.member.{key}")
            );
        }
    }
    #[test]
    fn evidence_names_written_pushed_and_resumed_pull_requests_once() {
        assert_eq!(
            evidence_urls(&[
                json!({"payload":{"target":{"kind":"pull_request","url":"one"}}}),
                json!({"payload":{"pull_requests":[{"url":"two"},{"url":"one"},{"url":""}]}}),
                json!({"payload":{"target":{"kind":"ticket","url":"ticket"}}})
            ]),
            vec!["one", "two"]
        );
    }
    fn readiness(url: &str, state: &str) -> (Value, Readiness) {
        let readiness = Readiness {
            target: WorkTarget {
                kind: WorkKind::PullRequest,
                url: url.into(),
                title: "T".into(),
                label: "!1".into(),
                closed: false,
            },
            report: branvil::api::pulls::ChecksView {
                head_sha: "head".into(),
                base_sha: String::new(),
                behind_by: None,
                conflicts: None,
                checks: vec![],
                required_checks: serde_json::from_value(json!(state)).unwrap(),
                required_names: vec![],
                checks_expected: false,
                base_checks: 0,
                merge_checks: None,
                post_merge_checks: None,
                base_failure: None,
            },
            feedback: Feedback::default(),
            failed_logs: None,
        };
        (json!({}), readiness)
    }
    fn blockers(error: MemberError) -> String {
        match error {
            MemberError::CapabilityArgs { args, .. } => args["blockers"].clone(),
            other => panic!("{other}"),
        }
    }
    #[test]
    fn only_required_checks_gate_completion_and_waiting_and_blockers_name_them() {
        assert!(ensure_ready(&[]).is_ok());
        assert_eq!(
            ensure_awaitable(&[]).unwrap_err().to_string(),
            "cli.member.checks_none"
        );
        for state in ["passed", "running", "failed"] {
            let results = [readiness("url", state)];
            assert_eq!(ensure_ready(&results).is_ok(), state == "passed");
            assert_eq!(ensure_awaitable(&results).is_ok(), state == "running");
        }
        let ready = readiness("ready", "passed");
        for state in ["failed", "running"] {
            let blocked = readiness("url", state);
            for results in [
                [ready.clone(), blocked.clone()],
                [blocked.clone(), ready.clone()],
            ] {
                assert_eq!(
                    blockers(ensure_ready(&results).unwrap_err()),
                    format!("url: {state}")
                );
            }
        }
        let mixed = [readiness("one", "running"), readiness("two", "failed")];
        assert_eq!(
            blockers(ensure_awaitable(&mixed).unwrap_err()),
            "one: running; two: failed"
        );
    }
}
