//! Ports of frozen test_ticket_selection.py and test_pull_request_patrol.py.
use super::*;
use chrono::Utc;
use gb_base::service::WorkflowStatusReason;
use serde_json::json;

#[test]
fn working_conversation_precedes_linked_pr_and_holds_win() {
    for pull in [None, Some("open"), Some("merged")] {
        for (conversation, expected) in [
            ("silent", Some("working_lane")),
            ("mine", None),
            ("other", Some("issue_comment")),
            ("mention", Some("issue_mention")),
            ("failed", None),
        ] {
            let since = match conversation {
                "mine" | "failed" => Conversation::Answered,
                "other" => Conversation::Unanswered,
                _ => Conversation::Silent,
            };
            let held = WorkflowStatus::from_payload(
                &json!({"kind":"workflow_error","reason":"failed","person_id":"aiko"}),
            );
            let decision = select_ticket(
                "in_progress",
                since,
                if conversation == "failed" {
                    held.as_ref()
                } else {
                    None
                },
                conversation == "mention" || conversation == "failed",
                pull,
                TicketPolicy::default(),
                Utc::now(),
            );
            assert_eq!(
                decision,
                if conversation == "silent" && pull.is_some() {
                    None
                } else {
                    expected
                },
                "{conversation}/{pull:?}"
            );
        }
    }
}

#[test]
fn assigned_history_and_mentions_preserve_unparseable_evidence() {
    let expected = parse_timestamp("2026-01-02T00:00:00Z").unwrap();
    for value in [
        "2026-01-02T00:00",
        "2026-01-02T00:00+00:00",
        "20260102",
        "20260102T0000",
        "2026-W01-5T00:00",
        "2026W015T0000",
        "2026-01-02🦀00:00",
    ] {
        assert_eq!(parse_timestamp(value), Some(expected), "{value}");
    }
    let history = vec![
        TaskMessage {
            timestamp: "2026-01-01T00:00:00Z".into(),
            author_type: "Assistant".into(),
            ..Default::default()
        },
        TaskMessage {
            timestamp: "broken".into(),
            ..Default::default()
        },
    ];
    assert_eq!(since_assignment(&history, "2026-01-02T00:00:00Z").len(), 1);
    assert_eq!(since_assignment(&history, "broken").len(), 2);
    assert_eq!(since_assignment(&history, " 2026-01-02T00:00:00 ").len(), 1);
    assert!(!mention_pending(
        true,
        history.iter().take(1).map(|m| (m, true))
    ));
    assert!(mention_pending(false, history.iter().map(|m| (m, true))));
}

#[test]
fn linked_pull_timestamp_ties_keep_the_first_observed_state() {
    for states in [["merged", "closed"], ["closed", "merged"]] {
        assert_eq!(
            linked_pull_state(states.iter().map(|s| (*s, "same"))),
            Some(states[0])
        );
    }
    assert_eq!(
        linked_pull_state([("merged", "later"), ("open", "earlier")]),
        Some("open")
    );
    assert_eq!(
        linked_pull_state([("closed", "earlier"), ("merged", "later")]),
        Some("merged")
    );
    assert_eq!(linked_pull_state([]), None);
}

#[test]
fn repair_failures_resume_but_rate_limits_still_hold() {
    let now = Utc::now();
    for lane in ["ready", "in_progress"] {
        for repair in [false, true] {
            for reason in ["failed", "rate_limited"] {
                let state = WorkflowStatus::from_payload(&json!({"kind":"workflow_error","reason":reason,"person_id":"aiko","retry_after_at":(now+chrono::Duration::hours(1)).to_rfc3339()})).unwrap();
                let d = select_ticket(
                    lane,
                    Conversation::Answered,
                    Some(&state),
                    false,
                    Some("merged"),
                    TicketPolicy {
                        repair,
                        work_status: None,
                    },
                    now,
                );
                assert_eq!(d, (repair && reason == "failed").then_some("working_lane"));
            }
        }
    }
}

#[test]
fn recorded_ticket_work_controls_resume_after_merge() {
    use gb_base::service::WorkflowStatusReason::*;
    for state in [Completed, WorkRemaining, Asking, Blocked, AwaitingChecks] {
        for pull in [None, Some("open"), Some("merged"), Some("closed")] {
            let d = select_ticket(
                "in_progress",
                Conversation::Answered,
                None,
                false,
                pull,
                TicketPolicy {
                    repair: false,
                    work_status: Some(state),
                },
                Utc::now(),
            );
            assert_eq!(
                d,
                (state == WorkRemaining && matches!(pull, Some("merged" | "closed")))
                    .then_some("working_lane")
            );
        }
    }
}

fn run(at: &str, completed: bool, hold: Option<&str>) -> RecordedRun {
    RecordedRun {
        run_id: at.into(),
        url: "T".into(),
        started_at: parse_timestamp(at),
        completed,
        states: hold
            .map(|reason| {
                vec![(
                    "T".to_owned(),
                    WorkflowStatus::from_payload(
                        &json!({"kind":"workflow_error","reason":reason,"person_id":"aiko"}),
                    )
                    .unwrap(),
                )]
            })
            .unwrap_or_default(),
    }
}
fn said(at: &str, mine: bool) -> TaskMessage {
    TaskMessage {
        timestamp: at.into(),
        author_type: if mine { "Assistant" } else { "User" }.into(),
        ..Default::default()
    }
}

#[test]
fn a_recorded_run_answers_the_comments_before_its_start() {
    let history = RunHistory::new(vec![
        run("2026-01-03T00:00:00Z", true, None),
        run("2026-01-01T00:00:00Z", false, None),
    ]);
    let runs = settled_since(&history, "T", "");
    // A run that recorded nothing is no answer.
    assert_eq!(runs.len(), 1);
    let comments = [
        said("2026-01-02T00:00:00Z", false),
        said("2026-01-03T00:00:00Z", false),
        said("2026-01-04T00:00:00Z", true),
    ];
    // Only someone else's comment after the run started is unanswered; the
    // member's own comment and a comment at the start are not.
    assert!(unanswered(&comments, &runs).is_empty());
    assert_eq!(conversation(&runs, &[]), Conversation::Answered);
    let later = [said("2026-01-03T00:00:01Z", false)];
    let fresh = unanswered(&later, &runs);
    assert_eq!(fresh.len(), 1);
    assert_eq!(conversation(&runs, &fresh), Conversation::Unanswered);
    assert_eq!(conversation(&[], &[]), Conversation::Silent);
    assert_eq!(unanswered(&comments, &[]).len(), 2);
    // Runs before the assignment are someone else's work.
    assert!(settled_since(&history, "T", "2026-01-04T00:00:00Z").is_empty());
    assert!(settled_since(&history, "other", "").is_empty());
}

#[test]
fn a_failed_or_rate_limited_run_is_settled_and_holds() {
    let history = RunHistory::new(vec![
        run("2026-01-01T00:00:00Z", true, None),
        run("2026-01-02T00:00:00Z", false, Some("failed")),
    ]);
    let runs = settled_since(&history, "T", "");
    assert_eq!(runs.len(), 2);
    let hold = runs.last().unwrap().hold("T");
    assert_eq!(hold.map(|s| s.reason()), Some(WorkflowStatusReason::Failed));
    let d = select_ticket(
        "in_progress",
        conversation(&runs, &[]),
        hold,
        false,
        None,
        TicketPolicy::default(),
        Utc::now(),
    );
    assert_eq!(d, None);
    let later = [said("2026-01-02T00:00:01Z", false)];
    let d = select_ticket(
        "in_progress",
        conversation(&runs, &unanswered(&later, &runs)),
        hold,
        false,
        None,
        TicketPolicy::default(),
        Utc::now(),
    );
    assert_eq!(d, Some("issue_comment"));
}
