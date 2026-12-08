//! Entry contracts of the execution runtime. A test starts the service through
//! the HTTP API, puts work in the embedded Branvil or the local chat, lets a
//! guest stand-in answer in place of the microVM and its AI CLI, and reads
//! what the entries show:
//! HTTP answers, run records, Branvil and the chat files.
use crate::member::native::{Native, tests::hosted};
use axum::http::StatusCode;
use gb_observability::runs::{RunState, RunStore};
use serde_json::{Value, json};
use std::{
    path::Path,
    sync::{Arc, Mutex},
    time::Duration,
};
use tower::ServiceExt as _;

/// The member commands a run runs, each with its standard input.
type MemberSteps = Vec<(Vec<String>, String)>;
/// The member commands of a run, as the member CLI takes them.
fn steps(list: &[(&[&str], &str)]) -> MemberSteps {
    list.iter()
        .map(|(args, stdin)| {
            (
                args.iter().map(|a| (*a).to_owned()).collect(),
                (*stdin).to_owned(),
            )
        })
        .collect()
}

struct Entry {
    _root: tempfile::TempDir,
    /// What makes the machine ready to run members, while it is.
    machine: Mutex<Option<gb_environment::runtime::double::Installed>>,
    api: Arc<crate::api::Api>,
    native: Native,
    app: axum::Router,
    token: String,
    /// The worker's last cycle whose wait [`Entry::until`] skipped.
    skipped: Mutex<Value>,
}
impl Entry {
    fn new(settings: crate::service_settings::Settings) -> Self {
        Self::hosted(settings, "")
    }
    /// The entry whose Branvil has `config` appended to its configuration.
    fn hosted(settings: crate::service_settings::Settings, config: &str) -> Self {
        let root = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(root.path().join("home")).unwrap();
        // The server's credentials host the embedded Branvil's runner routes,
        // as the server's do.
        let data = root.path().join("machine/data");
        let auth = Arc::new(crate::auth::ServerAuth::open(&data, 8765).unwrap());
        let native = hosted(root.path(), config, Some(auth.clone()));
        assert_eq!(native.data, data);
        settings.write(&native.workspace).unwrap();
        // A run small enough for any machine the tests run on, which the Hub
        // samples as its own.
        let path = gb_config::agent_environment::PATH;
        let template = std::fs::read_to_string(native.package.join("templates").join(path));
        let declaration = native.workspace.join(".guildbotics/config").join(path);
        std::fs::create_dir_all(declaration.parent().unwrap()).unwrap();
        std::fs::write(
            declaration,
            template
                .unwrap()
                .replace("memory_mib: 4096\n  cpus: 2", "memory_mib: 256\n  cpus: 1"),
        )
        .unwrap();
        let host = Arc::new(gb_environment::Host {
            data: native.data.clone(),
            home: root.path().join("home"),
            package: native.package.clone(),
            identity_root: native.identity_root.clone(),
        });
        let mut api = crate::api::Api::for_test_with(
            root.path(),
            crate::api::Selected::default(),
            &native.data,
            8765,
            "fixture",
        );
        api.auth = auth;
        let api = Arc::new(api);
        // As the server does: every member run is placed through the Hub.
        let mut service = crate::service_runtime::Controller::new(native.clone(), host);
        service.attach_member_runs(api.auth.member_runs.clone());
        api.select(crate::api::Selected {
            workspace: Some(native.workspace.clone()),
            service,
            ..Default::default()
        });
        let token = std::fs::read_to_string(api.auth.owner_token_path())
            .unwrap()
            .trim()
            .to_owned();
        let entry = Self {
            machine: Mutex::default(),
            app: crate::api::router(api.clone()),
            api,
            _root: root,
            native,
            token,
            skipped: Mutex::default(),
        };
        entry.ready();
        entry
    }
    /// Makes the machine ready; a run on it needs the test's own stand-in.
    fn ready(&self) {
        self.stand_in(Arc::new(|_| unreachable!("the test runs no member")));
    }
    fn stand_in(&self, run: gb_environment::runtime::double::Run) {
        let mut machine = self.machine.lock().unwrap();
        machine.take();
        *machine = Some(gb_environment::runtime::double::install(
            &self.native.data,
            run,
        ));
    }
    async fn call(&self, method: &str, path: &str, body: Value) -> (StatusCode, Value) {
        let request = axum::http::Request::builder()
            .method(method)
            .uri(format!("/-/guildbotics/api{path}"))
            .header("host", "127.0.0.1:8765")
            .header("content-type", "application/json")
            .header("authorization", format!("Bearer {}", self.token))
            .body(axum::body::Body::from(body.to_string()))
            .unwrap();
        let response = self.app.clone().oneshot(request).await.unwrap();
        let status = response.status();
        let bytes = axum::body::to_bytes(response.into_body(), 1 << 20)
            .await
            .unwrap();
        (
            status,
            serde_json::from_slice(&bytes).unwrap_or(Value::Null),
        )
    }
    /// The scheduler and chat reception events the event stream carries.
    fn events(&self) -> Vec<Value> {
        self.api
            .events
            .snapshot()
            .into_iter()
            .filter(|e| {
                let kind = e["type"].as_str().unwrap_or("");
                kind.starts_with("scheduler.") || kind.starts_with("events.")
            })
            .collect()
    }
    /// Makes Slack the chat service, with the member subscribed to its
    /// general channel and holding both of its tokens.
    fn use_slack(&self, slack: &crate::config_api::tests::providers::SlackDouble) {
        let config = self.workspace().join(".guildbotics/config/team");
        let mut project: Value =
            serde_json::from_slice(&std::fs::read(config.join("project.yml")).unwrap()).unwrap();
        project["services"]["chat_service"] = json!({"name":"slack","base_url":slack.base});
        std::fs::write(config.join("project.yml"), project.to_string()).unwrap();
        std::fs::write(
            config.join("members/aiko/member.yml"),
            json!({"is_active":true,"message_channels":[{"name":"general","chat":{"channel_id":"C0GENERAL"}}]})
                .to_string(),
        )
        .unwrap();
        let writes = gb_base::shared_writes::SharedWrites::new(
            self.native.identity_root.clone(),
            Some(self.native.workspace.clone()),
        );
        let secrets = gb_config::secrets::SecretStore::new(
            &writes,
            gb_config::secrets::Scope::Identity,
            gb_config::secrets::DeviceKey {
                machine_root: self.native.data.parent().unwrap().into(),
                keychain: self.native.keychain.as_ref(),
            },
        )
        .unwrap();
        for (name, value) in [
            ("SLACK_BOT_TOKEN", "xoxb-fixture"),
            ("SLACK_APP_TOKEN", "xapp-fixture"),
        ] {
            secrets
                .set(&gb_config::team::person_secret_name("aiko", name), value)
                .unwrap();
        }
    }
    /// Subscribes the member to the local chat's channel C1, starts the
    /// service, and asks the member there; returns the channel's file.
    /// Writes the member's `member.yml`.
    fn member(&self, config: Value) {
        let path = "config/team/members/aiko/member.yml";
        std::fs::write(
            self.workspace().join(".guildbotics").join(path),
            config.to_string(),
        )
        .unwrap();
    }
    /// Makes every member run's guest fail (not rate limited).
    fn fails(&self) {
        self.stand_in(Arc::new(|_| {
            Box::pin(async {
                let failure =
                    json!({"failure":{"command":false,"type":"CommandError","message":"broke"}});
                Ok(serde_json::from_value(failure).unwrap())
            })
        }));
    }
    /// The member's chat reception state.
    fn chat_store(&self) -> crate::chat_state::Store {
        crate::chat_state::Store {
            workspace: self.workspace().into(),
            writes: Arc::new(gb_base::shared_writes::SharedWrites::new(
                self.native.identity_root.clone(),
                Some(self.native.workspace.clone()),
            )),
            limit: 500,
        }
    }
    async fn ask_in_local_chat(&self) -> std::path::PathBuf {
        self.ask_in_local_chat_after(&[]).await
    }
    /// Starts the member subscribed to a local channel, where `before` was
    /// said and then the member is asked.
    async fn ask_in_local_chat_after(&self, before: &[Value]) -> std::path::PathBuf {
        self.member(json!({"is_active":true,"message_channels":[{"name":"general","chat":{"channel_id":"C1"}}]}));
        let (status, started) = self.call("POST", "/scheduler/start", json!({})).await;
        assert_eq!(status, StatusCode::OK, "{started}");
        let channel = self
            .workspace()
            .join(".guildbotics/local/services/chat/C1.jsonl");
        std::fs::create_dir_all(channel.parent().unwrap()).unwrap();
        let asked = json!({"message_id":"M1","thread_id":"M1","author":"owner","text":"@local-aiko can you look?","occurred_at":chrono::Utc::now().to_rfc3339()});
        let said = before.iter().chain([&asked]).map(|m| format!("{m}\n"));
        std::fs::write(&channel, said.collect::<String>()).unwrap();
        channel
    }
    fn workspace(&self) -> &Path {
        &self.native.workspace
    }
    /// The entry of a test whose clock is paused: the clock follows real
    /// time, so the timeouts of work outside the runtime (the embedded
    /// Branvil, git, the guest) end as they would, and only
    /// [`Entry::until`] moves it further.
    fn paced(self) -> Self {
        tokio::spawn(async {
            let mut last = std::time::Instant::now();
            loop {
                // A running blocking task keeps the paused clock from
                // jumping to the next timer while that work is under way.
                tokio::task::spawn_blocking(|| std::thread::sleep(TICK))
                    .await
                    .unwrap();
                let now = std::time::Instant::now();
                tokio::time::advance(now - last).await;
                last = now;
            }
        });
        self
    }
    /// Waits for a condition the runtime makes true on its own schedule, on
    /// a [`Entry::paced`] clock. Once for each cycle the member's worker
    /// ends, the clock skips the worker's wait before its next one. A skip
    /// moves every timer of the runtime: work with its own timeout that is
    /// still under way, such as opening a socket, is awaited with [`until`]
    /// first.
    async fn until(&self, mut done: impl AsyncFnMut() -> bool) {
        let deadline = std::time::Instant::now() + Duration::from_secs(30);
        while !done().await {
            assert!(
                std::time::Instant::now() < deadline,
                "the runtime reached the expected state"
            );
            let cycles = self.status().await["cycle_count"].clone();
            let skipped = std::mem::replace(&mut *self.skipped.lock().unwrap(), cycles.clone());
            // The worker counts a cycle and starts its wait in one step; a
            // start counts from 0 again.
            if cycles != skipped && cycles != 0 {
                tokio::time::advance(WORKER_WAIT).await;
            } else {
                tokio::task::spawn_blocking(|| std::thread::sleep(TICK))
                    .await
                    .unwrap();
            }
        }
    }
    /// The service's status.
    async fn status(&self) -> Value {
        self.call("GET", "/scheduler/status", Value::Null).await.1["scheduler"].clone()
    }
    /// How many cycles the member's worker has ended.
    async fn cycles(&self) -> u64 {
        self.status().await["cycle_count"].as_u64().unwrap()
    }
    fn branvil(&self) -> &branvil::test_support::Background {
        self.native.fixture.as_ref().unwrap()
    }
}

/// The messages of a local chat channel, oldest first.
fn lines(channel: &Path) -> Vec<Value> {
    std::fs::read_to_string(channel)
        .unwrap()
        .lines()
        .map(|line| serde_json::from_str(line).unwrap())
        .collect()
}

/// How often a paced clock catches up with real time.
const TICK: Duration = Duration::from_millis(10);
/// How long the member's worker waits between its cycles.
const WORKER_WAIT: Duration = Duration::from_secs(5);

/// Waits for a condition the runtime makes true on its own schedule.
async fn until(mut done: impl FnMut() -> bool) {
    tokio::time::timeout(Duration::from_secs(30), async {
        while !done() {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
    })
    .await
    .expect("the runtime reached the expected state");
}

#[tokio::test(start_paused = true)]
async fn a_mention_in_a_subscribed_channel_gets_the_members_reply_in_its_thread() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    guest(&entry, chat_steps);
    let channel = entry.ask_in_local_chat().await;
    entry
        .until(async || lines(&channel).iter().any(|line| line["text"] == "On it."))
        .await;
    let reply = lines(&channel)
        .into_iter()
        .find(|line| line["text"] == "On it.")
        .expect("the member replied");
    assert_eq!(reply["thread_id"], "M1");
    let (_, stopped) = entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
    // The event stream tells the reception's end as the status reads it, all
    // under the one service run.
    let events = entry.events();
    let reception: Vec<_> = events.iter().filter(|e| e["source"] == "events").collect();
    assert_eq!(
        reception
            .iter()
            .map(|e| e["type"].as_str().unwrap())
            .collect::<Vec<_>>(),
        [
            "events.starting",
            "events.running",
            "events.stopping",
            "events.stopped"
        ]
    );
    assert_eq!(reception[3]["payload"], stopped["events"]);
    assert!(
        events
            .iter()
            .all(|e| e["attributes"]["service_run_id"] == events[0]["attributes"]["service_run_id"])
    );
}

async fn ready_ticket(entry: &Entry, title: &str) -> String {
    entry
        .branvil()
        .owner
        .tickets_create_ticket(
            "acme/demo",
            branvil::test_support::input(json!({"title":title,"assignee":"aiko","lane":"ready"})),
        )
        .await
        .unwrap()
        .url
}

#[tokio::test(start_paused = true)]
async fn an_owner_change_wakes_the_patrol_before_its_interval() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        routine_interval_minutes: 60,
        ..Default::default()
    })
    .paced();
    guest(&entry, ticket_steps);
    ready_ticket(&entry, "First").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    entry.until(async || runs(&entry) == 1).await;
    ready_ticket(&entry, "Second").await;
    entry.until(async || runs(&entry) == 2).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_member_file_that_cannot_be_read_fails_the_start_with_its_path() {
    let entry = Entry::new(Default::default());
    let member = entry
        .workspace()
        .join(".guildbotics/config/team/members/aiko/member.yml");
    std::fs::write(&member, "routine_commands: [unclosed").unwrap();
    let (status, answer) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{answer}");
    assert_eq!(answer["code"], "member_config_invalid");
    assert_eq!(answer["context"]["path"], member.to_str().unwrap());
    let (_, view) = entry.call("GET", "/scheduler/status", Value::Null).await;
    assert_eq!(view["scheduler"]["state"], "failed");
    assert_eq!(view["scheduler"]["running"], false);
    let events = entry.events();
    assert_eq!(
        events
            .iter()
            .map(|e| e["type"].as_str().unwrap())
            .collect::<Vec<_>>(),
        ["scheduler.starting", "scheduler.failed"]
    );
    let failed = &events[0]["attributes"]["service_run_id"];
    assert_eq!(&events[1]["attributes"]["service_run_id"], failed);
    // A file that reads but schedules no valid time fails the same way.
    let schedule = |time: &str| json!({"is_active":true,"task_schedules":[{"command":"functions/talk_as hi","schedules":[time]}]});
    std::fs::write(&member, schedule("at noon").to_string()).unwrap();
    let (status, answer) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{answer}");
    assert_eq!(answer["code"], "member_config_invalid");
    assert_eq!(answer["context"]["path"], member.to_str().unwrap());
    // The failed starts released the service: a fixed file starts a new run.
    std::fs::write(&member, schedule("0 0 1 1 *").to_string()).unwrap();
    let (status, view) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::OK, "{view}");
    assert_eq!(view["scheduler"]["running"], true);
    assert_ne!(&entry.events()[4]["attributes"]["service_run_id"], failed);
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

#[tokio::test]
async fn a_start_without_a_workspace_fails_with_config_not_found() {
    let root = tempfile::tempdir().unwrap();
    let api = Arc::new(crate::api::Api::for_test(root.path(), Default::default()));
    let token = std::fs::read_to_string(api.auth.owner_token_path()).unwrap();
    let request = axum::http::Request::builder()
        .method("POST")
        .uri("/-/guildbotics/api/scheduler/start")
        .header("host", "127.0.0.1:8765")
        .header("authorization", format!("Bearer {}", token.trim()))
        .body(axum::body::Body::empty())
        .unwrap();
    let response = crate::api::router(api.clone())
        .oneshot(request)
        .await
        .unwrap();
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let bytes = axum::body::to_bytes(response.into_body(), 1 << 16)
        .await
        .unwrap();
    assert_eq!(
        serde_json::from_slice::<Value>(&bytes).unwrap()["code"],
        "config_not_found"
    );
    let kinds: Vec<_> = api
        .events
        .snapshot()
        .into_iter()
        .map(|e| e["type"].as_str().unwrap().to_owned())
        .collect();
    assert_eq!(kinds, ["scheduler.starting", "scheduler.failed"]);
}

/// While the Hub runs no member work, the member's patrol waits without
/// counting a failure and without a run.
#[tokio::test(start_paused = true)]
async fn a_patrol_waits_without_failing_while_the_hub_runs_no_member_work() {
    let entry = Entry::hosted(
        crate::service_settings::Settings {
            scheduled: false,
            event_queue: false,
            max_consecutive_errors: 1,
            ..Default::default()
        },
        "\n[ci.runner_limits.hub-runner]\nmember_runs_enabled = false\n",
    )
    .paced();
    ready_ticket(&entry, "Waiting").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    entry.until(async || entry.cycles().await >= 2).await;
    let deferred = entry.status().await;
    assert_eq!(deferred["cycle_failure_count"], 0);
    assert_eq!(deferred["running"], true);
    assert_eq!(runs(&entry), 0);
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

#[tokio::test(start_paused = true)]
async fn an_unavailable_environment_defers_the_patrol_without_failing_until_it_returns() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        max_consecutive_errors: 1,
        ..Default::default()
    })
    .paced();
    // Without its runtime, the machine refuses to run members.
    entry.machine.lock().unwrap().take();
    ready_ticket(&entry, "Waiting").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    entry.until(async || entry.cycles().await >= 2).await;
    let deferred = entry.status().await;
    assert_eq!(deferred["cycle_failure_count"], 0);
    assert_eq!(deferred["running"], true);
    assert_eq!(runs(&entry), 0);
    guest(&entry, ticket_steps);
    entry.until(async || runs(&entry) == 1).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

#[tokio::test(start_paused = true)]
async fn a_slack_mention_over_socket_mode_is_acked_and_gets_the_members_reply() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    let ts = format!("{}.000100", chrono::Utc::now().timestamp());
    let asked = json!({"type":"message","channel":"C0GENERAL","user":"U0OWNER","text":"<@U01234567> can you look?","ts":ts});
    let slack = crate::config_api::tests::providers::slack().await;
    *slack.messages.lock().unwrap() = vec![asked.clone()];
    *slack.envelopes.lock().unwrap() = vec![
        json!({"type":"hello"}),
        json!({"type":"events_api","envelope_id":"E1","payload":{"event":asked}}),
    ];
    entry.use_slack(&slack);
    guest(&entry, chat_steps);
    let (status, started) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::OK, "{started}");
    // The socket's opening has its own timeout: the clock skips no wait
    // before the event is in.
    until(|| *slack.acks.lock().unwrap() == ["E1"]).await;
    entry
        .until(async || {
            slack
                .calls
                .lock()
                .unwrap()
                .iter()
                .any(|(method, _, _)| method == "chat.postMessage")
        })
        .await;
    assert_eq!(*slack.acks.lock().unwrap(), ["E1"]);
    let calls = slack.calls.lock().unwrap().clone();
    // Each request carries the member's own token of its kind.
    for (method, token, _) in &calls {
        let kind = if method == "apps.connections.open" {
            "xapp"
        } else {
            "xoxb"
        };
        assert_eq!(token, &format!("Bearer {kind}-fixture"), "{method}");
    }
    let (_, _, reply) = calls
        .iter()
        .find(|(method, _, _)| method == "chat.postMessage")
        .expect("the member replied through the Web API");
    assert_eq!(reply["channel"], "C0GENERAL");
    assert_eq!(reply["thread_ts"], ts.as_str());
    assert_eq!(reply["text"], "On it.");
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_start_refused_before_admission_changes_neither_the_status_nor_the_events() {
    let entry = Entry::new(Default::default());
    let (_, before) = entry.call("GET", "/scheduler/status", Value::Null).await;
    // Another service of this machine holds the service lock.
    let held = gb_base::files::FileLock::try_hold(&entry.native.data.join("run/service.lock"))
        .unwrap()
        .unwrap();
    let (status, answer) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::CONFLICT, "{answer}");
    assert_eq!(answer["code"], "service_already_running");
    drop(held);
    let settings = crate::service_settings::Settings::path(entry.workspace());
    std::fs::write(&settings, "[invalid").unwrap();
    let (status, answer) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{answer}");
    assert_eq!(answer["code"], "service_settings_invalid");
    assert_eq!(
        entry.call("GET", "/scheduler/status", Value::Null).await.1,
        before
    );
    assert!(entry.events().is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_slack_app_token_the_api_rejects_shows_as_failed_authentication_in_the_events() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    });
    let slack = crate::config_api::tests::providers::slack().await;
    *slack.mode.lock().unwrap() = "app_error".into();
    entry.use_slack(&slack);
    entry.call("POST", "/scheduler/start", json!({})).await;
    let events =
        || async { entry.call("GET", "/scheduler/status", Value::Null).await.1["events"].clone() };
    tokio::time::timeout(Duration::from_secs(30), async {
        while events().await["events_auth_failed_count"] != 1 {
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
    })
    .await
    .unwrap();
    assert_eq!(
        events().await["events_auth_failed_persons"],
        json!(["aiko"])
    );
    let (_, stopped) = entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
    assert_eq!(stopped["events"]["events_auth_failed_count"], 0);
}

/// Starts a patrol whose run holds until the host ends it, and returns the
/// run's id once the run is under way.
async fn held_patrol(entry: &Entry) -> String {
    entry.stand_in(Arc::new(|guest| {
        Box::pin(async move {
            // A forced stop ends the microVM; an interrupt ends the turn.
            guest.interrupted.cancelled().await;
            Err(gb_environment::Failure::Runtime(
                gb_environment::Sentence::key("cli.server.member_runner_interrupted"),
            ))
        })
    }));
    ready_ticket(entry, "Long work").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    until(|| runs(entry) == 1).await;
    RunStore::open(entry.workspace()).records().unwrap()[0]
        .run_id
        .clone()
}

/// How many runs the member has started.
fn runs(entry: &Entry) -> usize {
    RunStore::open(entry.workspace()).records().unwrap().len()
}

async fn finished(entry: &Entry, run_id: &str) -> gb_observability::runs::RunRecord {
    until(|| {
        RunStore::open(entry.workspace())
            .read(run_id)
            .unwrap()
            .is_some_and(|record| record.status != RunState::Running)
    })
    .await;
    RunStore::open(entry.workspace())
        .read(run_id)
        .unwrap()
        .unwrap()
}

#[tokio::test(flavor = "multi_thread")]
async fn a_forced_stop_cancels_the_running_member_run() {
    let entry = Entry::new(Default::default());
    let run_id = held_patrol(&entry).await;
    let (status, stopped) = entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(stopped["has_active_work"], false);
    assert_eq!(finished(&entry, &run_id).await.status, RunState::Cancelled);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_shutdown_that_interrupts_leaves_the_run_for_its_next_run_to_resume() {
    let entry = Entry::new(Default::default());
    let run_id = held_patrol(&entry).await;
    let (status, _) = entry
        .call("POST", "/shutdown", json!({"interrupt":true}))
        .await;
    assert_eq!(status, StatusCode::ACCEPTED);
    let record = finished(&entry, &run_id).await;
    assert_eq!(record.status, RunState::Interrupted);
    assert_eq!(
        record.attributes[crate::execution::INTERRUPTED_FOR],
        "server_stop"
    );
    assert!(record.left_work_undone());
}

#[tokio::test(start_paused = true)]
async fn a_rate_limited_chat_run_tells_the_thread_and_waits_until_the_limit_resets() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    let reset = "2099-01-01T00:00:00+00:00";
    // The guest's agent ends rate limited, and the guest says so in its reply.
    entry.stand_in(Arc::new(move |_| {
        Box::pin(async move {
            Ok(serde_json::from_value(json!({"failure":{"command":false,"type":"CliAgentError","message":"limited",
                "cli_agent_result":{"error_category":"rate_limited","error_details":{"retry_after_at":reset,"retry_after_text":"in a while"}}}}))
            .unwrap())
        })
    }));
    let channel = entry.ask_in_local_chat().await;
    entry.until(async || lines(&channel).len() == 2).await;
    let notice = &lines(&channel)[1];
    assert_eq!(notice["thread_id"], "M1");
    assert_eq!(notice["status"]["reason"], "rate_limited");
    let store = entry.chat_store();
    // The message stays to be retried when the limit resets.
    entry
        .until(async || {
            store.pending("local", "aiko", "C1").unwrap()[0]
                .next_attempt_at
                .as_deref()
                == Some(reset)
        })
        .await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A reply posted in the member's thread while the service is stopped
/// reaches the member when the service starts again.
#[tokio::test(start_paused = true)]
async fn a_reply_posted_while_stopped_reaches_the_member_when_it_starts_again() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    guest(&entry, chat_steps);
    let channel = entry.ask_in_local_chat().await;
    let replies = || {
        lines(&channel)
            .iter()
            .filter(|l| l["text"] == "On it.")
            .count()
    };
    entry.until(async || replies() == 1).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
    let more = json!({"message_id":"M3","thread_id":"M1","author":"owner","text":"@local-aiko one more thing?","occurred_at":chrono::Utc::now().to_rfc3339()});
    let mut said = std::fs::read_to_string(&channel).unwrap();
    said.push_str(&format!("{more}\n"));
    std::fs::write(&channel, said).unwrap();
    entry.call("POST", "/scheduler/start", json!({})).await;
    entry.until(async || replies() == 2).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A channel subscribed by its name before it exists is received once it
/// appears, and the member answers in it.
#[tokio::test(start_paused = true)]
async fn a_channel_subscribed_by_name_is_received_once_it_appears() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    guest(&entry, chat_steps);
    entry.member(json!({"is_active":true,"message_channels":[{"name":"C1","chat":{"backfill_interval_seconds":1}}]}));
    let (status, started) = entry.call("POST", "/scheduler/start", json!({})).await;
    assert_eq!(status, StatusCode::OK, "{started}");
    let channel = entry
        .workspace()
        .join(".guildbotics/local/services/chat/C1.jsonl");
    std::fs::create_dir_all(channel.parent().unwrap()).unwrap();
    let asked = json!({"message_id":"M1","thread_id":"M1","author":"owner","text":"@local-aiko can you look?","occurred_at":chrono::Utc::now().to_rfc3339()});
    std::fs::write(&channel, format!("{asked}\n")).unwrap();
    let store = entry.chat_store();
    entry
        .until(async || {
            runs(&entry) == 1 || !store.pending("local", "aiko", "C1").unwrap().is_empty()
        })
        .await;
    // Skipping a wait wakes the worker and the frequent history reads at
    // once, and a read that cannot save beside the run turns its reply away
    // until the next one: the reply comes at real pace.
    until(|| lines(&channel).iter().any(|l| l["text"] == "On it.")).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A message that does not address the member is settled without a run,
/// while the member still answers the one that does.
#[tokio::test(start_paused = true)]
async fn a_message_not_addressed_to_the_member_gets_no_run() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    guest(&entry, chat_steps);
    let aside = json!({"message_id":"M0","thread_id":"M0","author":"owner","text":"lunch, anyone?","occurred_at":chrono::Utc::now().to_rfc3339()});
    let channel = entry.ask_in_local_chat_after(&[aside]).await;
    entry
        .until(async || lines(&channel).iter().any(|line| line["text"] == "On it."))
        .await;
    let store = entry.chat_store();
    entry
        .until(async || store.pending("local", "aiko", "C1").unwrap().is_empty())
        .await;
    assert_eq!(runs(&entry), 1);
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A chat run that fails is retried later without a word in the thread,
/// until its last attempt fails: then the thread hears it was given up.
#[tokio::test(start_paused = true)]
async fn a_failed_chat_run_is_retried_quietly_until_its_last_attempt() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        routine: false,
        ..Default::default()
    })
    .paced();
    entry.fails();
    let channel = entry.ask_in_local_chat().await;
    let store = entry.chat_store();
    let pending = || store.pending("local", "aiko", "C1").unwrap();
    entry
        .until(async || {
            pending()
                .first()
                .is_some_and(|p| p.next_attempt_at.is_some())
        })
        .await;
    let retry = pending().remove(0);
    assert_eq!(retry.last_error_category, "failed");
    assert_eq!(retry.attempt_count, 1);
    let due = chrono::DateTime::parse_from_rfc3339(retry.next_attempt_at.as_deref().unwrap());
    assert!(due.unwrap() > chrono::Utc::now());
    // Only the question is in the channel: a plain failure posts no notice.
    assert_eq!(lines(&channel).len(), 1);
    // Its saved state says the next attempt, due now, is the last one.
    let last = crate::chat_state::Pending {
        attempt_count: retry.max_attempts - 1,
        next_attempt_at: Some(chrono::Utc::now().to_rfc3339()),
        ..retry
    };
    store.save("local", "aiko", &last).unwrap();
    entry.until(async || lines(&channel).len() == 2).await;
    let notice = &lines(&channel)[1];
    assert_eq!(notice["thread_id"], "M1");
    assert_eq!(notice["status"]["reason"], "failed");
    entry.until(async || pending().is_empty()).await;
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_routine_command_runs_as_the_member_and_is_recorded_under_its_slot() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        ..Default::default()
    });
    entry.member(json!({"is_active":true,"routine_commands":["functions/talk_as hello"]}));
    // The command runs in the member's microVM, which ends without a step.
    guest(&entry, |_| vec![]);
    entry.call("POST", "/scheduler/start", json!({})).await;
    until(|| runs(&entry) == 1).await;
    let run_id = RunStore::open(entry.workspace()).records().unwrap()[0]
        .run_id
        .clone();
    let record = finished(&entry, &run_id).await;
    assert_eq!(record.status, RunState::Succeeded);
    assert_eq!(record.source, "routine");
    assert_eq!(record.work_kind, "functions/talk_as hello");
    assert_eq!(record.work_identity.unwrap()["slot_kind"], "routine");
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A routine command line naming the ticket workflow picks the member's
/// ready ticket and works on it, as the patrol does.
#[tokio::test(flavor = "multi_thread")]
async fn a_routine_ticket_workflow_command_works_on_a_ready_ticket() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        ..Default::default()
    });
    entry.member(
        json!({"is_active":true,"routine_commands":["workflows/ticket_driven_workflow --quick"]}),
    );
    guest(&entry, ticket_steps);
    let ticket = ready_ticket(&entry, "Fix login").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    until(|| runs(&entry) == 1).await;
    let run_id = RunStore::open(entry.workspace()).records().unwrap()[0]
        .run_id
        .clone();
    let record = finished(&entry, &run_id).await;
    assert_eq!(record.status, RunState::Succeeded);
    assert_eq!(record.source, "routine");
    assert_eq!(record.result.unwrap().subject_url, ticket);
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A member whose work fails as many times in a row as the settings allow
/// stops taking work, and the status shows it gone with its failures.
#[tokio::test(flavor = "multi_thread")]
async fn a_member_that_keeps_failing_stops_after_the_allowed_errors() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        max_consecutive_errors: 1,
        ..Default::default()
    });
    entry.member(json!({"is_active":true,"routine_commands":["functions/talk_as hello"]}));
    entry.fails();
    entry.call("POST", "/scheduler/start", json!({})).await;
    let status = || async {
        entry.call("GET", "/scheduler/status", Value::Null).await.1["scheduler"].clone()
    };
    tokio::time::timeout(Duration::from_secs(30), async {
        loop {
            let status = status().await;
            if status["cycle_failure_count"] == 1 && status["worker_count"] == 0 {
                break;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
    })
    .await
    .unwrap();
    assert_eq!(runs(&entry), 1);
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// Stands in for the microVM of the entry's machine: the guest reads the
/// command it is started with and runs `steps` through the host window, as
/// the real guest's member CLI does.
fn guest(entry: &Entry, steps: fn(&Value) -> MemberSteps) {
    entry.stand_in(Arc::new(move |guest| {
        Box::pin(async move {
            let env: std::collections::BTreeMap<_, _> = guest.env.into_iter().collect();
            let window =
                env["GUILDBOTICS_HOST_URL"].replace("host.microsandbox.internal", "127.0.0.1");
            let command: Value = serde_json::from_str(&env["GUILDBOTICS_COMMAND"]).unwrap();
            let client = reqwest::Client::new();
            for (arguments, stdin) in steps(&command) {
                let answer: Value = client
                    .post(format!("{window}/member"))
                    .bearer_auth(&env["GUILDBOTICS_HOST_TOKEN"])
                    .json(&json!({"arguments":arguments,"stdin":stdin}))
                    .send()
                    .await
                    .unwrap()
                    .json()
                    .await
                    .unwrap();
                assert_eq!(answer["result"]["exit_code"], 0, "{arguments:?}: {answer}");
            }
            Ok(gb_wire::CommandReply::default())
        })
    }));
}

/// The guest's member steps of a ticket run: comment on the ticket and finish.
fn ticket_steps(command: &Value) -> MemberSteps {
    ticket_run(command, "done")
}

/// A ticket run that comments on the ticket and cannot go on.
fn blocked_steps(command: &Value) -> MemberSteps {
    ticket_run(command, "blocked")
}

fn ticket_run(command: &Value, status: &str) -> MemberSteps {
    let url = command["work_identity"].as_str().unwrap();
    steps(&[
        (
            &[
                "ticket",
                "comment",
                "--person",
                "aiko",
                "--url",
                url,
                "--content-stdin",
            ],
            "Fixed.",
        ),
        (
            &[
                "task",
                "complete",
                "--person",
                "aiko",
                "--status",
                status,
                "--content-stdin",
            ],
            "Done.",
        ),
    ])
}

/// The guest's member steps of a chat run: read the thread, reply in it, and
/// finish. The chat work is named by its channel and thread, last.
fn chat_steps(command: &Value) -> MemberSteps {
    let identity = command["work_identity"].as_str().unwrap();
    let mut parts = identity.rsplitn(3, ':');
    let (thread, channel) = (parts.next().unwrap(), parts.next().unwrap());
    steps(&[
        (&["chat", "updates", "--person", "aiko"], ""),
        (
            &[
                "chat",
                "reply",
                "--person",
                "aiko",
                "--channel-id",
                channel,
                "--thread-id",
                thread,
                "--content-stdin",
            ],
            "On it.",
        ),
        (&["chat", "updates", "--person", "aiko"], ""),
        (
            &[
                "chat",
                "complete",
                "--person",
                "aiko",
                "--status",
                "done",
                "--content-stdin",
            ],
            "Replied.",
        ),
    ])
}

#[tokio::test(flavor = "multi_thread")]
async fn a_patrol_run_in_the_microvm_reaches_the_member_window_and_records_its_completion() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        ..Default::default()
    });
    guest(&entry, ticket_steps);
    let ticket = ready_ticket(&entry, "Fix login").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    until(|| {
        RunStore::open(entry.workspace())
            .records()
            .unwrap()
            .iter()
            .any(|record| record.status != RunState::Running)
    })
    .await;
    let record = RunStore::open(entry.workspace())
        .records()
        .unwrap()
        .remove(0);
    assert_eq!(record.status, RunState::Succeeded);
    assert_eq!(record.safe_summary, "Done.");
    assert_eq!(record.source, "routine");
    assert_eq!(record.member_id, "aiko");
    assert_eq!(record.work_identity.unwrap()["ticket_url"], ticket.as_str());
    assert_eq!(record.result.unwrap().subject_url, ticket);
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
}

/// A ticket run that cannot go on tells the owner through the code host's
/// webhook, with the ticket to look at; a webhook that refuses it shows the
/// owner the problem instead.
#[tokio::test(start_paused = true)]
async fn a_blocked_ticket_run_notifies_the_owner_through_the_webhook() {
    let entry = Entry::new(crate::service_settings::Settings {
        scheduled: false,
        event_queue: false,
        ..Default::default()
    })
    .paced();
    let (sender, mut received) = tokio::sync::mpsc::unbounded_channel::<Value>();
    let hook = axum::Router::new()
        .route(
            "/hook",
            axum::routing::post(move |axum::Json(notice): axum::Json<Value>| {
                sender.send(notice).unwrap();
                async { StatusCode::NO_CONTENT }
            }),
        )
        .route(
            "/refuse",
            axum::routing::post(|| async { StatusCode::SERVICE_UNAVAILABLE }),
        );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let base = format!("http://{}", listener.local_addr().unwrap());
    tokio::spawn(async move { axum::serve(listener, hook).await.unwrap() });
    let http = reqwest::Client::builder().no_proxy().build().unwrap();
    let webhook = format!("{}/api/v1/admin/webhook", entry.branvil().data.base_url());
    let owner = |request: reqwest::RequestBuilder| request.bearer_auth(&entry.token).send();
    let point = |path: &str| {
        owner(
            http.put(&webhook)
                .json(&json!({"url": base.clone() + path})),
        )
    };
    point("/refuse").await.unwrap().error_for_status().unwrap();
    guest(&entry, blocked_steps);
    ready_ticket(&entry, "Fix login").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    let problem = async || {
        let view: Value = owner(http.get(&webhook))
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        view["problem"].clone()
    };
    entry.until(async || !problem().await.is_null()).await;
    assert_eq!(
        problem().await,
        "the webhook answered 503 Service Unavailable"
    );
    point("/hook").await.unwrap().error_for_status().unwrap();
    let ticket = ready_ticket(&entry, "Fix signup").await;
    let mut notice = Value::Null;
    entry
        .until(async || {
            notice = received.try_recv().unwrap_or_default();
            !notice.is_null()
        })
        .await;
    let text = notice["text"].as_str().unwrap();
    assert!(
        text.contains("Fix signup") && text.contains(&ticket),
        "{text}"
    );
    entry
        .call("POST", "/scheduler/stop", json!({"force":false}))
        .await;
    assert!(received.try_recv().is_err(), "one notice per stop");
}

/// Branvil configuration where only the stand-in runners take member runs.
const REMOTE_RUNNERS: &str = "\n[ci.runner_limits.hub-runner]\nmember_runs_enabled = false\n\
    [ci.runner_limits.fixture-runner]\nmember_runs_enabled = true\n\
    [ci.runner_limits.other-runner]\nmember_runs_enabled = true\n";

/// A runner the code host enrolled, standing in for one on another machine:
/// it calls the Hub's runner API with its token, as a real runner does, and
/// opens no relay, so it runs beside the Hub on one machine.
struct StandInRunner {
    base: String,
    token: String,
    http: reqwest::Client,
}
impl StandInRunner {
    async fn enroll(entry: &Entry, name: &str) -> Self {
        use branvil::test_support::input;
        let owner = &entry.branvil().owner;
        owner
            .members_create(input(json!({"name":name,"kind":"runner"})))
            .await
            .unwrap();
        let label = input(json!({"label":"runner"}));
        Self {
            base: format!("{}/api/v1/runner", entry.branvil().data.base_url()),
            token: owner
                .members_issue_token(name.into(), label)
                .await
                .unwrap()
                .token,
            http: reqwest::Client::new(),
        }
    }
    /// Claims work as a ready runner holding the default member snapshot.
    async fn claim(&self) -> Value {
        let snapshot = gb_environment::recipe::Recipe::load(
            &gb_base::home::python_package().join("templates"),
        )
        .unwrap()
        .name(None);
        let report = json!({"version":gb_base::BUILD_VERSION,"max_jobs":1,
            "architecture":gb_environment::image::device_architecture(),"executor":"fixture",
            "executor_state":"ready","images":[],"accept":true,"running_jobs":0,
            "machine":{"logical_cpus":8,"total_memory_mib":16384,"available_memory_mib":16384},
            "member_runs":{"snapshots":[snapshot],"checkouts":[],"preparation":{"state":"ready"}}});
        let response = self
            .http
            .post(format!("{}/claim", self.base))
            .bearer_auth(&self.token);
        let response = response.json(&report).send().await.unwrap();
        if response.status() == StatusCode::NO_CONTENT {
            return Value::Null;
        }
        response.json().await.unwrap()
    }
    /// Claims until a member run is given.
    async fn claim_member_run(&self) -> Value {
        for _ in 0..600 {
            let claimed = self.claim().await;
            if claimed["work"] == "member" {
                return claimed["claim"].clone();
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        panic!("no member run was given to the runner");
    }
    /// Opens the run's stream with a plain request, which the Hub refuses
    /// before the upgrade when the lease does not admit the runner.
    async fn stream(&self, id: &str, lease: &str) -> StatusCode {
        let url = format!("{}/member-runs/{id}/stream", self.base);
        let request = self.http.get(url).bearer_auth(&self.token);
        let request = request.header(gb_runner::ci::api::LEASE_HEADER, lease);
        request.send().await.unwrap().status()
    }
    /// Connects the run's stream as the runner's relay does.
    async fn connect(
        &self,
        id: &str,
        lease: &str,
    ) -> tokio_tungstenite::WebSocketStream<tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>>
    {
        use tokio_tungstenite::tungstenite::client::IntoClientRequest as _;
        let url = format!("{}/member-runs/{id}/stream", self.base).replacen("http", "ws", 1);
        let mut request = url.into_client_request().unwrap();
        let headers = request.headers_mut();
        let bearer = format!("Bearer {}", self.token);
        headers.insert("authorization", bearer.parse().unwrap());
        headers.insert(gb_runner::ci::api::LEASE_HEADER, lease.parse().unwrap());
        tokio_tungstenite::connect_async(request).await.unwrap().0
    }
    async fn heartbeat(&self, id: &str, lease: &str) -> StatusCode {
        let url = format!("{}/member-runs/{id}/heartbeat", self.base);
        let request = self.http.post(url).bearer_auth(&self.token);
        let request = request.header(gb_runner::ci::api::LEASE_HEADER, lease);
        request.send().await.unwrap().status()
    }
}

/// The member run a runner claimed answers only that runner holding that
/// lease (another runner, or another lease, is refused), and its stream
/// opens only the ports of the Hub's machine the run was given.
#[tokio::test(flavor = "multi_thread")]
async fn a_runner_reaches_only_the_run_it_claimed_and_the_ports_it_was_given() {
    let entry = Entry::hosted(
        crate::service_settings::Settings {
            scheduled: false,
            event_queue: false,
            ..Default::default()
        },
        REMOTE_RUNNERS,
    );
    let runner = StandInRunner::enroll(&entry, "fixture-runner").await;
    let other = StandInRunner::enroll(&entry, "other-runner").await;
    ready_ticket(&entry, "Remote work").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    let claim = runner.claim_member_run().await;
    let (id, lease) = (
        claim["id"].as_str().unwrap(),
        claim["lease"].as_str().unwrap(),
    );
    assert_eq!(
        runner.heartbeat(id, "another-lease").await,
        StatusCode::CONFLICT
    );
    assert_eq!(other.heartbeat(id, lease).await, StatusCode::CONFLICT);
    assert_eq!(runner.heartbeat(id, lease).await, StatusCode::NO_CONTENT);
    assert_eq!(other.stream(id, lease).await, StatusCode::CONFLICT);
    // The claimant is admitted, and only lacks the upgrade.
    assert_eq!(runner.stream(id, lease).await, StatusCode::BAD_REQUEST);
    // Over the stream, the runner cannot open a connection to a port of the
    // Hub's machine the run was not given, even one that listens.
    use futures_util::{SinkExt as _, StreamExt as _};
    use tokio_tungstenite::tungstenite::Message;
    let mut stream = runner.connect(id, lease).await;
    let hubs = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = hubs.local_addr().unwrap().port();
    let mut open = 7u32.to_be_bytes().to_vec();
    open.push(1);
    open.extend_from_slice(&port.to_be_bytes());
    stream.send(Message::Binary(open.into())).await.unwrap();
    let answer = tokio::time::timeout(Duration::from_secs(30), async {
        loop {
            if let Some(Ok(Message::Binary(frame))) = stream.next().await
                && frame[..4] == 7u32.to_be_bytes()
            {
                break frame[4];
            }
        }
    });
    assert_eq!(answer.await.unwrap(), 4, "the stream is reset");
    let reached = tokio::time::timeout(Duration::from_millis(300), hubs.accept()).await;
    assert!(reached.is_err(), "nothing reached the port");
    entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
}

/// A runner's result whose archive names a path outside the run's files is
/// refused whole: nothing is written outside, and the run fails.
#[tokio::test(flavor = "multi_thread")]
async fn a_runners_result_cannot_write_outside_the_runs_files() {
    use futures_util::SinkExt as _;
    use tokio_tungstenite::tungstenite::Message;
    let entry = Entry::hosted(
        crate::service_settings::Settings {
            scheduled: false,
            event_queue: false,
            ..Default::default()
        },
        REMOTE_RUNNERS,
    );
    let runner = StandInRunner::enroll(&entry, "fixture-runner").await;
    ready_ticket(&entry, "Remote work").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    let claim = runner.claim_member_run().await;
    let (id, lease) = (
        claim["id"].as_str().unwrap(),
        claim["lease"].as_str().unwrap(),
    );
    let mut stream = runner.connect(id, lease).await;
    // The archive's one file names a path beside the directory it unpacks to.
    let outside = format!("escaped-{}", uuid::Uuid::new_v4().simple());
    let mut header = tar::Header::new_gnu();
    let name = format!("../{outside}");
    header.as_gnu_mut().unwrap().name[..name.len()].copy_from_slice(name.as_bytes());
    header.set_size(4);
    header.set_mode(0o644);
    header.set_entry_type(tar::EntryType::Regular);
    header.set_cksum();
    let mut tar = tar::Builder::new(flate2::write::GzEncoder::new(
        Vec::new(),
        flate2::Compression::fast(),
    ));
    tar.append(&header, &b"evil"[..]).unwrap();
    let archive = tar.into_inner().unwrap().finish().unwrap();
    let reply = serde_json::to_value(gb_wire::CommandReply::default()).unwrap();
    let control = serde_json::to_vec(&json!({"Finish":{"reply":{"Ok":reply}}})).unwrap();
    let mut packet = (control.len() as u32).to_be_bytes().to_vec();
    packet.extend_from_slice(&control);
    packet.extend_from_slice(&archive);
    for (op, payload) in [(5u8, packet), (6, vec![])] {
        let mut frame = 0u32.to_be_bytes().to_vec();
        frame.push(op);
        frame.extend_from_slice(&payload);
        stream.send(Message::Binary(frame.into())).await.unwrap();
    }
    let record = finished(&entry, id).await;
    assert_eq!(record.status, RunState::Failed);
    for directory in [std::env::temp_dir(), entry.workspace().to_path_buf()] {
        assert!(!directory.join(&outside).exists());
    }
    entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
}

/// What changed while the Hub was down is collected as soon as it starts
/// again with its code host: the checkout of a ticket closed meanwhile is
/// closed, and the placements of a runner the code host no longer has go.
#[tokio::test(flavor = "multi_thread")]
async fn a_starting_hub_collects_what_changed_while_it_was_down() {
    use branvil::test_support::input;
    let entry = Entry::hosted(Default::default(), REMOTE_RUNNERS);
    StandInRunner::enroll(&entry, "fixture-runner").await;
    let ticket = ready_ticket(&entry, "Done work").await;
    let key = ticket.rsplit('/').next().unwrap();
    let closed = input(json!({"state":"closed"}));
    let owner = &entry.branvil().owner;
    owner
        .tickets_update_ticket("acme/demo", key, closed)
        .await
        .unwrap();
    // The placements the Hub saved before it stopped.
    let file = entry.native.data.join("member-run-placements.json");
    let place = |runner: &str, subject: Value| json!({"runner":runner,"slot":"slot","repository":"acme/demo","subject":subject,"closed":false});
    let saved = json!({"ticket":place("fixture-runner", json!(ticket)),"gone":place("gone-runner", Value::Null)});
    std::fs::write(&file, saved.to_string()).unwrap();
    let started = crate::api::Api::for_test_with(
        &entry._root.path().join("started"),
        crate::api::Selected::default(),
        &entry.native.data,
        8765,
        "started",
    );
    started
        .branvil
        .set(entry.branvil().data.clone())
        .ok()
        .unwrap();
    let (_attached, ready) = tokio::sync::watch::channel(true);
    let upkeep = tokio::spawn(crate::runner_member::hub::Hub::upkeep(
        Arc::new(started),
        ready,
    ));
    let collected = || {
        let saved: Value = serde_json::from_slice(&std::fs::read(&file).unwrap()).unwrap();
        saved.get("gone").is_none()
            && saved
                .get("ticket")
                .is_none_or(|place| place["closed"] == true)
    };
    until(collected).await;
    upkeep.abort();
}

/// A run whose member may read the Hub machine's files never goes to a
/// runner on another machine.
#[tokio::test(flavor = "multi_thread")]
async fn a_run_granted_the_hubs_files_is_not_given_to_another_machine() {
    let entry = Entry::hosted(
        crate::service_settings::Settings {
            scheduled: false,
            event_queue: false,
            ..Default::default()
        },
        REMOTE_RUNNERS,
    );
    let runner = StandInRunner::enroll(&entry, "fixture-runner").await;
    std::fs::create_dir_all(entry._root.path().join("home/Documents/reference")).unwrap();
    std::fs::write(
        entry
            .workspace()
            .join(".guildbotics/config/intelligences/cli_agent_filesystem_grants.yml"),
        "documents:\n  - path: Documents/reference\n    access: read\n",
    )
    .unwrap();
    ready_ticket(&entry, "Local work").await;
    entry.call("POST", "/scheduler/start", json!({})).await;
    until(|| runs(&entry) == 1).await;
    let run_id = RunStore::open(entry.workspace()).records().unwrap()[0]
        .run_id
        .clone();
    // With the Hub taking no member runs, the run waits for it.
    assert_eq!(finished(&entry, &run_id).await.status, RunState::Deferred);
    assert_ne!(runner.claim().await["work"], "member");
    entry
        .call("POST", "/scheduler/stop", json!({"force":true}))
        .await;
}

/// An enrolled runner that takes member runs prepares the member VM from the
/// Hub's package and recipe, and the Hub shows it ready for them.
#[tokio::test(flavor = "multi_thread")]
async fn an_enrolled_runner_prepares_the_member_vm_and_the_hub_shows_it_ready() {
    use branvil::test_support::input;
    let root = tempfile::tempdir().unwrap();
    let hub = Arc::new(crate::auth::ServerAuth::open(&root.path().join("hub"), 8765).unwrap());
    let native = crate::member::native::tests::hosted(
        root.path(),
        "\n[ci.runner_limits.fixture-runner]\nmember_runs_enabled = true\n",
        Some(hub.clone()),
    );
    let branvil = native.fixture.as_ref().unwrap();
    branvil
        .owner
        .members_create(input(json!({"name":"fixture-runner","kind":"runner"})))
        .await
        .unwrap();
    let token = branvil
        .owner
        .members_issue_token("fixture-runner".into(), input(json!({"label":"runner"})))
        .await
        .unwrap()
        .token;
    let runner = root.path().join("runner");
    let vm_home = runner.join("msb-home");
    let _machine = gb_environment::runtime::double::install_at(
        &vm_home,
        Arc::new(|_| unreachable!("the runner runs no member")),
    );
    let serving = tokio::spawn(
        Arc::new(
            gb_runner::runner::Runner::new(
                gb_runner::runner::Api::new(branvil.data.base_url(), &token),
                runner.join("work"),
            )
            .idle_wait(Duration::from_millis(50))
            .member_runs(Some(Arc::new(crate::runner_member::worker::Worker::new(
                runner.join("member-runs"),
                vm_home,
            )))),
        )
        .serve(|| Arc::new(branvil::test_support::Fake::new())),
    );
    let owner = std::fs::read_to_string(hub.owner_token_path()).unwrap();
    let diagnostics = format!("{}/api/v1/admin/diagnostics", branvil.data.base_url());
    let client = reqwest::Client::new();
    let mut row = Value::Null;
    for _ in 0..400 {
        let view: Value = client
            .get(&diagnostics)
            .bearer_auth(owner.trim())
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        row = view["runner"]["runners"]
            .as_array()
            .into_iter()
            .flatten()
            .find(|row| row["name"] == "fixture-runner")
            .cloned()
            .unwrap_or_default();
        if row["member_run_preparation"] == json!({"state":"ready"}) {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(row["member_runs_enabled"], true, "{row}");
    assert_eq!(
        row["member_run_preparation"],
        json!({"state":"ready"}),
        "{row}"
    );
    serving.abort();
}
