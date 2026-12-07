//! Run completion through a workflow guest's member commands: the evidence
//! each completion needs, its waiting recipients, awaited checks, repair runs
//! and remaining ticket work, observed in the replies, the run journal and the
//! embedded code host.
use super::entry_support::*;
use super::tests::fixture;
use super::*;

const DONE: &[&str] = &[];

fn chat_run(native: &Native, run_id: &str) -> Run {
    let mut invocation = invocation(run_id, "chat", "local:C1:M1");
    invocation.chat_subject = Some(gb_environment::broker::ChatSubject {
        service: "local".into(),
        channel_id: "C1".into(),
        thread_id: "M1".into(),
        event_id: "C1:M1".into(),
        self_user_id: "local-aiko".into(),
    });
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
fn ticket_work(record: &RunRecord) -> &Value {
    &record
        .provider_evidence
        .iter()
        .find(|e| e["type"] == "ticket_work")
        .unwrap()["payload"]["status"]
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
    ok(&run
        .complete("task complete", "done", DONE, "summary secret-sentinel")
        .await);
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
    let answer = Run::new(&native, foreign)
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
async fn a_published_commit_completes_only_once_its_pull_request_is_opened() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let main = main_branch(&native, false);
    commit(&native, "published", Some(&main), "readme", "published");
    // Committing and pushing are no outcome; a publish of no commit needs no
    // pull request.
    for (run_id, evidence, key) in [
        (
            "local",
            vec![
                ("git_commit", json!({})),
                ("git_push", json!({"pushed":true})),
            ],
            Some("capabilities.task_runs.evidence_required"),
        ),
        (
            "unchanged",
            vec![("git_publish", json!({"pushed":false}))],
            None,
        ),
    ] {
        journal(&native, run_id, "command", &evidence);
        let run = Run::new(&native, invocation(run_id, "command", "command-identity"));
        let reply = run.complete("task complete", "done", DONE, "summary").await;
        match key {
            Some(key) => refused(&reply, key, &[]),
            None => assert_eq!(ok(&reply)["status"], "done"),
        }
    }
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
    refused(
        &run.complete("task complete", "done", DONE, "summary").await,
        "capabilities.task_runs.evidence_required",
        &[],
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
}

#[tokio::test]
async fn waiting_names_only_members_a_commented_target_reaches() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    teammate(&native, "yuki");
    teammate(&native, "kenji");
    member(
        &native,
        "hana",
        json!({"name":"Hana","person_type":"human"}),
        json!({"is_active":false}),
    );
    // yuki patrols the ready ticket assigned to it; kenji's ticket only changed.
    let yukis = ticket(&native, "For yuki", Some("yuki")).await;
    let kenjis = ticket(&native, "For kenji", Some("kenji")).await;
    let run = Run::new(&native, invocation("wait", "command", "source-ticket"));
    run.ok(&comment(&yukis), "question").await;
    run.ok(
        &[
            "ticket", "update", "--person", "aiko", "--url", &kenjis, "--title", "Renamed",
        ],
        "",
    )
    .await;
    refused(
        &run.complete("task complete", "asking", &["--waiting-for", "kenji"], "q")
            .await,
        "capabilities.task_runs.waiting_item",
        &[("person", "kenji")],
    );
    // An inactive member receives nothing, even on a commented target.
    run.ok(&comment(&kenjis), "question").await;
    member(
        &native,
        "kenji",
        json!({"name":"kenji","person_type":"agent"}),
        json!({"is_active":false,"routine_commands":["workflows/ticket_driven_workflow"]}),
    );
    refused(
        &run.complete("task complete", "asking", &["--waiting-for", "kenji"], "q")
            .await,
        "capabilities.task_runs.waiting_item",
        &[("person", "kenji")],
    );
    for (recipient, key) in [("missing", "waiting_member"), ("aiko", "waiting_member")] {
        refused(
            &run.complete(
                "task complete",
                "asking",
                &["--waiting-for", recipient],
                "q",
            )
            .await,
            &format!("capabilities.task_runs.{key}"),
            &[("person", recipient)],
        );
    }
    // A human needs no target; a repeated recipient is named once.
    let waiting = ["yuki", "yuki", "hana"]
        .iter()
        .flat_map(|r| ["--waiting-for", *r])
        .collect::<Vec<_>>();
    let answer = ok(&run
        .complete("task complete", "asking", &waiting, "question")
        .await);
    assert_eq!(answer["waiting_for"], json!(["yuki", "hana"]));
    // Without a recipient, the owner is notified; only a run that waits
    // names whom it waits for.
    let run = Run::new(&native, invocation("owner", "command", "source-ticket"));
    run.ok(&comment(&yukis), "question").await;
    refused(
        &run.complete("task complete", "done", &["--waiting-for", "yuki"], "done")
            .await,
        "capabilities.task_runs.waiting_status",
        &[],
    );
    assert_eq!(
        ok(&run
            .complete("task complete", "asking", DONE, "question")
            .await)["notification"],
        crate::i18n::t("en", "capabilities.task_runs.owner_notified", &[])
    );
    // Without a code host, the commented ticket alone decides who receives it.
    let project = native
        .workspace
        .join(".guildbotics/config/team/project.yml");
    let mut config: Value = serde_json::from_slice(&std::fs::read(&project).unwrap()).unwrap();
    config["services"]["code_hosting_service"]["name"] = "github".into();
    std::fs::write(&project, config.to_string()).unwrap();
    let run = Run::new(&native, invocation("tickets", "command", "source-ticket"));
    run.ok(&comment(&yukis), "question").await;
    let answer = run
        .complete("task complete", "asking", &["--waiting-for", "yuki"], "q")
        .await;
    assert_eq!(ok(&answer)["waiting_for"], json!(["yuki"]));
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
    let own = native
        .workspace
        .join(".guildbotics/state/task-runs/run/result.json");
    std::fs::write(own, "not json").unwrap();
    let mut reader = invocation("run", "command", "source-ticket");
    reader.access.read_only = true;
    let status = Run::new(&native, reader)
        .call(&["task", "status", "--person", "aiko"], "")
        .await;
    refused(&status, "capabilities.task_runs.store_failed", &[]);
}

#[tokio::test]
async fn chat_events_complete_by_chat_and_chat_threads_by_task() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    chat_history(&native, &[("M1", "M1")]);
    // A chat event's run completes by chat; a noop answers it but asks nothing.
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
    refused(
        &run.complete("chat complete", "asking", DONE, "summary")
            .await,
        "capabilities.task_runs.evidence_required",
        &[],
    );
    assert_eq!(
        ok(&run.complete("chat complete", "done", DONE, "summary").await)["status"],
        "done"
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

    // A chat thread's run is not a chat event's: it completes by task.
    let ticket = ticket(&native, "Chat ticket", None).await;
    let run = Run::new(&native, invocation("thread", "chat", "thread"));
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
    run.ok(&comment(&ticket), "answer").await;
    assert_eq!(
        ok(&run.complete("task complete", "done", DONE, "summary").await)["status"],
        "done"
    );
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
    refused(
        &chat_run(&native, "chat")
            .call(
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

    let main = main_branch(&native, true);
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
    let readiness = result["pr_readiness"]
        .as_array()
        .unwrap()
        .iter()
        .map(|r| {
            (
                r["url"].as_str().unwrap(),
                r["required_checks"].as_str().unwrap(),
            )
        })
        .collect::<Vec<_>>();
    assert_eq!(
        readiness,
        [(pending.as_str(), "running"), (ready.as_str(), "passed")]
    );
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
    // A ticket run waits for the pull request its push reported, and its
    // outcome is the ticket work's record.
    let work = ticket(&native, "Awaited work", None).await;
    let push = json!({"branch":"pending","pushed":true,"pull_requests":[{"url":pending}]});
    journal(&native, "ticket-wait", "ticket", &[("git_push", push)]);
    let ticket_run = Run::new(&native, invocation("ticket-wait", "ticket", &work));
    let await_checks = ["checks", "await", "--person", "aiko", "--content-stdin"];
    assert_eq!(
        ticket_run.ok(&await_checks, "summary").await["status"],
        "awaiting_checks"
    );
    let record = ticket_run.record(&native).unwrap();
    assert_eq!(ticket_work(&record)["reason"], "awaiting_checks");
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
    for status in ["blocked", "done"] {
        refused(
            &run.complete("task complete", status, DONE, "summary").await,
            "capabilities.task_runs.repair_required",
            &[],
        );
    }
    run.ok(
        &["checks", "retry", "--person", "aiko", "--job-url", &job],
        "",
    )
    .await;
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
    let linked = |ticket: &String| {
        [TicketLink {
            url: ticket.clone(),
            closes: false,
        }]
    };
    let repair_pr = pull(&native, "repair", "owner", &linked(&repair_ticket)).await;
    let ordinary_pr = pull(&native, "ordinary", "owner", &linked(&ordinary)).await;
    // Each run only reports; its work decides whether that completes the repair.
    let reported = async |run_id: &str, kind: &str, origin: &str| {
        let run = Run::new(&native, repair(run_id, kind, origin));
        run.ok(&comment(&repair_ticket), "report").await;
        run.complete("task complete", "done", DONE, "repair").await
    };
    assert_eq!(
        ok(&reported("repair", "ticket", &repair_ticket).await)["status"],
        "done"
    );
    refused(
        &reported("ordinary", "pull_request", &ordinary_pr).await,
        "capabilities.task_runs.repair_required",
        &[],
    );
    close_pull(&native, &repair_pr).await;
    refused(
        &reported("closed", "pull_request", &repair_pr).await,
        "capabilities.task_runs.repair_required",
        &[],
    );
}

#[tokio::test]
async fn ticket_completion_records_the_work_outcome_and_needs_a_closing_link() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    main_branch(&native, false);
    let ticket = ticket(&native, "Outcome", None).await;
    let run = Run::new(&native, invocation("run", "ticket", &ticket));
    // An outcome cannot replace the run's own write evidence.
    refused(
        &run.complete("task complete", "done", DONE, "summary").await,
        "capabilities.task_runs.evidence_required",
        &[],
    );
    let pr = pull(
        &native,
        "feature",
        "aiko",
        &[TicketLink {
            url: ticket.clone(),
            closes: false,
        }],
    )
    .await;
    run.ok(&comment(&ticket), "progress").await;
    // The member's own open pull request of the ticket must close it, and the
    // refusal names the remedy in the team's language.
    let answer = run.complete("task complete", "done", DONE, "summary").await;
    refused(&answer, "capabilities.task_runs.closing_link_required", &[]);
    let project = native
        .workspace
        .join(".guildbotics/config/team/project.yml");
    let english = std::fs::read_to_string(&project).unwrap();
    std::fs::write(&project, english.replace("\"en\"", "\"ja\"")).unwrap();
    let japanese = run.complete("task complete", "done", DONE, "summary").await;
    std::fs::write(&project, &english).unwrap();
    assert_ne!(japanese.stderr, answer.stderr);
    for message in [&answer.stderr, &japanese.stderr] {
        assert!(
            message.contains("member pr update --issue-url <ticket> --closes-issue"),
            "{message}"
        );
        assert!(message.contains("--work-remains"), "{message}");
    }
    run.ok(
        &[
            "pr",
            "update",
            "--person",
            "aiko",
            "--url",
            &pr,
            "--issue-url",
            &ticket,
            "--closes-issue",
        ],
        "",
    )
    .await;
    assert_eq!(
        ok(&run.complete("task complete", "done", DONE, "summary").await)["status"],
        "done"
    );
    // The outcome is the run's record; the ticket gets no notice.
    let comments = TicketAgent::read(
        &tickets(&native, "aiko"),
        Resource::TicketComments,
        &ticket,
        None,
        "",
    )
    .await
    .unwrap();
    assert_eq!(comments.items().len(), 1);
    let record = run.record(&native).unwrap();
    let status = ticket_work(&record);
    assert_eq!(status["reason"], "completed");
    assert_eq!(status["person_id"], "aiko");
    assert_eq!(status["run_id"], "run");
    assert_eq!(status["work_kind"], "ticket");
    assert_eq!(status["work_identity"], ticket.as_str());
}

#[tokio::test]
async fn remaining_work_needs_ticket_work_that_is_done_and_reads_every_linked_page() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let run = Run::new(
        &native,
        invocation("command", "command", "command-identity"),
    );
    refused(
        &run.complete("task complete", "done", &["--work-remains"], "summary")
            .await,
        "capabilities.task_runs.work_remains_status",
        &[],
    );
    let main = main_branch(&native, false);
    let ticket = ticket(&native, "Pagination", None).await;
    let link = [TicketLink {
        url: ticket.clone(),
        closes: false,
    }];
    let run = Run::new(&native, invocation("ticket", "ticket", &ticket));
    refused(
        &run.complete("task complete", "asking", &["--work-remains"], "summary")
            .await,
        "capabilities.task_runs.work_remains_status",
        &[],
    );
    run.ok(&comment(&ticket), "progress").await;
    // A page of the ticket's pull requests holds 30; all of the first are
    // closed pull requests of one branch.
    commit(&native, "closed", Some(&main), "readme", "closed");
    for _ in 0..30 {
        let closed = code(&native, "aiko")
            .create_pull_request(CreatePullRequest {
                public_text: None,
                repository: "acme/demo".into(),
                head: "closed".into(),
                base: "main".into(),
                title: "closed".into(),
                body: String::new(),
                draft: false,
                tickets: link.to_vec(),
            })
            .await
            .unwrap()
            .written
            .target
            .url;
        close_pull(&native, &closed).await;
    }
    pull(&native, "unrelated", "aiko", &[]).await;
    refused(
        &run.complete("task complete", "done", &["--work-remains"], "summary")
            .await,
        "capabilities.task_runs.work_remains_open_pr",
        &[],
    );
    pull(&native, "open", "aiko", &link).await;
    assert_eq!(
        ok(&run
            .complete("task complete", "done", &["--work-remains"], "summary")
            .await)["status"],
        "done"
    );
    assert_eq!(
        ticket_work(&run.record(&native).unwrap())["reason"],
        "work_remaining"
    );
}
