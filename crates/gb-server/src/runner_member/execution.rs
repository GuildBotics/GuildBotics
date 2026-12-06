//! Prepare the Hub's existing command windows and bridge only their ports.
use std::{
    collections::BTreeMap,
    path::{Path, PathBuf},
    sync::Arc,
    time::Instant,
};

use axum::extract::ws::Message;
use cap_fs_ext::DirExt;
use gb_environment::{Command, Failure, Sentence, guest_process};
use sha2::{Digest, Sha256};
use tokio::sync::{mpsc, oneshot};
use tokio_util::sync::CancellationToken;

use crate::{
    dispatcher::{DispatchFailure, Dispatcher},
    host_window::HostError,
};

use super::{
    lease::Lease,
    relay::{self, Relay},
    transfer,
    wire::{self, Control, MemberReply, Plan, Source},
};

impl Lease {
    pub async fn execute(
        &self,
        dispatcher: &Dispatcher,
        command: &Command,
        device: &gb_environment::device::Device,
        key: String,
        cancelled: &CancellationToken,
    ) -> Result<gb_wire::CommandReply, DispatchFailure> {
        let socket = self.socket().await.ok_or(DispatchFailure::Interrupted)?;
        let (checkpoints, requests) = mpsc::channel(1);
        let services = crate::host_window::prepare_command(
            &dispatcher.host,
            &dispatcher.workspace,
            command,
            device,
            dispatcher.keychain.clone(),
            dispatcher.member.as_deref(),
            Some(checkpoints),
            #[cfg(test)]
            None,
        )
        .await
        .map_err(|error| DispatchFailure::Environment(Failure::Command(Sentence::Text(error))))?;
        services
            .session
            .guest_process
            .set_location(self.runner().to_owned(), self.slot().to_owned());
        let result = self
            .bridge(
                socket,
                dispatcher,
                command,
                services.session.ports.clone(),
                &services.session,
                device,
                key,
                cancelled,
                requests,
            )
            .await;
        services.settle().await;
        result
    }

    #[allow(clippy::too_many_arguments)]
    async fn bridge(
        &self,
        socket: axum::extract::ws::WebSocket,
        dispatcher: &Dispatcher,
        command: &Command,
        ports: Vec<u16>,
        session: &gb_environment::Session,
        device: &gb_environment::device::Device,
        key: String,
        cancelled: &CancellationToken,
        requests: mpsc::Receiver<Checkpoint>,
    ) -> Result<gb_wire::CommandReply, DispatchFailure> {
        let launch = gb_environment::launch(
            &dispatcher.host,
            &dispatcher.workspace,
            command,
            gb_environment::language::ui_language().await,
            session,
        )
        .map_err(DispatchFailure::Environment)?;
        let staged = tempfile::tempdir().map_err(io)?;
        let (mounts, outputs) =
            stage(&launch, session, dispatcher, command, staged.path()).map_err(io)?;
        let network = launch.network;
        let env = launch.shape.env;
        let plan = Plan {
            key,
            build_cache: wire::build_cache_key(&dispatcher.workspace, &command.person_id),
            snapshot: self.snapshot().into(),
            memory_mib: device.resources.memory_mib,
            cpus: device.resources.cpus,
            mounts,
            connection_ports: ports.clone(),
            domains: network.domains,
            unrestricted: network.unrestricted,
            local_network: network.local_network,
            nameservers: network.nameservers,
            cwd: launch.shape.cwd,
            env,
            request: launch.shape.request,
        };
        let files = transfer::pack(staged.path()).map_err(io)?;
        let offer = wire::encode(Control::Start(Box::new(plan)), &files).map_err(io)?;
        let stop = CancellationToken::new();
        let _stop_on_drop = stop.clone().drop_guard();
        let (relay, outgoing) = Relay::new(ports.into_iter().collect(), stop.clone());
        let (control, mut incoming) = mpsc::channel(2);
        let driving = relay::connect(
            socket,
            relay.clone(),
            outgoing,
            control,
            |msg| match msg {
                Message::Binary(bytes) => Some(bytes.to_vec()),
                _ => None,
            },
            |bytes| Message::Binary(bytes.into()),
        );
        let run = async {
            let mut restored = RestoredFiles::default();
            relay
                .send_control(&offer)
                .await
                .map_err(|_| DispatchFailure::Interrupted)?;
            let packet = run_commands(
                &relay,
                &mut incoming,
                &session.guest_process,
                &gb_environment::runtime::Stop {
                    cancelled: cancelled.clone(),
                    interrupted: command.interrupted.clone(),
                },
                session.broker.as_ref(),
                Some(Captures {
                    lease: self,
                    outputs: &outputs,
                    restored: &mut restored,
                    requests,
                }),
            )
            .await?;
            let reply = self
                .accept_result(&packet, outputs, &mut restored, &relay)
                .await?;
            if cancelled.is_cancelled() {
                return Err(DispatchFailure::Cancelled);
            }
            reply
                .map(|reply| *reply)
                .map_err(|failure| DispatchFailure::Environment(failure.into()))
        };
        tokio::select! {
            biased;
            () = self.expired() => Err(DispatchFailure::Interrupted),
            result = run => result,
            () = driving => Err(DispatchFailure::Interrupted),
        }
    }

    pub(super) async fn accept_result(
        &self,
        packet: &[u8],
        outputs: Vec<Output>,
        restored: &mut RestoredFiles,
        relay: &Relay,
    ) -> Result<MemberReply, DispatchFailure> {
        let (reply, archive) = self.finish(packet)?;
        if !archive.is_empty() {
            let received = tempfile::tempdir().map_err(io)?;
            transfer::unpack(archive, received.path(), 256 << 20).map_err(io)?;
            for output in outputs {
                let file = received.path().join(output.index.to_string());
                if file.exists() {
                    restored
                        .restore(&file, &output.path, output.baseline.as_deref())
                        .map_err(io)?;
                }
            }
        }
        relay
            .send_control(&wire::encode(Control::Finished, &[]).map_err(io)?)
            .await
            .map_err(|_| DispatchFailure::Interrupted)?;
        Ok(reply)
    }

    fn finish<'a>(&self, packet: &'a [u8]) -> Result<(MemberReply, &'a [u8]), DispatchFailure> {
        let claim = self.claim();
        if !self.admitted(self.runner(), &claim.lease) {
            return Err(DispatchFailure::Interrupted);
        }
        let (Control::Finish { reply }, archive) = wire::decode(packet).map_err(io)? else {
            return Err(io("unexpected member result"));
        };
        if archive.is_empty() && reply.is_ok() {
            return Err(io("missing member run archive"));
        }
        Ok((reply, archive))
    }
}

pub(crate) struct Checkpoint {
    pub tool: String,
    pub id: String,
    pub persist: Box<dyn FnOnce() -> Result<serde_json::Value, HostError> + Send>,
    pub reply: oneshot::Sender<Result<serde_json::Value, HostError>>,
}

pub(super) struct Captures<'a> {
    lease: &'a Lease,
    outputs: &'a [Output],
    restored: &'a mut RestoredFiles,
    requests: mpsc::Receiver<Checkpoint>,
}

impl<'a> Captures<'a> {
    async fn next(&mut self) -> Option<Checkpoint> {
        self.requests.recv().await
    }

    fn output(&self, tool: &str) -> Option<(&'a Output, &'a [String])> {
        self.outputs.iter().find_map(|output| {
            let (name, patterns) = output.session.as_ref()?;
            (name == tool).then_some((output, patterns.as_slice()))
        })
    }

    fn store(&mut self, output: &Output, archive: &[u8]) -> Result<(), HostError> {
        let claim = self.lease.claim();
        let mut restore_session = || -> std::io::Result<()> {
            let received = tempfile::tempdir()?;
            transfer::unpack(archive, received.path(), 256 << 20)?;
            if !self.lease.admitted(self.lease.runner(), &claim.lease) {
                return Err(std::io::Error::other("member assignment expired"));
            }
            self.restored
                .restore(received.path(), &output.path, output.baseline.as_deref())
        };
        restore_session().map_err(|error| {
            tracing::warn!("cannot store member session: {error}");
            HostError::refused("The runner session could not be saved.")
        })?;
        if !self.lease.admitted(self.lease.runner(), &claim.lease) {
            return Err(HostError::refused("The member assignment expired."));
        }
        Ok(())
    }
}

enum Pending<'a> {
    Process(guest_process::Job),
    Session(&'a Output, Checkpoint),
}

/// Relays the run's member processes and session captures to the runner
/// until it returns the run's result (`Finish`), and on until `broker` has
/// settled the writes it accepted: the runner's microVM runs their
/// processes until the Hub acknowledges the result.
pub(super) async fn run_commands(
    relay: &Arc<Relay>,
    incoming: &mut mpsc::Receiver<Vec<u8>>,
    jobs: &guest_process::Channel,
    stop: &gb_environment::runtime::Stop,
    broker: Option<&gb_environment::broker::Broker>,
    mut captures: Option<Captures<'_>>,
) -> Result<Vec<u8>, DispatchFailure> {
    let mut jobs = jobs.take().await.map_err(DispatchFailure::Environment)?;
    let mut pending = None;
    let mut stopping = None;
    // When an interrupted runner, which kills its entry after the grace,
    // must have returned the result before it is stopped.
    let mut interrupting = None;
    let mut finished = None;
    let settled = async {
        if let Some(broker) = broker {
            broker.settle().await;
        }
    };
    tokio::pin!(settled);
    loop {
        tokio::select! {
            () = stop.cancelled.cancelled(), if stopping.is_none() => {
                // A cancelled run waits for no write: its result is taken as
                // it came.
                if let Some(packet) = finished.take() {
                    return Ok(packet);
                }
                relay.send_control(&wire::encode(Control::Stop, &[]).map_err(io)?)
                    .await.map_err(|_| DispatchFailure::Interrupted)?;
                stopping = Some(Instant::now() + std::time::Duration::from_secs(60));
            }
            () = stop.interrupted.cancelled(),
                if interrupting.is_none() && stopping.is_none() && finished.is_none() =>
            {
                relay.send_control(&wire::encode(Control::Interrupt, &[]).map_err(io)?)
                    .await.map_err(|_| DispatchFailure::Interrupted)?;
                interrupting = Some(
                    Instant::now() + gb_environment::runtime::INTERRUPT_GRACE
                        + std::time::Duration::from_secs(60),
                );
            }
            () = wait_until(interrupting),
                if interrupting.is_some() && stopping.is_none() && finished.is_none() =>
            {
                relay.send_control(&wire::encode(Control::Stop, &[]).map_err(io)?)
                    .await.map_err(|_| DispatchFailure::Interrupted)?;
                stopping = Some(Instant::now() + std::time::Duration::from_secs(60));
            }
            () = &mut settled, if finished.is_some() => {
                return Ok(finished.take().expect("finished result"));
            }
            Some(job) = jobs.recv(), if pending.is_none() && stopping.is_none() => {
                let process = &job.process;
                let timeout_ms = job.deadline.saturating_duration_since(Instant::now()).as_millis() as u64;
                let command = Control::Run { argv: process.argv.clone(), cwd: process.cwd.clone(),
                    environment: process.env.clone(), limit: process.limit, timeout_ms };
                relay.send_control(&wire::encode(command, &process.stdin).map_err(io)?)
                    .await.map_err(|_| DispatchFailure::Interrupted)?;
                pending = Some(Pending::Process(job));
            }
            Some(request) = async { captures.as_mut()?.next().await },
                if pending.is_none() && stopping.is_none() && finished.is_none() =>
            {
                let Some((output, patterns)) = captures.as_ref().and_then(|capture| capture.output(&request.tool)) else {
                    let _ = request.reply.send(Err(HostError::refused("The runner has no session mount for this tool.")));
                    continue;
                };
                let control = Control::CaptureSession {
                    index: output.index, id: request.id.clone(), patterns: patterns.to_vec(),
                };
                relay.send_control(&wire::encode(control, &[]).map_err(io)?)
                    .await.map_err(|_| DispatchFailure::Interrupted)?;
                pending = Some(Pending::Session(output, request));
            }
            packet = incoming.recv() => {
                let packet = packet.ok_or(DispatchFailure::Interrupted)?;
                match wire::decode(&packet).map_err(io)? {
                    (Control::Finish { .. }, _) if finished.is_none() => finished = Some(packet),
                    (Control::SessionCaptured, archive) => {
                        let Some(Pending::Session(output, request)) = pending.take() else {
                            return Err(io("unsolicited session capture"));
                        };
                        let captures = captures.as_mut().expect("session capture enabled");
                        let result = if archive.is_empty() {
                            Ok(serde_json::Value::Null)
                        } else {
                            captures.store(output, archive).and_then(|()| (request.persist)())
                        };
                        let _ = request.reply.send(result);
                    }
                    (reply, payload) => {
                        let Some(Pending::Process(job)) = pending.take() else {
                            return Err(io("unsolicited member process result"));
                        };
                        let result = match reply {
                            Control::Output { code, stdout_len } if payload.len() <= job.process.limit.saturating_mul(2) => {
                                let (stdout, stderr) = payload.split_at_checked(stdout_len)
                                    .ok_or_else(|| io("invalid member process output"))?;
                                Ok(guest_process::Output { code, stdout: stdout.to_vec(), stderr: stderr.to_vec() })
                            }
                            Control::Error(failure) if payload.is_empty() => Err(failure.into()),
                            _ => return Err(io("invalid member process result")),
                        };
                        let _ = job.reply.send(result);
                    }
                }
            }
            () = wait_until(stopping), if stopping.is_some() => {
                return Err(DispatchFailure::Cancelled);
            }
        }
    }
}

async fn wait_until(at: Option<Instant>) {
    if let Some(at) = at {
        tokio::time::sleep_until(at.into()).await;
    }
}

pub(super) struct Output {
    pub index: usize,
    pub path: PathBuf,
    pub baseline: Option<PathBuf>,
    pub(super) session: Option<(String, Vec<String>)>,
}

fn stage(
    launch: &gb_environment::Launch,
    session: &gb_environment::Session,
    dispatcher: &Dispatcher,
    command: &Command,
    root: &Path,
) -> anyhow::Result<(Vec<wire::Mount>, Vec<Output>)> {
    let shape = &launch.shape;
    let clone_root = dispatcher
        .workspace
        .join(".guildbotics/local/clones")
        .join(&command.person_id);
    let cache = gb_environment::contract::sccache_dir(&dispatcher.workspace, &command.person_id);
    let clone_root =
        gb_environment::guest_path(&clone_root).map_err(|e| anyhow::anyhow!("{e:?}"))?;
    let cache = gb_environment::guest_path(&cache).map_err(|e| anyhow::anyhow!("{e:?}"))?;
    let catalog = tool_catalog(&dispatcher.host.package)?;
    let mut mounts = Vec::new();
    let mut outputs = Vec::new();
    let mut next_output = shape.mounts.len();
    for (index, mount) in shape.mounts.iter().enumerate() {
        // The runner keeps the clones and the build cache on its own disks.
        let source = || {
            mount
                .host
                .as_ref()
                .ok_or_else(|| anyhow::anyhow!("member mount has no source"))
        };
        let stage = root.join(index.to_string());
        let mut generated = Vec::new();
        let class = if mount.guest == gb_environment::CODE_ROOT {
            Source::Code
        } else if mount.guest == clone_root {
            Source::Checkout
        } else if mount.guest == cache {
            Source::BuildCache
        } else if mount.guest == shape.cwd {
            outputs.push(Output {
                index,
                path: source()?.clone(),
                baseline: None,
                session: None,
            });
            Source::Artifacts
        } else if mount.readonly && launch.shareable_readonly.contains(&mount.guest) {
            transfer::copy(source()?, &stage)?;
            Source::ReadOnly
        } else if let Some((tool, directory, patterns)) = persisted(&catalog, &mount.guest) {
            outputs.push(Output {
                index,
                path: source()?.clone(),
                baseline: Some(stage.clone()),
                session: directory.then(|| (tool.to_owned(), patterns.clone())),
            });
            if directory {
                let id = crate::host_window::provider_session_id(
                    &dispatcher.workspace,
                    &command.person_id,
                    tool,
                    &command.work_kind,
                    &command.work_identity,
                )?;
                std::fs::create_dir(&stage)?;
                if let Some(id) = id {
                    transfer::copy_session(source()?, &stage, &patterns, &id)?;
                }
                Source::SessionDir
            } else {
                transfer::copy(source()?, &stage)?;
                Source::SessionFile
            }
        } else if session
            .mounts
            .iter()
            .any(|permitted| permitted.guest == mount.guest)
            && let Some(tool) = catalog.iter().find(|tool| {
                tool["provision"]["state_root"]
                    .as_str()
                    .is_some_and(|name| {
                        mount.guest == format!("{}/{name}", gb_environment::GUEST_HOME)
                    })
            })
        {
            transfer::copy(source()?, &stage)?;
            let provision = &tool["provision"];
            let state = provision["state_root"].as_str().expect("matched tool root");
            let name = tool["name"]
                .as_str()
                .ok_or_else(|| anyhow::anyhow!("invalid tool catalog"))?;
            for leaf in provision["persisted"]
                .as_array()
                .into_iter()
                .flatten()
                .filter_map(serde_json::Value::as_str)
            {
                if !leaf.contains(['/', '\\'])
                    && !session
                        .mounts
                        .iter()
                        .any(|m| m.guest == format!("{}/{leaf}", mount.guest))
                {
                    let index = next_output;
                    next_output += 1;
                    generated.push((leaf.to_owned(), index));
                    outputs.push(Output {
                        index,
                        path: dispatcher
                            .host
                            .data
                            .join("agent_environment")
                            .join(name)
                            .join(state)
                            .join(leaf),
                        baseline: Some(root.join(index.to_string())),
                        session: None,
                    });
                }
            }
            Source::StandIn
        } else {
            anyhow::bail!("unexpected Hub mount for a member run");
        };
        mounts.push(wire::Mount {
            at: mount.guest.clone(),
            source: class,
            quota_mib: mount.quota_mib,
            generated,
        });
    }
    Ok((mounts, outputs))
}

fn tool_catalog(package: &Path) -> anyhow::Result<Vec<serde_json::Value>> {
    Ok(serde_json::from_slice(&std::fs::read(
        package.join("templates/environment/cli_provision.json"),
    )?)?)
}

fn persisted<'a>(
    catalog: &'a [serde_json::Value],
    guest: &str,
) -> Option<(&'a str, bool, Vec<String>)> {
    for item in catalog {
        let provision = &item["provision"];
        let state = provision["state_root"].as_str()?;
        for entry in provision["persisted"]
            .as_array()?
            .iter()
            .filter_map(serde_json::Value::as_str)
        {
            if guest
                == format!(
                    "{}/{}/{}",
                    gb_environment::GUEST_HOME,
                    state,
                    entry.trim_end_matches('/')
                )
            {
                return Some((
                    item["name"].as_str()?,
                    entry.ends_with('/'),
                    provision["session_paths"]
                        .as_array()?
                        .iter()
                        .filter_map(serde_json::Value::as_str)
                        .map(str::to_owned)
                        .collect(),
                ));
            }
        }
    }
    None
}

/// Changes accepted in this run supersede the immutable staged baseline.
#[derive(Default)]
pub(super) struct RestoredFiles(BTreeMap<PathBuf, [u8; 32]>);

impl RestoredFiles {
    fn expected(&self, baseline: &Path) -> std::io::Result<Option<[u8; 32]>> {
        if let Some(digest) = self.0.get(baseline) {
            return Ok(Some(*digest));
        }
        match std::fs::File::open(baseline) {
            Ok(mut file) => file_digest(&mut file).map(Some),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
            Err(error) => Err(error),
        }
    }

    fn restore(
        &mut self,
        source: &Path,
        target: &Path,
        baseline: Option<&Path>,
    ) -> std::io::Result<()> {
        use std::io::Error;
        let parent = target
            .parent()
            .ok_or_else(|| Error::other("missing state directory"))?;
        let name = target
            .file_name()
            .ok_or_else(|| Error::other("missing state file"))?;
        let directory = gb_base::host_path::open_directory(parent, true).map_err(Error::other)?;
        self.restore_entry(source, &directory, Path::new(name), baseline)
    }

    fn restore_entry(
        &mut self,
        source: &Path,
        directory: &cap_std::fs::Dir,
        name: &Path,
        baseline: Option<&Path>,
    ) -> std::io::Result<()> {
        use std::io::{self, ErrorKind, Seek};
        if source.is_dir() {
            match directory.create_dir(name) {
                Ok(()) => {}
                Err(error) if error.kind() == ErrorKind::AlreadyExists => {}
                Err(error) => return Err(error),
            }
            let child = directory.open_dir_nofollow(name)?;
            for entry in std::fs::read_dir(source)? {
                let entry = entry?;
                let name = entry.file_name();
                let original = baseline.map(|path| path.join(&name));
                self.restore_entry(&entry.path(), &child, Path::new(&name), original.as_deref())?;
            }
        } else if source.is_file() {
            let mut source = std::fs::File::open(source)?;
            let accepted = if let Some(baseline) = baseline {
                let digest = file_digest(&mut source)?;
                match transfer::open_regular(directory, name) {
                    Ok(mut file) => {
                        let current = file_digest(&mut file)?;
                        if current == digest || self.expected(baseline)? != Some(current) {
                            return Ok(());
                        }
                    }
                    Err(error) if error.kind() == ErrorKind::NotFound => {}
                    Err(error) => return Err(error),
                }
                source.rewind()?;
                Some((baseline, digest))
            } else {
                None
            };
            let temp_name = format!(".member-{}", uuid::Uuid::new_v4().simple());
            let mut options = cap_std::fs::OpenOptions::new();
            options.write(true).create_new(true);
            #[cfg(unix)]
            {
                use cap_std::fs::OpenOptionsExt;
                options.mode(0o600);
            }
            let mut temp_file = directory.open_with(&temp_name, &options)?;
            let result = (|| {
                io::copy(&mut source, &mut temp_file)?;
                temp_file.sync_all()?;
                Ok(())
            })();
            drop(temp_file);
            let result = result.and_then(|()| directory.rename(&temp_name, directory, name));
            if result.is_err() {
                let _ = directory.remove_file(&temp_name);
            }
            result?;
            if let Some((baseline, digest)) = accepted {
                self.0.insert(baseline.to_owned(), digest);
            }
        }
        Ok(())
    }
}

fn file_digest(file: &mut std::fs::File) -> std::io::Result<[u8; 32]> {
    use std::io::{ErrorKind, Read};
    let mut digest = Sha256::new();
    let mut buffer = [0; 8192];
    loop {
        match file.read(&mut buffer) {
            Ok(0) => return Ok(digest.finalize().into()),
            Ok(count) => digest.update(&buffer[..count]),
            Err(error) if error.kind() == ErrorKind::Interrupted => {}
            Err(error) => return Err(error),
        }
    }
}

fn io(error: impl std::fmt::Display) -> DispatchFailure {
    tracing::warn!("member runner transfer failed: {error}");
    DispatchFailure::Environment(Failure::Runtime(Sentence::key(
        "cli.server.member_runner_transfer_failed",
    )))
}

#[cfg(test)]
mod tests {
    use super::*;
    use gb_environment::{Host, Mount, Session};
    use serde_json::json;

    async fn staging_command(root: &Path) -> (Dispatcher, Command) {
        let native = crate::member::native::tests::fixture(root);
        let dispatcher = Dispatcher {
            keychain: native.keychain.clone(),
            driver: Arc::new(crate::dispatcher::MicroVm),
            host: Arc::new(Host {
                data: native.data.clone(),
                home: root.join("home"),
                package: native.package.clone(),
                identity_root: native.identity_root.clone(),
            }),
            workspace: native.workspace.clone(),
            member: None,
            remote: None,
        };
        let run = "1".repeat(32);
        let cwd = gb_environment::run_files::directory(&native.data, &run).unwrap();
        for path in [&cwd, &dispatcher.host.home] {
            std::fs::create_dir_all(path).unwrap();
        }
        let command = Command {
            files: None,
            client_copy: false,
            remote_copy: false,
            upload: None,
            returned: Default::default(),
            config: Arc::new(
                gb_environment::Configuration::copied(&dispatcher.host, &native.workspace)
                    .await
                    .unwrap(),
            ),
            wants_result: false,
            invocation: None,
            person_id: "aiko".into(),
            run_id: run,
            trace_id: "fixture".into(),
            work_kind: "ticket".into(),
            work_identity: "fixture".into(),
            path: native
                .package
                .join("templates/commands/repository/pr_checks.py"),
            name: "repository/pr_checks".into(),
            access: gb_wire::CommandAccess {
                read_only: false,
                inspects: vec![gb_wire::InspectsItem::Diagnostics],
            },
            args: vec![],
            cwd,
            pipe: String::new(),
            interrupted: Default::default(),
        };
        (dispatcher, command)
    }

    fn staging_session(mounts: Vec<Mount>) -> Session {
        Session {
            guest_process: Default::default(),
            broker: None,
            window_url: "http://host.microsandbox.internal:12345".into(),
            window_token: "fixture-window-grant".into(),
            resolved: json!({"fixture":"resolved"}),
            mounts,
            env: vec![],
            ports: vec![12345],
        }
    }

    #[tokio::test]
    async fn staging_preserves_guest_mounts_and_copies_only_the_allowed_inputs() {
        let root = tempfile::tempdir().unwrap();
        let (dispatcher, command) = staging_command(root.path()).await;
        let clone_root = dispatcher.workspace.join(".guildbotics/local/clones/aiko");
        let diagnostics = dispatcher.workspace.join(".guildbotics/local/run");
        let stand_in = root.path().join("stand-in");
        let private = dispatcher.host.data.join("private");
        for path in [&clone_root, &diagnostics, &stand_in, &private] {
            std::fs::create_dir_all(path).unwrap();
        }
        std::fs::write(clone_root.join("local-only"), "fixture-host-checkout").unwrap();
        std::fs::write(diagnostics.join("state"), "fixture-diagnostic").unwrap();
        let identity_config = dispatcher.host.identity_root.join(".guildbotics/config");
        let excluded = [
            "fixture-hub-only-credential",
            "fixture-identity-index",
            "fixture-host-checkout",
        ];
        std::fs::write(private.join("credential"), excluded[0]).unwrap();
        std::fs::write(identity_config.join("secrets.fixture"), excluded[1]).unwrap();
        std::fs::write(stand_in.join("ready"), "fixture-stand-in").unwrap();
        let session = staging_session(vec![Mount {
            guest: format!("{}/.codex", gb_environment::GUEST_HOME),
            host: Some(stand_in),
            readonly: false,
            quota_mib: None,
            volume: None,
        }]);
        let slot = "f".repeat(64);
        session
            .guest_process
            .set_location("fixture-runner".into(), slot.clone());
        let mut launch = gb_environment::launch(
            &dispatcher.host,
            &dispatcher.workspace,
            &command,
            None,
            &session,
        )
        .unwrap();
        // A placed checkout's clones are on the disk of its slot; the build
        // cache stays the member's own.
        let cache = gb_environment::contract::sccache_dir(&dispatcher.workspace, "aiko");
        let volumes = launch
            .shape
            .mounts
            .iter()
            .filter_map(|m| m.volume.clone())
            .collect::<std::collections::BTreeSet<_>>();
        assert_eq!(
            volumes,
            [
                gb_environment::contract::clone_volume(&slot),
                gb_environment::contract::sccache_volume(&gb_environment::contract::volume_key(
                    &cache
                )),
            ]
            .into()
        );
        let staged = tempfile::tempdir().unwrap();
        let (mounts, _) = stage(&launch, &session, &dispatcher, &command, staged.path()).unwrap();
        let readonly = mounts
            .iter()
            .filter(|m| matches!(m.source, Source::ReadOnly))
            .map(|m| m.at.clone())
            .collect::<std::collections::BTreeSet<_>>();
        assert_eq!(
            readonly,
            [
                gb_environment::guest_path(&dispatcher.workspace.join(".guildbotics/config"))
                    .unwrap(),
                gb_environment::guest_path(&identity_config.join("team/members")).unwrap(),
                gb_environment::guest_path(&diagnostics).unwrap(),
                "/run/guildbotics/resolved".into(),
            ]
            .into()
        );
        // The runner puts the clones and the build cache on disks of its own.
        let disks = mounts
            .iter()
            .filter(|m| matches!(m.source, Source::Checkout | Source::BuildCache))
            .map(|m| (m.at.clone(), m.quota_mib))
            .collect::<Vec<_>>();
        assert_eq!(
            disks,
            [
                (
                    gb_environment::guest_path(&clone_root).unwrap(),
                    Some(gb_environment::contract::CLONE_VOLUME_MIB)
                ),
                (
                    gb_environment::guest_path(&cache).unwrap(),
                    Some(gb_environment::contract::SCCACHE_QUOTA_MIB)
                ),
            ]
        );
        assert_eq!(mounts.len(), launch.shape.mounts.len());
        for (index, (sent, guest)) in mounts.iter().zip(&launch.shape.mounts).enumerate() {
            assert_eq!(sent.at, guest.guest);
            assert_eq!(sent.quota_mib, guest.quota_mib);
            let copied = staged.path().join(index.to_string());
            if matches!(sent.source, Source::ReadOnly | Source::StandIn) {
                assert!(copied.exists());
            } else {
                assert!(!copied.exists());
            }
        }
        let index_of = |guest: &str| {
            mounts
                .iter()
                .position(|item| item.at == guest)
                .unwrap()
                .to_string()
        };
        assert_eq!(
            std::fs::read_to_string(
                staged
                    .path()
                    .join(index_of("/run/guildbotics/resolved"))
                    .join("resolved.json")
            )
            .unwrap(),
            r#"{"fixture":"resolved"}"#
        );
        assert_eq!(
            std::fs::read_to_string(
                staged
                    .path()
                    .join(index_of(&gb_environment::guest_path(&diagnostics).unwrap()))
                    .join("state")
            )
            .unwrap(),
            "fixture-diagnostic"
        );
        assert_eq!(
            std::fs::read_to_string(
                staged
                    .path()
                    .join(index_of(&session.mounts[0].guest))
                    .join("ready")
            )
            .unwrap(),
            "fixture-stand-in"
        );
        let sent = transfer::pack(staged.path()).unwrap();
        let mut archive = tar::Archive::new(flate2::read::GzDecoder::new(sent.as_slice()));
        for item in archive.entries().unwrap() {
            let mut item = item.unwrap();
            let mut bytes = Vec::new();
            std::io::Read::read_to_end(&mut item, &mut bytes).unwrap();
            for marker in excluded {
                assert!(
                    !bytes
                        .windows(marker.len())
                        .any(|part| part == marker.as_bytes())
                );
            }
        }
        assert!(
            !launch
                .shape
                .env
                .iter()
                .any(|(_, value)| { excluded.iter().any(|marker| value.contains(marker)) })
        );

        launch.shape.mounts.push(Mount {
            guest: "/unauthorized-fixture".into(),
            host: Some(private),
            readonly: true,
            quota_mib: None,
            volume: None,
        });
        let staged = tempfile::tempdir().unwrap();
        let error = stage(&launch, &session, &dispatcher, &command, staged.path())
            .err()
            .unwrap();
        assert_eq!(error.to_string(), "unexpected Hub mount for a member run");
        assert!(!staged.path().join(mounts.len().to_string()).exists());
    }

    #[tokio::test]
    async fn staging_resumes_sessions_saved_at_completion() {
        check_session_restaging(false).await;
    }

    #[tokio::test]
    async fn staging_resumes_checkpointed_sessions_after_runner_disconnect() {
        check_session_restaging(true).await;
    }

    async fn check_session_restaging(disconnect: bool) {
        let root = tempfile::tempdir().unwrap();
        let (dispatcher, command) = staging_command(root.path()).await;
        let catalog = tool_catalog(&dispatcher.host.package).unwrap();
        assert!(!catalog.is_empty());
        for item in &catalog {
            let tool = item["name"].as_str().unwrap();
            let provision = &item["provision"];
            let state = provision["state_root"].as_str().unwrap();
            let leaf = provision["persisted"]
                .as_array()
                .unwrap()
                .iter()
                .filter_map(serde_json::Value::as_str)
                .find_map(|path| path.strip_suffix('/'))
                .unwrap();
            let source = root.path().join(tool).join(leaf);
            let session_id = format!("previous-{tool}");
            let files_for = |id| {
                provision["session_paths"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .map(|pattern| {
                        let name = pattern
                            .as_str()
                            .unwrap()
                            .replace("{id}", id)
                            .replace('*', "fixture");
                        let path = Path::new("nested").join(&name);
                        if name.ends_with('/') {
                            path.join("history.jsonl")
                        } else {
                            path
                        }
                    })
                    .collect::<Vec<_>>()
            };
            let previous = files_for(&session_id);
            let unrelated = files_for("other-work");
            assert!(!previous.is_empty(), "{tool}");
            for relative in &unrelated {
                write_session_fixture(&source, relative, tool);
            }
            let guest = format!("{}/{state}/{leaf}", gb_environment::GUEST_HOME);
            let session = staging_session(vec![Mount {
                guest: guest.clone(),
                host: Some(source.clone()),
                readonly: false,
                quota_mib: None,
                volume: None,
            }]);
            let launch = gb_environment::launch(
                &dispatcher.host,
                &dispatcher.workspace,
                &command,
                None,
                &session,
            )
            .unwrap();
            let stage_session = |directory: &Path| {
                let (mounts, outputs) =
                    stage(&launch, &session, &dispatcher, &command, directory).unwrap();
                let index = mounts.iter().position(|mount| mount.at == guest).unwrap();
                assert!(matches!(mounts[index].source, Source::SessionDir), "{tool}");
                (directory.join(index.to_string()), outputs)
            };
            let fresh = tempfile::tempdir().unwrap();
            let (fresh_dir, outputs) = stage_session(fresh.path());
            assert_eq!(std::fs::read_dir(fresh_dir).unwrap().count(), 0, "{tool}");
            if disconnect {
                let runner = tempfile::tempdir().unwrap();
                checkpoint_then_disconnect(
                    &dispatcher.workspace,
                    &command,
                    outputs.iter().find(|output| output.path == source).unwrap(),
                    &session_id,
                    runner.path(),
                    &previous,
                    &unrelated,
                )
                .await;
            } else {
                for relative in &previous {
                    write_session_fixture(&source, relative, tool);
                }
                crate::host_window::tests::save_provider_session(
                    &dispatcher.workspace,
                    &command,
                    tool,
                    &session_id,
                    None,
                )
                .await;
            }
            let resumed = tempfile::tempdir().unwrap();
            let (staged, _) = stage_session(resumed.path());
            for relative in previous {
                assert_eq!(
                    std::fs::read_to_string(staged.join(&relative))
                        .unwrap_or_else(|error| panic!("{tool}: {relative:?}: {error}")),
                    tool,
                    "{tool}: {relative:?}"
                );
            }
            for relative in unrelated {
                assert!(!staged.join(&relative).exists(), "{tool}: {relative:?}");
            }
        }
    }

    fn write_session_fixture(root: &Path, relative: &Path, contents: &str) {
        let file = root.join(relative);
        std::fs::create_dir_all(file.parent().unwrap()).unwrap();
        std::fs::write(file, contents).unwrap();
    }

    async fn checkpoint_then_disconnect(
        workspace: &Path,
        command: &Command,
        output: &Output,
        session_id: &str,
        runner: &Path,
        history: &[PathBuf],
        unrelated: &[PathBuf],
    ) {
        use super::super::{relay::tests::paired_relays, worker};

        let tool = output.session.as_ref().unwrap().0.as_str();
        let stop = CancellationToken::new();
        let mut drivers = tokio::task::JoinSet::new();
        let mut pair = paired_relays(Default::default(), &stop, &mut drivers).await;
        let lease = Lease::new(
            "run".into(),
            "runner".into(),
            "slot".into(),
            "recipe".into(),
        );
        let (send, requests) = mpsc::channel(1);
        let jobs = guest_process::Channel::new();
        let worker_jobs = guest_process::Channel::new();
        let command_stop = gb_environment::runtime::Stop {
            cancelled: stop.clone(),
            interrupted: CancellationToken::new(),
        };
        let dirs = [(output.index, runner.to_owned())].into();
        let mut restored = RestoredFiles::default();
        let hub = run_commands(
            &pair.hub,
            &mut pair.hub_in,
            &jobs,
            &command_stop,
            None,
            Some(Captures {
                lease: &lease,
                outputs: std::slice::from_ref(output),
                restored: &mut restored,
                requests,
            }),
        );
        let worker = worker::serve_commands(
            &worker_jobs,
            &pair.runner,
            &mut pair.runner_in,
            &command_stop,
            "en",
            &dirs,
        );
        let guest = async {
            let save = || {
                crate::host_window::tests::save_provider_session(
                    workspace,
                    command,
                    tool,
                    session_id,
                    Some(send.clone()),
                )
            };
            save().await;
            let id = || {
                crate::host_window::provider_session_id(
                    workspace,
                    &command.person_id,
                    tool,
                    &command.work_kind,
                    &command.work_identity,
                )
                .unwrap()
            };
            assert_eq!(id().as_deref(), Some(""));
            for file in unrelated {
                write_session_fixture(runner, file, "unrelated runner session");
            }
            for contents in ["first checkpoint", tool] {
                for file in history {
                    write_session_fixture(runner, file, contents);
                }
                save().await;
                assert_eq!(id().as_deref(), Some(session_id));
                for file in history {
                    assert_eq!(
                        std::fs::read_to_string(output.path.join(file)).unwrap(),
                        contents
                    );
                }
            }
            let hub_history = output.path.join(&history[0]);
            std::fs::OpenOptions::new()
                .write(true)
                .open(&hub_history)
                .unwrap()
                .set_modified(std::time::UNIX_EPOCH + std::time::Duration::from_secs(86400))
                .unwrap();
            let modified = std::fs::metadata(&hub_history).unwrap().modified().unwrap();
            save().await;
            assert_eq!(
                std::fs::metadata(&hub_history).unwrap().modified().unwrap(),
                modified,
                "an unchanged checkpoint must not replace Hub history"
            );
            let baseline = output.baseline.as_ref().unwrap();
            for file in history {
                assert!(
                    !baseline.join(file).exists(),
                    "the initial baseline must stay immutable"
                );
            }
            for file in unrelated {
                assert_eq!(
                    std::fs::read_to_string(output.path.join(file)).unwrap(),
                    tool
                );
            }
            stop.cancel();
        };
        let (result, worker, ()) = tokio::join!(hub, worker, guest);
        assert!(matches!(result, Err(DispatchFailure::Interrupted)));
        assert!(worker.is_err());
    }

    #[tokio::test(start_paused = true)]
    async fn an_expired_assignment_cannot_return_a_result_and_defers_workflow_retry() {
        let lease = Lease::new(
            "run".into(),
            "test-runner".into(),
            "test-slot".into(),
            "recipe".into(),
        );
        let packet = wire::encode(
            Control::Finish {
                reply: Err(wire::RemoteFailure::Runtime("fixture failure".into())),
            },
            &[],
        )
        .unwrap();
        let (reply, archive) = lease.finish(&packet).unwrap();
        let Err(failure) = reply else {
            panic!("expected VM failure")
        };
        assert!(archive.is_empty());
        assert!(!DispatchFailure::Environment(failure.into()).deferred("workflow"));

        tokio::time::advance(std::time::Duration::from_secs(
            gb_runner::member_run::LEASE_SECS,
        ))
        .await;
        let Err(failure) = lease.finish(&packet) else {
            panic!("expired result was accepted")
        };
        assert!(matches!(failure, DispatchFailure::Interrupted));
        assert!(failure.deferred("workflow"));
    }

    #[test]
    fn copies_only_the_selected_session_and_cannot_overwrite_another_sessions_files() {
        let root = tempfile::tempdir().unwrap();
        let source = root.path().join("sessions");
        let stage = root.path().join("input");
        let edited = root.path().join("returned");
        std::fs::create_dir_all(source.join("2026/11")).unwrap();
        std::fs::create_dir_all(edited.join("2026/11")).unwrap();
        let selected = "2026/11/rollout-2026-11-28-one.jsonl";
        let other = "2026/11/rollout-2026-11-28-two.jsonl";
        std::fs::write(source.join(selected), b"current").unwrap();
        std::fs::write(source.join(other), b"other").unwrap();
        transfer::copy_session(&source, &stage, &["rollout-*-{id}.jsonl".into()], "one").unwrap();
        assert_eq!(std::fs::read(stage.join(selected)).unwrap(), b"current");
        assert!(!stage.join(other).exists());
        std::fs::write(edited.join(selected), b"after cancellation").unwrap();
        std::fs::write(edited.join(other), b"unexpected").unwrap();
        let mut restored = RestoredFiles::default();
        restored.restore(&edited, &source, Some(&stage)).unwrap();
        assert_eq!(
            std::fs::read(source.join(selected)).unwrap(),
            b"after cancellation"
        );
        assert_eq!(std::fs::read(source.join(other)).unwrap(), b"other");
        assert_eq!(std::fs::read(stage.join(selected)).unwrap(), b"current");

        // The final write-back can advance a file already saved by a checkpoint.
        std::fs::write(edited.join(selected), b"finished").unwrap();
        restored.restore(&edited, &source, Some(&stage)).unwrap();
        assert_eq!(std::fs::read(source.join(selected)).unwrap(), b"finished");

        std::fs::write(source.join(selected), b"written by another run").unwrap();
        std::fs::write(edited.join(selected), b"outdated runner response").unwrap();
        restored.restore(&edited, &source, Some(&stage)).unwrap();
        assert_eq!(
            std::fs::read(source.join(selected)).unwrap(),
            b"written by another run"
        );

        let grok = source.join("subfolder/grok-one");
        std::fs::create_dir_all(&grok).unwrap();
        std::fs::write(grok.join("chat_history.jsonl"), b"history").unwrap();
        assert!(transfer::session_path_matches(
            "{id}/", "grok-one", "grok-one", true
        ));
        transfer::copy_session(&source, &stage, &["{id}/".into()], "grok-one").unwrap();
        assert!(
            stage
                .join("subfolder/grok-one/chat_history.jsonl")
                .is_file()
        );
    }
}
