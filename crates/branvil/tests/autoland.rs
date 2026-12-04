//! Landing pull requests automatically against a real service: a repository
//! with `auto_land` merges (or, with an upstream, publishes) an open pull
//! request that is not a draft once its required approvals and checks are
//! there, publishes one once, tells the webhook of an automatic publish once,
//! and keeps the webhook's URL a secret.

use std::collections::VecDeque;
use std::path::PathBuf;
use std::sync::{Arc, Mutex};

use axum::extract::State;
use axum::http::StatusCode as Status;
use axum::routing::post;
use reqwest::StatusCode;
use serde_json::{Value, json};

use crate::ci::{Runner, eventually, required_pipeline, sync_main};
use crate::common::*;
use crate::pulls::review;
use crate::upstream::{
    GH, branch_on_github, commit_on_github, followed, followed_with, publish, refresh,
    with_aiko_account,
};

const OTHER: &str = "acme/other";

/// Changes `acme/demo`'s settings (at its current revision).
async fn settings(w: &World, patch: Value) -> Value {
    let repo = w.server.ok(&w.repo_path(), &w.owner).await;
    let mut body = patch;
    body["revision"] = repo["revision"].clone();
    let (st, v) = w.server.patch(&w.repo_path(), &w.owner, body).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    v
}

async fn pull(w: &World, n: u64) -> Value {
    w.server
        .ok(&format!("{}/pulls/{n}", w.repo_path()), &w.owner)
        .await
}

async fn merged(w: &World, n: u64) {
    eventually(&format!("!{n} merged"), || async {
        pull(w, n).await["merged"] == true
    })
    .await;
}

fn number(p: &Value) -> u64 {
    p["number"].as_u64().unwrap()
}

/// Another repository of the workspace and its clone.
struct Other {
    path: &'static str,
    dir: PathBuf,
}

/// The repository `path` with a `main` of its own, needing no approval and
/// landing by itself when `auto_land`.
async fn other_repo(w: &World, path: &'static str, auto_land: bool) -> Other {
    let s = &w.server;
    let (st, v) = s.post("/repos", &w.owner, json!({"path": path})).await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    let (st, v) = s
        .patch(
            &format!("/repos/{}", encode(path)),
            &w.owner,
            json!({"revision": 1, "required_approvals": 0, "auto_land": auto_land}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let dir = w.dir.path().join(path.replace('/', "-"));
    std::fs::create_dir_all(&dir).unwrap();
    git_ok(&dir, &["init", "-q", "-b", "main"]);
    std::fs::write(dir.join("README.md"), "other\n").unwrap();
    git_ok(&dir, &["add", "README.md"]);
    git_ok(&dir, &["commit", "-qm", "initial"]);
    // The first push of a protected branch is the owner's.
    let remote = s.remote(path);
    git_as_ok(
        &dir,
        "alice",
        &w.owner_git,
        &["push", "-q", &remote, "HEAD:refs/heads/main"],
    );
    Other { path, dir }
}

/// Pushes the clone's `HEAD` to `branch` of the repository, at the service's
/// current address.
fn push(w: &World, other: &Other, branch: &str) {
    let to = format!("HEAD:refs/heads/{branch}");
    let remote = w.server.remote(other.path);
    git_as_ok(&other.dir, "aiko", &w.aiko, &["push", "-q", &remote, &to]);
}

/// Commits a file on the clone's `HEAD`, pushes it as `branch`, and opens a
/// pull request of it.
async fn open_in(w: &World, other: &Other, branch: &str) -> Value {
    std::fs::write(other.dir.join(format!("{branch}.txt")), branch).unwrap();
    git_ok(&other.dir, &["add", "."]);
    git_ok(&other.dir, &["commit", "-qm", branch]);
    push(w, other, branch);
    let (st, v) = w
        .server
        .post(
            &format!("/repos/{}/pulls", encode(other.path)),
            &w.aiko,
            json!({"head": branch, "title": branch}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    v["pull"].clone()
}

async fn other_pull(w: &World, other: &Other, n: u64) -> Value {
    let at = format!("/repos/{}/pulls/{n}", encode(other.path));
    w.server.ok(&at, &w.owner).await
}

/// Returns once everything that changed before was swept: a pull request
/// opened in `other` (landing by itself) lands, and one task sweeps the
/// changes in the order they came.
async fn swept(w: &World, other: &Other) {
    let k = git_ok(&other.dir, &["rev-list", "--count", "HEAD"]);
    let n = number(&open_in(w, other, &format!("s{k}")).await);
    eventually("the sweep", || async {
        other_pull(w, other, n).await["merged"] == true
    })
    .await;
}

/// Turns `auto_land` of `path` on in the database of the stopped service.
fn auto_land_on(w: &World, path: &str) {
    edit_records(&w.server.data.join("branvil.redb"), "repos", |r| {
        if r["path"] == path {
            r["auto_land"] = json!(true);
        }
    });
}

/// A Slack-like Incoming Webhook: keeps what it receives (on arrival) and,
/// once let through, answers with `answers` in turn, then 200.
struct Hook {
    received: Arc<Mutex<Vec<(u16, Value)>>>,
    answers: Arc<Mutex<VecDeque<u16>>>,
    gate: Arc<tokio::sync::Semaphore>,
}

type HookState = (
    Arc<Mutex<Vec<(u16, Value)>>>,
    Arc<Mutex<VecDeque<u16>>>,
    Arc<tokio::sync::Semaphore>,
);

async fn hook_receive(
    State((received, answers, gate)): State<HookState>,
    axum::Json(body): axum::Json<Value>,
) -> Status {
    let status = answers.lock().unwrap().pop_front().unwrap_or(200);
    received.lock().unwrap().push((status, body));
    gate.acquire().await.unwrap().forget();
    Status::from_u16(status).unwrap()
}

impl Hook {
    /// The service's webhook, answering at once.
    async fn start(w: &World, answers: &[u16]) -> Hook {
        let hook = Hook::held(w, answers).await;
        hook.release();
        hook
    }

    /// The service's webhook, answering nothing until `release`.
    async fn held(w: &World, answers: &[u16]) -> Hook {
        let received = Arc::new(Mutex::new(Vec::new()));
        let gate = Arc::new(tokio::sync::Semaphore::new(0));
        let answers = Arc::new(Mutex::new(answers.iter().copied().collect()));
        let state: HookState = (received.clone(), answers.clone(), gate.clone());
        let app = axum::Router::new()
            .route("/services/T0/hook-9f3c", post(hook_receive))
            .with_state(state);
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!(
            "http://{}/services/T0/hook-9f3c",
            listener.local_addr().unwrap()
        );
        tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        let (st, v) = w
            .server
            .put("/admin/webhook", &w.owner, json!({"url": url}))
            .await;
        assert_eq!(st, StatusCode::OK, "{v}");
        Hook {
            received,
            answers,
            gate,
        }
    }

    fn release(&self) {
        self.gate.add_permits(1 << 20);
    }

    fn received(&self) -> Vec<(u16, Value)> {
        self.received.lock().unwrap().clone()
    }
}

#[tokio::test]
async fn main_failure_notifies_creation_once_and_recovery_sends_nothing() {
    let mut w = World::new().await;
    let hook = Hook::start(&w, &[]).await;
    let runner = Runner::new(&w, "runner1").await;
    crate::ci::land(
        &w,
        "setup",
        &[(".guildbotics-ci.toml", &required_pipeline(&["test"]))],
        None,
    )
    .await;
    let barrier = other_repo(&w, OTHER, true).await;
    let alternate = Runner::new(&w, "runner2").await;
    let mut last = Value::Null;
    for (n, runner) in [&runner, &alternate]
        .into_iter()
        .cycle()
        .take(4)
        .enumerate()
    {
        let c = runner.next_claim().await;
        assert_eq!(runner.finish(&c, "failure").await.0, 200);
        last = c;
        if n == 3 {
            break;
        }
        swept(&w, &barrier).await;
        assert!(
            hook.received().is_empty(),
            "automatic retry defers final failure notice"
        );
    }
    eventually("repair ticket notice", || async {
        hook.received().len() == 1
    })
    .await;
    let text = hook.received()[0].1["text"].as_str().unwrap().to_string();
    for part in [
        "Main verification failed: acme/demo main",
        "(test)",
        "Range:",
        "pull request(s): !",
        "/workspaces/acme/repos/demo/tickets/",
        "assigned to",
    ] {
        assert!(text.contains(part), "{text}");
    }
    let state = w
        .server
        .ok(&format!("{}/verification", w.repo_path()), &w.owner)
        .await;
    let verified = state["latest_verified"]["sha"].as_str().unwrap();
    let failed = last["sha"].as_str().unwrap();
    assert!(
        text.contains(&format!("Range: {}..{}", &verified[..7], &failed[..7])),
        "{text}"
    );
    swept(&w, &barrier).await;
    w.restart(&[]);
    swept(&w, &barrier).await;
    assert_eq!(hook.received().len(), 1);
    // A failed retry while the ticket is open must not create another notice.
    let runner = Runner::new(&w, "runner3").await;
    let alternate = Runner::new(&w, "runner4").await;
    let retry_url = format!(
        "{}/jobs/{}/retry",
        w.repo_path(),
        last["attempt_id"].as_str().unwrap()
    );
    assert_eq!(w.server.post(&retry_url, &w.owner, json!({})).await.0, 200);
    let retry = runner.next_claim().await;
    assert_eq!(runner.finish(&retry, "failure").await.0, 200);
    let recovery = alternate.next_claim().await;
    assert_eq!(alternate.finish(&recovery, "success").await.0, 200);
    eventually("main recovered", || async {
        w.server
            .ok(&format!("{}/verification", w.repo_path()), &w.owner)
            .await["state"]
            == "verified"
    })
    .await;
    swept(&w, &barrier).await;
    assert_eq!(hook.received().len(), 1);
}

#[tokio::test]
async fn a_pull_request_merges_itself_once_approved_and_its_required_check_succeeded() {
    let w = World::new().await;
    let runner = Runner::new(&w, "runner1").await;
    crate::ci::land(
        &w,
        "setup",
        &[(".guildbotics-ci.toml", &required_pipeline(&["test"]))],
        Some(&runner),
    )
    .await;
    settings(&w, json!({"auto_land": true, "required_approvals": 1})).await;

    // The approval first, then the check.
    let head = w.push_change("one", "one.txt", "1\n");
    let n = number(&w.open_pull("one", json!([])).await);
    let at = format!("{}/pulls/{n}", w.repo_path());
    assert_eq!(review(&w, &at, &w.ken, "approve", &head).await, 201);
    // `test` has not run, so nothing can land.
    assert_eq!(pull(&w, n).await["state"], "open");
    assert!(runner.drain("success").await >= 1);
    merged(&w, n).await;
    assert_eq!(pull(&w, n).await["merge_sha"], head.as_str());

    // The check first, then the approval.
    sync_main(&w);
    let head = w.push_change("two", "two.txt", "2\n");
    let n = number(&w.open_pull("two", json!([])).await);
    let at = format!("{}/pulls/{n}", w.repo_path());
    assert!(runner.drain("success").await >= 1);
    // 0 of 1 approvals, so nothing can land.
    assert_eq!(pull(&w, n).await["state"], "open");
    assert_eq!(review(&w, &at, &w.ken, "approve", &head).await, 201);
    merged(&w, n).await;
}

#[tokio::test]
async fn a_draft_lands_only_once_it_is_marked_ready() {
    let w = World::new().await;
    let other = other_repo(&w, OTHER, true).await;
    settings(&w, json!({"auto_land": true})).await;
    w.push_change("draft", "d.txt", "d\n");
    let (st, v) = w
        .server
        .post(
            &format!("{}/pulls", w.repo_path()),
            &w.aiko,
            json!({"head": "draft", "title": "Draft", "draft": true}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    let n = number(&v["pull"]);
    swept(&w, &other).await;
    assert_eq!(pull(&w, n).await["state"], "open");
    let (st, v) = w
        .server
        .patch(
            &format!("{}/pulls/{n}", w.repo_path()),
            &w.owner,
            json!({"draft": false}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    merged(&w, n).await;
}

#[tokio::test]
async fn only_the_owner_turns_landing_on_and_it_lands_what_waits_even_at_start() {
    let mut w = World::new().await;
    let other = other_repo(&w, OTHER, true).await;
    // Off: a pull request that can land stays.
    let n = {
        w.push_change("one", "one.txt", "1\n");
        number(&w.open_pull("one", json!([])).await)
    };
    swept(&w, &other).await;
    assert_eq!(pull(&w, n).await["state"], "open");
    let repo = w.server.ok(&w.repo_path(), &w.owner).await;
    let (st, _) = w
        .server
        .patch(
            &w.repo_path(),
            &w.aiko,
            json!({"revision": repo["revision"], "auto_land": true}),
        )
        .await;
    assert_eq!(st, StatusCode::FORBIDDEN);
    // On: it lands.
    assert_eq!(
        settings(&w, json!({"auto_land": true})).await["auto_land"],
        true
    );
    merged(&w, n).await;

    // A pull request that can land while the service is down lands at start.
    settings(&w, json!({"auto_land": false})).await;
    sync_main(&w);
    w.push_change("two", "two.txt", "2\n");
    let n = number(&w.open_pull("two", json!([])).await);
    w.server.stop();
    auto_land_on(&w, REPO);
    w.restart(&[]);
    merged(&w, n).await;
}

#[tokio::test]
async fn a_head_behind_its_base_lands_through_a_gate_without_changing_its_head() {
    let w = World::new().await;
    settings(&w, json!({"auto_land": true})).await;
    let head = w.push_change("b", "b.txt", "b\n");
    git_ok(&w.work, &["checkout", "-q", "main"]);
    let base = w.push_change("a", "a.txt", "a\n");
    merged(&w, number(&w.open_pull("a", json!([])).await)).await;
    let n = number(&w.open_pull("b", json!([])).await);
    merged(&w, n).await;
    let p = pull(&w, n).await;
    assert_eq!(p["head_sha"], head);
    assert_ne!(p["merge_sha"], head);
    assert_ne!(p["landing"]["gate"], p["merge_sha"]);
    git_as_ok(&w.work, "alice", &w.owner_git, &["fetch", "-q", "origin"]);
    assert_eq!(
        git_ok(&w.work, &["rev-parse", "origin/main^1"]).trim(),
        base
    );
    assert_eq!(
        git_ok(&w.work, &["rev-parse", "origin/main^2"]).trim(),
        head
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn publication_waits_for_public_text_without_hub_links() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let other = other_repo(&w, OTHER, true).await;
    settings(&w, json!({"auto_land": true})).await;
    w.push_change("public-text", "feature.txt", "feature\n");
    let (status, result) = w
        .server
        .post(
            &format!("{}/pulls", w.repo_path()),
            &w.aiko,
            json!({"head": "public-text", "title": "Internal review"}),
        )
        .await;
    assert_eq!(status, StatusCode::CREATED, "{result}");
    let n = number(&result["pull"]);
    let path = format!("{}/pulls/{n}", w.repo_path());
    let cases = [
        (None, "public_text_missing"),
        (
            Some(json!({
                "title": "Public title",
                "body": "![Screenshot](/api/v1/repos/acme%2Fdemo/attachments/01)"
            })),
            "public_text_hub_links",
        ),
        (
            Some(json!({
                "title": format!("See {}/workspaces/acme/repos/demo/pulls/99", w.server.url),
                "body": "Summary"
            })),
            "public_text_hub_links",
        ),
    ];
    for (text, blocker) in cases {
        if let Some(text) = text {
            let (status, result) = w
                .server
                .patch(&path, &w.aiko, json!({"public_text": text}))
                .await;
            assert_eq!(status, StatusCode::OK, "{result}");
        }
        swept(&w, &other).await;
        let p = pull(&w, n).await;
        assert_eq!(p["landing"]["next"], "conditions");
        assert!(
            p["landing"]["blockers"]
                .as_array()
                .unwrap()
                .iter()
                .any(|b| b["code"] == blocker),
            "{p}"
        );
        let (status, refusal) = publish(&w, n).await;
        assert_eq!(status, StatusCode::CONFLICT, "{refusal}");
        assert!(
            refusal["error"]["message"]
                .as_str()
                .unwrap()
                .contains(blocker),
            "{refusal}"
        );
        assert!(gh.pulls(GH).is_empty());
        assert_eq!(gh.tip(GH, "public-text"), None);
    }
    let (status, updated) = w
        .server
        .patch(
            &path,
            &w.aiko,
            json!({
                "public_text": {"title": "Public title", "body": "Adds the requested feature."}
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{updated}");
    eventually("published after saving public text", || async {
        pull(&w, n).await["upstream"]["number"].is_u64()
    })
    .await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_pull_request_publishes_itself_as_its_author_and_the_webhook_is_told_once() {
    let (w, gh) = followed().await;
    let hook = Hook::start(&w, &[]).await;
    let other = other_repo(&w, OTHER, true).await;
    settings(&w, json!({"auto_land": true})).await;
    let head = w.push_change("feat", "f.txt", "one\n");
    let n = number(&w.open_pull("feat", json!([])).await);
    // Its author has no GitHub account yet; once it has, it is published.
    swept(&w, &other).await;
    assert!(pull(&w, n).await["upstream"].is_null());
    with_aiko_account(&w).await;
    eventually("the publish", || async {
        pull(&w, n).await["upstream"]["number"].is_u64()
    })
    .await;
    let p = pull(&w, n).await;
    let x = &p["upstream"];
    assert_eq!((&x["auto"], &x["account"]), (&json!(true), &json!("aiko")));
    let there = gh.pull(x["number"].as_u64().unwrap());
    assert_eq!(there.author, "aiko-bot");
    assert_eq!(gh.tip(GH, "feat").as_deref(), Some(head.as_str()));
    eventually("the notice", || async {
        pull(&w, n).await["landing"]["notified_at"].is_string()
    })
    .await;
    let received = hook.received();
    assert_eq!(received.len(), 1, "{received:?}");
    let text = received[0].1["text"].as_str().unwrap();
    for part in [
        p["url"].as_str().unwrap(),
        x["url"].as_str().unwrap(),
        "PR feat",
    ] {
        assert!(text.contains(part), "{text}");
    }

    // A new head is sent immediately and its next gate pass is notified again.
    let next = w.push_change("feat", "f.txt", "two\n");
    eventually("the new head was pushed", || async {
        pull(&w, n).await["upstream"]["pushed"] == next
    })
    .await;
    refresh(&w).await;
    swept(&w, &other).await;
    eventually("the new gate notice", || async {
        hook.received().len() == 2
    })
    .await;
    assert_eq!(pull(&w, n).await["state"], "open", "people merge it there");
}

/// Polls the host, sweeps, and checks that pull request `n` still waits for
/// its checks there, untold.
async fn waits_for_host_checks(w: &World, other: &Other, n: u64, what: &str) {
    refresh(w).await;
    swept(w, other).await;
    let p = pull(w, n).await;
    assert_eq!(p["landing"]["blockers"], json!([]), "{what}: {p}");
    assert_eq!(p["landing"]["next"], "host_checks", "{what}: {p}");
    assert!(p["landing"]["notified_at"].is_null(), "{what}: {p}");
}

/// The names of pull request `n`'s checks.
async fn check_names(w: &World, n: u64) -> Vec<Value> {
    let checks = w
        .server
        .ok(&format!("{}/pulls/{n}/checks", w.repo_path()), &w.aiko)
        .await;
    checks["checks"]
        .as_array()
        .unwrap()
        .iter()
        .map(|c| c["name"].clone())
        .collect()
}

/// Ends the time the host was given to register checks, as if it passed
/// (the service is restarted to change its record).
fn registration_over(w: &mut World) {
    w.server.stop();
    edit_records(&w.server.data.join("branvil.redb"), "pulls", |p| {
        if p["upstream"]["checks_registered_by"].is_string() {
            p["upstream"]["checks_registered_by"] = json!("2000-01-01T00:00:00.000Z");
        }
    });
    w.restart(&[]);
}

fn set_registration_window(data: &std::path::Path, seconds: i64) {
    let path = data.join("config.toml");
    let mut config: toml::Table = std::fs::read_to_string(&path).unwrap().parse().unwrap();
    config["upstream"].as_table_mut().unwrap().insert(
        "checks_registration_secs".into(),
        toml::Value::Integer(seconds),
    );
    std::fs::write(path, toml::to_string(&config).unwrap()).unwrap();
}

#[tokio::test(flavor = "multi_thread")]
async fn the_registration_deadline_refreshes_check_display_without_allowing_a_merge() {
    let (w, gh) = followed_with(|data| set_registration_window(data, 5)).await;
    let hook = Hook::start(&w, &[]).await;
    with_aiko_account(&w).await;
    settings(&w, json!({"auto_land": true})).await;
    let head = w.push_change("feat", "f.txt", "one");
    gh.merge_state(&head, Some("blocked"));
    let n = number(&w.open_pull("feat", json!([])).await);
    eventually("the head's publish", || async {
        let p = pull(&w, n).await;
        p["upstream"]["pushed"] == head && p["upstream"]["number"].is_u64()
    })
    .await;
    assert!(check_names(&w, n).await.contains(&json!("github")));
    tokio::time::timeout(std::time::Duration::from_secs(10), async {
        eventually("the registration row disappears", || async {
            !check_names(&w, n).await.contains(&json!("github"))
        })
        .await;
    })
    .await
    .expect("the deadline must not wait for the regular poll");
    assert_eq!(pull(&w, n).await["landing"]["next"], "host_checks");
    assert!(hook.received().is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn the_webhook_waits_for_github_to_confirm_the_current_head_can_merge() {
    let (mut w, gh) = followed_with(|data| set_registration_window(data, 3600)).await;
    let hook = Hook::start(&w, &[]).await;
    let other = other_repo(&w, OTHER, true).await;
    with_aiko_account(&w).await;
    settings(&w, json!({"auto_land": true})).await;
    let head = w.push_change("feat", "f.txt", "one\n");
    gh.merge_state(&head, Some("blocked"));
    // A check of the push is there before the pull request's own checks; an
    // app that never reports leaves a suite without any.
    gh.check(&head, 70, "push-fast", "success", "ok\n");
    gh.suite(&head, 1, "completed", 1);
    gh.suite(&head, 9, "queued", 0);
    let n = number(&w.open_pull("feat", json!([])).await);
    eventually("the publish", || async {
        pull(&w, n).await["upstream"]["number"].is_u64()
    })
    .await;
    waits_for_host_checks(&w, &other, n, "more may be registered").await;
    assert_eq!(
        check_names(&w, n).await,
        [json!("github/push-fast"), json!("github")]
    );
    // The pull request's checks: one job runs, another waits for it.
    gh.running(&head, 71, "pr-slow");
    gh.suite(&head, 2, "in_progress", 1);
    waits_for_host_checks(&w, &other, n, "running").await;
    registration_over(&mut w);
    // A failed read of the PR cannot decide whether it can merge.
    gh.set(|st| st.refuse_pull_read = true);
    waits_for_host_checks(&w, &other, n, "a failed read").await;
    assert!(pull(&w, n).await["upstream"]["error"].is_string());
    gh.set(|st| st.refuse_pull_read = false);
    gh.check(&head, 71, "pr-slow", "success", "ok\n");
    waits_for_host_checks(&w, &other, n, "a job still to start").await;
    assert!(hook.received().is_empty());
    gh.check(&head, 72, "pr-after", "success", "ok\n");
    gh.suite(&head, 2, "completed", 2);
    // A workflow waits in its concurrency group: no job, no check run yet.
    gh.workflow_run(&head, 3, "pending", None);
    gh.suite(&head, 3, "queued", 0);
    waits_for_host_checks(&w, &other, n, "a workflow still to start").await;
    gh.workflow_run(&head, 3, "in_progress", None);
    gh.suite(&head, 3, "in_progress", 1);
    gh.running(&head, 74, "waited");
    waits_for_host_checks(&w, &other, n, "the workflow started").await;
    assert!(hook.received().is_empty());
    gh.check(&head, 74, "waited", "success", "ok\n");
    gh.suite(&head, 3, "completed", 1);
    gh.workflow_run(&head, 3, "completed", Some("success"));
    waits_for_host_checks(&w, &other, n, "a required check still has not reported").await;
    gh.merge_state(&head, None);
    waits_for_host_checks(&w, &other, n, "mergeability is not yet known").await;
    gh.check(&head, 75, "required", "failure", "failed");
    gh.merge_state(&head, Some("blocked"));
    refresh(&w).await;
    swept(&w, &other).await;
    let p = pull(&w, n).await;
    assert_eq!(p["landing"]["next"], "conditions", "{p}");
    assert!(p["landing"]["notified_at"].is_null(), "{p}");
    assert!(hook.received().is_empty());
    // A failed required check can leave a Branvil notice for the author to answer.
    eventually("the failure is reported", || async {
        pull(&w, n).await["landing"]["blockers"]
            .as_array()
            .unwrap()
            .iter()
            .any(|reason| reason["code"] == "unanswered")
    })
    .await;
    w.acknowledge(n).await;
    gh.check(&head, 76, "required", "success", "ok");
    gh.merge_state(&head, Some("clean"));
    refresh(&w).await;
    eventually("the notice", || async {
        pull(&w, n).await["landing"]["notified_at"].is_string()
    })
    .await;
    let received = hook.received();
    assert_eq!(received.len(), 1, "{received:?}");
    let text = received[0].1["text"].as_str().unwrap();
    assert!(text.contains("is ready to merge on GitHub"), "{text}");
    let p = pull(&w, n).await;
    assert!(text.contains(p["url"].as_str().unwrap()), "{text}");
    assert!(
        text.contains(p["upstream"]["url"].as_str().unwrap()),
        "{text}"
    );
    assert_eq!(p["landing"]["next"], "owner_merge_host");
    assert!(!check_names(&w, n).await.contains(&json!("github")));

    // A failed read must revoke an earlier successful verdict for this head.
    gh.set(|st| st.refuse_pull_read = true);
    refresh(&w).await;
    assert_eq!(pull(&w, n).await["landing"]["next"], "host_checks");
    gh.set(|st| st.refuse_pull_read = false);

    // An edit sent to the host runs the host's checks of edits.
    gh.merge_state(&head, None);
    let p = pull(&w, n).await;
    let (st, v) = w
        .server
        .patch(
            &format!("{}/pulls/{n}", w.repo_path()),
            &w.aiko,
            json!({
                "public_text": {"title": "PR feat, edited", "body": p["public_text"]["body"]},
                "revision": p["revision"],
            }),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    refresh(&w).await;
    let p = pull(&w, n).await;
    assert_eq!(p["landing"]["next"], "host_checks", "{p}");
    assert_eq!(
        gh.pull(p["upstream"]["number"].as_u64().unwrap()).title,
        "PR feat, edited"
    );

    // A successful response for the old head cannot admit the newly pushed head.
    gh.merge_state(&head, Some("clean"));
    gh.set(|st| st.pulls[0].reported_head = Some(head.clone()));
    let next = w.push_change("feat", "f.txt", "two\n");
    waits_for_host_checks(&w, &other, n, "new head").await;
    assert_eq!(pull(&w, n).await["upstream"]["pushed"], next);
    registration_over(&mut w);
    waits_for_host_checks(&w, &other, n, "only the previous head can merge").await;
    assert_eq!(hook.received().len(), 1);
    gh.merge_state(&next, Some("blocked"));
    gh.set(|st| st.pulls[0].reported_head = None);
    waits_for_host_checks(&w, &other, n, "the new head's check has not reported").await;
    gh.check(&next, 73, "required", "success", "ok\n");
    gh.check(&next, 77, "optional", "failure", "failed");
    gh.merge_state(&next, Some("clean"));
    refresh(&w).await;
    eventually("the new head's notice", || async {
        hook.received().len() == 2
    })
    .await;
}

#[tokio::test(flavor = "multi_thread")]
async fn an_automatic_publish_the_host_refuses_is_left_to_the_owner() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let other = other_repo(&w, OTHER, true).await;
    // GitHub has a branch feat that Branvil did not push.
    let main = gh.tip(GH, "main").unwrap();
    w.push_change("feat", "f.txt", "one\n");
    let theirs = commit_on_github(&gh, "main", "someone's work");
    branch_on_github(&gh, "feat", &theirs);
    branch_on_github(&gh, "main", &main);
    settings(&w, json!({"auto_land": true})).await;
    let n = number(&w.open_pull("feat", json!([])).await);
    eventually("the refusal", || async {
        pull(&w, n).await["upstream"]["stopped"].is_string()
    })
    .await;
    assert_eq!(pull(&w, n).await["upstream"]["auto"], true);
    assert_eq!(gh.tip(GH, "feat").as_deref(), Some(theirs.as_str()));
    assert!(gh.pulls(GH).is_empty());

    // Nothing automatic replaces it, whatever comes later.
    let ours = w.push_change("feat", "f.txt", "two\n");
    refresh(&w).await;
    swept(&w, &other).await;
    assert!(pull(&w, n).await["upstream"]["stopped"].is_string());
    assert_eq!(gh.tip(GH, "feat").as_deref(), Some(theirs.as_str()));
    assert!(gh.pulls(GH).is_empty());

    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["upstream"]["auto"], false);
    assert_eq!(gh.tip(GH, "feat").as_deref(), Some(ours.as_str()));
    assert_eq!(gh.pulls(GH).len(), 1);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_failed_notice_is_sent_again_and_a_manual_publish_tells_nobody() {
    let (w, _gh) = followed().await;
    with_aiko_account(&w).await;
    let hook = Hook::start(&w, &[500; 64]).await;
    let other = other_repo(&w, OTHER, true).await;
    settings(&w, json!({"auto_land": true})).await;
    w.push_change("feat", "f.txt", "one\n");
    let n = number(&w.open_pull("feat", json!([])).await);
    eventually("the failure", || async {
        w.server.ok("/admin/webhook", &w.owner).await["problem"].is_string()
    })
    .await;
    let problem = w.server.ok("/admin/webhook", &w.owner).await["problem"].clone();
    assert!(problem.as_str().unwrap().contains("500"), "{problem}");
    assert!(!problem.to_string().contains("hook-9f3c"), "{problem}");
    assert!(pull(&w, n).await["landing"]["notified_at"].is_null());
    hook.answers.lock().unwrap().clear();
    // The next change of the repository (a notice, which awaits no answer)
    // sends it again.
    let (st, _) = w
        .server
        .post(
            &format!("{}/pulls/{n}/comments", w.repo_path()),
            &w.ken,
            json!({"body": "looks good", "meta": {"kind": "notice"}}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED);
    eventually("the notice", || async {
        pull(&w, n).await["landing"]["notified_at"].is_string()
    })
    .await;
    assert!(w.server.ok("/admin/webhook", &w.owner).await["problem"].is_null());
    let received = hook.received();
    assert_eq!(received.last().unwrap().0, 200);
    assert!(received[..received.len() - 1].iter().all(|r| r.0 == 500));
    assert!(received.iter().all(|r| r.1 == received[0].1));
    let sent = received.len();

    // The owner's publish tells nobody. Release the current queue leader first.
    let (st, v) = w
        .server
        .post(
            &format!("{}/pulls/{n}/close", w.repo_path()),
            &w.owner,
            json!({}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    settings(&w, json!({"auto_land": false})).await;
    git_ok(&w.work, &["checkout", "-q", "main"]);
    w.push_change("two", "two.txt", "2\n");
    let m = number(&w.open_pull("two", json!([])).await);
    let (st, v) = publish(&w, m).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["upstream"]["auto"], false);
    swept(&w, &other).await;
    assert_eq!(hook.received().len(), sent);
    assert!(pull(&w, m).await["landing"]["notified_at"].is_null());
}

#[tokio::test]
async fn the_webhook_url_is_a_secret_shown_only_by_its_host() {
    let w = World::new().await;
    let s = &w.server;
    let unset = json!({"set": false, "host": null, "problem": null});
    assert_eq!(s.ok("/admin/webhook", &w.owner).await, unset);
    let secret = "hook-2b8d";
    let url = format!("https://hooks.example.test/services/T0/{secret}");
    let (st, _) = s.get("/admin/webhook", &w.aiko).await;
    assert_eq!(st, StatusCode::FORBIDDEN);
    let (st, _) = s.put("/admin/webhook", &w.aiko, json!({"url": url})).await;
    assert_eq!(st, StatusCode::FORBIDDEN);
    let (st, _) = s.delete("/admin/webhook", &w.aiko).await;
    assert_eq!(st, StatusCode::FORBIDDEN);
    for bad in ["ftp://hooks.example.test/x", "not a url"] {
        let (st, v) = s.put("/admin/webhook", &w.owner, json!({"url": bad})).await;
        assert_eq!(st, StatusCode::BAD_REQUEST, "{v}");
        assert!(!v.to_string().contains(bad), "{v}");
    }
    let set = json!({"set": true, "host": "hooks.example.test", "problem": null});
    let (st, v) = s.put("/admin/webhook", &w.owner, json!({"url": url})).await;
    assert_eq!((st, &v), (StatusCode::OK, &set));
    assert_eq!(s.ok("/admin/webhook", &w.owner).await, set);
    // Kept sealed in the vault, never in the data directory.
    assert_eq!(s.kept(|n| n.webhook()).as_deref(), Some(url.as_str()));
    assert!(!s.data_shows(secret));
    assert!(!s.data.join("secrets").exists());
    let (st, v) = s.delete("/admin/webhook", &w.owner).await;
    assert_eq!((st, &v), (StatusCode::OK, &unset));
    assert_eq!(s.kept(|n| n.webhook()), None);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_webhook_set_later_is_told_when_automatic_landing_is_enabled() {
    let (w, _gh) = followed().await;
    with_aiko_account(&w).await;
    settings(&w, json!({"auto_land": true})).await;
    w.push_change("feat", "f.txt", "one\n");
    let n = number(&w.open_pull("feat", json!([])).await);
    eventually("the publish", || async {
        pull(&w, n).await["upstream"]["number"].is_u64()
    })
    .await;
    // The webhook can be configured after the automatic publication.
    let hook = Hook::start(&w, &[]).await;
    let (st, _) = w
        .server
        .post(
            &format!("{}/pulls/{n}/comments", w.repo_path()),
            &w.ken,
            json!({"body": "waiting for GitHub", "meta": {"kind": "notice"}}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED);
    eventually("the notice", || async {
        pull(&w, n).await["landing"]["notified_at"].is_string()
    })
    .await;
    assert_eq!(hook.received().len(), 1);
}

/// A repository landing automatically whose notice about its automatic
/// publication to octo/demo is being sent: the webhook holds its answer.
async fn a_notice_being_sent() -> (World, crate::common::github::FakeGitHub, Hook) {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    gh.repository("octo/other", &w.work);
    settings(&w, json!({"auto_land": true})).await;
    let hook = Hook::held(&w, &[]).await;
    w.push_change("feat", "f.txt", "one\n");
    number(&w.open_pull("feat", json!([])).await);
    eventually("the notice", || async { hook.received().len() == 1 }).await;
    (w, gh, hook)
}

/// The owner's `change` of what the notice was decided under waits until it
/// is sent: no notice is about settings the owner has since changed.
async fn waits_for_the_notice(hook: &Hook, change: impl std::future::Future<Output = ()>) {
    tokio::pin!(change);
    assert!(
        tokio::time::timeout(std::time::Duration::from_millis(500), &mut change)
            .await
            .is_err(),
        "the change went through while a notice decided before it was being sent"
    );
    hook.release();
    change.await;
    assert_eq!(hook.received().len(), 1, "{:?}", hook.received());
}

#[tokio::test(flavor = "multi_thread")]
async fn changing_the_upstream_waits_for_a_notice_being_sent_about_the_old_one() {
    let (w, _gh, hook) = a_notice_being_sent().await;
    let path = format!("{}/upstream", w.repo_path());
    waits_for_the_notice(&hook, async {
        let (st, result) = w
            .server
            .put(
                &path,
                &w.owner,
                json!({"provider":"github","repository":"octo/other"}),
            )
            .await;
        assert_eq!(st, StatusCode::OK, "{result}");
    })
    .await;
}

#[tokio::test(flavor = "multi_thread")]
async fn turning_automatic_landing_off_waits_for_a_notice_being_sent() {
    let (w, _gh, hook) = a_notice_being_sent().await;
    waits_for_the_notice(&hook, async {
        settings(&w, json!({"auto_land": false})).await;
    })
    .await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_changed_upstream_never_notifies_the_old_publication_or_republishes_automatically() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    gh.repository("octo/other", &w.work);
    let other = other_repo(&w, OTHER, true).await;
    settings(&w, json!({"auto_land": true})).await;
    w.push_change("feat", "f.txt", "one\n");
    let n = number(&w.open_pull("feat", json!([])).await);
    eventually("the automatic publish without a webhook", || async {
        pull(&w, n).await["upstream"]["number"].is_u64()
    })
    .await;
    let original = pull(&w, n).await;
    assert_eq!(original["upstream"]["auto"], true);
    assert!(original["landing"]["notified_at"].is_null());

    let (st, result) = w
        .server
        .put(
            &format!("{}/upstream", w.repo_path()),
            &w.owner,
            json!({"provider":"github","repository":"octo/other"}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{result}");
    let hook = Hook::start(&w, &[]).await;
    let (st, result) = w
        .server
        .post(
            &format!("{}/pulls/{n}/comments", w.repo_path()),
            &w.ken,
            json!({"body":"The owner will publish to the new destination.", "meta": {"kind": "notice"}}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{result}");
    swept(&w, &other).await;
    let retained = pull(&w, n).await;
    assert_eq!(retained["landing"]["blockers"], json!([]));
    assert_eq!(retained["landing"]["next"], "owner_publish");
    assert_eq!(retained["upstream"]["repository"], GH);
    assert!(hook.received().is_empty(), "{:?}", hook.received());
    assert!(retained["landing"]["notified_at"].is_null());
    assert!(gh.pulls("octo/other").is_empty());
    assert!(gh.tip("octo/other", "feat").is_none());

    // A manual publication to the new destination sends no automatic notice.
    let (st, published) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{published}");
    assert_eq!(published["upstream"]["auto"], false);
    swept(&w, &other).await;
    assert!(hook.received().is_empty());
    assert_eq!(gh.pulls("octo/other").len(), 1);
}

/// A service started again (now) whose `acme/demo` has a pull request
/// Branvil published by itself while no webhook was set, and whose
/// `acme/other` has a pull request that can land, landing by itself from this
/// start; the webhook holds every answer. The start sweeps `acme/demo`
/// (created first), then `acme/other`. Returns that pull request's number.
async fn notices_before_a_landing(timeout_secs: u64) -> (World, Hook, Other, u64) {
    let (mut w, _gh) = followed_with(|data| {
        use std::io::Write;
        let mut file = std::fs::OpenOptions::new()
            .append(true)
            .open(data.join("config.toml"))
            .unwrap();
        writeln!(file, "\n[limits]\nwebhook_timeout_secs = {timeout_secs}").unwrap();
    })
    .await;
    with_aiko_account(&w).await;
    settings(&w, json!({"auto_land": true})).await;
    for branch in ["one"] {
        git_ok(&w.work, &["checkout", "-q", "main"]);
        w.push_change(branch, &format!("{branch}.txt"), "x\n");
        let n = number(&w.open_pull(branch, json!([])).await);
        eventually("the publish", || async {
            pull(&w, n).await["upstream"]["number"].is_u64()
        })
        .await;
    }
    let other = other_repo(&w, OTHER, false).await;
    let fix = number(&open_in(&w, &other, "fix").await);
    let hook = Hook::held(&w, &[]).await;
    w.server.stop();
    auto_land_on(&w, OTHER);
    w.restart(&[]);
    (w, hook, other, fix)
}

#[tokio::test(flavor = "multi_thread")]
async fn a_repository_switched_off_while_a_sweep_walks_lands_nothing() {
    let (w, hook, other, fix) = notices_before_a_landing(10).await;
    // The sweep waits at acme/demo's first notice; acme/other is switched off.
    eventually("the notice", || async { hook.received().len() == 1 }).await;
    let at = format!("/repos/{}", encode(OTHER));
    let repo = w.server.ok(&at, &w.owner).await;
    let (st, v) = w
        .server
        .patch(
            &at,
            &w.owner,
            json!({"revision": repo["revision"], "auto_land": false}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    hook.release();
    let sentinel = other_repo(&w, "acme/zzz", true).await;
    swept(&w, &sentinel).await;
    assert_eq!(other_pull(&w, &other, fix).await["state"], "open");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_webhook_that_hangs_holds_landing_in_another_repository_up_once_at_most() {
    const TIMEOUT_SECS: u64 = 1;
    let (w, hook, other, fix) = notices_before_a_landing(TIMEOUT_SECS).await;
    let started = std::time::Instant::now();
    eventually("the landing", || async {
        other_pull(&w, &other, fix).await["merged"] == true
    })
    .await;
    // The sweep tries the first notice and waits for at most one timeout.
    let waited = started.elapsed();
    assert!(
        waited < std::time::Duration::from_secs(2 * TIMEOUT_SECS),
        "{waited:?}"
    );
    let received = hook.received();
    assert!(!received.is_empty());
    assert!(
        received
            .iter()
            .all(|(_, b)| b["text"].as_str().unwrap().starts_with("PR one ")),
        "{received:?}"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn an_automatic_missing_credential_is_persisted_and_clears_after_repair() {
    let (mut w, _gh) = followed().await;
    with_aiko_account(&w).await;
    w.push_change("feature", "f.txt", "feature");
    let n = number(&w.open_pull("feature", json!([])).await);
    eventually("gate passed", || async {
        pull(&w, n).await["landing"]["blockers"] == json!([])
    })
    .await;
    // Model restoring a backup: account metadata survives, credentials do not.
    w.server.stop();
    w.server.forget(|n| n.account("aiko", "github"));
    auto_land_on(&w, REPO);
    w.restart(&[]);
    eventually("stored automatic failure", || async {
        pull(&w, n).await["landing"]["next"] == "owner_fix_auto"
    })
    .await;
    let failed = pull(&w, n).await;
    assert!(
        failed["landing"]["next_detail"]
            .as_str()
            .unwrap()
            .contains("no_account")
    );
    w.server.stop();
    let entry = records(&w.server.data.join("branvil.redb"), "landing")
        .into_iter()
        .find(|e| e["number"] == n)
        .unwrap();
    assert_eq!(entry["error"], failed["landing"]["error"]);
    w.restart(&[]);
    assert_eq!(pull(&w, n).await["landing"]["next"], "owner_fix_auto");
    with_aiko_account(&w).await;
    assert_eq!(publish(&w, n).await.0, StatusCode::OK);
    eventually("repaired publication", || async {
        pull(&w, n).await["landing"]["next"] == "owner_merge_host"
    })
    .await;
    assert!(pull(&w, n).await["upstream"]["error"].is_null());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_statement_on_a_published_pull_request_holds_its_notice_until_answered() {
    let (mut w, gh) = followed_with(|data| set_registration_window(data, 3600)).await;
    let hook = Hook::start(&w, &[]).await;
    let other = other_repo(&w, OTHER, true).await;
    with_aiko_account(&w).await;
    settings(&w, json!({"auto_land": true})).await;
    let head = w.push_change("feat", "f.txt", "one\n");
    gh.merge_state(&head, Some("blocked"));
    let n = number(&w.open_pull("feat", json!([])).await);
    eventually("the publish", || async {
        pull(&w, n).await["upstream"]["number"].is_u64()
    })
    .await;
    waits_for_host_checks(&w, &other, n, "registering").await;
    let (st, said) = w
        .server
        .post(
            &format!("{}/pulls/{n}/comments", w.repo_path()),
            &w.owner,
            json!({"body": "Please also cover the empty case."}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{said}");
    eventually("the departure", || async {
        pull(&w, n).await["landing"]["blockers"]
            .as_array()
            .unwrap()
            .iter()
            .any(|b| b["code"] == "unanswered")
    })
    .await;
    // The host's checks are over: still no notice while the author has not
    // answered.
    gh.merge_state(&head, Some("clean"));
    registration_over(&mut w);
    refresh(&w).await;
    swept(&w, &other).await;
    let p = pull(&w, n).await;
    assert_eq!(p["landing"]["next"], "conditions", "{p}");
    assert!(hook.received().is_empty(), "{:?}", hook.received());
    let (st, v) = w
        .server
        .post(
            &format!("{}/pulls/{n}/comments", w.repo_path()),
            &w.aiko,
            json!({"body": "Covered."}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    eventually("the notice", || async {
        pull(&w, n).await["landing"]["notified_at"].is_string()
    })
    .await;
    assert_eq!(hook.received().len(), 1);
}
