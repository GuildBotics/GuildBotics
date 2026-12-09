use super::*;
use crate::chat::*;
use gb_base::service::*;
use serde_json::json;
use std::{fs, sync::Arc};
#[tokio::test]
async fn unreadable_channels_bad_cursors_and_partial_lines() {
    let d = tempfile::tempdir().unwrap();
    let c = LocalChat::new(d.path().into(), "local-aiko", "Aiko");
    assert_eq!(
        c.list_thread_events("missing", "root", None, 30)
            .await
            .unwrap_err(),
        ServiceError::NotFound
    );
    fs::create_dir_all(d.path().join("chat/unreadable.jsonl")).unwrap();
    assert_eq!(
        c.list_thread_events("unreadable", "root", None, 30)
            .await
            .unwrap_err(),
        ServiceError::Failed
    );
    assert_eq!(
        c.list_channel_events("unreadable", ChannelEventsQuery::default())
            .await
            .unwrap_err(),
        ServiceError::Failed
    );
    let listener = LocalListener::new(d.path().into(), Arc::new(|| {}));
    listener.start().await.unwrap();
    // A line still being written is read once it ends.
    let file = d.path().join("chat/events.jsonl");
    fs::write(
        &file,
        br#"{"message_id":"good","occurred_at":"2026-01-01T00:00:00Z"}"#,
    )
    .unwrap();
    tokio::time::sleep(std::time::Duration::from_millis(180)).await;
    assert!(listener.drain_events().is_empty());
    use std::io::Write;
    let mut appended = fs::OpenOptions::new().append(true).open(&file).unwrap();
    appended.write_all(b"\n").unwrap();
    tokio::time::sleep(std::time::Duration::from_millis(180)).await;
    let events = listener.drain_events();
    assert_eq!(events.len(), 1);
    assert_eq!(events[0].message.message_id, "good");
    listener.stop().await.unwrap();
    for cursor in ["bad", "²"] {
        let query = ChannelEventsQuery {
            cursor: Some(cursor.into()),
            ..Default::default()
        };
        assert_eq!(
            c.list_channel_events("events", query).await.unwrap_err(),
            ServiceError::InvalidContinuation
        );
        assert_eq!(
            c.list_thread_events("events", "good", Some(cursor.into()), 30)
                .await
                .unwrap_err(),
            ServiceError::InvalidContinuation
        );
    }
}
#[tokio::test]
async fn a_post_with_status_is_listed_with_it_in_an_inclusive_window() {
    let d = tempfile::tempdir().unwrap();
    let c = LocalChat::new(d.path().into(), "local-aiko", "Aiko");
    let status = WorkflowStatus::from_payload(
        &json!({"kind":"workflow_error","reason":"failed","person_id":"aiko"}),
    )
    .unwrap();
    let text = "@local-aiko @local-bob @local-aiko";
    let post = c
        .post_message("window", text, None, Some(&status))
        .await
        .unwrap();
    let q = ChannelEventsQuery {
        since: Some(post.occurred_at.to_utc()),
        until: Some(post.occurred_at.to_utc()),
        ..Default::default()
    };
    let page = c.list_channel_events("window", q).await.unwrap();
    assert_eq!(page.events.len(), 1);
    assert_eq!(page.events[0].status, Some(status));
    assert_eq!(
        page.events[0].message.mentions,
        vec!["local-aiko", "local-bob"]
    );
}
#[tokio::test]
async fn posts_after_a_future_clock_tick_still_follow_in_order() {
    let d = tempfile::tempdir().unwrap();
    fs::create_dir_all(d.path().join("chat")).unwrap();
    fs::write(
        d.path().join("chat/clock.jsonl"),
        b"{\"message_id\":\"first\",\"occurred_at\":\"2099-01-01T00:00:00Z\",\"text\":\"first\"}\n",
    )
    .unwrap();
    let c = LocalChat::new(d.path().into(), "local-aiko", "Aiko");
    let first = c.post_message("clock", "second", None, None).await.unwrap();
    let second = c.post_message("clock", "third", None, None).await.unwrap();
    assert_eq!(
        second.occurred_at - first.occurred_at,
        chrono::Duration::microseconds(1)
    );
    let all = c
        .list_channel_events("clock", ChannelEventsQuery::default())
        .await
        .unwrap();
    assert_eq!(
        all.events
            .iter()
            .map(|e| e.message.text.as_str())
            .collect::<Vec<_>>(),
        vec!["first", "second", "third"]
    );
}
