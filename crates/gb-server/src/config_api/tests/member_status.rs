use super::*;
use crate::execution::{Admission, Execution};
use chrono::{Duration, Utc};
use gb_base::shared_writes::SharedWrites;
use gb_observability::{activity::ActivityEvents, redaction::Redactor, runs::RunState};
use std::sync::Arc;
use tokio_util::{sync::CancellationToken, task::TaskTracker};

#[tokio::test]
async fn member_status_reads_active_targets_and_current_rate_limits() {
    let f = fixture();
    f.init().await;
    let workspace = f.workspace();
    let writes = Arc::new(SharedWrites::new(
        f.root.join("identity"),
        Some(workspace.clone()),
    ));
    let redactor = Redactor::new(["sensitive-fixture".to_owned()]);
    let now = Utc::now();
    let expired = (now - Duration::minutes(1)).to_rfc3339();
    let retry = (now + Duration::minutes(8)).to_rfc3339();
    writes
        .transaction(|writer| {
            let store = ActivityEvents::open(&workspace);
            for (person, at) in [
                ("rate-limited", &retry),
                ("recovered", &retry),
                ("expired", &expired),
            ] {
                store.record(
                    writer,
                    &json!({
                        "type":"workflow.rate_limited", "person_id":person,
                        "timestamp":(now-Duration::minutes(3)).to_rfc3339(),
                        "payload":{"retry_after_at":at,"retry_after_text":"shortly"}
                    }),
                    &redactor,
                )?;
            }
            Ok(())
        })
        .unwrap();

    let controller = f.api.selected();
    let generation = controller.service.execution.generation();
    let cleanup = TaskTracker::new();
    let enter = |id: &str, person: &str, kind: &str, identity: Value, attributes: Value| {
        Execution::enter(Admission {
            generation: Some(generation.clone()),
            command: format!("workflows/{kind}"),
            workspace: workspace.clone(),
            writes: writes.clone(),
            record: serde_json::from_value(json!({
                "run_id":id, "work_kind":kind, "execution_mode":"autonomous", "member_id":person,
                "device_id":"device", "source":"routine", "started_at":(now-Duration::minutes(1)).to_rfc3339(),
                "work_identity":identity, "attributes":attributes,
            })).unwrap(),
            redactor: redactor.clone(),
            exclusive: true,
            record_start: true,
            cleanup: cleanup.clone(),
        }, CancellationToken::new())
    };
    enter(
        "success",
        "recovered",
        "manual",
        json!({"work_id":"success"}),
        json!({}),
    )
    .await
    .unwrap()
    .finish(RunState::Succeeded)
    .await
    .unwrap();
    let ticket_url = "http://localhost/workspaces/sample/repos/demo/tickets/1";
    let pull_url = "http://localhost/workspaces/sample/repos/demo/pulls/2";
    let ticket = enter(
        "ticket", "alice", "ticket", json!({"ticket_url":ticket_url,"slot":"internal"}),
        json!({"target.kind":"ticket","target.url":ticket_url,"target.label":"#1","target.title":"Safe title"}),
    ).await.unwrap();
    let pull = enter(
        "pull", "claude", "pull_request_review", json!({"ticket_url":pull_url,"trigger_reason":"pull_request_review"}),
        json!({"target.kind":"pull_request","target.url":pull_url,"target.label":"!2","target.title":"sensitive-fixture"}),
    ).await.unwrap();
    let authored = [
        ("feedback", "pull_request", "pull_request_feedback"),
        ("checks", "ticket", "pull_request_checks"),
    ];
    let mut owned_runs = Vec::new();
    for (id, work_kind, trigger) in authored {
        owned_runs.push(
            enter(
                id,
                id,
                work_kind,
                json!({"ticket_url":pull_url,"trigger_reason":trigger}),
                json!({"target.kind":"pull_request","target.url":pull_url,"target.label":"!2"}),
            )
            .await
            .unwrap(),
        );
    }
    let chat = enter(
        "chat",
        "yuki",
        "chat",
        json!({"channel_id":"C1","event_id":"internal"}),
        json!({"chat.channel":"C1","chat.thread":"T1"}),
    )
    .await
    .unwrap();
    let manual = enter(
        "manual",
        "kenji",
        "manual",
        json!({"work_id":"manual"}),
        json!({}),
    )
    .await
    .unwrap();

    let view = f.get("/members/status").await;
    let targets: std::collections::BTreeMap<_, _> = view["active_works"]
        .as_array()
        .unwrap()
        .iter()
        .map(|work| (work["id"].as_str().unwrap(), &work["target"]))
        .collect();
    assert_eq!(
        targets["ticket"],
        &json!({"kind":"ticket","url":ticket_url,"label":"#1","title":"Safe title"})
    );
    assert_eq!(targets["pull"]["kind"], "pull_request");
    assert_eq!(targets["pull"]["url"], pull_url);
    assert_eq!(targets["pull"]["authored"], false);
    for (id, _, _) in authored {
        assert_eq!(targets[id]["url"], pull_url);
        assert_eq!(targets[id]["authored"], true);
    }
    assert_eq!(
        targets["chat"],
        &json!({"kind":"chat","channel":"C1","thread":"T1"})
    );
    assert_eq!(targets["manual"], &Value::Null);
    assert!(!view.to_string().contains("sensitive-fixture"));
    assert!(!view.to_string().contains("internal"));
    assert_eq!(view["member_routines"], json!([]));
    assert_eq!(
        view["rate_limits"],
        json!({"rate-limited":{"retry_after_at":retry,"retry_after_text":"shortly"}})
    );

    for work in [ticket, pull, chat, manual].into_iter().chain(owned_runs) {
        work.finish(RunState::Succeeded).await.unwrap();
    }
    assert_eq!(f.get("/members/status").await["active_works"], json!([]));
}
