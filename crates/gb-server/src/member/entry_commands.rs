//! Entry contracts of member commands. Each test sends a Hub member request
//! (bound to a workflow run where the guest's broker would bind it) and checks
//! the reply, the embedded Branvil read back through its API, the local chat
//! files, and the run record later commands observe.
use super::Executor as _;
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

/// `ticket update` of `url` as aiko with `options`.
fn update(url: &str, options: &[&str]) -> Vec<String> {
    ["ticket", "update", "--person", "aiko", "--url", url]
        .iter()
        .chain(options)
        .map(|v| (*v).to_owned())
        .collect()
}
async fn queued(agent: &TicketAgent, url: &str) -> bool {
    agent
        .candidates(&RunHistory::default())
        .await
        .unwrap()
        .iter()
        .any(|ticket| ticket.url.as_deref() == Some(url))
}

#[tokio::test]
async fn ticket_ready_in_a_workflow_run_refuses_closed_current_and_interactive_only_changes() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let agent = tickets(&native);
    let current = ticket(&agent, "Current ticket").await;
    let closed = ticket(&agent, "Closed ticket").await;
    close_ticket(&agent, &closed).await;
    let url = ticket(&agent, "Prepare for patrol").await;
    assert!(!queued(&agent, &url).await);
    let session = bound(&native, "ready-run", "ticket", &current, false);
    // The current ticket is recognized under another spelling of its URL.
    let current_alias = current.replace(
        "/workspaces/acme/repos/demo/",
        "/workspaces/ACME/repos/DEMO/",
    );
    assert_ne!(current_alias, current);
    let ready = ["--lane", "ready", "--assignee", "aiko", "--human-approved"];
    let targets = [url.as_str(), current.as_str(), closed.as_str()];
    let mut revisions = vec![];
    for target in targets {
        revisions.push(revision(&agent, target).await);
    }
    for (target, options, key) in [
        (
            closed.as_str(),
            &ready[..],
            "integrations.branvil.api.ticket_ready_closed",
        ),
        (
            current_alias.as_str(),
            &ready[..],
            "integrations.branvil.api.ticket_ready_current",
        ),
        (
            url.as_str(),
            &["--lane", "in_progress", "--human-approved"][..],
            "cli.member.ticket_update_interactive_only",
        ),
        (
            url.as_str(),
            &["--before", current.as_str(), "--human-approved"][..],
            "cli.member.ticket_order_workflow",
        ),
    ] {
        let mut args = update(target, options);
        args.extend(["--title", "Must stay unchanged"].map(str::to_owned));
        refused(&session, &strs(&args), "", &message("en", key, &[])).await;
    }
    for (target, before) in targets.into_iter().zip(revisions) {
        assert_eq!(revision(&agent, target).await, before, "{target}");
    }
    let args = update(&url, &ready);
    let updated = command(&session, &strs(&args), "").await;
    assert_eq!(updated["lane"], "ready");
    assert_eq!(updated["assignee"]["name"], "aiko");
    assert!(queued(&agent, &url).await);
    // A retried approval changes nothing more.
    assert_eq!(command(&session, &strs(&args), "").await, updated);
}

#[tokio::test]
async fn ticket_changes_need_approval_before_the_roster_and_only_agents_act() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    join_team(&native, "mina", "Mina", "human");
    configure(&native, |project| project["language"] = "ja".into());
    let agent = tickets(&native);
    let work = ticket(&agent, "Work").await;
    // Approval is asked before the roster or the service: "url" is no ticket.
    let create = [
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
        "--content-stdin",
    ];
    refused(
        &native,
        &create,
        "Body",
        "Error: チケットの作成には、人の依頼または承認が必要です。人に確認してから --human-approved を付けて再実行してください。\n",
    )
    .await;
    for (options, action, args) in [
        (
            &["--state", "closed"][..],
            "cli.member.ticket_state",
            &[("state", "closed")][..],
        ),
        (&["--interactive"][..], "cli.member.ticket_interactive", &[]),
        (
            &["--assignee", "missing"][..],
            "cli.member.ticket_assignment_lane",
            &[],
        ),
        (&["--before", "anchor"][..], "cli.member.ticket_order", &[]),
    ] {
        let action = crate::i18n::t("ja", action, args);
        let expected = message(
            "ja",
            "cli.member.human_approval_required",
            &[("action", action.as_str())],
        );
        refused(&native, &strs(&update("url", options)), "", &expected).await;
    }
    let missing = message("ja", "cli.member.ticket_assignee", &[("person", "missing")]);
    refused(
        &native,
        &[&create[..], &["--human-approved"]].concat(),
        "Body",
        &missing,
    )
    .await;
    let before = revision(&agent, &work).await;
    let options = [
        "--assignee",
        "missing",
        "--human-approved",
        "--title",
        "Unchanged on refusal",
    ];
    refused(&native, &strs(&update(&work, &options)), "", &missing).await;
    assert_eq!(revision(&agent, &work).await, before);

    let options = ["--before", "a", "--after", "b", "--human-approved"];
    let conflict = message("ja", "cli.member.ticket_order_conflict", &[]);
    let reply = refused(&native, &strs(&update(&work, &options)), "", &conflict).await;
    assert_eq!(reply["exit_code"], 2);
    // An approved placement alone reaches the code host instead of being
    // taken for an empty update.
    let options = ["--before", "anchor", "--human-approved"];
    let reply = run(&native, &strs(&update(&work, &options)), "").await;
    assert_eq!(reply["exit_code"], 1, "{reply}");
    assert_ne!(
        reply["stderr"],
        message("ja", "cli.member.ticket_update_empty", &[])
    );

    // A human assignee acts as the code host's owner.
    let options = [
        "--assignee",
        "mina",
        "--interactive",
        "--lane",
        "in_progress",
        "--human-approved",
    ];
    let result = command(&native, &strs(&update(&work, &options)), "").await;
    assert_eq!(result["assignee"]["name"], "owner");
    assert_eq!(result["lane"], "in_progress");
    assert_eq!(result["interactive"], true);
    let view = agent.ticket_view(&work).await.unwrap();
    assert_eq!(view.assignee.map(|a| a.name).as_deref(), Some("owner"));

    let parent = ticket(&agent, "parent").await;
    let blocker = ticket(&agent, "blocker").await;
    // A ticket started in progress is blocked only by open tickets.
    close_ticket(&agent, &blocker).await;
    let padded = format!(" {blocker} ");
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
            "mina",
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
    assert_eq!(view.assignee.map(|a| a.name).as_deref(), Some("owner"));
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
    assert_eq!(view.parent.map(|t| t.url), Some(parent));

    // A human member is never the subject of a member command.
    refused(
        &native,
        &[
            "ticket",
            "comment",
            "--person",
            "mina",
            "--url",
            work.as_str(),
            "--content-stdin",
        ],
        "body",
        &message("ja", "cli.member.human_subject", &[]),
    )
    .await;
    assert!(
        agent
            .read(Resource::TicketComments, &work, None, "")
            .await
            .unwrap()
            .items()
            .is_empty()
    );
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
    // Every service write and a chat write.
    let pr = format!("{url}/pull");
    for line in [
        format!("ticket comment --url {url}"),
        "ticket create --tracker acme/demo --title T --human-approved".into(),
        format!("ticket update --url {url} --title T"),
        format!("ticket reaction add --url {url} --comment-id 1 --reaction ack"),
        "pr create --repo acme/demo --head topic --title T".into(),
        format!("pr update --url {pr} --title T"),
        format!("pr comment --url {pr}"),
        format!("pr review --url {pr} --event comment --head h"),
        format!("pr review-comment --url {pr} --head h --path f --line 1"),
        format!("pr reply --url {pr} --reply-target-id 1"),
        format!("pr reaction add --url {pr} --comment-id 1 --reaction ack"),
        "chat post --channel-id general".into(),
    ] {
        let mut args: Vec<&str> = line.split(' ').collect();
        let options = args.iter().position(|a| a.starts_with("--")).unwrap();
        args.splice(options..options, ["--person", "aiko"]);
        if !line.contains("reaction") {
            args.push("--content-stdin");
        }
        refused(&chat, &args, "body", &stale).await;
    }
    // An upload's file comes with the Hub request.
    let image = temp.path().join("upload");
    std::fs::write(&image, b"\x89PNG\r\n\x1a\nraw").unwrap();
    let mut upload = request(
        &"ticket attachment upload --person aiko --repo acme/demo --file a.png"
            .split(' ')
            .collect::<Vec<_>>(),
        "",
    );
    upload.data.insert("attachment_name".into(), "a.png".into());
    let reply = chat
        .execute(upload, false, Some(&image), &temp.path().join("out"))
        .await;
    assert_eq!(reply.stderr, stale);
    assert!(
        agent
            .read(Resource::TicketComments, &url, None, "")
            .await
            .unwrap()
            .items()
            .is_empty()
    );
    assert!(
        !native
            .workspace
            .join(".guildbotics/local/services/chat/general.jsonl")
            .exists()
    );
    // Usage errors are reported before the chat is consulted.
    refused(
        &chat,
        &strs(&update(&url, &["--add-label", " "])),
        "",
        &message("en", "cli.member.ticket_update_empty", &[]),
    )
    .await;
    refused(
        &chat,
        &["pr", "update", "--person", "aiko", "--url", &pr],
        "",
        &message("en", "cli.member.pr_update_empty", &[]),
    )
    .await;
}

#[tokio::test]
async fn an_unconfigured_code_host_keeps_its_category_and_only_work_with_pull_requests_needs_it() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let agent = tickets(&native);
    let url = ticket(&agent, "Ticket").await;
    configure(&native, |project| {
        project["services"]["code_hosting_service"]["name"] = "github".into();
    });
    let unsupported = service_message("en", &ServiceError::Unsupported);
    // A read-only run reads without a delegated write; the context, with its
    // chat credentials, needs no code host.
    let read_only = bound(&native, "read-run", "command", "work", true);
    let context = command(
        &read_only,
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
    let reply = "pr reply --person aiko --url url --reply-target-id id --content-stdin";
    let reply = reply.split(' ').collect::<Vec<_>>();
    refused(&native, &reply, "body", &unsupported).await;
    let other = bound(&native, "other-run", "command", "work", false);
    command(&other, &comment, "answered").await;
    let done = command(&other, &complete, "finished").await;
    assert_eq!(done["completed"], true);
    assert_eq!(done["pr_readiness"], json!([]));
    let work = bound(&native, "ticket-run", "ticket", &url, false);
    command(&work, &comment, "answered").await;
    refused(&work, &complete, "finished", &unsupported).await;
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
    owner
        .pulls_create(
            "acme/demo",
            branvil::test_support::input(
                json!({"title":"theirs","head":"theirs","base":"main","tickets":[{"url":work}]}),
            ),
        )
        .await
        .unwrap();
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
    // The other author's and the closed pull request never block.
    let blockers = format!("{mine}: running; {touched}: running");
    refused(
        &session,
        &complete,
        "finished",
        &message(
            "en",
            "cli.member.required_checks_incomplete",
            &[("blockers", blockers.as_str())],
        ),
    )
    .await;
    for index in [0, 3] {
        finish_check(&native, branches[index], &heads[index], "success").await;
    }
    assert_eq!(
        command(&session, &complete, "finished").await["completed"],
        true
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
    let download = [
        "pr",
        "artifact",
        "download",
        "--person",
        "aiko",
        "--url",
        pr.as_str(),
        "--name",
        "report",
    ];
    let missing = format!("No artifact report of {} in acme/demo.", heads[0]);
    let not_found = [("message", missing.as_str())];
    let expected = message("en", "integrations.branvil.api.not_found", &not_found);
    refused(&native, &download, "", &expected).await;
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
    let foreign = job.replace("/workspaces/acme/", "/workspaces/other/");
    refused(
        &session,
        &strs(&retry(&foreign)),
        "",
        &service_message("en", &ServiceError::OutOfScope),
    )
    .await;
    // The code host's own diagnosis of an unknown job keeps its context.
    let reply = run(&session, &strs(&retry(&format!("{jobs}missing"))), "").await;
    assert_eq!(reply["exit_code"], 1);
    let stderr = reply["stderr"].as_str().unwrap();
    assert!(
        stderr.contains("missing") && stderr.contains("acme/demo"),
        "{stderr}"
    );
    assert_eq!(evidence(), 0);
    let next = command(&session, &strs(&retry(&job)), "").await["url"]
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
    let mut thread = vec![
        "chat",
        "inspect",
        "thread",
        "--person",
        "aiko",
        "--limit",
        "1",
        "--message-url",
        "local://chat/general/1",
    ];
    let first = command(&native, &thread, "").await;
    assert_eq!(ids(&first), ["1"]);
    assert_eq!(first["thread_id"], "1");
    assert_eq!(first["next_cursor"], "1");
    thread.extend(["--cursor", "1"]);
    let next = command(&native, &thread, "").await;
    assert_eq!(ids(&next), ["reply"]);
    assert_eq!(next["next_cursor"], "");
    // Naive times are the device's local time.
    let channel = command(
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
            "2026-05-01T09:00:00",
            "--until",
            "2026-05-02T09:00:00",
        ],
        "",
    )
    .await;
    assert_eq!(channel["since"], local(1, 9, 0).to_rfc3339());
    assert_eq!(channel["until"], local(2, 9, 0).to_rfc3339());
    assert_eq!(ids(&channel), ["1", "2"]);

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
    assert_eq!(post["thread_id"], post["message_id"]);
    let reply = command(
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
        "Reply @Yuki",
    )
    .await;
    assert_eq!(reply["thread_id"], "1");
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
    refused(
        &native,
        &["chat", "inspect", "thread", "--person", "aiko"],
        "",
        &message("en", "cli.member.chat_message_required", &[]),
    )
    .await;
    // A channel id the agent passes cannot name a file outside the chat's.
    refused(
        &native,
        &[
            "chat",
            "post",
            "--person",
            "aiko",
            "--channel-id",
            "../outside",
            "--content-stdin",
        ],
        "text",
        &service_message("en", &ServiceError::NotFound),
    )
    .await;
    assert!(!file.parent().unwrap().join("../outside.jsonl").exists());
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
    assert_eq!(
        failed["credentials"][0]["error_args"]["code"],
        "invalid_auth"
    );
    assert!(failed["credentials"][0]["error"].is_string());
    refused(
        &native,
        &identity,
        "",
        &service_message("en", &ServiceError::Failed),
    )
    .await;
    *double.mode.lock().unwrap() = "unsafe_scope".into();
    let scope = run(
        &native,
        &[
            "chat",
            "resolve-channel",
            "--person",
            "aiko",
            "--channel-name",
            "general",
        ],
        "",
    )
    .await;
    // Only scope names of Slack's missing_scope answer reach the member.
    let said = scope["stderr"].as_str().unwrap();
    assert!(
        said.contains("channels:read") && said.contains("chat:write"),
        "{said}"
    );
    assert!(
        !said.contains("xoxb") && !said.contains("example.invalid"),
        "{said}"
    );
    // An app token Slack refuses is reported under its own secret name.
    *double.mode.lock().unwrap() = "app_error".into();
    let app = credentials().await;
    assert_eq!(statuses(&app), pair("ok", "failed"));
    assert_eq!(
        app["credentials"][1]["error_args"]["name"],
        gb_config::team::person_secret_name("aiko", "SLACK_APP_TOKEN")
    );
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
    // A stored member whose secret names would read as this member's is a
    // conflict: neither member's secrets are read.
    slack(&double.base);
    let other = native
        .identity_root
        .join(".guildbotics/config/team/members/AIKO/identity.yml");
    std::fs::create_dir_all(other.parent().unwrap()).unwrap();
    std::fs::write(&other, "{}").unwrap();
    double.calls.lock().unwrap().clear();
    refused(
        &native,
        &identity,
        "",
        &service_message(
            "en",
            &ServiceError::CredentialPrefixConflict {
                member: "aiko".into(),
                conflicting_member: "AIKO".into(),
            },
        ),
    )
    .await;
    assert!(double.calls.lock().unwrap().is_empty());
}
