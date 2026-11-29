//! Prepare the Hub's existing command windows and bridge only their ports.
use std::{
    path::{Path, PathBuf},
    sync::Arc,
    time::Instant,
};

use axum::extract::ws::Message;
use cap_fs_ext::DirExt;
use gb_environment::{Command, Failure, Sentence, guest_process};
use tokio::sync::mpsc;
use tokio_util::sync::CancellationToken;

use crate::dispatcher::{DispatchFailure, Dispatcher};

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
            let reply = self.accept_result(&packet, outputs, &relay).await?;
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
        relay: &Relay,
    ) -> Result<MemberReply, DispatchFailure> {
        let (reply, archive) = self.finish(packet)?;
        if !archive.is_empty() {
            let received = tempfile::tempdir().map_err(io)?;
            transfer::unpack(archive, received.path(), 256 << 20).map_err(io)?;
            for output in outputs {
                let file = received.path().join(output.index.to_string());
                if file.exists() {
                    restore(&file, &output.path, output.baseline.as_deref()).map_err(io)?;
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

pub(super) async fn run_commands(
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
            () = cancelled.cancelled(), if stopping.is_none() => {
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
                        let job = pending.take().ok_or_else(|| io("unsolicited member process result"))?;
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
        } else if let Some((tool, directory, patterns)) = persisted(&catalog, &mount.guest) {
            outputs.push(Output {
                index,
                path: source.clone(),
                baseline: Some(stage.clone()),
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
    let directory =
        gb_base::host_path::open_directory(source, false).map_err(std::io::Error::other)?;
    copy_selected_session(&directory, target, patterns, id)
}

fn copy_selected_session(
    source: &cap_std::fs::Dir,
    target: &Path,
    patterns: &[serde_json::Value],
    id: &str,
) -> std::io::Result<()> {
    for entry in source.entries()? {
        let entry = entry?;
        let kind = entry.file_type()?;
        let name = entry.file_name();
        let dest = target.join(&name);
        let matches = patterns
            .iter()
            .filter_map(serde_json::Value::as_str)
            .any(|pattern| {
                session_path_matches(pattern, &name.to_string_lossy(), id, kind.is_dir())
            });
        if kind.is_dir() {
            let dir = source.open_dir_nofollow(&name)?;
            if matches {
                copy_directory(&dir, &dest)?;
            } else {
                copy_selected_session(&dir, &dest, patterns, id)?;
            }
        } else if matches && kind.is_file() {
            copy_input_file(source, Path::new(&name), &dest)?;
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
        let dir =
            gb_base::host_path::open_directory(source, false).map_err(std::io::Error::other)?;
        copy_directory(&dir, target)?;
    } else if metadata.is_file() {
        let parent = source
            .parent()
            .ok_or_else(|| std::io::Error::other("missing source directory"))?;
        let name = source
            .file_name()
            .ok_or_else(|| std::io::Error::other("missing source filename"))?;
        let dir =
            gb_base::host_path::open_directory(parent, false).map_err(std::io::Error::other)?;
        copy_input_file(&dir, Path::new(name), target)?;
    }
    Ok(())
}

fn copy_directory(dir: &cap_std::fs::Dir, target: &Path) -> std::io::Result<()> {
    std::fs::create_dir_all(target)?;
    for entry in dir.entries()? {
        let entry = entry?;
        let name = entry.file_name();
        let target = target.join(&name);
        let kind = entry.file_type()?;
        if kind.is_dir() {
            copy_directory(&dir.open_dir_nofollow(name)?, &target)?;
        } else if kind.is_file() {
            copy_input_file(dir, Path::new(&name), &target)?;
        }
    }
    Ok(())
}

fn copy_input_file(dir: &cap_std::fs::Dir, name: &Path, target: &Path) -> std::io::Result<()> {
    let mut source = transfer::open_regular(dir, name)?;
    std::fs::create_dir_all(
        target
            .parent()
            .ok_or_else(|| std::io::Error::other("missing input directory"))?,
    )?;
    let mut output = std::fs::File::create_new(target)?;
    std::io::copy(&mut source, &mut output)?;
    output.set_permissions(source.metadata()?.permissions())
}

fn restore(source: &Path, target: &Path, baseline: Option<&Path>) -> std::io::Result<()> {
    use std::io::Error;
    let parent = target
        .parent()
        .ok_or_else(|| Error::other("missing state directory"))?;
    let name = target
        .file_name()
        .ok_or_else(|| Error::other("missing state file"))?;
    let directory = gb_base::host_path::open_directory(parent, true).map_err(Error::other)?;
    restore_entry(source, &directory, Path::new(name), baseline)
}

fn restore_entry(
    source: &Path,
    directory: &cap_std::fs::Dir,
    name: &Path,
    baseline: Option<&Path>,
) -> std::io::Result<()> {
    use std::io::{ErrorKind, Read, Write};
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
            restore_entry(&entry.path(), &child, Path::new(&name), original.as_deref())?;
        }
    } else if source.is_file() {
        if let Some(baseline) = baseline {
            match transfer::open_regular(directory, name) {
                Ok(mut file) => {
                    let mut contents = Vec::new();
                    file.read_to_end(&mut contents)?;
                    if gb_base::files::read_if_present(baseline)?.as_ref() != Some(&contents) {
                        return Ok(());
                    }
                }
                Err(error) if error.kind() == ErrorKind::NotFound => {}
                Err(error) => return Err(error),
            }
        }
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
            temp_file.write_all(&std::fs::read(source)?)?;
            temp_file.sync_all()?;
            Ok(())
        })();
        drop(temp_file);
        let result = result.and_then(|()| directory.rename(&temp_name, directory, name));
        if result.is_err() {
            let _ = directory.remove_file(&temp_name);
        }
        result?;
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
        };
        (dispatcher, command)
    }

    fn staging_session(mounts: Vec<Mount>) -> Session {
        Session {
            guest_process: Default::default(),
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
        let excluded = ["fixture-hub-only-credential", "fixture-identity-index"];
        std::fs::write(private.join("credential"), excluded[0]).unwrap();
        std::fs::write(identity_config.join("secrets.fixture"), excluded[1]).unwrap();
        std::fs::write(stand_in.join("ready"), "fixture-stand-in").unwrap();
        let session = staging_session(vec![Mount {
            guest: format!("{}/.codex", gb_environment::GUEST_HOME),
            host: Some(stand_in),
            readonly: false,
            quota_mib: None,
        }]);
        let mut launch = gb_environment::launch(
            &dispatcher.host,
            &dispatcher.workspace,
            &command,
            None,
            &session,
        )
        .unwrap();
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
        });
        let staged = tempfile::tempdir().unwrap();
        let error = stage(&launch, &session, &dispatcher, &command, staged.path())
            .err()
            .unwrap();
        assert_eq!(error.to_string(), "unexpected Hub mount for a member run");
        assert!(!staged.path().join(mounts.len().to_string()).exists());
    }

    #[tokio::test]
    async fn staging_resumes_sessions_saved_for_each_cli() {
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
            for relative in previous.iter().chain(&unrelated) {
                let file = source.join(relative);
                std::fs::create_dir_all(file.parent().unwrap()).unwrap();
                std::fs::write(file, tool).unwrap();
            }
            let guest = format!("{}/{state}/{leaf}", gb_environment::GUEST_HOME);
            let session = staging_session(vec![Mount {
                guest: guest.clone(),
                host: Some(source),
                readonly: false,
                quota_mib: None,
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
                let (mounts, _) =
                    stage(&launch, &session, &dispatcher, &command, directory).unwrap();
                let index = mounts.iter().position(|mount| mount.at == guest).unwrap();
                assert!(matches!(mounts[index].source, Source::SessionDir), "{tool}");
                directory.join(index.to_string())
            };
            let fresh = tempfile::tempdir().unwrap();
            assert_eq!(
                std::fs::read_dir(stage_session(fresh.path()))
                    .unwrap()
                    .count(),
                0,
                "{tool}"
            );

            crate::host_window::tests::save_provider_session(
                &dispatcher.workspace,
                &command,
                tool,
                &session_id,
            );
            let resumed = tempfile::tempdir().unwrap();
            let staged = stage_session(resumed.path());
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
