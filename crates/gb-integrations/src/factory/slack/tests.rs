//! Frozen origin/python-host Slack service, message-event and socket contracts.
use super::listener::{Socket, SocketFrame, SocketTransport};
use super::*;
use serde_json::json;
use std::{
    collections::VecDeque,
    sync::atomic::{AtomicUsize, Ordering},
};

#[derive(Default)]
struct MockHttp {
    replies: Mutex<VecDeque<Result<Value, SlackFailure>>>,
    calls: Mutex<Vec<(String, String, Form)>>,
}
impl MockHttp {
    fn with(replies: Vec<Value>) -> Arc<Self> {
        Arc::new(Self {
            replies: Mutex::new(replies.into_iter().map(Ok).collect()),
            ..Self::default()
        })
    }
}
impl SlackTransport for MockHttp {
    fn post<'a>(
        &'a self,
        _: &'a str,
        method: &'a str,
        token: &'a str,
        form: Form,
    ) -> SlackFuture<'a, Value> {
        Box::pin(async move {
            self.calls
                .lock()
                .unwrap()
                .push((method.into(), token.into(), form));
            self.replies
                .lock()
                .unwrap()
                .pop_front()
                .expect("unexpected Web API call")
        })
    }
}
fn service(http: Arc<MockHttp>) -> SlackChatService {
    SlackChatService::new(
        "synthetic-bot".into(),
        "synthetic-app".into(),
        BASE_URL.into(),
        http,
    )
}
fn status() -> WorkflowStatus {
    WorkflowStatus::from_payload(
        &json!({"kind":"workflow_error","reason":"failed","person_id":"alice","run_id":"r1"}),
    )
    .unwrap()
}

#[tokio::test]
async fn web_requests_and_metadata() {
    let http = MockHttp::with(vec![
        json!({"ok":true,"messages":[{"ts":"2.000001","thread_ts":"1.0","user":"U1","text":"<@U2> <@U2|name>"}],"response_metadata":{"next_cursor":"next"}}),
        json!({"ok":true,"messages":[]}),
        json!({"ok":true,"ts":"3.000001"}),
        json!({"ok":true}),
        json!({"ok":true}),
        json!({"ok":true}),
        json!({"ok":false,"error":"already_reacted"}),
    ]);
    let chat = service(http.clone());
    let page = chat
        .list_channel_events(
            "C1",
            ChannelEventsQuery {
                cursor: Some("first".into()),
                since: Some(timestamp("1.000001").unwrap().with_timezone(&chrono::Utc)),
                until: Some(timestamp("9.0").unwrap().with_timezone(&chrono::Utc)),
                limit: 10,
            },
        )
        .await
        .unwrap();
    assert_eq!(page.cursor.as_deref(), Some("next"));
    assert_eq!(page.events[0].message.mentions, vec!["U2"]);
    assert!(page.events[0].is_thread_reply);
    chat.list_thread_events("C1", "1.0", Some("page2".into()), 2)
        .await
        .unwrap();
    let posted = chat
        .post_message("C1", "hello", Some("1.0"), Some(&status()))
        .await
        .unwrap();
    assert_eq!(posted.thread_id, "1.0");
    assert_eq!(posted.occurred_at.timestamp_subsec_micros(), 1);
    // A reaction already there is no failure.
    for reaction in [
        SemanticReaction::Ack,
        SemanticReaction::Agree,
        SemanticReaction::Celebrate,
        SemanticReaction::Support,
    ] {
        chat.add_reaction("C1", "3.000001", reaction).await.unwrap();
    }
    let calls = http.calls.lock().unwrap();
    assert_eq!(calls[0].2["oldest"], "1.000001");
    assert_eq!(calls[0].2["latest"], "9.000000");
    assert_eq!(calls[0].2["inclusive"], "true");
    assert_eq!(calls[0].2["include_all_metadata"], "true");
    assert_eq!(calls[1].2["cursor"], "page2");
    assert_eq!(calls[2].2["thread_ts"], "1.0");
    assert_eq!(
        serde_json::from_str::<Value>(&calls[2].2["metadata"]).unwrap(),
        metadata(&status())
    );
    let names: Vec<_> = calls[3..].iter().map(|c| c.2["name"].as_str()).collect();
    assert_eq!(names, ["white_check_mark", "thumbsup", "tada", "heart"]);
}
#[tokio::test]
async fn channel_pagination_cache_absence_and_repeated_cursor() {
    let repeated = json!({"ok":true,"channels":[],"response_metadata":{"next_cursor":"same"}});
    let http = MockHttp::with(vec![
        json!({"ok":true,"channels":[],"response_metadata":{"next_cursor":"two"}}),
        json!({"ok":true,"channels":[{"id":"C1","name":"dev","name_normalized":"dev-normalized"}]}),
        json!({"ok":true,"channels":[]}),
        repeated.clone(),
        repeated,
    ]);
    let chat = service(http.clone());
    for name in [" #dev-normalized ", "dev-normalized"] {
        assert_eq!(
            chat.resolve_channel_id(name).await.unwrap().as_deref(),
            Some("C1")
        );
    }
    assert_eq!(chat.resolve_channel_id(" # ").await.unwrap(), None);
    assert_eq!(chat.resolve_channel_id("missing").await.unwrap(), None);
    assert_eq!(
        chat.resolve_channel_id("missing").await,
        Err(ServiceError::InvalidResult)
    );
    let calls = http.calls.lock().unwrap();
    assert_eq!(calls.len(), 5);
    assert_eq!(calls[1].2["cursor"], "two");
}
#[tokio::test]
async fn strict_answers_and_error_taxonomy() {
    for bad in [
        json!({}),
        json!({"messages":null}),
        json!({"messages":[1]}),
        json!({"messages":[{"ts":"1.0"},{"ts":"bad"}]}),
        json!({"messages":[],"response_metadata":[]}),
    ] {
        let mut p = bad;
        p["ok"] = json!(true);
        let chat = service(MockHttp::with(vec![p]));
        assert_eq!(
            chat.list_channel_events("C", ChannelEventsQuery::default())
                .await,
            Err(ServiceError::InvalidResult)
        );
    }
    for bad in [json!(null), json!(42), json!("")] {
        let chat = service(MockHttp::with(vec![json!({"ok":true,"user_id":bad})]));
        assert_eq!(
            chat.get_bot_identity().await,
            Err(ServiceError::InvalidResult)
        );
    }
    for bad in [json!(null), json!(42), json!("bad"), json!("")] {
        let chat = service(MockHttp::with(vec![json!({"ok":true,"ts":bad})]));
        assert_eq!(
            chat.post_message("C", "x", None, None).await,
            Err(ServiceError::InvalidResult)
        );
    }
    let chat = service(MockHttp::with(vec![
        json!({"ok":false,"error":"thread_not_found"}),
        json!({"ok":false,"error":"not_in_channel"}),
        json!({"ok":true,"channels":null}),
    ]));
    assert_eq!(
        chat.list_thread_events("C", "1", None, 100).await,
        Err(ServiceError::NotFound)
    );
    assert_eq!(
        chat.add_reaction("C", "1", SemanticReaction::Ack).await,
        Err(ServiceError::Failed)
    );
    assert_eq!(
        chat.resolve_channel_id("x").await,
        Err(ServiceError::InvalidResult)
    );
}
#[test]
fn participant_mentions_and_permalinks() {
    let chat = service(MockHttp::with(vec![]));
    assert_eq!(
        chat.mentioned_user_ids("<@U1> <@U2|name> <@U1>"),
        vec!["U1", "U2"]
    );
    let labels = BTreeMap::from([
        ("U1".into(), "person-one".into()),
        ("U2".into(), "agent_2".into()),
    ]);
    assert_eq!(
        chat.normalize_participant_text("<@U1|name> <@U9>", &labels),
        "@person-one @participant"
    );
    assert_eq!(
        chat.render_participant_text("@PERSON-ONE @agent_2 @unknown", &labels),
        "<@U1> agent_2 @unknown"
    );
    let r = chat
        .parse_message_url("https://team.slack.com/archives/C1/p1234567000001?thread_ts=1.0")
        .unwrap();
    assert_eq!(r.message_id, "1234567.000001");
    assert_eq!(r.thread_id, "1.0");
    for u in [
        "https://team.slack.com/x/C1/p1234567000001",
        "https://team.slack.com/archives/C1/pabc",
        "bad",
    ] {
        assert_eq!(chat.parse_message_url(u), Err(ServiceError::NotFound));
    }
    for url in ["/archives/C/p1000001", "slack.example/archives/C/p1000001"] {
        assert_eq!(chat.parse_message_url(url).unwrap().message_id, "1.000001");
    }
}
#[test]
fn timestamp_event_subtypes_and_status() {
    for ts in ["1.000001", "1783154640.123456", "-1.123456", "0.000000"] {
        assert_eq!(
            time_ts(timestamp(ts).unwrap().with_timezone(&chrono::Utc)),
            ts
        );
    }
    for subtype in [
        "",
        "bot_message",
        "file_share",
        "me_message",
        "thread_broadcast",
    ] {
        let e = event(
            "C",
            &json!({"ts":"2.0","thread_ts":"1.0","subtype":subtype,"metadata":metadata(&status())}),
        )
        .unwrap()
        .unwrap();
        assert!(e.is_thread_reply);
        assert_eq!(e.status, Some(status()));
        assert_eq!(e.message.is_bot_message, subtype == "bot_message");
    }
    for subtype in ["channel_join", "message_changed", "message_deleted"] {
        assert!(event("C", &json!({"subtype":subtype})).unwrap().is_none());
    }
    for ts in ["", "bad", "1.bad"] {
        assert!(event("C", &json!({"ts":ts})).is_err());
    }
    assert_eq!(
        event("C", &json!({"ts":"1.0","metadata":{"event_type":"other"}}))
            .unwrap()
            .unwrap()
            .status,
        None
    );
}

struct MockSocket {
    frames: VecDeque<Option<String>>,
    acks: Arc<Mutex<Vec<String>>>,
}
impl Socket for MockSocket {
    fn receive(&mut self) -> SlackFuture<'_, Option<SocketFrame>> {
        Box::pin(async move {
            match self.frames.pop_front() {
                Some(v) => Ok(v.map(SocketFrame::Text)),
                None => std::future::pending().await,
            }
        })
    }
    fn send(&mut self, value: String) -> SlackFuture<'_, ()> {
        self.acks.lock().unwrap().push(value);
        Box::pin(async { Ok(()) })
    }
    fn ping(&mut self, _: Vec<u8>) -> SlackFuture<'_, ()> {
        Box::pin(async { Ok(()) })
    }
    fn close(&mut self) -> SlackFuture<'_, ()> {
        Box::pin(async { Ok(()) })
    }
}
#[derive(Default)]
struct MockSockets(Mutex<VecDeque<MockSocket>>);
impl SocketTransport for MockSockets {
    fn connect<'a>(&'a self, _: &'a str) -> SlackFuture<'a, Box<dyn Socket>> {
        Box::pin(async move {
            Ok(Box::new(self.0.lock().unwrap().pop_front().unwrap()) as Box<dyn Socket>)
        })
    }
}
fn envelope(id: &str, ts: &str) -> String {
    json!({"type":"events_api","envelope_id":id,"payload":{"event":{"type":"message","channel":"C","ts":ts}}}).to_string()
}
async fn until(mut condition: impl FnMut() -> bool) {
    tokio::time::timeout(Duration::from_secs(3), async {
        while !condition() {
            tokio::task::yield_now().await;
        }
    })
    .await
    .unwrap();
}
#[tokio::test]
async fn permanent_socket_auth_never_retries_or_restarts() {
    let http = MockHttp::with(vec![json!({"ok":false,"error":"invalid_auth"})]);
    let listener = SlackListener::with_socket(
        "synthetic".into(),
        BASE_URL.into(),
        http.clone(),
        Arc::new(MockSockets::default()),
        Arc::new(|| {}),
    );
    listener.start().await.unwrap();
    until(|| listener.auth_failed()).await;
    listener.stop().await.unwrap();
    listener.start().await.unwrap();
    assert!(listener.auth_failed());
    assert!(!listener.connected());
    assert_eq!(http.calls.lock().unwrap().len(), 1);
}
struct CountingBlockedHttp(AtomicUsize);
impl SlackTransport for CountingBlockedHttp {
    fn post<'a>(&'a self, _: &'a str, _: &'a str, _: &'a str, _: Form) -> SlackFuture<'a, Value> {
        Box::pin(async move {
            self.0.fetch_add(1, Ordering::SeqCst);
            std::future::pending().await
        })
    }
}
/// A Socket Mode open that hangs is given up after ten seconds and tried
/// again a second later; a stop ends a hanging open at once.
#[tokio::test(start_paused = true)]
async fn socket_open_timeout_retries_and_stop_cancels_a_hanging_open() {
    let http = Arc::new(CountingBlockedHttp(AtomicUsize::new(0)));
    let listener = SlackListener::with_socket(
        "synthetic".into(),
        BASE_URL.into(),
        http.clone(),
        Arc::new(MockSockets::default()),
        Arc::new(|| {}),
    );
    listener.start().await.unwrap();
    tokio::task::yield_now().await;
    assert_eq!(http.0.load(Ordering::SeqCst), 1);
    tokio::time::advance(Duration::from_secs(10)).await;
    tokio::task::yield_now().await;
    assert!(!listener.connected());
    assert!(!listener.auth_failed());
    assert_eq!(http.0.load(Ordering::SeqCst), 1);
    tokio::time::advance(Duration::from_secs(1)).await;
    tokio::task::yield_now().await;
    assert_eq!(http.0.load(Ordering::SeqCst), 2);
    let before = tokio::time::Instant::now();
    listener.stop().await.unwrap();
    assert_eq!(tokio::time::Instant::now(), before);
    tokio::time::advance(Duration::from_secs(20)).await;
    assert_eq!(http.0.load(Ordering::SeqCst), 2);
}
#[test]
fn slack_answer_error_classification() {
    assert!(serde_json::from_value::<SemanticReaction>(json!("unknown")).is_err());
    for code in [
        "invalid_auth",
        "not_authed",
        "token_revoked",
        "token_expired",
        "account_inactive",
        "no_permission",
        "not_allowed_token_type",
    ] {
        assert!(
            matches!(answer(json!({"ok":false,"error":code})),Err(SlackFailure::Auth(safe)) if safe==code)
        );
    }
    for payload in [
        json!({}),
        json!({"ok":false}),
        json!({"ok":false,"error":"unknown_code"}),
    ] {
        assert_eq!(answer(payload), Err(SlackFailure::Api));
    }
    for payload in [json!(null), json!([]), json!("invalid JSON shape")] {
        assert_eq!(answer(payload), Err(SlackFailure::InvalidResult));
    }
    let root = event("C", &json!({"ts":"1.0","bot_id":"B1","text":""}))
        .unwrap()
        .unwrap();
    assert_eq!(root.message.thread_id, "1.0");
    assert!(!root.is_thread_reply);
    assert!(root.message.is_bot_message);
    assert_eq!(root.message.author_id, None);
    assert_eq!(root.status, None);
    for metadata in [
        json!(null),
        json!("not a mapping"),
        json!({"event_type":"other","event_payload":{"kind":"workflow_error"}}),
        json!({"event_type":"guildbotics.workflow_status","event_payload":"bad"}),
        json!({"event_type":"guildbotics.workflow_status","event_payload":{"kind":"other","reason":"failed","person_id":"a"}}),
        json!({"event_type":"guildbotics.workflow_status","event_payload":{"kind":"workflow_error","reason":"unknown"}}),
    ] {
        assert_eq!(
            event("C", &json!({"ts":"1.0","metadata":metadata}))
                .unwrap()
                .unwrap()
                .status,
            None
        );
    }
}

#[tokio::test]
async fn envelopes_without_a_conversation_are_acked_and_never_queued() {
    let acks = Arc::new(Mutex::new(Vec::new()));
    let sockets = Arc::new(MockSockets::default());
    let mut frames: VecDeque<_> = [json!({"type":"hello"}),json!({"type":"events_api","payload":null}),json!({"type":"events_api","payload":{"event":{"type":"reaction_added","channel":"C","ts":"1.0"}}}),json!({"type":"events_api","payload":{"event":{"type":"message","ts":"1.0"}}}),json!({"type":"events_api","payload":{"event":{"type":"message","channel":"C","ts":"1.0","subtype":"message_deleted"}}})].into_iter().enumerate().map(|(i,mut p)|{p["envelope_id"]=json!(i.to_string());Some(p.to_string())}).collect();
    frames.push_front(Some("bad JSON".into()));
    sockets.0.lock().unwrap().push_back(MockSocket {
        frames,
        acks: acks.clone(),
    });
    let listener = SlackListener::with_socket(
        "synthetic".into(),
        BASE_URL.into(),
        MockHttp::with(vec![json!({"ok":true,"url":"wss://synthetic"})]),
        sockets,
        Arc::new(|| {}),
    );
    listener.start().await.unwrap();
    until(|| acks.lock().unwrap().len() == 5).await;
    listener.stop().await.unwrap();
    assert!(listener.drain_events().is_empty());
}

// The real websocket adapter must expose pong frames to the listener. Text
// traffic and unsolicited pongs cannot substitute for the matching reply.
#[tokio::test(start_paused = true)]
async fn websocket_keepalive_detects_blackhole_and_reconnects() {
    use futures_util::{SinkExt, StreamExt};
    use tokio_tungstenite::tungstenite::Message;
    let server = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("ws://{}", server.local_addr().unwrap());
    let pings = Arc::new(AtomicUsize::new(0));
    let observed = pings.clone();
    let server_task = tokio::spawn(async move {
        let mut handlers = tokio::task::JoinSet::new();
        for connection in 0..2 {
            let (stream, _) = server.accept().await.unwrap();
            stream.set_nodelay(true).unwrap();
            let count = observed.clone();
            handlers.spawn(async move {
                let mut socket = tokio_tungstenite::accept_async(stream).await.unwrap();
                if connection == 1 {
                    socket
                        .send(Message::Text(envelope("after-reconnect", "1.0").into()))
                        .await
                        .unwrap();
                }
                while let Some(Ok(frame)) = socket.next().await {
                    match frame {
                        Message::Ping(payload) => {
                            count.fetch_add(1, Ordering::SeqCst);
                            if connection == 0 {
                                // send replaces tungstenite's automatically queued pong.
                                socket
                                    .send(Message::Pong(b"wrong-payload".to_vec().into()))
                                    .await
                                    .unwrap();
                                socket.send(Message::Text("{}".into())).await.unwrap();
                                // Keep the TCP connection open, without flushing another pong.
                                std::future::pending::<()>().await;
                            } else {
                                socket.send(Message::Pong(payload)).await.unwrap();
                            }
                        }
                        Message::Close(_) => break,
                        _ => {}
                    }
                }
            });
        }
        while let Some(result) = handlers.join_next().await {
            result.unwrap();
        }
    });
    let http = MockHttp::with(vec![
        json!({"ok":true,"url":url}),
        json!({"ok":true,"url":url}),
    ]);
    let listener = SlackListener::new("synthetic".into(), BASE_URL.into(), http, Arc::new(|| {}));
    async fn settle() {
        for _ in 0..200 {
            tokio::task::yield_now().await;
        }
    }
    listener.start().await.unwrap();
    settle().await;
    assert!(listener.connected());
    tokio::time::advance(Duration::from_secs(19)).await;
    settle().await;
    assert_eq!(pings.load(Ordering::SeqCst), 0);
    tokio::time::advance(Duration::from_secs(1)).await;
    settle().await;
    assert_eq!(pings.load(Ordering::SeqCst), 1);
    tokio::time::advance(Duration::from_secs(19)).await;
    settle().await;
    assert!(listener.connected());
    tokio::time::advance(Duration::from_secs(1)).await;
    settle().await;
    assert!(!listener.connected());
    // Close timeout is bounded by one second, followed by the frozen retry delay.
    tokio::time::advance(Duration::from_secs(1)).await;
    settle().await;
    tokio::time::advance(Duration::from_secs(1)).await;
    settle().await;
    assert!(listener.connected());
    assert_eq!(listener.drain_events().len(), 1);
    for _ in 0..3 {
        tokio::time::advance(Duration::from_secs(20)).await;
        settle().await;
        assert!(listener.connected());
    }
    assert!(pings.load(Ordering::SeqCst) >= 3);
    listener.stop().await.unwrap();
    assert!(!listener.connected());
    server_task.abort();
}

#[tokio::test]
async fn credential_checks_keep_only_known_codes() {
    let http = Arc::new(MockHttp::default());
    http.replies.lock().unwrap().extend([
        Ok(json!({"ok":false,"error":"ratelimited"})),
        Err(SlackFailure::Unavailable),
        Ok(json!({"ok":false,"error":"synthetic_private_secret"})),
        Ok(json!({"ok":true})),
    ]);
    let chat = service(http);
    let checks = chat.check_credentials().await.unwrap();
    assert_eq!(
        checks[0].error,
        "integrations.slack.chat_service.api_failed"
    );
    assert_eq!(checks[0].error_args["code"], "ratelimited");
    assert_eq!(
        checks[1].error,
        "integrations.slack.chat_service.request_failed"
    );
    assert!(checks[1].error_args.is_empty());
    let checks = chat.check_credentials().await.unwrap();
    assert_eq!(checks[0].status, CredentialStatus::Failed);
    assert!(!format!("{checks:?}").contains("synthetic_private_secret"));
}

#[tokio::test]
async fn websocket_tls_without_process_provider_rejects_invalid_peer_without_panicking() {
    use tokio::io::AsyncWriteExt;
    assert!(rustls::crypto::CryptoProvider::get_default().is_none());
    let server = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("wss://{}", server.local_addr().unwrap());
    let server_task = tokio::spawn(async move {
        let (mut stream, _) = server.accept().await.unwrap();
        stream.write_all(b"invalid TLS peer").await.unwrap();
    });
    let result = tokio::time::timeout(
        Duration::from_secs(5),
        super::listener::WebSocketTransport.connect(&url),
    )
    .await
    .unwrap();
    assert!(matches!(result, Err(SlackFailure::Unavailable)));
    server_task.await.unwrap();
    assert!(rustls::crypto::CryptoProvider::get_default().is_none());
}
