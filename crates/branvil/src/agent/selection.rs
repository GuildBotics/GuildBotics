//! Ticket selection from observed conversation; no provider writes here.
use crate::agent::port::{RecordedRun, RunHistory, TaskMessage};
use chrono::{DateTime, Utc};
use gb_base::service::WorkflowStatus;

pub use gb_base::service::parse_timestamp;

pub fn since_assignment<'a>(
    comments: impl IntoIterator<Item = &'a TaskMessage>,
    assigned_at: &str,
) -> Vec<&'a TaskMessage> {
    let since = parse_timestamp(assigned_at);
    comments
        .into_iter()
        .filter(|m| {
            since.is_none() || parse_timestamp(&m.timestamp).is_none_or(|t| Some(t) >= since)
        })
        .collect()
}
pub fn mention_pending<'a>(
    described: bool,
    comments: impl IntoIterator<Item = (&'a TaskMessage, bool)>,
) -> bool {
    comments
        .into_iter()
        .fold(described, |pending, (m, mentioned)| {
            (pending || mentioned) && m.author_type != "Assistant"
        })
}
pub fn linked_pull_state<'a>(
    pulls: impl IntoIterator<Item = (&'a str, &'a str)>,
) -> Option<&'a str> {
    let all: Vec<_> = pulls.into_iter().collect();
    let open = all.iter().any(|(s, _)| *s == "open");
    all.into_iter()
        .filter(|(s, _)| !open || *s == "open")
        .reduce(|first, next| if next.1 > first.1 { next } else { first })
        .map(|(s, _)| s)
}
/// Where a ticket's conversation stands for its assignee since assignment.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Conversation {
    /// No recorded run of the assignee and no one else's comment.
    Silent,
    /// The assignee's latest recorded run started after everyone else's
    /// comments.
    Answered,
    /// Someone else commented after the assignee's latest recorded run
    /// started, or before any.
    Unanswered,
}
/// The runs of `history` on `url` that recorded what came of them (a result
/// or a hold), started since `assigned_at`, the earliest start first.
pub fn settled_since<'a>(
    history: &'a RunHistory,
    url: &'a str,
    assigned_at: &str,
) -> Vec<&'a RecordedRun> {
    let since = parse_timestamp(assigned_at);
    history
        .of(url)
        .filter(|r| since.is_none() || r.started_at.is_none_or(|t| Some(t) >= since))
        .filter(|r| r.settled(url))
        .collect()
}
/// Someone else's comments after the latest of `runs` started.
pub fn unanswered<'a>(
    comments: impl IntoIterator<Item = &'a TaskMessage>,
    runs: &[&RecordedRun],
) -> Vec<&'a TaskMessage> {
    let answered = runs.last().and_then(|r| r.started_at);
    comments
        .into_iter()
        .filter(|m| m.author_type != "Assistant")
        .filter(|m| answered.is_none_or(|a| parse_timestamp(&m.timestamp).is_none_or(|t| t > a)))
        .collect()
}
pub fn conversation(runs: &[&RecordedRun], unanswered: &[&TaskMessage]) -> Conversation {
    if !unanswered.is_empty() {
        Conversation::Unanswered
    } else if runs.is_empty() {
        Conversation::Silent
    } else {
        Conversation::Answered
    }
}
#[derive(Debug, PartialEq, Eq)]
pub struct TicketDecision {
    pub reason: Option<&'static str>,
    pub finish: bool,
}
#[derive(Clone, Copy, Debug, Default)]
pub struct TicketPolicy {
    pub finish_merged: bool,
    pub repair: bool,
    pub work_remaining: bool,
    pub work_status: Option<gb_base::service::WorkflowStatusReason>,
}

/// `hold` is the failure or rate limit the latest recorded run left.
pub fn select_ticket(
    status: &str,
    conversation: Conversation,
    hold: Option<&WorkflowStatus>,
    pending: bool,
    linked_pull: Option<&str>,
    policy: TicketPolicy,
    now: DateTime<Utc>,
) -> TicketDecision {
    let TicketPolicy {
        repair,
        finish_merged,
        work_status,
        work_remaining,
    } = policy;
    let mine = conversation == Conversation::Answered;
    if repair
        && mine
        && hold.is_some_and(|s| s.reason() == gb_base::service::WorkflowStatusReason::Failed)
    {
        return TicketDecision {
            reason: Some("working_lane"),
            finish: false,
        };
    }
    let held = mine && hold.is_some_and(|s| s.holds_selection(now));
    let reason = if status == "ready" {
        if held || (mine && !pending) {
            None
        } else {
            Some("ready_lane")
        }
    } else if held {
        None
    } else if conversation == Conversation::Unanswered {
        Some("issue_comment")
    } else if pending {
        Some("issue_mention")
    } else if (repair && conversation == Conversation::Silent)
        || (work_status == Some(gb_base::service::WorkflowStatusReason::WorkRemaining)
            && matches!(linked_pull, Some("merged" | "closed")))
    {
        Some("working_lane")
    } else if linked_pull.is_some() || conversation != Conversation::Silent {
        None
    } else {
        Some("working_lane")
    };
    TicketDecision {
        reason,
        finish: !repair
            && status != "ready"
            && !held
            && conversation != Conversation::Unanswered
            && !pending
            && linked_pull == Some("merged")
            && finish_merged
            && !work_remaining,
    }
}

#[cfg(test)]
#[path = "selection_tests.rs"]
mod tests;
