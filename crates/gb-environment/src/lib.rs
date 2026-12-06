//! A command's isolated environment: the microVM a command runs in, booted
//! from the workspace's snapshot, and the entry inside it that runs the
//! command and says how it ended, as the Python version has them
//! (`guildbotics/environment/command_environment.py`, `spec.py`).
//!
//! The host resolves configuration and serves scoped host, member and
//! provider endpoints. Read-only commands use a private working directory;
//! writing commands use an authorized mount or a checked copy with write-back.

#[cfg(feature = "host")]
pub mod broker;
pub mod configuration;
pub mod contract;
#[cfg(feature = "host")]
pub mod device;
#[cfg(feature = "host")]
pub mod gateway;
#[cfg(feature = "vm")]
pub mod guest_process;
#[cfg(feature = "vm")]
pub mod image;
#[cfg(feature = "host")]
pub mod image_archive;
pub mod language;
#[cfg(feature = "vm")]
pub mod recipe;
#[cfg(feature = "vm")]
pub mod runtime;
#[cfg(feature = "vm")]
pub mod snapshot;
pub mod worktree;

#[cfg(feature = "host")]
use std::collections::HashMap;
use std::path::{Path, PathBuf};

#[cfg(feature = "host")]
use gb_wire::{CommandAccess, CommandFacts, CommandReply, CommandRequest, InspectsItem};

pub use configuration::Configuration;
#[cfg(feature = "host")]
pub use runtime::load_image;
#[cfg(feature = "vm")]
pub use runtime::placed_files;

/// One mount: a bound host directory, a private directory, or a named disk
/// that outlives the microVM.
#[derive(Debug, Clone, PartialEq)]
pub struct Mount {
    pub guest: String,
    pub host: Option<PathBuf>,
    pub readonly: bool,
    /// The write budget of a bound directory, or the capacity of a private or
    /// named disk, in MiB. Without it, binds use the runtime's 4 GiB default
    /// and private directories use tmpfs.
    pub quota_mib: Option<u32>,
    /// The runtime's name of a disk the next microVM finds as this one left
    /// it. It holds the member's clones and build cache: on a disk, a file
    /// operation stays inside the microVM instead of crossing to the host.
    pub volume: Option<String>,
}

#[derive(Debug, Clone, Default)]
pub struct Network {
    pub unrestricted: bool,
    pub domains: Vec<String>,
    pub host_ports: Vec<u16>,
    pub local_network: bool,
    pub nameservers: Vec<String>,
}

/// Where the code every microVM mounts is inside it.
pub const CODE_ROOT: &str = "/opt/guildbotics/code/guildbotics";
/// The home of every microVM, the snapshot's build included: the microVM's
/// own, at a path no host has, so a path under it is never taken for the
/// host's. What the host mounts keeps its host path; a grant under the
/// host's home is linked from the same place under this one.
pub const GUEST_HOME: &str = "/opt/guildbotics/home";
/// Private run storage and its lifetime lease.
#[cfg(feature = "vm")]
pub mod run_files;
/// GuildBotics' own roots in the microVM: its code, its venv, the home and
/// its run state. No host path is taken over or under them.
const RESERVED: [&str; 2] = ["/opt/guildbotics", "/run/guildbotics"];
/// The argv for running an installed Python module in the microVM.
pub const fn python_module(module: &str) -> [&str; 4] {
    [
        "/opt/guildbotics/venv/bin/python",
        // Nothing is written beside the read-only code.
        "-B",
        "-m",
        module,
    ]
}

/// The command execution machinery's entry inside the microVM.
pub const ENTRY: &[&str] = &python_module("guildbotics.guest.entry");
/// A sentence a person reads: one of the locale files' (`a.b.c`, with its
/// parameters), or one given as it is.
#[derive(Debug, Clone, PartialEq)]
pub enum Sentence {
    Key(&'static str, Vec<(&'static str, String)>),
    AtPath(PathBuf, Box<Sentence>),
    Text(String),
}

impl Sentence {
    pub fn key(key: &'static str) -> Sentence {
        Sentence::Key(key, vec![])
    }
}

/// Why a command did not run to its end: refused or failed as a command
/// (the Python version's `CommandError`), or failed otherwise.
#[derive(Debug, Clone, PartialEq)]
pub enum Failure {
    Command(Sentence),
    Runtime(Sentence),
}

impl Failure {
    pub fn sentence(self) -> Sentence {
        match self {
            Self::Command(sentence) | Self::Runtime(sentence) => sentence,
        }
    }
}

/// Where the host keeps what a command's microVM is made of.
#[derive(Clone)]
pub struct Host {
    /// The machine's own state: `<machine root>/data`, which holds the
    /// runtime under `msb`.
    pub data: PathBuf,
    /// The person's home directory on the host, which grants are relative
    /// to. The microVM's home is [`GUEST_HOME`].
    pub home: PathBuf,
    /// The Python package of the checkout the server runs from.
    pub package: PathBuf,
    /// The root of the members' identities.
    pub identity_root: PathBuf,
}

/// One command to run: who runs it, as which run and work, the file the host
/// resolved for it in the run's copy of the configuration, what it declared,
/// and its arguments, working directory (as the host spells it) and input.
#[cfg(feature = "host")]
pub struct Command {
    pub files: Option<std::sync::Arc<run_files::Lease>>,
    pub client_copy: bool,
    /// Consent-authenticated copies use guest names independent of host grants.
    pub remote_copy: bool,
    pub upload: Option<std::sync::Arc<worktree::transfer::Upload>>,
    pub returned: worktree::transfer::Returned,
    /// The configuration the run reads, once: its file is in it.
    pub config: std::sync::Arc<Configuration>,
    pub wants_result: bool,
    pub invocation: Option<gb_wire::WorkflowInvocation>,
    pub person_id: String,
    pub run_id: String,
    pub trace_id: String,
    pub work_kind: String,
    pub work_identity: String,
    pub path: PathBuf,
    pub name: String,
    pub access: CommandAccess,
    pub args: Vec<String>,
    pub cwd: PathBuf,
    pub pipe: String,
    /// Asks the command to interrupt its work so that a later run resumes it
    /// ([`runtime::Stop::interrupted`]).
    pub interrupted: tokio_util::sync::CancellationToken,
}

/// What a command's microVM is made of, and what its entry is given.
#[derive(Debug, PartialEq)]
#[cfg(feature = "host")]
pub struct Shape {
    pub copy: Option<worktree::Copy>,
    pub mounts: Vec<Mount>,
    pub links: Vec<contract::Link>,
    pub cwd: String,
    pub env: Vec<(String, String)>,
    pub request: CommandRequest,
}

/// Per-command host windows and non-secret data, owned until the VM stops.
#[cfg(feature = "host")]
pub struct Session {
    pub guest_process: guest_process::Channel,
    /// The member window, whose accepted writes the microVM outlasts.
    pub broker: Option<broker::Broker>,
    pub window_url: String,
    pub window_token: String,
    pub resolved: serde_json::Value,
    pub mounts: Vec<Mount>,
    pub env: Vec<(String, String)>,
    pub ports: Vec<u16>,
}

/// Arbitrates a user cancellation against the run's final result or write-back.
#[cfg(feature = "host")]
#[derive(Default)]
pub struct RunCancellation {
    cancelled: tokio_util::sync::CancellationToken,
    finishing: std::sync::Mutex<bool>,
}

#[cfg(feature = "host")]
impl RunCancellation {
    pub fn cancel(&self) -> bool {
        let finishing = self.finishing.lock().unwrap();
        if *finishing {
            return false;
        }
        self.cancelled.cancel();
        true
    }

    pub async fn cancelled(&self) {
        self.cancelled.cancelled().await;
    }

    pub fn is_cancelled(&self) -> bool {
        self.cancelled.is_cancelled()
    }

    /// Once write-back or finalization starts, cancellation can no longer win.
    pub fn finish(&self) -> bool {
        let mut finishing = self.finishing.lock().unwrap();
        if self.cancelled.is_cancelled() {
            return false;
        }
        *finishing = true;
        true
    }

    pub async fn until_finished<T>(
        cancellation: Option<&Self>,
        run: impl std::future::Future<Output = T>,
    ) -> Option<T> {
        let Some(cancellation) = cancellation else {
            return Some(run.await);
        };
        tokio::select! {
            biased;
            () = cancellation.cancelled() => None,
            result = run => cancellation.finish().then_some(result),
        }
    }
}

/// Runs `command` of the workspace `workspace` in a microVM of its own, which
/// is gone when this returns, and says how the command ended.
#[cfg(feature = "host")]
pub async fn run(
    host: &Host,
    workspace: &Path,
    command: Command,
    on_warning: impl Fn(Sentence),
    session: &Session,
    cancellation: Option<&RunCancellation>,
) -> Result<CommandReply, Failure> {
    let device = device::read(host, workspace).await;
    if let Some(refusal) = device.refusal {
        return Err(Failure::Command(refusal));
    }
    if let Some(warning) = device.warning {
        on_warning(warning);
    }
    let snapshot = device
        .snapshot
        .ok_or_else(|| Failure::Command(Sentence::Text("No ready snapshot".into())))?;
    let resources = device.resources;
    let launch = launch(
        host,
        workspace,
        &command,
        language::ui_language().await,
        session,
    )?;
    let shape = &launch.shape;
    let stdin = serde_json::to_vec(&shape.request).expect("JSON");
    let argv: Vec<String> = ENTRY.iter().map(|s| s.to_string()).collect();
    runtime::run_with_capture(
        &runtime::Boot {
            files: command.files.clone(),
            home: &runtime::home(&host.data),
            snapshot: &snapshot,
            memory_mib: resources.memory_mib,
            cpus: resources.cpus,
            mounts: &shape.mounts,
            links: &shape.links,
            network: &launch.network,
            worktree: shape.copy.as_ref(),
        },
        &runtime::Process {
            argv: &argv,
            cwd: &shape.cwd,
            env: &shape.env,
            stdin: &stdin,
        },
        &session.guest_process,
        // A command the host cancels ends with this call's future.
        &runtime::Stop {
            cancelled: Default::default(),
            interrupted: command.interrupted.clone(),
        },
        || cancellation.is_none_or(RunCancellation::finish),
        // The microVM goes on running the member window's processes until
        // the writes it accepted before the entry ended have settled.
        async |reply| {
            if let Some(broker) = &session.broker {
                broker.settle().await;
            }
            reply
        },
    )
    .await
}

#[cfg(feature = "host")]
pub struct Launch {
    pub shape: Shape,
    pub network: Network,
    pub shareable_readonly: std::collections::BTreeSet<String>,
    _resolved: tempfile::TempDir,
}

#[cfg(feature = "host")]
pub fn launch(
    host: &Host,
    workspace: &Path,
    command: &Command,
    language: Option<String>,
    session: &Session,
) -> Result<Launch, Failure> {
    let mut shape = shape(host, workspace, command, language)?;
    // A checkout the Hub took over from a runner keeps its clones on a disk
    // of its own, which goes away with the checkout.
    if let Some((_, slot)) = session.guest_process.location() {
        for mount in &mut shape.mounts {
            if let Some(volume) = &mut mount.volume
                && volume.starts_with(contract::CLONE_VOLUME_PREFIX)
            {
                *volume = contract::clone_volume(slot);
            }
        }
    }
    let resolved_dir =
        tempfile::tempdir().map_err(|e| Failure::Runtime(Sentence::Text(e.to_string())))?;
    let resolved_path = resolved_dir.path().join("resolved.json");
    std::fs::write(
        &resolved_path,
        serde_json::to_vec(&session.resolved).expect("resolved JSON"),
    )
    .map_err(|e| Failure::Runtime(Sentence::Text(e.to_string())))?;
    shape.mounts.push(Mount {
        guest: "/run/guildbotics/resolved".into(),
        host: Some(resolved_dir.path().into()),
        readonly: true,
        quota_mib: None,
        volume: None,
    });
    shape.mounts.extend(session.mounts.clone());
    shape.env.extend(session.env.clone());
    shape.env.extend([
        ("GUILDBOTICS_HOST_URL".into(), session.window_url.clone()),
        (
            "GUILDBOTICS_HOST_TOKEN".into(),
            session.window_token.clone(),
        ),
        (
            "GUILDBOTICS_RESOLVED_GUEST".into(),
            "/run/guildbotics/resolved/resolved.json".into(),
        ),
        ("AGNO_TELEMETRY".into(), "false".into()),
    ]);
    let mut network = contract::network(
        command.config.source(),
        &host.package.join("templates"),
        command.access.read_only,
    )
    .map_err(Failure::Command)?;
    network.host_ports.extend(session.ports.iter().copied());
    let registered = device::registered_workspaces(&host.data)
        .map_err(|e| Failure::Command(Sentence::Text(e)))?;
    let access = contract::resolve(
        workspace,
        &host.home,
        &registered,
        command.access.read_only,
        false,
    )
    .map_err(|e| Failure::Command(Sentence::Text(e)))?;
    contract::reject_windows_temp_mounts(
        &shape.mounts,
        cfg!(windows),
        std::env::var_os("LOCALAPPDATA").as_deref().map(Path::new),
    )
    .map_err(|e| Failure::Command(Sentence::Text(e)))?;
    for mount in &mut shape.mounts {
        if let Some(source) = &mut mount.host {
            *source = contract::validate_mount_source(source, &access)
                .map_err(|e| Failure::Command(Sentence::Text(e)))?;
        }
    }
    let mut scopes = vec![InspectsItem::Config];
    scopes.extend(command.access.inspects.iter().copied());
    let shareable_readonly = inspected_mounts(host, workspace, &command.config, &scopes)?
        .into_iter()
        .map(|(_, mount)| mount.guest)
        .chain(std::iter::once("/run/guildbotics/resolved".to_owned()))
        .collect();
    Ok(Launch {
        shape,
        network,
        shareable_readonly,
        _resolved: resolved_dir,
    })
}

/// The microVM `command` runs in, and what its entry is given, told the
/// host's UI `language`. Every host path is taken as the host spells it
/// (macOS's `/tmp` is `/private/tmp`), and so is it inside the microVM.
#[cfg(feature = "host")]
pub fn shape(
    host: &Host,
    workspace: &Path,
    command: &Command,
    language: Option<String>,
) -> Result<Shape, Failure> {
    let host = &Host {
        data: host.data.clone(),
        home: normalized(&host.home)?,
        package: normalized(&host.package)?,
        identity_root: normalized(&host.identity_root)?,
    };
    let workspace = &normalized(workspace)?;
    let cwd = if command.remote_copy {
        guest_path(&command.cwd)?
    } else {
        guest_path(&normalized(&command.cwd)?)?
    };
    // The working directory is the microVM's own, and work happens only
    // there. The command reads the workspace's configuration, as it would on
    // the host; it is told of it only when it inspects it.
    let mut mounts = vec![Mount {
        guest: CODE_ROOT.into(),
        host: Some(checked_directory(&host.package)?),
        readonly: true,
        quota_mib: None,
        volume: None,
    }];
    if command.access.read_only {
        mounts.push(Mount {
            guest: cwd.clone(),
            host: None,
            readonly: false,
            quota_mib: None,
            volume: None,
        });
    }
    let registered = device::registered_workspaces(&host.data)
        .map_err(|e| Failure::Command(Sentence::Text(e)))?;
    let mut access = contract::resolve(
        workspace,
        &host.home,
        &registered,
        command.access.read_only,
        true,
    )
    .map_err(|e| Failure::Command(Sentence::Text(e)))?;
    if !command.access.read_only
        && Some(&command.cwd)
            == run_files::directory(&host.data, &command.run_id)
                .ok()
                .as_ref()
    {
        access.grants.push(Mount {
            guest: cwd.clone(),
            host: Some(command.cwd.clone()),
            readonly: false,
            quota_mib: None,
            volume: None,
        });
    }
    mounts.extend(access.grants.clone());
    // A writable command's builds keep their compilation results for the
    // member's later commands; a read-only one's stay on the microVM's disk.
    let sccache = if command.access.read_only {
        None
    } else {
        let dir = contract::sccache_dir(workspace, &command.person_id);
        let guest = guest_path(&dir)?;
        mounts.push(Mount {
            guest: guest.clone(),
            host: None,
            readonly: false,
            quota_mib: Some(contract::SCCACHE_QUOTA_MIB),
            volume: Some(contract::sccache_volume(&contract::volume_key(&dir))),
        });
        Some(guest)
    };
    let mut read = vec![InspectsItem::Config];
    read.extend(command.access.inspects.iter().copied());
    for (_, mount) in inspected_mounts(host, workspace, &command.config, &read)? {
        // What GuildBotics binds over the working directory is what is there.
        match mounts.iter_mut().find(|m| m.guest == mount.guest) {
            Some(over) => *over = mount,
            None => mounts.push(mount),
        }
    }
    let mut inspected: HashMap<String, String> =
        inspected_mounts(host, workspace, &command.config, &command.access.inspects)?
            .into_iter()
            .map(|(name, mount)| (name.to_string(), mount.guest))
            .collect();
    if command.access.inspects.contains(&InspectsItem::Config) {
        inspected.insert(
            "templates".into(),
            code_path(host, &host.package.join("templates"))?,
        );
    }
    let planned = if command.client_copy {
        contract::received_plan(
            workspace,
            &command.person_id,
            &command.cwd,
            &access,
            mounts,
            command.access.read_only,
            command.remote_copy,
            command.upload.clone(),
            command.returned.clone(),
        )
    } else {
        contract::plan(
            workspace,
            &command.person_id,
            &command.cwd,
            &access,
            mounts,
            host.data.join("run/worktree-write-back.lock"),
            command.access.read_only,
        )
    }
    .map_err(|e| Failure::Command(Sentence::Text(e)))?;
    let mounts = planned.mounts;
    let cwd = planned.cwd;
    let copy = planned.copy;
    let clone_parent = guest_path(
        &workspace
            .join(".guildbotics/local/clones")
            .join(&command.person_id),
    )?;
    let facts = CommandFacts {
        access: command.access.clone(),
        inspected,
        mounts: mounts
            .iter()
            .map(|mount| {
                let open = (mount.host.is_none() && mount.guest == cwd)
                    || access.grants.iter().any(|g| g.guest == mount.guest)
                    || mount.guest == clone_parent;
                (mount.guest.clone(), open)
            })
            .collect(),
        person_id: command.person_id.clone(),
        run_id: command.run_id.clone(),
        trace_id: command.trace_id.clone(),
        work_identity: command.work_identity.clone(),
        work_kind: command.work_kind.clone(),
    };
    let mut env = vec![
        ("HOME".to_string(), GUEST_HOME.into()),
        ("TZ".into(), language::time_zone()),
        ("AGNO_TELEMETRY".into(), "false".into()),
    ];
    if let Some(language) = language {
        env.push(("LANGUAGE".into(), language));
    }
    if let Some(sccache) = sccache {
        env.push(("SCCACHE_DIR".into(), sccache));
    }
    let debug = gb_config::debug::read(Some(workspace));
    env.push(("LOG_LEVEL".into(), debug.guest_log_level().into()));
    env.push(("AGNO_DEBUG".into(), debug.agno_debug.to_string()));
    env.extend([
        (
            "GUILDBOTICS_COMMAND".into(),
            serde_json::to_string(&facts).expect("JSON"),
        ),
        ("GUILDBOTICS_WORKSPACE_ROOT".into(), guest_path(workspace)?),
        (
            "GUILDBOTICS_CONFIG_DIR".into(),
            guest_path(command.config.source())?,
        ),
        (
            "GUILDBOTICS_IDENTITY_ROOT".into(),
            guest_path(&host.identity_root)?,
        ),
    ]);
    let request = CommandRequest {
        args: command.args.clone(),
        cwd: cwd.clone(),
        invocation: command.invocation.clone(),
        name: command.name.clone(),
        path: command_path(host, &command.config, &normalized(&command.path)?)?,
        pipe: command.pipe.clone(),
        wants_result: command.wants_result,
    };
    Ok(Shape {
        copy,
        mounts,
        links: access.links.clone(),
        cwd,
        env,
        request,
    })
}

/// The workspace's own directories a command inspecting `scopes` mounts,
/// read-only at their own paths, by name: those that exist. The
/// configuration is the run's copy of it.
#[cfg(feature = "host")]
fn inspected_mounts(
    host: &Host,
    workspace: &Path,
    config: &Configuration,
    scopes: &[InspectsItem],
) -> Result<Vec<(&'static str, Mount)>, Failure> {
    let mut sorted = scopes.to_vec();
    sorted.sort_by_key(|scope| scope.to_string());
    sorted.dedup();
    let mut mounts = Vec::new();
    for scope in sorted {
        let directories: Vec<(&'static str, PathBuf)> = match scope {
            InspectsItem::Config => vec![
                ("config", config.path()),
                // The members' identities, which every workspace shares: only
                // their directory, not the identities' Secrets index.
                (
                    "identities",
                    host.identity_root.join(".guildbotics/config/team/members"),
                ),
            ],
            InspectsItem::Diagnostics => {
                vec![("diagnostics", workspace.join(".guildbotics/local/run"))]
            }
        };
        for (name, path) in directories {
            if !path.exists() {
                continue;
            }
            let checked = checked_directory(&path)?;
            let at = config.original(&checked).unwrap_or_else(|| checked.clone());
            mounts.push((
                name,
                Mount {
                    guest: guest_path(&at)?,
                    host: Some(checked),
                    readonly: true,
                    quota_mib: None,
                    volume: None,
                },
            ));
        }
    }
    Ok(mounts)
}

/// `path` as the host spells it.
#[cfg(feature = "host")]
fn normalized(path: &Path) -> Result<PathBuf, Failure> {
    gb_base::host_path::normalize(path).map_err(|e| Failure::Command(Sentence::Text(e.to_string())))
}

/// A directory to bind, every component of which opens as a directory
/// without following a link.
#[cfg(feature = "host")]
fn checked_directory(path: &Path) -> Result<PathBuf, Failure> {
    gb_base::host_path::directory(path, false)
        .map_err(|e| Failure::Command(Sentence::Text(e.to_string())))
}

/// Where a command file is inside the microVM: a packaged one in the code
/// every microVM mounts, one of the run's copy of the configuration at the
/// configuration's own path, any other at its own path.
#[cfg(feature = "host")]
pub fn command_path(host: &Host, config: &Configuration, path: &Path) -> Result<String, Failure> {
    if path.starts_with(&host.package) {
        code_path(host, path)
    } else {
        guest_path(&config.original(path).unwrap_or_else(|| path.to_owned()))
    }
}

/// Where a file of the package is inside the microVM.
#[cfg(feature = "host")]
fn code_path(host: &Host, path: &Path) -> Result<String, Failure> {
    let relative = path.strip_prefix(&host.package).expect("under the package");
    let relative = relative
        .components()
        .map(|part| part.as_os_str().to_str().ok_or_else(|| unnamed(path)))
        .collect::<Result<Vec<_>, _>>()?
        .join("/");
    Ok(format!("{CODE_ROOT}/{relative}"))
}

/// POSIX paths retain their spelling; Windows drives become `/c/...`.
pub fn guest_path(path: &Path) -> Result<String, Failure> {
    let text = path.to_str().ok_or_else(|| unnamed(path))?;
    if text.starts_with("\\\\") || text.starts_with("//") {
        return Err(Failure::Command(Sentence::Text(format!(
            "'{text}' is a network path and cannot be mounted"
        ))));
    }
    let bytes = text.as_bytes();
    if bytes.len() >= 3
        && bytes[0].is_ascii_alphabetic()
        && bytes[1] == b':'
        && matches!(bytes[2], b'/' | b'\\')
    {
        let drive = char::from(bytes[0]).to_ascii_lowercase();
        let mut guest = format!("/{drive}");
        for part in text[3..]
            .split(['/', '\\'])
            .filter(|s| !s.is_empty() && *s != ".")
        {
            guest.push('/');
            guest.push_str(part);
        }
        return Ok(guest);
    }
    if !text.starts_with('/') {
        return Err(Failure::Command(Sentence::Text(format!(
            "'{text}' is not an absolute path"
        ))));
    }
    // Containing a reserved path or contained by one alike, by components.
    if let Some(reserved) = RESERVED
        .iter()
        .find(|reserved| path.starts_with(reserved) || Path::new(reserved).starts_with(path))
    {
        return Err(Failure::Command(Sentence::Text(format!(
            "'{text}' overlaps {reserved}, which the environment keeps for itself"
        ))));
    }
    Ok(text.to_owned())
}

fn unnamed(path: &Path) -> Failure {
    Failure::Command(Sentence::Text(format!(
        "'{}' cannot be named inside the environment.",
        path.display()
    )))
}

pub fn registered_workspaces(data: &Path) -> Result<Vec<PathBuf>, String> {
    match std::fs::read(data.join("workspaces.json")) {
        Ok(bytes) => serde_json::from_slice(&bytes)
            .map_err(|e| format!("Cannot read workspace registry: {e}")),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(vec![]),
        Err(error) => Err(error.to_string()),
    }
}

#[cfg(test)]
mod path_tests {
    use std::path::Path;
    #[test]
    fn guest_paths_keep_posix_spelling_and_map_windows_drives() {
        for (path, guest) in [
            ("/Users/x/repo", "/Users/x/repo"),
            ("/Users/x/./repo", "/Users/x/./repo"),
            (r"C:\tmp\gb\repo", "/c/tmp/gb/repo"),
            (r"d:\", "/d"),
            ("C:/work", "/c/work"),
            (r"D:\Work Area\資料", "/d/Work Area/資料"),
        ] {
            assert_eq!(super::guest_path(Path::new(path)).unwrap(), guest);
        }
    }

    #[test]
    fn host_paths_never_reach_what_the_microvm_keeps_for_itself() {
        for path in [
            "/",
            "/opt",
            "/opt/guildbotics",
            "/opt/guildbotics/home",
            "/opt/guildbotics/home/work",
            "/opt/guildbotics/venv/",
            "/opt//guildbotics/home",
            "/opt/./guildbotics",
            "/run",
            "/run/guildbotics/resolved",
        ] {
            assert!(
                super::guest_path(Path::new(path)).is_err(),
                "{path} is admitted"
            );
        }
        for path in ["/opt/homebrew", "/opt/guildbotics-other", "/runner"] {
            assert_eq!(super::guest_path(Path::new(path)).unwrap(), path);
        }
    }

    #[test]
    fn relative_and_network_paths_have_no_guest_path() {
        for path in [
            "relative",
            "",
            "C:relative",
            r"\work",
            r"\\srv\share\x",
            "//srv/share/x",
            r"\\?\C:\work",
            r"\\.\device",
        ] {
            assert!(super::guest_path(Path::new(path)).is_err(), "{path}");
        }
    }
}
