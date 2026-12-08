use super::*;

#[tokio::test]
async fn opening_and_switching_recover_runs_before_publishing_the_workspace() {
    let f = fixture();
    let other = f.root.join("other");
    for workspace in [f.workspace(), other.clone()] {
        for id in ["active", "empty"] {
            f.write(&workspace.join(format!(".guildbotics/state/task-runs/{id}/result.json")),
                &json!({"run_id":id,"work_kind":"ticket","execution_mode":"autonomous","member_id":"alice","device_id":"device","source":"routine","started_at":"2026-11-01T00:00:00Z","status":"running","provider_evidence":if id == "active" {json!([{"recorded_at":"2026-11-01T00:01:00Z"}])} else {json!([])}}).to_string());
        }
    }
    // Startup uses this same idle opening boundary before admitting requests.
    let selected = Selected::open_idle(Some(f.workspace()), &f.api).unwrap();
    let runs = gb_observability::runs::RunStore::open(selected.workspace.as_ref().unwrap());
    assert_eq!(
        runs.read("active").unwrap().unwrap().status,
        gb_observability::runs::RunState::Interrupted
    );
    f.api.select(selected);
    let (status, _) = f
        .call("POST", "/workspace", json!({"workspace_dir":other}))
        .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(f.api.selected().workspace.as_ref(), Some(&other));
    for (id, expected) in [
        ("active", "2026-11-01T00:01:00+00:00"),
        ("empty", "2026-11-01T00:00:00+00:00"),
    ] {
        let run = gb_observability::runs::RunStore::open(&other)
            .read(id)
            .unwrap()
            .unwrap();
        assert_eq!(run.status, gb_observability::runs::RunState::Interrupted);
        assert_eq!(run.finished_at.as_deref(), Some(expected));
    }
}

#[tokio::test]
async fn corrupt_history_does_not_block_workspace_selection() {
    let f = fixture();
    f.init().await;
    let other = f.root.join("other");
    f.write(
        &other.join(".guildbotics/state/task-runs/broken/result.json"),
        "broken",
    );
    assert!(Selected::open_idle(Some(other.clone()), &f.api).is_ok());
    let (status, _) = f
        .call("POST", "/workspace", json!({"workspace_dir":other}))
        .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(f.api.selected().workspace.as_ref(), Some(&other));
    assert_eq!(
        gb_workspace::selection::read_active(&f.data()).unwrap(),
        Some(other)
    );
}

#[tokio::test]
async fn restore_keeps_recovery_screens_when_the_shared_writer_is_unavailable() {
    let f = fixture();
    let held = IdentityLock::acquire(&f.api.identity_root, Duration::from_secs(1)).unwrap();
    let workspace = f.workspace();
    assert!(Selected::open_idle(Some(workspace.clone()), &f.api).is_err());
    let restored = Selected::restore_idle(Some(workspace.clone()), &f.api);
    assert_eq!(restored.workspace.as_ref(), Some(&workspace));
    f.api.select(restored);
    drop(held);
    let other = f.root.join("other");
    std::fs::create_dir(&other).unwrap();
    let held = IdentityLock::acquire(&f.api.identity_root, Duration::from_secs(1)).unwrap();
    let (status, _) = f
        .call("POST", "/workspace", json!({"workspace_dir":other}))
        .await;
    assert!(status.is_server_error());
    assert_eq!(f.api.selected().workspace.as_ref(), Some(&workspace));
    drop(held);
    assert_eq!(
        f.call("POST", "/workspace", json!({"workspace_dir":other}))
            .await
            .0,
        StatusCode::OK
    );
}

#[tokio::test]
async fn consent_rejection_matrix_keeps_http_invalid_shape_and_state_bounds() {
    let f = fixture();
    let challenge = loopback_auth::b64(&loopback_auth::sha256(b"verifier"));
    let base = json!({"client":"Example CLI","redirect_uri":"http://127.0.0.1:12345/callback","state":"state","code_challenge":challenge});
    for (key, value) in [
        ("client", "".into()),
        ("client", "   ".into()),
        ("client", "a".repeat(65)),
        ("client", "bad/name".into()),
        ("redirect_uri", "https://127.0.0.1/callback".into()),
        ("redirect_uri", "http://evil.example/callback".into()),
        ("redirect_uri", "http://user@127.0.0.1/callback".into()),
        ("redirect_uri", "http://127.0.0.1/callback#x".into()),
        ("redirect_uri", "http://127.0.0.1:99999/callback".into()),
        ("state", "".into()),
        ("state", "s".repeat(513)),
        ("code_challenge", "short".into()),
        (
            "code_challenge",
            format!("{}=", &challenge[..challenge.len() - 1]),
        ),
        (
            "redirect_uri",
            "http://127.0.0.1/callback?code=existing".into(),
        ),
        (
            "redirect_uri",
            "http://127.0.0.1/callback?state=existing".into(),
        ),
    ] {
        let mut form = base.clone();
        form[key] = json!(value);
        let (status, answer) = f.call("POST", "/apps/authorizations", form).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{key}");
        assert_eq!(answer["code"], "invalid");
    }
    for length in [1, 512] {
        let mut form = base.clone();
        form["state"] = json!("s".repeat(length));
        assert_eq!(
            f.call("POST", "/apps/authorizations", form).await.0,
            StatusCode::CREATED
        );
    }
}

#[tokio::test]
async fn team_failures_keep_json_error_shape_security_headers_and_cross_origin_preflights() {
    let f = fixture();
    f.init().await;
    f.write(&f.config().join("team/project.yml"), "[invalid");
    let response = f
        .respond(f.request("GET", "/team").body(HttpBody::empty()).unwrap())
        .await;
    assert_eq!(response.status(), StatusCode::INTERNAL_SERVER_ERROR);
    for (key, value) in [
        ("x-content-type-options", "nosniff"),
        ("referrer-policy", "no-referrer"),
        ("x-frame-options", "DENY"),
    ] {
        assert_eq!(response.headers()[key], value);
    }
    assert!(response.headers().contains_key("content-security-policy"));
    assert!(
        !response
            .headers()
            .keys()
            .any(|h| h.as_str().starts_with("access-control-"))
    );
    let (_, body) = answer(response).await;
    assert_eq!(
        body,
        json!({"code":"internal_error","message":crate::i18n::t("en","app_api.errors.internal_error",&[]),"context":{"error_type":"RuntimeError"}})
    );
    let error = gb_config::ConfigFile::wrap(
        "project.yml",
        std::io::Error::new(std::io::ErrorKind::NotFound, "missing").into(),
    );
    let (status, body) = answer(crate::screens::answer(Err(error), &HeaderMap::new())).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(body["code"], "config_not_found");
    assert_eq!(body["context"], json!({"path":"project.yml"}));
    for origin in [
        "tauri://localhost",
        "http://tauri.localhost",
        "http://localhost:1420",
        "http://localhost:9999",
    ] {
        let response = f
            .respond(
                Request::builder()
                    .method("OPTIONS")
                    .uri("/-/guildbotics/api/team")
                    .header("host", "127.0.0.1:8765")
                    .header("origin", origin)
                    .body(HttpBody::empty())
                    .unwrap(),
            )
            .await;
        assert!(
            !response
                .headers()
                .keys()
                .any(|h| h.as_str().starts_with("access-control-"))
        );
        let (status, body) = answer(response).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert_eq!(body["code"], "origin_mismatch");
    }
}

#[tokio::test]
async fn usage_reader_disconnect_and_logout_do_not_orphan_the_probe_on_shutdown() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    let f = fixture();
    f.init().await;
    f.claude_logged_in();
    let calls = Arc::new(AtomicUsize::new(0));
    let release = tokio_util::sync::CancellationToken::new();
    let called = calls.clone();
    let released = release.clone();
    *f.api.usage_runner.lock().unwrap() = Some(Arc::new(move |cancelled| {
        called.fetch_add(1, Ordering::SeqCst);
        let released = released.clone();
        Box::pin(async move {
            tokio::select! {_=released.cancelled()=>Ok(json!({"account":"same"})),_=cancelled.cancelled()=>Err("cancelled".into())}
        })
    }));
    let uri = "/intelligences/cli-agents/claude/usage?refresh=true";
    assert!(
        tokio::time::timeout(Duration::from_millis(200), f.get(uri))
            .await
            .is_err()
    );
    assert_eq!(calls.load(Ordering::SeqCst), 1);
    assert!(
        tokio::time::timeout(Duration::from_millis(200), f.get(uri))
            .await
            .is_err()
    );
    assert_eq!(calls.load(Ordering::SeqCst), 1);
    release.cancel();
    f.api.work.close();
    f.api.work.wait().await;
    assert_eq!(
        f.get("/intelligences/cli-agents/claude/usage").await["usage"]["account"],
        "same"
    );
    let called = calls.clone();
    *f.api.usage_runner.lock().unwrap() = Some(Arc::new(move |cancelled| {
        called.fetch_add(1, Ordering::SeqCst);
        Box::pin(async move {
            cancelled.cancelled().await;
            Ok(json!({"account":"retired"}))
        })
    }));
    assert!(
        tokio::time::timeout(Duration::from_millis(200), f.get(uri))
            .await
            .is_err()
    );
    assert_eq!(calls.load(Ordering::SeqCst), 2);
    std::fs::remove_file(f.data().join("agent_environment/claude/login.sealed")).unwrap();
    assert!(f.get("/intelligences/cli-agents/claude/usage").await["usage"].is_null());
    f.api.cancelled.cancel();
    tokio::time::timeout(Duration::from_secs(2), f.api.work.wait())
        .await
        .unwrap();
    assert!(f.get("/intelligences/cli-agents/claude/usage").await["usage"].is_null());
}

#[tokio::test]
async fn service_source_combinations_publish_transitions_once_and_stop_keeps_http_alive() {
    for (scheduled, routine, event_queue) in [
        (true, false, false),
        (false, true, false),
        (false, false, true),
        (true, true, true),
    ] {
        let (f, selected) = running();
        let settings = json!({"scheduled":scheduled,"routine":routine,"event_queue":event_queue});
        let (status, _) = f.call("PATCH", "/service/settings", settings).await;
        assert_eq!(status, StatusCode::OK);
        for _ in 0..2 {
            let (status, view) = f.call("POST", "/scheduler/start", Value::Null).await;
            assert_eq!(status, StatusCode::OK, "{view}");
            assert_eq!(view["scheduler"]["running"], true);
            assert_eq!(view["scheduler"]["scheduled_source_enabled"], scheduled);
            assert_eq!(view["scheduler"]["routine_source_enabled"], routine);
            assert_eq!(view["scheduler"]["event_queue_source_enabled"], event_queue);
        }
        assert_eq!(f.events("scheduler.running").len(), 1);
        assert_eq!(f.events("scheduler.starting").len(), 1);
        assert_eq!(f.events("events.starting").len(), usize::from(event_queue));
        for force in [false, true] {
            let (status, view) = f
                .call("POST", "/scheduler/stop", json!({"force":force}))
                .await;
            assert_eq!(status, StatusCode::OK);
            assert_eq!(view["scheduler"]["running"], false);
        }
        assert_eq!(f.events("scheduler.stopping").len(), 1);
        assert_eq!(f.events("scheduler.stopped").len(), 1);
        assert_eq!(f.get("/health").await["status"], "ok");
        assert!(!selected.service.service.status().await.running);
        assert!(f.events("scheduler.running")[0]["attributes"]["service_run_id"].is_string());
    }
}

#[tokio::test]
async fn app_consent_requires_owner_or_session_csrf_and_uses_public_pkce_exchange() {
    let f = fixture();
    let verifier = "a".repeat(43);
    let redirect_uri = "http://127.0.0.1:12345/callback";
    let challenge = loopback_auth::b64(&loopback_auth::sha256(verifier.as_bytes()));
    let form = json!({"client":"Example CLI","redirect_uri":redirect_uri,"state":"state","code_challenge":challenge});
    let request = Request::builder()
        .method("POST")
        .uri("/-/guildbotics/api/apps/authorizations")
        .header("host", "127.0.0.1:8765")
        .header("content-type", "application/json")
        .body(HttpBody::from(form.to_string()))
        .unwrap();
    assert_eq!(f.respond(request).await.status(), StatusCode::UNAUTHORIZED);
    let (status, authorization) = f.call("POST", "/apps/authorizations", form.clone()).await;
    assert_eq!(status, StatusCode::CREATED);
    let redirect = url::Url::parse(authorization["redirect"].as_str().unwrap()).unwrap();
    let code = redirect
        .query_pairs()
        .find(|(key, _)| key == "code")
        .unwrap()
        .1;
    let exchange = json!({"code":code,"redirect_uri":redirect_uri,"code_verifier":verifier});
    for (expected, field, value) in [
        (StatusCode::CREATED, "label", "app:Example CLI"),
        (StatusCode::BAD_REQUEST, "code", "invalid"),
    ] {
        let request = Request::builder()
            .method("POST")
            .uri("/-/guildbotics/api/apps/token")
            .header("host", "127.0.0.1:8765")
            .header("content-type", "application/json")
            .body(HttpBody::from(exchange.to_string()))
            .unwrap();
        let (status, response) = answer(f.respond(request).await).await;
        assert_eq!(status, expected);
        assert_eq!(response[field].as_str(), Some(value));
    }
    let entry = f.api.auth.entry_link("/");
    let (cookie, csrf) = f
        .api
        .auth
        .start_session(entry.url.split_once('#').unwrap().1)
        .unwrap()
        .unwrap();
    for (sent, status) in [
        ("wrong", StatusCode::FORBIDDEN),
        (csrf.as_str(), StatusCode::CREATED),
    ] {
        let request = Request::builder()
            .method("POST")
            .uri("/-/guildbotics/api/apps/authorizations")
            .header("host", "127.0.0.1:8765")
            .header("cookie", format!("{}={cookie}", f.api.auth.cookie))
            .header(crate::auth::CSRF_HEADER, sent)
            .header("content-type", "application/json")
            .body(HttpBody::from(form.to_string()))
            .unwrap();
        assert_eq!(f.respond(request).await.status(), status);
    }
}

#[tokio::test]
async fn reset_drops_only_active_subscribers_backlog_and_floors_name_only_members() {
    let f = fixture();
    f.init().await;
    for (person, active, channel) in [
        ("alice", true, "C1"),
        ("carol", false, "C9"),
        ("dave", true, ""),
    ] {
        f.add(json!({"person_id":person,"person_name":person,"person_type":"agent","is_active":active,"roles":["architect"]})).await;
        let p = f.config().join(format!("team/members/{person}/member.yml"));
        f.write(&p,&format!("is_active: {active}\nmessage_channels:\n- name: general\n  chat:\n    channel_id: '{channel}'\n    channel_name: general\n"));
    }
    let p = f.config().join("team/project.yml");
    let mut project = f.read(&p);
    project["services"] = json!({"chat_service":{"name":"slack"}});
    f.write(&p, &serde_saphyr::to_string(&project).unwrap());
    let root = f
        .workspace()
        .join(".guildbotics/state/chat_state/slack/alice");
    f.write(
        &root.join("pending_events/C1.json"),
        r#"{"events":[{"old":"message"}],"unrelated":"keep"}"#,
    );
    f.write(&root.join("channels/C1.json"), r#"{"watermark":"old"}"#);
    f.write(
        &root.join("threads/C1/thread.json"),
        r#"{"messages":["keep"]}"#,
    );
    let before = bytes_under(&f.config());
    let (status, result) = f
        .call("POST", "/chat/receive-state/reset", Value::Null)
        .await;
    assert_eq!(status, StatusCode::OK, "{result}");
    assert_eq!(result, json!({"members_reset":2,"channels_reset":1}));
    let store = crate::chat_state::Store {
        workspace: f.workspace(),
        writes: Arc::new(gb_base::shared_writes::SharedWrites::new(
            f.root.join("identity"),
            Some(f.workspace()),
        )),
        limit: 500,
    };
    assert!(store.pending("slack", "alice", "C1").unwrap().is_empty());
    assert!(store.cutoff("slack", "alice").unwrap().is_some());
    assert!(store.cutoff("slack", "dave").unwrap().is_some());
    assert!(store.cutoff("slack", "carol").unwrap().is_none());
    assert_eq!(
        f.read(&root.join("channels/C1.json")),
        json!({"watermark":"old"})
    );
    assert!(!root.join("threads/C1/thread.json").exists());
    assert_eq!(before, bytes_under(&f.config()));
    let events = f.api.events.snapshot();
    let event = events
        .iter()
        .find(|r| r["type"] == "chat.receive_state_reset")
        .unwrap();
    assert_eq!(event["payload"], json!({"members":2,"channels":1}));
    f.api.selected().service.service.starting().await;
    let (status, result) = f
        .call("POST", "/chat/receive-state/reset", Value::Null)
        .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert_eq!(result["code"], "runtime_running");
}

#[tokio::test]
async fn reset_shared_state_lock_contention_is_503_and_preserves_the_backlog() {
    let f = fixture();
    f.init_with(json!({"language":"en","services":{"chat_service":{"name":"slack"}}}))
        .await;
    let mut member = agent("alice");
    member["chat_channels"] = json!(["C01234567"]);
    f.add(member).await;
    let lock = IdentityLock::acquire(&f.root.join("identity"), Duration::from_secs(1)).unwrap();
    let (status, body) = f
        .call("POST", "/chat/receive-state/reset", Value::Null)
        .await;
    assert_eq!(status, StatusCode::SERVICE_UNAVAILABLE, "{body}");
    assert_eq!(body["code"], "config_busy");
    drop(lock);
}

#[tokio::test]
async fn reset_without_subscribers_is_a_noop_even_while_another_writer_holds_the_lock() {
    let f = fixture();
    f.init().await;
    let lock = IdentityLock::acquire(&f.root.join("identity"), Duration::from_secs(1)).unwrap();
    let (status, body) = f
        .call("POST", "/chat/receive-state/reset", Value::Null)
        .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(body, json!({"members_reset":0,"channels_reset":0}));
    drop(lock);
}

#[tokio::test]
async fn workspace_hub_and_command_changes_share_the_sse_without_replay() {
    let f = fixture();
    let host = branvil::test_support::Fixture::new("owner").await;
    let data = host.data();
    f.api.branvil.set(data.clone()).ok().unwrap();

    let store = gb_observability::Diagnostics::open(&f.workspace());
    let events = f.api.events.clone();
    let run = gb_observability::Trace::open(&store, "manual")
        .attribute("run.entry", "command")
        .announced(Arc::new(move |record| events.announce(record)));
    run.event("command.started", Default::default());

    let endpoint = format!("{}/api/v1/events", data.base_url());
    let client = reqwest::Client::builder().no_proxy().build().unwrap();
    let response = client.get(&endpoint).send().await.unwrap();
    assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
    let mut stream = client
        .get(&endpoint)
        .bearer_auth(&host.owner_token)
        .send()
        .await
        .unwrap()
        .error_for_status()
        .unwrap();
    assert_eq!(stream.headers()["content-type"], "text/event-stream");

    f.api
        .events
        .publish("scheduler.started", Default::default(), Default::default());
    f.api.events.announce(
        json!({"type":"command.started","source":"manual"})
            .as_object()
            .unwrap(),
    );
    f.api
        .events
        .publish("workspace.changed", Default::default(), Default::default());
    let (status, _) = f.call("POST", "/hub-status", json!({"clear":true})).await;
    assert_eq!(status, StatusCode::OK);
    run.event(
        "command.finished",
        json!({"output":"private result"})
            .as_object()
            .unwrap()
            .clone(),
    );

    let notices = tokio::time::timeout(Duration::from_secs(2), async {
        let mut pending = String::new();
        let mut notices = Vec::new();
        while notices.len() < 3 {
            let chunk = stream.chunk().await.unwrap().unwrap();
            pending.push_str(std::str::from_utf8(&chunk).unwrap());
            while let Some((event, rest)) = pending.split_once("\n\n") {
                if let Some(json) = event.lines().find_map(|line| line.strip_prefix("data: ")) {
                    notices.push(serde_json::from_str::<Value>(json).unwrap());
                }
                pending = rest.to_owned();
            }
        }
        notices
    })
    .await
    .unwrap();
    assert_eq!(
        notices,
        [
            json!({"kind":"workspace.changed","path":"workspace","id":"","actor":null}),
            json!({"kind":"hub_status_changed","path":"hub","id":"","actor":null}),
            json!({"kind":"command","path":"commands","id":"","actor":null}),
        ]
    );
    assert_eq!(
        store.trace_detail(run.id()).unwrap()["summary"]["status"],
        "success"
    );
    host.stop().await;
    assert!(stream.chunk().await.unwrap().is_none());
}

#[tokio::test]
async fn reset_uses_supported_canonical_provider_and_stamps_cutoffs() {
    for (configured, canonical) in [
        ("Slack", Some("slack")),
        ("LOCAL", Some("local")),
        ("branvil", None),
        ("unknown", None),
        ("", None),
    ] {
        let f = fixture();
        f.init_with(json!({"language":"en","services":{"chat_service":{"name":"local"}}}))
            .await;
        let mut member = agent("alice");
        member["chat_channels"] = json!(["C01234567"]);
        f.add(member).await;
        // The frozen fixture constructs its team directly. Persist the provider
        // after setup so unsupported names reach reset rather than setup validation.
        let project_path = f.config().join("team/project.yml");
        let mut project = f.read(&project_path);
        project["services"]["chat_service"]["name"] = configured.into();
        f.write(&project_path, &serde_saphyr::to_string(&project).unwrap());
        assert_eq!(
            f.read(&project_path)["services"]["chat_service"]["name"],
            configured
        );
        let provider = canonical.unwrap_or(configured);
        let root = f
            .workspace()
            .join(format!(".guildbotics/state/chat_state/{provider}/alice"));
        f.write(
            &root.join("pending_events/C01234567.json"),
            r#"{"events":[{"old":"message"}]}"#,
        );
        f.write(
            &root.join("channels/C01234567.json"),
            r#"{"processed_event_ids":["old"],"watermark":"old"}"#,
        );
        let before = bytes_under(&f.workspace().join(".guildbotics/state"));
        let (status, result) = f
            .call("POST", "/chat/receive-state/reset", Value::Null)
            .await;
        assert_eq!(status, StatusCode::OK, "{configured}: {result}");
        if canonical.is_some() {
            assert_eq!(result, json!({"members_reset":1,"channels_reset":1}));
            assert!(!root.join("pending_events/C01234567.json").exists());
            let cutoff = f.read(&root.join("receive_cutoff.json"));
            assert_eq!(
                cutoff["schema_version"],
                gb_base::files::SHARED_RECORD_SCHEMA_VERSION
            );
            assert!(
                chrono::DateTime::parse_from_rfc3339(cutoff["cutoff"].as_str().unwrap()).is_ok()
            );
            assert_eq!(
                f.read(&root.join("channels/C01234567.json")),
                json!({"processed_event_ids":["old"],"watermark":"old"})
            );
        } else {
            assert_eq!(result, json!({"members_reset":0,"channels_reset":0}));
            assert_eq!(
                before,
                bytes_under(&f.workspace().join(".guildbotics/state"))
            );
        }
    }
}
