use super::*;

/// A Socket Mode open Slack refuses over HTTP, or answers without a socket
/// address, is tried again: the member is not shown as failing
/// authentication, and once a socket opens, an event it sends in a binary
/// frame is acked and received. A channel whose name Slack fails to look up
/// counts as a reception error and leaves the member missing a channel.
#[tokio::test(start_paused = true)]
async fn a_slack_socket_that_does_not_open_is_tried_again_and_reads_binary_frames() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    let slack = crate::config_api::tests::providers::slack().await;
    *slack.mode.lock().unwrap() = "unsteady".into();
    // The event is in a channel the member does not take part in.
    *slack.envelopes.lock().unwrap() = vec![
        json!({"type":"events_api","envelope_id":"E1","payload":{"event":
        {"type":"message","channel":"C0OTHER","user":"U0OWNER","text":"hello","ts":"1800000000.000100"}}}),
    ];
    entry.use_slack(&slack);
    entry.member(json!({"is_active":true,"message_channels":[
        {"name":"general","chat":{"channel_id":"C0GENERAL"}},{"name":"design","chat":{"enabled":true}}]}));
    entry.call("POST", "/scheduler/start", json!({})).await;
    until(|| *slack.acks.lock().unwrap() == ["E1"]).await;
    let events =
        async || entry.call("GET", "/scheduler/status", Value::Null).await.1["events"].clone();
    entry
        .until(async || events().await["events_drained_count"] == 1)
        .await;
    let events = events().await;
    assert_eq!(events["events_auth_failed_count"], 0);
    assert_eq!(events["events_error_count"], 1, "{events}");
    assert_eq!(events["events_missing_channel_persons"], json!(["aiko"]));
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// The comments a ticket gets when its patrol run fails, while talk_as,
/// asked for the member's words of the failure, gives `talk_as`.
async fn failure_comments(talk_as: Value) -> Vec<String> {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        ..Default::default()
    })
    .paced();
    let failed = json!({"failure":{"command":false,"type":"CommandError","message":"broke"}});
    entry.stand_in(Arc::new(move |guest| {
        let request: Value = serde_json::from_slice(&guest.stdin).unwrap();
        let reply = if request["name"] == "functions/talk_as" {
            talk_as.clone()
        } else {
            failed.clone()
        };
        Box::pin(async move { Ok(serde_json::from_value(reply).unwrap()) })
    }));
    let ticket = ready_ticket(&entry, "Fix login").await;
    let key = ticket.rsplit('/').next().unwrap();
    let owner = &entry.branvil().owner;
    let comments = async || {
        let page = owner.page("comments".into(), None, None);
        let comments = owner.tickets_list_comments("acme/demo", key, page).await;
        let bodies = comments.unwrap().items.into_iter().map(|c| c.body);
        bodies.collect::<Vec<_>>()
    };
    entry.call("POST", "/scheduler/start", json!({})).await;
    entry.until(async || !comments().await.is_empty()).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
    comments().await
}

/// A failed ticket run leaves on the ticket what the member says of the
/// failure through talk_as, trimmed.
#[tokio::test(start_paused = true)]
async fn a_failed_ticket_run_comments_what_talk_as_says_of_it() {
    let said = json!({"result":{"content":" \nSafe explanation. \n"}});
    assert_eq!(failure_comments(said).await, ["Safe explanation."]);
}

/// When talk_as fails too, the failed ticket run's comment is the plain
/// failure notice.
#[tokio::test(start_paused = true)]
async fn a_failed_ticket_run_whose_talk_as_fails_comments_the_plain_notice() {
    let failed = json!({"failure":{"command":false,"type":"CommandError","message":"broke"}});
    let notice = crate::i18n::t("en", "drivers.task_scheduler.task_error", &[("hours", "3")]);
    assert_eq!(failure_comments(failed).await, [notice]);
}
