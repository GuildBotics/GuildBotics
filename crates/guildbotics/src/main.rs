//! The `guildbotics` executable: the server, with the code host (Branvil) in
//! the same process, and its runner, Git hooks, and data maintenance.

use std::future::Future;
use std::io::{IsTerminal, Read};
use std::process::ExitCode;
#[cfg(feature = "hub")]
use std::sync::Arc;

use clap::{Parser, Subcommand};
#[cfg(feature = "hub")]
use tokio::sync::watch;

#[derive(Parser)]
#[command(name = "guildbotics", version = gb_base::BUILD_VERSION, about = "GuildBotics")]
struct Cli {
    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand)]
enum Command {
    /// Manage this device's isolated environment
    #[cfg(feature = "hub")]
    Environment {
        /// Select the workspace whose environment declaration to use
        #[arg(long, global = true)]
        workspace: Option<std::path::PathBuf>,
        #[command(subcommand)]
        command: EnvironmentCommand,
    },
    /// Run the server
    #[cfg(feature = "hub")]
    Server {
        #[command(subcommand)]
        command: ServerCommand,
    },
    /// Operate as a configured member through the running server
    #[command(disable_help_flag = true)]
    Member {
        /// Member subcommand and its options
        #[arg(trailing_var_arg = true, allow_hyphen_values = true)]
        arguments: Vec<String>,
    },
    /// Supply Git with this machine's credential; issuing a token requires the server
    GitCredential {
        /// Credential helper action from Git
        action: String,
    },
    /// Install this executable and the GuildBotics skill for this user
    Install,
    /// Select the active workspace for the server and AI CLI tools
    #[cfg(feature = "hub")]
    Workspace {
        #[command(subcommand)]
        command: workspace_cli::WorkspaceCommand,
    },
    /// Run a command on the server in the selected workspace's isolated environment
    Run {
        /// Member ID or name. Overrides a member specified as COMMAND@PERSON
        #[arg(long)]
        person: Option<String>,
        /// Working directory for the command
        #[arg(long)]
        cwd: Option<std::path::PathBuf>,
        /// Command name, optionally followed by @PERSON
        #[arg(required_unless_present_any = ["resume", "cancel"])]
        command: Option<String>,
        /// Retrieve a prior run by ID without executing it again
        #[arg(long, conflicts_with_all = ["command", "args", "person", "cwd"])]
        resume: Option<String>,
        /// Cancel an active writable manual run by ID
        #[arg(long, conflicts_with_all = ["command", "args", "person", "cwd", "resume"])]
        cancel: Option<String>,
        /// Arguments for the command
        args: Vec<String>,
    },
    /// Read a workspace's recorded diagnostics
    #[cfg(feature = "hub")]
    Diagnostics(diagnostics_cli::DiagnosticsCommand),
    /// Print the binary's version
    Version,
    /// Manage workspace or shared identity secrets
    #[cfg(feature = "hub")]
    Secrets(secrets_cli::Secrets),
    /// Start or stop scheduled commands, ticket patrol, and chat events
    #[cfg(feature = "hub")]
    Service {
        #[command(subcommand)]
        command: service_cli::ServiceCommand,
    },
    /// Connect this machine's CLI through the server's consent screen
    Connect,
    /// Open the GuildBotics screens in the browser. The browser enters with a
    /// single-use link that expires after 60 seconds
    Open {
        /// Print the link instead of opening it, to paste into a browser on
        /// another machine
        #[arg(long)]
        print: bool,
    },
    /// Run the CI runner, a separate process that executes jobs in microVMs
    Runner(gb_runner::RunnerArgs),
}

#[cfg(all(test, feature = "hub"))]
mod cli_help;
#[cfg(feature = "hub")]
mod diagnostics_cli;
#[cfg(feature = "hub")]
mod environment_cli;
#[cfg(feature = "hub")]
mod hub_cli;
#[cfg(feature = "hub")]
mod hub_data;
#[cfg(unix)]
#[cfg(feature = "hub")]
mod hub_update;
mod install_cli;
#[cfg(feature = "hub")]
mod secrets_cli;
#[cfg(feature = "hub")]
mod service_cli;
mod startup;
#[cfg(feature = "hub")]
mod workspace_cli;
#[cfg(feature = "hub")]
use environment_cli::EnvironmentCommand;

#[derive(Subcommand)]
#[cfg(feature = "hub")]
enum ServerCommand {
    #[command(hide = true)]
    HubBuildInfo {
        #[arg(long)]
        checkout: std::path::PathBuf,
        #[arg(long)]
        to: std::path::PathBuf,
    },
    #[command(hide = true)]
    HubPhase {
        #[arg(long)]
        clear: bool,
        #[arg(long)]
        phase: Option<String>,
        #[arg(long)]
        commit: Option<String>,
        #[arg(long, allow_hyphen_values = true)]
        subject: Option<String>,
    },
    #[command(hide = true)]
    HubClients {
        #[arg(long)]
        checkout: std::path::PathBuf,
        #[arg(long)]
        sha: String,
    },
    /// Back up, restore, check, upgrade, or reindex the Hub's records
    HubData {
        #[command(subcommand)]
        command: hub_data::HubDataCommand,
    },
    /// Git hook entry point (run by Git inside a push; not for direct use)
    #[command(hide = true)]
    GitHook { name: String },
    /// Read the releases of the local Hub's main; credentials are read only from disk
    #[command(hide = true)]
    HubReleases {
        #[arg(
            long,
            conflicts_with = "checkout",
            required_unless_present = "checkout"
        )]
        repo: Option<String>,
        #[arg(long)]
        checkout: Option<std::path::PathBuf>,
        #[arg(long)]
        since: String,
    },
    /// Send stdin to the identity store's webhook, even with the server stopped
    #[command(hide = true)]
    HubNotify,
    /// Print the manual-update declaration embedded in this binary
    #[command(hide = true)]
    HubMigration,
    /// Watch origin/main of the Hub checkout and update the Hub (its LaunchAgent)
    #[command(hide = true)]
    HubAutoUpdate {
        /// The Hub checkout
        #[arg(long)]
        checkout: std::path::PathBuf,
        /// Inspect once instead of every interval
        #[arg(long)]
        once: bool,
    },
    /// Remove the Hub's build source trees that no process holds, except those kept
    #[command(hide = true)]
    HubPrune {
        /// The name of a build directory to keep
        #[arg(long)]
        keep: Vec<std::ffi::OsString>,
        /// The directory of the builds
        builds: std::path::PathBuf,
    },
    /// Run the server in the foreground until SIGINT or SIGTERM (a first
    /// SIGINT waits for the commands running, SIGTERM or a second SIGINT
    /// cancels them): GuildBotics
    /// on GUILDBOTICS_SERVER_PORT (default 7878) with its records under
    /// GUILDBOTICS_HOME (default ~/.guildbotics), and the code host on the
    /// same listener, with its data in GUILDBOTICS_CODE_HOST_DATA_DIR (default
    /// GUILDBOTICS_HOME/data/code-host, created at the first start)
    Start {
        /// Start services even when automatic startup is disabled
        #[arg(long)]
        services: bool,
    },
    /// Stop the server and wait for its work to end
    Stop {
        /// Cancel in-flight work and force termination if teardown takes too long
        #[arg(long)]
        force: bool,
        /// Interrupt the agent turns of patrolled ticket and pull request work,
        /// which their next runs resume, instead of waiting for them; CI jobs,
        /// chat, scheduled and manual runs are still waited for
        #[arg(long, conflicts_with = "force")]
        interrupt: bool,
    },
    /// Report the lock holder to the Hub's LaunchAgent script.
    #[command(hide = true)]
    HubProbe {
        #[arg(long)]
        ready: bool,
        #[arg(long, conflicts_with = "ready")]
        exit_timeout: bool,
        /// Print the source tree this executable was built from.
        #[arg(long, conflicts_with_all = ["ready", "exit_timeout"])]
        source: bool,
    },
}

fn main() -> ExitCode {
    startup::initialize();
    #[cfg(all(unix, feature = "hub"))]
    gb_base::home::hold_source_tree();
    #[cfg(feature = "hub")]
    {
        // Started by Git as GIT_ASKPASS when Branvil talks to an upstream host.
        if let Some(code) = branvil::askpass_main() {
            return code;
        }
    }
    let command = Cli::parse().command;
    let credential_input = if matches!(&command, Command::GitCredential { .. }) {
        match gb_server::client::read_git_credential(std::io::stdin().lock()) {
            Ok(input) => Some(input),
            Err(error) => return outcome(Err(error)),
        }
    } else {
        None
    };
    let needs_update = matches!(&command, Command::Member { .. } | Command::Run { .. })
        || matches!(&command, Command::Runner(args) if !args.is_join())
        || matches!(&command, Command::GitCredential { action } if credential_input.as_ref().unwrap().needs_hub(action));
    if needs_update {
        let prepared = match &command {
            Command::Runner(args) if args.serves() => {
                block(gb_server::client::runner::prepare_update(args))
            }
            _ => block(gb_server::client::update::prepare()),
        };
        match prepared {
            Ok(Some(executable)) => {
                let result = (|| -> anyhow::Result<u8> {
                    let install = std::process::Command::new(&executable)
                        .arg("install")
                        .output()?;
                    eprint!(
                        "{}{}",
                        String::from_utf8_lossy(&install.stdout),
                        String::from_utf8_lossy(&install.stderr)
                    );
                    anyhow::ensure!(
                        install.status.success(),
                        gb_server::i18n::t(
                            block(async { Ok(gb_server::client::language().await) })?,
                            "cli.server.update_skills_failed",
                            &[]
                        )
                    );
                    let mut resume = std::process::Command::new(executable);
                    resume.args(std::env::args_os().skip(1));
                    let status = if let Some(input) = &credential_input {
                        resume.stdin(std::process::Stdio::piped());
                        let mut child = resume.spawn()?;
                        std::io::Write::write_all(
                            &mut child.stdin.take().expect("piped stdin"),
                            input.replay().as_bytes(),
                        )?;
                        child.wait()?
                    } else {
                        resume.status()?
                    };
                    Ok(status.code().unwrap_or(1).try_into().unwrap_or(1))
                })();
                return outcome(result);
            }
            Ok(None) => (),
            Err(error) => return outcome(Err(error)),
        }
    }
    match command {
        #[cfg(feature = "hub")]
        Command::Environment { command, workspace } => {
            outcome(block(environment_cli::run(command, workspace)).map(|()| 0))
        }
        Command::Runner(args) => outcome(block(runner(args))),
        Command::Member { arguments } => outcome(block(gb_server::client::member::run(arguments))),
        Command::GitCredential { action } => outcome(
            block(gb_server::client::git_credential_input(
                &action,
                credential_input.unwrap(),
            ))
            .map(|()| 0),
        ),
        Command::Install => outcome(block(install_cli::run()).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Workspace { command } => outcome(block(workspace_cli::run(command)).map(|()| 0)),
        Command::Run {
            person,
            cwd,
            command,
            resume,
            cancel,
            args,
        } => outcome(match cancel {
            Some(id) => block(gb_server::client::cancel_command(&id)).map(|message| {
                println!("{message}");
                0
            }),
            None => {
                run_command(command.as_deref(), resume.as_deref(), args, person, cwd).map(|()| 0)
            }
        }),
        #[cfg(feature = "hub")]
        Command::Diagnostics(command) => outcome(block(diagnostics_cli::run(command)).map(|()| 0)),
        Command::Version => {
            println!("{}", gb_base::BUILD_VERSION);
            ExitCode::SUCCESS
        }
        #[cfg(feature = "hub")]
        Command::Secrets(command) => outcome(block(secrets_cli::run(command)).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Service { command } => outcome(block(service_cli::run(command)).map(|()| 0)),
        Command::Connect => outcome(
            block(gb_server::client::connect::run(|url| {
                browse(url);
            }))
            .map(|()| 0),
        ),
        Command::Open { print } => open(print),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubClients { checkout, sha },
        } => outcome(block(hub_cli::clients(checkout, sha)).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command:
                ServerCommand::HubReleases {
                    repo,
                    checkout,
                    since,
                },
        } => outcome(block(hub_cli::releases(repo, checkout, since)).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubNotify,
        } => outcome(block(hub_cli::notify()).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubMigration,
        } => outcome(hub_cli::migration().map(|()| 0)),
        #[cfg(unix)]
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubAutoUpdate { checkout, once },
        } => outcome(hub_update::run(checkout, once).map(|()| 0)),
        #[cfg(not(unix))]
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubAutoUpdate { .. },
        } => outcome(Err(anyhow::anyhow!("The Hub runs only on macOS"))),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubPrune { keep, builds },
        } => outcome(hub_cli::prune(&builds, &keep).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubData { command },
        } => outcome(block(hub_data::run(command)).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::GitHook { name },
        } => ExitCode::from(
            tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .map_or(1, |runtime| runtime.block_on(branvil::git_hook(&name))),
        ),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::HubBuildInfo { checkout, to },
        } => outcome(hub_cli::build_info(&checkout, &to).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command:
                ServerCommand::HubPhase {
                    clear,
                    phase,
                    commit,
                    subject,
                },
        } => outcome(block(service_cli::hub_phase(clear, phase, commit, subject)).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::Start { services },
        } => outcome(start(services)),
        #[cfg(feature = "hub")]
        Command::Server {
            command: ServerCommand::Stop { force, interrupt },
        } => outcome(block(service_cli::stop(force, interrupt)).map(|()| 0)),
        #[cfg(feature = "hub")]
        Command::Server {
            command:
                ServerCommand::HubProbe {
                    ready,
                    exit_timeout,
                    source,
                },
        } => {
            if source {
                let package = gb_base::home::python_package();
                println!("{}", package.parent().expect("the checkout").display());
                ExitCode::SUCCESS
            } else if exit_timeout {
                println!("{}", service_cli::FORCED_STOP_TIMEOUT.as_secs());
                ExitCode::SUCCESS
            } else {
                outcome(block(service_cli::hub_probe(ready)))
            }
        }
    }
}

fn block<T>(command: impl Future<Output = anyhow::Result<T>>) -> anyhow::Result<T> {
    tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()?
        .block_on(command)
}

fn outcome(result: anyhow::Result<u8>) -> ExitCode {
    match result {
        Ok(code) => ExitCode::from(code),
        Err(error) => {
            eprintln!("Error: {error:#}");
            ExitCode::FAILURE
        }
    }
}

fn run_command(
    name: Option<&str>,
    resume: Option<&str>,
    args: Vec<String>,
    person: Option<String>,
    cwd: Option<std::path::PathBuf>,
) -> anyhow::Result<()> {
    let message = || {
        let mut stdin = std::io::stdin();
        let mut message = String::new();
        if !stdin.is_terminal() {
            stdin.read_to_string(&mut message)?;
        }
        Ok(message)
    };
    let output = match resume {
        Some(id) => block(gb_server::client::resume_command(id))?,
        None => block(gb_server::client::run_command(
            name.unwrap(),
            args,
            person,
            message,
            cwd,
        ))?,
    };
    if !output.is_empty() {
        println!("{output}");
    }
    Ok(())
}

/// Opens the screens with an entry link, or prints it when asked to or when
/// no browser opens it.
fn open(print: bool) -> ExitCode {
    let link = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .map_err(|e| e.to_string())
        .and_then(|runtime| runtime.block_on(gb_server::client::entry_link()));
    match link {
        Ok(url) => {
            if print || !browse(&url) {
                println!("{url}");
            }
            ExitCode::SUCCESS
        }
        Err(sentence) => {
            eprintln!("Error: {sentence}");
            ExitCode::FAILURE
        }
    }
}

/// Whether the system's browser took `url`, which is one argument of its
/// handler: no shell is involved.
fn browse(url: &str) -> bool {
    #[cfg(target_os = "macos")]
    let mut command = std::process::Command::new("open");
    #[cfg(windows)]
    let mut command = {
        let mut command = std::process::Command::new("rundll32");
        command.arg("url.dll,FileProtocolHandler");
        command
    };
    #[cfg(all(unix, not(target_os = "macos")))]
    let mut command = std::process::Command::new("xdg-open");
    command
        .arg(url)
        .stdout(std::process::Stdio::null())
        .stderr(std::process::Stdio::null())
        .status()
        .is_ok_and(|status| status.success())
}

async fn runner(args: gb_runner::RunnerArgs) -> anyhow::Result<u8> {
    if args.is_join() {
        return gb_server::client::runner::join(|url| {
            let _ = browse(url);
        })
        .await
        .map(|_| 0);
    }
    #[cfg(feature = "hub")]
    if gb_server::endpoint::running(&gb_base::home::data()?, gb_server::client::language().await)?
        .is_some()
    {
        let language = gb_server::client::language().await;
        let url = format!("http://127.0.0.1:{}", gb_server::port()?);
        return gb_runner::run_runner(
            args.vm_home(gb_base::home::data()?),
            url,
            gb_server::endpoint::code_host_data()?,
            async { Ok(gb_server::client::local_owner().await?.1) },
        )
        .await
        .map_err(|error| gb_server::client::runner::localized_error(error, language));
    }
    gb_server::client::runner::run(args).await
}

#[cfg(feature = "hub")]
fn start(services: bool) -> anyhow::Result<u8> {
    use tracing_subscriber::prelude::*;
    let configured = std::env::var("GUILDBOTICS_LOG").unwrap_or_default();
    let filter = gb_server::diagnostic_logging::log_filter(&configured, None);
    let (filter, reload) = tracing_subscriber::reload::Layer::new(
        gb_server::diagnostic_logging::LogFilter::new(filter),
    );
    gb_server::diagnostic_logging::install_reload(Arc::new(move |level| {
        let filter = gb_server::diagnostic_logging::log_filter(&configured, level);
        let _ = reload.reload(gb_server::diagnostic_logging::LogFilter::new(filter));
    }));
    tracing_subscriber::registry()
        .with(filter)
        .with(
            tracing_subscriber::fmt::layer()
                .with_writer(std::io::stderr)
                .with_ansi(std::io::stderr().is_terminal()),
        )
        .with(gb_server::diagnostic_logging::DiagnosticLayer::default())
        .init();
    tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()?
        .block_on(serve(services))
}

/// Runs GuildBotics' port and Branvil until a signal stops them, or until
/// either one ends, which stops the other. The machine's lock comes first and
/// goes last: whoever stops the server waits for Branvil too.
#[cfg(feature = "hub")]
async fn serve(services: bool) -> anyhow::Result<u8> {
    let signals = server_stops(gb_server::client::language().await)?;
    let data_dir = gb_server::endpoint::code_host_data()?;
    let vm_home = gb_environment::runtime::home(&gb_base::home::data()?);
    let mut server = gb_server::Server::start().await?;
    server.start_services(services);
    let stop = wait_for_stop(signals.clone(), Stop::Waiting);
    let cancel = wait_for_stop(signals.clone(), Stop::Cancelling);

    let base_url = server.base_url();
    let host = server.host();
    let active_agents = server.active_agents();
    let vault = Arc::new(gb_server::branvil_vault::IdentityVault::system());
    let (_held, served) = server
        .serve_embedded(stop, cancel, async move {
            branvil::prepare_embedded(&data_dir, vm_home, vault, &base_url, host, active_agents)
                .await
        })
        .await;
    served?;
    // Branvil logs CI jobs interrupted at its deadline. An orderly stop of
    // the combined server must exit successfully so launchd leaves it stopped.
    Ok(0)
}

/// How far a stop has gone: none yet, one that waits for the work running,
/// or one that cancels it.
#[derive(Clone, Copy, PartialEq)]
#[cfg(feature = "hub")]
enum Stop {
    None,
    Waiting,
    Cancelling,
}

/// When GuildBotics' port stops, and when it cancels the work it runs: the
/// first SIGINT stops it once that work ends, and SIGTERM, which a service
/// manager sends, or a second SIGINT cancels the work.
#[cfg(feature = "hub")]
fn server_stops(language: &'static str) -> std::io::Result<watch::Receiver<Stop>> {
    let (told, stops) = watch::channel(Stop::None);
    #[cfg(unix)]
    let (mut interrupt, mut terminate) = {
        use tokio::signal::unix::{SignalKind, signal};
        (
            signal(SignalKind::interrupt())?,
            signal(SignalKind::terminate())?,
        )
    };
    #[cfg(windows)]
    let mut interrupt = tokio::signal::windows::ctrl_c()?;
    tokio::spawn(async move {
        loop {
            #[cfg(unix)]
            let cancel = tokio::select! {
                _ = interrupt.recv() => *told.borrow() != Stop::None,
                _ = terminate.recv() => true,
            };
            #[cfg(windows)]
            let cancel = {
                interrupt.recv().await;
                *told.borrow() != Stop::None
            };
            let (next, message) = if cancel {
                (Stop::Cancelling, "runtime.service_lock.cancelling")
            } else {
                (Stop::Waiting, "runtime.service_lock.stopping_after_work")
            };
            if *told.borrow() != next {
                eprintln!("{}", gb_server::i18n::t(language, message, &[]));
                told.send_replace(next);
            }
        }
    });
    Ok(stops)
}

#[cfg(feature = "hub")]
async fn wait_for_stop(mut signals: watch::Receiver<Stop>, stop: Stop) {
    let _ = signals
        .wait_for(|now| *now == stop || *now == Stop::Cancelling)
        .await;
}
