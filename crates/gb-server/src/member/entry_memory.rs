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
async fn documents_are_masked_found_promoted_and_archived() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    secret(&native, "TEST_SENTINEL", "a-secret-value-123");
    let first = record(&native, &["--title", "First"], "alpha a-secret-value-123").await;
    assert_eq!(get(&native, &first).await["body"], "alpha ***");
    let second = record(&native, &["--title", "Second"], "beta").await;
    let recall = |args: &'static [&'static str]| {
        let native = native.clone();
        async move { ok(&memory(&native, "recall", args, "").await)["results"].clone() }
    };
    // Without a query every document is a hit, with no snippet, up to the limit.
    let all = recall(&[]).await;
    assert_eq!(all.as_array().unwrap().len(), 2);
    assert!(all[0].get("snippet").is_none() && all[1].get("snippet").is_none());
    assert_eq!(recall(&["--limit", "1"]).await.as_array().unwrap().len(), 1);
    let hits = recall(&["--query", " ", "--query", "ALPHA"]).await;
    assert_eq!(hits.as_array().unwrap().len(), 1);
    assert_eq!(hits[0]["doc_id"], first.as_str());
    assert_eq!(
        recall(&["--query", "ALPHA", "--meta-only"]).await,
        json!([])
    );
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
async fn an_invalid_id_and_an_oversized_update_leave_documents_unchanged() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    teammate(&native, "yuki");
    let theirs = ok(&hub(
        &native,
        &[
            "memory",
            "record",
            "--person",
            "yuki",
            "--title",
            "Theirs",
            "--content-stdin",
        ],
        "body",
    )
    .await)["doc_id"]
        .as_str()
        .unwrap()
        .to_owned();
    failed(&memory(&native, "get", &["--id", &format!("../yuki/{theirs}")], "").await);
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
            .any(|p| p["doc_id"] == rule.as_str())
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
    failed(
        &memory(
            &native,
            "record",
            &["--title", "Note", "--set", "digest_n=1"],
            "body",
        )
        .await,
    );
    assert!(!documents(&native).exists());
    let approved = [POLICY, &["--policy-approved"][..]].concat();
    let id = record(&native, &approved, RULES).await;
    assert!(documents(&native).join("team").join(&id).is_dir());
    let team = [
        &approved[..],
        &["--scope", "team", "--summary", "changed"][..],
    ]
    .concat();
    assert_eq!(record(&native, &team, RULES).await, id);
    let row = audit(&native).pop().unwrap();
    assert_eq!(row["type"], "memory.update");
    assert!(
        row["payload"]["changed_fields"]
            .as_array()
            .unwrap()
            .contains(&json!("summary"))
    );
    assert_eq!(
        context(&native).await["pinned"].as_array().unwrap().len(),
        2
    );
    failed(&memory(&native, "update", &["--id", &id, "--title", "Changed"], "").await);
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
    // This device's record stays within its bound: the oldest use goes
    // first, and other content alone over the bound costs every use.
    let max = gb_member::memory::MAX_MEMORY_FILE_BYTES;
    let mut uses: Value = serde_json::from_slice(&std::fs::read(&own).unwrap()).unwrap();
    uses["members"]["aiko"]["oldest"] = json!("2000-01-01T00:00:00.000000Z");
    uses["padding"] = "".into();
    let size = gb_base::files::dump_shared_json(&uses).len();
    for (padding, kept) in [(max - size + 1, 2), (max, 0)] {
        uses["padding"] = "x".repeat(padding).into();
        std::fs::write(&own, uses.to_string()).unwrap();
        ok(&memory(&native, "touch", &["--id", &second], "").await);
        let bounded: Value = serde_json::from_slice(&std::fs::read(&own).unwrap()).unwrap();
        let ids = bounded["members"]["aiko"].as_object().unwrap();
        assert!(!ids.contains_key("oldest") && ids.len() == kept, "{ids:?}");
    }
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
    assert_eq!(
        std::fs::read_to_string(&journal).unwrap(),
        "not a directory"
    );
}

#[tokio::test]
async fn an_invalid_device_identity_fails_before_any_document_is_written() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    std::fs::create_dir_all(&native.data).unwrap();
    let identity = json!({"schema_version":gb_base::files::SHARED_RECORD_SCHEMA_VERSION,
        "device_id":"../bad","display_name":"Fixture","os":"linux"});
    std::fs::write(native.data.join("device.json"), identity.to_string()).unwrap();
    failed(
        &memory(
            &native,
            "record",
            &["--title", "Title", "--scope", "team"],
            "Body",
        )
        .await,
    );
    assert!(!documents(&native).exists());
}

#[tokio::test]
async fn the_audit_journal_keeps_one_correlated_row_per_action() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let mut traced = invocation("run", "command", "command-identity");
    traced.trace_id = "trace".into();
    let run = Run::new(&native, traced);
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
    assert_eq!(rows[0]["run_id"], "run");
    assert_eq!(rows[0]["trace_id"], "trace");
    assert_eq!(rows[0]["person_id"], "aiko");
    assert_eq!(
        rows[0]["payload"]["source"],
        json!([{"type":"ticket","url":"ticket"}])
    );
    assert_eq!(rows[2]["payload"]["changed_fields"], json!(["summary"]));
    assert_eq!(rows[4]["payload"]["result_count"], 1);
}

#[tokio::test]
async fn masked_fields_and_audit_snapshots_name_each_document_by_its_scoped_path() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    secret(&native, "TEST_FOUR", "four");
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

    ok(&memory(&native, "recall", &["--query", "four"], "").await);
    let row = audit(&native).pop().unwrap();
    assert_eq!(row["message"], "memory recall: ***");
    // The audit row of an archived team document names its archived path.
    let id = record(&native, &["--title", "Title"], "body").await;
    ok(&memory(&native, "promote", &["--id", &id], "").await);
    let archived = ok(&memory(&native, "archive", &["--id", &id], "").await);
    let last = audit(&native).pop().unwrap();
    assert_eq!(last["attributes"]["memory.path"], archived["path"]);
    assert_eq!(last["attributes"]["memory.scope"], "team");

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
    let policy = record(&native, &policy, "rules").await;
    assert!(
        context(&native).await["pinned"]
            .as_array()
            .unwrap()
            .iter()
            .any(|p| p["doc_id"] == policy.as_str())
    );
    failed(&memory(&native, "get", &["--id", "broken", "--team"], "").await);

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
    let rows = audit(&native);
    assert_eq!(
        rows[rows.len() - 2]["attributes"]["memory.path"],
        format!("documents/team/{id}")
    );
}
