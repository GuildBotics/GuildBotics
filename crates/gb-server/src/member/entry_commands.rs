//! Entry contracts of member commands. Each test sends a Hub member request
//! (bound to a workflow run where the guest's broker would bind it) and checks
//! the reply, the embedded Branvil read back through its API, the local chat
//! files, and the run record later commands observe.
use super::native::Native;
use super::native::tests::{command, fixture, git, http, request, write_json};
use branvil::agent::port::*;
use branvil::agent::{CodeAgent, TicketAgent};
use gb_base::shared_writes::SharedWrites;
use gb_observability::redaction::Redactor;
use gb_observability::runs::{RunRecord, RunStore};
use serde_json::{Value, json};
use std::path::Path;

/// The reply of one Hub member request: its exit code, stdout and stderr.
async fn run(native: &Native, args: &[&str], stdin: &str) -> Value {
    http(
        native.clone(),
        request(args, stdin),
        "/-/guildbotics/api/member/run",
    )
    .await
}
/// The line an entry prints for a refused command.
fn message(language: &str, key: &str, args: &[(&str, &str)]) -> String {
    format!("Error: {}\n", crate::i18n::t(language, key, args))
}
fn service_message(language: &str, error: &ServiceError) -> String {
    let args = error.translation_args();
    let args = args
        .iter()
        .map(|(k, v)| (k.as_str(), v.as_str()))
        .collect::<Vec<_>>();
    message(language, error.translation_key(), &args)
}
/// The command fails with exactly `expected` and prints nothing else.
async fn refused(native: &Native, args: &[&str], stdin: &str, expected: &str) -> Value {
    let reply = run(native, args, stdin).await;
    assert_ne!(reply["exit_code"], 0, "{args:?}: {reply}");
    assert_eq!(reply["stdout"], "", "{args:?}");
    assert_eq!(reply["stderr"], expected, "{args:?}");
    reply
}
/// The same command bound to a workflow run of `kind` on `identity`.
fn bound(native: &Native, run_id: &str, kind: &str, identity: &str, read_only: bool) -> Native {
    let mut bound = native.clone();
    bound.invocation = Some(gb_environment::broker::Invocation {
        repair: false,
        chat_subject: None,
        person_id: "aiko".into(),
        run_id: run_id.into(),
        trace_id: run_id.into(),
        work_kind: kind.into(),
        work_identity: identity.into(),
        cwd: native.workspace.clone(),
        access: gb_wire::CommandAccess {
            read_only,
            inspects: vec![],
        },
    });
    bound
}
/// Adds a roster member next to the fixture's `aiko`.
fn join_team(native: &Native, person_id: &str, name: &str, person_type: &str) {
    let path = format!(".guildbotics/config/team/members/{person_id}");
    write_json(
        &native.workspace.join(&path).join("member.yml"),
        json!({"is_active":true}),
    );
    write_json(
        &native.identity_root.join(&path).join("identity.yml"),
        json!({"person_id":person_id,"name":name,"person_type":person_type,"profile":{}}),
    );
}
fn configure(native: &Native, edit: impl FnOnce(&mut Value)) {
    let path = native
        .workspace
        .join(".guildbotics/config/team/project.yml");
    let mut project: Value = serde_json::from_slice(&std::fs::read(&path).unwrap()).unwrap();
    edit(&mut project);
    write_json(&path, project);
}
fn tickets(native: &Native) -> TicketAgent {
    TicketAgent::new(
        native.branvil.clone().unwrap(),
        "acme".into(),
        "aiko".into(),
        "Aiko".into(),
    )
}
fn code(native: &Native) -> CodeAgent {
    CodeAgent::new(
        native.branvil.clone().unwrap(),
        "acme".into(),
        "aiko".into(),
        "Aiko".into(),
    )
}
fn strs(owned: &[String]) -> Vec<&str> {
    owned.iter().map(String::as_str).collect()
}
async fn ticket(agent: &TicketAgent, title: &str) -> String {
    agent
        .create_ticket(CreateTicket {
            tracker: "acme/demo".into(),
            title: title.into(),
            body: String::new(),
            labels: vec![],
            interactive: false,
            assignee: None,
            lane: None,
            parent: None,
            blocked_by: vec![],
        })
        .await
        .unwrap()
        .target
        .url
}
async fn close_ticket(agent: &TicketAgent, url: &str) {
    agent
        .update_ticket(
            url,
            UpdateTicket {
                state: Some("closed".into()),
                ..Default::default()
            },
        )
        .await
        .unwrap();
}
async fn revision(agent: &TicketAgent, url: &str) -> u64 {
    agent.ticket_view(url).await.unwrap().revision
}
const PIPELINE: &str =
    "[[jobs]]\nname = \"test\"\nimage = \"docker.io/library/alpine:3.22\"\ncommands = [\"true\"]\n";
const REQUIRED_PIPELINE: &str = "[[jobs]]\nname = \"test\"\nrequired = true\nimage = \"docker.io/library/alpine:3.22\"\ncommands = [\"true\"]\n";
/// `acme/demo` gets a main with a one-job pipeline and one commit per branch
/// on top of it; the branch heads are returned in order.
fn seed_branches(native: &Native, root: &Path, pipeline: &str, branches: &[&str]) -> Vec<String> {
    let seed = root.join("seed");
    std::fs::create_dir(&seed).unwrap();
    git(&seed, &["init", "-qb", "main"]);
    std::fs::write(seed.join("file.txt"), "base\n").unwrap();
    std::fs::write(seed.join(".guildbotics-ci.toml"), pipeline).unwrap();
    git(&seed, &["add", "."]);
    git(&seed, &["commit", "-qm", "base"]);
    let mut refs = vec!["main:main".to_owned()];
    let heads = branches
        .iter()
        .map(|branch| {
            git(&seed, &["checkout", "-qb", branch, "main"]);
            std::fs::write(seed.join(format!("{branch}.txt")), branch).unwrap();
            git(&seed, &["add", "."]);
            git(&seed, &["commit", "-qm", branch]);
            refs.push(format!("{branch}:{branch}"));
            git(&seed, &["rev-parse", "HEAD"])
        })
        .collect();
    let bare = native
        .fixture
        .as_ref()
        .unwrap()
        .root
        .join("repos/acme/demo.git");
    let mut fetch = vec!["fetch", "-q", "--update-head-ok", seed.to_str().unwrap()];
    fetch.extend(refs.iter().map(String::as_str));
    git(&bare, &fetch);
    git(&bare, &["symbolic-ref", "HEAD", "refs/heads/main"]);
    heads
}
async fn pull(code: &CodeAgent, branch: &str, links: &[(&str, bool)]) -> String {
    code.create_pull_request(CreatePullRequest {
        public_text: None,
        repository: "acme/demo".into(),
        head: branch.into(),
        base: "main".into(),
        title: branch.into(),
        body: String::new(),
        draft: false,
        tickets: links
            .iter()
            .map(|(url, closes)| TicketLink {
                url: (*url).into(),
                closes: *closes,
            })
            .collect(),
    })
    .await
    .unwrap()
    .written
    .target
    .url
}
fn number(url: &str) -> u64 {
    url.rsplit('/').next().unwrap().parse().unwrap()
}
/// Finishes the one job of `head` on the embedded service.
async fn finish_check(native: &Native, branch: &str, head: &str, conclusion: &str) {
    let support = native.fixture.as_ref().unwrap();
    branvil::test_support::check(
        &support.data,
        &support.root,
        "acme/demo",
        branch,
        head,
        Some(conclusion),
    )
    .await;
}

#[tokio::test]
async fn ticket_ready_needs_approval_and_refuses_closed_current_and_workflow_only_changes() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let agent = tickets(&native);
    let current = ticket(&agent, "Current ticket").await;
    let current_alias = current.replace(
        "/workspaces/acme/repos/demo/",
        "/workspaces/ACME/repos/DEMO/",
    );
    assert_ne!(current_alias, current);
    let closed = ticket(&agent, "Closed ticket").await;
    close_ticket(&agent, &closed).await;
    let unchanged = [current.as_str(), closed.as_str()];
    let mut revisions = vec![];
    for url in unchanged {
        revisions.push(revision(&agent, url).await);
    }
    let approval = message(
        "en",
        "cli.member.human_approval_required",
        &[(
            "action",
            crate::i18n::t("en", "cli.member.ticket_assignment_lane", &[]).as_str(),
        )],
    );
    for workflow in [false, true] {
        let session = if workflow {
            bound(&native, "ready-run", "ticket", &current, false)
        } else {
            native.clone()
        };
        let url = ticket(&agent, "Prepare for patrol").await;
        let before = agent.ticket_view(&url).await.unwrap();
        assert_eq!(before.lane, "new");
        assert!(before.assignee.is_none());
        assert!(
            agent
                .receive_candidate(&url, &RunHistory::default())
                .await
                .unwrap()
                .is_none()
        );
        let update = |target: &str, options: &[&str]| {
            let mut args = vec!["ticket", "update", "--person", "aiko", "--url"];
            args.push(target);
            args.extend(options);
            args.into_iter().map(str::to_owned).collect::<Vec<_>>()
        };
        let ready = ["--lane", "ready", "--assignee", "aiko"];
        let args = update(&url, &ready);
        let args = args.iter().map(String::as_str).collect::<Vec<_>>();
        refused(&session, &args, "", &approval).await;

        let mut refusals = vec![(
            closed.as_str(),
            &ready[..],
            "integrations.branvil.api.ticket_ready_closed",
        )];
        let ready_before = ["--lane", "ready", "--before", current.as_str()];
        if workflow {
            refusals.extend([
                (
                    url.as_str(),
                    &["--lane", "in_progress"][..],
                    "cli.member.ticket_update_interactive_only",
                ),
                (
                    url.as_str(),
                    &["--assignee", "aiko"][..],
                    "cli.member.ticket_update_interactive_only",
                ),
                (
                    url.as_str(),
                    &ready_before[..],
                    "cli.member.ticket_order_workflow",
                ),
                (
                    current_alias.as_str(),
                    &ready[..],
                    "integrations.branvil.api.ticket_ready_current",
                ),
            ]);
        }
        for (target, options, key) in refusals {
            let mut args = update(target, options);
            args.extend(["--human-approved", "--title", "Must stay unchanged"].map(str::to_owned));
            let args = args.iter().map(String::as_str).collect::<Vec<_>>();
            refused(&session, &args, "", &message("en", key, &[])).await;
        }
        assert_eq!(revision(&agent, &url).await, before.revision);
        for (url, revision_before) in unchanged.iter().zip(&revisions) {
            assert_eq!(revision(&agent, url).await, *revision_before);
        }

        let mut args = update(&url, &ready);
        args.push("--human-approved".into());
        let args = args.iter().map(String::as_str).collect::<Vec<_>>();
        let updated = command(&session, &args, "").await;
        assert_eq!(updated["lane"], "ready");
        assert_eq!(updated["assignee"]["name"], "aiko");
        assert_eq!(updated["revision"], before.revision + 1);
        assert!(
            agent
                .candidates(&RunHistory::default())
                .await
                .unwrap()
                .iter()
                .any(|ticket| ticket.url.as_deref() == Some(url.as_str()))
        );
        assert_eq!(command(&session, &args, "").await, updated);
    }
    for key in [
        "cli.member.ticket_update_interactive_only",
        "integrations.branvil.api.ticket_ready_closed",
        "integrations.branvil.api.ticket_ready_current",
    ] {
        assert_ne!(crate::i18n::t("en", key, &[]), key);
        assert_ne!(
            crate::i18n::t("ja", key, &[]),
            crate::i18n::t("en", key, &[])
        );
    }
}

#[tokio::test]
async fn assignment_lane_and_order_are_interactive_and_resolve_the_roster_and_only_agents_act() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    join_team(&native, "yuki", "Yuki", "agent");
    join_team(&native, "mina", "Mina", "human");
    let agent = tickets(&native);
    let work = ticket(&agent, "Work").await;
    let workflow = bound(&native, "order-run", "ticket", &work, false);
    let update = |url: &str, options: &[&str]| {
        let mut args = vec!["ticket", "update", "--person", "aiko", "--url", url];
        args.extend(options);
        args.into_iter().map(str::to_owned).collect::<Vec<_>>()
    };
    for options in [
        &["--assignee", "aiko", "--human-approved"][..],
        &["--lane", "in_progress", "--human-approved"][..],
    ] {
        let owned = update(&work, options);
        refused(
            &workflow,
            &strs(&owned),
            "",
            &message("en", "cli.member.ticket_update_interactive_only", &[]),
        )
        .await;
    }
    for flag in ["--before", "--after"] {
        let owned = update(&work, &[flag, "anchor", "--human-approved"]);
        refused(
            &workflow,
            &strs(&owned),
            "",
            &message("en", "cli.member.ticket_order_workflow", &[]),
        )
        .await;
        // Approved interactively, a placement alone reaches the code host
        // instead of being taken for an empty update.
        let reply = run(&native, &strs(&owned), "").await;
        assert_eq!(reply["exit_code"], 1, "{reply}");
        assert_ne!(
            reply["stderr"],
            message("en", "cli.member.ticket_update_empty", &[])
        );
    }
    let owned = update(
        &work,
        &["--before", "a", "--after", "b", "--human-approved"],
    );
    let reply = refused(
        &native,
        &strs(&owned),
        "",
        &message("en", "cli.member.ticket_order_conflict", &[]),
    )
    .await;
    assert_eq!(reply["exit_code"], 2);

    let before = revision(&agent, &work).await;
    let owned = update(
        &work,
        &[
            "--assignee",
            "missing",
            "--interactive",
            "--lane",
            "in_progress",
            "--human-approved",
            "--title",
            "Unchanged on refusal",
        ],
    );
    refused(
        &native,
        &strs(&owned),
        "",
        &message("en", "cli.member.ticket_assignee", &[("person", "missing")]),
    )
    .await;
    assert_eq!(revision(&agent, &work).await, before);
    // Agents act by their person_id, the human as the code host's owner.
    for (person, actor) in [("yuki", "yuki"), ("mina", "owner")] {
        let url = ticket(&agent, "Assigned work").await;
        let owned = update(
            &url,
            &[
                "--assignee",
                person,
                "--interactive",
                "--lane",
                "in_progress",
                "--human-approved",
            ],
        );
        let result = command(&native, &strs(&owned), "").await;
        assert_eq!(result["assignee"]["name"], actor);
        assert_eq!(result["lane"], "in_progress");
        assert_eq!(result["interactive"], true);
        let view = agent.ticket_view(&url).await.unwrap();
        assert_eq!(view.assignee.map(|a| a.name).as_deref(), Some(actor));
        assert_eq!(view.lane, "in_progress");
        assert!(view.interactive);
    }

    // A human member is never the subject of a member command.
    let (agent, work) = (&agent, work.as_str());
    let comments = move || async move {
        agent
            .read(Resource::TicketComments, work, None, "")
            .await
            .unwrap()
            .items()
            .len()
    };
    let count = comments().await;
    refused(
        &native,
        &[
            "ticket",
            "comment",
            "--person",
            "mina",
            "--url",
            work,
            "--content-stdin",
        ],
        "body",
        &message("en", "cli.member.human_subject", &[]),
    )
    .await;
    assert_eq!(comments().await, count);
}

#[tokio::test]
async fn approval_diagnostics_are_localized_and_precede_the_roster_and_service_access() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    // "url" is no ticket: a service access would fail differently.
    let update = |options: &[&'static str]| {
        let mut args = vec!["ticket", "update", "--person", "aiko", "--url", "url"];
        args.extend(options);
        args
    };
    let mut cases = vec![(
        vec![
            "ticket",
            "create",
            "--person",
            "aiko",
            "--tracker",
            "acme/demo",
            "--title",
            "Title",
            "--content-stdin",
        ],
        "Creating a ticket".to_owned(),
        "チケットの作成".to_owned(),
    )];
    for state in ["open", "closed"] {
        cases.push((
            update(&["--state", state]),
            format!("Changing the ticket state to '{state}'"),
            format!("チケットの状態の '{state}' への変更"),
        ));
    }
    for flag in ["--interactive", "--no-interactive"] {
        cases.push((
            update(&[flag]),
            "Changing the ticket interactive mode".into(),
            "チケットの対話指定の切り替え".into(),
        ));
    }
    for options in [
        &["--assignee", "aiko"][..],
        &["--lane", "in_progress"][..],
        &["--assignee", "aiko", "--lane", "in_progress"][..],
    ] {
        cases.push((
            update(options),
            "Changing the ticket assignee or lane".into(),
            "チケットの担当とレーンの変更".into(),
        ));
    }
    for flag in ["--before", "--after"] {
        cases.push((
            update(&[flag, "anchor"]),
            "Changing the ticket order".into(),
            "チケットの着手の順の変更".into(),
        ));
    }
    for language in ["en", "ja"] {
        configure(&native, |project| project["language"] = language.into());
        for (args, en, ja) in &cases {
            let expected = if language == "ja" {
                format!(
                    "Error: {ja}には、人の依頼または承認が必要です。人に確認してから --human-approved を付けて再実行してください。\n"
                )
            } else {
                format!(
                    "Error: {en} requires a human instruction or approval. Ask the human first, then re-run with --human-approved.\n"
                )
            };
            refused(&native, args, "Body", &expected).await;
        }
        refused(
            &native,
            &[
                "ticket",
                "create",
                "--person",
                "aiko",
                "--tracker",
                "acme/demo",
                "--title",
                "Title",
                "--assignee",
                "missing",
                "--human-approved",
                "--content-stdin",
            ],
            "Body",
            &message(
                language,
                "cli.member.ticket_assignee",
                &[("person", "missing")],
            ),
        )
        .await;
    }
}

#[tokio::test]
async fn created_tickets_carry_the_roster_assignee_and_their_initial_state() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    join_team(&native, "yuki", "Yuki", "agent");
    join_team(&native, "mina", "Mina", "human");
    let agent = tickets(&native);
    let parent = ticket(&agent, "parent").await;
    let blocker = ticket(&agent, "blocker").await;
    // A ticket started in progress is blocked only by open tickets.
    close_ticket(&agent, &blocker).await;
    let padded = format!(" {blocker} ");
    for (person, actor) in [("yuki", "yuki"), ("mina", "owner")] {
        let created = command(
            &native,
            &[
                "ticket",
                "create",
                "--person",
                "aiko",
                "--tracker",
                "acme/demo",
                "--title",
                "Title",
                "--assignee",
                person,
                "--interactive",
                "--lane",
                "in_progress",
                "--parent",
                parent.as_str(),
                "--blocked-by",
                padded.as_str(),
                "--blocked-by",
                " ",
                "--label",
                " bug ",
                "--human-approved",
                "--content-stdin",
            ],
            "Body",
        )
        .await;
        let view = agent
            .ticket_view(created["url"].as_str().unwrap())
            .await
            .unwrap();
        assert_eq!(view.assignee.map(|a| a.name).as_deref(), Some(actor));
        assert_eq!(
            view.blocked_by
                .iter()
                .map(|t| t.url.as_str())
                .collect::<Vec<_>>(),
            vec![blocker.as_str()]
        );
        assert_eq!(view.labels, vec!["bug"]);
        assert_eq!(view.lane, "in_progress");
        assert!(view.interactive);
        assert_eq!(view.parent.map(|t| t.url), Some(parent.clone()));
    }
}

#[tokio::test]
async fn writes_of_a_chat_run_wait_for_its_chat_updates_and_validation_comes_first() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let agent = tickets(&native);
    let url = ticket(&agent, "Ticket").await;
    // The chat dispatch starts the run with its batch; no receiver is running.
    let masks = Redactor::default();
    let record: RunRecord = serde_json::from_value(json!({
        "run_id":"chat-run","member_id":"aiko","work_kind":"chat",
        "work_identity":{"channel_id":"general","thread_id":"1"},"device_id":"device",
        "execution_mode":"autonomous","started_at":chrono::Utc::now().to_rfc3339()}))
    .unwrap();
    SharedWrites::new(native.identity_root.clone(), Some(native.workspace.clone()))
        .transaction(|writer| {
            let store = RunStore::open(&native.workspace);
            let record = store.start(writer, record, &masks)?;
            store.append(
                writer,
                record,
                &json!({"kind":"evidence","evidence_type":"chat_batch","payload":{"event_ids":["general:1"]}}),
                &chrono::Utc::now().to_rfc3339(),
                &masks,
            )?;
            Ok(())
        })
        .unwrap();
    let mut chat = bound(&native, "chat-run", "chat", "general:1", false);
    let subject = json!({"service":"local","channel_id":"general","thread_id":"1",
        "event_id":"general:1","self_user_id":"local-aiko"});
    chat.invocation.as_mut().unwrap().chat_subject =
        Some(serde_json::from_value(subject.clone()).unwrap());
    chat.chat_subject = Some(crate::member::chat_updates::Subject {
        service: "local".into(),
        channel_id: "general".into(),
        thread_id: "1".into(),
        event_id: "general:1".into(),
        self_user_id: "local-aiko".into(),
    });
    let stale = message(
        "en",
        "cli.member.chat_updates.required",
        &[
            ("person", "aiko"),
            (
                "reason",
                crate::i18n::t("en", "cli.member.chat_updates.unavailable", &[]).as_str(),
            ),
        ],
    );
    let pr = "https://hub.test/pulls/1";
    for (args, stdin) in [
        (
            vec![
                "ticket",
                "create",
                "--tracker",
                "acme/demo",
                "--title",
                "Title",
                "--human-approved",
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "ticket",
                "comment",
                "--url",
                url.as_str(),
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "ticket",
                "update",
                "--url",
                url.as_str(),
                "--title",
                "Changed",
            ],
            "",
        ),
        (
            vec![
                "ticket",
                "reaction",
                "add",
                "--url",
                url.as_str(),
                "--comment-id",
                "id",
                "--reaction",
                "celebrate",
            ],
            "",
        ),
        (
            vec!["pr", "comment", "--url", pr, "--content-stdin"],
            "body",
        ),
        (
            vec![
                "pr",
                "review",
                "--url",
                pr,
                "--event",
                "approve",
                "--head",
                "head",
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "pr",
                "reply",
                "--url",
                pr,
                "--reply-target-id",
                "id",
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "pr",
                "reaction",
                "add",
                "--url",
                pr,
                "--comment-id",
                "id",
                "--reaction",
                "ack",
            ],
            "",
        ),
        (
            vec!["chat", "post", "--channel-id", "general", "--content-stdin"],
            "body",
        ),
    ] {
        let mut args = args;
        let options = args.iter().position(|a| a.starts_with("--")).unwrap();
        args.splice(options..options, ["--person", "aiko"]);
        refused(&chat, &args, stdin, &stale).await;
    }
    assert!(
        agent
            .read(Resource::TicketComments, &url, None, "")
            .await
            .unwrap()
            .items()
            .is_empty()
    );
    assert_eq!(
        agent.ticket_view(&url).await.unwrap().title,
        "Ticket",
        "the refused update left the ticket"
    );
    assert!(
        !native
            .workspace
            .join(".guildbotics/local/services/chat/general.jsonl")
            .exists()
    );
    // Usage and location errors are reported before the chat is consulted.
    for (args, key) in [
        (
            &[
                "ticket",
                "update",
                "--person",
                "aiko",
                "--url",
                url.as_str(),
                "--add-label",
                " ",
            ][..],
            "cli.member.ticket_update_empty",
        ),
        (
            &["pr", "update", "--person", "aiko", "--url", pr][..],
            "cli.member.pr_update_empty",
        ),
        (
            &[
                "pr",
                "review-comment",
                "--person",
                "aiko",
                "--url",
                pr,
                "--head",
                "head",
                "--path",
                " ",
                "--line",
                "1",
                "--side",
                "RIGHT",
                "--content-stdin",
            ][..],
            "cli.member.review_path",
        ),
    ] {
        refused(&chat, args, "body", &message("en", key, &[])).await;
    }
}

#[tokio::test]
async fn unconfigured_code_and_ticket_services_keep_their_category_for_every_operation() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let agent = tickets(&native);
    let url = ticket(&agent, "Ticket").await;
    configure(&native, |project| {
        project["services"]["ticket_service"]["name"] = "github".into();
        project["services"]["code_hosting_service"]["name"] = "github".into();
    });
    let unsupported = service_message("en", &ServiceError::Unsupported);
    let pr = "https://hub.test/pulls/1";
    for (args, stdin) in [
        (
            vec![
                "ticket",
                "create",
                "--tracker",
                "acme/demo",
                "--title",
                "Title",
                "--human-approved",
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "ticket",
                "comment",
                "--url",
                url.as_str(),
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "ticket",
                "reaction",
                "add",
                "--url",
                url.as_str(),
                "--comment-id",
                "id",
                "--reaction",
                "ack",
            ],
            "",
        ),
        (
            vec!["pr", "comment", "--url", pr, "--content-stdin"],
            "body",
        ),
        (vec!["pr", "update", "--url", pr, "--title", "Title"], ""),
        (
            vec![
                "pr",
                "review",
                "--url",
                pr,
                "--event",
                "approve",
                "--head",
                "head",
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "pr",
                "reply",
                "--url",
                pr,
                "--reply-target-id",
                "id",
                "--content-stdin",
            ],
            "body",
        ),
        (
            vec![
                "pr",
                "reaction",
                "add",
                "--url",
                pr,
                "--comment-id",
                "id",
                "--reaction",
                "ack",
            ],
            "",
        ),
        (
            vec![
                "ticket",
                "read",
                "--resource",
                "tickets",
                "--subject",
                url.as_str(),
            ],
            "",
        ),
        (
            vec![
                "repo-info",
                "read",
                "--resource",
                "dependency_alerts",
                "--subject",
                "acme/demo",
            ],
            "",
        ),
    ] {
        let mut args = args;
        let options = args.iter().position(|a| a.starts_with("--")).unwrap();
        args.splice(options..options, ["--person", "aiko"]);
        refused(&native, &args, stdin, &unsupported).await;
    }
    // The context, with its chat credentials, needs no code host.
    let context = command(
        &native,
        &[
            "context",
            "--person",
            "aiko",
            "--check-credentials",
            "--format",
            "json",
        ],
        "",
    )
    .await;
    assert_eq!(context["person_id"], "aiko");
    assert!(context.get("credential_status").is_none());
    assert_eq!(
        context["chat_credentials"],
        json!({"service":"local","status":"ok","credentials":[]})
    );
    // A read-only run reads without a delegated write and keeps the category.
    let read_only = bound(&native, "read-run", "command", "work", true);
    assert_eq!(
        command(
            &read_only,
            &["context", "--person", "aiko", "--format", "json"],
            ""
        )
        .await["person_id"],
        "aiko"
    );
    refused(
        &read_only,
        &[
            "repo-info",
            "read",
            "--person",
            "aiko",
            "--resource",
            "dependency_alerts",
            "--subject",
            "acme/demo",
        ],
        "",
        &unsupported,
    )
    .await;
    assert!(
        RunStore::open(&native.workspace)
            .read("read-run")
            .unwrap()
            .is_none()
    );
    refused(
        &read_only,
        &[
            "ticket",
            "comment",
            "--person",
            "aiko",
            "--url",
            url.as_str(),
            "--content-stdin",
        ],
        "body",
        &message("en", "cli.member.lease.invalid_delegation", &[]),
    )
    .await;
}

#[tokio::test]
async fn completion_needs_the_code_host_only_for_work_that_can_have_pull_requests() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let agent = tickets(&native);
    let url = ticket(&agent, "Ticket").await;
    configure(&native, |project| {
        project["services"]["code_hosting_service"]["name"] = "github".into();
    });
    let comment = [
        "ticket",
        "comment",
        "--person",
        "aiko",
        "--url",
        url.as_str(),
        "--content-stdin",
    ];
    let complete = [
        "task",
        "complete",
        "--person",
        "aiko",
        "--status",
        "done",
        "--content-stdin",
    ];
    let other = bound(&native, "other-run", "command", "work", false);
    command(&other, &comment, "answered").await;
    let done = command(&other, &complete, "finished").await;
    assert_eq!(done["completed"], true);
    assert_eq!(done["pr_readiness"], json!([]));
    let work = bound(&native, "ticket-run", "ticket", &url, false);
    command(&work, &comment, "answered").await;
    refused(
        &work,
        &complete,
        "finished",
        &service_message("en", &ServiceError::Unsupported),
    )
    .await;
    refused(
        &work,
        &["task", "status", "--person", "aiko"],
        "",
        &message("en", "capabilities.task_runs.not_completed", &[]),
    )
    .await;
}

#[tokio::test]
async fn completion_waits_for_required_checks_of_only_the_members_open_pull_requests() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let branches = ["mine", "theirs", "closed", "touched"];
    let heads = seed_branches(&native, temp.path(), REQUIRED_PIPELINE, &branches);
    let agent = tickets(&native);
    let work = ticket(&agent, "Work").await;
    let code = code(&native);
    let mine = pull(&code, "mine", &[(work.as_str(), true)]).await;
    let owner = &native.fixture.as_ref().unwrap().owner;
    let theirs = owner
        .pulls_create(
            "acme/demo",
            branvil::test_support::input(
                json!({"title":"theirs","head":"theirs","base":"main","tickets":[{"url":work}]}),
            ),
        )
        .await
        .unwrap()
        .pull
        .url;
    let closed = pull(&code, "closed", &[(work.as_str(), false)]).await;
    owner
        .pulls_set_open("acme/demo", number(&closed), false)
        .await
        .unwrap();
    let touched = pull(&code, "touched", &[]).await;
    let session = bound(&native, "complete-run", "ticket", &work, false);
    command(
        &session,
        &[
            "pr",
            "comment",
            "--person",
            "aiko",
            "--url",
            touched.as_str(),
            "--content-stdin",
        ],
        "Checked",
    )
    .await;
    let complete = [
        "task",
        "complete",
        "--person",
        "aiko",
        "--status",
        "done",
        "--content-stdin",
    ];
    let blockers = format!("{mine}: running; {touched}: running");
    for language in ["en", "ja"] {
        configure(&native, |project| project["language"] = language.into());
        refused(
            &session,
            &complete,
            "finished",
            &message(
                language,
                "cli.member.required_checks_incomplete",
                &[("blockers", blockers.as_str())],
            ),
        )
        .await;
    }
    configure(&native, |project| project["language"] = "en".into());
    for index in [0, 3] {
        finish_check(&native, branches[index], &heads[index], "success").await;
    }
    let done = command(&session, &complete, "finished").await;
    assert_eq!(done["completed"], true);
    assert_eq!(
        done["pr_readiness"]
            .as_array()
            .unwrap()
            .iter()
            .map(|r| r["url"].as_str().unwrap())
            .collect::<Vec<_>>(),
        [mine.as_str(), touched.as_str()],
        "{theirs} and {closed} are not the member's open pull requests"
    );
    code.aclose().await.unwrap();
}

#[tokio::test]
async fn checks_retry_returns_the_new_job_and_records_only_a_retry_that_happened() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let heads = seed_branches(&native, temp.path(), PIPELINE, &["feature"]);
    let agent = tickets(&native);
    let work = ticket(&agent, "Work").await;
    let code = code(&native);
    let pr = pull(&code, "feature", &[(work.as_str(), true)]).await;
    finish_check(&native, "feature", &heads[0], "failure").await;
    let checks = code
        .readiness(&pr, false, MAX_LOG_TAIL_BYTES)
        .await
        .unwrap()
        .report
        .checks;
    let jobs = format!(
        "{}/workspaces/acme/repos/demo/jobs/",
        native.branvil.as_ref().unwrap().base_url()
    );
    let job = format!("{jobs}{}", checks[0].attempt_id.as_deref().unwrap());
    // The failed job uploaded no artifact: the code host names what is missing.
    let reply = run(
        &native,
        &[
            "pr", "artifact", "download", "--person", "aiko", "--url", &pr, "--name", "report",
        ],
        "",
    )
    .await;
    let head = code.pull_view(&pr).await.unwrap().head_sha;
    assert_eq!(reply["exit_code"], 1, "{reply}");
    assert_eq!(reply["stdout"], "");
    let missing = format!("No artifact report of {head} in acme/demo.");
    assert_eq!(
        reply["stderr"],
        message(
            "en",
            "integrations.branvil.api.not_found",
            &[("message", missing.as_str())]
        )
    );
    let session = bound(&native, "retry-run", "ticket", &work, false);
    let retry =
        |url: &str| ["checks", "retry", "--person", "aiko", "--job-url", url].map(str::to_owned);
    let evidence = || {
        RunStore::open(&native.workspace)
            .read("retry-run")
            .unwrap()
            .map(|record| {
                record
                    .provider_evidence
                    .iter()
                    .filter(|e| e["type"] == "checks_retry")
                    .count()
            })
            .unwrap_or(0)
    };
    for (url, error) in [
        (work.clone(), ServiceError::NotFound),
        (
            job.replace("/workspaces/acme/", "/workspaces/other/"),
            ServiceError::OutOfScope,
        ),
    ] {
        let args = retry(&url);
        let args = args.iter().map(String::as_str).collect::<Vec<_>>();
        refused(&session, &args, "", &service_message("en", &error)).await;
        assert_eq!(evidence(), 0);
    }
    // The code host's own diagnosis of an unknown job keeps its context.
    let args = retry(&format!("{jobs}missing"));
    let args = args.iter().map(String::as_str).collect::<Vec<_>>();
    let reply = run(&session, &args, "").await;
    assert_eq!(reply["exit_code"], 1);
    let stderr = reply["stderr"].as_str().unwrap();
    assert!(
        stderr.contains("missing") && stderr.contains("acme/demo"),
        "{stderr}"
    );
    assert_eq!(evidence(), 0);
    let args = retry(&job);
    let args = args.iter().map(String::as_str).collect::<Vec<_>>();
    let next = command(&session, &args, "").await["url"]
        .as_str()
        .unwrap()
        .to_owned();
    assert!(next.starts_with(&jobs));
    assert_ne!(next, job);
    assert_eq!(evidence(), 1);
    code.aclose().await.unwrap();
}

/// One local chat line, written the way the local chat service stores it.
fn chat_line(id: &str, thread: &str, at: chrono::DateTime<chrono::Utc>, text: &str) -> String {
    json!({"message_id":id,"thread_id":thread,"occurred_at":at.to_rfc3339(),
        "author":"local-yuki","text":text})
    .to_string()
}

#[tokio::test]
async fn local_chat_identity_posts_replies_reactions_and_inspections() {
    use chrono::TimeZone;
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    join_team(&native, "yuki", "Yuki", "agent");
    let local = |day: u32, hour: u32, minute: u32| {
        chrono::Local
            .with_ymd_and_hms(2026, 5, day, hour, minute, 0)
            .earliest()
            .unwrap()
            .to_utc()
    };
    let file = native
        .workspace
        .join(".guildbotics/local/services/chat/general.jsonl");
    std::fs::create_dir_all(file.parent().unwrap()).unwrap();
    // Stored out of order: inspections answer in conversation order.
    let lines = [
        chat_line("2", "", local(1, 13, 0), "second"),
        chat_line("reply", "1", local(1, 12, 30), "in thread"),
        chat_line("1", "", local(1, 12, 0), "first"),
        chat_line(
            "0",
            "",
            local(1, 12, 0) - chrono::Duration::days(1),
            "earlier",
        ),
    ];
    std::fs::write(&file, lines.join("\n") + "\n").unwrap();
    let identity = command(
        &native,
        &["chat", "identity", "--person", "aiko", "--format", "json"],
        "",
    )
    .await;
    assert_eq!(
        identity,
        json!({"service":"local","user_id":"local-aiko","display_name":"Aiko","person_id":"aiko"})
    );
    for (name, id) in [("missing", ""), ("general", "general")] {
        let resolved = command(
            &native,
            &[
                "chat",
                "resolve-channel",
                "--person",
                "aiko",
                "--channel-name",
                name,
            ],
            "",
        )
        .await;
        assert_eq!(resolved["channel_id"], id);
    }

    let ids = |page: &Value| {
        page["messages"]
            .as_array()
            .unwrap()
            .iter()
            .map(|m| {
                assert!(m.get("status").is_none());
                m["message_id"].as_str().unwrap().to_owned()
            })
            .collect::<Vec<_>>()
    };
    for reference in [
        &["--channel-name", "general", "--thread-id", "1"][..],
        &["--message-url", "local://chat/general/1"][..],
    ] {
        let mut all = vec![
            "chat", "inspect", "thread", "--person", "aiko", "--limit", "1",
        ];
        all.extend(reference);
        let first = command(&native, &all, "").await;
        assert_eq!(ids(&first), ["1"]);
        assert_eq!(first["next_cursor"], "1");
        assert_eq!(first["thread_id"], "1");
        all.extend(["--cursor", "1"]);
        let next = command(&native, &all, "").await;
        assert_eq!(ids(&next), ["reply"]);
        assert_eq!(next["next_cursor"], "");
    }
    refused(
        &native,
        &["chat", "inspect", "thread", "--person", "aiko"],
        "",
        &message("en", "cli.member.chat_message_required", &[]),
    )
    .await;
    // Naive times are the device's local time.
    for (since, from) in [
        ("2026-05-01", local(1, 0, 0)),
        ("2026-05-01T09:00:00", local(1, 9, 0)),
    ] {
        let mut args = vec![
            "chat",
            "inspect",
            "channel",
            "--person",
            "aiko",
            "--channel-id",
            "general",
            "--since",
            since,
            "--until",
            "2026-05-02T09:00:00",
        ];
        let all = command(&native, &args, "").await;
        assert_eq!(all["since"], from.to_rfc3339());
        assert_eq!(all["until"], local(2, 9, 0).to_rfc3339());
        assert_eq!(ids(&all), ["1", "2"]);
        assert_eq!(all["next_cursor"], "");
        args.extend(["--limit", "1"]);
        let first = command(&native, &args, "").await;
        assert_eq!(ids(&first), ["1"]);
        assert_eq!(first["next_cursor"], "1");
    }
    let reply = refused(
        &native,
        &[
            "chat",
            "inspect",
            "channel",
            "--person",
            "aiko",
            "--channel-id",
            "general",
            "--since",
            "invalid",
        ],
        "",
        &message("en", "cli.member.time_invalid", &[]),
    )
    .await;
    assert_eq!(reply["exit_code"], 2);

    let post = command(
        &native,
        &[
            "chat",
            "post",
            "--person",
            "aiko",
            "--channel-name",
            "general",
            "--content-stdin",
        ],
        "Hello @Yuki",
    )
    .await;
    assert_eq!(post["posted"], true);
    assert_eq!(post["channel_id"], "general");
    assert_eq!(post["text"], "Hello @yuki");
    assert_eq!(post["thread_id"], post["message_id"]);
    assert!(chrono::DateTime::parse_from_rfc3339(post["occurred_at"].as_str().unwrap()).is_ok());
    let by_url = command(
        &native,
        &[
            "chat",
            "reply",
            "--person",
            "aiko",
            "--message-url",
            "local://chat/general/1",
            "--content-stdin",
        ],
        "Reply @Yuki",
    )
    .await;
    assert_eq!(by_url["thread_id"], "1");
    let by_name = command(
        &native,
        &[
            "chat",
            "reply",
            "--person",
            "aiko",
            "--channel-name",
            "general",
            "--thread-id",
            "1",
            "--content-stdin",
        ],
        "By name @Yuki",
    )
    .await;
    assert_eq!(by_name["thread_id"], "1");
    let reaction = command(
        &native,
        &[
            "chat",
            "reaction",
            "add",
            "--person",
            "aiko",
            "--message-url",
            "local://chat/general/reply?thread=1",
            "--reaction",
            "ack",
        ],
        "",
    )
    .await;
    assert_eq!(reaction["message_id"], "reply");
    assert_eq!(reaction["reacted"], true);
    refused(
        &native,
        &[
            "chat",
            "post",
            "--person",
            "aiko",
            "--channel-name",
            "missing",
            "--content-stdin",
        ],
        "text",
        &message(
            "en",
            "cli.member.chat_channel_missing",
            &[("name", "missing")],
        ),
    )
    .await;
    let written = std::fs::read_to_string(&file).unwrap();
    let written = written
        .lines()
        .skip(lines.len())
        .map(|line| serde_json::from_str::<Value>(line).unwrap())
        .collect::<Vec<_>>();
    assert_eq!(
        written
            .iter()
            .map(|v| (
                v["text"].as_str().or(v["reaction"].as_str()).unwrap(),
                v["thread_id"].as_str().unwrap_or("")
            ))
            .collect::<Vec<_>>(),
        [
            ("Hello @yuki", post["message_id"].as_str().unwrap()),
            ("Reply @yuki", "1"),
            ("By name @yuki", "1"),
            ("ack", ""),
        ]
    );
}

#[tokio::test]
async fn slack_identity_errors_keep_their_category_and_credentials_report_each_token() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let double = crate::config_api::tests::providers::slack().await;
    let closed = {
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        format!("http://{}/api", listener.local_addr().unwrap())
    };
    let slack = |base: &str| {
        configure(&native, |project| {
            project["services"]["chat_service"] = json!({"name":"slack","base_url":base});
        })
    };
    let secrets = |values: &[(&str, &str)]| {
        let writes =
            SharedWrites::new(native.identity_root.clone(), Some(native.workspace.clone()));
        let store = gb_config::secrets::SecretStore::new(
            &writes,
            gb_config::secrets::Scope::Identity,
            gb_config::secrets::DeviceKey {
                machine_root: native.data.parent().unwrap().into(),
                keychain: native.keychain.as_ref(),
            },
        )
        .unwrap();
        for (name, value) in values {
            store
                .set(&gb_config::team::person_secret_name("aiko", name), value)
                .unwrap();
        }
    };
    let identity = ["chat", "identity", "--person", "aiko", "--format", "json"];
    let session = &native;
    let credentials = move || async move {
        command(
            session,
            &[
                "context",
                "--person",
                "aiko",
                "--check-credentials",
                "--format",
                "json",
            ],
            "",
        )
        .await["chat_credentials"]
            .clone()
    };
    let statuses = |checks: &Value| {
        checks["credentials"]
            .as_array()
            .unwrap()
            .iter()
            .map(|c| {
                (
                    c["name"].as_str().unwrap().to_owned(),
                    c["status"].as_str().unwrap().to_owned(),
                )
            })
            .collect::<Vec<_>>()
    };
    let pair = |bot: &str, app: &str| {
        vec![
            ("bot_token".to_owned(), bot.to_owned()),
            ("app_token".to_owned(), app.to_owned()),
        ]
    };

    slack(&double.base);
    refused(
        &native,
        &identity,
        "",
        &service_message(
            "en",
            &ServiceError::MissingCredential {
                name: gb_config::team::person_secret_name("aiko", "SLACK_BOT_TOKEN"),
            },
        ),
    )
    .await;
    let unconfigured = credentials().await;
    assert_eq!(unconfigured["status"], "unconfigured");
    assert_eq!(
        statuses(&unconfigured),
        pair("unconfigured", "unconfigured")
    );

    secrets(&[("SLACK_BOT_TOKEN", "xoxb-fixture")]);
    assert_eq!(
        command(&native, &identity, "").await,
        json!({"service":"slack","user_id":"U01234567","display_name":"Test bot","person_id":"aiko"})
    );
    let mixed = credentials().await;
    assert_eq!(mixed["status"], "ok");
    assert_eq!(statuses(&mixed), pair("ok", "unconfigured"));

    secrets(&[("SLACK_APP_TOKEN", "xapp-fixture")]);
    *double.mode.lock().unwrap() = "auth_error".into();
    let failed = credentials().await;
    assert_eq!(failed["status"], "failed");
    assert_eq!(statuses(&failed), pair("failed", "ok"));
    assert_eq!(failed["credentials"][0]["error_args"]["member"], "aiko");
    assert_eq!(
        failed["credentials"][0]["error_args"]["code"],
        "invalid_auth"
    );
    assert!(failed["credentials"][0]["error"].is_string());
    assert!(failed["credentials"][1].get("error").is_none());
    refused(
        &native,
        &identity,
        "",
        &service_message("en", &ServiceError::Failed),
    )
    .await;
    *double.mode.lock().unwrap() = "http_error".into();
    refused(
        &native,
        &identity,
        "",
        &service_message("en", &ServiceError::Failed),
    )
    .await;
    slack(&closed);
    refused(
        &native,
        &identity,
        "",
        &service_message("en", &ServiceError::Unavailable),
    )
    .await;
    configure(&native, |project| {
        project["services"]["chat_service"] = json!({"name":"carrier-pigeon"});
    });
    refused(
        &native,
        &identity,
        "",
        &service_message(
            "en",
            &ServiceError::Diagnostic {
                class: ServiceErrorClass::Unsupported,
                key: "integrations.resources.unsupported",
                args: [
                    ("service".into(), "chat_service".into()),
                    ("name".into(), "carrier-pigeon".into()),
                ]
                .into(),
            },
        ),
    )
    .await;
}
