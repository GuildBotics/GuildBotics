//! Remote runner enrollment and per-user services.
use std::path::{Path, PathBuf};

const WINDOWS_JOIN: bool = cfg!(all(windows, target_arch = "x86_64"));
const LINUX_JOIN: bool = cfg!(all(
    target_os = "linux",
    target_arch = "x86_64",
    target_env = "gnu"
));

/// The keychain service on Windows, and the credential's name in the systemd
/// unit and in `$CREDENTIALS_DIRECTORY` on Linux.
const SERVICE: &str = "guildbotics-runner";
fn account(port: u16) -> String {
    format!("127.0.0.1:{port}")
}

pub async fn join(open: impl FnOnce(&str)) -> anyhow::Result<()> {
    let language = super::language().await;
    let systemd = join_platform(WINDOWS_JOIN, LINUX_JOIN, language, || {
        std::fs::OpenOptions::new()
            .read(true)
            .write(true)
            .open("/dev/kvm")
    })?;
    let port = crate::endpoint::port()?;
    // Prove the forwarded Hub is reachable before opening the consent screen.
    let _ = super::cli_server(&gb_base::home::data()?, language).await?;
    let device = gb_workspace::identity::ensure_device_identity(&gb_base::home::data()?)?;
    let id = device.device_id.replace('-', "");
    let machine_root = std::path::absolute(gb_base::home::machine_root()?)?;
    let root = machine_root.join("runner");
    // The credential and task are per OS user/port, even when a development
    // machine root differs. Coordinate replacements in that same scope.
    let scope = gb_base::home::user_home()
        .ok_or_else(|| service_error(language))?
        .join(".guildbotics/runner");
    let join_lock = scope.join(format!("join-{port}.lock"));
    let _enrolling = tokio::task::spawn_blocking(move || {
        gb_base::files::FileLock::hold(&join_lock, gb_base::files::SHARED_WRITE_TIMEOUT)
    })
    .await??;
    // systemd ignores a credential path that is not absolute and normalized.
    let credential = scope.canonicalize()?.join(format!("{SERVICE}-{port}.cred"));
    let executable = std::env::current_exe()?;
    let unit = if systemd {
        let unit = service_unit(&executable, port, &machine_root, &credential)
            .ok_or_else(|| service_error(language))?;
        systemctl(&["show", "--property=Version"], language).await?;
        // Before consent: a token that could not be kept would be issued in vain.
        encrypt("systemd-creds", b"probe", language).await?;
        // Without lingering, the user's service manager starts only at a login.
        linger(language).await?;
        Some(unit)
    } else {
        None
    };
    super::runner_runtime::prepare(&root.join("runtime"), language).await?;
    let token = super::connect::connect_runner(port, &id, language, open).await?;
    if let Some(unit) = unit {
        let encrypted = encrypt("systemd-creds", token.as_bytes(), language).await?;
        gb_base::files::atomic_write_mode(&credential, &encrypted, Some(0o600))?;
        install_systemd(port, &unit, language).await?;
    } else {
        gb_config::secrets::keep_os_credential(SERVICE, &account(port), &token)?;
        let encoded = encode(&service_script(&executable, port, &machine_root));
        let status = tokio::process::Command::new("powershell.exe")
            .args(["-NoProfile", "-NonInteractive", "-EncodedCommand", &encoded])
            .status()
            .await?;
        anyhow::ensure!(status.success(), service_error(language));
    }
    println!(
        "{}",
        crate::i18n::t(language, "cli.server.runner_joined", &[])
    );
    Ok(())
}

fn join_platform<T>(
    windows: bool,
    linux: bool,
    language: &str,
    kvm: impl FnOnce() -> std::io::Result<T>,
) -> anyhow::Result<bool> {
    if linux {
        kvm().map_err(|error| {
            anyhow::anyhow!(crate::i18n::t(
                language,
                "cli.server.runner_kvm_unavailable",
                &[("reason", &error.to_string())]
            ))
        })?;
    }
    anyhow::ensure!(
        windows || linux,
        crate::i18n::t(language, "cli.server.runner_join_unsupported", &[])
    );
    Ok(linux)
}

fn service_error(language: &str) -> anyhow::Error {
    anyhow::anyhow!(crate::i18n::t(
        language,
        "cli.server.runner_service_failed",
        &[]
    ))
}

/// Encrypt `secret` for this user's service manager with systemd's default
/// key (TPM2 and the host key), which needs no login to decrypt at boot.
async fn encrypt(program: &str, secret: &[u8], language: &str) -> anyhow::Result<Vec<u8>> {
    use tokio::io::AsyncWriteExt;
    let failed = |reason: &str| {
        anyhow::anyhow!(crate::i18n::t(
            language,
            "cli.server.runner_credential_unavailable",
            &[("reason", reason)]
        ))
    };
    let mut child = tokio::process::Command::new(program)
        .args(["--user", "encrypt", &format!("--name={SERVICE}"), "-", "-"])
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .stderr(std::process::Stdio::piped())
        .spawn()
        .map_err(|error| failed(&error.to_string()))?;
    let mut input = child.stdin.take().expect("piped stdin");
    // A refusal may exit before reading; its status and stderr tell why.
    let _ = input.write_all(secret).await;
    drop(input);
    let output = child.wait_with_output().await?;
    if !output.status.success() || output.stdout.is_empty() {
        return Err(failed(String::from_utf8_lossy(&output.stderr).trim()));
    }
    Ok(output.stdout)
}

async fn linger(language: &str) -> anyhow::Result<()> {
    let failed = || {
        anyhow::anyhow!(crate::i18n::t(
            language,
            "cli.server.runner_linger_failed",
            &[]
        ))
    };
    let status = tokio::process::Command::new("loginctl")
        .arg("enable-linger")
        .stdout(std::process::Stdio::null())
        .status()
        .await
        .map_err(|_| failed())?;
    anyhow::ensure!(status.success(), failed());
    Ok(())
}

async fn systemctl(args: &[&str], language: &str) -> anyhow::Result<()> {
    let status = tokio::process::Command::new("systemctl")
        .arg("--user")
        .args(args)
        .stdout(std::process::Stdio::null())
        .status()
        .await
        .map_err(|_| service_error(language))?;
    anyhow::ensure!(status.success(), service_error(language));
    Ok(())
}

async fn install_systemd(port: u16, unit: &str, language: &str) -> anyhow::Result<()> {
    let dir = std::env::var_os("XDG_CONFIG_HOME")
        .map(std::path::PathBuf::from)
        .filter(|path| path.is_absolute())
        .or_else(|| gb_base::home::user_home().map(|home| home.join(".config")))
        .ok_or_else(|| service_error(language))?
        .join("systemd/user");
    let name = format!("{SERVICE}-{port}.service");
    std::fs::create_dir_all(&dir)?;
    gb_base::files::atomic_write(&dir.join(&name), unit.as_bytes())?;
    systemctl(&["daemon-reload"], language).await?;
    systemctl(&["enable", &name], language).await?;
    systemctl(&["restart", &name], language).await
}

/// The unit carries only the connection coordinates and where the encrypted
/// token is. systemd expands specifiers in every directive, and expands dollar
/// references only in ExecStart. A credential path is taken unquoted.
fn service_unit(
    executable: &Path,
    port: u16,
    machine_root: &Path,
    credential: &Path,
) -> Option<String> {
    let escape = |path: &Path| {
        let path = path.to_str()?;
        if path.chars().any(char::is_control) {
            return None;
        }
        Some(
            path.replace('\\', "\\\\")
                .replace('"', "\\\"")
                .replace('%', "%%"),
        )
    };
    let executable = escape(executable)?.replace('$', "$$");
    let machine_root = escape(machine_root)?;
    let credential = credential
        .to_str()
        .filter(|path| !path.chars().any(char::is_control))?
        .replace('%', "%%");
    Some(format!(
        r#"[Unit]
Description=GuildBotics CI runner (port {port})
After=hub-forward.service
StartLimitIntervalSec=0

[Service]
Type=exec
Environment="GUILDBOTICS_SERVER_PORT={port}"
Environment="GUILDBOTICS_HOME={machine_root}"
UnsetEnvironment=GUILDBOTICS_RUNNER_TOKEN
LoadCredentialEncrypted={SERVICE}:{credential}
ExecStart=/usr/bin/env -- "{executable}" runner
Restart=always
RestartSec=15

[Install]
WantedBy=default.target
"#
    ))
}

pub async fn run(args: gb_runner::RunnerArgs) -> anyhow::Result<u8> {
    let language = super::language().await;
    let port = crate::endpoint::port()?;
    let needs_runtime = args.needs_runtime();
    let args = resolve_token(args, language, || stored_token(port))?;
    let root = std::path::absolute(gb_base::home::machine_root()?)?.join("runner");
    gb_runner::runner::configured(
        args.default_work(root.join("work")),
        format!("http://127.0.0.1:{port}"),
        root.clone(),
        async {
            anyhow::bail!(crate::i18n::t(
                language,
                "cli.server.runner_join_required",
                &[]
            ))
        },
        async |settings| {
            if needs_runtime && (WINDOWS_JOIN || LINUX_JOIN) {
                let source = root.join("runtime");
                super::runner_runtime::prepare(&source, language).await?;
                gb_environment::runtime::doctor(&settings.msb_home, &source).map_err(|error| {
                    let sentence = match error {
                        gb_environment::Failure::Command(sentence)
                        | gb_environment::Failure::Runtime(sentence) => sentence,
                    };
                    anyhow::Error::msg(crate::i18n::say(sentence, language))
                })?;
            }
            settings.member_snapshots =
                Some(gb_environment::snapshot::snapshots_dir(&settings.msb_home));
            if WINDOWS_JOIN || LINUX_JOIN {
                settings.member_runs = Some(std::sync::Arc::new(
                    crate::runner_member::worker::Worker::new(
                        root.join("member-runs"),
                        settings.msb_home.clone(),
                    ),
                ));
            }
            Ok(())
        },
    )
    .await
    .map_err(|error| localized_error(error, language))
}

/// The serving runner checks for an update at the server it claims from, with
/// the token it claims with.
pub async fn prepare_update(args: &gb_runner::RunnerArgs) -> anyhow::Result<Option<PathBuf>> {
    let port = crate::endpoint::port()?;
    let server = runner_server(args, port)?;
    super::update::prepare_runner(&server, |language| match args.token() {
        Some(token) => Ok(token.to_owned()),
        None => required(stored_token(port)?, language),
    })
    .await
}

/// The server the runner claims from, refused before any request as claiming
/// would refuse it.
fn runner_server(args: &gb_runner::RunnerArgs, port: u16) -> anyhow::Result<String> {
    let local = format!("http://127.0.0.1:{port}");
    gb_runner::config::normalize_base_url(args.url().unwrap_or(&local))
}

/// Resolve credentials before downloading a runtime or creating runner state.
fn resolve_token(
    args: gb_runner::RunnerArgs,
    language: &str,
    stored: impl FnOnce() -> anyhow::Result<Option<String>>,
) -> anyhow::Result<gb_runner::RunnerArgs> {
    if !args.needs_token() {
        return Ok(args);
    }
    let token = required(stored()?, language)?;
    Ok(args.default_token(Some(token)))
}

fn required(token: Option<String>, language: &str) -> anyhow::Result<String> {
    token.ok_or_else(|| {
        anyhow::anyhow!(crate::i18n::t(
            language,
            "cli.server.runner_join_required",
            &[]
        ))
    })
}

/// The Linux service reads the token systemd decrypted for it, never the
/// keyring, which stays locked until someone logs in to the desktop.
fn stored_token(port: u16) -> anyhow::Result<Option<String>> {
    stored(
        LINUX_JOIN,
        std::env::var_os("CREDENTIALS_DIRECTORY").map(PathBuf::from),
        || gb_config::secrets::get_os_credential(SERVICE, &account(port)),
    )
}

fn stored(
    systemd: bool,
    credentials: Option<PathBuf>,
    keychain: impl FnOnce() -> anyhow::Result<Option<String>>,
) -> anyhow::Result<Option<String>> {
    if !systemd {
        return keychain();
    }
    let Some(credentials) = credentials else {
        return Ok(None);
    };
    match std::fs::read_to_string(credentials.join(SERVICE)) {
        Ok(token) => Ok(Some(token.trim().to_owned())),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(error.into()),
    }
}

fn literal(text: &str) -> String {
    format!("'{}'", text.replace('\'', "''"))
}
fn encode(text: &str) -> String {
    use base64::Engine;
    let bytes: Vec<u8> = text.encode_utf16().flat_map(u16::to_le_bytes).collect();
    base64::engine::general_purpose::STANDARD.encode(bytes)
}
/// No credentials enter the registered task or the child command line.
pub fn service_script(executable: &Path, port: u16, machine_root: &Path) -> String {
    let loop_script = format!(
        "$env:GUILDBOTICS_SERVER_PORT='{port}'; $env:GUILDBOTICS_HOME={};\n$runner={}\n{}",
        literal(&machine_root.to_string_lossy()),
        literal(&executable.to_string_lossy()),
        include_str!("runner-loop.ps1")
    );
    include_str!("runner-service.ps1")
        .replace("$port = 0", &format!("$port = {port}"))
        .replace(
            "$encoded = ''",
            &format!("$encoded = '{}'", encode(&loop_script)),
        )
}

/// Render the runner's control outcome at the CLI boundary.
pub fn localized_error(error: anyhow::Error, language: &str) -> anyhow::Error {
    if error.is::<gb_runner::runner::VersionChanged>() {
        anyhow::anyhow!(crate::i18n::t(
            language,
            "cli.server.runner_version_changed",
            &[]
        ))
    } else {
        error
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::{CommandFactory, FromArgMatches};

    #[derive(clap::Parser)]
    struct Cli {
        #[command(flatten)]
        args: gb_runner::RunnerArgs,
    }

    fn args(arguments: &[&str]) -> gb_runner::RunnerArgs {
        let matches = Cli::command()
            .mut_arg("token", |arg| arg.env(None::<&str>))
            .mut_arg("url", |arg| arg.env(None::<&str>))
            .try_get_matches_from(std::iter::once("runner").chain(arguments.iter().copied()))
            .unwrap();
        Cli::from_arg_matches(&matches).unwrap().args
    }

    #[test]
    fn credentials_are_required_only_for_serving_and_explicit_values_win() {
        for command in [
            vec!["--token", "fixture"],
            vec!["doctor"],
            vec!["register", "test-runner"],
            vec!["pull", "test:latest"],
        ] {
            assert!(
                resolve_token(args(&command), "ja", || panic!("unneeded keychain read")).is_ok()
            );
        }
        let stored = resolve_token(args(&[]), "ja", || Ok(Some("fixture".into()))).unwrap();
        assert!(!stored.needs_token());
        for language in ["en", "ja"] {
            let error = resolve_token(args(&[]), language, || Ok(None))
                .err()
                .unwrap();
            let expected = crate::i18n::t(language, "cli.server.runner_join_required", &[]);
            assert_eq!(error.to_string(), expected);
            assert!(expected.contains("guildbotics runner join"));
            assert!(!expected.contains("cli.server."));
        }
        let error = resolve_token(args(&[]), "en", || anyhow::bail!("credential unavailable"))
            .err()
            .unwrap();
        assert_eq!(error.to_string(), "credential unavailable");
    }

    #[test]
    fn the_update_goes_to_the_server_the_runner_claims_from() {
        assert_eq!(
            runner_server(&args(&[]), 7878).unwrap(),
            "http://127.0.0.1:7878"
        );
        assert_eq!(
            runner_server(&args(&["--url", "http://127.0.0.1:9000/"]), 7878).unwrap(),
            "http://127.0.0.1:9000"
        );
        for refused in [
            "http://127.0.0.1:9000/path",
            "ftp://127.0.0.1",
            "http://u:p@host",
        ] {
            assert!(
                runner_server(&args(&["--url", refused]), 7878).is_err(),
                "{refused}"
            );
        }
    }

    #[test]
    fn environment_token_bypasses_the_keychain() {
        if std::env::var_os("RUNNER_TOKEN_TEST_CHILD").is_none() {
            let result = std::process::Command::new(std::env::current_exe().unwrap())
                .args([
                    "--exact",
                    "client::runner::tests::environment_token_bypasses_the_keychain",
                    "--nocapture",
                ])
                .env("RUNNER_TOKEN_TEST_CHILD", "1")
                .env("GUILDBOTICS_RUNNER_TOKEN", "fixture")
                .output()
                .unwrap();
            assert!(
                result.status.success(),
                "{}",
                String::from_utf8_lossy(&result.stderr)
            );
            assert!(String::from_utf8_lossy(&result.stdout).contains("1 passed"));
            return;
        }
        let matches = Cli::command().try_get_matches_from(["runner"]).unwrap();
        let args = Cli::from_arg_matches(&matches).unwrap().args;
        assert!(resolve_token(args, "ja", || panic!("explicit env token wins")).is_ok());
    }

    #[cfg(not(any(
        all(windows, target_arch = "x86_64"),
        all(target_os = "linux", target_arch = "x86_64", target_env = "gnu")
    )))]
    #[tokio::test]
    async fn unsupported_join_explains_the_platform_without_opening_consent() {
        let error = join(|_| panic!("unsupported platform must not connect"))
            .await
            .unwrap_err();
        assert!(error.to_string().contains("Windows x86_64"));
        for language in ["en", "ja"] {
            let message = crate::i18n::t(language, "cli.server.runner_join_unsupported", &[]);
            assert!(message.contains("Windows x86_64"));
            assert!(message.contains("--token"));
            assert!(!message.contains("cli.server."));
        }
    }

    #[test]
    fn linux_accepts_enrollment_and_reports_inaccessible_kvm() {
        assert!(join_platform(false, true, "en", || Ok(())).unwrap());
        for language in ["en", "ja"] {
            let error = join_platform(false, true, language, || {
                Err::<(), _>(std::io::Error::from(std::io::ErrorKind::PermissionDenied))
            })
            .unwrap_err();
            assert!(error.to_string().contains("/dev/kvm"));
            assert!(!error.to_string().contains("cli.server."));
            let linger = crate::i18n::t(language, "cli.server.runner_linger_failed", &[]);
            assert!(linger.contains("loginctl enable-linger"));
            assert!(!linger.contains("cli.server."));
        }
    }

    #[test]
    fn systemd_starts_at_login_and_restarts_without_a_credential() {
        let unit = service_unit(
            Path::new(r#"/home/runner/space 東京 "$%"\guildbotics"#),
            7878,
            Path::new("/home/runner/data $%"),
            Path::new("/home/runner/.guildbotics/runner/guildbotics-runner-7878 %.cred"),
        )
        .unwrap();
        for setting in [
            "After=hub-forward.service",
            "WantedBy=default.target",
            "Restart=always",
            "RestartSec=15",
            r#"Environment="GUILDBOTICS_SERVER_PORT=7878""#,
            r#"Environment="GUILDBOTICS_HOME=/home/runner/data $%%""#,
            r#"ExecStart=/usr/bin/env -- "/home/runner/space 東京 \"$$%%\"\\guildbotics" runner"#,
            "LoadCredentialEncrypted=guildbotics-runner:/home/runner/.guildbotics/runner/guildbotics-runner-7878 %%.cred\n",
        ] {
            assert!(unit.contains(setting), "{setting}");
        }
        assert!(!unit.contains("--token"));
        assert!(!unit.contains("GUILDBOTICS_RUNNER_TOKEN="));
        assert!(!unit.contains("bvt_"));
        let fine = Path::new("/tmp");
        let bad = Path::new("/tmp/bad\npath");
        assert!(service_unit(bad, 7878, fine, fine).is_none());
        assert!(service_unit(fine, 7878, fine, bad).is_none());
    }

    #[test]
    fn the_linux_service_reads_systemd_credentials_and_never_the_keychain() {
        let credentials = tempfile::tempdir().unwrap();
        let keychain = || -> anyhow::Result<Option<String>> { panic!("keychain read") };
        assert_eq!(
            stored(true, Some(credentials.path().into()), keychain).unwrap(),
            None
        );
        assert_eq!(stored(true, None, keychain).unwrap(), None);
        std::fs::write(credentials.path().join(SERVICE), "bvt_fixture\n").unwrap();
        assert_eq!(
            stored(true, Some(credentials.path().into()), keychain).unwrap(),
            Some("bvt_fixture".into())
        );
        assert_eq!(
            stored(false, Some(credentials.path().into()), || Ok(Some(
                "bvt_keychain".into()
            )))
            .unwrap(),
            Some("bvt_keychain".into())
        );
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn the_token_is_encrypted_through_stdin_or_the_reason_is_reported() {
        use std::os::unix::fs::PermissionsExt;
        let temp = tempfile::tempdir().unwrap();
        let program = |name: &str, body: &str| {
            let path = temp.path().join(name);
            std::fs::write(&path, format!("#!/bin/sh\n{body}\n")).unwrap();
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o755)).unwrap();
            path.to_str().unwrap().to_owned()
        };
        let arguments = temp.path().join("arguments");
        let encrypting = program(
            "encrypting",
            &format!(
                "printf '%s ' \"$@\" > '{}'\nprintf 'sealed:'\ncat",
                arguments.display()
            ),
        );
        let sealed = encrypt(&encrypting, b"bvt_fixture", "en").await.unwrap();
        assert_eq!(sealed, b"sealed:bvt_fixture");
        assert_eq!(
            std::fs::read_to_string(&arguments).unwrap().trim(),
            "--user encrypt --name=guildbotics-runner - -"
        );
        let refusing = program("refusing", "echo 'Unknown option --user' >&2\nexit 1");
        for language in ["en", "ja"] {
            let error = encrypt(&refusing, b"probe", language).await.unwrap_err();
            let expected = crate::i18n::t(
                language,
                "cli.server.runner_credential_unavailable",
                &[("reason", "Unknown option --user")],
            );
            assert_eq!(error.to_string(), expected);
            assert!(expected.contains("systemd 256"));
            assert!(!expected.contains("cli.server."));
        }
        let missing = temp.path().join("missing");
        let error = encrypt(missing.to_str().unwrap(), b"probe", "en")
            .await
            .unwrap_err();
        assert!(error.to_string().contains("systemd 256"));
    }

    #[test]
    fn service_is_per_user_persistent_and_has_no_token_argument() {
        let script = service_script(
            Path::new("C:/O'Brien/guildbotics.exe"),
            7878,
            Path::new("C:/RunnerHome"),
        );
        for required in [
            "-AtLogOn",
            "Interactive",
            "Limited",
            "-RestartCount 999",
            "-MultipleInstances IgnoreNew",
            "-ExecutionTimeLimit",
            "-EncodedCommand",
            "Start-ScheduledTask",
            "--headless",
            "-StartWhenAvailable",
        ] {
            assert!(script.contains(required));
        }
        assert!(!script.contains("--token"));
        assert!(!script.contains("GUILDBOTICS_RUNNER_TOKEN"));
        use base64::Engine;
        let encoded = script
            .lines()
            .find_map(|line| line.strip_prefix("$encoded = '"))
            .unwrap()
            .trim_end_matches('\'');
        let bytes = base64::engine::general_purpose::STANDARD
            .decode(encoded)
            .unwrap();
        let words: Vec<u16> = bytes
            .chunks_exact(2)
            .map(|pair| u16::from_le_bytes([pair[0], pair[1]]))
            .collect();
        let supervisor = String::from_utf16(&words).unwrap();
        assert!(supervisor.contains("while ($true)"));
        assert!(supervisor.contains("& $runner runner"));
        assert!(supervisor.contains("Start-Sleep -Seconds 15"));
        assert!(supervisor.contains("catch { }"));
        assert!(supervisor.contains("C:/O''Brien/guildbotics.exe"));
        assert!(supervisor.contains("GUILDBOTICS_SERVER_PORT='7878'"));
        assert!(supervisor.contains("GUILDBOTICS_HOME='C:/RunnerHome'"));
        assert!(!supervisor.contains("exit $LASTEXITCODE"));
        assert!(
            script.find("$observed = @(Get-CimInstance").unwrap()
                < script.find("Stop-ScheduledTask").unwrap()
        );
        assert!(script.contains("-MethodName GetOwnerSid"));
        assert!(script.contains("$live.CreationDate -eq $process.CreationDate"));
        assert!(script.contains("$handles[$key] = $target"));
        assert!(
            script.find("$null = Get-RunnerProcess $process").unwrap()
                < script.find("Stop-ScheduledTask").unwrap()
        );
        assert_eq!(literal("a'b"), "'a''b'");
    }

    #[cfg(windows)]
    #[test]
    fn windows_task_replacement_and_supervisor_execute() {
        let temp = tempfile::tempdir().unwrap();
        let stub = temp.path().join("runner ' 東京.ps1");
        let log = temp.path().join("calls.txt");
        std::fs::write(&stub, "[IO.File]::AppendAllText($env:RUNNER_TEST_LOG, ($args[0] + ':' + $env:GUILDBOTICS_SERVER_PORT + ':' + $env:GUILDBOTICS_HOME + [Environment]::NewLine), [Text.UTF8Encoding]::new($false))\nWrite-Error 'fixture stderr' -ErrorAction Continue\nif ((Get-Content -LiteralPath $env:RUNNER_TEST_LOG).Count -eq 1) { exit 0 }; exit 19\n").unwrap();
        let installer = temp.path().join("install.ps1");
        let root = temp.path().join("home ' 東京");
        std::fs::write(&installer, service_script(&stub, 7878, &root)).unwrap();
        let harness = temp.path().join("harness.ps1");
        std::fs::write(&harness, include_str!("runner-tests.ps1")).unwrap();
        let output = std::process::Command::new("powershell.exe")
            .args([
                "-NoProfile",
                "-NonInteractive",
                "-ExecutionPolicy",
                "Bypass",
                "-File",
            ])
            .arg(&harness)
            .env("RUNNER_TEST_INSTALLER", installer)
            .env("RUNNER_TEST_STUB", &stub)
            .env("RUNNER_TEST_LOG", &log)
            .output()
            .unwrap();
        assert!(
            output.status.success(),
            "{}\n{}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        let calls = std::fs::read_to_string(log).unwrap();
        assert_eq!(calls.lines().count(), 2);
        assert!(
            calls
                .lines()
                .all(|line| line == format!("runner:7878:{}", root.display()))
        );
    }
}
