//! Run completion through a workflow guest's member commands: the evidence
//! each completion needs, its waiting recipients, awaited checks, repair runs
//! and remaining ticket work, observed in the replies, the run journal and the
//! embedded code host.
use super::entry_support::*;
use super::tests::fixture;
use super::*;
use gb_observability::runs::Completion;

const DONE: &[&str] = &[];

fn chat_subject() -> gb_environment::broker::ChatSubject {
    gb_environment::broker::ChatSubject {
        service: "local".into(),
        channel_id: "C1".into(),
        thread_id: "M1".into(),
        event_id: "C1:M1".into(),
        self_user_id: "local-aiko".into(),
    }
}
/// A chat event's run whose source thread has been checked for updates, so
/// it may write: the receiver is ready and nothing new is queued.
async fn checked_chat_run(native: &Native, run_id: &str) -> Run {
    journal(
        native,
        run_id,
        "chat",
        &[("chat_batch", json!({"event_ids":["C1:M1"]}))],
    );
    let subject = chat_subject();
    crate::member::chat_updates::Heartbeat::new(&native.workspace)
        .save(
            &crate::member::chat_updates::Subject {
                service: subject.service.clone(),
                channel_id: subject.channel_id.clone(),
                thread_id: subject.thread_id.clone(),
                event_id: subject.event_id.clone(),
                self_user_id: subject.self_user_id.clone(),
            },
            "aiko",
            "ready",
            chrono::Utc::now().timestamp_millis() as f64 / 1000.0,
            0.0,
        )
        .unwrap();
    let run = chat_run(native, run_id);
    assert_eq!(
        run.ok(&["chat", "updates", "--person", "aiko"], "").await["status"],
        "up_to_date"
    );
    run
}
fn chat_run(native: &Native, run_id: &str) -> Run {
    let mut invocation = invocation(run_id, "chat", "local:C1:M1");
    invocation.chat_subject = Some(chat_subject());
    Run::new(native, invocation)
}
fn result(native: &Native, run: &Run) -> Option<gb_observability::runs::RunResult> {
    run.record(native).unwrap().result
}
fn comment(url: &str) -> [&str; 7] {
    [
        "ticket",
        "comment",
        "--person",
        "aiko",
        "--url",
        url,
        "--content-stdin",
    ]
}
async fn ticket_comments(native: &Native, ticket: &str) -> usize {
    TicketAgent::read(
        &tickets(native, "aiko"),
        Resource::TicketComments,
        ticket,
        None,
        "",
    )
    .await
    .unwrap()
    .items()
    .len()
}

#[tokio::test]
async fn completion_requires_its_own_evidence_counts_a_retried_reaction_once_and_masks_the_summary()
{
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    secret(&native, "TEST_SENTINEL", "secret-sentinel");
    chat_history(&native, &[("M1", "M1"), ("M2", "M2")]);
    let ticket = ticket(&native, "Answered", None).await;
    let run = Run::new(&native, invocation("run", "command", "command-identity"));
    refused(
        &run.complete("task complete", "done", DONE, "summary").await,
        "capabilities.task_runs.evidence_required",
        &[],
    );
    run.ok(&comment(&ticket), "answer").await;
    for message in ["M1", "M1", "M2"] {
        run.ok(
            &[
                "chat",
                "reaction",
                "add",
                "--person",
                "aiko",
                "--channel-id",
                "C1",
                "--message-id",
                message,
                "--reaction",
                "ack",
            ],
            "",
        )
        .await;
    }
    let done = ok(&run
        .complete("task complete", "done", DONE, "summary secret-sentinel")
        .await);
    assert_eq!(done["run_id"], "run");
    assert_eq!(done["evidence_count"], 2);
    assert!(!done.to_string().contains("secret-sentinel"), "{done}");
    let record = run.record(&native).unwrap();
    assert_eq!(
        evidence(&record)
            .iter()
            .filter(|kind| **kind == "chat_reaction")
            .count(),
        2
    );
    assert!(!record.safe_summary.contains("secret-sentinel"));
    let status = run.ok(&["task", "status", "--person", "aiko"], "").await;
    assert_eq!(status["status"], "done");
    assert_eq!(status["run_id"], "run");
}

#[tokio::test]
async fn asking_and_blocked_need_a_comment_and_another_member_cannot_complete_the_run() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    teammate(&native, "yuki");
    let ticket = ticket(&native, "Question", None).await;
    let run = Run::new(&native, invocation("run", "command", "command-identity"));
    for status in ["asking", "blocked"] {
        refused(
            &run.complete("task complete", status, DONE, "reason").await,
            "capabilities.task_runs.comment_required",
            &[("run_id", "run"), ("status", status)],
        );
    }
    run.ok(&comment(&ticket), "question").await;
    let mut foreign = invocation("run", "command", "command-identity");
    foreign.person_id = "yuki".into();
    let foreign = Run::new(&native, foreign);
    let answer = foreign
        .call(
            &[
                "task",
                "complete",
                "--person",
                "yuki",
                "--status",
                "blocked",
                "--content-stdin",
            ],
            "reason",
        )
        .await;
    refused(&answer, "capabilities.task_runs.identity_changed", &[]);
    assert!(result(&native, &run).is_none());
}

#[tokio::test]
async fn published_code_needs_a_pull_request_and_only_pushes_with_a_comment_complete() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    main_branch(&native, false);
    let commented = pull(&native, "commented", "aiko", &[]).await;
    for (index, (kind, payload, commented_pull, accepted)) in [
        ("git_commit", json!({"commit_sha":"head"}), false, false),
        ("git_push", json!({"pushed":true}), false, false),
        ("git_push", json!({"pushed":true}), true, true),
        (
            "git_publish",
            json!({"pushed":true,"commit_sha":null}),
            true,
            true,
        ),
        (
            "git_publish",
            json!({"pushed":true,"commit_sha":"head"}),
            true,
            false,
        ),
    ]
    .into_iter()
    .enumerate()
    {
        let run_id = format!("git-{index}");
        journal(&native, &run_id, "command", &[(kind, payload.clone())]);
        let run = Run::new(&native, invocation(&run_id, "command", "command-identity"));
        if commented_pull {
            run.ok(
                &[
                    "pr",
                    "comment",
                    "--person",
                    "aiko",
                    "--url",
                    &commented,
                    "--content-stdin",
                ],
                "result",
            )
            .await;
        }
        let answer = run.complete("task complete", "done", DONE, "summary").await;
        let context = format!("{kind}/{payload}/{commented_pull}");
        if accepted {
            assert_eq!(ok(&answer)["status"], "done", "{context}");
        } else {
            refused(&answer, "capabilities.task_runs.evidence_required", &[]);
            assert!(result(&native, &run).is_none(), "{context}");
        }
    }
    // A publish of a commit completes once its pull request is opened.
    commit(
        &native,
        "published",
        Some(&repository_git(&native, &["rev-parse", "refs/heads/main"])),
        "readme",
        "published",
    );
    journal(
        &native,
        "publish",
        "command",
        &[("git_publish", json!({"pushed":true,"commit_sha":"head"}))],
    );
    let run = Run::new(
        &native,
        invocation("publish", "command", "command-identity"),
    );
    run.ok(
        &[
            "pr",
            "create",
            "--person",
            "aiko",
            "--repo",
            "acme/demo",
            "--head",
            "published",
            "--base",
            "main",
            "--title",
            "Published",
            "--content-stdin",
        ],
        "body",
    )
    .await;
    assert_eq!(
        ok(&run.complete("task complete", "done", DONE, "summary").await)["status"],
        "done"
    );
    assert_eq!(
        evidence(&run.record(&native).unwrap()),
        ["git_publish", "pr_create"]
    );
}

#[tokio::test]
async fn waiting_names_only_members_a_commented_target_reaches() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    teammate(&native, "yuki");
    teammate(&native, "kenji");
    member(
        &native,
        "ren",
        json!({"name":"Ren","person_type":"agent"}),
        json!({"is_active":false,"routine_commands":["workflows/ticket_driven_workflow"]}),
    );
    member(
        &native,
        "hana",
        json!({"name":"Hana","person_type":"human"}),
        json!({"is_active":false}),
    );
    // An active agent that patrols no tickets receives no waiting work.
    member(
        &native,
        "mio",
        json!({"name":"Mio","person_type":"agent"}),
        json!({"is_active":true,"routine_commands":[]}),
    );
    // Each teammate patrols the ready ticket assigned to it.
    let yukis = ticket(&native, "For yuki", Some("yuki")).await;
    let kenjis = ticket(&native, "For kenji", Some("kenji")).await;
    for (index, (recipients, commented, refusal)) in [
        (vec!["yuki"], true, None),
        (vec!["yuki", "yuki"], true, None),
        (vec!["yuki", "kenji"], true, None),
        (vec!["ren"], true, Some(("waiting_item", "ren"))),
        (vec!["mio"], true, Some(("waiting_item", "mio"))),
        (vec!["missing"], true, Some(("waiting_member", "missing"))),
        (vec!["aiko"], true, Some(("waiting_member", "aiko"))),
        (vec!["yuki"], false, Some(("waiting_item", "yuki"))),
        (vec!["hana"], true, None),
        (vec![], true, None),
    ]
    .into_iter()
    .enumerate()
    {
        let run = Run::new(
            &native,
            invocation(&format!("wait-{index}"), "command", "source-ticket"),
        );
        if commented {
            run.ok(&comment(&yukis), "question").await;
            run.ok(&comment(&kenjis), "question").await;
        } else {
            run.ok(
                &[
                    "ticket", "update", "--person", "aiko", "--url", &yukis, "--title", "Changed",
                ],
                "",
            )
            .await;
        }
        let waiting = recipients
            .iter()
            .flat_map(|r| ["--waiting-for", *r])
            .collect::<Vec<_>>();
        let answer = run
            .complete("task complete", "asking", &waiting, "question")
            .await;
        let context = format!("{recipients:?} {commented}");
        if let Some((key, person)) = refusal {
            refused(
                &answer,
                &format!("capabilities.task_runs.{key}"),
                &[("person", person)],
            );
            assert!(result(&native, &run).is_none(), "{context}");
            continue;
        }
        let answer = ok(&answer);
        assert_eq!(answer["subject_id"], "source-ticket", "{context}");
        let distinct = recipients.iter().collect::<std::collections::BTreeSet<_>>();
        assert_eq!(
            answer["waiting_for"].as_array().unwrap().len(),
            distinct.len(),
            "{context}"
        );
        if recipients.is_empty() {
            assert_eq!(
                answer["notification"],
                crate::i18n::t("en", "capabilities.task_runs.owner_notified", &[])
            );
        }
    }
    // Only a run that waits names whom it waits for.
    let run = Run::new(&native, invocation("wait-done", "command", "source-ticket"));
    run.ok(&comment(&yukis), "answer").await;
    refused(
        &run.complete("task complete", "done", &["--waiting-for", "yuki"], "done")
            .await,
        "capabilities.task_runs.waiting_status",
        &[],
    );
    assert!(result(&native, &run).is_none());
    // Without a code host, the commented ticket alone decides who receives it.
    let project = native
        .workspace
        .join(".guildbotics/config/team/project.yml");
    let mut config: Value = serde_json::from_slice(&std::fs::read(&project).unwrap()).unwrap();
    config["services"]["code_hosting_service"]["name"] = "github".into();
    std::fs::write(&project, config.to_string()).unwrap();
    let run = Run::new(
        &native,
        invocation("wait-tickets", "command", "source-ticket"),
    );
    run.ok(&comment(&yukis), "question").await;
    let answer = ok(&run
        .complete("task complete", "asking", &["--waiting-for", "yuki"], "q")
        .await);
    assert_eq!(answer["waiting_for"], json!(["yuki"]));
}

#[tokio::test]
async fn a_recipient_lookup_failure_fails_the_completion_without_recording_it() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    teammate(&native, "yuki");
    let ticket = ticket(&native, "For yuki", Some("yuki")).await;
    // yuki's work cannot be read: one of its run journals is malformed.
    journal_of(&native, "yuki", "yukis-run", "ticket", &[]);
    std::fs::write(
        native
            .workspace
            .join(".guildbotics/state/task-runs/yukis-run/result.json"),
        "not json",
    )
    .unwrap();
    let run = Run::new(&native, invocation("run", "command", "source-ticket"));
    run.ok(&comment(&ticket), "question").await;
    refused(
        &run.complete("task complete", "asking", &["--waiting-for", "yuki"], "q")
            .await,
        "capabilities.task_runs.store_failed",
        &[],
    );
    assert!(result(&native, &run).is_none());
    // A run whose own journal is malformed cannot report its status.
    std::fs::write(
        native
            .workspace
            .join(".guildbotics/state/task-runs/run/result.json"),
        "not json",
    )
    .unwrap();
    let mut reader = invocation("run", "command", "source-ticket");
    reader.access.read_only = true;
    refused(
        &Run::new(&native, reader)
            .call(&["task", "status", "--person", "aiko"], "")
            .await,
        "capabilities.task_runs.store_failed",
        &[],
    );
}

#[tokio::test]
async fn each_subject_completes_with_its_own_evidence_and_chat_events_complete_by_chat() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    main_branch(&native, false);
    chat_history(&native, &[("M1", "M1")]);
    let ticket = ticket(&native, "Chat ticket", None).await;
    let pr = pull(&native, "feature", "aiko", &[]).await;
    let head = code(&native, "aiko").pull_view(&pr).await.unwrap().head_sha;
    let inline = ok(&hub(
        &native,
        &[
            "pr",
            "review-comment",
            "--person",
            "aiko",
            "--url",
            &pr,
            "--head",
            &head,
            "--path",
            "readme",
            "--line",
            "1",
            "--side",
            "RIGHT",
            "--content-stdin",
        ],
        "inline",
    )
    .await);
    let inline = inline["id"].as_str().unwrap();
    let pr_args = |command: &'static str| -> Vec<String> {
        let mut args = vec!["pr", command, "--person", "aiko", "--url", pr.as_str()]
            .into_iter()
            .map(str::to_owned)
            .collect::<Vec<_>>();
        let extra: Vec<&str> = match command {
            "review" => vec![
                "--event",
                "comment",
                "--head",
                head.as_str(),
                "--content-stdin",
            ],
            "review-comment" => vec![
                "--head",
                head.as_str(),
                "--path",
                "readme",
                "--line",
                "1",
                "--side",
                "RIGHT",
                "--content-stdin",
            ],
            "reply" => vec!["--reply-target-id", inline, "--content-stdin"],
            "update" => vec!["--title", "Updated"],
            _ => vec!["--content-stdin"],
        };
        args.extend(extra.into_iter().map(str::to_owned));
        args
    };

    // A chat event's run completes by chat; a noop or a post is its evidence.
    let run = chat_run(&native, "chat-noop");
    run.ok(
        &["chat", "noop", "--person", "aiko", "--content-stdin"],
        "nothing to add",
    )
    .await;
    refused(
        &run.complete("task complete", "done", DONE, "summary").await,
        "cli.member.run.chat_event",
        &[],
    );
    assert_eq!(
        ok(&run.complete("chat complete", "done", DONE, "summary").await)["status"],
        "done"
    );
    let run = checked_chat_run(&native, "chat-ticket").await;
    run.ok(&comment(&ticket), "answer").await;
    refused(
        &run.complete("chat complete", "done", DONE, "summary").await,
        "capabilities.task_runs.evidence_required",
        &[],
    );
    let run = chat_run(&native, "chat-asking-noop");
    run.ok(
        &["chat", "noop", "--person", "aiko", "--content-stdin"],
        "noop",
    )
    .await;
    refused(
        &run.complete("chat complete", "asking", DONE, "summary")
            .await,
        "capabilities.task_runs.evidence_required",
        &[],
    );
    let run = checked_chat_run(&native, "chat-asking-reply").await;
    run.ok(
        &[
            "chat",
            "reply",
            "--person",
            "aiko",
            "--channel-id",
            "C1",
            "--thread-id",
            "M1",
            "--content-stdin",
        ],
        "Which one?",
    )
    .await;
    assert_eq!(
        ok(&run
            .complete("chat complete", "asking", DONE, "summary")
            .await)["status"],
        "asking"
    );
    // Reception being unavailable still lets the run record that it is blocked.
    let run = chat_run(&native, "chat-blocked");
    let blocked = ok(&run
        .complete("chat complete", "blocked", DONE, "reception unavailable")
        .await);
    assert_eq!(blocked["status"], "blocked");
    refused(
        &run.call(&["task", "status", "--person", "aiko"], "").await,
        "cli.member.run.chat_event",
        &[],
    );

    // A chat thread's run is not a chat event's: chat completion does not apply.
    let run = Run::new(&native, invocation("thread-noop", "chat", "thread"));
    refused(
        &run.call(
            &["chat", "noop", "--person", "aiko", "--content-stdin"],
            "x",
        )
        .await,
        "cli.member.chat_updates.invalid_run",
        &[],
    );
    refused(
        &run.complete("chat complete", "done", DONE, "summary").await,
        "cli.member.chat_updates.invalid_run",
        &[],
    );
    refused(
        &run.complete("task complete", "done", DONE, "summary").await,
        "capabilities.task_runs.evidence_required",
        &[],
    );
    for (index, (kind, command, status, accepted)) in [
        ("chat", "update", "done", true),
        ("chat", "comment", "asking", true),
        ("command", "review", "done", true),
        ("command", "review-comment", "done", true),
        ("command", "reply", "done", true),
        ("command", "update", "blocked", false),
    ]
    .into_iter()
    .enumerate()
    {
        let run_id = format!("{kind}-{index}");
        let run = Run::new(&native, invocation(&run_id, kind, "source"));
        let args = pr_args(command);
        run.ok(
            &args.iter().map(String::as_str).collect::<Vec<_>>(),
            "content",
        )
        .await;
        let answer = run
            .complete("task complete", status, DONE, "safe summary")
            .await;
        if accepted {
            assert_eq!(ok(&answer)["status"], status, "{kind}/{command}");
        } else {
            refused(
                &answer,
                "capabilities.task_runs.comment_required",
                &[("run_id", &run_id), ("status", status)],
            );
        }
    }
}

#[tokio::test]
async fn awaiting_checks_records_each_running_pull_request_and_keeps_the_chat_gate() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    // A chat event's run cannot wait while its source thread is unchecked.
    journal(
        &native,
        "chat",
        "chat",
        &[("chat_batch", json!({"event_ids":["C1:M1"]}))],
    );
    let run = chat_run(&native, "chat");
    refused(
        &run.call(
            &["checks", "await", "--person", "aiko", "--content-stdin"],
            "summary",
        )
        .await,
        "cli.member.chat_updates.required",
        &[
            ("person", "aiko"),
            (
                "reason",
                &crate::i18n::t("en", "cli.member.chat_updates.unavailable", &[]),
            ),
        ],
    );
    assert_eq!(evidence(&run.record(&native).unwrap()), ["chat_batch"]);

    let main = main_branch(&native, true);
    let await_checks = ["checks", "await", "--person", "aiko", "--content-stdin"];
    // With no pull request of its own there is nothing to wait for.
    let idle = Run::new(&native, invocation("idle", "command", "command-identity"));
    refused(
        &idle.call(&await_checks, "summary").await,
        "cli.member.checks_none",
        &[],
    );
    assert!(self::result(&native, &idle).is_none());
    let run = Run::new(&native, invocation("run", "command", "command-identity"));
    let mut pulls = vec![];
    for branch in ["pending", "ready"] {
        commit(&native, branch, Some(&main), "readme", branch);
        let created = run
            .ok(
                &[
                    "pr",
                    "create",
                    "--person",
                    "aiko",
                    "--repo",
                    "acme/demo",
                    "--head",
                    branch,
                    "--base",
                    "main",
                    "--title",
                    branch,
                    "--content-stdin",
                ],
                "body",
            )
            .await;
        let url = created["url"].as_str().unwrap().to_owned();
        let head = code(&native, "aiko")
            .pull_view(&url)
            .await
            .unwrap()
            .head_sha;
        pulls.push((url, head));
    }
    let [(pending, pending_head), (ready, ready_head)] = &pulls[..] else {
        unreachable!()
    };
    check(&native, "ready", ready_head, Some("success")).await;
    let result = run
        .ok(
            &["checks", "await", "--person", "aiko", "--content-stdin"],
            "summary",
        )
        .await;
    assert_eq!(result["status"], "awaiting_checks");
    let readiness = result["pr_readiness"].as_array().unwrap();
    assert_eq!(readiness.len(), 2);
    assert_eq!(readiness[0]["url"], pending.as_str());
    assert_eq!(readiness[0]["head_sha"], pending_head.as_str());
    assert_eq!(readiness[0]["required_checks"], "running");
    assert_eq!(readiness[1]["url"], ready.as_str());
    assert_eq!(readiness[1]["head_sha"], ready_head.as_str());
    assert_eq!(readiness[1]["required_checks"], "passed");
    // The wait is the run's record of each pull request still running, with
    // the work it resumes and the head it awaits; neither is announced.
    for url in [pending, ready] {
        let comments = code(&native, "aiko")
            .read(Resource::PullRequestComments, url, None, "")
            .await
            .unwrap();
        assert!(comments.items().iter().all(|c| c["meta"].is_null()));
    }
    let record = run.record(&native).unwrap();
    assert_eq!(
        record.schema_version,
        gb_base::files::SHARED_RECORD_SCHEMA_VERSION
    );
    let waits = record
        .provider_evidence
        .iter()
        .filter(|e| e["type"] == "checks_awaited")
        .map(|e| &e["payload"])
        .collect::<Vec<_>>();
    assert_eq!(waits.len(), 1);
    assert_eq!(waits[0]["target"]["url"], pending.as_str());
    assert_eq!(
        waits[0]["meta"],
        json!({"kind":"workflow_error","routing":"suppress","reason":"awaiting_checks",
            "person_id":"aiko","run_id":"run","subject":"command-identity","head":pending_head,
            "work_kind":"command","work_identity":"command-identity"})
    );
    assert_eq!(
        record.result.as_ref().unwrap().status,
        Completion::AwaitingChecks
    );

    // A ticket run waits for the pull request its push reported, and its
    // outcome is the ticket work's record.
    let work = ticket(&native, "Awaited work", None).await;
    journal(
        &native,
        "ticket-wait",
        "ticket",
        &[(
            "git_push",
            json!({"branch":"pending","pushed":true,"pull_requests":[{"url":pending}]}),
        )],
    );
    let ticket_run = Run::new(&native, invocation("ticket-wait", "ticket", &work));
    let waited = ticket_run.ok(&await_checks, "summary").await;
    assert_eq!(waited["status"], "awaiting_checks");
    assert_eq!(waited["pr_readiness"][0]["url"], pending.as_str());
    let record = ticket_run.record(&native).unwrap();
    let work_status = |record: &gb_observability::runs::RunRecord| {
        record
            .provider_evidence
            .iter()
            .find(|e| e["type"] == "ticket_work")
            .unwrap()["payload"]["status"]["reason"]
            .clone()
    };
    assert_eq!(work_status(&record), "awaiting_checks");
    assert_eq!(
        evidence(&record),
        ["git_push", "checks_awaited", "ticket_work"]
    );
    for status in ["asking", "blocked"] {
        let run = Run::new(
            &native,
            invocation(&format!("ticket-{status}"), "ticket", &work),
        );
        run.ok(&comment(&work), "question").await;
        assert_eq!(
            ok(&run.complete("task complete", status, DONE, "reason").await)["status"],
            status
        );
        assert_eq!(work_status(&run.record(&native).unwrap()), status);
    }

    // A failed required check is not awaited: the run must act on it.
    commit(&native, "failing", Some(&main), "readme", "failing");
    let failing_run = Run::new(
        &native,
        invocation("failing", "command", "command-identity"),
    );
    let failing = failing_run
        .ok(
            &[
                "pr",
                "create",
                "--person",
                "aiko",
                "--repo",
                "acme/demo",
                "--head",
                "failing",
                "--base",
                "main",
                "--title",
                "failing",
                "--content-stdin",
            ],
            "body",
        )
        .await["url"]
        .as_str()
        .unwrap()
        .to_owned();
    let head = code(&native, "aiko")
        .pull_view(&failing)
        .await
        .unwrap()
        .head_sha;
    check(&native, "failing", &head, Some("failure")).await;
    refused(
        &failing_run.call(&await_checks, "summary").await,
        "cli.member.checks_not_awaitable",
        &[("blockers", &format!("{failing}: failed"))],
    );
    assert!(self::result(&native, &failing_run).is_none());
}

fn repair(
    run_id: &str,
    work_kind: &str,
    work_identity: &str,
) -> gb_environment::broker::Invocation {
    let mut invocation = invocation(run_id, work_kind, work_identity);
    invocation.repair = true;
    invocation
}

#[tokio::test]
async fn a_repair_run_completes_only_after_acting_and_never_hands_off() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    main_branch(&native, false);
    let ticket = ticket(&native, "Report", None).await;
    let pr = pull(&native, "feature", "aiko", &[]).await;
    let head = code(&native, "aiko").pull_view(&pr).await.unwrap().head_sha;
    check(&native, "feature", &head, Some("failure")).await;
    let checks = code(&native, "aiko")
        .readiness(&pr, false, MAX_LOG_TAIL_BYTES)
        .await
        .unwrap()
        .report
        .checks;
    let job = format!(
        "{}/workspaces/acme/repos/demo/jobs/{}",
        native.branvil.as_ref().unwrap().base_url(),
        checks[0].attempt_id.as_deref().unwrap()
    );
    let run = Run::new(&native, repair("run", "command", "command-identity"));
    run.ok(&comment(&ticket), "report").await;
    for status in ["asking", "blocked", "done"] {
        refused(
            &run.complete("task complete", status, DONE, "summary").await,
            "capabilities.task_runs.repair_required",
            &[],
        );
    }
    let retried = run
        .ok(
            &["checks", "retry", "--person", "aiko", "--job-url", &job],
            "",
        )
        .await;
    assert_ne!(retried["url"], job.as_str());
    assert_eq!(
        ok(&run.complete("task complete", "done", DONE, "retried").await)["status"],
        "done"
    );
}

/// Main's verification fails each automatic retry, so the code host opens its
/// repair ticket.
async fn repair_ticket(native: &Native, main: &str) -> String {
    let owner = &native.fixture.as_ref().unwrap().owner;
    let state = || async {
        serde_json::to_value(owner.repos_verification("acme/demo").await.unwrap()).unwrap()
    };
    let mut poke = 0;
    tokio::time::timeout(Duration::from_secs(60), async {
        loop {
            let before = state().await;
            if let Some(url) = before["repair"]["url"].as_str() {
                return url.to_owned();
            }
            check(native, "main", main, Some("failure")).await;
            // A new pull request registers its checks, which advances the verification.
            poke += 1;
            pull(native, &format!("verify-{poke}"), "aiko", &[]).await;
            for _ in 0..100 {
                let now = state().await;
                if now["current"] != before["current"] || now["repair"].is_object() {
                    break;
                }
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
        }
    })
    .await
    .expect("main's failed verification did not open its repair ticket")
}

#[tokio::test]
async fn a_report_only_repair_run_needs_an_open_pull_request_of_the_repair_ticket() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let main = main_branch(&native, false);
    let repair_ticket = repair_ticket(&native, &main).await;
    let ordinary = ticket(&native, "Ordinary", None).await;
    for (is_repair, ticket) in [(true, &repair_ticket), (false, &ordinary)] {
        let pr = pull(
            &native,
            &format!("feature-{is_repair}"),
            "owner",
            &[TicketLink {
                url: ticket.clone(),
                closes: false,
            }],
        )
        .await;
        let head = code(&native, "aiko").pull_view(&pr).await.unwrap().head_sha;
        let inline = ok(&hub(
            &native,
            &[
                "pr",
                "review-comment",
                "--person",
                "aiko",
                "--url",
                &pr,
                "--head",
                &head,
                "--path",
                "readme",
                "--line",
                "1",
                "--side",
                "RIGHT",
                "--content-stdin",
            ],
            "inline",
        )
        .await)["id"]
            .as_str()
            .unwrap()
            .to_owned();
        // Every run reports while the pull request is open; half complete after it closed.
        let mut runs = vec![];
        for open in [true, false] {
            for (kind, report, origin) in [
                ("ticket", "pr comment", ticket.as_str()),
                ("pull_request_review", "pr reply", pr.as_str()),
                ("pull_request", "pr reaction add", pr.as_str()),
                ("ticket", "ticket comment", ticket.as_str()),
            ] {
                let run_id = format!("repair-{is_repair}-{open}-{}", runs.len());
                let run = Run::new(&native, repair(&run_id, kind, origin));
                let mut args = report.split_whitespace().collect::<Vec<_>>();
                args.extend(["--person", "aiko", "--url"]);
                args.push(if report == "ticket comment" {
                    ticket
                } else {
                    &pr
                });
                let stdin = match report {
                    "pr reply" => {
                        args.extend(["--reply-target-id", inline.as_str(), "--content-stdin"]);
                        "reply"
                    }
                    "pr reaction add" => {
                        args.extend(["--comment-id", inline.as_str(), "--reaction", "ack"]);
                        ""
                    }
                    _ => {
                        args.push("--content-stdin");
                        "report"
                    }
                };
                run.ok(&args, stdin).await;
                runs.push((open, report, run));
            }
        }
        for (open, report, run) in &runs {
            if !open {
                continue;
            }
            complete_repair(&native, run, *open, is_repair, report).await;
        }
        close_pull(&native, &pr).await;
        for (open, report, run) in &runs {
            if *open {
                continue;
            }
            complete_repair(&native, run, *open, is_repair, report).await;
        }
    }
}
async fn complete_repair(native: &Native, run: &Run, open: bool, is_repair: bool, report: &str) {
    let answer = run.complete("task complete", "done", DONE, "repair").await;
    let context = format!("open={open}, repair={is_repair}, report={report}");
    if open && is_repair {
        assert_eq!(ok(&answer)["status"], "done", "{context}");
    } else {
        assert_ne!(answer.exit_code, 0, "{context}");
        refused(&answer, "capabilities.task_runs.repair_required", &[]);
        assert!(result(native, run).is_none(), "{context}");
    }
}

#[tokio::test]
async fn ticket_completion_records_the_work_outcome_and_needs_a_matching_pull_request() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    main_branch(&native, false);
    let project = native
        .workspace
        .join(".guildbotics/config/team/project.yml");
    let english = std::fs::read_to_string(&project).unwrap();
    for (remains, link) in [
        (false, "none"),
        (true, "none"),
        (true, "open"),
        (false, "open"),
        (false, "closes"),
        (false, "other_author"),
        (false, "closed"),
        (true, "merged"),
        (true, "closed"),
    ] {
        let ticket = ticket(&native, &format!("Outcome {remains}-{link}"), None).await;
        if link != "none" {
            let branch = format!("feature-{remains}-{link}");
            let mut links = vec![TicketLink {
                url: ticket.clone(),
                closes: link == "closes",
            }];
            if link == "open" {
                // Closing another ticket does not close this one.
                links.push(TicketLink {
                    url: self::ticket(&native, "Another ticket", None).await,
                    closes: true,
                });
            }
            let author = if link == "other_author" {
                "owner"
            } else {
                "aiko"
            };
            let pull = pull(&native, &branch, author, &links).await;
            match link {
                "merged" => merge_pull(&native, &pull).await,
                "closed" => close_pull(&native, &pull).await,
                _ => {}
            }
        }
        let run_id = format!("ticket-{remains}-{link}");
        let run = Run::new(&native, invocation(&run_id, "ticket", &ticket));
        let flags: &[&str] = if remains { &["--work-remains"] } else { &[] };
        // An outcome cannot replace the run's own write evidence.
        let answer = run
            .complete("task complete", "done", flags, "summary")
            .await;
        assert_ne!(answer.exit_code, 0, "{remains}/{link}");
        assert_eq!(ticket_comments(&native, &ticket).await, 0);
        run.ok(&comment(&ticket), "progress").await;
        let answer = run
            .complete("task complete", "done", flags, "summary")
            .await;
        let refusal = if remains && link != "open" {
            Some("capabilities.task_runs.work_remains_open_pr")
        } else if !remains && link == "open" {
            Some("capabilities.task_runs.closing_link_required")
        } else {
            None
        };
        if let Some(key) = refusal {
            refused(&answer, key, &[]);
            if key == "capabilities.task_runs.closing_link_required" {
                std::fs::write(&project, english.replace("\"en\"", "\"ja\"")).unwrap();
                let japanese = run
                    .complete("task complete", "done", flags, "summary")
                    .await;
                std::fs::write(&project, &english).unwrap();
                assert_ne!(japanese.stderr, answer.stderr);
                for message in [&answer.stderr, &japanese.stderr] {
                    assert!(
                        message.contains("member pr update --issue-url <ticket> --closes-issue"),
                        "{message}"
                    );
                    assert!(message.contains("--work-remains"), "{message}");
                }
            }
            assert_eq!(ticket_comments(&native, &ticket).await, 1);
            assert!(result(&native, &run).is_none());
            continue;
        }
        assert_eq!(ok(&answer)["status"], "done", "{remains}/{link}");
        // The outcome is the run's record; the ticket gets no notice.
        assert_eq!(ticket_comments(&native, &ticket).await, 1);
        let record = run.record(&native).unwrap();
        let status = &record
            .provider_evidence
            .iter()
            .find(|e| e["type"] == "ticket_work")
            .unwrap()["payload"]["status"];
        assert_eq!(
            status["reason"],
            if remains {
                "work_remaining"
            } else {
                "completed"
            }
        );
        assert_eq!(status["person_id"], "aiko");
        assert_eq!(status["run_id"], run_id.as_str());
        assert_eq!(status["work_kind"], "ticket");
        assert_eq!(status["work_identity"], ticket.as_str());
    }
}

#[tokio::test]
async fn remaining_work_needs_ticket_work_that_is_done_and_reads_every_linked_page() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let run = Run::new(
        &native,
        invocation("command", "command", "command-identity"),
    );
    for status in ["done", "asking", "blocked"] {
        refused(
            &run.complete("task complete", status, &["--work-remains"], "summary")
                .await,
            "capabilities.task_runs.work_remains_status",
            &[],
        );
    }
    main_branch(&native, false);
    let ticket = ticket(&native, "Pagination", None).await;
    let link = || {
        vec![TicketLink {
            url: ticket.clone(),
            closes: false,
        }]
    };
    let run = Run::new(&native, invocation("ticket", "ticket", &ticket));
    for status in ["asking", "blocked"] {
        refused(
            &run.complete("task complete", status, &["--work-remains"], "summary")
                .await,
            "capabilities.task_runs.work_remains_status",
            &[],
        );
    }
    run.ok(&comment(&ticket), "progress").await;
    // A page of the ticket's pull requests holds 30; all of the first are closed.
    for index in 0..30 {
        let closed = pull(&native, &format!("closed-{index}"), "aiko", &link()).await;
        close_pull(&native, &closed).await;
    }
    pull(&native, "unrelated", "aiko", &[]).await;
    refused(
        &run.complete("task complete", "done", &["--work-remains"], "summary")
            .await,
        "capabilities.task_runs.work_remains_open_pr",
        &[],
    );
    pull(&native, "open", "aiko", &link()).await;
    assert_eq!(
        ok(&run
            .complete("task complete", "done", &["--work-remains"], "summary")
            .await)["status"],
        "done"
    );
}

/// The chat receiver's heartbeat for `C1`, `age` seconds old.
fn heartbeat(native: &Native, state: &str, age: f64) {
    let subject = chat_subject();
    crate::member::chat_updates::Heartbeat::new(&native.workspace)
        .save(
            &crate::member::chat_updates::Subject {
                service: subject.service,
                channel_id: subject.channel_id,
                thread_id: subject.thread_id,
                event_id: subject.event_id,
                self_user_id: subject.self_user_id,
            },
            "aiko",
            state,
            chrono::Utc::now().timestamp_millis() as f64 / 1000.0 - age,
            0.0,
        )
        .unwrap();
}

#[tokio::test]
async fn chat_updates_deliver_the_threads_queued_input_and_writes_wait_until_it_is_read() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let updates = ["chat", "updates", "--person", "aiko"];
    // A Hub request is no chat event's run.
    refused(
        &hub(&native, &updates, "").await,
        "cli.member.chat_updates.invalid_run",
        &[],
    );
    journal(
        &native,
        "chat",
        "chat",
        &[("chat_batch", json!({"event_ids":["C1:M1"]}))],
    );
    let run = chat_run(&native, "chat");
    let write = comment("https://hub.test/tickets/1");
    let gated = |reason: &str| {
        (
            "cli.member.chat_updates.required",
            crate::i18n::t("en", &format!("cli.member.chat_updates.{reason}"), &[]),
        )
    };
    // While reception is not ready, updates say why and writes wait.
    for (state, age, status) in [
        (None, 0.0, "unavailable"),
        (Some("catching_up"), 0.0, "catching_up"),
        (Some("ready"), 60.0, "unavailable"),
    ] {
        if let Some(state) = state {
            heartbeat(&native, state, age);
        }
        let answer = run.ok(&updates, "").await;
        assert_eq!(
            answer,
            json!({"run_id":"chat","service":"local","channel_id":"C1","thread_id":"M1",
                "status":status,"messages":[],
                "reason":crate::i18n::t("en", &format!("cli.member.chat_updates.{status}"), &[])}),
            "{state:?}"
        );
        let (key, reason) = gated(status);
        refused(
            &run.call(&write, "reply").await,
            key,
            &[("person", "aiko"), ("reason", &reason)],
        );
    }
    assert_eq!(evidence(&run.record(&native).unwrap()), ["chat_batch"]);
    // Ready but not yet read: a noop needs no check, a write does.
    heartbeat(&native, "ready", 0.0);
    assert_eq!(
        run.ok(
            &["chat", "noop", "--person", "aiko", "--content-stdin"],
            "nothing new"
        )
        .await,
        json!({"service":"local","channel_id":"C1","thread_id":"M1","event_id":"C1:M1",
            "reason":"nothing new","noop":true})
    );
    let (key, reason) = gated("not_checked");
    refused(
        &run.call(&write, "reply").await,
        key,
        &[("person", "aiko"), ("reason", &reason)],
    );
    // Only others' unprocessed, status-free input of the source thread is
    // delivered, in order; the queue and the cursor are left as they were.
    let state = native
        .workspace
        .join(".guildbotics/state/chat_state/local/aiko");
    let event = |id: &str, thread: &str, author: &str, second: u32| {
        json!({"event_id":id,"channel_id":"C1","thread_id":thread,"message_id":id,
            "occurred_at":format!("2026-11-05T00:00:{second:02}Z"),"author_id":author,"text":id})
    };
    let mut early = event("E-early", "M1", "owner", 3);
    early.as_object_mut().unwrap().remove("channel_id");
    early["text"] = Value::Null;
    let mut status = event("E-status", "M1", "owner", 4);
    status["status"] =
        json!({"reason":"failed","person_id":"yuki","run_id":"other","subject":"C1:M1"});
    let queue = state.join("pending_events/C1.json");
    let mut events = vec![
        event("E-late", "M1", "owner", 5),
        early,
        event("C1:M1", "M1", "owner", 1),
        event("E-own", "M1", "local-aiko", 2),
        event("E-other", "M9", "owner", 2),
        status,
        event("E-done", "M1", "owner", 2),
    ];
    std::fs::create_dir_all(queue.parent().unwrap()).unwrap();
    std::fs::write(&queue, json!({"events":events}).to_string()).unwrap();
    std::fs::create_dir_all(state.join("channels")).unwrap();
    std::fs::write(
        state.join("channels/C1.json"),
        json!({"processed_event_ids":["E-done"]}).to_string(),
    )
    .unwrap();
    heartbeat(&native, "ready", 0.0);
    let answer = run.ok(&updates, "").await;
    assert_eq!(answer["status"], "new_messages");
    let messages = answer["messages"].as_array().unwrap();
    assert_eq!(
        messages.iter().map(|m| &m["event_id"]).collect::<Vec<_>>(),
        ["E-early", "E-late"]
    );
    assert_eq!(messages[0]["channel_id"], "C1");
    assert_eq!(messages[0]["text"], "");
    assert_eq!(run.ok(&updates, "").await["status"], "up_to_date");
    assert_eq!(
        std::fs::read_to_string(&queue).unwrap(),
        json!({"events":events}).to_string()
    );
    // Input queued after the last check holds writes back again.
    events.push(event("E-new", "M1", "owner", 6));
    std::fs::write(&queue, json!({"events":events}).to_string()).unwrap();
    heartbeat(&native, "ready", 0.0);
    let (key, reason) = gated("new_messages");
    refused(
        &run.call(&write, "reply").await,
        key,
        &[("person", "aiko"), ("reason", &reason)],
    );
    // A queue that cannot be read is no proof of no new input.
    std::fs::write(
        &queue,
        json!({"events":[{"event_id":"malformed"}]}).to_string(),
    )
    .unwrap();
    refused(
        &run.call(&updates, "").await,
        "cli.member.chat_updates.invalid_queue",
        &[],
    );
}
