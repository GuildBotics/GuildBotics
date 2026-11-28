//! Prepare the Hub's existing command windows and bridge only their ports.
use std::{
    path::{Path, PathBuf},
    sync::Arc,
    time::Instant,
};

use axum::extract::ws::Message;
use gb_environment::{Command, Failure, Sentence, guest_process};
use tokio::sync::mpsc;
use tokio_util::sync::CancellationToken;

use crate::dispatcher::{DispatchFailure, Dispatcher};

use super::{
    lease::Lease,
    relay::{self, Relay},
    transfer,
    wire::{self, Control, Plan, Source},
};

impl Lease {
    pub async fn execute(
        &self,
        dispatcher: &Dispatcher,
        command: &Command,
        device: &gb_environment::device::Device,
        key: String,
        snapshot: String,
        cancelled: &CancellationToken,
    ) -> Result<gb_wire::CommandReply, DispatchFailure> {
        let socket = self.socket().await.ok_or(DispatchFailure::Interrupted)?;
        let services = crate::host_window::prepare_command(
            &dispatcher.host,
            &dispatcher.workspace,
            command,
            device,
            dispatcher.keychain.clone(),
            dispatcher.member.as_deref(),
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
                snapshot,
                cancelled,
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
        snapshot: String,
        cancelled: &CancellationToken,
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
        let plan = Plan {
            key,
            snapshot,
            memory_mib: device.resources.memory_mib,
            cpus: device.resources.cpus,
            mounts,
            connection_ports: ports.clone(),
            domains: network.domains,
            unrestricted: network.unrestricted,
            local_network: network.local_network,
            nameservers: network.nameservers,
            cwd: launch.shape.cwd,
            env: launch.shape.env,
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
            relay
                .send_control(&offer)
                .await
                .map_err(|_| DispatchFailure::Interrupted)?;
            let packet =
                run_commands(&relay, &mut incoming, &session.guest_process, cancelled).await?;
            let claim = self.claim();
            if !self.admitted(self.runner(), &claim.lease) {
                return Err(DispatchFailure::Interrupted);
            }
            let (Control::Finish { reply }, archive) = wire::decode(&packet).map_err(io)? else {
                return Err(DispatchFailure::Interrupted);
            };
            let received = tempfile::tempdir().map_err(io)?;
            transfer::unpack(archive, received.path(), 256 << 20).map_err(io)?;
            for output in outputs {
                let file = received.path().join(output.index.to_string());
                if file.exists() {
                    restore(&file, &output.path, output.baseline.as_deref()).map_err(io)?;
                }
            }
            relay
                .send_control(&wire::encode(Control::Finished, &[]).map_err(io)?)
                .await
                .map_err(|_| DispatchFailure::Interrupted)?;
            if cancelled.is_cancelled() {
                return Err(DispatchFailure::Cancelled);
            }
            reply
                .map(|reply| *reply)
                .ok_or(DispatchFailure::Interrupted)
        };
        tokio::select! {
            biased;
            () = self.expired() => Err(DispatchFailure::Interrupted),
            result = run => result,
            () = driving => Err(DispatchFailure::Interrupted),
        }
    }
}

async fn run_commands(
    relay: &Arc<Relay>,
    incoming: &mut mpsc::Receiver<Vec<u8>>,
    jobs: &guest_process::Channel,
    cancelled: &CancellationToken,
) -> Result<Vec<u8>, DispatchFailure> {
    let mut jobs = jobs.take().await.map_err(DispatchFailure::Environment)?;
    let mut pending: Option<guest_process::Job> = None;
    let mut stopping = None;
    loop {
        tokio::select! {
            () = async {
                tokio::select! {
                    () = cancelled.cancelled() => {},
                    () = wait_until(pending.as_ref().map(|job| job.deadline)), if pending.is_some() => {},
                }
            }, if stopping.is_none() => {
                relay.send_control(&wire::encode(Control::Stop, &[]).map_err(io)?)
                    .await.map_err(|_| DispatchFailure::Interrupted)?;
                stopping = Some(Instant::now() + std::time::Duration::from_secs(60));
            }
            Some(job) = jobs.recv(), if pending.is_none() && stopping.is_none() => {
                let process = &job.process;
                let timeout_ms = job.deadline.saturating_duration_since(Instant::now()).as_millis() as u64;
                let command = Control::Run { argv: process.argv.clone(), cwd: process.cwd.clone(),
                    environment: process.env.clone(), limit: process.limit, timeout_ms };
                relay.send_control(&wire::encode(command, &process.stdin).map_err(io)?)
                    .await.map_err(|_| DispatchFailure::Interrupted)?;
                pending = Some(job);
            }
            packet = incoming.recv() => {
                let packet = packet.ok_or(DispatchFailure::Interrupted)?;
                match wire::decode(&packet).map_err(io)? {
                    (Control::Finish { .. }, _) => return Ok(packet),
                    (reply, payload) => {
                        let job = pending.take().ok_or(DispatchFailure::Interrupted)?;
                        let result = match reply {
                            Control::Output { code, stdout_len } if payload.len() <= job.process.limit.saturating_mul(2) => {
                                let (stdout, stderr) = payload.split_at_checked(stdout_len)
                                    .ok_or(DispatchFailure::Interrupted)?;
                                Ok(guest_process::Output { code, stdout: stdout.to_vec(), stderr: stderr.to_vec() })
                            }
                            _ => Err(Failure::Command(Sentence::key("capabilities.member_git.guest_closed"))),
                        };
                        let _ = job.reply.send(result);
                    }
                }
            }
            () = wait_until(stopping), if stopping.is_some() => {
                return Err(DispatchFailure::Interrupted);
            }
        }
    }
}

async fn wait_until(at: Option<Instant>) {
    if let Some(at) = at {
        tokio::time::sleep_until(at.into()).await;
    }
}

struct Output {
    index: usize,
    path: PathBuf,
    baseline: Option<PathBuf>,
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
        let source = mount
            .host
            .as_ref()
            .ok_or_else(|| anyhow::anyhow!("member mount has no source"))?;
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
                path: source.clone(),
                baseline: None,
            });
            Source::Artifacts
        } else if mount.readonly && launch.shareable_readonly.contains(&mount.guest) {
            copy(source, &stage)?;
            Source::ReadOnly
        } else if let Some((adapter, directory, patterns)) = persisted(&catalog, &mount.guest) {
            outputs.push(Output {
                index,
                path: source.clone(),
                baseline: Some(stage.clone()),
            });
            if directory {
                let id = crate::host_window::provider_session_id(
                    &dispatcher.workspace,
                    &command.person_id,
                    adapter,
                    &command.work_kind,
                    &command.work_identity,
                )?;
                std::fs::create_dir(&stage)?;
                if let Some(id) = id {
                    copy_session(source, &stage, patterns, &id)?;
                }
                Source::SessionDir
            } else {
                copy(source, &stage)?;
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
            copy(source, &stage)?;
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
) -> Option<(&'a str, bool, &'a [serde_json::Value])> {
    for item in catalog {
        let provision = &item["provision"];
        let adapter = provision["session_adapter"].as_str()?;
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
                    adapter,
                    entry.ends_with('/'),
                    provision["session_paths"].as_array()?,
                ));
            }
        }
    }
    None
}

fn copy_session(
    source: &Path,
    target: &Path,
    patterns: &[serde_json::Value],
    id: &str,
) -> std::io::Result<()> {
    for entry in std::fs::read_dir(source)? {
        let entry = entry?;
        let kind = entry.file_type()?;
        let name = entry.file_name();
        let path = entry.path();
        let dest = target.join(&name);
        let matches = patterns
            .iter()
            .filter_map(serde_json::Value::as_str)
            .any(|pattern| {
                session_path_matches(pattern, &name.to_string_lossy(), id, kind.is_dir())
            });
        if matches {
            copy(&path, &dest)?;
        } else if kind.is_dir() {
            copy_session(&path, &dest, patterns, id)?;
        }
    }
    Ok(())
}

fn session_path_matches(pattern: &str, name: &str, id: &str, directory: bool) -> bool {
    if directory != pattern.ends_with('/') {
        return false;
    }
    let pattern = pattern.trim_end_matches('/').replace("{id}", id);
    match pattern.split_once('*') {
        Some((prefix, suffix)) => name
            .strip_prefix(prefix)
            .is_some_and(|rest| rest.ends_with(suffix)),
        None => name == pattern,
    }
}

fn copy(source: &Path, target: &Path) -> std::io::Result<()> {
    let metadata = std::fs::symlink_metadata(source)?;
    if metadata.is_dir() {
        std::fs::create_dir_all(target)?;
        for entry in std::fs::read_dir(source)? {
            let entry = entry?;
            copy(&entry.path(), &target.join(entry.file_name()))?;
        }
    } else if metadata.is_file() {
        std::fs::create_dir_all(
            target
                .parent()
                .ok_or_else(|| std::io::Error::other("missing input directory"))?,
        )?;
        std::fs::copy(source, target)?;
    }
    Ok(())
}

fn restore(source: &Path, target: &Path, baseline: Option<&Path>) -> std::io::Result<()> {
    if source.is_dir() {
        gb_base::host_path::directory(target, true).map_err(std::io::Error::other)?;
        std::fs::create_dir_all(target)?;
        for entry in std::fs::read_dir(source)? {
            let entry = entry?;
            let name = entry.file_name();
            let original = baseline.map(|path| path.join(&name));
            restore(&entry.path(), &target.join(&name), original.as_deref())?;
        }
    } else if source.is_file() {
        if target
            .symlink_metadata()
            .is_ok_and(|metadata| metadata.file_type().is_symlink())
        {
            return Err(std::io::Error::other("invalid state destination"));
        }
        if let Some(baseline) = baseline
            && let Some(current) = gb_base::files::read_if_present(target)?
            && gb_base::files::read_if_present(baseline)?.as_ref() != Some(&current)
        {
            // Another work item may be using a different session in this directory.
            return Ok(());
        }
        gb_base::host_path::directory(
            target
                .parent()
                .ok_or_else(|| std::io::Error::other("missing state directory"))?,
            false,
        )
        .map_err(std::io::Error::other)?;
        gb_base::files::atomic_write(target, &std::fs::read(source)?)?;
    }
    Ok(())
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
        copy_session(
            &source,
            &stage,
            &[serde_json::json!("rollout-*-{id}.jsonl")],
            "one",
        )
        .unwrap();
        assert_eq!(std::fs::read(stage.join(selected)).unwrap(), b"current");
        assert!(!stage.join(other).exists());
        std::fs::write(edited.join(selected), b"after cancellation").unwrap();
        std::fs::write(edited.join(other), b"unexpected").unwrap();
        restore(&edited, &source, Some(&stage)).unwrap();
        assert_eq!(
            std::fs::read(source.join(selected)).unwrap(),
            b"after cancellation"
        );
        assert_eq!(std::fs::read(source.join(other)).unwrap(), b"other");
        let grok = source.join("subfolder/grok-one");
        std::fs::create_dir_all(&grok).unwrap();
        std::fs::write(grok.join("chat_history.jsonl"), b"history").unwrap();
        assert!(session_path_matches("{id}/", "grok-one", "grok-one", true));
        copy_session(&source, &stage, &[serde_json::json!("{id}/")], "grok-one").unwrap();
        assert!(
            stage
                .join("subfolder/grok-one/chat_history.jsonl")
                .is_file()
        );
    }
}
