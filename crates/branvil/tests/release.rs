//! Releases over HTTP and Git: who may make one, and that none is pushed.
use crate::common::*;
use serde_json::json;

#[tokio::test]
async fn only_the_owner_releases_and_release_tags_are_never_pushed() {
    let w = World::new().await;
    let main = git_as_ok(
        &w.work,
        "aiko",
        &w.aiko,
        &["ls-remote", "origin", "refs/heads/main"],
    );
    let main = main.split_whitespace().next().unwrap().to_owned();
    let feature = w.push_change("feature", "a.txt", "a");
    let path = format!("{}/releases", w.repo_path());
    let view = w.server.ok(&path, &w.aiko).await;
    assert_eq!(view["tag_prefix"], "release/");
    assert_eq!(view["releases"], json!([]));
    assert!(view["next_name"].as_str().unwrap().starts_with("release/"));

    assert_api_error(
        w.server.get(&format!("{path}?since=main"), &w.owner).await,
        400,
        "invalid",
        "release cursor",
    );
    assert_api_error(
        w.server
            .post(&path, &w.owner, json!({"sha": main, "name": "two words"}))
            .await,
        400,
        "invalid",
        "release name",
    );
    let body = json!({"sha": main});
    let (status, e) = w.server.post(&path, &w.aiko, body.clone()).await;
    assert_eq!(status, 403, "{e}");
    // A main without a pipeline passes its verification, and has no release jobs.
    let (status, made) = w.server.post(&path, &w.owner, body.clone()).await;
    assert_eq!(status, 200, "{made}");
    let tag = made["releases"][0]["name"].as_str().unwrap().to_owned();
    assert_eq!(tag, view["next_name"].as_str().unwrap());
    assert_eq!(made["releases"][0]["sha"], main.as_str());
    assert_eq!(made["points"], json!([]));
    let tags = git_as_ok(
        &w.work,
        "aiko",
        &w.aiko,
        &["ls-remote", "origin", "refs/tags/*"],
    );
    assert_eq!(tags.trim(), format!("{main}\trefs/tags/{tag}"));
    for sha in [main, feature] {
        let response = w.server.post(&path, &w.owner, json!({"sha": sha})).await;
        assert_api_error(response, 409, "release_not_newer", "non-release commit");
    }
    let (status, e) = w.server.post(&path, &w.owner, json!({"sha": "main"})).await;
    assert_eq!(status, 400, "{e}");

    // Not even the owner pushes a release tag; other tags keep their rules.
    for (member, token) in [("alice", &w.owner_git), ("aiko", &w.aiko)] {
        let out = git_as(
            &w.work,
            member,
            token,
            &["push", "-q", "origin", "HEAD:refs/tags/release/by-hand"],
        );
        assert!(!out.status.success(), "{member}");
        let said = String::from_utf8_lossy(&out.stderr);
        assert!(said.contains("is a release tag"), "{said}");
    }
    git_as_ok(
        &w.work,
        "aiko",
        &w.aiko,
        &["push", "-q", "origin", "HEAD:refs/tags/v1"],
    );
}

#[tokio::test]
async fn a_release_point_a_runner_reports_holds_back_newer_commits() {
    use crate::ci::{Runner, eventually, land, pipeline};
    let w = World::new().await;
    let runner = Runner::new(&w, "points-runner").await;
    let raised = land(
        &w,
        "raise",
        &[(".guildbotics-ci.toml", &pipeline(&["schema"]))],
        None,
    )
    .await;
    let c = runner.claim_head(&raised).await;
    let releases = format!("{}/releases", w.repo_path());
    assert_api_error(
        w.server
            .post(&releases, &w.owner, json!({"sha": raised}))
            .await,
        409,
        "release_not_verified",
        "a commit still running verification",
    );
    let (status, finished) = runner
        .post(
            &c,
            "finish",
            json!({"lease": c["lease"], "conclusion": "success",
                "image_digest": crate::ci::DIGEST,
                "release_points": ["storage format 47 → 48"]}),
        )
        .await;
    assert_eq!(status, 200, "{finished}");
    eventually("the verified release point", || async {
        w.server.ok(&releases, &w.owner).await["points"]
            == json!([{"sha": raised, "notes": [{"job": "schema",
                "attempt_id": c["attempt_id"], "message": "storage format 47 → 48"}]}])
    })
    .await;
    let newer = land(&w, "later", &[("later.txt", "later")], None).await;
    let attempt = runner.claim_head(&newer).await;
    assert_eq!(runner.finish(&attempt, "success").await.0, 200);
    let verification = format!("{}/verification", w.repo_path());
    eventually("the later commit is verified", || async {
        w.server.ok(&verification, &w.owner).await["latest_verified"]["sha"] == newer
    })
    .await;

    let publish = |sha: &str, name: &str| {
        w.server
            .post(&releases, &w.owner, json!({"sha": sha, "name": name}))
    };
    let too_early = publish(&newer, "first").await;
    assert_api_error(too_early, 409, "release_point_first", "release order");
    let (status, made) = publish(&raised, "first").await;
    assert_eq!(status, 200, "{made}");
    assert_eq!(made["points"], json!([]));
    let duplicate = publish(&newer, "first").await;
    assert_api_error(duplicate, 409, "release_tag_exists", "used release name");

    let broken = w.push_change(
        "broken-rule",
        ".guildbotics-ci.toml",
        "[release]\nschedule=['noon']\n",
    );
    let repo = w.server.ok(&w.repo_path(), &w.owner).await;
    let (status, changed) = w
        .server
        .patch(
            &w.repo_path(),
            &w.owner,
            json!({"revision": repo["revision"], "default_branch": "broken-rule"}),
        )
        .await;
    assert_eq!(status, 200, "{changed}");
    let invalid_rule = publish(&broken, "next").await;
    assert_api_error(
        invalid_rule,
        409,
        "release_pipeline_invalid",
        "invalid release rule",
    );
}
