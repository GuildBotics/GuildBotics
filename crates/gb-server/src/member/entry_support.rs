//! The member entries the entry contracts drive: a Hub member request and a
//! bound workflow guest's member command, with the team configuration, the
//! run journal and the embedded code host as their far side.
use super::*;
use gb_environment::broker::{Invocation, Result as Answer};
use tower::ServiceExt;

/// `POST /-/guildbotics/api/member/run` as the owner's client sends it.
pub(crate) async fn hub(native: &Native, arguments: &[&str], stdin: &str) -> Answer {
    let root = tempfile::tempdir().unwrap();
    let api = Arc::new(crate::api::Api::for_test(
        root.path(),
        crate::api::Selected {
            member: Some(Arc::new(Backend {
                version: "fixture".into(),
                workspace_id: "workspace".into(),
                executor: Arc::new(native.clone()),
                timeout: Duration::from_secs(60),
            })),
            ..Default::default()
        },
    ));
    let token = std::fs::read_to_string(api.auth.owner_token_path()).unwrap();
    let body = json!({"version":"fixture","workspace_id":"workspace","arguments":arguments,"stdin":stdin,
        "interactive_host":"fixture-client","interactive_thread_key":"thread"});
    let response = crate::api::router(api.clone())
        .oneshot(
            axum::http::Request::builder()
                .method("POST")
                .uri("/-/guildbotics/api/member/run")
                .header("host", "127.0.0.1:8765")
                .header("content-type", "application/json")
                .header("authorization", format!("Bearer {}", token.trim()))
                .body(axum::body::Body::from(body.to_string()))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(response.status(), axum::http::StatusCode::OK);
    let bytes = axum::body::to_bytes(response.into_body(), 4 << 20)
        .await
        .unwrap();
    api.work.close();
    api.work.wait().await;
    let reply: Value = serde_json::from_slice(&bytes).unwrap();
    Answer {
        exit_code: reply["exit_code"].as_i64().unwrap() as i32,
        stdout: reply["stdout"].as_str().unwrap_or("").into(),
        stderr: reply["stderr"].as_str().unwrap_or("").into(),
    }
}

/// A workflow run's guest, whose member commands reach the broker handler.
pub(crate) struct Run {
    pub invocation: Invocation,
    handler: gb_environment::broker::Handler,
}
impl Run {
    pub fn new(native: &Native, invocation: Invocation) -> Self {
        let handler = native
            .broker(
                invocation.clone(),
                gb_environment::guest_process::Channel::new(),
            )
            .unwrap();
        Self {
            invocation,
            handler,
        }
    }
    pub async fn call(&self, arguments: &[&str], stdin: &str) -> Answer {
        (self.handler)(
            arguments.iter().map(|v| (*v).into()).collect(),
            stdin.into(),
            self.invocation.clone(),
        )
        .await
    }
    pub async fn ok(&self, arguments: &[&str], stdin: &str) -> Value {
        ok(&self.call(arguments, stdin).await)
    }
    /// `task complete` (or `chat complete`) with the summary on stdin.
    pub async fn complete(
        &self,
        command: &str,
        status: &str,
        extra: &[&str],
        summary: &str,
    ) -> Answer {
        let mut arguments = command.split_whitespace().collect::<Vec<_>>();
        arguments.extend(["--person", "aiko", "--status", status]);
        arguments.extend(extra);
        arguments.push("--content-stdin");
        self.call(&arguments, summary).await
    }
    pub fn record(&self, native: &Native) -> Option<RunRecord> {
        RunStore::open(&native.workspace)
            .read(&self.invocation.run_id)
            .unwrap()
    }
}
/// The invocation of a writing workflow run of aiko.
pub(crate) fn invocation(run_id: &str, work_kind: &str, work_identity: &str) -> Invocation {
    Invocation {
        chat_subject: None,
        repair: false,
        person_id: "aiko".into(),
        run_id: run_id.into(),
        trace_id: run_id.into(),
        work_kind: work_kind.into(),
        work_identity: work_identity.into(),
        cwd: "/guest".into(),
        access: gb_wire::CommandAccess {
            read_only: false,
            inspects: vec![],
        },
    }
}

pub(crate) fn ok(answer: &Answer) -> Value {
    assert_eq!(answer.exit_code, 0, "{}", answer.stderr);
    serde_json::from_str(&answer.stdout).unwrap()
}
/// A refusal the entry renders from `key` in English, with nothing on stdout.
pub(crate) fn refused(answer: &Answer, key: &str, args: &[(&str, &str)]) {
    assert_ne!(answer.exit_code, 0, "{}", answer.stdout);
    assert!(answer.stdout.is_empty(), "{}", answer.stdout);
    assert_eq!(
        answer.stderr,
        format!("Error: {}\n", crate::i18n::t("en", key, args))
    );
}

/// Adds a member to the team: its identity and its participation.
pub(crate) fn member(native: &Native, id: &str, identity: Value, participation: Value) {
    let mut identity = identity;
    identity["person_id"] = id.into();
    for (path, value) in [
        (
            native.identity_root.join(format!(
                ".guildbotics/config/team/members/{id}/identity.yml"
            )),
            identity,
        ),
        (
            native
                .workspace
                .join(format!(".guildbotics/config/team/members/{id}/member.yml")),
            participation,
        ),
    ] {
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, value.to_string()).unwrap();
    }
}
/// A teammate agent that patrols tickets, so it can receive waiting work.
pub(crate) fn teammate(native: &Native, id: &str) {
    member(
        native,
        id,
        json!({"name":id,"person_type":"agent"}),
        json!({"is_active":true,"routine_commands":["workflows/ticket_driven_workflow"]}),
    );
}

/// Stores a secret of the identity, which every output must mask.
pub(crate) fn secret(native: &Native, key: &str, value: &str) {
    let writes = SharedWrites::new(native.identity_root.clone(), Some(native.workspace.clone()));
    SecretStore::new(
        &writes,
        Scope::Identity,
        DeviceKey {
            machine_root: native.data.parent().unwrap().into(),
            keychain: native.keychain.as_ref(),
        },
    )
    .unwrap()
    .set(key, value)
    .unwrap();
}
/// The local chat service's history of channel `C1`.
pub(crate) fn chat_history(native: &Native, messages: &[(&str, &str)]) {
    let path = native
        .workspace
        .join(".guildbotics/local/services/chat/C1.jsonl");
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    let rows = messages
        .iter()
        .enumerate()
        .map(|(i, (id, thread))| {
            format!(
                "{}\n",
                json!({"message_id":id,"thread_id":thread,"author":"owner","text":"Please answer.",
                    "occurred_at":format!("2026-11-05T00:00:{i:02}Z")})
            )
        })
        .collect::<String>();
    std::fs::write(path, rows).unwrap();
}

/// Starts aiko's run journal as the workflow runtime does, with `evidence`.
pub(crate) fn journal(native: &Native, run_id: &str, work_kind: &str, evidence: &[(&str, Value)]) {
    journal_of(native, "aiko", run_id, work_kind, evidence);
}
pub(crate) fn journal_of(
    native: &Native,
    member: &str,
    run_id: &str,
    work_kind: &str,
    evidence: &[(&str, Value)],
) {
    let writes = SharedWrites::new(native.identity_root.clone(), Some(native.workspace.clone()));
    let record: RunRecord = serde_json::from_value(json!({"run_id":run_id,"work_kind":work_kind,
        "execution_mode":"autonomous","member_id":member,"device_id":"fixture",
        "started_at":chrono::Utc::now().to_rfc3339()}))
    .unwrap();
    let redactor = Redactor::default();
    writes
        .transaction(|writer| {
            let store = RunStore::open(&native.workspace);
            let mut record = store.start(writer, record, &redactor)?;
            for (kind, payload) in evidence {
                record = store.append(
                    writer,
                    record,
                    &json!({"kind":"evidence","evidence_type":kind,"payload":payload}),
                    &chrono::Utc::now().to_rfc3339(),
                    &redactor,
                )?;
            }
            Ok(())
        })
        .unwrap();
}
pub(crate) fn evidence(record: &RunRecord) -> Vec<&str> {
    record
        .provider_evidence
        .iter()
        .filter_map(|e| e["type"].as_str())
        .collect()
}

pub(crate) fn tickets(native: &Native, person: &str) -> TicketAgent {
    TicketAgent::new(
        native.branvil.clone().unwrap(),
        "acme".into(),
        person.into(),
        person.into(),
    )
}
pub(crate) fn code(native: &Native, person: &str) -> CodeAgent {
    CodeAgent::new(
        native.branvil.clone().unwrap(),
        "acme".into(),
        person.into(),
        person.into(),
    )
}
/// A ready ticket of `acme/demo`, assigned to `assignee` when given.
pub(crate) async fn ticket(native: &Native, title: &str, assignee: Option<&str>) -> String {
    tickets(native, "aiko")
        .create_ticket(CreateTicket {
            tracker: "acme/demo".into(),
            title: title.into(),
            body: String::new(),
            labels: vec![],
            interactive: false,
            assignee: assignee.map(|a| ActorName(a.into())),
            lane: Some(CreateLane::Ready),
            parent: None,
            blocked_by: vec![],
        })
        .await
        .unwrap()
        .target
        .url
}

/// Git on the code host's `acme/demo` repository, outside any user Git setup.
pub(crate) fn repository_git(native: &Native, args: &[&str]) -> String {
    let root = &native.fixture.as_ref().unwrap().root;
    let output = std::process::Command::new("git")
        .arg("--git-dir")
        .arg(root.join("repos/acme/demo.git"))
        .args(args)
        .env_clear()
        .env("PATH", std::env::var_os("PATH").unwrap_or_default())
        .env("HOME", root)
        .env("GIT_CONFIG_NOSYSTEM", "1")
        .env("GIT_CONFIG_GLOBAL", root.join("empty-config"))
        .env("GIT_INDEX_FILE", root.join("entry-index"))
        .env("GIT_AUTHOR_NAME", "Fixture")
        .env("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
        .env("GIT_COMMITTER_NAME", "Fixture")
        .env("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
        .output()
        .unwrap();
    assert!(
        output.status.success(),
        "{}",
        String::from_utf8_lossy(&output.stderr)
    );
    String::from_utf8(output.stdout).unwrap().trim().into()
}
/// Commits `file` with `body` on top of `parent` as `branch`'s new head.
pub(crate) fn commit(
    native: &Native,
    branch: &str,
    parent: Option<&str>,
    file: &str,
    body: &str,
) -> String {
    let content = native.workspace.join("../fixture-content");
    std::fs::write(&content, body).unwrap();
    let blob = repository_git(native, &["hash-object", "-w", content.to_str().unwrap()]);
    repository_git(native, &["read-tree", parent.unwrap_or("--empty")]);
    repository_git(
        native,
        &[
            "update-index",
            "--add",
            "--cacheinfo",
            &format!("100644,{blob},{file}"),
        ],
    );
    let tree = repository_git(native, &["write-tree"]);
    let mut args = vec!["commit-tree", &tree, "-m", branch];
    if let Some(parent) = parent {
        args.extend(["-p", parent]);
    }
    let sha = repository_git(native, &args);
    repository_git(
        native,
        &["update-ref", &format!("refs/heads/{branch}"), &sha],
    );
    sha
}
/// A pipeline of one `test` job, required on the default branch or not.
pub(crate) fn pipeline(required: bool) -> String {
    format!(
        "[[jobs]]\nname = \"test\"\nrequired = {required}\nimage = \"docker.io/library/alpine:3.22\"\ncommands = [\"true\"]\n"
    )
}
/// `main` with a readme and the pipeline; returns its head.
pub(crate) fn main_branch(native: &Native, required: bool) -> String {
    let first = commit(native, "main", None, "readme", "first\n");
    let head = commit(
        native,
        "main",
        Some(&first),
        ".guildbotics-ci.toml",
        &pipeline(required),
    );
    repository_git(native, &["symbolic-ref", "HEAD", "refs/heads/main"]);
    head
}
/// A new branch from main's tip, and a pull request of it by `author`.
pub(crate) async fn pull(
    native: &Native,
    branch: &str,
    author: &str,
    tickets: &[TicketLink],
) -> String {
    let main = repository_git(native, &["rev-parse", "refs/heads/main"]);
    commit(native, branch, Some(&main), "readme", branch);
    let request = CreatePullRequest {
        public_text: None,
        repository: "acme/demo".into(),
        head: branch.into(),
        base: "main".into(),
        title: branch.into(),
        body: String::new(),
        draft: false,
        tickets: tickets.to_vec(),
    };
    if author == "owner" {
        let owner = &native.fixture.as_ref().unwrap().owner;
        let request = json!({"title":branch,"head":branch,"base":"main",
            "tickets":tickets.iter().map(|t| json!({"url":t.url,"closes":t.closes})).collect::<Vec<_>>()});
        owner
            .pulls_create("acme/demo", branvil::test_support::input(request))
            .await
            .unwrap()
            .pull
            .url
    } else {
        code(native, author)
            .create_pull_request(request)
            .await
            .unwrap()
            .written
            .target
            .url
    }
}
fn number(url: &str) -> u64 {
    url.rsplit('/').next().unwrap().parse().unwrap()
}
pub(crate) async fn close_pull(native: &Native, url: &str) {
    let owner = &native.fixture.as_ref().unwrap().owner;
    owner
        .pulls_set_open("acme/demo", number(url), false)
        .await
        .unwrap();
}
pub(crate) async fn merge_pull(native: &Native, url: &str) {
    let view = code(native, "aiko").pull_view(url).await.unwrap();
    let support = native.fixture.as_ref().unwrap();
    branvil::test_support::merge(
        &support.owner,
        "acme/demo",
        view.number,
        &view.head_sha,
        &view.base_sha,
    )
    .await;
}
/// Registers the `test` check of `sha`, finished with `conclusion` if given.
pub(crate) async fn check(native: &Native, branch: &str, sha: &str, conclusion: Option<&str>) {
    let support = native.fixture.as_ref().unwrap();
    branvil::test_support::check(
        &support.data,
        &support.root,
        "acme/demo",
        branch,
        sha,
        conclusion,
    )
    .await;
}
