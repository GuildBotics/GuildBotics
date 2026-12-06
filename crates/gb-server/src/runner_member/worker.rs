//! Runner-side staging and the shared VM lifecycle.
use std::{
    collections::{BTreeMap, BTreeSet},
    net::Ipv4Addr,
    path::{Path, PathBuf},
    sync::{Arc, Mutex},
    time::{Duration, Instant},
};

use anyhow::Context as _;
use gb_environment::{guest_process, recipe::Recipe, runtime, snapshot};
use gb_runner::{
    ci::images::architecture,
    member_run::{Claim, Inventory, Preparation, PreparationFailure, PreparationState},
    runner::{
        Api, ApiError, MemberRuns,
        executor::{ImageInfo, Microsandbox},
    },
};
use tokio::sync::{RwLock, mpsc};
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
    active: Arc<RwLock<()>>,
}

#[derive(Default)]
struct State {
    updating: bool,
    next_check: Option<Instant>,
    snapshots: BTreeSet<String>,
    prune_due: bool,
    preparation: Option<PreparationState>,
}

impl State {
    fn finish(&mut self, preparation: Option<PreparationState>, snapshots: BTreeSet<String>) {
        self.preparation = preparation;
        self.snapshots = snapshots;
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
            active: Default::default(),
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
            let (state, api, root, home, active) = (
                self.state.clone(),
                api.clone(),
                self.root.clone(),
                self.vm_home.clone(),
                self.active.clone(),
            );
            tokio::spawn(async move {
                let mut stage = PreparationFailure::Check;
                let mut snapshots = BTreeSet::new();
                let result = prepare(
                    &api,
                    &root,
                    &home,
                    &state,
                    &active,
                    &mut stage,
                    &mut snapshots,
                )
                .await
                .unwrap_or_else(|error| {
                    tracing::warn!(?stage, "cannot prepare member VM: {error:#}");
                    Some(PreparationState::Failed { reason: stage })
                });
                state.lock().unwrap().finish(result, snapshots);
            });
        }
        Inventory {
            snapshots: state.snapshots.clone(),
            checkouts: slots(&self.root.join("work")),
            preparation: state.preparation,
        }
    }

    fn retain(&self, keys: Vec<String>) {
        // A checkout's directory marks its clones' disk, and goes after it.
        let work = self.root.join("work");
        let gone: Vec<_> = slots(&work)
            .into_iter()
            .filter(|key| !keys.contains(key))
            .collect();
        if gone.is_empty() {
            return;
        }
        let home = self.vm_home.clone();
        tokio::spawn(async move {
            for key in gone {
                let disk = gb_environment::contract::clone_volume(&key);
                match runtime::remove_volume(&home, &disk).await {
                    Ok(()) => {
                        remove_storage(&work.join(key));
                    }
                    Err(error) => tracing::warn!("cannot remove unused member clones: {error}"),
                }
            }
        });
    }

    fn run<'a>(
        &'a self,
        api: &'a Api,
        claim: Claim,
    ) -> std::pin::Pin<Box<dyn Future<Output = Result<(), ApiError>> + Send + 'a>> {
        Box::pin(async move {
            let _active = self.active.read().await;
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

fn remove_storage(path: &Path) -> bool {
    if let Err(error) = std::fs::remove_dir_all(path)
        && error.kind() != std::io::ErrorKind::NotFound
    {
        tracing::warn!("cannot remove unused member storage: {error}");
        return false;
    }
    true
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
    active: &RwLock<()>,
    stage: &mut PreparationFailure,
    snapshots: &mut BTreeSet<String>,
) -> anyhow::Result<Option<PreparationState>> {
    use gb_environment::contract::{SCCACHE_VOLUME_PREFIX, sccache_volume};
    // A cache made after this listing belongs to a member the status may not name yet.
    let existing = runtime::volume_keys(home, SCCACHE_VOLUME_PREFIX).await;
    let status: Preparation = checked(api.member_request(reqwest::Method::GET, "preparation"))
        .await?
        .json()
        .await?;
    anyhow::ensure!(
        status.version == gb_base::BUILD_VERSION,
        "member VM package version differs from runner"
    );
    if let Ok(_idle) = active.try_write() {
        match (&status.build_caches, existing) {
            (Some(keep), Ok(existing)) => {
                for key in existing.iter().filter(|key| !keep.contains(*key)) {
                    if let Err(error) = runtime::remove_volume(home, &sccache_volume(key)).await {
                        tracing::warn!("cannot remove unused member build cache: {error}");
                    }
                }
            }
            (Some(_), Err(error)) => tracing::warn!("cannot list member build caches: {error}"),
            (None, _) => {}
        }
        // The build caches from before they moved to disks.
        remove_storage(&root.join("build-cache"));
    }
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
    let recipe = Recipe::load(&package.join("templates"))
        .map_err(|error| anyhow::anyhow!(error.to_string()))?;
    anyhow::ensure!(
        recipe.name(None) == name,
        "member snapshot recipe differs from Hub"
    );
    let mut failure = None;
    let mut built = false;
    match prepare_snapshot(home, state, &recipe, &name, &recipe.image, None).await {
        Ok(created) => {
            snapshots.insert(name.clone());
            built |= created;
        }
        Err(error) => {
            tracing::warn!("cannot prepare the default member snapshot: {error:#}");
            failure = Some(PreparationFailure::Snapshot);
        }
    }
    let sdk = Microsandbox::runner(home.to_owned(), "member-runs", None);
    let cpu = architecture();
    let mut keep = BTreeSet::from([name.clone()]);
    for image in status
        .images
        .iter()
        .filter(|image| image.architecture == cpu)
    {
        let snapshot = recipe.name(Some(&image.digest));
        keep.insert(snapshot.clone());
        let held = matching_image(sdk.inspect(&image.reference).await, cpu, &image.digest);
        let result = match held {
            Ok(held) => {
                match prepare_snapshot(
                    home,
                    state,
                    &recipe,
                    &snapshot,
                    &held.reference,
                    Some(&image.digest),
                )
                .await
                {
                    Ok(created) => {
                        snapshots.insert(snapshot);
                        built |= created;
                        Ok(())
                    }
                    Err(error) => {
                        tracing::warn!(
                            reference = image.reference,
                            "cannot prepare member snapshot: {error:#}"
                        );
                        Err(PreparationFailure::Snapshot)
                    }
                }
            }
            Err(reason) => {
                tracing::warn!(
                    reference = image.reference,
                    cpu,
                    ?reason,
                    "member image is unavailable"
                );
                Err(reason)
            }
        };
        if let Err(reason) = result {
            failure.get_or_insert(reason);
        }
    }
    if status.images.iter().any(|image| {
        !status.images.iter().any(|candidate| {
            candidate.reference == image.reference && candidate.architecture == cpu
        })
    }) {
        failure.get_or_insert(PreparationFailure::ImageArchitecture);
    }
    let (prune_due, deferred) = {
        let mut state = state.lock().unwrap();
        state.prune_due |= built;
        // Keep the snapshots still being advertised until this refresh publishes
        // its results. They can be pruned on the next refresh.
        let deferred = state.snapshots.iter().any(|name| !keep.contains(name));
        keep.extend(state.snapshots.iter().cloned());
        (state.prune_due, deferred)
    };
    if prune_due
        && let Ok(_idle) = active.try_write()
        && snapshot::ready(home, &name).is_ok()
    {
        match snapshot::prune_except(
            home,
            &name,
            |recipe| keep.contains(recipe),
            |path| async move { runtime::remove_snapshot(path).await.map(|()| true) },
        )
        .await
        {
            Ok(_) => state.lock().unwrap().prune_due = deferred,
            Err(error) => {
                tracing::warn!("cannot prune member snapshots: {error}");
                failure.get_or_insert(PreparationFailure::Snapshot);
            }
        }
    }
    Ok(Some(failure.map_or(PreparationState::Ready, |reason| {
        PreparationState::Failed { reason }
    })))
}

fn matching_image(
    held: Result<Option<ImageInfo>, String>,
    cpu: &str,
    digest: &str,
) -> Result<ImageInfo, PreparationFailure> {
    match held {
        Ok(Some(held))
            if held.architecture.as_deref() == Some(cpu) && held.config_digest == digest =>
        {
            Ok(held)
        }
        Ok(Some(_)) => Err(PreparationFailure::ImageMismatch),
        Ok(None) => Err(PreparationFailure::ImageMissing),
        Err(error) => {
            tracing::warn!("cannot inspect the cached member image: {error}");
            Err(PreparationFailure::Check)
        }
    }
}

async fn prepare_snapshot(
    home: &Path,
    state: &Arc<Mutex<State>>,
    recipe: &Recipe,
    name: &str,
    reference: &str,
    digest: Option<&str>,
) -> anyhow::Result<bool> {
    let status = snapshot::status(home, name)?;
    if status.state == snapshot::State::Ready {
        return Ok(false);
    }
    if digest.is_some() && !snapshot::needs_build(&status, std::time::SystemTime::now()) {
        anyhow::bail!("member snapshot is waiting for a rebuild");
    }
    let state = state.clone();
    let vm_home = home.to_path_buf();
    let recipe = recipe.clone();
    let image = reference.to_owned();
    let digest = digest.map(str::to_owned);
    snapshot::build(
        home,
        name,
        "Member snapshot build timed out".into(),
        move |directory, stop| async move {
            state.lock().unwrap().preparation = Some(PreparationState::Preparing);
            Box::pin(runtime::build_snapshot(
                runtime::Build {
                    home: &vm_home,
                    directory: &directory,
                    image: &image,
                    expected_image_digest: digest.as_deref(),
                    recipe: &recipe,
                    pull: digest.is_none(),
                    resources: gb_config::agent_environment::Resources::default(),
                    nameservers: &[],
                },
                |_| {},
                stop,
            ))
            .await
        },
    )
    .await
    .map_err(anyhow::Error::msg)?;
    snapshot::ready(home, name).map_err(|error| anyhow::anyhow!("{error:?}"))?;
    Ok(true)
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
        let mut session_dirs = BTreeMap::new();
        for (index, mount) in plan.mounts.into_iter().enumerate() {
            let src = files.staged.join(index.to_string());
            let capture = files.returned.join(index.to_string());
            let (path, volume, readonly) = match mount.source {
                Source::Code => (Some(package_at(&self.root)), None, true),
                // The checkout's directory marks its clones' disk.
                Source::Checkout => {
                    std::fs::create_dir_all(&persistent)?;
                    let disk = gb_environment::contract::clone_volume(&plan.key);
                    (None, Some(disk), false)
                }
                Source::BuildCache => {
                    anyhow::ensure!(
                        valid_key(&plan.build_cache),
                        "invalid member build cache key"
                    );
                    let disk = gb_environment::contract::sccache_volume(&plan.build_cache);
                    (None, Some(disk), false)
                }
                Source::Artifacts | Source::SessionDir | Source::SessionFile => {
                    if src.exists() {
                        std::fs::rename(src, &capture)?;
                    }
                    if matches!(mount.source, Source::SessionDir) {
                        session_dirs.insert(index, capture.clone());
                    }
                    (Some(capture), None, false)
                }
                Source::ReadOnly => (Some(src), None, true),
                Source::StandIn => (Some(src), None, false),
            };
            if let Some(path) = path.as_ref().filter(|path| !path.exists()) {
                std::fs::create_dir_all(path)?;
            }
            for (leaf, id) in mount.generated {
                let path = path
                    .as_ref()
                    .context("generated tool state outside a directory")?;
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
                host: path,
                readonly,
                quota_mib: mount.quota_mib,
                volume,
            });
        }
        let mut listeners = tokio::task::JoinSet::new();
        for port in &plan.connection_ports {
            let listener = relay_listener(*port).await?;
            let (relay, port) = (relay.clone(), *port);
            listeners.spawn(async move { relay.listen(listener, port).await });
        }
        let snapshot = snapshot::prepared(&self.vm_home, &plan.snapshot)?;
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
        let command_stop = runtime::Stop {
            cancelled: stop.child_token(),
            interrupted: CancellationToken::new(),
        };
        let (acknowledge, acknowledgement) = tokio::sync::oneshot::channel();
        let vm = runtime::run_with_capture(
            &boot,
            &process,
            &commands,
            &command_stop,
            || true,
            async |reply| {
                let result = files
                    .send_result(generated, reply, language, relay, acknowledgement, stop)
                    .await;
                result.map_err(|_| {
                    gb_environment::Failure::Runtime(gb_environment::Sentence::key(
                        "cli.server.member_runner_interrupted",
                    ))
                })
            },
        );
        let bridge = serve_until_finished(
            &commands,
            relay,
            incoming,
            &command_stop,
            language,
            acknowledge,
            &session_dirs,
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
    stop: &runtime::Stop,
    language: &'static str,
    acknowledge: tokio::sync::oneshot::Sender<()>,
    session_dirs: &BTreeMap<usize, PathBuf>,
) {
    if serve_commands(commands, relay, incoming, stop, language, session_dirs)
        .await
        .is_ok()
    {
        let _ = acknowledge.send(());
    } else {
        stop.cancelled.cancel();
    }
}

pub(super) async fn serve_commands(
    commands: &guest_process::Channel,
    relay: &Relay,
    incoming: &mut mpsc::Receiver<Vec<u8>>,
    stop: &runtime::Stop,
    language: &'static str,
    session_dirs: &BTreeMap<usize, PathBuf>,
) -> anyhow::Result<()> {
    let cancel_command = &stop.cancelled;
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
            // The entry interrupts its turn; the microVM goes on serving the
            // host's processes and session captures until the Hub has the
            // result.
            (Control::Interrupt, []) => stop.interrupted.cancel(),
            (
                Control::CaptureSession {
                    index,
                    id,
                    patterns,
                },
                [],
            ) if requests.is_empty() && !cancel_command.is_cancelled() => {
                let source = session_dirs
                    .get(&index)
                    .context("invalid session mount index")?
                    .clone();
                requests.spawn_blocking(move || {
                    let archive =
                        capture_session(&source, &patterns, &id).unwrap_or_else(|error| {
                            tracing::warn!("cannot capture member session: {error}");
                            Vec::new()
                        });
                    wire::encode(Control::SessionCaptured, &archive)
                });
            }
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

pub(super) fn capture_session(
    source: &Path,
    patterns: &[String],
    id: &str,
) -> anyhow::Result<Vec<u8>> {
    let captured = tempfile::tempdir()?;
    if transfer::copy_session(source, captured.path(), patterns, id)? {
        Ok(transfer::pack(captured.path())?)
    } else {
        Ok(Vec::new())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    // The SDK binds each process to one runtime home. Give each test that
    // opens a real store a fresh process so it can use its own temporary home.
    fn in_isolated_sdk_test_process(test: &str) -> bool {
        const CHILD: &str = "GUILDBOTICS_MEMBER_WORKER_SDK_TEST_CHILD";
        if std::env::var_os(CHILD).is_some() {
            return true;
        }
        let (_, module) = module_path!().split_once("::").expect("a test module path");
        let output = std::process::Command::new(std::env::current_exe().unwrap())
            .args(["--exact", &format!("{module}::{test}")])
            .env(CHILD, "1")
            .output()
            .unwrap();
        let stdout = String::from_utf8_lossy(&output.stdout);
        assert!(
            output.status.success() && stdout.contains("1 passed"),
            "{stdout}\n{}",
            String::from_utf8_lossy(&output.stderr),
        );
        false
    }

    #[test]
    fn custom_image_requires_the_declared_cpu_and_configuration_digest() {
        let held = ImageInfo {
            reference: "example/agent:dev".into(),
            architecture: Some("amd64".into()),
            digest: "manifest".into(),
            config_digest: "config".into(),
            size_bytes: 0,
            created_at: String::new(),
        };
        assert!(matching_image(Ok(Some(held.clone())), "amd64", "config").is_ok());
        for (cpu, digest) in [
            ("amd64", "other"),
            ("arm64", "config"),
            ("amd64", "manifest"),
        ] {
            assert_eq!(
                matching_image(Ok(Some(held.clone())), cpu, digest).unwrap_err(),
                PreparationFailure::ImageMismatch,
            );
        }
        assert_eq!(
            matching_image(Ok(None), "amd64", "config").unwrap_err(),
            PreparationFailure::ImageMissing,
        );
    }

    #[tokio::test]
    async fn member_snapshot_preparation_can_use_the_ci_sdk_home_in_the_same_process() {
        use gb_runner::runner::executor::Microsandbox;
        if !in_isolated_sdk_test_process(
            "member_snapshot_preparation_can_use_the_ci_sdk_home_in_the_same_process",
        ) {
            return;
        }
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
            expected_image_digest: None,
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

        if !in_isolated_sdk_test_process(
            "preparation_reports_actual_work_and_keeps_the_last_state_during_checks",
        ) {
            return;
        }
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
            images: Vec::new(),
            build_caches: None,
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
        let worker = Worker::new(root.path().into(), home.clone());
        let old_cache = root
            .path()
            .join("build-cache")
            .join("1".repeat(64))
            .join("sccache");
        std::fs::create_dir_all(&old_cache).unwrap();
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
                assert!(report.snapshots.is_empty());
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
                    assert!(report.snapshots.is_empty());
                    check_again();
                    worker.inventory(&api);
                }
            }
            let report = settled(&worker, &api).await;
            assert_eq!(report.preparation, Some(PreparationState::Ready));
            assert_eq!(report.snapshots, BTreeSet::from([snapshot.clone()]));

            use gb_environment::contract::{
                CLONE_VOLUME_PREFIX, SCCACHE_VOLUME_PREFIX, clone_volume, sccache_volume,
            };
            let kept_key = "a".repeat(64);
            let removed_key = "b".repeat(64);
            assert!(!root.path().join("build-cache").exists());
            runtime::create_disks(
                &home,
                [sccache_volume(&kept_key), sccache_volume(&removed_key)],
                1024,
            )
            .await
            .unwrap();

            check_again();
            let report = worker.inventory(&api);
            assert_eq!(report.preparation, Some(PreparationState::Ready));
            assert_eq!(report.snapshots, BTreeSet::from([snapshot.clone()]));
            let (kind, reply) = incoming.recv().await.unwrap();
            assert_eq!(kind, "preparation");
            let report = worker.inventory(&api);
            assert_eq!(report.preparation, Some(PreparationState::Ready));
            assert_eq!(report.snapshots, BTreeSet::from([snapshot.clone()]));
            let keep = Preparation {
                build_caches: Some(BTreeSet::from([kept_key.clone()])),
                ..preparation.clone()
            };
            assert!(reply.send(Json(keep).into_response()).is_ok());
            assert_eq!(
                settled(&worker, &api).await.preparation,
                Some(PreparationState::Ready)
            );
            let kept = BTreeSet::from([kept_key.clone()]);
            let disks = |prefix| runtime::volume_keys(&home, prefix);
            assert_eq!(disks(SCCACHE_VOLUME_PREFIX).await.unwrap(), kept);

            // A checkout the Hub no longer keeps loses its clones' disk, and
            // then its directory, which the inventory reports.
            let work = root.path().join("work");
            for key in [&kept_key, &removed_key] {
                std::fs::create_dir_all(work.join(key).join("clones")).unwrap();
            }
            runtime::create_disks(
                &home,
                [clone_volume(&kept_key), clone_volume(&removed_key)],
                1024,
            )
            .await
            .unwrap();
            worker.retain(vec![kept_key.clone()]);
            while work.join(&removed_key).exists() {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
            assert!(work.join(&kept_key).is_dir());
            assert_eq!(disks(CLONE_VOLUME_PREFIX).await.unwrap(), kept);

            let obsolete = "previous-custom-snapshot".to_owned();
            worker
                .state
                .lock()
                .unwrap()
                .snapshots
                .insert(obsolete.clone());
            check_again();
            assert_eq!(
                worker.inventory(&api).snapshots,
                BTreeSet::from([snapshot.clone(), obsolete])
            );
            let (kind, reply) = incoming.recv().await.unwrap();
            assert_eq!(kind, "preparation");
            let declares_custom = Preparation {
                images: vec![gb_runner::ci::images::Image {
                    reference: "example/missing-member-fixture:dev".into(),
                    architecture: architecture().into(),
                    digest: "sha256:".to_owned() + &"d".repeat(64),
                }],
                ..preparation
            };
            assert!(reply.send(Json(declares_custom).into_response()).is_ok());
            let report = settled(&worker, &api).await;
            assert_eq!(
                serde_json::to_value(&report).unwrap()["preparation"],
                serde_json::json!({"state":"failed","reason":"image_missing"})
            );
            assert_eq!(report.snapshots, BTreeSet::from([snapshot]));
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
    async fn an_interrupted_run_finishes_its_accepted_write_in_the_vm_before_the_hub_acknowledges()
    {
        use super::super::{
            execution,
            relay::tests::{TestRelay, paired_relays},
        };
        use gb_environment::broker::{Broker, Handler, Invocation, Request};
        use std::sync::{Arc, Mutex};

        tokio::time::timeout(Duration::from_secs(10), async {
            let relay_stop = CancellationToken::new();
            let mut drivers = tokio::task::JoinSet::new();
            let TestRelay {
                hub,
                runner,
                mut hub_in,
                mut runner_in,
            } = paired_relays(BTreeSet::new(), &relay_stop, &mut drivers).await;
            let hub_stop = runtime::Stop::default();
            let runner_stop = runtime::Stop::default();
            let hub_commands = guest_process::Channel::new();
            let vm_commands = guest_process::Channel::new();
            let seen = Arc::new(Mutex::new(Vec::<&str>::new()));
            let started = Arc::new(tokio::sync::Notify::new());
            let release = Arc::new(tokio::sync::Notify::new());
            // The member window's write: accepted, then it runs git in the
            // command's microVM.
            let handler: Handler = {
                let (channel, started, release) =
                    (hub_commands.clone(), started.clone(), release.clone());
                Arc::new(move |_arguments, _stdin, _invocation| {
                    let (channel, started, release) =
                        (channel.clone(), started.clone(), release.clone());
                    Box::pin(async move {
                        started.notify_one();
                        release.notified().await;
                        let pushed = channel
                            .execute(guest_process::Process {
                                argv: vec!["git".into(), "push".into()],
                                cwd: "/clones/work".into(),
                                env: vec![],
                                stdin: vec![],
                                limit: 1024,
                            })
                            .await;
                        match pushed {
                            Ok(output) => gb_environment::broker::Result {
                                exit_code: output.code,
                                stdout: String::from_utf8_lossy(&output.stdout).into(),
                                stderr: String::new(),
                            },
                            Err(_) => gb_environment::broker::Result {
                                exit_code: 1,
                                stdout: String::new(),
                                stderr: "the microVM was gone".into(),
                            },
                        }
                    })
                })
            };
            let broker = Broker::native(
                Invocation {
                    chat_subject: None,
                    repair: false,
                    person_id: "aiko".into(),
                    run_id: "run".into(),
                    trace_id: "trace".into(),
                    work_kind: "ticket".into(),
                    work_identity: "ticket".into(),
                    cwd: "/clones/work".into(),
                    access: gb_wire::CommandAccess {
                        read_only: false,
                        inspects: vec![],
                    },
                },
                handler,
            )
            .closed_on(&hub_stop.interrupted);
            let grant = broker.activate().await;
            let request = |command: &str| Request {
                arguments: vec![command.into(), "--person=aiko".into()],
                stdin: String::new(),
                turn_grant: grant.clone(),
            };
            let write = tokio::spawn({
                let (broker, request) = (broker.clone(), request("publish"));
                async move { broker.execute(request).await }
            });
            started.notified().await;

            // The runner's microVM: it runs what the Hub sends until it stops.
            let vm_stopped = CancellationToken::new();
            let mut vm_jobs = vm_commands.take().await.unwrap();
            let vm = async {
                loop {
                    let job = tokio::select! {
                        job = vm_jobs.recv() => job.unwrap(),
                        () = vm_stopped.cancelled() => break,
                    };
                    assert_eq!(job.process.argv, ["git", "push"]);
                    seen.lock().unwrap().push("git push");
                    let _ = job.reply.send(Ok(guest_process::Output {
                        code: 0,
                        stdout: b"pushed".to_vec(),
                        stderr: vec![],
                    }));
                }
            };
            let (acknowledge, acknowledged) = tokio::sync::oneshot::channel();
            // The entry: asked to interrupt, it replies, and waits for the Hub.
            let entry = async {
                runner_stop.interrupted.cancelled().await;
                seen.lock().unwrap().push("interrupted");
                let reply: gb_wire::CommandReply = serde_json::from_value(serde_json::json!({
                    "failure": {"command":false,"type":"InterruptedForStop","message":"interrupted"}
                }))
                .unwrap();
                runner
                    .send_control(
                        &wire::encode(
                            Control::Finish {
                                reply: Ok(Box::new(reply)),
                            },
                            &[],
                        )
                        .unwrap(),
                    )
                    .await
                    .unwrap();
                seen.lock().unwrap().push("replied");
                release.notify_one();
                acknowledged.await.unwrap();
                vm_stopped.cancel();
            };
            let host = async {
                hub_stop.interrupted.cancel();
                // Refused from the interrupt, while the accepted write goes on.
                let later = broker.execute(request("comment"));
                let packet = execution::run_commands(
                    &hub,
                    &mut hub_in,
                    &hub_commands,
                    &hub_stop,
                    Some(&broker),
                    None,
                )
                .await
                .unwrap();
                assert!(matches!(
                    wire::decode(&packet).unwrap(),
                    (Control::Finish { reply: Ok(_) }, [])
                ));
                assert_eq!(later.await.exit_code, 2);
                hub.send_control(&wire::encode(Control::Finished, &[]).unwrap())
                    .await
                    .unwrap();
            };
            let session_dirs = BTreeMap::new();
            let bridge = serve_until_finished(
                &vm_commands,
                &runner,
                &mut runner_in,
                &runner_stop,
                "en",
                acknowledge,
                &session_dirs,
            );
            tokio::join!(vm, entry, host, bridge);
            let pushed = write.await.unwrap();
            assert_eq!((pushed.exit_code, pushed.stdout.as_str()), (0, "pushed"));
            assert_eq!(
                *seen.lock().unwrap(),
                ["interrupted", "replied", "git push"]
            );
            assert!(
                !runner_stop.cancelled.is_cancelled(),
                "the runner was never stopped"
            );
            relay_stop.cancel();
            while let Some(result) = drivers.join_next().await {
                result.unwrap();
            }
        })
        .await
        .expect("interrupted member run timed out");
    }

    #[cfg(feature = "server")]
    #[tokio::test(start_paused = true)]
    async fn an_interrupted_runner_that_returns_nothing_is_stopped_after_the_grace() {
        use super::super::{
            execution,
            relay::tests::{TestRelay, paired_relays},
        };

        let relay_stop = CancellationToken::new();
        let mut drivers = tokio::task::JoinSet::new();
        let TestRelay {
            hub,
            mut hub_in,
            mut runner_in,
            ..
        } = paired_relays(BTreeSet::new(), &relay_stop, &mut drivers).await;
        let stop = runtime::Stop::default();
        let commands = guest_process::Channel::new();
        stop.interrupted.cancel();
        let started = tokio::time::Instant::now();
        let hub_side = execution::run_commands(&hub, &mut hub_in, &commands, &stop, None, None);
        // The runner reads what the Hub asks and never answers.
        let runner_side = async {
            let mut seen = vec![];
            while seen.len() < 2 {
                let packet = runner_in.recv().await.unwrap();
                seen.push(match wire::decode(&packet).unwrap() {
                    (Control::Interrupt, []) => ("interrupt", started.elapsed()),
                    (Control::Stop, []) => ("stop", started.elapsed()),
                    _ => panic!("unexpected control"),
                });
            }
            seen
        };
        let (result, seen) = tokio::join!(hub_side, runner_side);
        let grace = runtime::INTERRUPT_GRACE + Duration::from_secs(60);
        // The deadlines are wall-clock instants, so they land within a
        // moment of the paused clock.
        let near = |at: Duration, expected: Duration| {
            at >= expected && at < expected + Duration::from_secs(1)
        };
        assert_eq!(
            seen.iter().map(|(control, _)| *control).collect::<Vec<_>>(),
            ["interrupt", "stop"]
        );
        assert!(near(seen[0].1, Duration::ZERO), "{seen:?}");
        assert!(near(seen[1].1, grace), "{seen:?}");
        // The Hub gives up as it does on a stop; the run, which no forced
        // stop cancelled, is said to be interrupted for the stop by
        // `dispatch_prepared`.
        assert!(matches!(
            result,
            Err(crate::dispatcher::DispatchFailure::Cancelled)
        ));
        // It gave up only after the stop (how long it then waits is
        // wall-clock time, which the paused clock does not follow).
        assert!(started.elapsed() >= grace);
        assert!(!stop.cancelled.is_cancelled());
        relay_stop.cancel();
        while let Some(result) = drivers.join_next().await {
            result.unwrap();
        }
    }

    #[cfg(feature = "server")]
    #[tokio::test]
    async fn a_forced_stop_takes_the_result_without_waiting_for_an_accepted_write() {
        use super::super::{
            execution,
            relay::tests::{TestRelay, paired_relays},
        };
        use gb_environment::broker::{Broker, Handler, Invocation, Request};
        use std::sync::Arc;

        tokio::time::timeout(Duration::from_secs(10), async {
            let relay_stop = CancellationToken::new();
            let mut drivers = tokio::task::JoinSet::new();
            let TestRelay {
                hub,
                runner,
                mut hub_in,
                ..
            } = paired_relays(BTreeSet::new(), &relay_stop, &mut drivers).await;
            let started = Arc::new(tokio::sync::Notify::new());
            // A write that never finishes on its own.
            let handler: Handler = {
                let started = started.clone();
                Arc::new(move |_arguments, _stdin, _invocation| {
                    let started = started.clone();
                    Box::pin(async move {
                        started.notify_one();
                        std::future::pending().await
                    })
                })
            };
            let broker = Broker::native(
                Invocation {
                    chat_subject: None,
                    repair: false,
                    person_id: "aiko".into(),
                    run_id: "run".into(),
                    trace_id: "trace".into(),
                    work_kind: "ticket".into(),
                    work_identity: "ticket".into(),
                    cwd: "/clones/work".into(),
                    access: gb_wire::CommandAccess {
                        read_only: false,
                        inspects: vec![],
                    },
                },
                handler,
            );
            let grant = broker.activate().await;
            let _write = tokio::spawn({
                let broker = broker.clone();
                async move {
                    broker
                        .execute(Request {
                            arguments: vec!["publish".into(), "--person=aiko".into()],
                            stdin: String::new(),
                            turn_grant: grant,
                        })
                        .await
                }
            });
            started.notified().await;
            let stop = runtime::Stop::default();
            let commands = guest_process::Channel::new();
            let hub_side =
                execution::run_commands(&hub, &mut hub_in, &commands, &stop, Some(&broker), None);
            let runner_side = async {
                runner
                    .send_control(
                        &wire::encode(
                            Control::Finish {
                                reply: Err(RemoteFailure::Runtime("fixture".into())),
                            },
                            &[],
                        )
                        .unwrap(),
                    )
                    .await
                    .unwrap();
                tokio::task::yield_now().await;
                stop.cancelled.cancel();
            };
            let (packet, ()) = tokio::join!(hub_side, runner_side);
            assert!(matches!(
                wire::decode(&packet.unwrap()).unwrap(),
                (Control::Finish { reply: Err(_) }, [])
            ));
            relay_stop.cancel();
            while let Some(result) = drivers.join_next().await {
                result.unwrap();
            }
        })
        .await
        .expect("a forced stop must not wait for the write");
    }

    #[cfg(feature = "server")]
    #[tokio::test]
    async fn stopping_or_timing_out_returns_session_files_before_acknowledging_and_cleaning_up() {
        use super::super::{
            execution::{self, Output, RestoredFiles},
            lease::Lease,
            relay::tests::{TestRelay, paired_relays},
        };
        use gb_environment::{Failure, Sentence};

        for cancelled in [true, false] {
            tokio::time::timeout(Duration::from_secs(5), async {
                let stop = CancellationToken::new();
                let hub_cancel = CancellationToken::new();
                let runner_cancel = stop.child_token();
                let runner_stop = runtime::Stop {
                    cancelled: runner_cancel.clone(),
                    interrupted: CancellationToken::new(),
                };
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
                        execution::run_commands(
                            &hub,
                            &mut hub_in,
                            &hub_commands,
                            &runtime::Stop {
                                cancelled: hub_cancel.clone(),
                                interrupted: CancellationToken::new(),
                            },
                            None,
                            None,
                        )
                        .await
                        .unwrap();
                    assert!(
                        directory.is_dir(),
                        "runner cleaned up before Hub acknowledged"
                    );
                    let lease = Lease::new("run".into(), "runner".into(), "slot".into(), "recipe".into());
                    let outputs = [(7, "session"), (8, "state")]
                        .into_iter()
                        .map(|(index, name)| Output {
                            index,
                            path: hub_root.path().join(name),
                            baseline: None,
                            session: None,
                        })
                        .collect();
                    let reply = lease.accept_result(&packet, outputs, &mut RestoredFiles::default(), &hub).await.unwrap();
                    if cancelled {
                        assert!(reply.is_err());
                    } else {
                        assert!(matches!(reply, Ok(reply) if reply.failure.is_some()));
                    }
                };
                let session_dirs = BTreeMap::new();
                let bridge = serve_until_finished(
                    &worker_commands,
                    &runner,
                    &mut runner_in,
                    &runner_stop,
                    "en",
                    ack,
                    &session_dirs,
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
