//! The fixture of this build's stored format, schema version 58, which the Go
//! build converts into its own store: a backup whose database has records in
//! every table, the listing of those records (`tables.json`), and the owner's
//! reads of the service that wrote it (`api.json`). `write_schema_58_fixture`
//! writes it; the tests here check that the committed files still agree.

use crate::ci::{DIGEST, Runner, eventually, land, pipeline, required_pipeline, sync_main};
use crate::common;

use common::*;
use serde_json::{Value, json};
use std::path::Path;

/// The owner's reads kept in `api.json`, after the fixture's flows.
const READS: &[&str] = &[
    "/me",
    "/members",
    "/workspaces",
    "/repos",
    "/repos/acme%2Fdemo",
    "/repos/acme%2Fdemo/tickets",
    "/repos/acme%2Fdemo/tickets/1",
    "/repos/acme%2Fdemo/tickets/1/comments",
    "/repos/acme%2Fdemo/pulls",
    "/repos/acme%2Fdemo/pulls/1",
    "/repos/acme%2Fdemo/pulls/1/checks",
    "/repos/acme%2Fdemo/pulls/1/activity",
    "/repos/acme%2Fdemo/pulls/3/checks",
    "/repos/acme%2Fdemo/verification",
    "/repos/acme%2Fdemo/releases",
    "/repos/acme%2Fdemo/test-failures?name=suite%3A%3Acase",
    "/repos/acme%2Fops/verification",
    "/repos/acme%2Fops/tickets/1",
    "/repos/acme%2Fother/tickets",
];

fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}

/// `tables` as `tables.json` keeps it: every entry a pair of hex strings, one
/// entry per line.
fn listing(tables: &Tables) -> String {
    let mut out = String::from("{");
    for (n, (name, rows)) in tables.iter().enumerate() {
        out.push_str(if n == 0 { "\n" } else { ",\n" });
        out.push_str(&format!("  {}: [", json!(name)));
        for (i, (k, v)) in rows.iter().enumerate() {
            out.push_str(if i == 0 { "\n" } else { ",\n" });
            out.push_str(&format!("    [\"{}\", \"{}\"]", hex(k), hex(v)));
        }
        out.push_str(if rows.is_empty() { "]" } else { "\n  ]" });
    }
    out.push_str("\n}\n");
    out
}

/// A key of strings, as the store encodes it (none of them holds a NUL).
fn key(parts: &[&str]) -> Vec<u8> {
    parts
        .iter()
        .flat_map(|part| part.bytes().chain([0, 1]))
        .collect()
}

async fn created(s: &Server, path: &str, token: &str, body: Value) -> Value {
    let (status, v) = s.post(path, token, body).await;
    assert_eq!(status, 201, "{path}: {v}");
    v
}

async fn finish_with_resources(runner: &Runner, c: &Value, conclusion: &str) {
    let phase = json!({"disk_write_bytes": 0, "cpu_time_ms": 250,
        "host_cpu_average_bps": 2000, "host_cpu_peak_bps": 3500});
    let mut body = json!({"lease": c["lease"], "conclusion": conclusion,
        "details": format!("scripted {conclusion}"), "image_digest": DIGEST,
        "resources": {"restore": phase, "commands": phase, "save": phase,
            "guest_peak_memory_mib": 32}});
    if c["job"]["name"] == "test" && conclusion == "success" {
        body["release_points"] = json!(["storage format 57 → 58"]);
    }
    let (status, v) = runner.post(c, "finish", body).await;
    assert_eq!(status, 200, "{v}");
}

/// Pushes the commits of `work` on `branch` of `repo` as the owner.
fn push(w: &World, work: &Path, repo: &str, branch: &str) -> String {
    git_as_ok(
        work,
        "alice",
        &w.owner_git,
        &["push", "-q", &w.server.remote(repo), branch],
    );
    git_ok(work, &["rev-parse", branch])
}

fn commit(work: &Path, file: &str, content: &str) {
    std::fs::write(work.join(file), content).unwrap();
    git_ok(work, &["add", file]);
    git_ok(work, &["commit", "-qm", &format!("change {file}")]);
}

/// A repository of the workspace with its own clone under the test directory.
async fn repository(w: &World, path: &str) -> std::path::PathBuf {
    created(
        &w.server,
        "/repos",
        &w.owner,
        json!({"path": path, "default_branch": "main", "labels": []}),
    )
    .await;
    let work = w.dir.path().join(path.replace('/', "-"));
    std::fs::create_dir(&work).unwrap();
    git_ok(&work, &["init", "-q", "-b", "main"]);
    work
}

/// Writes `tests/fixtures/schema-58` from the flows below, which leave a
/// record in every table. Two tables keep nothing at a clean stop, so their
/// records are added to the backup's database afterwards: the journal entry
/// of a merge cut short by a crash (taken from that crash), and a failed
/// verification still waiting for its repair ticket on an archived repository.
#[tokio::test]
#[ignore = "writes the fixture; run it alone when this build's stored format changes"]
async fn write_schema_58_fixture() {
    use sha2::Digest as _;
    use std::io::Write;

    let mut w = World::with_config(|data| {
        let config = data.join("config.toml");
        let text = std::fs::read_to_string(&config).unwrap_or_default();
        // CI files are kept for a century, so that no read of the fixture
        // depends on when it runs.
        std::fs::write(
            config,
            format!("[storage]\ncache_size_mib = 32\n{text}\n[ci]\nretention_days = 36500\nartifact_retention_days = 36500\n"),
        )
        .unwrap();
    })
    .await;
    let repo = w.repo_path();
    let tickets = format!("{repo}/tickets");

    // Members, tickets and their relations.
    let s = &w.server;
    let avatar = s
        .http
        .put(format!("{}/api/v1/members/aiko/avatar", s.url))
        .bearer_auth(&w.owner)
        .header("content-type", "application/octet-stream")
        // Longer than a page: redb stores it on a page of a higher order.
        .body([b"\x89PNG\r\n\x1a\n".as_slice(), &[7; 12 << 10]].concat())
        .send()
        .await
        .unwrap();
    assert_eq!(avatar.status(), 200);
    let shot = s
        .http
        .post(format!("{}/api/v1{repo}/attachments?name=shot.png", s.url))
        .bearer_auth(&w.aiko)
        .header("content-type", "image/png")
        .body(b"\x89PNG\r\n\x1a\nshot".to_vec())
        .send()
        .await
        .unwrap();
    assert_eq!(shot.status(), 201);
    let shot: Value = shot.json().await.unwrap();
    let started = created(
        s,
        &tickets,
        &w.aiko,
        json!({"title": "Started", "labels": ["bug"],
            "body": format!("@ken the screen: ![shot]({})", shot["url"].as_str().unwrap())}),
    )
    .await;
    let (status, v) = s
        .put(
            &format!("{tickets}/1/board"),
            &w.aiko,
            json!({"lane": "in_progress"}),
        )
        .await;
    assert_eq!(status, 200, "{v}");
    created(
        s,
        &format!("{tickets}/1/comments"),
        &w.ken,
        json!({"body": "@aiko noted"}),
    )
    .await;
    let closed = w.ticket("Closed").await;
    let (status, v) = s
        .patch(
            &format!("{tickets}/{}", closed["key"].as_str().unwrap()),
            &w.aiko,
            json!({"state": "closed", "state_reason": "completed"}),
        )
        .await;
    assert_eq!(status, 200, "{v}");
    created(
        s,
        &tickets,
        &w.aiko,
        json!({"title": "Child", "parent": started["url"], "blocked_by": [closed["url"]]}),
    )
    .await;
    let once = s
        .http
        .post(format!("{}/api/v1{tickets}", s.url))
        .bearer_auth(&w.aiko)
        .header("Idempotency-Key", "fixture-once")
        .json(&json!({"title": "Once"}))
        .send()
        .await
        .unwrap();
    assert_eq!(once.status(), 201);
    created(s, "/repos", &w.owner, json!({"path": "acme/other"})).await;
    let moved = w.ticket("Moved").await;
    let (status, v) = s
        .put(
            &format!("{tickets}/{}/repository", moved["key"].as_str().unwrap()),
            &w.aiko,
            json!({"repository": "acme/other"}),
        )
        .await;
    assert_eq!(status, 200, "{v}");

    // Pull request 1, with a review, a comment and an inline thread; a merge
    // of it cut short by a crash leaves its journal entry, which the next
    // start drops.
    let head = w.push_change("feature", "f.txt", "one\n");
    let p = w
        .open_pull("feature", json!([{"url": started["url"], "closes": true}]))
        .await;
    let pull = format!("{repo}/pulls/{}", p["number"]);
    created(
        s,
        &format!("{pull}/reviews"),
        &w.ken,
        json!({"verdict": "approve", "body": "fine", "commit": head}),
    )
    .await;
    created(
        s,
        &format!("{pull}/comments"),
        &w.aiko,
        json!({"body": "ready"}),
    )
    .await;
    let thread = created(
        s,
        &format!("{pull}/inline-comments"),
        &w.ken,
        json!({"body": "here", "commit": head, "path": "f.txt", "line": 1, "side": "RIGHT"}),
    )
    .await;
    created(
        s,
        &format!("{pull}/threads/{}/replies", thread["id"].as_str().unwrap()),
        &w.aiko,
        json!({"body": "done"}),
    )
    .await;
    w.restart(&[("GUILDBOTICS_FAILPOINT", "merge_before_update_ref")]);
    let _ = w
        .server
        .http
        .post(format!("{}/api/v1{pull}/merge", w.server.url))
        .bearer_auth(&w.owner)
        .json(&json!({"expected_head": head, "expected_base": p["base_sha"]}))
        .send()
        .await;
    assert!(!w.server.wait_exit().success());
    let journal = tables(&w.server.data.join("branvil.redb"))["ref_journal"].clone();
    assert_eq!(journal.len(), 1);
    w.restart(&[]);

    // CI on acme/demo: a pipeline landed and verified on main (with a
    // release point, the inputs of a job with paths and the memory it used),
    // a release of it, and pull request 3 whose test fails with a report.
    let s = &w.server;
    let runner = Runner::new(&w, "runner1").await;
    let ci = format!(
        "{}{}paths=['src/**']\n",
        required_pipeline(&["test"]),
        pipeline(&["lint"])
    );
    let setup = land(
        &w,
        "setup",
        &[("src/a.txt", "a"), (".guildbotics-ci.toml", &ci)],
        None,
    )
    .await;
    let verification = format!("{repo}/verification");
    eventually("main is verified", || async {
        if let Some(c) = runner.claim().await {
            finish_with_resources(&runner, &c, "success").await;
        }
        s.ok(&verification, &w.owner).await["state"] == "verified"
    })
    .await;
    let (status, v) = s
        .post(&format!("{repo}/releases"), &w.owner, json!({"sha": setup}))
        .await;
    assert_eq!(status, 200, "{v}");
    let settings = s.ok(&repo, &w.owner).await;
    let (status, v) = s
        .patch(
            &repo,
            &w.owner,
            json!({"revision": settings["revision"], "responder": "aiko"}),
        )
        .await;
    assert_eq!(status, 200, "{v}");
    sync_main(&w);
    let reported = ci.replace(
        "name = \"test\"\n",
        "name = \"test\"\nartifacts = [{name = 'results', paths = ['out/junit.xml'], junit = 'out/junit.xml'}]\n",
    );
    std::fs::write(w.work.join(".guildbotics-ci.toml"), &reported).unwrap();
    git_ok(&w.work, &["add", ".guildbotics-ci.toml"]);
    let failing = w.push_change("reported", "src/b.txt", "b");
    let p3 = w.open_pull("reported", json!([])).await;
    assert_eq!(p3["number"], 3);
    for _ in 0..2 {
        let c = runner.claim_head(&failing).await;
        if c["job"]["name"] != "test" {
            finish_with_resources(&runner, &c, "success").await;
            continue;
        }
        let mut zip = zip::ZipWriter::new(std::io::Cursor::new(Vec::new()));
        zip.start_file("out/junit.xml", zip::write::SimpleFileOptions::default())
            .unwrap();
        zip.write_all(b"<testsuite><testcase name='suite::case'><failure/></testcase></testsuite>")
            .unwrap();
        let archive = zip.finish().unwrap().into_inner();
        let (status, _) = runner
            .raw(reqwest::Method::PUT, &c, "artifacts/results", archive)
            .await;
        assert_eq!(status, 200);
        finish_with_resources(&runner, &c, "failure").await;
    }

    // acme/ops: a verified base, then a main that fails every retry, which
    // opens a repair ticket (its notice unsent: no webhook) and queues a
    // narrowing probe at the base, left queued.
    let ops = "acme/ops";
    let work = repository(&w, ops).await;
    commit(&work, ".guildbotics-ci.toml", &pipeline(&["verify"]));
    let base = push(&w, &work, ops, "main");
    let c = runner.claim_head(&base).await;
    finish_with_resources(&runner, &c, "success").await;
    let ops_verification = format!("/repos/{}/verification", encode(ops));
    eventually("acme/ops is verified", || async {
        s.ok(&ops_verification, &w.owner).await["state"] == "verified"
    })
    .await;
    git_ok(&work, &["checkout", "-qb", "probe-head"]);
    commit(&work, "changed.txt", "changed");
    push(&w, &work, ops, "probe-head");
    let ops_pulls = format!("/repos/{}/pulls", encode(ops));
    let probe_pull = created(
        s,
        &ops_pulls,
        &w.owner,
        json!({"title": "probe test", "head": "probe-head", "base": "main"}),
    )
    .await;
    let probe_pull = &probe_pull["pull"];
    created(
        s,
        &format!("{ops_pulls}/1/reviews"),
        &w.aiko,
        json!({"verdict": "approve", "commit": probe_pull["head_sha"]}),
    )
    .await;
    let (status, v) = s
        .post(
            &format!("{ops_pulls}/1/merge"),
            &w.owner,
            json!({"expected_head": probe_pull["head_sha"], "expected_base": probe_pull["base_sha"]}),
        )
        .await;
    assert_eq!(status, 200, "{v}");
    let alternate = Runner::new(&w, "runner2").await;
    for r in [&runner, &alternate].into_iter().cycle().take(4) {
        let c = r.next_claim().await;
        finish_with_resources(r, &c, "failure").await;
    }
    let repair = format!("/repos/{}/tickets/1", encode(ops));
    eventually("the repair ticket", || async {
        s.get(&repair, &w.owner).await.0 == 200
    })
    .await;

    // acme/archive: archived, so a failed verification of it stays pending.
    let archive = "acme/archive";
    let work = repository(&w, archive).await;
    commit(&work, "kept.txt", "kept");
    let archived_main = push(&w, &work, archive, "main");
    let archive_path = format!("/repos/{}", encode(archive));
    let settings = s.ok(&archive_path, &w.owner).await;
    let (status, v) = s
        .patch(
            &archive_path,
            &w.owner,
            json!({"revision": settings["revision"], "archived": true}),
        )
        .await;
    assert_eq!(status, 200, "{v}");

    // Pull request 4 queues its test; with room for one job, pull request 5
    // waits for its two; a runner then holds the oldest queued job.
    sync_main(&w);
    w.push_change("queued", "notes.md", "queued");
    w.open_pull("queued", json!([])).await;
    set_ci_config_queue_max(&w.server.data);
    w.restart(&[]);
    let runner = Runner::new(&w, "runner3").await;
    sync_main(&w);
    w.push_change("waiting", "src/c.txt", "waits");
    w.open_pull("waiting", json!([])).await;
    let s = &w.server;
    eventually("pull request 1 has its landing state", || async {
        s.ok(&format!("{repo}/pulls/1"), &w.owner).await["landing"]["head_sha"] == head
    })
    .await;
    let held = runner.next_claim().await;
    assert!(held["attempt_id"].is_string());

    // The backup, the owner's reads, and the two records added to it.
    let dir = schema_58();
    let backup = dir.join("backup");
    if backup.exists() {
        std::fs::remove_dir_all(&backup).unwrap();
    }
    let (status, v) = s
        .post("/admin/backup", &w.owner, json!({"to": backup}))
        .await;
    assert_eq!(status, 200, "{v}");
    let mut reads = serde_json::Map::new();
    for path in READS {
        reads.insert(path.to_string(), s.ok(path, &w.owner).await);
    }
    std::fs::write(
        dir.join("api.json"),
        serde_json::to_string_pretty(&reads).unwrap() + "\n",
    )
    .unwrap();
    w.server.stop();
    let db = backup.join("branvil.redb");
    let archived_id = records(&db, "repos")
        .into_iter()
        .find(|r| r["path"] == archive)
        .unwrap()["id"]
        .as_str()
        .unwrap()
        .to_owned();
    let pending = format!(
        r#"{{"repo":"{archived_id}","branch":null,"sha":"{archived_main}","failures":[{{"name":"verify","attempt_id":null,"details":"scripted failure"}}]}}"#
    );
    {
        let database = redb::Database::open(&db).unwrap();
        let txn = database.begin_write().unwrap();
        for (table, k, v) in [
            ("ref_journal", journal[0].0.clone(), journal[0].1.clone()),
            (
                "repair_pending",
                key(&[&archived_id, &archived_main]),
                pending.into_bytes(),
            ),
        ] {
            let mut t = txn
                .open_table(redb::TableDefinition::<&[u8], &[u8]>::new(table))
                .unwrap();
            t.insert(k.as_slice(), v.as_slice()).unwrap();
        }
        txn.commit().unwrap();
    }
    let listed = tables(&db);
    let empty: Vec<_> = listed.iter().filter(|(_, rows)| rows.is_empty()).collect();
    assert!(empty.is_empty(), "tables without records: {empty:?}");
    let manifest_path = backup.join("manifest.json");
    let mut manifest: Value =
        serde_json::from_slice(&std::fs::read(&manifest_path).unwrap()).unwrap();
    for (name, rows) in &listed {
        manifest["tables"][name] = json!(rows.len());
    }
    let bytes = std::fs::read(&db).unwrap();
    for f in manifest["files"].as_array_mut().unwrap() {
        if f["path"] == "branvil.redb" {
            f["bytes"] = json!(bytes.len());
            f["sha256"] = json!(hex(&sha2::Sha256::digest(&bytes)));
        }
    }
    std::fs::write(
        &manifest_path,
        serde_json::to_string_pretty(&manifest).unwrap(),
    )
    .unwrap();
    std::fs::write(dir.join("tables.json"), listing(&listed)).unwrap();
}

/// Adds `queue_max = 1` to the `[ci]` table, the configuration's last.
fn set_ci_config_queue_max(data: &Path) {
    let path = data.join("config.toml");
    let text = std::fs::read_to_string(&path).unwrap();
    std::fs::write(path, format!("{text}queue_max = 1\n")).unwrap();
}

/// The committed backup's database holds exactly what `tables.json` lists.
#[test]
fn the_schema_58_fixture_holds_its_listing() {
    let copy = tempfile::tempdir().unwrap();
    let db = copy.path().join("branvil.redb");
    std::fs::copy(schema_58().join("backup/branvil.redb"), &db).unwrap();
    let listed = std::fs::read_to_string(schema_58().join("tables.json")).unwrap();
    assert!(listing(&tables(&db)) == listed, "tables.json differs");
}
