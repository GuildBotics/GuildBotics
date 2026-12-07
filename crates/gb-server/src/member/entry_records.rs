//! What member commands leave in the workspace's records and show of the
//! team: domain activity events, target diagnostics, the bounded per-device
//! memory audit journal, and the context roster.
use super::entry_support::*;
use super::tests::fixture;
use super::*;

#[tokio::test]
async fn ticket_and_pull_request_writes_record_masked_domain_activity_of_their_targets() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    secret(&native, "TEST_SENTINEL", "secret-value-123");
    main_branch(&native, false);
    let created = ok(&hub(
        &native,
        &[
            "ticket",
            "create",
            "--person",
            "aiko",
            "--tracker",
            "acme/demo",
            "--title",
            "Title secret-value-123",
            "--human-approved",
            "--content-stdin",
        ],
        "body",
    )
    .await);
    let ticket = created["url"].as_str().unwrap();
    let comment = ok(&hub(
        &native,
        &[
            "ticket",
            "comment",
            "--person",
            "aiko",
            "--url",
            ticket,
            "--content-stdin",
        ],
        "comment",
    )
    .await);
    hub(
        &native,
        &[
            "ticket",
            "read",
            "--person",
            "aiko",
            "--resource",
            "tickets",
            "--subject",
            ticket,
        ],
        "",
    )
    .await;
    // Only the update that closes the ticket records its closing.
    for state in ["open", "closed", "closed"] {
        ok(&hub(
            &native,
            &[
                "ticket",
                "update",
                "--person",
                "aiko",
                "--url",
                ticket,
                "--state",
                state,
                "--human-approved",
            ],
            "",
        )
        .await);
    }
    commit(
        &native,
        "feature",
        Some(&repository_git(&native, &["rev-parse", "refs/heads/main"])),
        "readme",
        "feature",
    );
    let pr = ok(&hub(
        &native,
        &[
            "pr",
            "create",
            "--person",
            "aiko",
            "--repo",
            "acme/demo",
            "--head",
            "feature",
            "--base",
            "main",
            "--title",
            "PR",
            "--content-stdin",
        ],
        "body",
    )
    .await);
    let activity = gb_observability::activity::ActivityEvents::open(&native.workspace)
        .list_between(
            chrono::DateTime::<chrono::Utc>::MIN_UTC,
            chrono::DateTime::<chrono::Utc>::MAX_UTC,
        )
        .unwrap();
    let mut kinds = activity
        .iter()
        .map(|e| {
            format!(
                "{}:{}",
                e["kind"].as_str().unwrap(),
                e["payload"]["action"].as_str().unwrap()
            )
        })
        .collect::<Vec<_>>();
    kinds.sort();
    assert_eq!(
        kinds,
        [
            "pull_request.item:opened",
            "ticket.comment:commented",
            "ticket.item:closed",
            "ticket.item:opened"
        ]
    );
    let label = |url: &str, mark: &str| format!("{mark}{}", url.rsplit('/').next().unwrap());
    let entry = json!({"label":label(ticket, "#"),"title":"Title ***","url":ticket});
    for event in &activity {
        assert_eq!(event["member_id"], "aiko");
        assert!(!event["local_trace_id"].as_str().unwrap().is_empty());
        assert_eq!(event["source"], "member");
        // An empty attribute is left out rather than recorded empty.
        assert!(
            event["attributes"]
                .as_object()
                .unwrap()
                .values()
                .all(|v| !v.is_null() && *v != "" && *v != false),
            "{event}"
        );
        match event["kind"].as_str().unwrap() {
            "ticket.item" => assert_eq!(event["payload"]["ticket"], entry),
            "ticket.comment" => {
                assert_eq!(event["payload"]["ticket"], entry);
                assert_eq!(
                    event["payload"]["comment"],
                    json!({"id":comment["id"],"url":comment["url"]})
                );
            }
            _ => assert_eq!(
                event["payload"]["pull_request"],
                json!({"label":label(pr["url"].as_str().unwrap(), "!"),"title":"PR","url":pr["url"],"merged":false})
            ),
        }
    }
    for path in walk(&native.workspace.join(".guildbotics/state/events")) {
        assert!(
            !std::fs::read_to_string(&path)
                .unwrap()
                .contains("secret-value-123")
        );
    }
    // Every target is recorded in the local diagnostics; reads as inspected.
    let targets = walk(&native.workspace.join(".guildbotics/local/run/sessions"))
        .iter()
        .flat_map(|path| {
            std::fs::read_to_string(path)
                .unwrap()
                .lines()
                .map(|line| serde_json::from_str::<Value>(line).unwrap())
                .collect::<Vec<_>>()
        })
        .filter(|row| row["type"] == "target.recorded")
        .collect::<Vec<_>>();
    let inspected = targets
        .iter()
        .filter(|row| row["attributes"]["target.action"] == "inspected")
        .collect::<Vec<_>>();
    assert_eq!(inspected.len(), 1);
    assert_eq!(inspected[0]["payload"]["ticket"], entry);
    assert!(
        targets
            .iter()
            .any(|row| row["attributes"]["target.kind"] == "pull_request"
                && row["attributes"].get("target.action").is_none())
    );
}
fn walk(path: &Path) -> Vec<PathBuf> {
    let mut found = vec![];
    for entry in std::fs::read_dir(path).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            found.extend(walk(&path));
        } else {
            found.push(path);
        }
    }
    found
}

#[tokio::test]
async fn the_memory_audit_journal_of_a_device_stays_bounded_without_touching_another_device() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    let doc = ok(&hub(
        &native,
        &[
            "memory",
            "record",
            "--person",
            "aiko",
            "--title",
            "Title",
            "--content-stdin",
        ],
        "body",
    )
    .await)["doc_id"]
        .as_str()
        .unwrap()
        .to_owned();
    let identity: Value =
        serde_json::from_slice(&std::fs::read(native.data.join("device.json")).unwrap()).unwrap();
    let journals = native
        .workspace
        .join(".guildbotics/state/documents/memory_events");
    let own = journals.join(format!("{}.jsonl", identity["device_id"].as_str().unwrap()));
    let other = journals.join("other-device.jsonl");
    std::fs::write(&other, "{\"message\":\"keep\"}\n").unwrap();
    // Fill this device's journal up to its 8 MiB bound.
    let limit = 8 * 1024 * 1024;
    let row = format!("{{\"message\":\"{}\"}}\n", "x".repeat(1000));
    let mut filled = std::fs::read_to_string(&own).unwrap();
    while filled.len() + row.len() < limit - 100 {
        filled.push_str(&row);
    }
    std::fs::write(&own, &filled).unwrap();
    ok(&hub(
        &native,
        &["memory", "get", "--person", "aiko", "--id", &doc],
        "",
    )
    .await);
    let journal = std::fs::read_to_string(&own).unwrap();
    assert!(journal.len() <= limit, "{}", journal.len());
    let last: Value = serde_json::from_str(journal.lines().last().unwrap()).unwrap();
    assert_eq!(last["type"], "memory.get");
    // The oldest rows went first; whole rows remain.
    assert!(!journal.starts_with(filled.lines().next().unwrap()));
    assert!(
        journal
            .lines()
            .all(|line| serde_json::from_str::<Value>(line).is_ok())
    );
    assert_eq!(
        std::fs::read_to_string(&other).unwrap(),
        "{\"message\":\"keep\"}\n"
    );
    // A row too large for the journal keeps only what names the action.
    // Each shared text is cut short, so only a long list of sources makes a
    // row this large; the document is placed by hand, as a recorded one
    // cannot be.
    let huge = native
        .workspace
        .join(".guildbotics/state/documents/team/huge");
    std::fs::create_dir_all(&huge).unwrap();
    let url = "x".repeat(gb_observability::redaction::MAX_SHARED_TEXT_CHARS);
    let sources = limit / url.len() + 1;
    std::fs::write(
        huge.join("meta.yml"),
        json!({"title":"Huge","kind":"note",
            "source":vec![json!({"type":"ticket","url":url}); sources]})
        .to_string(),
    )
    .unwrap();
    // A bound run's reply has no transport size limit.
    let run = Run::new(&native, invocation("huge", "command", "command-identity"));
    let got = run
        .ok(
            &[
                "memory", "get", "--person", "aiko", "--id", "huge", "--team",
            ],
            "",
        )
        .await;
    assert_eq!(got["meta"]["source"].as_array().unwrap().len(), sources);
    let journal = std::fs::read_to_string(&own).unwrap();
    assert!(journal.len() <= limit, "{}", journal.len());
    let last: Value = serde_json::from_str(journal.lines().last().unwrap()).unwrap();
    assert_eq!(last["type"], "memory.get");
    assert_eq!(
        last["message"],
        "memory audit payload omitted because it exceeded the file limit"
    );
    assert_eq!(
        last["attributes"],
        json!({"memory.action":"get","memory.doc_id":"huge","memory.scope":"team","memory.kind":"note"})
    );
    assert_eq!(last["payload"]["truncated"], true);
    assert!(last["payload"]["original_size_bytes"].as_u64().unwrap() > limit as u64);
}

#[tokio::test]
async fn the_context_roster_names_every_member_with_only_the_accounts_it_has() {
    let temp = tempfile::tempdir().unwrap();
    let native = fixture(temp.path());
    member(
        &native,
        "aiko",
        json!({"name":"Aiko","person_type":"agent","speaking_style":"Clear",
            "account_info":{"slack_user_id":"U-AIKO"},
            "profile":{"roles":{"architect":{"summary":"Boundaries"}},"character":{"traits":["Careful"]}}}),
        json!({"is_active":true}),
    );
    member(
        &native,
        "yuki",
        json!({"name":"Yuki","person_type":"agent","account_info":{"slack_user_id":" U-YUKI "}}),
        json!({"is_active":true}),
    );
    member(
        &native,
        "hana",
        json!({"name":"Hana","person_type":"human"}),
        json!({"is_active":false}),
    );
    // A member whose type is missing or misspelled has no code host name.
    member(
        &native,
        "mio",
        json!({"name":"Mio"}),
        json!({"is_active":true}),
    );
    member(
        &native,
        "rin",
        json!({"name":"Rin","person_type":"Agent"}),
        json!({"is_active":true}),
    );
    let owner = native.branvil.as_ref().unwrap().owner_name().unwrap();
    let project = native
        .workspace
        .join(".guildbotics/config/team/project.yml");
    let local = std::fs::read_to_string(&project).unwrap();
    for chat in ["local", "slack"] {
        std::fs::write(&project, local.replace("\"local\"", &format!("\"{chat}\""))).unwrap();
        let context = ok(&hub(
            &native,
            &["context", "--person", "aiko", "--format", "json"],
            "",
        )
        .await);
        assert!(context.get("credential_status").is_none());
        assert_eq!(context["capabilities"], gb_member::context::help());
        assert!(
            context["communication_style"]["voice_basis"]
                .as_str()
                .unwrap()
                .contains("Boundaries")
        );
        let roster = context["roster"].as_array().unwrap();
        assert_eq!(roster.len(), 5, "{chat}");
        let entry = |id: &str| roster.iter().find(|m| m["person_id"] == id).unwrap();
        for (id, kind, account, slack) in [
            ("aiko", "agent", Some("aiko"), Some("U-AIKO")),
            ("yuki", "agent", Some("yuki"), Some("U-YUKI")),
            ("hana", "human", Some(owner.as_str()), None),
            ("mio", "", None, None),
            ("rin", "Agent", None, None),
        ] {
            let services = &entry(id)["services"];
            assert_eq!(entry(id)["person_type"], kind);
            assert_eq!(
                services.get("branvil"),
                account
                    .map(|account| json!({"names":[account],"mention":format!("@{account}")}))
                    .as_ref(),
                "{id}"
            );
            let expected = match (chat, slack) {
                ("local", _) => {
                    Some(json!({"names":[format!("local-{id}")],"mention":format!("@local-{id}")}))
                }
                (_, Some(account)) => {
                    Some(json!({"names":[account],"mention":format!("<@{account}>")}))
                }
                _ => None,
            };
            assert_eq!(services.get(chat), expected.as_ref(), "{chat}/{id}");
            assert_eq!(
                services.as_object().unwrap().len(),
                usize::from(account.is_some()) + usize::from(expected.is_some())
            );
        }
    }
}
