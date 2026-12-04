//! Archived repositories: every change is refused and nothing is written,
//! reads (moved tickets' old addresses and their images included) still
//! answer, the board and the patrol leave them out, and unarchiving restores
//! all of it.

use crate::common::*;
use reqwest::{Method, StatusCode};
use serde_json::{Value, json};

const OTHER: &str = "acme/other";

/// What an archived repository answers to a change route.
/// Enough of a PNG for the upload to take it as one.
const PNG: &[u8] = b"\x89PNG\r\n\x1a\nimage";

enum Expect {
    /// Refused with `409 repo_archived`, sent with this body.
    Refused(Value),
    /// Not a change of the repository (the reason beside it).
    Allowed,
}

/// Every non-GET route under a repository, classified. A new route fails
/// `every_change_route_of_an_archived_repository_is_refused_and_writes_nothing`
/// until it is added here.
fn classification(head: &str, main: &str) -> Vec<(&'static str, &'static str, Expect)> {
    use Expect::*;
    let reaction = json!({"target_id": "x", "reaction": "ack"});
    let merge = json!({"expected_head": head, "expected_base": main});
    vec![
        (
            "patch",
            "/repos/{repo}",
            Refused(json!({"revision": 3, "labels": []})),
        ),
        (
            "post",
            "/repos/{repo}/markdown",
            Allowed, // renders text, stores nothing
        ),
        (
            "post",
            "/repos/{repo}/releases",
            Refused(json!({"sha": main})),
        ),
        (
            "patch",
            "/repos/{repo}/pulls/{number}",
            Refused(json!({"title": "t"})),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/comments",
            Refused(json!({"body": "b"})),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/reviews",
            Refused(json!({"verdict": "approve", "commit": head})),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/threads/{id}/replies",
            Refused(json!({"body": "b"})),
        ),
        (
            "put",
            "/repos/{repo}/pulls/{number}/threads/{id}/resolved",
            Refused(json!({"resolved": true})),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/reactions",
            Refused(reaction.clone()),
        ),
        (
            "delete",
            "/repos/{repo}/pulls/{number}/reactions",
            Refused(reaction.clone()),
        ),
        (
            "put",
            "/repos/{repo}/pulls/{number}/reviewers/{name}",
            Refused(Value::Null),
        ),
        (
            "delete",
            "/repos/{repo}/pulls/{number}/reviewers/{name}",
            Refused(Value::Null),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/merge",
            Refused(merge.clone()),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/close",
            Refused(Value::Null),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/reopen",
            Refused(Value::Null),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/publish",
            Refused(merge),
        ),
        (
            "post",
            "/repos/{repo}/tickets",
            Refused(json!({"title": "t", "body": "b"})),
        ),
        (
            "patch",
            "/repos/{repo}/tickets/{number}",
            Refused(json!({"title": "t"})),
        ),
        (
            "delete",
            "/repos/{repo}/tickets/{number}",
            Refused(Value::Null),
        ),
        ("post", "/repos/{repo}/attachments", Refused(json!({}))),
        (
            "post",
            "/repos/{repo}/tickets/{number}/comments",
            Refused(json!({"body": "b"})),
        ),
        (
            "patch",
            "/repos/{repo}/tickets/{number}/comments/{id}",
            Refused(json!({"body": "b"})),
        ),
        (
            "delete",
            "/repos/{repo}/tickets/{number}/comments/{id}",
            Refused(Value::Null),
        ),
        (
            "post",
            "/repos/{repo}/tickets/{number}/reactions",
            Refused(reaction.clone()),
        ),
        (
            "delete",
            "/repos/{repo}/tickets/{number}/reactions",
            Refused(reaction),
        ),
        (
            "put",
            "/repos/{repo}/tickets/{number}/assignee",
            Refused(json!({"name": "ken"})),
        ),
        (
            "delete",
            "/repos/{repo}/tickets/{number}/assignee",
            Refused(Value::Null),
        ),
        (
            "put",
            "/repos/{repo}/tickets/{number}/board",
            Refused(json!({"lane": "ready"})),
        ),
        (
            "put",
            "/repos/{repo}/tickets/{number}/repository",
            Refused(json!({"repository": OTHER})),
        ),
        ("post", "/repos/{repo}/jobs/{id}/retry", Refused(json!({}))),
        (
            "post",
            "/repos/{repo}/jobs/{id}/cancel",
            Allowed, // stops CI work, starts none
        ),
        (
            "put",
            "/repos/{repo}/upstream",
            Refused(json!({"provider": "github", "repository": "acme/demo"})),
        ),
        ("delete", "/repos/{repo}/upstream", Refused(Value::Null)),
        (
            "post",
            "/repos/{repo}/upstream/refresh",
            Refused(Value::Null),
        ),
    ]
}

/// The members' changes that only the test server routes (the members call
/// `MemberApi` in process).
fn member_only(head: &str) -> Vec<(&'static str, &'static str, Expect)> {
    use Expect::*;
    vec![
        (
            "post",
            "/repos/{repo}/pulls",
            Refused(json!({"head": "topic", "title": "t"})),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/inline-comments",
            Refused(
                json!({"body": "b", "commit": head, "path": "a.txt", "line": 1, "side": "RIGHT"}),
            ),
        ),
        (
            "post",
            "/repos/{repo}/pulls/{number}/checks/yield",
            Allowed, // gives up CI work, starts none
        ),
    ]
}

async fn archive(w: &World, repo: &str, archived: bool) -> Value {
    let path = format!("/repos/{}", encode(repo));
    let revision = w.server.ok(&path, &w.owner).await["revision"].clone();
    let (st, v) = w
        .server
        .patch(
            &path,
            &w.owner,
            json!({"revision": revision, "archived": archived}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    assert_eq!(v["archived"], archived);
    v
}

async fn other_repo(w: &World) {
    let (st, v) = w
        .server
        .post(
            "/repos",
            &w.owner,
            json!({"path": OTHER, "default_branch": "main"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
}

fn database(w: &World) -> std::path::PathBuf {
    w.server.data.join("branvil.redb")
}

#[tokio::test]
async fn every_change_route_of_an_archived_repository_is_refused_and_writes_nothing() {
    let mut w = World::new().await;
    other_repo(&w).await;
    let ticket = w.ticket("Kept").await;
    let number = ticket["key"].as_str().unwrap().to_string();
    let (st, comment) = w
        .server
        .post(
            &format!("{}/tickets/{number}/comments", w.repo_path()),
            &w.aiko,
            json!({"body": "c"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{comment}");
    let main = git_ok(&w.work, &["rev-parse", "HEAD"]);
    // CI work, so that its retry is refused for the archiving alone.
    w.push_change(
        "topic",
        ".guildbotics-ci.toml",
        &crate::ci::pipeline(&["test"]),
    );
    let head = w.push_change("topic", "a.txt", "a\n");
    let pull = w.open_pull("topic", json!([])).await;
    let pull_number = pull["number"].to_string();
    archive(&w, REPO, true).await;
    let report = w
        .server
        .ok(
            &format!("{}/pulls/{pull_number}/checks", w.repo_path()),
            &w.owner,
        )
        .await;
    let attempt = report["checks"][0]["attempt_id"]
        .as_str()
        .unwrap_or_else(|| panic!("no attempt in {report}"))
        .to_string();

    // The routes, as the server declares them, are exactly those classified.
    let table = classification(head.trim(), main.trim());
    let declared: std::collections::BTreeSet<(String, String)> = branvil::route_inventory()
        .into_iter()
        .filter(|(path, r)| r.method != "get" && path.starts_with("/api/v1/repos/{repo}"))
        .map(|(path, r)| (r.method.to_string(), path["/api/v1".len()..].to_string()))
        .collect();
    let classified: std::collections::BTreeSet<(String, String)> = table
        .iter()
        .map(|(m, p, _)| (m.to_string(), p.to_string()))
        .collect();
    assert_eq!(declared, classified);

    // The database as it is with the service stopped, once a start has
    // written what a start writes.
    w.restart(&[]);
    w.server.stop();
    let before = tables(&database(&w));
    w.restart(&[]);
    let comment_id = comment["id"].as_str().unwrap();
    for (method, path, expect) in table.into_iter().chain(member_only(head.trim())) {
        let Expect::Refused(body) = expect else {
            continue;
        };
        let number = if path.contains("/pulls/") {
            &pull_number
        } else {
            &number
        };
        let id = if path.contains("/comments/") {
            comment_id
        } else {
            &attempt
        };
        let url = path
            .replace("{repo}", &encode(REPO))
            .replace("{number}", number)
            .replace("{id}", id)
            .replace("{name}", "ken");
        let method = Method::from_bytes(method.to_uppercase().as_bytes()).unwrap();
        let (st, v) = if path.ends_with("/attachments") {
            // An image, so that only the archiving refuses it.
            let resp = w
                .server
                .http
                .post(format!("{}/api/v1{url}", w.server.url))
                .bearer_auth(&w.owner)
                .body(PNG.to_vec())
                .send()
                .await
                .unwrap();
            (resp.status(), resp.json().await.unwrap())
        } else {
            let body = (!body.is_null()).then_some(body);
            w.server.call(method.clone(), &url, &w.owner, body).await
        };
        assert_eq!(st, StatusCode::CONFLICT, "{method} {path}: {v}");
        assert_eq!(v["error"]["code"], "repo_archived", "{method} {path}: {v}");
        assert!(
            v["error"]["message"].as_str().unwrap().contains(REPO),
            "{method} {path}: {v}"
        );
    }
    // A push is refused by the server's hook, with the reason.
    std::fs::write(w.work.join("late.txt"), "late\n").unwrap();
    git_ok(&w.work, &["add", "late.txt"]);
    git_ok(&w.work, &["commit", "-qm", "late"]);
    let out = git_as(
        &w.work,
        "aiko",
        &w.aiko,
        &["push", "origin", "HEAD:refs/heads/late"],
    );
    assert!(!out.status.success());
    assert!(
        String::from_utf8_lossy(&out.stderr).contains(&format!("Repository {REPO} is archived")),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    w.server.stop();
    let after = tables(&database(&w));
    // Only the tokens' last use is recorded.
    let changed: Vec<_> = before
        .iter()
        .filter(|(name, rows)| *name != "tokens" && after.get(*name) != Some(rows))
        .map(|(name, _)| name.clone())
        .collect();
    assert_eq!(changed, Vec::<String>::new());
    assert_eq!(after.len(), before.len());
}

#[tokio::test]
async fn an_archived_repository_still_reads_and_unarchiving_restores_changes() {
    let w = World::new().await;
    other_repo(&w).await;
    let s = &w.server;
    // An image uploaded to the repository, and its ticket moved out of it.
    let resp = s
        .http
        .post(format!(
            "{}/api/v1/repos/{}/attachments?name=shot.png",
            s.url,
            encode(REPO)
        ))
        .bearer_auth(&w.aiko)
        .body(PNG.to_vec())
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::CREATED);
    let image: Value = resp.json().await.unwrap();
    let image_url = image["url"].as_str().unwrap().to_string();
    let (st, moved) = s
        .post(
            &format!("{}/tickets", w.repo_path()),
            &w.aiko,
            json!({"title": "Moved", "body": format!("![shot]({image_url})")}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{moved}");
    let old_key = moved["key"].as_str().unwrap().to_string();
    let (st, v) = s
        .put(
            &format!("{}/tickets/{old_key}/repository", w.repo_path()),
            &w.aiko,
            json!({"repository": OTHER}),
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let new_url = v["ticket"]["url"].clone();
    let (st, kept) = s
        .post(
            &format!("{}/tickets", w.repo_path()),
            &w.aiko,
            json!({"title": "Kept", "body": "b", "lane": "ready"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{kept}");
    let kept_path = format!(
        "{}/tickets/{}",
        w.repo_path(),
        kept["key"].as_str().unwrap()
    );
    let (st, active) = s
        .post(
            &format!("/repos/{}/tickets", encode(OTHER)),
            &w.aiko,
            json!({"title": "Active", "body": "b"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{active}");
    archive(&w, REPO, true).await;

    // Reads: the repository, its ticket, the moved ticket by its old
    // address, and the image the moved ticket shows.
    assert_eq!(s.ok(&w.repo_path(), &w.ken).await["archived"], true);
    assert_eq!(s.ok(&kept_path, &w.ken).await["title"], "Kept");
    let old = s
        .ok(&format!("{}/tickets/{old_key}", w.repo_path()), &w.ken)
        .await;
    assert_eq!(old["url"], new_url);
    let resp = s
        .http
        .get(format!("{}{image_url}", s.url))
        .bearer_auth(&w.ken)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    // The moved ticket changes in the repository it is in now, by its old
    // address too.
    let (st, v) = s
        .post(
            &format!("{}/tickets/{old_key}/comments", w.repo_path()),
            &w.aiko,
            json!({"body": "still active"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{v}");
    // No ticket moves into it.
    let (st, v) = s
        .put(
            &format!(
                "/repos/{}/tickets/{}/repository",
                encode(OTHER),
                active["key"].as_str().unwrap()
            ),
            &w.aiko,
            json!({"repository": REPO}),
        )
        .await;
    assert_eq!(st, StatusCode::CONFLICT, "{v}");
    assert_eq!(v["error"]["code"], "repo_archived");

    archive(&w, REPO, false).await;
    let (st, v) = s
        .patch(&kept_path, &w.aiko, json!({"title": "Changed"}))
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    w.ticket("New").await;
}

#[tokio::test]
async fn the_board_and_the_patrol_leave_archived_repositories_out() {
    let w = World::new().await;
    let s = &w.server;
    let (st, t) = s
        .post(
            &format!("{}/tickets", w.repo_path()),
            &w.owner,
            json!({"title": "Mine", "body": "@ken look", "lane": "ready", "assignee": "ken"}),
        )
        .await;
    assert_eq!(st, StatusCode::CREATED, "{t}");
    w.push_change("topic", "a.txt", "a\n");
    let pull = w.open_pull("topic", json!([])).await;
    let (st, v) = s
        .put(
            &format!("{}/pulls/{}/reviewers/ken", w.repo_path(), pull["number"]),
            &w.aiko,
            Value::Null,
        )
        .await;
    assert_eq!(st, StatusCode::OK, "{v}");
    let cards = format!("/workspaces/{WS}/board/cards?lane=ready&assignee=me");
    let mentions = format!("/workspaces/{WS}/tickets?mentions=me");
    let patrol = "/pulls?involves=me&state=open";
    let count = |v: &Value| v["items"].as_array().unwrap().len();
    let listed = async |path: &str| count(&s.ok(path, &w.ken).await);
    assert_eq!(listed(&cards).await, 1);
    assert_eq!(listed(&mentions).await, 1);
    assert_eq!(listed(patrol).await, 1);
    archive(&w, REPO, true).await;
    assert_eq!(listed(&cards).await, 0);
    assert_eq!(listed(&mentions).await, 0);
    assert_eq!(listed(patrol).await, 0);
    // The repository's own lists still show them.
    assert_eq!(listed(&format!("{}/pulls", w.repo_path())).await, 1);
    archive(&w, REPO, false).await;
    assert_eq!(listed(&cards).await, 1);
    assert_eq!(listed(&mentions).await, 1);
    assert_eq!(listed(patrol).await, 1);
}
