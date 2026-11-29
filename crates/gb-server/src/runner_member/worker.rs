//! Runner-side staging and the shared VM lifecycle.
use std::{
    collections::BTreeSet,
    net::Ipv4Addr,
    path::{Path, PathBuf},
    sync::{Arc, Mutex},
    time::{Duration, Instant},
};

use anyhow::Context as _;
use gb_environment::{guest_process, runtime};
use gb_runner::{
    member_run::{Claim, Inventory, Preparation, PreparationFailure, PreparationState},
    runner::{Api, ApiError, MemberRuns},
};
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite::{Message, client::IntoClientRequest};
use tokio_util::sync::CancellationToken;

use super::{
    relay::{self, Relay},
    transfer,
    wire::{self, Control, Plan, RemoteFailure, Source},
};

pub struct Worker {
    root: PathBuf,
    vm_home: PathBuf,
    state: Arc<Mutex<State>>,
}

#[derive(Default)]
struct State {
    updating: bool,
    next_check: Option<Instant>,
    snapshot: Option<String>,
    preparation: Option<PreparationState>,
}

impl State {
    fn finish(&mut self, result: Result<Option<String>, PreparationFailure>) {
        self.preparation = match &result {
            Ok(Some(_)) => Some(PreparationState::Ready),
            Ok(None) => None,
            Err(reason) => Some(PreparationState::Failed { reason: *reason }),
        };
        self.snapshot = result.ok().flatten();
        self.updating = false;
        self.next_check = Some(Instant::now() + Duration::from_secs(20));
    }
}

impl Worker {
    pub fn new(root: PathBuf, vm_home: PathBuf) -> Self {
        Self {
            root,
            vm_home,
            state: Default::default(),
        }
    }
}

impl MemberRuns for Worker {
    fn inventory(&self, api: &Api) -> Inventory {
        let mut state = self.state.lock().unwrap();
        if !state.updating && state.next_check.is_none_or(|at| Instant::now() >= at) {
            if state.next_check.is_none() {
                let runs = self.root.join("runs");
                if let Err(error) = std::fs::remove_dir_all(&runs)
                    && error.kind() != std::io::ErrorKind::NotFound
                {
                    tracing::warn!("cannot remove abandoned member run files: {error}");
                }
            }
            state.updating = true;
            let (state, api, root, home) = (
                self.state.clone(),
                api.clone(),
                self.root.clone(),
                self.vm_home.clone(),
            );
            tokio::spawn(async move {
                let mut stage = PreparationFailure::Check;
                let result = prepare(&api, &root, &home, &state, &mut stage)
                    .await
                    .map_err(|error| {
                        tracing::warn!(?stage, "cannot prepare member VM: {error:#}");
                        stage
                    });
                state.lock().unwrap().finish(result);
            });
        }
        Inventory {
            // Hold admission until the check confirms the snapshot still matches.
            snapshot: (!state.updating).then(|| state.snapshot.clone()).flatten(),
            checkouts: slots(&self.root.join("work")),
            preparation: state.preparation,
        }
    }

    fn retain(&self, keys: Vec<String>) {
        retain(&self.root.join("work"), &keys);
    }

    fn run<'a>(
        &'a self,
        api: &'a Api,
        claim: Claim,
    ) -> std::pin::Pin<Box<dyn Future<Output = Result<(), ApiError>> + Send + 'a>> {
        Box::pin(async move {
            self.run_claim(api, claim)
                .await
                .map_err(|e| ApiError::Other(e.to_string()))
        })
    }
}

fn slots(root: &Path) -> Vec<String> {
    std::fs::read_dir(root)
        .into_iter()
        .flatten()
        .flatten()
        .filter_map(|entry| {
            let key = entry.file_name().into_string().ok()?;
            valid_key(&key).then_some(key)
        })
        .collect()
}

fn retain(root: &Path, keep: &[String]) {
    for key in slots(root) {
        if !keep.contains(&key)
            && let Err(error) = std::fs::remove_dir_all(root.join(key))
        {
            tracing::warn!("cannot remove unused member checkout: {error}");
        }
    }
}

fn valid_key(key: &str) -> bool {
    key.len() == 64 && key.bytes().all(|b| b.is_ascii_hexdigit())
}

async fn checked(request: reqwest::RequestBuilder) -> anyhow::Result<reqwest::Response> {
    let response = Api::member_response(request.send().await?)
        .await
        .map_err(|e| anyhow::anyhow!(e.to_string()))?;
    Ok(response)
}

async fn prepare(
    api: &Api,
    root: &Path,
    home: &Path,
    state: &Arc<Mutex<State>>,
    stage: &mut PreparationFailure,
) -> anyhow::Result<Option<String>> {
    let status: Preparation = checked(api.member_request(reqwest::Method::GET, "preparation"))
        .await?
        .json()
        .await?;
    anyhow::ensure!(
        status.version == gb_base::BUILD_VERSION,
        "member VM package version differs from runner"
    );
    if !status.enabled {
        return Ok(None);
    }
    let name = status
        .snapshot
        .context("Hub did not provide a member snapshot recipe")?;
    let preparing = || state.lock().unwrap().preparation = Some(PreparationState::Preparing);
    *stage = PreparationFailure::Runtime;
    runtime::ready(home).map_err(|error| anyhow::anyhow!("{error:?}"))?;
    std::fs::create_dir_all(root)?;
    *stage = PreparationFailure::Package;
    let package = package_at(root);
    if !package.is_dir() {
        preparing();
        let response = checked(api.member_request(reqwest::Method::GET, "package")).await?;
        anyhow::ensure!(
            response
                .headers()
                .get("x-guildbotics-version")
                .and_then(|value| value.to_str().ok())
                == Some(gb_base::BUILD_VERSION),
            "member VM package version changed during preparation"
        );
        let bytes = response.bytes().await?;
        let temp = tempfile::tempdir_in(root)?;
        transfer::unpack(&bytes, temp.path(), 128 << 20)?;
        std::fs::create_dir_all(package.parent().unwrap())?;
        std::fs::rename(temp.path(), &package)?;
    }
    let recipe = gb_environment::recipe::Recipe::load(&package.join("templates"))
        .map_err(|error| anyhow::anyhow!(error.to_string()))?;
    anyhow::ensure!(
        recipe.name(None) == name,
        "member snapshot recipe differs from Hub"
    );
    *stage = PreparationFailure::Snapshot;
    if gb_environment::snapshot::ready(home, &name).is_err() {
        let state = state.clone();
        let vm_home = home.to_path_buf();
        gb_environment::snapshot::build(
            home,
            &name,
            "Member snapshot build timed out".into(),
            move |directory, stop| {
                let home = vm_home.clone();
                let recipe = recipe.clone();
                async move {
                    state.lock().unwrap().preparation = Some(PreparationState::Preparing);
                    runtime::build_snapshot(
                        runtime::Build {
                            home: &home,
                            directory: &directory,
                            image: &recipe.image,
                            recipe: &recipe,
                            pull: true,
                            resources: gb_config::agent_environment::Resources::default(),
                            nameservers: &[],
                        },
                        |_| {},
                        stop,
                    )
                    .await
                }
            },
        )
        .await
        .map_err(|error| anyhow::anyhow!(error.to_string()))?;
        gb_environment::snapshot::prune(home, &name, |path| async move {
            runtime::remove_snapshot(path).await.map(|()| true)
        })
        .await
        .map_err(|error| anyhow::anyhow!(error))?;
    }
    Ok(Some(name))
}

fn package_at(root: &Path) -> PathBuf {
    root.join("package").join(gb_base::BUILD_VERSION)
}

impl Worker {
    async fn run_claim(&self, api: &Api, claim: Claim) -> anyhow::Result<()> {
        let request = api
            .member_request(reqwest::Method::GET, &format!("{}/stream", claim.id))
            .build()?;
        let mut url = request.url().clone();
        let scheme = if url.scheme() == "https" { "wss" } else { "ws" };
        url.set_scheme(scheme)
            .map_err(|_| anyhow::anyhow!("invalid runner URL"))?;
        let mut ws = url.as_str().into_client_request()?;
        ws.headers_mut().insert(
            reqwest::header::AUTHORIZATION,
            request
                .headers()
                .get(reqwest::header::AUTHORIZATION)
                .unwrap()
                .clone(),
        );
        ws.headers_mut()
            .insert(gb_runner::ci::api::LEASE_HEADER, claim.lease.parse()?);
        let (socket, _) = tokio_tungstenite::connect_async(ws).await?;
        let stop = CancellationToken::new();
        let (relay, outgoing) = Relay::new(BTreeSet::new(), stop.clone());
        let (controls, mut incoming) = mpsc::channel(2);
        let connection = relay::connect(
            socket,
            relay.clone(),
            outgoing,
            controls,
            |message| match message {
                Message::Binary(bytes) => Some(bytes.to_vec()),
                _ => None,
            },
            |bytes| Message::Binary(bytes.into()),
        );
        let heartbeat = async {
            let mut last = tokio::time::Instant::now();
            let lease = Duration::from_secs(claim.lease_secs);
            loop {
                let renewal = tokio::time::timeout_at(last + lease, async {
                    tokio::time::sleep(Duration::from_secs(10)).await;
                    let sent_at = tokio::time::Instant::now();
                    let response = api
                        .member_request(reqwest::Method::POST, &format!("{}/heartbeat", claim.id))
                        .header(gb_runner::ci::api::LEASE_HEADER, &claim.lease)
                        .timeout(Duration::from_secs(5))
                        .send()
                        .await;
                    (sent_at, response)
                })
                .await;
                match renewal {
                    Ok((sent_at, Ok(response))) if response.status().is_success() => last = sent_at,
                    Ok((_, Ok(response))) if response.status().is_client_error() => break,
                    Err(_) => break,
                    _ => {}
                }
            }
            stop.cancel();
        };
        let vm = async {
            let packet = incoming
                .recv()
                .await
                .ok_or_else(|| anyhow::anyhow!("member relay closed"))?;
            let (Control::Start(plan), files) = wire::decode(&packet)? else {
                anyhow::bail!("member relay did not offer a run");
            };
            let language = run_language(&plan.env);
            if let Err(error) = self
                .execute(*plan, files, &relay, &stop, &mut incoming)
                .await
            {
                tracing::warn!("member VM setup or state transfer failed: {error}");
                let reply = Err(RemoteFailure::Runtime(crate::i18n::t(
                    language,
                    "cli.server.member_runner_transfer_failed",
                    &[],
                )));
                relay
                    .send_control(&wire::encode(Control::Finish { reply }, &[])?)
                    .await?;
                let packet = incoming
                    .recv()
                    .await
                    .ok_or_else(|| anyhow::anyhow!("member result was not acknowledged"))?;
                anyhow::ensure!(
                    matches!(wire::decode(&packet)?, (Control::Finished, [])),
                    "member result was not acknowledged"
                );
            }
            Ok(())
        };
        let result = tokio::select! {
            result = vm => result,
            () = async { tokio::join!(connection, heartbeat); } => {
                anyhow::bail!("member assignment ended while connecting");
            },
        };
        stop.cancel();
        result
    }

    async fn execute(
        &self,
        plan: Plan,
        files: &[u8],
        relay: &Arc<Relay>,
        stop: &CancellationToken,
        incoming: &mut mpsc::Receiver<Vec<u8>>,
    ) -> anyhow::Result<()> {
        anyhow::ensure!(valid_key(&plan.key), "invalid member checkout key");
        let files = RunFiles::receive(&self.root, files)?;
        let persistent = self.root.join("work").join(&plan.key);
        let mut mounts = Vec::new();
        let mut generated = Vec::new();
        for (index, mount) in plan.mounts.into_iter().enumerate() {
            let src = files.staged.join(index.to_string());
            let capture = files.returned.join(index.to_string());
            let (path, readonly) = match mount.source {
                Source::Code => (package_at(&self.root), true),
                Source::Checkout => (persistent.join("clones"), false),
                Source::BuildCache => (persistent.join("sccache"), false),
                Source::Artifacts | Source::SessionDir | Source::SessionFile => {
                    if src.exists() {
                        std::fs::rename(src, &capture)?;
                    }
                    (capture, false)
                }
                Source::ReadOnly => (src, true),
                Source::StandIn => (src, false),
            };
            if !path.exists() {
                std::fs::create_dir_all(&path)?;
            }
            for (leaf, id) in mount.generated {
                let mut components = Path::new(&leaf).components();
                anyhow::ensure!(
                    matches!(components.next(), Some(std::path::Component::Normal(_)))
                        && components.next().is_none(),
                    "invalid generated tool state path"
                );
                generated.push((path.join(leaf), files.returned.join(id.to_string())));
            }
            mounts.push(gb_environment::Mount {
                guest: mount.at,
                host: Some(path),
                readonly,
                quota_mib: mount.quota_mib,
            });
        }
        let mut listeners = tokio::task::JoinSet::new();
        for port in &plan.connection_ports {
            let listener = relay_listener(*port).await?;
            let (relay, port) = (relay.clone(), *port);
            listeners.spawn(async move { relay.listen(listener, port).await });
        }
        let snapshot = gb_environment::snapshot::ready(&self.vm_home, &plan.snapshot)
            .map_err(|error| anyhow::anyhow!("{error:?}"))?;
        let network = gb_environment::Network {
            unrestricted: plan.unrestricted,
            domains: plan.domains,
            host_ports: plan.connection_ports,
            local_network: plan.local_network,
            nameservers: plan.nameservers,
        };
        let boot = runtime::Boot {
            files: None,
            home: &self.vm_home,
            snapshot: &snapshot,
            memory_mib: plan.memory_mib,
            cpus: plan.cpus,
            mounts: &mounts,
            links: &[],
            network: &network,
            worktree: None,
        };
        let stdin = serde_json::to_vec(&plan.request)?;
        let argv = gb_environment::ENTRY
            .iter()
            .map(ToString::to_string)
            .collect::<Vec<_>>();
        let process = runtime::Process {
            argv: &argv,
            cwd: &plan.cwd,
            env: &plan.env,
            stdin: &stdin,
        };
        let language = run_language(process.env);
        let commands = guest_process::Channel::new();
        let cancel_command = stop.child_token();
        let (acknowledge, acknowledgement) = tokio::sync::oneshot::channel();
        let vm =
            runtime::run_with_capture(&boot, &process, &commands, &cancel_command, async |reply| {
                let result = files
                    .send_result(generated, reply, language, relay, acknowledgement, stop)
                    .await;
                result.map_err(|_| {
                    gb_environment::Failure::Runtime(gb_environment::Sentence::key(
                        "cli.server.member_runner_interrupted",
                    ))
                })
            });
        let bridge = serve_until_finished(
            &commands,
            relay,
            incoming,
            &cancel_command,
            language,
            acknowledge,
        );
        tokio::pin!(vm, bridge);
        let result = tokio::select! {
            result = &mut vm => result,
            () = &mut bridge => vm.await,
        };
        listeners.abort_all();
        result.map_err(|error| anyhow::anyhow!("{error:?}"))
    }
}

struct RunFiles {
    _directory: tempfile::TempDir,
    staged: PathBuf,
    returned: PathBuf,
}

impl RunFiles {
    fn receive(root: &Path, archive: &[u8]) -> anyhow::Result<Self> {
        let runs = root.join("runs");
        std::fs::create_dir_all(&runs)?;
        let directory = tempfile::tempdir_in(&runs)?;
        let staged = directory.path().join("inputs");
        let returned = directory.path().join("return");
        std::fs::create_dir(&staged)?;
        std::fs::create_dir(&returned)?;
        transfer::unpack(archive, &staged, 256 << 20)?;
        Ok(Self {
            _directory: directory,
            staged,
            returned,
        })
    }

    async fn send_result(
        &self,
        generated: Vec<(PathBuf, PathBuf)>,
        reply: Result<gb_wire::CommandReply, gb_environment::Failure>,
        language: &str,
        relay: &Relay,
        acknowledgement: tokio::sync::oneshot::Receiver<()>,
        stop: &CancellationToken,
    ) -> anyhow::Result<()> {
        for (source, target) in generated {
            transfer::copy_state_file(&source, &target)?;
        }
        let archive = transfer::pack(&self.returned)?;
        let packet = wire::encode(
            Control::Finish {
                reply: reply
                    .map(Box::new)
                    .map_err(|failure| RemoteFailure::from_failure(failure, language)),
            },
            &archive,
        )?;
        relay.send_control(&packet).await?;
        tokio::select! {
            biased;
            result = acknowledgement => result.map_err(anyhow::Error::from),
            () = stop.cancelled() => anyhow::bail!("member result was not acknowledged"),
        }
    }
}

async fn relay_listener(port: u16) -> std::io::Result<tokio::net::TcpListener> {
    tokio::net::TcpListener::bind((Ipv4Addr::LOCALHOST, port)).await
}

fn run_language(env: &[(String, String)]) -> &'static str {
    env.iter()
        .find(|(key, _)| key == "LANGUAGE")
        .map_or("en", |(_, value)| crate::i18n::language(value))
}

async fn serve_until_finished(
    commands: &guest_process::Channel,
    relay: &Relay,
    incoming: &mut mpsc::Receiver<Vec<u8>>,
    cancel: &CancellationToken,
    language: &'static str,
    acknowledge: tokio::sync::oneshot::Sender<()>,
) {
    if serve_commands(commands, relay, incoming, cancel, language)
        .await
        .is_ok()
    {
        let _ = acknowledge.send(());
    } else {
        cancel.cancel();
    }
}

pub(super) async fn serve_commands(
    commands: &guest_process::Channel,
    relay: &Relay,
    incoming: &mut mpsc::Receiver<Vec<u8>>,
    cancel_command: &CancellationToken,
    language: &'static str,
) -> anyhow::Result<()> {
    let mut requests = tokio::task::JoinSet::<anyhow::Result<Vec<u8>>>::new();
    loop {
        let packet = tokio::select! {
            completed = requests.join_next(), if !requests.is_empty() => {
                let output = completed.expect("pending member request")??;
                relay.send_control(&output).await?;
                continue;
            }
            packet = incoming.recv() => packet.ok_or_else(|| anyhow::anyhow!("member relay closed"))?,
        };
        match wire::decode(&packet)? {
            (Control::Finished, []) => return Ok(()),
            (Control::Stop, []) => cancel_command.cancel(),
            (
                Control::Run {
                    argv,
                    cwd,
                    environment,
                    limit,
                    timeout_ms,
                },
                input,
            ) if requests.is_empty() && !cancel_command.is_cancelled() => {
                let process = guest_process::Process {
                    argv,
                    cwd,
                    env: environment,
                    stdin: input.to_vec(),
                    limit,
                };
                let commands = commands.clone();
                let deadline =
                    std::time::Instant::now() + Duration::from_millis(timeout_ms.min(300_000));
                requests.spawn(async move {
                    match commands.execute_until(process, deadline).await {
                        Ok(mut output) => {
                            let stdout_len = output.stdout.len();
                            output.stdout.append(&mut output.stderr);
                            wire::encode(
                                Control::Output {
                                    code: output.code,
                                    stdout_len,
                                },
                                &output.stdout,
                            )
                        }
                        Err(failure) => wire::encode(
                            Control::Error(RemoteFailure::from_failure(failure, language)),
                            &[],
                        ),
                    }
                });
            }
            _ => anyhow::bail!("unexpected runner member command"),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn member_snapshot_preparation_can_use_the_ci_sdk_home_in_the_same_process() {
        use gb_runner::runner::executor::Microsandbox;
        let directory = tempfile::tempdir().unwrap();
        let home = directory.path().join("configured-ci-home");
        let worker = Worker::new(directory.path().join("member-runs"), home.clone());
        let ci = Microsandbox::runner(home, "fixture", None);
        assert!(ci.images().await.unwrap().is_empty());

        let templates = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../guildbotics/templates");
        let recipe = gb_environment::recipe::Recipe::load(&templates).unwrap();
        let missing = gb_environment::snapshot::snapshots_dir(&worker.vm_home).join("missing");
        let build = |home| runtime::Build {
            home,
            directory: &missing,
            recipe: &recipe,
            image: &recipe.image,
            pull: true,
            resources: gb_config::agent_environment::Resources::default(),
            nameservers: &[],
        };
        // The builder binds to the SDK backend before trying to resolve the
        // snapshot directory. A missing directory stops it before it boots.
        let expected = missing.canonicalize().unwrap_err().to_string();
        let result =
            runtime::build_snapshot(build(&worker.vm_home), |_| {}, CancellationToken::new()).await;
        assert_eq!(result.unwrap_err(), expected);
        let old_home = runtime::home(&worker.root);
        let result =
            runtime::build_snapshot(build(&old_home), |_| {}, CancellationToken::new()).await;
        assert!(result.unwrap_err().contains("configured-ci-home"));
    }

    #[tokio::test]
    async fn preparation_reports_actual_work_and_keeps_the_last_state_during_checks() {
        use axum::{
            Json, Router, extract::Path as RequestPath, http::StatusCode, response::IntoResponse,
            routing::get,
        };
        use tokio::sync::oneshot;

        let root = tempfile::tempdir().unwrap();
        let home = runtime::home(root.path());
        for file in runtime::placed_files(&home) {
            std::fs::create_dir_all(file.parent().unwrap()).unwrap();
            std::fs::write(file, b"").unwrap();
        }
        std::fs::write(home.join("version"), runtime::RUNTIME_VERSION).unwrap();
        let package = tempfile::tempdir().unwrap();
        let templates = package.path().join("templates");
        let environment = templates.join("environment");
        std::fs::create_dir_all(&environment).unwrap();
        let source =
            Path::new(env!("CARGO_MANIFEST_DIR")).join("../../guildbotics/templates/environment");
        for name in ["recipe.json", "cli_provision.json", "requirements.txt"] {
            std::fs::copy(source.join(name), environment.join(name)).unwrap();
        }
        let snapshot = gb_environment::recipe::Recipe::load(&templates)
            .unwrap()
            .name(None);
        std::fs::create_dir_all(gb_environment::snapshot::snapshots_dir(&home).join(&snapshot))
            .unwrap();
        let preparation = Preparation {
            version: gb_base::BUILD_VERSION.into(),
            enabled: true,
            snapshot: Some(snapshot.clone()),
        };
        let packed = transfer::pack(package.path()).unwrap();

        let (requests, mut incoming) = mpsc::channel(1);
        let app = Router::new().route(
            "/api/v1/runner/member-runs/{kind}",
            get(move |RequestPath(kind): RequestPath<String>| async move {
                let (reply, response) = oneshot::channel::<axum::response::Response>();
                requests.send((kind, reply)).await.unwrap();
                response.await.unwrap()
            }),
        );
        let listener = relay_listener(0).await.unwrap();
        let api = Api::new(
            &format!("http://{}", listener.local_addr().unwrap()),
            "fixture",
        );
        let server = tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        let worker = Worker::new(root.path().into(), home);
        let check_again = || worker.state.lock().unwrap().next_check = Some(Instant::now());
        async fn settled(worker: &Worker, api: &Api) -> Inventory {
            while worker.state.lock().unwrap().updating {
                tokio::task::yield_now().await;
            }
            worker.inventory(api)
        }

        let result = tokio::time::timeout(Duration::from_secs(5), async {
            assert_eq!(worker.inventory(&api).preparation, None);
            for retry in [false, true] {
                let (kind, reply) = incoming.recv().await.unwrap();
                assert_eq!(kind, "preparation");
                let previous = retry.then_some(PreparationState::Failed {
                    reason: PreparationFailure::Package,
                });
                assert_eq!(worker.inventory(&api).preparation, previous);
                assert!(reply.send(Json(&preparation).into_response()).is_ok());
                let (kind, reply) = incoming.recv().await.unwrap();
                assert_eq!(kind, "package");
                let report = worker.inventory(&api);
                assert_eq!(report.preparation, Some(PreparationState::Preparing));
                assert_eq!(report.snapshot, None);
                if retry {
                    let headers = [("x-guildbotics-version", gb_base::BUILD_VERSION)];
                    assert!(
                        reply
                            .send((headers, packed.clone()).into_response())
                            .is_ok()
                    );
                } else {
                    assert!(
                        reply
                            .send(StatusCode::SERVICE_UNAVAILABLE.into_response())
                            .is_ok()
                    );
                    let report = settled(&worker, &api).await;
                    assert_eq!(
                        serde_json::to_value(&report).unwrap()["preparation"],
                        serde_json::json!({"state":"failed","reason":"package"})
                    );
                    assert_eq!(report.snapshot, None);
                    check_again();
                    worker.inventory(&api);
                }
            }
            let report = settled(&worker, &api).await;
            assert_eq!(report.preparation, Some(PreparationState::Ready));
            assert_eq!(report.snapshot.as_deref(), Some(snapshot.as_str()));

            check_again();
            assert_eq!(
                worker.inventory(&api).preparation,
                Some(PreparationState::Ready)
            );
            let (kind, reply) = incoming.recv().await.unwrap();
            assert_eq!(kind, "preparation");
            assert_eq!(
                worker.inventory(&api).preparation,
                Some(PreparationState::Ready)
            );
            assert!(reply.send(Json(&preparation).into_response()).is_ok());
            assert_eq!(
                settled(&worker, &api).await.preparation,
                Some(PreparationState::Ready)
            );
        })
        .await;
        server.abort();
        result.unwrap();
    }

    #[tokio::test]
    async fn runner_relay_listens_only_on_ipv4_loopback() {
        let listener = relay_listener(0).await.unwrap();
        assert_eq!(listener.local_addr().unwrap().ip(), Ipv4Addr::LOCALHOST);
        let (_, connected) = tokio::join!(
            tokio::net::TcpStream::connect(listener.local_addr().unwrap()),
            listener.accept()
        );
        assert!(connected.unwrap().1.ip().is_loopback());
    }

    #[cfg(feature = "server")]
    #[tokio::test]
    async fn stopping_or_timing_out_returns_session_files_before_acknowledging_and_cleaning_up() {
        use super::super::{
            execution::{self, Output},
            lease::Lease,
            relay::tests::{TestRelay, paired_relays},
        };
        use gb_environment::{Failure, Sentence};

        for cancelled in [true, false] {
            tokio::time::timeout(Duration::from_secs(5), async {
                let stop = CancellationToken::new();
                let hub_cancel = CancellationToken::new();
                let runner_cancel = stop.child_token();
                let mut drivers = tokio::task::JoinSet::new();
                let TestRelay {
                    hub,
                    runner,
                    mut hub_in,
                    mut runner_in,
                } = paired_relays(BTreeSet::new(), &stop, &mut drivers).await;
                let runner_root = tempfile::tempdir().unwrap();
                let hub_root = tempfile::tempdir().unwrap();
                let inputs = tempfile::tempdir().unwrap();
                let files =
                    RunFiles::receive(runner_root.path(), &transfer::pack(inputs.path()).unwrap())
                        .unwrap();
                let directory = files._directory.path().to_owned();
                std::fs::write(files.returned.join("7"), b"current session").unwrap();
                let generated = files.staged.join("account-state");
                std::fs::write(&generated, b"current settings").unwrap();

                let (ack, acknowledged) = tokio::sync::oneshot::channel();
                let hub_commands = guest_process::Channel::new();
                let worker_commands = guest_process::Channel::new();
                let sender = async {
                    let reply = if cancelled {
                        runner_cancel.cancelled().await;
                        Err(Failure::Command(Sentence::key(
                            "cli.server.member_runner_interrupted",
                        )))
                    } else {
                        Ok(serde_json::from_value(serde_json::json!({
                            "text_output": "",
                            "failure": {"command":false,"type":"AgentRuntimeError","message":"timed out",
                                        "cli_agent_result":{"error_category":"timeout"}}
                        }))
                        .unwrap())
                    };
                    files
                        .send_result(
                            vec![(generated, files.returned.join("8"))],
                            reply,
                            "en",
                            &runner,
                            acknowledged,
                            &stop,
                        )
                        .await
                        .unwrap();
                    assert_eq!(
                        std::fs::read(hub_root.path().join("session")).unwrap(),
                        b"current session"
                    );
                    assert_eq!(
                        std::fs::read(hub_root.path().join("state")).unwrap(),
                        b"current settings"
                    );
                    drop(files);
                };
                let receive = async {
                    if cancelled {
                        hub_cancel.cancel();
                    }
                    let packet =
                        execution::run_commands(&hub, &mut hub_in, &hub_commands, &hub_cancel)
                            .await
                            .unwrap();
                    assert!(
                        directory.is_dir(),
                        "runner cleaned up before Hub acknowledged"
                    );
                    let lease = Lease::new("run".into(), "runner".into(), "slot".into());
                    let outputs = [(7, "session"), (8, "state")]
                        .into_iter()
                        .map(|(index, name)| Output {
                            index,
                            path: hub_root.path().join(name),
                            baseline: None,
                        })
                        .collect();
                    let reply = lease.accept_result(&packet, outputs, &hub).await.unwrap();
                    if cancelled {
                        assert!(reply.is_err());
                    } else {
                        assert!(matches!(reply, Ok(reply) if reply.failure.is_some()));
                    }
                };
                let bridge = serve_until_finished(
                    &worker_commands,
                    &runner,
                    &mut runner_in,
                    &runner_cancel,
                    "en",
                    ack,
                );
                tokio::join!(sender, receive, bridge);
                assert!(!directory.exists());
                assert_eq!(
                    std::fs::read_dir(runner_root.path().join("runs"))
                        .unwrap()
                        .count(),
                    0
                );
                stop.cancel();
                while let Some(result) = drivers.join_next().await {
                    result.unwrap();
                }
            })
            .await
            .expect("member result round trip timed out");
        }
    }
}
