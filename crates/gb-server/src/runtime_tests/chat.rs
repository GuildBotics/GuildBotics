//! Entry contracts of the chat side of the execution runtime.
use super::*;

fn chat_only() -> crate::service_settings::Settings {
    crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    }
}

/// A bot the team does not know is named to the member's run by an
/// `agent_N` label, apart from the people in the thread.
#[tokio::test(start_paused = true)]
async fn a_bot_outside_the_team_is_shown_to_the_run_as_an_agent_label() {
    let entry = Entry::new(chat_only()).paced();
    let (sent, mut received) = tokio::sync::mpsc::unbounded_channel::<Vec<u8>>();
    entry.stand_in(Arc::new(move |guest| {
        sent.send(guest.stdin).unwrap();
        Box::pin(async { Ok(gb_wire::CommandReply::default()) })
    }));
    // Another bot answers in the thread right after the owner asks.
    let later = (chrono::Utc::now() + chrono::Duration::seconds(1)).to_rfc3339();
    let bot = json!({"message_id":"M2","thread_id":"M1","author":"helper-bot","bot":true,"text":"I can check the logs.","occurred_at":later});
    entry.ask_in_local_chat_after(&[bot]).await;
    let mut request = vec![];
    entry
        .until(async || {
            request = received.try_recv().unwrap_or_default();
            !request.is_empty()
        })
        .await;
    let request: Value = serde_json::from_slice(&request).unwrap();
    let prompt = &request["invocation"]["payload"]["prompt"];
    let said: Vec<_> = prompt["unprocessed_messages"]
        .as_array()
        .unwrap()
        .iter()
        .map(|m| {
            (
                m["author"].as_str().unwrap(),
                m["content"].as_str().unwrap(),
            )
        })
        .collect();
    assert_eq!(
        said,
        [
            ("user_1", "@aiko can you look?"),
            ("agent_1", "I can check the logs.")
        ]
    );
    entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
}

/// A channel subscribed by a name the chat service does not know shows the
/// member as missing a channel, while the reception keeps running.
#[tokio::test(flavor = "multi_thread")]
async fn a_channel_name_that_does_not_resolve_shows_the_member_missing_a_channel() {
    let entry = Entry::new(chat_only());
    entry.member(json!({"is_active":true,"message_channels":[{"name":"design","chat":{"participation":"strict"}}]}));
    let (status, started) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::OK, "{started}");
    let events = &started["events"];
    assert_eq!(events["state"], "running", "{events}");
    assert_eq!(events["events_missing_channel_persons"], json!(["aiko"]));
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A message that arrives while another process holds the shared writes is
/// kept, whether received live or read from the history, and reaches the
/// member once the writes are free again.
#[tokio::test(start_paused = true)]
async fn a_message_received_while_shared_writes_are_busy_reaches_the_member_later() {
    let entry = Entry::new(chat_only()).paced();
    guest(&entry, chat_steps);
    // With the history read only at the start and then once a day, only the
    // live reception brings the first messages in.
    entry.member(json!({"is_active":true,"message_channels":[{"name":"general","chat":{"channel_id":"C1","backfill_interval_seconds":86400}}]}));
    let channel = entry
        .workspace()
        .join(".guildbotics/local/services/chat/C1.jsonl");
    std::fs::create_dir_all(channel.parent().unwrap()).unwrap();
    // Room for a message the chat service will list in its history without
    // delivering it live.
    std::fs::write(&channel, format!("{:300}\n", "{}")).unwrap();
    entry.call("POST", "/scheduler/start", json!({})).await;
    let say = |message: Value| {
        let mut said = std::fs::read_to_string(&channel).unwrap_or_default();
        said.push_str(&format!("{message}\n"));
        std::fs::write(&channel, said).unwrap();
    };
    let at = || chrono::Utc::now().to_rfc3339();
    say(
        json!({"message_id":"M1","thread_id":"M1","author":"owner","text":"@local-aiko can you look?","occurred_at":at()}),
    );
    let store = entry.chat_store();
    let replies = || {
        lines(&channel)
            .iter()
            .filter(|l| l["text"] == "On it.")
            .count()
    };
    let processed = || {
        let cursor = store.cursor("local", "aiko", "C1").unwrap();
        cursor["processed_event_ids"].as_array().map_or(0, Vec::len)
    };
    // The question and the member's own reply are settled: nothing writes.
    entry
        .until(async || replies() == 1 && processed() == 2)
        .await;
    let held =
        gb_base::shared_writes::IdentityLock::acquire(&entry.native.identity_root, Duration::ZERO)
            .unwrap();
    say(
        json!({"message_id":"M3","thread_id":"M1","author":"owner","text":"@local-aiko one more thing?","occurred_at":at()}),
    );
    // The message leaves the chat service while the writes are busy, and is
    // not saved yet.
    entry
        .until(async || {
            let (_, view) = entry.call("GET", "/scheduler/status", Value::Null).await;
            view["events"]["events_drained_count"] == 3
        })
        .await;
    assert!(store.pending("local", "aiko", "C1").unwrap().is_empty());
    drop(held);
    entry
        .until(async || replies() == 2 && processed() == 4)
        .await;
    // The next history read finds a message that never arrived live while
    // the writes are busy, and shows the member catching up.
    let held =
        gb_base::shared_writes::IdentityLock::acquire(&entry.native.identity_root, Duration::ZERO)
            .unwrap();
    let missed = json!({"message_id":"M5","thread_id":"M5","author":"owner","text":"@local-aiko and this?","occurred_at":at()}).to_string();
    let mut said = std::fs::read(&channel).unwrap();
    said[..missed.len()].copy_from_slice(missed.as_bytes());
    std::fs::write(&channel, said).unwrap();
    tokio::time::advance(Duration::from_secs(86400)).await;
    let heartbeat = crate::member::chat_updates::Heartbeat::new(entry.workspace());
    let heartbeat = heartbeat.path("local", "aiko", "C1");
    entry
        .until(async || {
            std::fs::read_to_string(&heartbeat)
                .unwrap_or_default()
                .contains("catching_up")
        })
        .await;
    drop(held);
    entry.until(async || replies() == 3).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A member's reply that mentions a teammate records the handoff in the
/// thread, for the member's later runs there.
#[tokio::test(start_paused = true)]
async fn a_reply_mentioning_a_teammate_records_the_handoff_in_the_thread() {
    let entry = Entry::new(chat_only()).paced();
    let config = ".guildbotics/config/team/members/yuki";
    let identity = json!({"person_id":"yuki","name":"Yuki","person_type":"agent","profile":{}});
    for (root, file, value) in [
        (&entry.native.identity_root, "identity.yml", identity),
        (
            &entry.native.workspace,
            "member.yml",
            json!({"is_active":false}),
        ),
    ] {
        std::fs::create_dir_all(root.join(config)).unwrap();
        std::fs::write(root.join(config).join(file), value.to_string()).unwrap();
    }
    fn handoff(command: &Value) -> MemberSteps {
        let mut steps = chat_steps(command);
        steps[1].1 = "@local-yuki can you take the design?".into();
        steps
    }
    guest(&entry, handoff);
    let channel = entry.ask_in_local_chat().await;
    let store = entry.chat_store();
    let thread = || store.thread("local", "aiko", "C1", "M1").unwrap();
    // The thread's participants are saved after its handoffs.
    entry
        .until(async || thread()["participants"].is_array())
        .await;
    let reply = lines(&channel).remove(1);
    let handoff = &thread()["handoffs"][0];
    assert_eq!(handoff["person_id"], "yuki");
    assert_eq!(handoff["message_id"], reply["message_id"]);
    assert_eq!(handoff["text"], "@local-yuki can you take the design?");
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}
