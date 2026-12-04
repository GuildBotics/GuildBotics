//! The upstream host against a real service and a GitHub stand-in
//! (`common::github`): accounts, following the default branch, publishing a
//! pull request as its author, carrying changes both ways, the host's checks
//! and logs, the merge on the host, and conditional requests.

use crate::ci::eventually;
use crate::common;

use common::github::{AppKey, FakeGitHub, Refusal};
use common::*;
use reqwest::StatusCode;
use serde_json::{Value, json};

pub(crate) const GH: &str = "octo/demo";
const OWNER_TOKEN: &str = "gh-owner-4c1d";
const AIKO_TOKEN: &str = "gh-aiko-9e2b";

/// A world whose `acme/demo` follows `octo/demo` on the stand-in, with the
/// owner's account set.
pub(crate) async fn followed() -> (World, FakeGitHub) {
    followed_with(|_| {}).await
}

pub(crate) async fn followed_with(configure: impl FnOnce(&std::path::Path)) -> (World, FakeGitHub) {
    let gh = FakeGitHub::start().await;
    let w = World::with_config(|data| {
        gh.configure(data);
        configure(data);
    })
    .await;
    gh.repository(GH, &w.work);
    gh.account(OWNER_TOKEN, "alice-gh");
    gh.account(AIKO_TOKEN, "aiko-bot");
    let s = &w.server;
    let (st, v) = s
        .put(
            "/members/alice/accounts/github",
            &w.owner,
            json!({"token": OWNER_TOKEN}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let (st, v) = s
        .put(
            &format!("{}/upstream", w.repo_path()),
            &w.owner,
            json!({"provider": "github", "repository": GH}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    (w, gh)
}

pub(crate) async fn refresh(w: &World) -> Value {
    let (st, v) = w
        .server
        .post(
            &format!("{}/upstream/refresh", w.repo_path()),
            &w.owner,
            json!({}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    v
}

pub(crate) async fn publish(w: &World, number: u64) -> (StatusCode, Value) {
    let pull = format!("{}/pulls/{number}", w.repo_path());
    let p = w.server.ok(&pull, &w.owner).await;
    w.server
        .post(
            &format!("{pull}/publish"),
            &w.owner,
            json!({"expected_head": p["head_sha"], "expected_base": p["base_sha"]}),
        )
        .await
}

fn branvil_tip(w: &World, branch: &str) -> String {
    let dir = w.server.data.join("repos/acme/demo.git");
    git_ok(
        &dir,
        &[
            "--git-dir",
            dir.to_str().unwrap(),
            "rev-parse",
            &format!("refs/heads/{branch}"),
        ],
    )
}

/// Adds a commit to `branch` of the stand-in's repository (someone working on
/// GitHub directly).
pub(crate) fn commit_on_github(gh: &FakeGitHub, branch: &str, message: &str) -> String {
    let dir = gh.dir(GH);
    let d = dir.to_str().unwrap();
    let parent = gh.tip(GH, branch).unwrap();
    let tree = git_ok(
        &dir,
        &["--git-dir", d, "rev-parse", &format!("{parent}^{{tree}}")],
    );
    let sha = git_ok(
        &dir,
        &[
            "--git-dir",
            d,
            "-c",
            "user.name=x",
            "-c",
            "user.email=x@x",
            "commit-tree",
            &tree,
            "-p",
            &parent,
            "-m",
            message,
        ],
    );
    git_ok(
        &dir,
        &[
            "--git-dir",
            d,
            "update-ref",
            &format!("refs/heads/{branch}"),
            &sha,
        ],
    );
    sha
}

#[tokio::test(flavor = "multi_thread")]
async fn accounts_are_checked_with_the_host_and_their_tokens_never_returned() {
    let (w, _gh) = followed().await;
    let s = &w.server;
    let account = "/members/aiko/accounts/github";
    // The host refuses the token: nothing is kept.
    let (st, v) = s.put(account, &w.owner, json!({"token": "wrong"})).await;
    assert_eq!(st, StatusCode::BAD_REQUEST, "{v}");
    // Only the owner sets accounts.
    let (st, _) = s.put(account, &w.aiko, json!({"token": AIKO_TOKEN})).await;
    assert_eq!(st, StatusCode::FORBIDDEN);
    let (st, v) = s.put(account, &w.owner, json!({"token": AIKO_TOKEN})).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["accounts"][0]["provider"], "github");
    assert_eq!(v["accounts"][0]["login"], "aiko-bot");
    assert_eq!(v["accounts"][0]["kind"], "token");
    let members = s.ok("/members?limit=100", &w.owner).await.to_string();
    assert!(!members.contains(AIKO_TOKEN) && !members.contains(OWNER_TOKEN));
    // Kept sealed in the vault, never in the data directory.
    let aiko = |n: &branvil::vault::Secrets| n.account("aiko", "github");
    let kept: Value = serde_json::from_str(&s.kept(aiko).unwrap()).unwrap();
    assert_eq!(kept, json!({"token": AIKO_TOKEN}));
    assert!(!s.data_shows(AIKO_TOKEN));
    assert!(!s.data.join("secrets").exists());
    let (st, _) = s.delete("/members/aiko/accounts/../x", &w.owner).await;
    assert_ne!(st, StatusCode::OK);
    let (st, v) = s.delete("/members/aiko/accounts/gitlab", &w.owner).await;
    assert_eq!(st, StatusCode::BAD_REQUEST, "{v}");
    let (st, v) = s.delete(account, &w.owner).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert!(v["accounts"].as_array().unwrap().is_empty());
    assert_eq!(s.kept(aiko), None);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_repository_follows_its_upstream_and_its_default_branch_changes_only_there() {
    let gh = FakeGitHub::start().await;
    let w = World::with_config(|data| gh.configure(data)).await;
    gh.repository(GH, &w.work);
    gh.account(OWNER_TOKEN, "alice-gh");
    let s = &w.server;
    let upstream = format!("{}/upstream", w.repo_path());
    let setting = json!({"provider": "github", "repository": GH});
    // The owner's account reads the upstream, so it comes first.
    let (st, v) = s.put(&upstream, &w.owner, setting.clone()).await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert_eq!(v["error"]["code"], "no_account");
    let (st, _) = s
        .put(
            "/members/alice/accounts/github",
            &w.owner,
            json!({"token": OWNER_TOKEN}),
        )
        .await;
    assert_eq!(st, StatusCode::OK);
    let (st, v) = s
        .put(
            &upstream,
            &w.owner,
            json!({"provider": "github", "repository": "octo/x/y"}),
        )
        .await;
    assert_eq!(st, StatusCode::BAD_REQUEST, "{v}");
    let (st, v) = s.put(&upstream, &w.owner, setting).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["upstream"]["host"], "GitHub");
    assert_eq!(v["upstream"]["url"], "https://github.test/octo/demo");
    assert_eq!(
        v["upstream"]["following"]["tip"],
        branvil_tip(&w, "main").as_str()
    );

    // Nobody pushes main any more, not even the owner; merges go upstream.
    std::fs::write(w.work.join("README.md"), "direct\n").unwrap();
    git_ok(&w.work, &["commit", "-qam", "direct"]);
    let out = git_as(&w.work, "alice", &w.owner_git, &["push", "origin", "main"]);
    assert!(!out.status.success());
    assert!(
        String::from_utf8_lossy(&out.stderr).contains("follows the upstream"),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    git_ok(&w.work, &["reset", "-q", "--hard", "HEAD~1"]);
    let repo = s.ok(&w.repo_path(), &w.owner).await;
    let (st, v) = s
        .patch(
            &w.repo_path(),
            &w.owner,
            json!({"revision": repo["revision"], "default_branch": "trunk"}),
        )
        .await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    w.push_change("feature", "f.txt", "x\n");
    let p = w.open_pull("feature", json!([])).await;
    let pull = format!("{}/pulls/{}", w.repo_path(), p["number"]);
    let (st, v) = s
        .post(
            &format!("{pull}/merge"),
            &w.owner,
            json!({"expected_head": p["head_sha"], "expected_base": p["base_sha"]}),
        )
        .await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert!(
        v["error"]["message"].as_str().unwrap().contains("publish"),
        "{v}"
    );

    // GitHub's main moves (another person's merge): Branvil follows.
    let theirs = commit_on_github(&gh, "main", "merged elsewhere");
    // Polls of one repository take turns ("Check now" beside the poller).
    let polls: Vec<_> = (0..4)
        .map(|_| {
            let (http, url, token) = (
                s.http.clone(),
                format!("{}/api/v1{}/upstream/refresh", s.url, w.repo_path()),
                w.owner.clone(),
            );
            tokio::spawn(async move {
                let r = http.post(url).bearer_auth(token).send().await.unwrap();
                (r.status(), r.json::<Value>().await.unwrap())
            })
        })
        .collect();
    for poll in polls {
        let (st, v) = poll.await.unwrap();
        assert_eq!(st, StatusCode::OK, "{v}");
        assert_eq!(v["upstream"]["following"]["error"], Value::Null, "{v}");
    }
    let v = refresh(&w).await;
    assert_eq!(v["upstream"]["following"]["tip"], theirs.as_str());
    assert_eq!(branvil_tip(&w, "main"), theirs);
    assert!(v["upstream"]["following"]["followed_at"].is_string());

    // GitHub's main is rewritten: following stops, nothing is overwritten.
    let dir = gh.dir(GH);
    let d = dir.to_str().unwrap();
    let tree = git_ok(&dir, &["--git-dir", d, "rev-parse", "main^{tree}"]);
    let unrelated = git_ok(
        &dir,
        &[
            "--git-dir",
            d,
            "-c",
            "user.name=x",
            "-c",
            "user.email=x@x",
            "commit-tree",
            &tree,
            "-m",
            "rewritten",
        ],
    );
    git_ok(
        &dir,
        &["--git-dir", d, "update-ref", "refs/heads/main", &unrelated],
    );
    let v = refresh(&w).await;
    assert!(
        v["upstream"]["following"]["stopped"]
            .as_str()
            .unwrap_or_default()
            .contains("following stopped"),
        "{v}"
    );
    assert_eq!(branvil_tip(&w, "main"), theirs);
}

#[tokio::test(flavor = "multi_thread")]
async fn upgraded_publication_preserves_inherited_references_and_updates_issue_lines() {
    let (mut w, gh) = followed().await;
    with_aiko_account(&w).await;
    let (status, ticket) = w.server.post(
        &format!("{}/tickets", w.repo_path()), &w.aiko,
        json!({"title": "Local #1", "upstream_issue": "https://github.test/octo/demo/issues/7"}),
    ).await;
    assert_eq!(status, StatusCode::CREATED, "{ticket}");
    w.push_change("feature", "feature.txt", "change");
    let p = w
        .open_pull("feature", json!([{"url": ticket["url"], "closes": false}]))
        .await;
    let n = p["number"].as_u64().unwrap();
    let (status, v) = publish(&w, n).await;
    assert_eq!(status, StatusCode::OK, "{v}");
    let number = v["upstream"]["number"].as_u64().unwrap();
    let title = "GitHub title #1";
    let body = "GitHub body #1.\n\nRefs #7";
    gh.set(|state| {
        let pull = state.pulls.iter_mut().find(|p| p.number == number).unwrap();
        pull.title = title.into();
        pull.body = body.into();
    });
    w.server.stop();
    let data = w.server.data.clone();
    let db = data.join("branvil.redb");
    as_previous_schema(&db);
    edit_records(&db, "pulls", |p| {
        p["body"] = json!("GitHub body #1.");
        p["upstream"]["sent_title"] = json!(title);
        p["upstream"]["sent_body"] = json!(body);
    });
    for command in ["upgrade", "check"] {
        let output = branvil_command()
            .args(["admin", command, "--data-dir"])
            .arg(&data)
            .output()
            .unwrap();
        assert!(
            output.status.success(),
            "{}{}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr),
        );
    }
    w.restart(&[]);
    let path = format!("{}/pulls/{n}", w.repo_path());
    let initial = w.server.ok(&path, &w.aiko).await;
    assert_eq!(
        initial["public_text"],
        json!({"title": title, "body": body})
    );
    let patches = gh.requests("PATCH", &format!("/pulls/{number}")).len();
    refresh(&w).await;
    let hosted = gh.pull(number);
    assert_eq!(hosted.title, title);
    assert_eq!(hosted.body, body);
    assert_eq!(
        gh.requests("PATCH", &format!("/pulls/{number}")).len(),
        patches
    );

    let ticket = w
        .server
        .ok(&format!("{}/tickets/1", w.repo_path()), &w.aiko)
        .await;
    let (status, v) = w
        .server
        .patch(
            &path,
            &w.aiko,
            json!({
                "tickets": [{"url": ticket["url"], "closes": true}],
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{v}");
    refresh(&w).await;
    assert_eq!(gh.pull(number).title, title);
    assert_eq!(gh.pull(number).body, "GitHub body #1.\n\nCloses #7");

    let (status, v) = w
        .server
        .patch(
            &path,
            &w.aiko,
            json!({
                "public_text": {"title": "New title", "body": body},
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{v}");
    refresh(&w).await;
    assert_eq!(gh.pull(number).title, "New title");
    assert_eq!(gh.pull(number).body, "GitHub body #1.\n\nCloses #7");

    let (status, v) = w
        .server
        .patch(
            &path,
            &w.aiko,
            json!({
                "public_text": {"title": "New title", "body": "Explains the change from #1."},
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{v}");
    refresh(&w).await;
    let hosted = gh.pull(number);
    assert_eq!(hosted.title, "New title");
    assert_eq!(hosted.body, "Explains the change from #7.\n\nCloses #7");
}

#[tokio::test(flavor = "multi_thread")]
async fn publication_blocks_a_previously_resolved_hub_url_after_ticket_deletion() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    let ticket = w.ticket("Referenced only from the description").await;
    let body = format!("Details in {}", ticket["url"].as_str().unwrap());
    w.push_change("feature", "feature.txt", "change");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let path = format!("{}/pulls/{n}", w.repo_path());
    let (status, v) = s
        .patch(
            &path,
            &w.aiko,
            json!({
                "public_text": {"title": "Feature", "body": body},
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{v}");
    let (status, v) = publish(&w, n).await;
    assert_eq!(status, StatusCode::OK, "{v}");
    let number = v["upstream"]["number"].as_u64().unwrap();
    let sent = gh.pull(number).body;
    assert_eq!(sent, "Details in `acme/demo#1`");

    let ticket_path = format!(
        "{}/tickets/{}",
        w.repo_path(),
        ticket["key"].as_str().unwrap()
    );
    let (status, v) = s.delete(&ticket_path, &w.owner).await;
    assert_eq!(status, StatusCode::NO_CONTENT, "{v}");
    refresh(&w).await;
    let after = s.ok(&path, &w.aiko).await;
    assert!(
        after["landing"]["blockers"]
            .as_array()
            .unwrap()
            .iter()
            .any(|b| b["code"] == "public_text_hub_links"),
        "{after}",
    );
    assert_eq!(gh.pull(number).body, sent);
}

#[tokio::test(flavor = "multi_thread")]
async fn publication_syncs_issue_links_and_references_without_public_text_edits() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    let ticket = w.ticket("Track the change").await;
    let ticket_url = ticket["url"].as_str().unwrap();
    let key = ticket["key"].as_str().unwrap();
    let public_body = format!("Explains the change from #{key}.");
    w.push_change("feature", "feature.txt", "change");
    let p = w
        .open_pull("feature", json!([{"url": ticket_url, "closes": false}]))
        .await;
    let n = p["number"].as_u64().unwrap();
    let path = format!("{}/pulls/{n}", w.repo_path());
    let (status, v) = s
        .patch(
            &path,
            &w.aiko,
            json!({
                "public_text": {"title": "Feature", "body": public_body}
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{v}");
    let (status, v) = publish(&w, n).await;
    assert_eq!(status, StatusCode::OK, "{v}");
    let number = v["upstream"]["number"].as_u64().unwrap();
    assert_eq!(
        gh.pull(number).body,
        format!("Explains the change from `acme/demo#{key}`.")
    );

    let ticket_path = format!("{}/tickets/{key}", w.repo_path());
    let (status, v) = s
        .patch(
            &ticket_path,
            &w.owner,
            json!({
                "upstream_issue": "https://github.test/octo/demo/issues/7",
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{v}");
    refresh(&w).await;
    assert_eq!(
        gh.pull(number).body,
        "Explains the change from #7.\n\nRefs #7"
    );

    let (status, v) = s
        .patch(
            &path,
            &w.aiko,
            json!({
                "tickets": [{"url": ticket_url, "closes": true}],
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{v}");
    assert_eq!(v["public_text"]["body"], public_body);
    refresh(&w).await;
    assert_eq!(
        gh.pull(number).body,
        "Explains the change from #7.\n\nCloses #7"
    );

    let (status, v) = s.patch(&path, &w.aiko, json!({"tickets": []})).await;
    assert_eq!(status, StatusCode::OK, "{v}");
    refresh(&w).await;
    assert_eq!(gh.pull(number).body, "Explains the change from #7.");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_pull_request_is_published_as_its_author_and_follows_the_host_to_the_merge() {
    let (w, gh) = followed().await;
    let s = &w.server;
    // A ticket that stands for a GitHub issue, closed by the pull request.
    let (st, t) = s
        .post(
            &format!("{}/tickets", w.repo_path()),
            &w.aiko,
            json!({"title": "From GitHub", "upstream_issue": "https://github.test/octo/demo/issues/7"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{t}");
    assert_eq!(
        t["upstream_issue"],
        "https://github.test/octo/demo/issues/7"
    );
    let (st, v) = s
        .post(
            &format!("{}/tickets", w.repo_path()),
            &w.aiko,
            json!({"title": "x", "upstream_issue": "https://example.test/octo/demo/issues/7"}),
        )
        .await;
    assert_eq!(st, StatusCode::BAD_REQUEST, "{v}");
    let local = w.ticket("Only here").await;
    let head = w.push_change("ticket/1", "f.txt", "one\n");
    let p = w
        .open_pull(
            "ticket/1",
            json!([{"url": t["url"], "closes": true}, {"url": local["url"], "closes": false}]),
        )
        .await;
    let n = p["number"].as_u64().unwrap();
    let pull = format!("{}/pulls/{n}", w.repo_path());
    let internal_body = format!(
        "![Internal screenshot](/api/v1/repos/acme%2Fdemo/attachments/example)\n\n- [x] Team checklist\n{}",
        t["url"].as_str().unwrap(),
    );
    let (st, updated) = s
        .patch(
            &pull,
            &w.aiko,
            json!({
                "title": "Internal review title", "body": internal_body,
                "public_text": {"title": "Improves result display", "body": "Explain the change."},
            }),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{updated}");
    assert_eq!(updated["body"], internal_body);

    // The preview shows exactly what will be posted, and as whom.
    let preview = s.ok(&format!("{pull}/publish"), &w.owner).await;
    assert_eq!(preview["host"], "GitHub");
    assert_eq!(preview["title"], "Improves result display");
    assert_eq!(preview["body"], "Explain the change.\n\nCloses #7");
    assert_eq!(preview["account"], "aiko");
    assert_eq!(preview["login"], Value::Null);
    // The author has no GitHub account yet.
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert_eq!(v["error"]["code"], "no_account");
    assert!(
        v["error"]["message"]
            .as_str()
            .unwrap()
            .contains("has no GitHub account"),
        "{v}"
    );
    assert_eq!(gh.tip(GH, "ticket/1"), None);
    let (st, _) = s
        .put(
            "/members/aiko/accounts/github",
            &w.owner,
            json!({"token": AIKO_TOKEN}),
        )
        .await;
    assert_eq!(st, StatusCode::OK);
    // Only the owner publishes.
    let (st, _) = s
        .post(
            &format!("{pull}/publish"),
            &w.aiko,
            json!({"expected_head": head, "expected_base": p["base_sha"]}),
        )
        .await;
    assert_eq!(st, StatusCode::FORBIDDEN);
    // An approval the repository asks for is missing, then given.
    let repo = s.ok(&w.repo_path(), &w.owner).await;
    let (st, v) = s
        .patch(
            &w.repo_path(),
            &w.owner,
            json!({"revision": repo["revision"], "required_approvals": 1}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert_eq!(v["error"]["code"], "not_mergeable");
    assert!(
        v["error"]["message"].as_str().unwrap().contains("0 / 1"),
        "{v}"
    );
    assert_eq!(gh.tip(GH, "ticket/1"), None);
    let (st, v) = s
        .post(
            &format!("{pull}/reviews"),
            &w.ken,
            json!({"verdict": "approve", "commit": head}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let number = v["upstream"]["number"].as_u64().unwrap();
    assert_eq!(v["upstream"]["account"], "aiko");
    assert_eq!(v["upstream"]["state"], "open");
    assert_eq!(gh.tip(GH, "ticket/1").as_deref(), Some(head.as_str()));
    let hp = gh.pull(number);
    assert_eq!((hp.author.as_str(), hp.base.as_str()), ("aiko-bot", "main"));
    assert_eq!(
        (hp.title.as_str(), hp.body.as_str()),
        (
            "Improves result display",
            "Explain the change.\n\nCloses #7"
        )
    );
    // Publishing again changes nothing.
    let (st, _) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK);
    assert_eq!(gh.requests("POST", "/pulls").len(), 1);

    // GitHub's checks of the head appear among Branvil's, with their logs.
    gh.check(
        &head,
        41,
        "test-windows (remainder)",
        "failure",
        "line 1\nboom on Windows\n",
    );
    refresh(&w).await;
    let checks = s.ok(&format!("{pull}/checks"), &w.aiko).await;
    let windows = checks["checks"]
        .as_array()
        .unwrap()
        .iter()
        .find(|c| c["name"] == "github/test-windows (remainder)")
        .cloned()
        .unwrap_or_else(|| panic!("{checks}"));
    assert_eq!(windows["conclusion"], "failure");
    assert_eq!(windows["attempt_id"], "github-41");
    assert_eq!(windows["details_url"], "https://github.test/runs/41");
    let log = s
        .ok(
            &format!("{}/jobs/github-41/log?tail_bytes=16", w.repo_path()),
            &w.aiko,
        )
        .await;
    assert_eq!(log["log"], "boom on Windows\n");
    assert_eq!(log["truncated"], true);
    assert_eq!(log["log_bytes"], "line 1\nboom on Windows\n".len());
    // Read as the reader only; a refusal or a missing credential is said.
    let log_path = format!("{}/jobs/github-41/log", w.repo_path());
    gh.set(|st| {
        st.refusal = Some(Refusal {
            status: 403,
            headers: vec![],
            message: "Resource not accessible by integration",
        })
    });
    let (st, v) = s.get(&log_path, &w.aiko).await;
    assert_eq!(
        (st, &v["error"]["code"]),
        (StatusCode::CONFLICT, &json!("upstream_refused"))
    );
    gh.set(|st| st.refusal = None);
    let alice = s.vault_file(|n| n.account("alice", "github"));
    let aside = alice.with_file_name("aside");
    std::fs::rename(&alice, &aside).unwrap();
    let (st, v) = s.get(&log_path, &w.aiko).await;
    assert_eq!(
        (st, &v["error"]["code"]),
        (StatusCode::CONFLICT, &json!("no_account"))
    );
    std::fs::rename(&aside, &alice).unwrap();
    assert!(
        gh.requests("GET", "/logs")
            .iter()
            .all(|(_, l)| l == "alice-gh")
    );

    // Internal edits stay in Branvil, while a new head still reaches GitHub.
    let pull_route = format!("/pulls/{number}");
    let patches = gh.requests("PATCH", &pull_route).len();
    let fixed = w.push_change("ticket/1", "f.txt", "fixed\n");
    let (st, _) = s
        .patch(
            &pull,
            &w.aiko,
            json!({"title": "Internal revision", "body": "New review notes"}),
        )
        .await;
    assert_eq!(st, StatusCode::OK);
    refresh(&w).await;
    assert_eq!(gh.tip(GH, "ticket/1").as_deref(), Some(fixed.as_str()));
    assert_eq!(gh.requests("PATCH", &pull_route).len(), patches);

    let (st, updated) = s
        .patch(
            &pull,
            &w.aiko,
            json!({
                "public_text": {"title": "Result display", "body": "Describe the fix."}
            }),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{updated}");
    assert_eq!(updated["body"], "New review notes");
    refresh(&w).await;
    assert_eq!(gh.pull(number).title, "Result display");
    assert_eq!(gh.pull(number).body, "Describe the fix.\n\nCloses #7");
    assert!(
        gh.requests("PATCH", &format!("/pulls/{number}"))
            .iter()
            .all(|(_, login)| login == "aiko-bot")
    );
    let checks = s.ok(&format!("{pull}/checks"), &w.aiko).await;
    assert!(
        !checks.to_string().contains("github/test-windows"),
        "the old head's checks are not the new head's: {checks}"
    );

    // Closed on GitHub → closed here; reopened here → reopened on GitHub
    // (closed on both sides, it is no longer polled: Branvil reopens it).
    gh.set_open(number, false);
    refresh(&w).await;
    assert_eq!(s.ok(&pull, &w.aiko).await["state"], "closed");
    let (st, _) = s.post(&format!("{pull}/reopen"), &w.owner, json!({})).await;
    assert_eq!(st, StatusCode::OK);
    refresh(&w).await;
    assert!(gh.pull(number).open);
    // Closed here → closed on GitHub, and back.
    let (st, _) = s.post(&format!("{pull}/close"), &w.owner, json!({})).await;
    assert_eq!(st, StatusCode::OK);
    refresh(&w).await;
    assert!(!gh.pull(number).open);
    let (st, _) = s.post(&format!("{pull}/reopen"), &w.owner, json!({})).await;
    assert_eq!(st, StatusCode::OK);
    refresh(&w).await;
    assert!(gh.pull(number).open);

    // Someone else's change lands on GitHub's main first.
    git_ok(&w.work, &["checkout", "-q", "main"]);
    std::fs::write(w.work.join("other.txt"), "other\n").unwrap();
    git_ok(&w.work, &["add", "other.txt"]);
    git_ok(&w.work, &["commit", "-qm", "other"]);
    git_ok(
        &w.work,
        &["push", "-q", gh.dir(GH).to_str().unwrap(), "main"],
    );

    // A person merges on GitHub: Branvil's main follows, the pull request is
    // merged with GitHub's commit, and the ticket it closes is closed.
    let merged = gh.squash_merge(GH, number);
    refresh(&w).await;
    assert_eq!(branvil_tip(&w, "main"), merged);
    let got = s.ok(&pull, &w.aiko).await;
    assert_eq!(got["merged"], true, "{got}");
    assert_eq!(got["merge_sha"], merged.as_str());
    assert_eq!(got["upstream"]["state"], "merged");
    let checks = s.ok(&format!("{pull}/checks"), &w.aiko).await;
    assert_eq!(
        checks["merge_checks"],
        json!({
            "source": "upstream_merge",
            "required_checks": "passed",
            "head_sha": fixed,
            "base_sha": p["base_sha"],
            "checks": [],
        })
    );
    assert_eq!(checks["post_merge_checks"]["sha"], merged);
    assert_eq!(checks["post_merge_checks"]["branch"], "main");
    // Its branch is deleted here, not on GitHub; it keeps the head it pushed.
    let (st, _) = s
        .get(
            &format!("{}/branches/{}", w.repo_path(), encode("ticket/1")),
            &w.aiko,
        )
        .await;
    assert_eq!(st, StatusCode::NOT_FOUND);
    assert!(gh.tip(GH, "ticket/1").is_some());
    assert_eq!(got["head_sha"], got["upstream"]["pushed"]);
    // Its diff is its own change, not the other one merged meanwhile.
    let files = s.ok(&format!("{pull}/files"), &w.aiko).await;
    let paths: Vec<&str> = files["items"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| f["path"].as_str().unwrap())
        .collect();
    assert_eq!(paths, ["f.txt"]);
    // The squash left that head on no branch; a backup still has it.
    let into = tempfile::tempdir().unwrap();
    let r = w.restored(into.path()).await;
    assert_eq!(r.ok(&pull, &w.aiko).await["head_sha"], got["head_sha"]);
    assert_eq!(r.ok(&format!("{pull}/files"), &w.aiko).await, files);
    let ticket = s.ok(&format!("{}/tickets/1", w.repo_path()), &w.aiko).await;
    assert_eq!(ticket["state"], "closed");
    let other = s.ok(&format!("{}/tickets/2", w.repo_path()), &w.aiko).await;
    assert_eq!(other["state"], "open");

    // The tokens are only in their own files: not in the database, not in the
    // service's log (which the scan reads: the login kept beside them is there).
    let db = std::fs::read(s.data.join("branvil.redb")).unwrap();
    assert!(db.windows(8).any(|x| x == b"aiko-bot"));
    for file in [s.data.join("branvil.redb"), w.dir.path().join("serve.log")] {
        let bytes = std::fs::read(&file).unwrap();
        for token in [OWNER_TOKEN, AIKO_TOKEN] {
            assert!(
                !bytes.windows(token.len()).any(|x| x == token.as_bytes()),
                "{} contains a token",
                file.display()
            );
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn a_commit_added_on_the_host_stops_sending_until_published_again() {
    let (w, gh) = followed().await;
    let s = &w.server;
    s.put(
        "/members/aiko/accounts/github",
        &w.owner,
        json!({"token": AIKO_TOKEN}),
    )
    .await;
    w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let pull = format!("{}/pulls/{n}", w.repo_path());
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let theirs = commit_on_github(&gh, "feature", "a suggestion applied on GitHub");
    let ours = w.push_change("feature", "f.txt", "two\n");
    refresh(&w).await;
    let got = s.ok(&pull, &w.owner).await;
    assert!(
        got["upstream"]["stopped"]
            .as_str()
            .unwrap_or_default()
            .contains("refused"),
        "{got}"
    );
    assert_eq!(gh.tip(GH, "feature").as_deref(), Some(theirs.as_str()));
    let stopped = s.ok(&pull, &w.owner).await;
    let input = json!({"expected_head": ours, "expected_base": stopped["base_sha"]});
    let resume = format!("{pull}/landing/resume");
    assert_eq!(s.post(&resume, &w.owner, input).await.0, 404);
    // The owner's explicit replacement now passes the same gate as any publish.
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["upstream"]["stopped"], Value::Null);
    assert_eq!(gh.tip(GH, "feature").as_deref(), Some(ours.as_str()));
    assert_eq!(gh.requests("POST", "/pulls").len(), 1);
}

#[tokio::test(flavor = "multi_thread")]
async fn unchanged_resources_are_read_with_conditional_requests() {
    let (w, gh) = followed().await;
    w.server
        .put(
            "/members/aiko/accounts/github",
            &w.owner,
            json!({"token": AIKO_TOKEN}),
        )
        .await;
    w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let (st, v) = publish(&w, p["number"].as_u64().unwrap()).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    refresh(&w).await;
    let before = gh.not_modified();
    let reads = gh.requests("GET", "/repos/").len();
    refresh(&w).await;
    let polled = gh.requests("GET", "/repos/").len() - reads;
    assert!(polled >= 3, "main, the pull request, its checks: {polled}");
    assert_eq!(
        gh.not_modified() - before,
        polled,
        "every read of an unchanged resource was a 304"
    );
    // The poll reads with the owner's account.
    assert!(
        gh.requests("GET", "/repos/")[reads..]
            .iter()
            .all(|(_, login)| login == "alice-gh")
    );
}

pub(crate) async fn with_aiko_account(w: &World) {
    let (st, v) = w
        .server
        .put(
            "/members/aiko/accounts/github",
            &w.owner,
            json!({"token": AIKO_TOKEN}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
}

/// Sets the stand-in's `branch` of `octo/demo` to `sha` (a branch made there
/// directly).
pub(crate) fn branch_on_github(gh: &FakeGitHub, branch: &str, sha: &str) {
    let dir = gh.dir(GH);
    let d = dir.to_str().unwrap();
    git_ok(
        &dir,
        &[
            "--git-dir",
            d,
            "update-ref",
            &format!("refs/heads/{branch}"),
            sha,
        ],
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_first_publish_replaces_only_what_branvil_pushed_and_survives_a_lost_answer() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    let main = gh.tip(GH, "main").unwrap();

    // GitHub already has a branch of that name that Branvil did not push (a
    // person's, or an older pull request's): nothing is overwritten.
    let ours = w.push_change("feat", "f.txt", "one\n");
    let p = w.open_pull("feat", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let theirs = commit_on_github(&gh, "main", "someone's work");
    branch_on_github(&gh, "feat", &theirs);
    branch_on_github(&gh, "main", &main);
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert_eq!(v["error"]["code"], "upstream_refused");
    assert!(
        v["error"]["message"]
            .as_str()
            .unwrap()
            .contains("already has a branch feat"),
        "{v}"
    );
    assert_eq!(gh.tip(GH, "feat").as_deref(), Some(theirs.as_str()));
    let got = s
        .ok(&format!("{}/pulls/{n}", w.repo_path()), &w.owner)
        .await;
    assert!(got["upstream"]["stopped"].is_string(), "{got}");
    refresh(&w).await;
    assert!(gh.pulls(GH).is_empty(), "nothing is opened while stopped");
    // Someone's own open pull request of that branch is never taken as ours.
    gh.set(|st| {
        st.pulls.push(common::github::FakePull {
            repo: GH.into(),
            number: 7,
            head: "feat".into(),
            base: "main".into(),
            title: "Someone's".into(),
            body: String::new(),
            open: true,
            merge_sha: None,
            merged_head_sha: None,
            reported_head: None,
            author: "someone".into(),
        })
    });
    // Publishing again is the owner's decision to replace the branch.
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(gh.tip(GH, "feat").as_deref(), Some(ours.as_str()));
    assert_ne!(v["upstream"]["number"], 7);
    assert_eq!(gh.pulls(GH).len(), 2);
    assert_eq!(gh.pull(7).title, "Someone's");
    let (st, v) = s
        .post(
            &format!("{}/pulls/{n}/close", w.repo_path()),
            &w.owner,
            json!({}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");

    // The push landed but its answer was lost: GitHub has exactly the head,
    // so publishing goes on.
    let head = w.push_change("landed", "l.txt", "l\n");
    let p = w.open_pull("landed", json!([])).await;
    let dir = gh.dir(GH);
    let branvil = s.data.join("repos/acme/demo.git");
    git_ok(
        &dir,
        &[
            "--git-dir",
            dir.to_str().unwrap(),
            "fetch",
            "-q",
            branvil.to_str().unwrap(),
            "refs/heads/landed:refs/heads/landed",
        ],
    );
    assert_eq!(gh.tip(GH, "landed").as_deref(), Some(head.as_str()));
    let (st, v) = publish(&w, p["number"].as_u64().unwrap()).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert!(v["upstream"]["number"].is_u64(), "{v}");
    let (st, v) = s
        .post(
            &format!("{}/pulls/{}/close", w.repo_path(), p["number"]),
            &w.owner,
            json!({}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");

    // The pull request was opened but the answer was lost; a branch name that
    // needs encoding in URLs. The next poll adopts it instead of opening a
    // second one.
    let branch = "fix/c++#2";
    w.push_change(branch, "c.txt", "c\n");
    let p = w.open_pull(branch, json!([])).await;
    let n = p["number"].as_u64().unwrap();
    gh.set(|st| st.lose_next_create = true);
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::SERVICE_UNAVAILABLE, "{v}");
    refresh(&w).await;
    let opened: Vec<_> = gh
        .pulls(GH)
        .into_iter()
        .filter(|p| p.head == branch)
        .collect();
    assert_eq!(opened.len(), 1);
    let got = s
        .ok(&format!("{}/pulls/{n}", w.repo_path()), &w.owner)
        .await;
    assert_eq!(got["upstream"]["number"], opened[0].number, "{got}");
    assert_eq!(got["upstream"]["error"], Value::Null, "{got}");
    // Ours: the next poll sent our title and body.
    refresh(&w).await;
    assert_eq!(gh.pull(opened[0].number).title, format!("PR {branch}"));
}

/// The client gives up on a publish while the host's answer to opening the
/// pull request is late: the publish runs to its end and records the pull
/// request the host opened.
#[tokio::test(flavor = "multi_thread")]
async fn a_publish_whose_client_gives_up_records_what_the_host_opened() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    w.push_change("feat", "f.txt", "one\n");
    let n = w.open_pull("feat", json!([])).await["number"]
        .as_u64()
        .unwrap();
    let pause = gh.pause_answer("POST", &format!("/repos/{GH}/pulls"));
    tokio::select! {
        _ = publish(&w, n) => panic!("the publish ended before the host answered"),
        _ = pause.reached() => {}
    }
    drop(pause);
    let opened = gh.pulls(GH);
    assert_eq!(opened.len(), 1);
    let pull = format!("{}/pulls/{n}", w.repo_path());
    eventually("the publish to record the opened pull request", || async {
        w.server.ok(&pull, &w.owner).await["upstream"]["number"] == opened[0].number
    })
    .await;
}

/// Ctrl-C while the host's answer to a poll's close of a published pull
/// request is late: the stop waits for the poll, which records what it sent,
/// so no later poll sends it again.
#[cfg(unix)]
#[tokio::test(flavor = "multi_thread")]
async fn ctrl_c_during_a_poll_waits_for_it_to_record_what_it_sent() {
    let (mut w, gh) = followed().await;
    with_aiko_account(&w).await;
    w.push_change("feat", "f.txt", "one\n");
    let n = w.open_pull("feat", json!([])).await["number"]
        .as_u64()
        .unwrap();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let number = v["upstream"]["number"].as_u64().unwrap();
    let host_pull = format!("/repos/{GH}/pulls/{number}");
    let pause = gh.pause_answer("PATCH", &host_pull);
    let (st, v) = w
        .server
        .post(
            &format!("{}/pulls/{n}/close", w.repo_path()),
            &w.owner,
            json!({}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    tokio::time::timeout(std::time::Duration::from_secs(15), pause.reached())
        .await
        .expect("the poll sends the close");
    w.server.interrupt_group();
    let line = w
        .server
        .line_within(std::time::Duration::from_secs(10))
        .expect("a stop that waits says so");
    assert!(line.starts_with("branvil stopping: "), "{line}");
    // Other operations end at once; the poll waits for the host's answer.
    tokio::time::sleep(std::time::Duration::from_secs(1)).await;
    assert!(w.server.running(), "the stop waits for the poll");
    drop(pause);
    let status = w.server.exit_within(std::time::Duration::from_secs(10));
    assert!(status.is_some_and(|s| s.success()), "{status:?}");
    assert!(!gh.pull(number).open);

    w.restart(&[]);
    refresh(&w).await;
    assert_eq!(
        gh.requests("PATCH", &host_pull).len(),
        1,
        "no later poll sends the close again"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_pull_request_stays_with_the_repository_it_was_published_to() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    gh.repository("octo/other", &w.work);
    w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let pull = format!("{}/pulls/{n}", w.repo_path());
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let number = v["upstream"]["number"].as_u64().unwrap();

    // The upstream changes while it is published: allowed, and the pull
    // request keeps talking to octo/demo.
    let (st, v) = s
        .put(
            &format!("{}/upstream", w.repo_path()),
            &w.owner,
            json!({"provider": "github", "repository": "octo/other"}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let (st, _) = s
        .patch(
            &pull,
            &w.aiko,
            json!({"public_text": {"title": "PR feature", "body": "edited"}}),
        )
        .await;
    assert_eq!(st, StatusCode::OK);
    refresh(&w).await;
    assert_eq!(gh.pull_of(GH, number).body, "edited");
    assert!(gh.pulls("octo/other").is_empty());
    assert!(gh.requests("PATCH", "/repos/octo/other/").is_empty());
    let got = s.ok(&pull, &w.owner).await;
    assert_eq!(got["upstream"]["repository"], GH);

    // Publishing it to the new upstream makes a new record there.
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["upstream"]["repository"], "octo/other");
    assert_eq!(gh.pulls("octo/other").len(), 1);

    // Removing the upstream is allowed too.
    let (st, v) = s
        .delete(&format!("{}/upstream", w.repo_path()), &w.owner)
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["upstream"], Value::Null);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_healthy_retained_publication_does_not_control_a_new_destination() {
    retained_publication_problems("healthy").await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_stopped_retained_publication_does_not_control_a_new_destination() {
    retained_publication_problems("stopped").await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_failed_retained_publication_does_not_control_a_new_destination() {
    retained_publication_problems("failed").await;
}

async fn retained_publication_problems(condition: &str) {
    for destination in ["different", "absent"] {
        let (w, gh) = followed().await;
        with_aiko_account(&w).await;
        gh.repository("octo/other", &w.work);
        let mut head = w.push_change("feature", "f.txt", "one\n");
        let p = w.open_pull("feature", json!([])).await;
        let n = p["number"].as_u64().unwrap();
        let pull = format!("{}/pulls/{n}", w.repo_path());
        let (st, v) = publish(&w, n).await;
        assert_eq!(st, StatusCode::OK, "{condition}/{destination}: {v}");
        match condition {
            "stopped" => {
                commit_on_github(&gh, "feature", "Host-side suggestion");
                head = w.push_change("feature", "f.txt", "two\n");
            }
            "failed" => {
                gh.check(&head, 51, "host-test", "failure", "failed\n");
                gh.merge_state(&head, Some("blocked"));
            }
            _ => {}
        }
        refresh(&w).await;
        let expected = match condition {
            "stopped" => None,
            "failed" => Some("host_failed"),
            _ => None,
        };
        eventually(
            &format!("{condition}/{destination}: the current publication controls admission"),
            || async {
                let got = w.server.ok(&pull, &w.owner).await;
                match expected {
                    // The failure blocker is computed before the sweep posts its
                    // notification. Wait for that comment before acknowledging it.
                    Some(code) => [code, "unanswered"].iter().all(|code| {
                        got["landing"]["blockers"]
                            .as_array()
                            .unwrap()
                            .iter()
                            .any(|b| b["code"] == *code)
                    }),
                    None => got["landing"]["blockers"] == json!([]),
                }
            },
        )
        .await;
        // The author answers what Branvil said of the failure.
        w.acknowledge(n).await;
        match destination {
            "different" => {
                let (st, v) = w
                    .server
                    .put(
                        &format!("{}/upstream", w.repo_path()),
                        &w.owner,
                        json!({"provider":"github", "repository":"octo/other"}),
                    )
                    .await;
                assert_eq!(st, StatusCode::OK, "{v}");
            }
            _ => {
                let (st, v) = w
                    .server
                    .delete(&format!("{}/upstream", w.repo_path()), &w.owner)
                    .await;
                assert_eq!(st, StatusCode::OK, "{v}");
            }
        }
        eventually(
            &format!(
                "{condition}/{destination}: an old publication cannot exclude the new destination"
            ),
            || async { w.server.ok(&pull, &w.owner).await["landing"]["blockers"] == json!([]) },
        )
        .await;
        let got = w.server.ok(&pull, &w.owner).await;
        assert_eq!(got["upstream"]["repository"], GH);
        assert_eq!(got["head_sha"], head);
        if destination == "different" {
            let (st, v) = publish(&w, n).await;
            assert_eq!(st, StatusCode::OK, "{condition}/{destination}: {v}");
            assert_eq!(v["upstream"]["repository"], "octo/other");
            assert_eq!(gh.pulls("octo/other").len(), 1);
        } else {
            let (st, v) = w
                .server
                .post(
                    &format!("{pull}/merge"),
                    &w.owner,
                    json!({"expected_head":head, "expected_base":got["base_sha"]}),
                )
                .await;
            assert_eq!(st, StatusCode::OK, "{condition}/{destination}: {v}");
            assert_eq!(v["head_sha"], head);
            assert_eq!(v["merged"], true);
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn retrying_to_open_a_published_head_keeps_the_evidence_of_the_original_push() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let head = w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    gh.set(|st| st.refuse_create = true);
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::SERVICE_UNAVAILABLE, "{v}");
    assert_eq!(gh.tip(GH, "feature").as_deref(), Some(head.as_str()));

    // The owner retries opening the same published head against a new base.
    let new_base = commit_on_github(&gh, "main", "other change");
    refresh(&w).await;
    assert_eq!(branvil_tip(&w, "main"), new_base);
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::SERVICE_UNAVAILABLE, "{v}");

    gh.set(|st| st.refuse_create = false);
    refresh(&w).await;
    gh.squash_merge(GH, gh.pulls(GH)[0].number);
    refresh(&w).await;
    let report = w
        .server
        .ok(&format!("{}/pulls/{n}/checks", w.repo_path()), &w.owner)
        .await;
    assert_eq!(report["merge_checks"]["head_sha"], head);
    assert_eq!(report["merge_checks"]["source"], "publication");
    assert_eq!(report["merge_checks"]["base_sha"], p["base_sha"]);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_pull_request_the_host_never_opened_is_left_alone_once_closed() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    gh.set(|st| st.refuse_create = true);
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::SERVICE_UNAVAILABLE, "{v}");
    refresh(&w).await;
    let open = gh.requests("POST", "/pulls").len();
    assert!(open >= 2, "retried while open: {open}");
    let (st, _) = s
        .post(
            &format!("{}/pulls/{n}/close", w.repo_path()),
            &w.owner,
            json!({}),
        )
        .await;
    assert_eq!(st, StatusCode::OK);
    // A poll the refused publish woke may still try once around the close
    // (it read the pull request before): count from the first poll after it.
    refresh(&w).await;
    let tries = gh.requests("POST", "/pulls").len();
    refresh(&w).await;
    refresh(&w).await;
    assert_eq!(gh.requests("POST", "/pulls").len(), tries);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_merge_is_taken_only_once_it_is_on_branvils_default_branch() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    let t = w.ticket("t").await;
    w.push_change("feature", "f.txt", "one\n");
    let p = w
        .open_pull("feature", json!([{"url": t["url"], "closes": true}]))
        .await;
    let n = p["number"].as_u64().unwrap();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let number = v["upstream"]["number"].as_u64().unwrap();
    // GitHub's main is rewritten (following stops), then the merge lands on it.
    let dir = gh.dir(GH);
    let d = dir.to_str().unwrap();
    let tree = git_ok(&dir, &["--git-dir", d, "rev-parse", "main^{tree}"]);
    let unrelated = git_ok(
        &dir,
        &[
            "--git-dir",
            d,
            "-c",
            "user.name=x",
            "-c",
            "user.email=x@x",
            "commit-tree",
            &tree,
            "-m",
            "rewritten",
        ],
    );
    git_ok(
        &dir,
        &["--git-dir", d, "update-ref", "refs/heads/main", &unrelated],
    );
    gh.squash_merge(GH, number);
    let v = refresh(&w).await;
    assert!(v["upstream"]["following"]["stopped"].is_string(), "{v}");
    let got = s
        .ok(&format!("{}/pulls/{n}", w.repo_path()), &w.owner)
        .await;
    assert_eq!(got["merged"], false, "{got}");
    assert_eq!(got["upstream"]["state"], "merged");
    let ticket = s.ok(&format!("{}/tickets/1", w.repo_path()), &w.aiko).await;
    assert_eq!(ticket["state"], "open");
    assert_eq!(got["head_sha"], branvil_tip(&w, "feature").as_str());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_head_that_moved_past_what_the_host_merged_stays() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    gh.squash_merge(GH, v["upstream"]["number"].as_u64().unwrap());
    let later = w.push_change("feature", "g.txt", "two\n");
    refresh(&w).await;
    let got = w
        .server
        .ok(&format!("{}/pulls/{n}", w.repo_path()), &w.owner)
        .await;
    assert_eq!(got["merged"], true, "{got}");
    assert_eq!(branvil_tip(&w, "feature"), later);
    let checks = w
        .server
        .ok(&format!("{}/pulls/{n}/checks", w.repo_path()), &w.owner)
        .await;
    assert_eq!(
        checks["merge_checks"],
        json!({
            "source": "publication",
            "required_checks": "passed",
            "head_sha": p["head_sha"],
            "base_sha": p["base_sha"],
            "checks": [],
        })
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_head_merged_on_the_host_has_no_snapshot_from_another_head() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let published = w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["upstream"]["pushed"], published);

    let direct = commit_on_github(&gh, "feature", "GitHub-only head");
    assert_ne!(published, direct);
    let merged = gh.squash_merge(GH, v["upstream"]["number"].as_u64().unwrap());
    refresh(&w).await;
    let path = format!("{}/pulls/{n}", w.repo_path());
    let p = w.server.ok(&path, &w.owner).await;
    assert_eq!(p["merged"], true);
    let checks = w.server.ok(&format!("{path}/checks"), &w.owner).await;
    assert!(checks["merge_checks"].is_null());
    assert_eq!(checks["post_merge_checks"]["sha"], merged);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_published_pull_request_merged_here_once_the_upstream_is_removed_merged_its_head() {
    let (w, _gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    w.push_change("feature", "f.txt", "one\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let (st, v) = s
        .delete(&format!("{}/upstream", w.repo_path()), &w.owner)
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    // A commit Branvil never pushed to the host is what merges here.
    let later = w.push_change("feature", "g.txt", "two\n");
    let pull = format!("{}/pulls/{n}", w.repo_path());
    let p = s.ok(&pull, &w.owner).await;
    let (st, v) = s
        .post(
            &format!("{pull}/merge"),
            &w.owner,
            json!({"expected_head": later, "expected_base": p["base_sha"]}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["head_sha"], later.as_str());
    let (st, _) = s
        .get(&format!("{}/branches/feature", w.repo_path()), &w.aiko)
        .await;
    assert_eq!(st, StatusCode::NOT_FOUND);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_rebase_merge_on_the_host_keeps_the_whole_change() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    w.push_change("feature", "f.txt", "one\n");
    w.push_change("feature", "g.txt", "two\n");
    let p = w.open_pull("feature", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let merged = gh.rebase_merge(GH, v["upstream"]["number"].as_u64().unwrap());
    refresh(&w).await;
    let pull = format!("{}/pulls/{n}", w.repo_path());
    let got = s.ok(&pull, &w.owner).await;
    assert_eq!(
        (got["merged"].clone(), got["merge_sha"].clone()),
        (json!(true), json!(merged))
    );
    let files = s.ok(&format!("{pull}/files"), &w.owner).await;
    let paths: Vec<&str> = files["items"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| f["path"].as_str().unwrap())
        .collect();
    assert_eq!(paths, ["f.txt", "g.txt"]);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_pull_request_is_published_only_once_its_required_checks_succeed() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let runner = crate::ci::Runner::new(&w, "publish-runner").await;
    // main's requirement arrives from GitHub, like any change of the followed branch.
    std::fs::write(
        w.work.join(".guildbotics-ci.toml"),
        crate::ci::required_pipeline(&["test"]),
    )
    .unwrap();
    git_ok(&w.work, &["add", ".guildbotics-ci.toml"]);
    git_ok(&w.work, &["commit", "-qm", "require test"]);
    git_ok(
        &w.work,
        &[
            "push",
            "-q",
            gh.dir(GH).to_str().unwrap(),
            "HEAD:refs/heads/main",
        ],
    );
    refresh(&w).await;
    w.push_change("feat", "f.txt", "one\n");
    let p = w.open_pull("feat", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    // `test` has not run, so it did not succeed: nothing goes out.
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert_eq!(v["error"]["code"], "not_mergeable");
    assert!(
        v["error"]["message"].as_str().unwrap().contains("test"),
        "{v}"
    );
    assert_eq!(gh.tip(GH, "feat"), None);
    assert!(gh.pulls(GH).is_empty());

    // Once it succeeded, the same head is published.
    assert!(runner.drain("success").await >= 1);
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert!(gh.tip(GH, "feat").is_some());
    assert_eq!(gh.pulls(GH).len(), 1);

    // The poller forwards later revisions while the local check is pending.
    let fixed = w.push_change("feat", "f.txt", "two\n");
    refresh(&w).await;
    assert_eq!(gh.tip(GH, "feat").as_deref(), Some(fixed.as_str()));
    let path = format!("{}/pulls/{n}/checks", w.repo_path());
    let forwarded = w.server.ok(&path, &w.aiko).await;
    let attempt = forwarded["checks"]
        .as_array()
        .unwrap()
        .iter()
        .find(|c| c["name"] == "test")
        .unwrap();
    assert_eq!(attempt["status"], "queued");

    // The host can merge immediately after success, before the next poll.
    assert_eq!(runner.drain("success").await, 1);
    let merged = gh.squash_merge(GH, v["upstream"]["number"].as_u64().unwrap());
    refresh(&w).await;
    let checks = w.server.ok(&path, &w.aiko).await;
    assert_eq!(
        checks["merge_checks"],
        json!({
            "source": "upstream_merge",
            "required_checks": "passed",
            "head_sha": fixed,
            "base_sha": p["base_sha"],
            "checks": [{
                "name": "test",
                "status": "completed",
                "conclusion": "success",
                "attempt_id": attempt["attempt_id"],
                "attempt": attempt["attempt"],
            }],
        })
    );
    assert_eq!(checks["post_merge_checks"]["branch"], "main");
    assert_eq!(checks["post_merge_checks"]["sha"], merged);
}

#[tokio::test(flavor = "multi_thread")]
async fn an_imported_fast_forward_keeps_the_pr_attempts_before_main_verification() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let runner = crate::ci::Runner::new(&w, "publish-runner").await;
    let pipeline = format!(
        "{}paths = ['src/**']\n",
        crate::ci::required_pipeline(&["rust"])
    );
    std::fs::write(w.work.join(".guildbotics-ci.toml"), pipeline).unwrap();
    git_ok(&w.work, &["add", ".guildbotics-ci.toml"]);
    git_ok(&w.work, &["commit", "-qm", "require rust"]);
    git_ok(
        &w.work,
        &[
            "push",
            "-q",
            gh.dir(GH).to_str().unwrap(),
            "HEAD:refs/heads/main",
        ],
    );
    refresh(&w).await;
    runner.drain("success").await;
    w.push_change("feat", "notes.md", "original");
    let p = w.open_pull("feat", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let (status, published) = publish(&w, n).await;
    assert_eq!(status, StatusCode::OK, "{published}");

    let fixed = w.push_change("feat", "notes.md", "revised");
    refresh(&w).await;
    let path = format!("{}/pulls/{n}/checks", w.repo_path());
    let prior = w.server.ok(&path, &w.aiko).await;
    let rust = &prior["checks"][0];
    assert_eq!(rust["name"], "rust");
    assert_eq!(rust["conclusion"], "skipped");
    assert_eq!(rust["path_skip"]["reason"], "paths");

    // The followed ref can arrive before the host reports the PR as merged.
    let upstream = gh.dir(GH);
    git_ok(&upstream, &["update-ref", "refs/heads/main", &fixed]);
    refresh(&w).await;
    let verification = runner.next_claim().await;
    assert_eq!(verification["sha"], fixed);
    assert_eq!(verification["job"]["name"], "rust");
    assert_eq!(runner.finish(&verification, "success").await.0, 200);
    gh.mark_merged(
        GH,
        published["upstream"]["number"].as_u64().unwrap(),
        &fixed,
    );
    refresh(&w).await;
    let report = w.server.ok(&path, &w.aiko).await;
    let evidence = &report["merge_checks"];
    assert_eq!(evidence["source"], "upstream_merge");
    assert_eq!(evidence["required_checks"], "passed");
    assert_eq!(evidence["checks"][0]["attempt_id"], rust["attempt_id"]);
    assert_eq!(evidence["checks"][0]["conclusion"], "skipped");
    let confirmation = &report["post_merge_checks"];
    assert_eq!(confirmation["sha"], fixed);
    assert_eq!(confirmation["branch"], "main");
    assert_eq!(
        confirmation["checks"][0]["attempt_id"],
        verification["attempt_id"]
    );
    assert_eq!(confirmation["checks"][0]["conclusion"], "success");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_workflow_run_that_failed_without_a_job_is_a_failed_check() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let head = w.push_change("feat", "f.txt", "one\n");
    let n = w.open_pull("feat", json!([])).await["number"]
        .as_u64()
        .unwrap();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    // An invalid workflow file: GitHub ends its run before any job.
    gh.workflow_run(&head, 6, "completed", Some("startup_failure"));
    gh.workflow_run(&head, 7, "completed", Some("success"));
    refresh(&w).await;
    let checks = w
        .server
        .ok(&format!("{}/pulls/{n}/checks", w.repo_path()), &w.aiko)
        .await;
    let failed: Vec<_> = checks["checks"]
        .as_array()
        .unwrap()
        .iter()
        .filter(|c| c["name"].as_str().unwrap().starts_with("github/"))
        .collect();
    assert_eq!(failed.len(), 1, "{checks}");
    assert_eq!(failed[0]["name"], "github/ci-6");
    assert_eq!(failed[0]["conclusion"], "startup_failure");
    assert_eq!(
        failed[0]["details_url"],
        "https://github.test/actions/runs/6"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn publication_keeps_reruns_and_previous_heads_without_using_them_for_landing() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let head = w.push_change("feat", "f.txt", "one");
    let n = w.open_pull("feat", json!([])).await["number"]
        .as_u64()
        .unwrap();
    let (status, published) = publish(&w, n).await;
    assert_eq!(status, StatusCode::OK);
    let number = published["upstream"]["number"].as_u64().unwrap();
    let path = format!("{}/pulls/{n}", w.repo_path());

    let cancelled_at = "2026-10-15T08:11:54Z";
    let success_at = "2026-10-15T08:17:00Z";
    gh.check(&head, 41, "clippy-macos", "cancelled", "");
    gh.time_check(&head, 41, "2026-10-15T07:58:00Z", cancelled_at);
    refresh(&w).await;
    let before = w.server.ok(&path, &w.aiko).await;
    assert_eq!(before["upstream"]["host"], "GitHub");
    assert_eq!(before["upstream"]["checks"][0]["conclusion"], "cancelled");
    assert!(before["upstream"]["checks_passed_at"].is_null());

    gh.check(&head, 42, "clippy-macos", "success", "");
    gh.time_check(&head, 42, "2026-10-15T08:13:00Z", success_at);
    refresh(&w).await;
    let after = w.server.ok(&path, &w.aiko).await;
    assert_eq!(after["upstream"]["checks"][0]["completed_at"], cancelled_at);
    assert_eq!(after["upstream"]["checks"][1]["completed_at"], success_at);
    assert_eq!(
        after["upstream"]["checks_passed_at"],
        "2026-10-15T08:17:00+00:00"
    );
    let checks = w.server.ok(&format!("{path}/checks"), &w.aiko).await;
    let github: Vec<_> = checks["checks"]
        .as_array()
        .unwrap()
        .iter()
        .filter(|check| check["name"] == "github/clippy-macos")
        .collect();
    assert_eq!(github.len(), 1, "{checks}");
    assert_eq!(github[0]["conclusion"], "success");

    // A previous head can still have a check that has yet to start.
    gh.queued(&head, 44, "test-windows");
    let new_head = w.push_change("feat", "f.txt", "two");
    refresh(&w).await;
    let after_push = w.server.ok(&path, &w.aiko).await;
    assert_eq!(after_push["upstream"]["pushed"], new_head);
    let previous = after_push["upstream"]["checks"].as_array().unwrap();
    assert_eq!(
        &previous[..2],
        after["upstream"]["checks"].as_array().unwrap()
    );
    assert_eq!(previous[2]["status"], "queued");
    assert!(previous[2]["started_at"].is_null());
    assert!(after_push["upstream"]["checks_passed_at"].is_null());

    gh.check(&head, 44, "test-windows", "failure", "");
    gh.time_check(&head, 44, "2026-10-15T08:19:00Z", "2026-10-15T08:23:00Z");
    refresh(&w).await;
    let after_old_job = w.server.ok(&path, &w.aiko).await;
    let old_job = &after_old_job["upstream"]["checks"][2];
    assert_eq!(old_job["id"], "44");
    assert_eq!(old_job["conclusion"], "failure");
    assert_eq!(old_job["completed_at"], "2026-10-15T08:23:00Z");

    // The last run finishes and GitHub merges between two polls.
    gh.check(&new_head, 43, "clippy-macos", "success", "");
    gh.time_check(
        &new_head,
        43,
        "2026-10-15T08:20:00Z",
        "2026-10-15T08:27:00Z",
    );
    gh.squash_merge(GH, number);
    refresh(&w).await;
    let merged = w.server.ok(&path, &w.aiko).await;
    assert_eq!(merged["upstream"]["checks"].as_array().unwrap().len(), 4);
    assert_eq!(
        merged["upstream"]["checks_passed_at"],
        "2026-10-15T08:27:00+00:00"
    );
    assert_eq!(merged["upstream"]["merged_at"], "2026-10-16T00:00:00Z");
    assert_ne!(merged["merged_at"], merged["upstream"]["merged_at"]);
}

async fn set_account(w: &World, name: &str, token: &str) {
    let (st, v) = w
        .server
        .put(
            &format!("/members/{name}/accounts/github"),
            &w.owner,
            json!({"token": token}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
}

/// Sets the upstream and returns its reader.
async fn put_upstream(w: &World, body: Value) -> Value {
    let (st, v) = w
        .server
        .put(&format!("{}/upstream", w.repo_path()), &w.owner, body)
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    v["upstream"]["reader"].clone()
}

async fn reader_now(w: &World) -> Value {
    w.server.ok(&w.repo_path(), &w.owner).await["upstream"]["reader"].clone()
}

/// The logins of the GitHub reads since the `since`-th one.
fn reads_since(gh: &FakeGitHub, since: usize) -> Vec<String> {
    gh.requests("GET", "/repos/")[since..]
        .iter()
        .map(|(_, login)| login.clone())
        .collect()
}

#[tokio::test(flavor = "multi_thread")]
async fn the_reader_is_picked_once_and_changes_only_when_the_owner_or_a_removal_says_so() {
    let gh = FakeGitHub::start().await;
    let w = World::with_config(|data| gh.configure(data)).await;
    gh.repository(GH, &w.work);
    for (token, login) in [
        (OWNER_TOKEN, "alice-gh"),
        (AIKO_TOKEN, "aiko-bot"),
        ("gh-ken", "ken-bot"),
        ("gh-abe", "abe-bot"),
    ] {
        gh.account(token, login);
    }
    let s = &w.server;
    let same = json!({"provider": "github", "repository": GH});

    // The owner's token is used only when no agent has an account, even
    // when the owner comes first by name (alice before ken).
    set_account(&w, "alice", OWNER_TOKEN).await;
    set_account(&w, "ken", "gh-ken").await;
    assert_eq!(
        put_upstream(&w, same.clone()).await,
        json!({"member": "ken", "chosen": false})
    );

    // A new account, even one that comes first by name, changes nothing.
    let (st, _) = s
        .post(
            "/members",
            &w.owner,
            json!({"name": "abe", "kind": "agent"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED);
    set_account(&w, "abe", "gh-abe").await;
    let since = gh.requests("GET", "/repos/").len();
    let v = refresh(&w).await;
    assert_eq!(
        v["upstream"]["reader"],
        json!({"member": "ken", "chosen": false})
    );
    assert!(reads_since(&gh, since).iter().all(|l| l == "ken-bot"));
    // Saving the upstream again keeps it too.
    assert_eq!(
        put_upstream(&w, same.clone()).await,
        json!({"member": "ken", "chosen": false})
    );

    // The owner names one; one without an account is refused.
    let mut named = same.clone();
    named["reader"] = json!("aiko");
    let (st, v) = s
        .put(
            &format!("{}/upstream", w.repo_path()),
            &w.owner,
            named.clone(),
        )
        .await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert_eq!(v["error"]["code"], "no_account");
    set_account(&w, "aiko", AIKO_TOKEN).await;
    assert_eq!(
        put_upstream(&w, named).await,
        json!({"member": "aiko", "chosen": true})
    );
    let since = gh.requests("GET", "/repos/").len();
    refresh(&w).await;
    assert!(reads_since(&gh, since).iter().all(|l| l == "aiko-bot"));
    // `null` picks again.
    let mut again = same.clone();
    again["reader"] = Value::Null;
    assert_eq!(
        put_upstream(&w, again).await,
        json!({"member": "abe", "chosen": false})
    );

    // Removing the reader's account picks another one at once.
    s.delete("/members/abe/accounts/github", &w.owner).await;
    assert_eq!(
        reader_now(&w).await,
        json!({"member": "aiko", "chosen": false})
    );
    for name in ["aiko", "ken"] {
        s.delete(&format!("/members/{name}/accounts/github"), &w.owner)
            .await;
    }
    assert_eq!(
        reader_now(&w).await,
        json!({"member": "alice", "chosen": false})
    );
    s.delete("/members/alice/accounts/github", &w.owner).await;
    let v = refresh(&w).await;
    assert_eq!(v["upstream"]["reader"]["member"], "");
    assert!(
        v["upstream"]["following"]["error"]
            .as_str()
            .unwrap_or_default()
            .contains("No member has a GitHub account"),
        "{v}"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn branvils_references_are_written_for_the_host_when_published() {
    let (w, gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    let tickets = format!("{}/tickets", w.repo_path());
    let issue = "https://github.test/octo/demo/issues/7";
    let (st, _) = s
        .post(
            &tickets,
            &w.aiko,
            json!({"title": "on GitHub", "upstream_issue": issue}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED);
    w.ticket("only here").await; // #2
    // !9 does not exist.
    // A pull request published first: !1 is #100 there.
    w.push_change("first", "a.txt", "a\n");
    let first = w.open_pull("first", json!([])).await;
    let (st, v) = publish(&w, first["number"].as_u64().unwrap()).await;
    assert_eq!(st, StatusCode::OK, "{v}");

    let base = &s.url;
    let body = format!(
        "Fixes #1 and #2, after !1 (not !9), like acme/demo#1 and octo/other#5.\n\n\
         `#1` in code, [#2](https://example.test) as a link.\n\n\
         ```\n#1 in a block\n```\n\n\
         See {base}/workspaces/acme/repos/demo/tickets/1, {base}/workspaces/acme/repos/demo/tickets/2 and {base}/workspaces/acme/repos/demo/pulls/1.\n\n\
         Use Vec<String> here.\n\nAfter #1 and !1."
    );
    w.push_change("second", "b.txt", "b\n");
    let (st, v) = s
        .post(
            &format!("{}/pulls", w.repo_path()),
            &w.aiko,
            json!({"head": "second", "title": "Internal follow-up", "public_text": {"title": "Follow-up to #1", "body": body}}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    let n = v["pull"]["number"].as_u64().unwrap();
    let expected = format!(
        "Fixes #7 and `acme/demo#2`, after #100 (not !9), like #7 and octo/other#5.\n\n\
         `#1` in code, [#2](https://example.test) as a link.\n\n\
         ```\n#1 in a block\n```\n\n\
         See {issue}, `acme/demo#2` and {pr}.\n\n\
         Use Vec<String> here.\n\nAfter #7 and #100.",
        pr = "https://github.test/octo/demo/pull/100",
    );
    // The preview shows exactly that, and it is what GitHub gets.
    let preview = s
        .ok(&format!("{}/pulls/{n}/publish", w.repo_path()), &w.owner)
        .await;
    assert_eq!(preview["title"], "Follow-up to #7");
    assert_eq!(preview["body"], expected.as_str());
    // Another published pull request does not block this publication.
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let hp = gh.pull(v["upstream"]["number"].as_u64().unwrap());
    assert_eq!(
        (hp.title.as_str(), hp.body.as_str()),
        ("Follow-up to #7", expected.as_str())
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_reference_to_a_moved_ticket_is_written_for_where_it_is_now() {
    let (w, _gh) = followed().await;
    with_aiko_account(&w).await;
    let s = &w.server;
    let (st, v) = s
        .post("/repos", &w.owner, json!({"path": "acme/other"}))
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    w.ticket("Moving").await; // #1
    let (st, v) = s
        .put(
            &format!("{}/tickets/1/repository", w.repo_path()),
            &w.aiko,
            json!({"repository": "acme/other"}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    w.push_change("refers", "r.txt", "r\n");
    let (st, v) = s
        .post(
            &format!("{}/pulls", w.repo_path()),
            &w.aiko,
            json!({"head": "refers", "title": "Internal", "public_text": {"title": "About #1", "body": "Fixes #1."}}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    // Not the host's #1: the ticket as Branvil names it now.
    let preview = s
        .ok(
            &format!("{}/pulls/{}/publish", w.repo_path(), v["pull"]["number"]),
            &w.owner,
        )
        .await;
    assert_eq!(preview["title"], "About `acme/other#1`");
    assert_eq!(preview["body"], "Fixes `acme/other#1`.");
}

const APP_ID: &str = "4242";
const INSTALLATION: &str = "777";

/// A GitHub App (`octo-app`, installed as `INSTALLATION`) on the stand-in.
fn with_app(gh: &FakeGitHub) -> AppKey {
    let key = AppKey::generate();
    gh.app(APP_ID, INSTALLATION, "octo-app", &key);
    key
}

fn app_body(key: &str, installation: &str) -> Value {
    json!({"app": {"app_id": APP_ID, "installation_id": installation, "private_key": key}})
}

/// A line from the middle of a PEM: what must never show anywhere.
fn key_line(key: &AppKey) -> String {
    key.pem.lines().nth(5).unwrap().to_string()
}

#[tokio::test(flavor = "multi_thread")]
async fn a_vault_that_cannot_keep_or_open_secrets_stops_them_with_the_reason() {
    let (mut w, _gh) = followed().await;
    let upstream = format!("{}/upstream", w.repo_path());
    let setting = json!({"provider": "github", "repository": GH});
    let account = "/members/aiko/accounts/github";
    let webhook = json!({"url": "https://hooks.example.test/services/T0/hook-5e1a"});

    // Vault entries that cannot be read: reads report it as a missing
    // credential does, and the service starts all the same.
    for file in [
        w.server.vault_file(|n| n.account("alice", "github")),
        w.server.vault_file(|n| n.webhook()),
    ] {
        let _ = std::fs::remove_file(&file);
        std::fs::create_dir_all(file).unwrap();
    }
    w.restart(&[]);
    let s = &w.server;
    let (st, v) = s.put(&upstream, &w.owner, setting.clone()).await;
    assert_eq!(
        (st, &v["error"]["code"]),
        (StatusCode::CONFLICT, &json!("no_account"))
    );
    let message = v["error"]["message"].as_str().unwrap();
    assert!(message.contains("cannot be read"), "{message}");
    let view = s.ok("/admin/webhook", &w.owner).await;
    assert_eq!(view["set"], false, "{view}");
    assert!(!view["problem"].as_str().unwrap().is_empty(), "{view}");
    assert!(!s.data.join("secrets").exists());

    // The embedding host cannot provide a vault: report its reason.
    w.restart(&[("GUILDBOTICS_TEST_NO_VAULT", "1")]);
    let s = &w.server;
    let (st, v) = s.put(&upstream, &w.owner, setting).await;
    assert_eq!(
        (st, &v["error"]["code"]),
        (StatusCode::CONFLICT, &json!("no_account"))
    );
    assert!(
        v["error"]["message"]
            .as_str()
            .unwrap()
            .contains("test host has no vault"),
        "{v}"
    );
    let (st, v) = s.put(account, &w.owner, json!({"token": AIKO_TOKEN})).await;
    assert_eq!(st, StatusCode::SERVICE_UNAVAILABLE, "{v}");
    assert!(
        v["error"]["message"]
            .as_str()
            .unwrap()
            .contains("cannot be kept"),
        "{v}"
    );
    let (st, v) = s.put("/admin/webhook", &w.owner, webhook).await;
    assert_eq!(st, StatusCode::SERVICE_UNAVAILABLE, "{v}");
    assert!(
        v["error"]["message"].as_str().unwrap().contains("no vault"),
        "{v}"
    );
    assert!(!s.data_shows(AIKO_TOKEN) && !s.data_shows("hook-5e1a"));
    assert!(!s.data.join("secrets").exists());
}

#[tokio::test(flavor = "multi_thread")]
async fn an_app_account_is_checked_with_an_installation_token_and_replaces_a_token_account() {
    let (w, gh) = followed().await;
    let key = with_app(&gh);
    let s = &w.server;
    let account = "/members/aiko/accounts/github";
    let aiko = |n: &branvil::vault::Secrets| n.account("aiko", "github");
    let (st, v) = s.put(account, &w.owner, json!({"token": AIKO_TOKEN})).await;
    assert_eq!(st, StatusCode::OK, "{v}");

    // Refused by the host or malformed: 400, and the token account stays.
    let other = AppKey::generate();
    for body in [
        app_body(&other.pem, INSTALLATION),
        app_body(&key.pem, "778"),
        app_body(
            "-----BEGIN RSA PRIVATE KEY-----\nnot a key\n-----END RSA PRIVATE KEY-----",
            INSTALLATION,
        ),
        json!({"app": {"app_id": "octo", "installation_id": INSTALLATION, "private_key": key.pem}}),
        json!({"app": key.pem}),
        json!({"token": AIKO_TOKEN, "app": {"app_id": APP_ID, "installation_id": INSTALLATION, "private_key": key.pem}}),
    ] {
        let (st, v) = s.put(account, &w.owner, body.clone()).await;
        assert_eq!(st, StatusCode::BAD_REQUEST, "{body}: {v}");
        assert_eq!(v["error"]["code"], "invalid");
        assert!(!v.to_string().contains(&key_line(&key)), "{v}");
    }
    assert_eq!(
        serde_json::from_str::<Value>(&s.kept(aiko).unwrap()).unwrap(),
        json!({"token": AIKO_TOKEN})
    );

    // Accepted: JWT → GET /app → an installation token; the login is the app's bot.
    let (st, v) = s
        .put(account, &w.owner, app_body(&key.pem, INSTALLATION))
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let a = &v["accounts"][0];
    assert_eq!(
        (&a["provider"], &a["login"], &a["kind"]),
        (&json!("github"), &json!("octo-app[bot]"), &json!("app"))
    );
    // The wrong key and the unknown installation were refused by GitHub
    // (the stand-in verifies the JWT); the malformed bodies never left.
    assert_eq!(gh.requests("GET", "/app").len(), 3);
    assert_eq!(gh.installation_tokens().len(), 1);
    // The vault now holds the app (the token is gone), sealed.
    let kept: Value = serde_json::from_str(&s.kept(aiko).unwrap()).unwrap();
    assert_eq!(kept, app_body(&key.pem, INSTALLATION));
    assert!(!s.data_shows(&key_line(&key)));
    assert!(!s.data.join("secrets").exists());
    // Never in an answer: neither the key nor an installation token.
    let me = s.ok("/me", &w.aiko).await.to_string();
    let members = s.ok("/members?limit=100", &w.owner).await.to_string();
    for text in [me, members, v.to_string()] {
        assert!(!text.contains(&key_line(&key)), "{text}");
        for token in gh.installation_tokens() {
            assert!(!text.contains(&token), "{text}");
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn an_app_account_reads_and_publishes_with_installation_tokens_renewed_before_they_expire() {
    let (w, gh) = followed().await;
    let key = with_app(&gh);
    let s = &w.server;
    let (st, v) = s
        .put(
            "/members/aiko/accounts/github",
            &w.owner,
            app_body(&key.pem, INSTALLATION),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let mut named = json!({"provider": "github", "repository": GH});
    named["reader"] = json!("aiko");
    assert_eq!(
        put_upstream(&w, named).await,
        json!({"member": "aiko", "chosen": true})
    );

    // aiko's pull request is pushed and opened with the installation token,
    // and the app reads the upstream.
    let head = w.push_change("ticket/1", "f.txt", "one\n");
    let p = w.open_pull("ticket/1", json!([])).await;
    let n = p["number"].as_u64().unwrap();
    let reads = gh.requests("GET", "/repos/").len();
    let (st, v) = publish(&w, n).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(gh.tip(GH, "ticket/1").as_deref(), Some(head.as_str()));
    let number = v["upstream"]["number"].as_u64().unwrap();
    assert_eq!(gh.pull(number).author, "octo-app[bot]");
    let v = refresh(&w).await;
    assert_eq!(v["upstream"]["following"]["error"], Value::Null, "{v}");
    assert!(reads_since(&gh, reads).iter().all(|l| l == "octo-app[bot]"));
    // The installation token made when the account was set is still used.
    assert_eq!(gh.requests("POST", "/access_tokens").len(), 1);

    // Tokens that expire soon: setting the account again makes one (valid
    // 301 s; Branvil makes a new one when less than 300 s are left). Once it
    // and every earlier one stopped working, reads, the push of a fix, and
    // API calls still succeed with a token made in time.
    gh.set(|st| st.token_lifetime = 301);
    let (st, v) = s
        .put(
            "/members/aiko/accounts/github",
            &w.owner,
            app_body(&key.pem, INSTALLATION),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(gh.requests("POST", "/access_tokens").len(), 2);
    tokio::time::sleep(std::time::Duration::from_millis(1500)).await;
    gh.expire_installation_tokens();
    let fixed = w.push_change("ticket/1", "f.txt", "fixed\n");
    let (st, _) = s
        .patch(
            &format!("{}/pulls/{n}", w.repo_path()),
            &w.aiko,
            json!({"public_text": {"title": "PR ticket/1", "body": "renewed"}}),
        )
        .await;
    assert_eq!(st, StatusCode::OK);
    let since = gh.requests("GET", "/repos/").len();
    let v = refresh(&w).await;
    assert_eq!(v["upstream"]["following"]["error"], Value::Null, "{v}");
    let got = s.ok(&format!("{}/pulls/{n}", w.repo_path()), &w.aiko).await;
    assert_eq!(got["upstream"]["error"], Value::Null, "{got}");
    assert_eq!(gh.tip(GH, "ticket/1").as_deref(), Some(fixed.as_str()));
    assert_eq!(gh.pull(number).body, "renewed");
    assert!(gh.requests("POST", "/access_tokens").len() >= 3);
    assert!(reads_since(&gh, since).iter().all(|l| l == "octo-app[bot]"));

    // The key and the tokens are only in the account's file.
    let mut secrets = gh.installation_tokens();
    secrets.push(key_line(&key));
    for file in [s.data.join("branvil.redb"), w.dir.path().join("serve.log")] {
        let bytes = std::fs::read(&file).unwrap();
        for secret in &secrets {
            assert!(
                !bytes.windows(secret.len()).any(|x| x == secret.as_bytes()),
                "{} contains a secret",
                file.display()
            );
        }
    }
}

fn alerts_path(w: &World) -> String {
    format!("{}/upstream/dependency-alerts", w.repo_path())
}

/// Every alert of `query`, following `next_cursor` page by page.
async fn all_alerts(w: &World, query: &str) -> (Vec<Value>, usize) {
    let (mut found, mut pages, mut cursor) = (Vec::new(), 0, String::new());
    loop {
        let mut path = format!("{}?{query}", alerts_path(w));
        if !cursor.is_empty() {
            path = format!("{path}&cursor={cursor}");
        }
        let v = w.server.ok(&path, &w.aiko).await;
        found.extend(v["items"].as_array().unwrap().iter().cloned());
        pages += 1;
        match v["next_cursor"].as_str() {
            Some(c) => cursor = c.to_string(),
            None => return (found, pages),
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn dependency_alerts_are_read_from_the_host_page_by_page_with_the_readers_account() {
    let (w, gh) = followed().await;
    let s = &w.server;
    // aiko has an account too, but the owner's is the upstream's reader.
    set_account(&w, "aiko", AIKO_TOKEN).await;
    assert_eq!(reader_now(&w).await["member"], "alice");

    // Nothing on the host yet: an empty list, read from the host.
    let v = s.ok(&alerts_path(&w), &w.aiko).await;
    assert_eq!(v, json!({"items": [], "next_cursor": null}));

    gh.alert(1, "open", Some("2.0.0"));
    gh.alert(2, "fixed", Some("2.0.0"));
    gh.alert(3, "open", None);
    gh.alert(4, "auto_dismissed", Some("2.0.0"));
    gh.alert(5, "open", Some("2.1.0"));
    gh.alert(6, "dismissed", None);

    // Any member who sees the repository reads them, in the host's order,
    // across pages; the host's cursor is carried in Branvil's.
    let (open, pages) = all_alerts(&w, "limit=2").await;
    let ids: Vec<&str> = open.iter().map(|a| a["id"].as_str().unwrap()).collect();
    assert_eq!((ids, pages), (vec!["1", "3", "5"], 2));
    assert_eq!(
        open[0],
        json!({
            "id": "1", "state": "open",
            "url": "https://github.test/octo/demo/security/dependabot/1",
            "package": "pkg-1", "ecosystem": "npm", "manifest_path": "package-lock.json",
            "severity": "high",
            "identifiers": [
                {"type": "GHSA", "value": "GHSA-0000-0000-0001"},
                {"type": "CVE", "value": "CVE-2026-0001"},
            ],
            "summary": "Advisory 1", "description": "What goes wrong.",
            "affected_versions": "< 2.0.0", "patched_version": "2.0.0",
            "created_at": "2026-10-20T08:00:00.000Z", "updated_at": "2026-10-21T09:30:00.000Z",
        })
    );
    // Without a version that fixes it.
    assert_eq!(open[1]["patched_version"], Value::Null);
    let states = |list: &[Value]| -> Vec<(String, String)> {
        list.iter()
            .map(|a| {
                (
                    a["id"].as_str().unwrap().into(),
                    a["state"].as_str().unwrap().into(),
                )
            })
            .collect()
    };
    let (resolved, _) = all_alerts(&w, "state=resolved").await;
    assert_eq!(states(&resolved), [("2".into(), "resolved".into())]);
    let (dismissed, _) = all_alerts(&w, "state=dismissed&limit=1").await;
    assert_eq!(
        states(&dismissed),
        [
            ("4".into(), "dismissed".into()),
            ("6".into(), "dismissed".into())
        ]
    );

    // One alert by its id.
    let v = s.ok(&format!("{}/2", alerts_path(&w)), &w.aiko).await;
    assert_eq!((&v["id"], &v["state"]), (&json!("2"), &json!("resolved")));
    for missing in ["99", "0", "02", "x"] {
        let (st, v) = s
            .get(&format!("{}/{missing}", alerts_path(&w)), &w.aiko)
            .await;
        assert_eq!(st, StatusCode::NOT_FOUND, "{missing}: {v}");
    }

    // A cursor is bound to the conditions (`limit` aside, as for every
    // collection) and to the upstream.
    let first = s.ok(&format!("{}?limit=1", alerts_path(&w)), &w.aiko).await;
    let cursor = first["next_cursor"].as_str().unwrap().to_string();
    let rest = s
        .ok(
            &format!("{}?limit=5&cursor={cursor}", alerts_path(&w)),
            &w.aiko,
        )
        .await;
    assert_eq!(rest["items"].as_array().unwrap().len(), 2, "{rest}");
    for other in [
        format!("state=resolved&limit=1&cursor={cursor}"),
        "limit=1&cursor=garbage".to_string(),
    ] {
        let (st, v) = s
            .get(&format!("{}?{other}", alerts_path(&w)), &w.aiko)
            .await;
        assert_eq!(st, StatusCode::BAD_REQUEST, "{other}: {v}");
        assert_eq!(v["error"]["code"], "invalid_cursor");
    }
    let (st, v) = s
        .get(&format!("{}?state=fixed", alerts_path(&w)), &w.aiko)
        .await;
    assert_eq!(
        (st, &v["error"]["code"]),
        (StatusCode::BAD_REQUEST, &json!("invalid"))
    );

    // Every read went to GitHub as the reader, never as aiko's account.
    let reads = gh.requests("GET", "/dependabot/alerts");
    assert!(!reads.is_empty());
    assert!(
        reads.iter().all(|(_, login)| login == "alice-gh"),
        "{reads:?}"
    );
    let answer = s
        .ok(&format!("{}?limit=100", alerts_path(&w)), &w.aiko)
        .await;
    assert!(!answer.to_string().contains(OWNER_TOKEN));

    // A GitHub App reads them with its installation token.
    let key = with_app(&gh);
    let (st, v) = s
        .put(
            "/members/aiko/accounts/github",
            &w.owner,
            app_body(&key.pem, INSTALLATION),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let mut named = json!({"provider": "github", "repository": GH});
    named["reader"] = json!("aiko");
    put_upstream(&w, named).await;
    let since = gh.requests("GET", "/dependabot/alerts").len();
    let (open, _) = all_alerts(&w, "limit=100").await;
    assert_eq!(open.len(), 3);
    let reads = gh.requests("GET", "/dependabot/alerts");
    assert!(
        reads[since..].iter().all(|(_, l)| l == "octo-app[bot]"),
        "{reads:?}"
    );

    // The cursor of an earlier upstream does not continue on another one.
    let first = s.ok(&format!("{}?limit=1", alerts_path(&w)), &w.aiko).await;
    let cursor = first["next_cursor"].as_str().unwrap().to_string();
    gh.repository("octo/other", &w.work);
    put_upstream(
        &w,
        json!({"provider": "github", "repository": "octo/other"}),
    )
    .await;
    let (st, v) = s
        .get(
            &format!("{}?limit=1&cursor={cursor}", alerts_path(&w)),
            &w.aiko,
        )
        .await;
    assert_eq!(
        (st, &v["error"]["code"]),
        (StatusCode::BAD_REQUEST, &json!("invalid_cursor"))
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_failed_read_of_dependency_alerts_is_never_an_empty_list() {
    let (w, gh) = followed().await;
    let s = &w.server;
    set_account(&w, "aiko", AIKO_TOKEN).await;
    gh.alert(1, "open", None);
    let list = alerts_path(&w);
    let one = format!("{list}/1");
    let failed = |st: StatusCode, v: &Value, code: &str| {
        assert_eq!((st, v["error"]["code"].as_str()), (st, Some(code)), "{v}");
        assert!(v.get("items").is_none(), "{v}");
    };

    // The host refuses: what it said and what to check, as the reader only.
    let refused = |status, message| Refusal {
        status,
        headers: vec![],
        message,
    };
    let access = "Dependabot alerts: Read-only";
    let rate_limited = Refusal {
        headers: vec![
            ("x-ratelimit-remaining", "0".into()),
            ("x-ratelimit-reset", "1792483200".into()),
        ],
        ..refused(403, "API rate limit exceeded")
    };
    let cases = [
        (
            refused(403, "Resource not accessible by integration"),
            StatusCode::CONFLICT,
            "upstream_refused",
            vec!["Resource not accessible by integration", access],
        ),
        (
            refused(401, "Bad credentials"),
            StatusCode::CONFLICT,
            "upstream_refused",
            vec!["Bad credentials", access],
        ),
        (
            refused(404, "Not Found"),
            StatusCode::NOT_FOUND,
            "not_found",
            vec!["Not Found", access],
        ),
        (
            rate_limited,
            StatusCode::SERVICE_UNAVAILABLE,
            "unavailable",
            vec!["rate limit", "until 2026-10-20T08:00:00.000Z"],
        ),
        (
            refused(502, "Server Error"),
            StatusCode::SERVICE_UNAVAILABLE,
            "unavailable",
            vec!["502"],
        ),
    ];
    for (refusal, expected, code, words) in cases {
        gh.set(|st| st.refusal = Some(refusal.clone()));
        for path in [&list, &one] {
            let (st, v) = s.get(path, &w.aiko).await;
            assert_eq!(st, expected, "{} {path}: {v}", refusal.status);
            failed(st, &v, code);
            let said = v["error"]["message"].as_str().unwrap();
            assert!(words.iter().all(|w| said.contains(w)), "{said}");
        }
    }
    let reads = gh.requests("GET", "/dependabot/alerts");
    assert!(
        reads.iter().all(|(_, login)| login == "alice-gh"),
        "{reads:?}"
    );
    gh.set(|st| st.refusal = None);
    assert_eq!(s.ok(&list, &w.aiko).await["items"][0]["id"], "1");

    // The reader's credential is not on this machine: nobody else's is used.
    let alice = s.vault_file(|n| n.account("alice", "github"));
    let aside = alice.with_file_name("aside");
    std::fs::rename(&alice, &aside).unwrap();
    let before = gh.requests("GET", "/dependabot/alerts").len();
    let (st, v) = s.get(&list, &w.aiko).await;
    failed(st, &v, "no_account");
    assert_eq!(st, StatusCode::CONFLICT);
    assert_eq!(gh.requests("GET", "/dependabot/alerts").len(), before);
    std::fs::rename(&aside, &alice).unwrap();

    // No upstream: nothing to read alerts of.
    let (st, _) = s
        .delete(&format!("{}/upstream", w.repo_path()), &w.owner)
        .await;
    assert_eq!(st, StatusCode::OK);
    for path in [&list, &one] {
        let (st, v) = s.get(path, &w.aiko).await;
        assert_eq!(st, StatusCode::UNPROCESSABLE_ENTITY, "{v}");
        failed(st, &v, "unsupported");
    }
}

async fn feature_collection(auto: bool) {
    let (w, gh) = followed().await;
    let s = &w.server;
    let parent_ticket = w.ticket("parent").await;
    let parent_ticket_path = format!(
        "{}/tickets/{}",
        w.repo_path(),
        parent_ticket["key"].as_str().unwrap()
    );
    let parent_head = w.push_change("ticket/parent", "parent.txt", "parent");
    let parent = w
        .open_pull(
            "ticket/parent",
            json!([{"url":parent_ticket["url"],"closes":true}]),
        )
        .await;
    let parent_url = format!("{}/pulls/{}", w.repo_path(), parent["number"]);
    let (st, v) = s.patch(&parent_url, &w.owner, json!({"draft":true})).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let (st, ticket) = s
        .post(
            &format!("{}/tickets", w.repo_path()),
            &w.aiko,
            json!({"title":"child","parent":parent_ticket["url"]}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{ticket}");
    let child_head = w.push_change("child", "child.txt", "child");
    let (st, made) = s.post(&format!("{}/pulls", w.repo_path()), &w.aiko,
        json!({"head":"child","base":"ticket/parent","title":"child","tickets":[{"url":ticket["url"],"closes":true}]})).await;
    assert_eq!(st, StatusCode::CREATED, "{made}");
    let p = &made["pull"];
    let child_url = format!("{}/pulls/{}", w.repo_path(), p["number"]);
    let repo = s.ok(&w.repo_path(), &w.owner).await;
    let (st, v) = s.patch(&w.repo_path(), &w.owner, json!({"revision":repo["revision"],"auto_land":auto,"required_approvals":0,"hold_while_failing":true})).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    eventually("feature child pair checked", || async {
        let p = s.ok(&child_url, &w.owner).await;
        p["merged"] == true || p["landing"]["blockers"] == json!([])
    })
    .await;
    if !auto {
        let p = s.ok(&child_url, &w.owner).await;
        assert_eq!(p["landing"]["next"], "owner_merge");
        let (st, v) = s
            .post(
                &format!("{child_url}/merge"),
                &w.owner,
                json!({"expected_head":child_head,"expected_base":parent_head}),
            )
            .await;
        assert_eq!(st, StatusCode::OK, "{v}");
    }
    eventually("child merged internally", || async {
        s.ok(&child_url, &w.owner).await["merged"] == true
    })
    .await;
    assert!(gh.pulls(GH).is_empty());
    let ticket = s
        .ok(
            &format!(
                "{}/tickets/{}",
                w.repo_path(),
                ticket["key"].as_str().unwrap()
            ),
            &w.owner,
        )
        .await;
    assert_eq!(ticket["state"], "closed");
    assert_eq!(ticket["state_reason"], "completed");
    assert_eq!(ticket["lane"], "done");
    assert_eq!(s.ok(&parent_ticket_path, &w.owner).await["state"], "open");
    with_aiko_account(&w).await;
    let pause = auto.then(|| gh.pause_answer("POST", &format!("/repos/{GH}/pulls")));
    let (st, v) = s.patch(&parent_url, &w.owner, json!({"draft":false})).await;
    assert_eq!(st, StatusCode::OK, "{v}");
    if !auto {
        eventually("parent pair checked", || async {
            s.ok(&parent_url, &w.owner).await["landing"]["blockers"] == json!([])
        })
        .await;
        let (st, v) = publish(&w, parent["number"].as_u64().unwrap()).await;
        assert_eq!(st, StatusCode::OK, "{v}");
    }
    if let Some(pause) = pause {
        // The host has created the PR, but Branvil has not received its number yet.
        pause.reached().await;
        assert!(!gh.pulls(GH).is_empty());
        assert!(s.ok(&parent_url, &w.owner).await["upstream"]["number"].is_null());
        drop(pause);
    }
    eventually("parent publication recorded", || async {
        s.ok(&parent_url, &w.owner).await["upstream"]["number"].is_u64()
    })
    .await;
    assert_eq!(s.ok(&parent_ticket_path, &w.owner).await["state"], "open");
    let p = s.ok(&parent_url, &w.owner).await;
    gh.squash_merge(GH, p["upstream"]["number"].as_u64().unwrap());
    refresh(&w).await;
    assert_eq!(s.ok(&parent_url, &w.owner).await["merged"], true);
    assert_eq!(s.ok(&parent_ticket_path, &w.owner).await["state"], "closed");
    assert_eq!(
        git_ok(
            &w.server.data.join("repos/acme/demo.git"),
            &["show", "main:child.txt"]
        ),
        "child"
    );
}
#[tokio::test(flavor = "multi_thread")]
async fn feature_children_merge_locally_before_parent_publication() {
    feature_collection(false).await;
}
#[tokio::test(flavor = "multi_thread")]
async fn feature_children_automerge_locally_before_parent_publication() {
    feature_collection(true).await;
}
