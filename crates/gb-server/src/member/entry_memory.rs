//! Memory documents through `member memory` and `member context`: their
//! lifecycle, masking, policy approval, device recency and audit journal,
//! observed in the replies and in the workspace's saved documents.
use super::entry_support::*;
use super::tests::fixture;
use super::*;
use gb_environment::broker::Result as Answer;

fn documents(native: &Native) -> PathBuf {
    native.workspace.join(".guildbotics/state/documents")
}
async fn memory(native: &Native, command: &str, args: &[&str], stdin: &str) -> Answer {
    let mut arguments = vec!["memory", command, "--person", "aiko"];
    arguments.extend(args);
    if !stdin.is_empty() {
        arguments.push("--content-stdin");
    }
    hub(native, &arguments, stdin).await
}
async fn record(native: &Native, args: &[&str], body: &str) -> String {
    ok(&memory(native, "record", args, body).await)["doc_id"]
        .as_str()
        .unwrap()
        .to_owned()
}
async fn get(native: &Native, id: &str) -> Value {
    ok(&memory(native, "get", &["--id", id], "").await)
}
async fn context(native: &Native) -> Value {
    ok(&hub(
        native,
        &["context", "--person", "aiko", "--format", "json"],
        "",
    )
    .await)["memory"]
        .clone()
}
/// A refusal of the memory command: nothing on stdout, and a failure exit.
fn failed(answer: &Answer) {
    assert_ne!(answer.exit_code, 0, "{}", answer.stdout);
    assert!(answer.stdout.is_empty(), "{}", answer.stdout);
}
fn device(native: &Native) -> String {
    let identity: Value =
        serde_json::from_slice(&std::fs::read(native.data.join("device.json")).unwrap()).unwrap();
    identity["device_id"].as_str().unwrap().to_owned()
}
/// The rows of this device's memory audit journal.
fn audit(native: &Native) -> Vec<Value> {
    std::fs::read_to_string(
        documents(native)
            .join("memory_events")
            .join(format!("{}.jsonl", device(native))),
    )
    .unwrap()
    .lines()
    .map(|line| serde_json::from_str(line).unwrap())
    .collect()
}
fn files(path: &Path) -> Vec<PathBuf> {
    let mut found = vec![];
    for entry in std::fs::read_dir(path).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            found.extend(files(&path));
        } else {
            found.push(path);
        }
    }
    found
}
fn digest(context: &Value) -> Vec<&str> {
    context["digest"]
        .as_array()
        .unwrap()
        .iter()
        .map(|d| d["doc_id"].as_str().unwrap())
        .collect()
}
const RULES: &str = "---\ndigest_n: 99\n---\nrules";
const POLICY: &[&str] = &[
    "--title",
    "Policy",
    "--kind",
    "policy",
    "--set",
    "digest_n=1",
];

#[tokio::test]
async fn documents_are_masked_found_ordered_by_use_promoted_and_archived() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    secret(&native, "TEST_SENTINEL", "a-secret-value-123");
    let first = record(&native, &["--title", "First"], "alpha a-secret-value-123").await;
    assert_eq!(get(&native, &first).await["body"], "alpha ***");
    let second = record(&native, &["--title", "Second"], "βήτα").await;
    let recall = |queries: &'static [&'static str]| {
        let native = native.clone();
        async move {
            let mut args = vec![];
            for query in queries {
                if *query == "--meta-only" {
                    args.push(*query);
                } else {
                    args.extend(["--query", *query]);
                }
            }
            ok(&memory(&native, "recall", &args, "").await)["results"].clone()
        }
    };
    // Without a query every document is a hit, with no snippet, up to the limit.
    let all = recall(&[]).await;
    assert_eq!(all.as_array().unwrap().len(), 2);
    assert!(
        all.as_array()
            .unwrap()
            .iter()
            .all(|hit| hit.get("snippet").is_none())
    );
    assert_eq!(
        ok(&memory(&native, "recall", &["--limit", "1"], "").await)["results"]
            .as_array()
            .unwrap()
            .len(),
        1
    );
    assert_eq!(recall(&[" ", "ALPHA"]).await[0]["doc_id"], first.as_str());
    assert_eq!(recall(&["ALPHA", "--meta-only"]).await, json!([]));
    assert_eq!(recall(&["ΒΉΤΑ"]).await[0]["doc_id"], second.as_str());
    ok(&memory(
        &native,
        "update",
        &[
            "--id",
            &first,
            "--add-keyword",
            "fixed",
            "--add-keyword",
            "fixed",
        ],
        "fixed",
    )
    .await);
    assert_eq!(
        get(&native, &first).await["meta"]["keywords"],
        json!(["fixed"])
    );
    assert_eq!(digest(&context(&native).await)[0], first);
    ok(&memory(&native, "touch", &["--id", &second], "").await);
    assert_eq!(digest(&context(&native).await)[0], second);
    assert_eq!(
        ok(&memory(&native, "promote", &["--id", &second], "").await)["path"],
        format!("documents/team/{second}")
    );
    assert_eq!(
        ok(&memory(&native, "archive", &["--id", &first], "").await)["path"],
        format!("documents/personal/aiko/archived/{first}")
    );
    failed(&memory(&native, "get", &["--id", &first], "").await);
    let context = context(&native).await;
    assert_eq!(digest(&context), [second.as_str()]);
    assert!(
        context["pinned"][0]["body"]
            .as_str()
            .unwrap()
            .contains("team memory")
    );
    for path in files(&native.workspace) {
        assert!(
            !String::from_utf8_lossy(&std::fs::read(&path).unwrap()).contains("a-secret-value-123"),
            "{}",
            path.display()
        );
    }
}

#[tokio::test]
async fn invalid_ids_oversized_updates_and_note_parameters_leave_documents_unchanged() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    for id in ["", ".", "..", "archived", "../other", "a\\b"] {
        failed(&memory(&native, "get", &["--id", id], "").await);
    }
    let id = record(
        &native,
        &["--title", "title", "--scope", "team"],
        "original",
    )
    .await;
    let oversized = "あ".repeat(gb_member::memory::MAX_MEMORY_FILE_BYTES / 3 + 1);
    failed(
        &memory(
            &native,
            "update",
            &["--id", &id, "--title", "should not land"],
            &oversized,
        )
        .await,
    );
    let document = get(&native, &id).await;
    assert_eq!(document["body"], "original");
    assert_eq!(document["title"], "title");
    let before = files(&documents(&native)).len();
    failed(
        &memory(
            &native,
            "record",
            &["--title", "title", "--scope", "team", "--set", "digest_n=1"],
            "body",
        )
        .await,
    );
    assert_eq!(files(&documents(&native)).len(), before);
    // A body that is not UTF-8 is not shown as text, and stays as it was.
    let body = documents(&native).join(format!("team/{id}/body.md"));
    std::fs::write(&body, b"\xff\xfe").unwrap();
    failed(&memory(&native, "get", &["--id", &id], "").await);
    assert_eq!(std::fs::read(&body).unwrap(), b"\xff\xfe");
    assert_eq!(files(&documents(&native)).len(), before);
}

#[tokio::test]
async fn team_documents_keep_their_creator_and_name_the_last_updater() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    teammate(&native, "yuki");
    let id = record(&native, &["--title", "title", "--scope", "team"], "body").await;
    let update = |title: &'static str| {
        let native = native.clone();
        let id = id.clone();
        async move {
            ok(&hub(
                &native,
                &[
                    "memory",
                    "update",
                    "--person",
                    "yuki",
                    "--id",
                    &id,
                    "--title",
                    title,
                    "--content-stdin",
                ],
                "new body",
            )
            .await);
        }
    };
    update("new").await;
    let updated = get(&native, &id).await;
    assert_eq!(updated["meta"]["created_by"], "aiko");
    assert_eq!(updated["meta"]["updated_by"], "yuki");
    // A document stored without its creator is not given one.
    let path = documents(&native).join(format!("team/{id}/meta.yml"));
    let mut meta = gb_config::yaml_value(&std::fs::read_to_string(&path).unwrap()).unwrap();
    meta.as_object_mut().unwrap().remove("created_by");
    std::fs::write(&path, meta.to_string()).unwrap();
    update("third").await;
    assert!(get(&native, &id).await["meta"].get("created_by").is_none());
    // A pinned document stands in the context until it is unpinned.
    let rule = record(&native, &["--title", "Rule", "--pin"], "standing rule").await;
    let pinned = |context: Value| {
        context["pinned"]
            .as_array()
            .unwrap()
            .iter()
            .any(|p| p["doc_id"] == rule.as_str() && p["body"] == "standing rule")
    };
    assert!(pinned(context(&native).await));
    ok(&memory(&native, "update", &["--id", &rule, "--unpin"], "").await);
    assert!(!pinned(context(&native).await));
}

#[tokio::test]
async fn policy_needs_approval_replaces_the_team_policy_and_is_refused_to_workflow_runs() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    failed(&memory(&native, "record", POLICY, RULES).await);
    assert!(!documents(&native).join("team").exists());
    let approved = [POLICY, &["--policy-approved"][..]].concat();
    let id = record(&native, &approved, RULES).await;
    assert!(documents(&native).join("team").join(&id).is_dir());
    let team = [&approved[..], &["--scope", "team"][..]].concat();
    assert_eq!(record(&native, &team, RULES).await, id);
    assert_eq!(
        context(&native).await["pinned"].as_array().unwrap().len(),
        2
    );
    failed(&memory(&native, "update", &["--id", &id, "--title", "changed"], "").await);
    failed(&memory(&native, "archive", &["--id", &id], "").await);
    assert_eq!(get(&native, &id).await["title"], "Policy");
    // The digest limit comes from the policy's parameter, not its body.
    record(
        &native,
        &["--title", "First"],
        &format!("{}needle", "x".repeat(400)),
    )
    .await;
    let first = digest(&context(&native).await)[0].to_owned();
    record(&native, &["--title", "Second"], "body").await;
    assert_eq!(digest(&context(&native).await).len(), 1);
    let hits = ok(&memory(
        &native,
        "recall",
        &["--query", " needle ", "--query", " "],
        "",
    )
    .await);
    let hits = hits["results"].as_array().unwrap();
    assert_eq!(hits.len(), 1);
    assert_eq!(hits[0]["doc_id"], first.as_str());
    assert!(hits[0]["snippet"].as_str().unwrap().contains("needle"));
    // A workflow run cannot change the policy, even with approval.
    let run = Run::new(&native, invocation("run", "command", "command-identity"));
    let mut args = vec!["memory", "record", "--person", "aiko"];
    args.extend(&approved);
    args.push("--content-stdin");
    failed(&run.call(&args, "changed rules").await);
    failed(
        &run.call(
            &[
                "memory",
                "archive",
                "--person",
                "aiko",
                "--id",
                &id,
                "--policy-approved",
            ],
            "",
        )
        .await,
    );
    assert_eq!(get(&native, &id).await["body"], RULES);
}

#[tokio::test]
async fn simultaneous_policy_records_share_one_document() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let args = [
        "memory",
        "record",
        "--person",
        "aiko",
        "--title",
        "Policy",
        "--kind",
        "policy",
        "--scope",
        "team",
        "--policy-approved",
        "--content-stdin",
    ];
    let (a, b, c, d) = tokio::join!(
        hub(&native, &args, "Rules"),
        hub(&native, &args, "Rules"),
        hub(&native, &args, "Rules"),
        hub(&native, &args, "Rules"),
    );
    let ids = [a, b, c, d].map(|answer| ok(&answer)["doc_id"].clone());
    assert!(ids.iter().all(|id| *id == ids[0]), "{ids:?}");
    assert_eq!(
        std::fs::read_dir(documents(&native).join("team"))
            .unwrap()
            .count(),
        1
    );
}

#[tokio::test]
async fn the_digest_merges_every_device_recency_and_follows_use_after_a_clock_rollback() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let first = record(&native, &["--title", "First", "--scope", "team"], "body").await;
    let second = record(&native, &["--title", "Second", "--scope", "team"], "body").await;
    assert_eq!(
        digest(&context(&native).await),
        [second.as_str(), first.as_str()]
    );
    // Another device's later use counts, without the audit journal.
    let recency = documents(&native).join("recency");
    std::fs::write(
        recency.join("other.json"),
        json!({"members":{"aiko":{&first:"2099-01-01T00:00:00.000000Z"}}}).to_string(),
    )
    .unwrap();
    std::fs::remove_dir_all(documents(&native).join("memory_events")).unwrap();
    assert_eq!(
        digest(&context(&native).await),
        [first.as_str(), second.as_str()]
    );
    std::fs::remove_file(recency.join("other.json")).unwrap();
    // This device's clock fell behind its own latest use.
    let own = recency.join(format!("{}.json", device(&native)));
    let mut uses: Value = serde_json::from_slice(&std::fs::read(&own).unwrap()).unwrap();
    uses["members"]["aiko"][&first] = json!("2099-01-01T00:00:00.000000Z");
    std::fs::write(&own, uses.to_string()).unwrap();
    assert_eq!(digest(&context(&native).await)[0], first);
    ok(&memory(&native, "touch", &["--id", &second], "").await);
    assert_eq!(digest(&context(&native).await)[0], second);
    // A use on another device follows it, even with that device's clock behind.
    let mut other = native.clone();
    other.data = temp.path().join("other-machine/data");
    ok(&memory(
        &other,
        "update",
        &["--id", &first, "--title", "Updated"],
        "",
    )
    .await);
    assert_ne!(device(&other), device(&native));
    assert_eq!(digest(&context(&native).await)[0], first);
    // Only JSON files in the recency directory are device records.
    std::fs::write(recency.join("notes.txt"), "not a record").unwrap();
    assert_eq!(digest(&context(&native).await)[0], first);
    // This device's record stays within its bound: the oldest uses go first.
    let mut uses: Value = serde_json::from_slice(&std::fs::read(&own).unwrap()).unwrap();
    uses["members"]["aiko"]["oldest"] = json!("2000-01-01T00:00:00.000000Z");
    let size = |uses: &Value| gb_base::files::dump_shared_json(uses).len();
    let empty = size(&uses);
    let filler = |uses: &mut Value, index: usize| {
        uses["members"]["aiko"][format!("filler-{index:06}")] =
            json!("2001-01-01T00:00:00.000000Z");
    };
    filler(&mut uses, 0);
    let each = size(&uses) - empty;
    for index in 1..=(gb_member::memory::MAX_MEMORY_FILE_BYTES - empty) / each {
        filler(&mut uses, index);
    }
    assert!(size(&uses) > gb_member::memory::MAX_MEMORY_FILE_BYTES);
    std::fs::write(&own, uses.to_string()).unwrap();
    ok(&memory(&native, "touch", &["--id", &second], "").await);
    let bounded = std::fs::read(&own).unwrap();
    assert!(bounded.len() <= gb_member::memory::MAX_MEMORY_FILE_BYTES);
    let bounded: Value = serde_json::from_slice(&bounded).unwrap();
    let kept = bounded["members"]["aiko"].as_object().unwrap();
    assert!(!kept.contains_key("oldest"));
    assert!(kept.contains_key("filler-000001") && kept.contains_key(&first));
    assert_eq!(digest(&context(&native).await)[0], second);
    // Content other than uses that alone exceeds the bound costs the uses.
    std::fs::write(
        &own,
        json!({"members":{"aiko":{&first:"2001-01-01T00:00:00.000000Z"}},
            "padding":"x".repeat(gb_member::memory::MAX_MEMORY_FILE_BYTES)})
        .to_string(),
    )
    .unwrap();
    ok(&memory(&native, "touch", &["--id", &second], "").await);
    let padded: Value = serde_json::from_slice(&std::fs::read(&own).unwrap()).unwrap();
    assert_eq!(padded["members"]["aiko"], json!({}));
}

#[tokio::test]
async fn an_unwritable_audit_journal_never_undoes_a_committed_document() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let journal = documents(&native).join("memory_events");
    std::fs::create_dir_all(journal.parent().unwrap()).unwrap();
    std::fs::write(&journal, "not a directory").unwrap();
    let id = record(&native, &["--title", "A", "--scope", "team"], "body").await;
    ok(&memory(&native, "update", &["--id", &id, "--title", "B"], "updated").await);
    assert_eq!(get(&native, &id).await["body"], "updated");
    assert_eq!(digest(&context(&native).await)[0], id);
    assert_eq!(
        std::fs::read_to_string(&journal).unwrap(),
        "not a directory"
    );
}

#[tokio::test]
async fn an_unreadable_or_invalid_device_identity_fails_before_any_document_is_written() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    std::fs::create_dir_all(&native.data).unwrap();
    for identity in [
        "not json".to_owned(),
        json!({"schema_version":gb_base::files::SHARED_RECORD_SCHEMA_VERSION,
            "device_id":"../bad","display_name":"Fixture","os":"linux"})
        .to_string(),
    ] {
        std::fs::write(native.data.join("device.json"), &identity).unwrap();
        failed(
            &memory(
                &native,
                "record",
                &["--title", "Title", "--scope", "team"],
                "Body",
            )
            .await,
        );
        failed(&hub(&native, &["context", "--person", "aiko"], "").await);
        assert!(!documents(&native).exists(), "{identity}");
    }
}

#[tokio::test]
async fn the_audit_journal_keeps_one_correlated_row_per_action() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let run = Run::new(&native, invocation("run", "command", "command-identity"));
    let id = run
        .ok(
            &[
                "memory",
                "record",
                "--person",
                "aiko",
                "--title",
                "Title",
                "--summary",
                "Summary",
                "--ticket",
                "ticket",
                "--content-stdin",
            ],
            "Body",
        )
        .await["doc_id"]
        .as_str()
        .unwrap()
        .to_owned();
    for (args, stdin) in [
        (vec!["memory", "touch", "--id", id.as_str()], ""),
        (
            vec!["memory", "update", "--id", id.as_str(), "--summary", "New"],
            "",
        ),
        (vec!["memory", "get", "--id", id.as_str()], ""),
        (vec!["memory", "recall", "--query", "Title"], ""),
    ] {
        let mut args = args;
        args.splice(2..2, ["--person", "aiko"]);
        run.ok(&args, stdin).await;
    }
    let rows = audit(&native);
    assert_eq!(
        rows.iter()
            .map(|r| r["type"].as_str().unwrap())
            .collect::<Vec<_>>(),
        [
            "memory.record",
            "memory.touch",
            "memory.update",
            "memory.get",
            "memory.recall"
        ]
    );
    assert_eq!(rows[0]["trace_id"], "run");
    assert_eq!(rows[0]["run_id"], "run");
    assert_eq!(rows[0]["person_id"], "aiko");
    assert_eq!(rows[0]["attributes"]["memory.scope"], "personal");
    assert_eq!(
        rows[0]["payload"]["source"],
        json!([{"type":"ticket","url":"ticket"}])
    );
    assert!(rows[0]["timestamp"].as_str().unwrap().ends_with('Z'));
    assert_eq!(rows[2]["payload"]["changed_fields"], json!(["summary"]));
    assert_eq!(rows[4]["payload"]["query_keywords"], json!(["Title"]));
    assert_eq!(rows[4]["payload"]["result_count"], 1);
    assert_eq!(rows[4]["attributes"]["memory.result_count"], 1);
    assert!(rows[4]["payload"]["duration_ms"].as_f64().is_some());
    assert!(rows[4]["message"].as_str().unwrap().contains("Title"));
}

#[tokio::test]
async fn masked_fields_and_audit_snapshots_name_each_document_by_its_scoped_path() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    for (key, value) in [
        ("TEST_FOUR", "four"),
        ("TEST_FIVE", "five5"),
        ("TEST_SIX", "sixsix"),
        ("TEST_SEVEN", "seven77"),
    ] {
        secret(&native, key, value);
    }
    // Every metadata field is masked from four characters on.
    let id = record(
        &native,
        &[
            "--title",
            "four",
            "--summary",
            "four",
            "--keyword",
            "four",
            "--ticket",
            "four",
        ],
        "body",
    )
    .await;
    let full = get(&native, &id).await;
    assert_eq!(full["path"], format!("documents/personal/aiko/{id}"));
    assert_eq!(full["title"], "***");
    assert_eq!(full["summary"], "***");
    assert_eq!(full["meta"]["keywords"], json!(["***"]));
    assert_eq!(full["meta"]["source"][0]["url"], "***");

    ok(&memory(
        &native,
        "recall",
        &["--query", "four five5 sixsix seven77"],
        "",
    )
    .await);
    let row = audit(&native).pop().unwrap();
    assert_eq!(row["payload"]["query_keywords"], json!(["*** *** *** ***"]));
    assert_eq!(row["message"], "memory recall: *** *** *** ***");
    let start = audit(&native).len();
    let id = record(
        &native,
        &["--title", "Title"],
        "x four five5 sixsix seven77 y",
    )
    .await;
    assert_eq!(get(&native, &id).await["body"], "x *** *** *** *** y");
    ok(&memory(&native, "touch", &["--id", &id], "").await);
    ok(&memory(&native, "update", &["--id", &id, "--title", "Title"], "new").await);
    ok(&memory(&native, "promote", &["--id", &id], "").await);
    let archived = ok(&memory(&native, "archive", &["--id", &id], "").await);
    let rows = audit(&native).split_off(start);
    assert_eq!(rows.len(), 6);
    for row in &rows {
        assert!(
            row["attributes"]["memory.path"]
                .as_str()
                .unwrap()
                .starts_with("documents/"),
            "{row}"
        );
    }
    let last = rows.last().unwrap();
    assert_eq!(last["attributes"]["memory.path"], archived["path"]);
    assert_eq!(last["attributes"]["memory.scope"], "team");
    assert_eq!(last["attributes"]["memory.kind"], "note");
    assert_eq!(last["message"], "memory archive: Title");

    // Malformed neighbours are skipped, not fatal.
    for scope in ["team", "personal/aiko"] {
        let path = documents(&native).join(scope).join("broken");
        std::fs::create_dir_all(&path).unwrap();
        std::fs::write(path.join("meta.yml"), "- a").unwrap();
    }
    let policy = [
        "--title",
        "Policy",
        "--kind",
        "policy",
        "--scope",
        "team",
        "--policy-approved",
    ];
    record(&native, &policy, "rules").await;
    record(
        &native,
        &[&policy[..], &["--summary", "changed"][..]].concat(),
        "rules",
    )
    .await;
    assert!(
        !context(&native).await["pinned"]
            .as_array()
            .unwrap()
            .is_empty()
    );
    let hits = ok(&memory(&native, "recall", &["--query", "Policy"], "").await);
    assert!(!hits["results"].as_array().unwrap().is_empty());
    failed(&memory(&native, "get", &["--id", "broken", "--team"], "").await);
    let rows = audit(&native);
    assert_eq!(rows.last().unwrap()["type"], "memory.recall");
    assert!(rows.iter().any(|r| {
        r["type"] == "memory.update"
            && r["payload"]["changed_fields"]
                .as_array()
                .unwrap()
                .contains(&json!("summary"))
    }));

    // Documents of the same id in both scopes are told apart by scope.
    let id = record(&native, &["--title", "Personal"], "body").await;
    let team = documents(&native).join("team").join(&id);
    std::fs::create_dir_all(&team).unwrap();
    std::fs::copy(
        documents(&native).join(format!("personal/aiko/{id}/meta.yml")),
        team.join("meta.yml"),
    )
    .unwrap();
    ok(&memory(
        &native,
        "update",
        &["--id", &id, "--team", "--title", "Team"],
        "",
    )
    .await);
    assert_eq!(
        ok(&memory(&native, "get", &["--id", &id, "--team"], "").await)["title"],
        "Team"
    );
    assert_eq!(get(&native, &id).await["title"], "Personal");
    let last = audit(&native).pop().unwrap();
    assert_eq!(last["message"], "memory get: Personal");
    let rows = audit(&native);
    let team_get = &rows[rows.len() - 2];
    assert_eq!(team_get["message"], "memory get: Team");
    assert_eq!(
        team_get["attributes"]["memory.path"],
        format!("documents/team/{id}")
    );
}
