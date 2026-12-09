//! MicroVM commands, snapshot builds, and private provider sessions.

pub use crate::{Mount, Network};

use std::path::{Path, PathBuf};
use std::time::Duration;

#[cfg(test)]
use gb_vm::Cleanup;
use gb_vm::sdk as microsandbox;
use gb_vm::{IMAGE_LOCK, OwnedVm, STOP_TIMEOUT, owned_boot};
pub use gb_vm::{RUNTIME_VERSION, drain_vms, home, placed_files};
use microsandbox::sandbox::MountBuilder;
use microsandbox::sandbox::exec::ExecOptionsBuilder;
use microsandbox::{ExecEvent, Sandbox};

use crate::{Failure, Sentence};

/// How a microVM GuildBotics boots is named, so a stale one is recognisable.
const NAME_PREFIX: &str = "guildbotics-";
/// Size of an empty directory of the microVM's own: a read-only command's
/// working directory.
const SCRATCH_MIB: u32 = 64;
/// The private HOME also holds bundled tools' extracted code and caches.
/// Keep it in memory along with the credentials.
const PRIVATE_HOME_MIB: u32 = 512;
/// The most of the entry's reply the host reads.
const REPLY_LIMIT: usize = 10 * 1024 * 1024;
/// How long reading a private session's files back may take.
const CAPTURE_TIMEOUT: Duration = Duration::from_secs(90);
/// How long the entry's log is read after its reply: a process the command
/// left running holds it open, and ends with the microVM.
const LOG_DRAIN: Duration = Duration::from_secs(2);
/// How long an interrupted entry has to stop its turn, save its conversation
/// and reply before it is killed: the longest provider interrupt (Codex's
/// `turn/interrupt`, 30 s) and the saves after it fit.
pub const INTERRUPT_GRACE: Duration = Duration::from_secs(60);
/// The signal the entry takes as a request to interrupt its work (SIGTERM in
/// the Linux guest, whatever the host's own numbering).
const INTERRUPT_SIGNAL: i32 = 15;

/// How the host ends a running command before it replies.
#[derive(Clone, Default)]
pub struct Stop {
    /// Kill the entry now.
    pub cancelled: tokio_util::sync::CancellationToken,
    /// Ask the entry to interrupt its work so that a later run resumes it,
    /// and kill it when it has not replied within [`INTERRUPT_GRACE`].
    pub interrupted: tokio_util::sync::CancellationToken,
}

/// What a microVM boots from and with.
pub struct Boot<'a> {
    pub files: Option<std::sync::Arc<crate::run_files::Lease>>,
    pub home: &'a Path,
    pub snapshot: &'a Path,
    pub memory_mib: u32,
    pub cpus: u8,
    pub mounts: &'a [Mount],
    /// Made in the microVM's home before the command starts.
    pub links: &'a [crate::contract::Link],
    pub network: &'a Network,
    pub worktree: Option<&'a crate::worktree::Copy>,
}

/// One process the microVM runs: its program and arguments, where, with
/// what, and what it reads on standard input.
pub struct Process<'a> {
    pub argv: &'a [String],
    pub cwd: &'a str,
    pub env: &'a [(String, String)],
    pub stdin: &'a [u8],
}

pub fn ready(home: &Path) -> Result<(), Failure> {
    #[cfg(feature = "test-support")]
    if double::get(home).is_some() {
        return Ok(());
    }
    gb_vm::ready(home).map_err(|error| match error {
        gb_vm::Readiness::Missing => Failure::Command(Sentence::key(
            "intelligences.agent_environment.runtime.not_installed",
        )),
        gb_vm::Readiness::Version(placed) => Failure::Command(Sentence::Text(format!(
            "The microVM runtime under {} is version '{placed}', not {RUNTIME_VERSION}.",
            home.display(),
        ))),
    })
}

#[cfg(feature = "host")]
pub fn ensure(home: &Path) -> Result<(), Failure> {
    gb_vm::ensure(home).map_err(|error| installation_failure(home, error))?;
    ready(home)
}

pub fn doctor(home: &Path, bundled: &Path) -> Result<(), Failure> {
    gb_vm::install_from(home, bundled).map_err(|error| installation_failure(home, error))?;
    ready(home)
}

fn installation_failure(home: &Path, error: std::io::Error) -> Failure {
    Failure::Command(Sentence::Key(
        "intelligences.agent_environment.runtime.not_placed",
        vec![
            ("home", home.display().to_string()),
            ("error", error.to_string()),
        ],
    ))
}

/// The candidate population shared by the picker, declaration, and startup.
#[cfg(feature = "host")]
pub async fn images(
    home: &Path,
    default: &str,
) -> Result<Vec<(String, String, Option<u64>)>, Failure> {
    ensure(home)?;
    backend(home).await?;
    let mut found = Vec::new();
    let failed = |e: String| {
        Failure::Command(Sentence::Key(
            "intelligences.agent_environment.runtime.images_failed",
            vec![("error", e)],
        ))
    };
    for handle in microsandbox::Image::list()
        .await
        .map_err(|e| failed(e.to_string()))?
    {
        if eligible_image(
            handle.reference(),
            default,
            handle.architecture(),
            crate::image::device_architecture(),
        ) {
            let detail = microsandbox::Image::inspect(handle.reference())
                .await
                .map_err(|e| failed(e.to_string()))?;
            if !eligible_image(
                detail.handle.reference(),
                default,
                detail.handle.architecture(),
                crate::image::device_architecture(),
            ) {
                continue;
            }
            gb_vm::verify_cached_image(&detail.handle)
                .await
                .map_err(failed)?;
            if let Some(config) = detail.config.filter(|c| !c.digest.is_empty()) {
                found.push((
                    handle.reference().to_owned(),
                    config.digest,
                    handle.size_bytes().and_then(|n| u64::try_from(n).ok()),
                ));
            }
        }
    }
    Ok(found)
}

async fn backend(home: &Path) -> Result<(), Failure> {
    gb_vm::backend(home)
        .await
        .map_err(|e| Failure::Runtime(Sentence::Text(e)))
}

/// Import into the local image store, without booting a microVM. Inspect
/// returned handles rather than comparing inventories: reloading a tag is valid.
#[cfg(feature = "host")]
pub async fn load_image(
    home: &Path,
    archive: &Path,
    tag: Option<String>,
) -> Result<Vec<(String, String)>, Sentence> {
    crate::image_archive::validate(archive, crate::image::device_architecture())?;
    ensure(home).map_err(|error| match error {
        Failure::Command(sentence) | Failure::Runtime(sentence) => sentence,
    })?;
    backend(home)
        .await
        .map_err(|e| Sentence::Text(format!("{e:?}")))?;
    let _held = hold(&home.join(IMAGE_LOCK)).await.map_err(Sentence::Text)?;
    let unpacked =
        crate::image_archive::uncompressed(archive).map_err(|e| Sentence::Text(e.to_string()))?;
    let input = unpacked.as_ref().map(|file| file.path()).unwrap_or(archive);
    let handles = gb_vm::load_image(input, tag.into_iter().collect())
        .await
        .map_err(|e| Sentence::Text(format!("{}: {e}", archive.display())))?;
    if handles.is_empty() {
        return Err(Sentence::Text(format!(
            "No image was loaded from {}.",
            archive.display()
        )));
    }
    let mut loaded = Vec::new();
    for handle in handles {
        let reference = handle.reference().to_owned();
        let detail = microsandbox::Image::inspect(&reference)
            .await
            .map_err(|e| Sentence::Text(e.to_string()))?;
        let digest = detail
            .config
            .map(|c| c.digest)
            .filter(|s| !s.is_empty())
            .ok_or_else(|| Sentence::Text(format!("No configuration digest for {reference}")))?;
        loaded.push((reference, digest));
    }
    Ok(loaded)
}

/// Read a custom reference without pulling it or booting a microVM.
#[cfg(feature = "host")]
pub async fn held_image(
    home: &Path,
    reference: &str,
    default: &str,
) -> Result<Option<String>, Failure> {
    Ok(images(home, default)
        .await?
        .into_iter()
        .find(|(name, _, _)| name == reference)
        .map(|(_, digest, _)| digest))
}

#[cfg(feature = "host")]
fn eligible_image(
    reference: &str,
    default: &str,
    architecture: Option<&str>,
    device: &str,
) -> bool {
    reference != default && !reference.contains("@sha256:") && architecture == Some(device)
}

#[cfg(all(test, feature = "host"))]
mod image_tests {
    use super::eligible_image;

    #[test]
    fn only_named_custom_images_for_this_cpu_are_candidates() {
        let default = "node:24.22.1-bookworm";
        assert!(eligible_image(
            "local/agent:1",
            default,
            Some("arm64"),
            "arm64"
        ));
        for (reference, architecture) in [
            (default, Some("arm64")),
            ("local/agent@sha256:abcd", Some("arm64")),
            ("local/agent:1", Some("amd64")),
            ("local/agent:1", None),
        ] {
            assert!(!eligible_image(reference, default, architecture, "arm64"));
        }
    }
}

/// Waits for the lock without occupying a runtime thread, so a cancelled
/// caller stops waiting and shutdown is not held up.
async fn hold(lock: &Path) -> Result<gb_base::files::FileLock, String> {
    tokio::time::timeout(Duration::from_secs(10 * 60), async {
        loop {
            if let Some(held) =
                gb_base::files::FileLock::try_hold(lock).map_err(|e| e.to_string())?
            {
                return Ok(held);
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
    })
    .await
    .map_err(|_| {
        format!(
            "Timed out waiting for the advisory lock at {}.",
            lock.display()
        )
    })?
}
/// Boots while holding `lock`, until the microVM holds its image: a sweep
/// could otherwise remove it. The lock moves into the boot task, so a waiter
/// cancelled after it was taken does not release it while creation goes on,
/// and one cancelled before boots nothing.
async fn boot_holding<T: Send + 'static>(
    lock: &Path,
    boot: impl Future<Output = Result<T, String>> + Send + 'static,
) -> Result<T, String> {
    let held = hold(lock).await?;
    owned_boot(async move {
        let result = boot.await;
        drop(held);
        result
    })
    .await
}

#[cfg(test)]
mod lifecycle_tests {
    use super::*;
    #[tokio::test]
    async fn detached_cleanup_retains_the_artifact_lease_until_shutdown() {
        let root = tempfile::tempdir().unwrap();
        let id = "d".repeat(32);
        let lease = std::sync::Arc::new(crate::run_files::prepare(root.path(), &id).unwrap());
        let kept = lease.clone();
        let (started, entered) = tokio::sync::oneshot::channel();
        let (release, stopped) = tokio::sync::oneshot::channel();
        let cleanup = Cleanup::new(async move {
            let _ = started.send(());
            let _ = stopped.await;
            drop(kept);
        });
        drop(lease);
        assert!(crate::run_files::completed(root.path(), &id).is_err());
        let task = tokio::spawn(cleanup.finish());
        entered.await.unwrap();
        assert!(crate::run_files::completed(root.path(), &id).is_err());
        release.send(()).unwrap();
        task.await.unwrap();
        assert!(crate::run_files::completed(root.path(), &id).is_ok());
    }
    #[tokio::test(flavor = "multi_thread")]
    async fn a_cancelled_boot_keeps_the_image_lock_until_creation_ends() {
        let root = tempfile::tempdir().unwrap();
        let lock = root.path().join(IMAGE_LOCK);
        let (start, started) = tokio::sync::oneshot::channel();
        let (release, released) = tokio::sync::oneshot::channel::<()>();
        let (finish, finished) = tokio::sync::oneshot::channel();
        let free = || gb_base::files::FileLock::try_hold(&lock).unwrap().is_some();
        let loading = gb_base::files::FileLock::try_hold(&lock).unwrap().unwrap();
        let (boots, booted) = tokio::sync::oneshot::channel::<()>();
        let path = lock.clone();
        let waiting = tokio::spawn(async move {
            boot_holding(&path, async move {
                let _ = boots.send(());
                Ok(())
            })
            .await
        });
        tokio::time::sleep(Duration::from_millis(50)).await;
        waiting.abort();
        let _ = waiting.await;
        drop(loading);
        assert!(
            booted.await.is_err(),
            "a build cancelled while waiting boots nothing"
        );
        assert!(free());

        let path = lock.clone();
        let waiter = tokio::spawn(async move {
            boot_holding(&path, async move {
                let _ = start.send(());
                let _ = released.await;
                let _ = finish.send(());
                Ok(())
            })
            .await
        });
        started.await.unwrap();
        waiter.abort();
        let _ = waiter.await;
        assert!(!free(), "a sweep must wait for the detached boot");
        release.send(()).unwrap();
        finished.await.unwrap();
        tokio::time::timeout(Duration::from_secs(1), async {
            while !free() {
                tokio::task::yield_now().await;
            }
        })
        .await
        .expect("the boot releases the lock when creation ends");
    }
    #[tokio::test]
    async fn cancelled_boot_cleans_up_a_vm_that_finishes_starting_later() {
        let (start, started) = tokio::sync::oneshot::channel();
        let (release, released) = tokio::sync::oneshot::channel();
        let (stop, stopped) = tokio::sync::oneshot::channel();
        let waiter = tokio::spawn(owned_boot(async move {
            let _ = start.send(());
            let _ = released.await;
            Cleanup::new(async move {
                let _ = stop.send(());
            })
        }));
        started.await.unwrap();
        waiter.abort();
        let _ = waiter.await;
        release.send(()).unwrap();
        tokio::time::timeout(Duration::from_millis(100), stopped)
            .await
            .unwrap()
            .unwrap();
    }
    #[tokio::test]
    async fn cancellation_runs_cleanup_even_when_shutdown_itself_is_cancelled() {
        for cancel_during_shutdown in [false, true] {
            let (stopped, done) = tokio::sync::oneshot::channel();
            let (release, released) = tokio::sync::oneshot::channel();
            let cleanup = Cleanup::new(async move {
                let _ = released.await;
                let _ = stopped.send(());
            });
            let (started, running) = tokio::sync::oneshot::channel();
            let operation = tokio::spawn(async move {
                let _ = started.send(());
                if cancel_during_shutdown {
                    cleanup.finish().await;
                } else {
                    let _held = cleanup;
                    std::future::pending::<()>().await;
                }
            });
            running.await.unwrap();
            operation.abort();
            let _ = operation.await;
            release.send(()).unwrap();
            tokio::time::timeout(Duration::from_millis(100), done)
                .await
                .unwrap()
                .unwrap();
        }
    }
}

/// How a process ended: what it wrote on standard output up to its first
/// line's end, and its exit code when it was seen to end (-1 otherwise).
pub struct Ended {
    pub reply: Vec<u8>,
    pub code: i32,
}

/// Boots a microVM as `boot` says, runs `process` in it, and stops it,
/// relaying the process' log line by line.
pub async fn run_once(
    boot: &Boot<'_>,
    process: &Process<'_>,
) -> Result<gb_wire::CommandReply, Failure> {
    run_with_capture(
        boot,
        process,
        &crate::guest_process::Channel::new(),
        &Stop::default(),
        || true,
        async |reply| reply,
    )
    .await
}

/// Stand-ins for the microVM in other crates' tests. A machine whose runtime
/// home has one is ready, and its commands run the stand-in, which answers as
/// the guest would, in place of a microVM.
#[cfg(feature = "test-support")]
pub mod double {
    use std::{
        collections::BTreeMap,
        future::Future,
        path::{Path, PathBuf},
        pin::Pin,
        sync::{Arc, LazyLock, Mutex},
    };
    /// What the guest is started with.
    pub struct Guest {
        pub env: Vec<(String, String)>,
        pub stdin: Vec<u8>,
        /// Asks the guest to save its turn and end, as a stopping server does.
        pub interrupted: tokio_util::sync::CancellationToken,
    }
    pub type Run = Arc<
        dyn Fn(
                Guest,
            ) -> Pin<
                Box<dyn Future<Output = Result<gb_wire::CommandReply, crate::Failure>> + Send>,
            > + Send
            + Sync,
    >;
    static INSTALLED: LazyLock<Mutex<BTreeMap<PathBuf, Run>>> = LazyLock::new(Default::default);
    /// Removes the stand-in when dropped.
    pub struct Installed(PathBuf);
    impl Drop for Installed {
        fn drop(&mut self) {
            INSTALLED.lock().unwrap().remove(&self.0);
        }
    }
    /// Stands `run` in for the microVMs of the machine whose data directory is `data`.
    pub fn install(data: &Path, run: Run) -> Installed {
        install_at(&super::home(data), run)
    }
    /// Stands `run` in for the microVMs under the runtime home `home`, as a
    /// runner's: the runtime is ready, holds no disks, builds a snapshot by
    /// making its directory, and removes one by deleting it.
    pub fn install_at(home: &Path, run: Run) -> Installed {
        INSTALLED.lock().unwrap().insert(home.to_owned(), run);
        Installed(home.to_owned())
    }
    pub(crate) fn get(home: &Path) -> Option<Run> {
        INSTALLED.lock().unwrap().get(home).cloned()
    }
}

/// Boots a microVM, runs `process` in it, and ends it once `settle` has taken
/// the command's reply. The microVM runs the host's processes (`channel`)
/// until then: a write the member window accepted before the entry ended
/// still finishes in it.
pub async fn run_with_capture<T>(
    boot: &Boot<'_>,
    process: &Process<'_>,
    channel: &crate::guest_process::Channel,
    stop: &Stop,
    begin_write_back: impl FnOnce() -> bool,
    settle: impl AsyncFnOnce(Result<gb_wire::CommandReply, Failure>) -> Result<T, Failure>,
) -> Result<T, Failure> {
    #[cfg(feature = "test-support")]
    if let Some(run) = double::get(boot.home) {
        // The stand-in runs no host process: dropping the jobs refuses them.
        drop(channel.take().await);
        let reply = run(double::Guest {
            env: process.env.to_vec(),
            stdin: process.stdin.to_vec(),
            interrupted: stop.interrupted.clone(),
        })
        .await;
        begin_write_back();
        return settle(reply).await;
    }
    let cancelled = &stop.cancelled;
    let mut jobs = match channel.take().await {
        Ok(jobs) => jobs,
        Err(error) => return settle(Err(error)).await,
    };
    let sandbox = match create_vm(boot, SCRATCH_MIB).await {
        Ok(sandbox) => sandbox,
        Err(error) => return settle(Err(error)).await,
    };
    let stopped = tokio_util::sync::CancellationToken::new();
    let guest = async {
        loop {
            let job = tokio::select! {
                job=jobs.recv()=>job,
                ()=stopped.cancelled()=>{jobs.close();jobs.recv().await},
            };
            let Some(job) = job else { break };
            let result =
                execute_guest_process(&sandbox, job.process, process.env, job.deadline, cancelled)
                    .await;
            let _ = job.reply.send(result);
        }
    };
    let ran = async {
        // Disable IPv6 before tools use resolvers; the policy and upstreams are IPv4.
        capture(
            &sandbox,
            &[
                "sh".into(),
                "-ec".into(),
                "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6".into(),
            ],
            &[],
            &[],
            1024,
        )
        .await?;
        // A named disk keeps on the host what its files once took until the
        // guest discards the blocks: give back what earlier commands deleted.
        let disks: Vec<String> = boot
            .mounts
            .iter()
            .filter(|mount| mount.volume.is_some() && !mount.readonly)
            .map(|mount| mount.guest.clone())
            .collect();
        if !disks.is_empty() {
            let mut argv = ["sh", "-ec", "for d; do fstrim \"$d\"; done", "sh"]
                .map(String::from)
                .to_vec();
            argv.extend(disks);
            if let Err(error) = capture(&sandbox, &argv, &[], &[], 1024).await {
                tracing::warn!("Discarding the unused blocks of named disks failed: {error:?}");
            }
        }
        for link in boot.links {
            capture(
                &sandbox,
                &["sh".into(), "-ec".into(), link_script(link)],
                &[],
                &[],
                1024,
            )
            .await
            .map_err(|_| {
                Failure::Command(Sentence::Text(format!(
                    "The granted {} cannot be reached as ~/{}: the environment's home already has it",
                    link.target, link.name
                )))
            })?;
        }
        let copied = match boot.worktree {
            None => None,
            Some(copy) => {
                if let Some(upload) = &copy.upload {
                    let input = serde_json::to_vec(&**upload)
                        .map_err(|e| Failure::Command(Sentence::Text(e.to_string())))?;
                    Some(
                        capture(
                            &sandbox,
                            &worktree_argv("receive", copy),
                            &input,
                            process.env,
                            64 * 1024 * 1024,
                        )
                        .await?,
                    )
                } else {
                    let host = copy.host.clone();
                    let excluded = copy.excluded.clone();
                    let manifest = tokio::task::spawn_blocking(move || {
                        gb_base::worktree::list(&host, &excluded)
                    })
                    .await
                    .map_err(|e| Failure::Command(Sentence::Text(e.to_string())))?
                    .map_err(|e| Failure::Command(Sentence::Text(e.to_string())))?;
                    let input = serde_json::to_vec(&manifest)
                        .map_err(|e| Failure::Command(Sentence::Text(e.to_string())))?;
                    Some(
                        capture(
                            &sandbox,
                            &worktree_argv("copy", copy),
                            &input,
                            process.env,
                            64 * 1024 * 1024,
                        )
                        .await?,
                    )
                }
            }
        };
        finish_command(execute(&sandbox, process, stop).await, || async {
            if let (Some(copy), Some(copied)) = (boot.worktree, copied) {
                let changes = capture(
                    &sandbox,
                    &worktree_argv("changes", copy),
                    &copied,
                    process.env,
                    1024 * 1024 * 1024,
                )
                .await?;
                return_worktree(copy, &copied, changes, begin_write_back).await?;
            }
            Ok(())
        })
        .await
    };
    let settled = settle_before_stopping(ran, settle, guest, &stopped).await;
    sandbox.close().await;
    settled
}

async fn return_worktree(
    copy: &crate::worktree::Copy,
    copied: &[u8],
    changes: Vec<u8>,
    begin_write_back: impl FnOnce() -> bool,
) -> Result<(), Failure> {
    if !begin_write_back() {
        return Err(Failure::Command(Sentence::key(
            "app_api.errors.command_cancelled_by_user",
        )));
    }
    if copy.upload.is_some() {
        *copy.returned.0.lock().unwrap() = Some(changes);
        Ok(())
    } else {
        crate::worktree::write_back_async(copy, copied, &changes)
            .await
            .map_err(Failure::Command)
    }
}

/// Settles the command's reply while `guest` still runs the host's
/// processes, and only then ends `guest` (`stopped`).
async fn settle_before_stopping<T>(
    ran: impl Future<Output = Result<gb_wire::CommandReply, Failure>>,
    settle: impl AsyncFnOnce(Result<gb_wire::CommandReply, Failure>) -> Result<T, Failure>,
    guest: impl Future<Output = ()>,
    stopped: &tokio_util::sync::CancellationToken,
) -> Result<T, Failure> {
    let main = async {
        let result = settle(ran.await).await;
        stopped.cancel();
        result
    };
    let (settled, ()) = tokio::join!(main, guest);
    settled
}

fn guest_process_environment(
    base: &[(String, String)],
    overrides: &[(String, String)],
) -> std::collections::BTreeMap<String, String> {
    base.iter().chain(overrides).cloned().collect()
}

#[cfg(all(test, unix))]
mod guest_environment_tests {
    use super::guest_process_environment;

    #[test]
    fn member_process_inherits_home_timezone_and_language_with_explicit_overrides() {
        let base = vec![
            ("HOME".into(), "/guest/member".into()),
            ("TZ".into(), "Asia/Tokyo".into()),
            ("LANGUAGE".into(), "ja".into()),
        ];
        let overrides = vec![("GIT_TERMINAL_PROMPT".into(), "0".into())];
        let env = guest_process_environment(&base, &overrides);
        let output = std::process::Command::new("sh")
            .args([
                "-c",
                r#"printf '%s\n' "$HOME" "$TZ" "$LANGUAGE" "$GIT_TERMINAL_PROMPT"; date +%z"#,
            ])
            .env_clear()
            .env("PATH", std::env::var_os("PATH").unwrap())
            .envs(&env)
            .output()
            .unwrap();
        assert!(output.status.success());
        assert_eq!(
            String::from_utf8(output.stdout).unwrap(),
            "/guest/member\nAsia/Tokyo\nja\n0\n+0900\n"
        );
        let repo = tempfile::tempdir().unwrap();
        for arguments in [
            vec!["init", "-q"],
            vec![
                "-c",
                "user.name=Member",
                "-c",
                "user.email=member@example.test",
                "commit",
                "-q",
                "--allow-empty",
                "-m",
                "environment",
            ],
        ] {
            let result = std::process::Command::new("git")
                .args(arguments)
                .current_dir(repo.path())
                .env_clear()
                .env("PATH", std::env::var_os("PATH").unwrap())
                .envs(&env)
                .output()
                .unwrap();
            assert!(
                result.status.success(),
                "{}",
                String::from_utf8_lossy(&result.stderr)
            );
        }
        let dated = std::process::Command::new("git")
            .args(["log", "-1", "--format=%ai"])
            .current_dir(repo.path())
            .env_clear()
            .env("PATH", std::env::var_os("PATH").unwrap())
            .envs(&env)
            .output()
            .unwrap();
        assert!(dated.status.success());
        assert!(
            String::from_utf8(dated.stdout)
                .unwrap()
                .trim()
                .ends_with("+0900")
        );
        let changed = guest_process_environment(&base, &[("TZ".into(), "UTC".into())]);
        assert_eq!(changed["TZ"], "UTC");
        assert_eq!(changed["HOME"], "/guest/member");
    }
}

/// How to run a process whose whole input is known. The SDK feeds and closes
/// it: closing a pipe here fails at random once a short process has exited,
/// and only the exit says how the process ended.
fn batch(
    options: ExecOptionsBuilder,
    args: &[String],
    cwd: &str,
    env: impl IntoIterator<Item = (String, String)>,
    stdin: impl Into<Vec<u8>>,
) -> ExecOptionsBuilder {
    options
        .args(args.iter().cloned())
        .cwd(cwd)
        .envs(env)
        .stdin_bytes(stdin)
}

fn guest_process_failure(key: &'static str, reason: String) -> Failure {
    tracing::warn!(stage = key, reason, "Guest process failed");
    Failure::Command(Sentence::Key(key, vec![("reason", reason)]))
}

async fn execute_guest_process(
    vm: &Sandbox,
    process: crate::guest_process::Process,
    base_env: &[(String, String)],
    deadline: std::time::Instant,
    cancelled: &tokio_util::sync::CancellationToken,
) -> Result<crate::guest_process::Output, Failure> {
    let (program, args) = process.argv.split_first().expect("validated guest process");
    let fail = guest_process_failure;
    let deadline = tokio::time::Instant::from_std(deadline);
    let start = vm.exec_stream_with(program, |e| {
        batch(
            e,
            args,
            &process.cwd,
            guest_process_environment(base_env, &process.env),
            process.stdin,
        )
    });
    let timed_out = || Failure::Command(Sentence::key("capabilities.member_git.guest_timeout"));
    let closed = || Failure::Command(Sentence::key("capabilities.member_git.guest_closed"));
    let mut handle = tokio::select! {
        biased;
        () = cancelled.cancelled() => return Err(closed()),
        result = tokio::time::timeout_at(deadline, start) => result
            .map_err(|_| timed_out())?
            .map_err(|error| fail("capabilities.member_git.guest_start_failed", error.to_string()))?,
    };
    let reading = read_guest_output(&mut handle, process.limit);
    let result = tokio::select! {
        () = cancelled.cancelled() => Err(closed()),
        result = tokio::time::timeout_at(deadline, reading) => {
            result.unwrap_or_else(|_| Err(timed_out()))
        }
    };
    match result {
        Ok(output) => Ok(output),
        Err(error) => {
            let _ = handle.kill().await;
            let _ = tokio::time::timeout(Duration::from_secs(2), async {
                while let Some(event) = handle.recv().await {
                    if matches!(event, ExecEvent::Exited { .. } | ExecEvent::Failed(_)) {
                        break;
                    }
                }
            })
            .await;
            Err(error)
        }
    }
}

async fn read_guest_output(
    next: &mut impl CommandEvents,
    limit: usize,
) -> Result<crate::guest_process::Output, Failure> {
    let fail = guest_process_failure;
    let mut result = crate::guest_process::Output {
        code: -1,
        stdout: vec![],
        stderr: vec![],
    };
    while let Some(event) = next.next().await {
        match event {
            ExecEvent::Stdout(bytes) => {
                if result.stdout.len() + bytes.len() > limit {
                    return Err(fail(
                        "capabilities.member_git.guest_stdout_limit",
                        limit.to_string(),
                    ));
                }
                result.stdout.extend(bytes);
            }
            ExecEvent::Stderr(bytes) => {
                if result.stderr.len() + bytes.len() > 1 << 24 {
                    return Err(fail(
                        "capabilities.member_git.guest_stderr_limit",
                        (1 << 24).to_string(),
                    ));
                }
                result.stderr.extend(bytes);
            }
            ExecEvent::Exited { code } => {
                if code != 0 {
                    tracing::warn!(code, "Guest process exited unsuccessfully");
                }
                result.code = code;
                return Ok(result);
            }
            ExecEvent::Failed(error) => {
                return Err(fail(
                    "capabilities.member_git.guest_execution_failed",
                    error.message,
                ));
            }
            _ => {}
        }
    }
    Err(fail(
        "capabilities.member_git.guest_stream_closed",
        String::new(),
    ))
}

async fn finish_command<F, Fut>(
    result: Result<Ended, Failure>,
    write_back: F,
) -> Result<gb_wire::CommandReply, Failure>
where
    F: FnOnce() -> Fut,
    Fut: Future<Output = Result<(), Failure>>,
{
    let ended = result?;
    let answer: gb_wire::CommandReply = serde_json::from_slice(&ended.reply).map_err(|_| {
        Failure::Command(Sentence::Key(
            "intelligences.agent_environment.runtime.no_reply",
            vec![("code", ended.code.to_string())],
        ))
    })?;
    if answer.failure.is_none() {
        write_back().await?;
    }
    Ok(answer)
}

#[cfg(test)]
mod command_tests {
    use super::*;

    #[cfg(feature = "host")]
    #[tokio::test]
    async fn cancelling_before_write_back_leaves_the_host_copy_untouched() {
        let root = tempfile::tempdir().unwrap();
        let copy = crate::worktree::Copy::new(
            root.path().to_owned(),
            "/work".into(),
            vec![],
            root.path().join("lock"),
        )
        .unwrap();
        let changes = br#"{"path":"new-file","content":"b2s="}"#.to_vec();
        let cancellation = crate::RunCancellation::default();
        assert!(cancellation.cancel());
        assert!(
            return_worktree(&copy, b"", changes.clone(), || cancellation.finish())
                .await
                .is_err()
        );
        assert!(!root.path().join("new-file").exists());
        let uploaded = crate::worktree::Copy::received(
            "/work".into(),
            std::sync::Arc::new(crate::worktree::transfer::Upload::capture(&copy).unwrap()),
            Default::default(),
        );
        assert!(
            return_worktree(&uploaded, b"", changes.clone(), || cancellation.finish())
                .await
                .is_err()
        );
        assert!(uploaded.returned.0.lock().unwrap().is_none());

        let cancellation = crate::RunCancellation::default();
        return_worktree(&copy, b"", changes, || {
            assert!(cancellation.finish());
            assert!(!cancellation.cancel());
            true
        })
        .await
        .unwrap();
        assert_eq!(std::fs::read(root.path().join("new-file")).unwrap(), b"ok");
    }

    #[tokio::test]
    async fn only_successful_command_replies_write_back() {
        let temp = tempfile::tempdir().unwrap();
        let file = temp.path().join("host-file");
        let success = br#"{"result":"ok","text_output":"done","failure":null}"#;
        let failure = br#"{"failure":{"command":true,"type":"CommandError","message":"failed"}}"#;
        let mut results = vec![
            Ok(Ended {
                reply: success.to_vec(),
                code: 0,
            }),
            Ok(Ended {
                reply: failure.to_vec(),
                code: 0,
            }),
            Ok(Ended {
                reply: b"not JSON".to_vec(),
                code: 1,
            }),
            Ok(Ended {
                reply: vec![],
                code: 1,
            }),
        ];
        for key in ["exec_failed", "reply_too_large"] {
            results.push(Err(Failure::Command(Sentence::Text(key.into()))));
        }
        for (index, result) in results.into_iter().enumerate() {
            std::fs::write(&file, b"original").unwrap();
            let reply = finish_command(result, || async {
                std::fs::write(&file, b"changed").unwrap();
                Ok(())
            })
            .await;
            assert_eq!(
                std::fs::read(&file).unwrap(),
                if index == 0 {
                    b"changed".as_slice()
                } else {
                    b"original".as_slice()
                },
                "case {index}"
            );
            match index {
                0 => assert_eq!(reply.unwrap().text_output, "done"),
                1 => assert_eq!(reply.unwrap().failure.unwrap().message, "failed"),
                _ => assert!(reply.is_err()),
            }
        }
    }
}

async fn execute(sandbox: &Sandbox, process: &Process<'_>, stop: &Stop) -> Result<Ended, Failure> {
    let (program, args) = process.argv.split_first().expect("a program");
    let exec_failed = |error: String| {
        Failure::Command(Sentence::Key(
            "intelligences.agent_environment.runtime.exec_failed",
            vec![("command", program.clone()), ("error", error)],
        ))
    };
    let mut handle = sandbox
        .exec_stream_with(program, |e| {
            batch(
                e,
                args,
                process.cwd,
                process.env.iter().cloned(),
                process.stdin,
            )
        })
        .await
        .map_err(|e| exec_failed(e.to_string()))?;
    let control = handle.control();
    let interrupt = async || {
        if let Err(error) = control.signal(INTERRUPT_SIGNAL).await {
            tracing::warn!("The command's entry could not be asked to interrupt: {error}");
        }
    };
    if let Some(result) =
        await_reply(&mut handle, exec_failed, stop, INTERRUPT_GRACE, interrupt).await
    {
        return result;
    }
    let _ = handle.kill().await;
    let _ = tokio::time::timeout(STOP_TIMEOUT, async {
        while let Some(event) = handle.recv().await {
            if matches!(event, ExecEvent::Exited { .. } | ExecEvent::Failed(_)) {
                break;
            }
        }
    })
    .await;
    Err(Failure::Command(Sentence::key(
        "cli.server.member_runner_interrupted",
    )))
}

/// Reads the entry's reply until `stop` ends the wait for it: cancellation at
/// once, an interrupt once the entry, asked through `interrupt`, has not
/// replied within `grace`. `None` when the wait ended without a reply.
async fn await_reply(
    events: &mut impl CommandEvents,
    exec_failed: impl Fn(String) -> Failure,
    stop: &Stop,
    grace: Duration,
    interrupt: impl AsyncFnOnce(),
) -> Option<Result<Ended, Failure>> {
    let reading = read_command_reply(events, exec_failed);
    tokio::pin!(reading);
    let interrupted = async {
        stop.interrupted.cancelled().await;
        interrupt().await;
        tokio::time::sleep(grace).await;
    };
    tokio::select! {
        biased;
        () = stop.cancelled.cancelled() => None,
        result = &mut reading => Some(result),
        () = interrupted => None,
    }
}

trait CommandEvents: Send {
    fn next(&mut self) -> impl Future<Output = Option<ExecEvent>> + Send;
}
impl CommandEvents for microsandbox::ExecHandle {
    fn next(&mut self) -> impl Future<Output = Option<ExecEvent>> + Send {
        self.recv()
    }
}
#[cfg(test)]
impl CommandEvents for tokio::sync::mpsc::UnboundedReceiver<ExecEvent> {
    fn next(&mut self) -> impl Future<Output = Option<ExecEvent>> + Send {
        self.recv()
    }
}
async fn read_command_reply(
    next: &mut impl CommandEvents,
    exec_failed: impl Fn(String) -> Failure,
) -> Result<Ended, Failure> {
    let mut reply = Vec::new();
    let mut log = Log::default();
    let mut code = -1;
    while !reply.ends_with(b"\n") {
        match next.next().await {
            Some(ExecEvent::Stdout(data)) => {
                let end = data
                    .iter()
                    .position(|b| *b == b'\n')
                    .map_or(data.len(), |i| i + 1);
                reply.extend_from_slice(&data[..end]);
                if reply.len() > REPLY_LIMIT {
                    return Err(Failure::Command(Sentence::key(
                        "intelligences.agent_environment.runtime.reply_too_large",
                    )));
                }
            }
            Some(ExecEvent::Stderr(data)) => log.feed(&data),
            Some(ExecEvent::Exited { code: exited }) => {
                code = exited;
                break;
            }
            Some(ExecEvent::Failed(failed)) => return Err(exec_failed(failed.message)),
            Some(_) => {}
            None => break,
        }
    }
    // The reply is the first line; what follows it is the log's alone.
    if let Some(end) = reply.iter().position(|b| *b == b'\n') {
        reply.truncate(end + 1);
        let _ = tokio::time::timeout(LOG_DRAIN, async {
            while let Some(event) = next.next().await {
                match event {
                    ExecEvent::Stderr(data) => log.feed(&data),
                    ExecEvent::Exited { code: exited } => {
                        code = exited;
                        break;
                    }
                    ExecEvent::Failed(_) => break,
                    _ => {}
                }
            }
        })
        .await;
    }
    log.flush();
    Ok(Ended { reply, code })
}

#[cfg(test)]
mod stream_tests {
    use super::*;
    async fn read(events: Vec<ExecEvent>, leave_open: bool) -> Result<Ended, Failure> {
        let (send, mut receive) = tokio::sync::mpsc::unbounded_channel();
        for event in events {
            send.send(event).unwrap();
        }
        let held = leave_open.then_some(send);
        let answer =
            read_command_reply(&mut receive, |e| Failure::Command(Sentence::Text(e))).await;
        drop(held);
        answer
    }
    #[tokio::test]
    async fn reply_is_framed_across_chunks_and_background_output_does_not_hold_it_open() {
        let ended = tokio::time::timeout(
            Duration::from_secs(3),
            read(
                vec![
                    ExecEvent::Stdout(b"{\"text_output\":".to_vec().into()),
                    ExecEvent::Stdout(b"\"done\"}\nbackground output".to_vec().into()),
                ],
                true,
            ),
        )
        .await
        .unwrap()
        .unwrap();
        assert_eq!(ended.reply, b"{\"text_output\":\"done\"}\n");
        assert_eq!(ended.code, -1);
    }
    /// The entry's events, kept open so that only the stop ends the wait.
    fn entry_events() -> (
        tokio::sync::mpsc::UnboundedSender<ExecEvent>,
        tokio::sync::mpsc::UnboundedReceiver<ExecEvent>,
    ) {
        tokio::sync::mpsc::unbounded_channel()
    }

    #[tokio::test(start_paused = true)]
    async fn an_interrupted_entry_is_signalled_and_its_reply_within_the_grace_is_kept() {
        let (send, mut receive) = entry_events();
        let stop = Stop::default();
        stop.interrupted.cancel();
        let signalled = std::sync::atomic::AtomicBool::new(false);
        let reply = await_reply(
            &mut receive,
            |e| Failure::Command(Sentence::Text(e)),
            &stop,
            Duration::from_secs(60),
            async || {
                signalled.store(true, std::sync::atomic::Ordering::SeqCst);
                // The entry stops its turn, saves it, and replies in time.
                send.send(ExecEvent::Stdout(
                    b"{\"text_output\":\"\"}\n".to_vec().into(),
                ))
                .unwrap();
            },
        )
        .await;
        assert!(signalled.load(std::sync::atomic::Ordering::SeqCst));
        assert_eq!(
            reply.unwrap().unwrap().reply,
            b"{\"text_output\":\"\"}\n".to_vec()
        );
    }

    #[tokio::test(start_paused = true)]
    async fn an_interrupted_entry_that_does_not_reply_is_given_up_after_the_grace() {
        let (_send, mut receive) = entry_events();
        let stop = Stop::default();
        stop.interrupted.cancel();
        let started = tokio::time::Instant::now();
        let reply = await_reply(
            &mut receive,
            |e| Failure::Command(Sentence::Text(e)),
            &stop,
            Duration::from_secs(60),
            async || {},
        )
        .await;
        assert!(reply.is_none());
        assert_eq!(started.elapsed(), Duration::from_secs(60));
    }

    #[tokio::test(start_paused = true)]
    async fn cancellation_ends_the_wait_at_once_without_asking_the_entry() {
        let (_send, mut receive) = entry_events();
        let stop = Stop::default();
        let started = tokio::time::Instant::now();
        let cancel = stop.cancelled.clone();
        let reply = await_reply(
            &mut receive,
            |e| Failure::Command(Sentence::Text(e)),
            &stop,
            Duration::from_secs(60),
            async || panic!("a cancelled entry is not asked to interrupt"),
        );
        let (reply, ()) = tokio::join!(reply, async move {
            tokio::time::sleep(Duration::from_secs(5)).await;
            cancel.cancel();
        });
        assert!(reply.is_none());
        assert_eq!(started.elapsed(), Duration::from_secs(5));
    }

    #[tokio::test(start_paused = true)]
    async fn an_entry_that_is_not_interrupted_is_waited_for() {
        let (send, mut receive) = entry_events();
        let stop = Stop::default();
        let reply = await_reply(
            &mut receive,
            |e| Failure::Command(Sentence::Text(e)),
            &stop,
            Duration::from_secs(60),
            async || panic!("nothing asked the entry to interrupt"),
        );
        let (reply, ()) = tokio::join!(reply, async move {
            tokio::time::sleep(Duration::from_secs(3600)).await;
            send.send(ExecEvent::Stdout(b"{}\n".to_vec().into()))
                .unwrap();
        });
        assert_eq!(reply.unwrap().unwrap().reply, b"{}\n".to_vec());
    }

    #[tokio::test]
    async fn worktree_capture_refuses_failed_exits_and_oversized_output() {
        for (events, limit, expected) in [
            (
                vec![
                    ExecEvent::Stdout(b"1234".to_vec().into()),
                    ExecEvent::Exited { code: 0 },
                ],
                3,
                "Worktree output exceeds its limit",
            ),
            (
                vec![ExecEvent::Exited { code: 9 }],
                10,
                "copy exited with 9",
            ),
            (vec![], 10, "copy exited with -1"),
        ] {
            let (send, mut receive) = tokio::sync::mpsc::unbounded_channel();
            for event in events {
                send.send(event).unwrap();
            }
            drop(send);
            assert_eq!(
                capture_events(&mut receive, "copy", limit)
                    .await
                    .unwrap_err(),
                Failure::Command(Sentence::Text(expected.into()))
            );
        }
    }
    #[test]
    fn runtime_installation_errors_name_the_target_and_missing_bundle_is_refused() {
        let root = tempfile::tempdir().unwrap();
        let bundle = root.path().join("bundle");
        assert!(doctor(&root.path().join("home"), &bundle).is_err());
        for path in placed_files(&bundle) {
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            std::fs::write(path, b"bundled runtime").unwrap();
        }
        let invalid = root.path().join("not-a-directory");
        std::fs::write(&invalid, b"file").unwrap();
        let error = doctor(&invalid, &bundle).unwrap_err();
        let Failure::Command(Sentence::Key(key, parameters)) = error else {
            panic!("Unexpected runtime installation error: {error:?}");
        };
        assert_eq!(key, "intelligences.agent_environment.runtime.not_placed");
        assert!(parameters.contains(&("home", invalid.display().to_string())));
        let home = root.path().join("home");
        doctor(&home, &bundle).unwrap();
        std::fs::write(home.join("version"), "old-version").unwrap();
        assert!(ready(&home).is_err());
        doctor(&home, &bundle).unwrap();
        assert!(ready(&home).is_ok());
    }
    #[tokio::test]
    async fn oversized_replies_fail_and_missing_replies_keep_the_exit_code() {
        assert!(matches!(
            read(
                vec![ExecEvent::Stdout(vec![b'x'; REPLY_LIMIT + 1].into())],
                false
            )
            .await,
            Err(Failure::Command(Sentence::Key(
                "intelligences.agent_environment.runtime.reply_too_large",
                _
            )))
        ));
        let ended = read(vec![ExecEvent::Exited { code: 17 }], false)
            .await
            .unwrap();
        assert_eq!(ended.code, 17);
        assert!(ended.reply.is_empty());
    }
}

/// What the entry logs, relayed line by line at its own level; a line that
/// names none (a traceback's) goes at the level of the one before.
#[derive(Default)]
struct Log {
    pending: Vec<u8>,
    level: Level,
}

#[derive(Default, Clone, Copy)]
enum Level {
    Debug,
    #[default]
    Info,
    Warning,
    Error,
}

/// The most of one line the log keeps.
const MAX_LOG_LINE: usize = 1 << 14;

impl Log {
    /// Logs every line `data` ends; of each, only its first
    /// [`MAX_LOG_LINE`] bytes.
    fn feed(&mut self, data: &[u8]) {
        self.pending.extend_from_slice(data);
        while let Some(end) = self.pending.iter().position(|b| *b == b'\n') {
            let line: Vec<u8> = self.pending.drain(..=end).collect();
            self.line(&line[..line.len().min(MAX_LOG_LINE)]);
        }
        self.pending.truncate(MAX_LOG_LINE);
    }

    fn flush(&mut self) {
        let line = std::mem::take(&mut self.pending);
        self.line(&line);
    }

    fn line(&mut self, line: &[u8]) {
        let text = String::from_utf8_lossy(line);
        let mut text = text.trim_end();
        if let Some((name, rest)) = text.split_once(' ') {
            let named = match name {
                "DEBUG" => Some(Level::Debug),
                "INFO" => Some(Level::Info),
                "WARNING" => Some(Level::Warning),
                "ERROR" | "CRITICAL" => Some(Level::Error),
                _ => None,
            };
            if let Some(level) = named {
                self.level = level;
                text = rest;
            }
        }
        if text.is_empty() {
            return;
        }
        match self.level {
            Level::Debug => tracing::debug!("{text}"),
            Level::Info => tracing::info!("{text}"),
            Level::Warning => tracing::warn!("{text}"),
            Level::Error => tracing::error!("{text}"),
        }
    }
}

impl Network {
    pub fn policy(&self) -> Result<microsandbox::NetworkPolicy, String> {
        use serde_json::json;
        let rule = |dest: serde_json::Value,
                    protocols: Vec<&str>,
                    ports: Vec<serde_json::Value>| json!({"direction":"egress","action":"allow","destination":dest,"protocols":protocols,"ports":ports});
        let mut rules = vec![rule(
            json!({"group":"host"}),
            vec!["udp", "tcp"],
            vec![json!({"start":53,"end":53})],
        )];
        for port in &self.host_ports {
            rules.push(rule(
                json!({"group":"host"}),
                vec!["tcp"],
                vec![json!({"start":port,"end":port})],
            ));
        }
        for domain in &self.domains {
            let dest = if let Some(suffix) = domain.strip_prefix("*.") {
                json!({"domain_suffix":suffix})
            } else {
                json!({"domain":domain})
            };
            rules.push(rule(dest, vec![], vec![]));
        }
        if self.local_network {
            for group in ["host", "private"] {
                rules.push(rule(json!({"group":group}), vec![], vec![]));
            }
        }
        serde_json::from_value(json!({"default_egress":if self.unrestricted{"allow"}else{"deny"},"default_ingress":"deny","rules":rules})).map_err(|e|e.to_string())
    }
}

#[cfg(test)]
mod network_tests {
    use super::*;
    #[test]
    fn closed_local_and_unrestricted_policies_allow_only_the_named_egress() {
        let network = Network {
            domains: vec!["api.example.test".into(), "*.assets.example.test".into()],
            host_ports: vec![3456],
            ..Default::default()
        };
        let value = serde_json::to_value(network.policy().unwrap()).unwrap();
        assert_eq!(value["default_egress"], "deny");
        assert_eq!(value["default_ingress"], "deny");
        let rules = value["rules"].as_array().unwrap();
        assert_eq!(rules.len(), 4);
        assert!(
            rules
                .iter()
                .all(|r| r["direction"] == "egress" && r["action"] == "allow")
        );
        assert_eq!(rules[0]["destination"], serde_json::json!({"group":"host"}));
        assert_eq!(
            rules[0]["ports"],
            serde_json::json!([{"start":53,"end":53}])
        );
        assert_eq!(
            rules[1]["ports"],
            serde_json::json!([{"start":3456,"end":3456}])
        );
        assert_eq!(
            rules[2]["destination"],
            serde_json::json!({"domain":"api.example.test"})
        );
        assert_eq!(
            rules[3]["destination"],
            serde_json::json!({"domain_suffix":"assets.example.test"})
        );
        let local = serde_json::to_value(
            Network {
                local_network: true,
                ..network.clone()
            }
            .policy()
            .unwrap(),
        )
        .unwrap();
        assert_eq!(local["rules"].as_array().unwrap().len(), 6);
        assert_eq!(
            local["rules"][5]["destination"],
            serde_json::json!({"group":"private"})
        );
        let unrestricted = serde_json::to_value(
            Network {
                unrestricted: true,
                ..network
            }
            .policy()
            .unwrap(),
        )
        .unwrap();
        assert_eq!(unrestricted["default_egress"], "allow");
        assert_eq!(unrestricted["default_ingress"], "deny");
    }
}

/// Build from a named image, stream each step, then snapshot the stopped VM.
pub struct Build<'a> {
    pub home: &'a Path,
    pub directory: &'a Path,
    pub recipe: &'a crate::recipe::Recipe,
    pub image: &'a str,
    pub expected_image_digest: Option<&'a str>,
    pub pull: bool,
    pub resources: gb_config::agent_environment::Resources,
    pub nameservers: &'a [String],
}

fn build_builder(
    builder: microsandbox::sandbox::SandboxBuilder,
    image: &str,
    pull: bool,
    resources: gb_config::agent_environment::Resources,
    nameservers: &[String],
) -> Result<microsandbox::sandbox::SandboxBuilder, String> {
    let policy = Network {
        unrestricted: true,
        ..Default::default()
    }
    .policy()?;
    let addresses = nameservers
        .iter()
        .map(|s| s.parse::<std::net::IpAddr>())
        .collect::<Result<Vec<_>, _>>()
        .map_err(|e| e.to_string())?;
    Ok(builder
        .replace()
        .image(image)
        .registry(|r| r.auth(microsandbox::RegistryAuth::Anonymous))
        .pull_policy(if pull {
            microsandbox::sandbox::PullPolicy::IfMissing
        } else {
            microsandbox::sandbox::PullPolicy::Never
        })
        .memory(resources.memory_mib)
        .cpus(resources.cpus)
        .workdir("/")
        .network(|n| n.policy(policy).dns(|d| d.nameservers(addresses))))
}

async fn built_recipe_name<F, Fut>(
    recipe: &crate::recipe::Recipe,
    pull: bool,
    manifest: &str,
    images: Vec<(String, String)>,
    mut inspect: F,
) -> Result<String, String>
where
    F: FnMut(String) -> Fut,
    Fut: Future<Output = Result<(Option<String>, Option<String>), String>>,
{
    let mut held = None;
    for (reference, listed_manifest) in images {
        if listed_manifest != manifest {
            continue;
        }
        let (inspected_manifest, digest) = inspect(reference).await?;
        if inspected_manifest.as_deref() == Some(manifest) {
            held = digest;
        }
        if held.is_some() {
            break;
        }
    }
    if !pull && held.is_none() {
        return Err("The image actually used for this build cannot be identified".into());
    }
    Ok(recipe.name(if pull { None } else { held.as_deref() }))
}

async fn run_recipe<Run, Ran, Stop, Stopped, Save, Saved>(
    recipe: &crate::recipe::Recipe,
    on_line: impl Fn(&str),
    mut run: Run,
    stop: Stop,
    save: Save,
) -> Result<PathBuf, String>
where
    Run: FnMut(String) -> Ran,
    Ran: Future<Output = Result<i32, String>>,
    Stop: FnOnce() -> Stopped,
    Stopped: Future<Output = Result<(), String>>,
    Save: FnOnce() -> Saved,
    Saved: Future<Output = Result<PathBuf, String>>,
{
    if run("echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6".into()).await? != 0 {
        return Err("Cannot disable guest IPv6".into());
    }
    for step in &recipe.steps {
        on_line(&format!("[{}]", step.label));
        let code = run(step.script.clone()).await?;
        if code != 0 {
            return Err(format!("Build step {} exited with {code}", step.label));
        }
    }
    stop().await?;
    save().await
}

fn build_vm_prefix(directory: &Path) -> Result<String, String> {
    use sha2::{Digest, Sha256};
    let directory = directory.canonicalize().map_err(|e| e.to_string())?;
    let digest: String = Sha256::digest(directory.as_os_str().as_encoded_bytes())
        .iter()
        .map(|byte| format!("{byte:02x}"))
        .collect();
    Ok(format!("guildbotics-build-{}-", &digest[..16]))
}

fn build_vm_name(prefix: &str) -> String {
    format!("{prefix}{}", uuid::Uuid::new_v4().simple())
}

async fn reclaim_build_objects<T, F, Fut>(
    prefix: &str,
    objects: impl IntoIterator<Item = (String, T)>,
    mut remove: F,
) -> Result<(), String>
where
    F: FnMut(T) -> Fut,
    Fut: Future<Output = Result<(), String>>,
{
    for (name, object) in objects {
        if name.strip_prefix(prefix).is_some_and(|generation| {
            let generation = generation.strip_suffix("-0").unwrap_or(generation);
            generation.len() == 32
                && generation
                    .bytes()
                    .all(|byte| byte.is_ascii_hexdigit() && !byte.is_ascii_uppercase())
        }) {
            remove(object).await?;
        }
    }
    Ok(())
}

async fn reclaim_build_pages<T, List, Listed, Remove, Removed>(
    prefix: &str,
    mut list: List,
    mut remove: Remove,
) -> Result<(), String>
where
    List: FnMut(Option<String>) -> Listed,
    Listed: Future<Output = Result<(Vec<(String, T)>, Option<String>), String>>,
    Remove: FnMut(T) -> Removed,
    Removed: Future<Output = Result<(), String>>,
{
    let mut cursor = None;
    loop {
        let (objects, next) = list(cursor).await?;
        reclaim_build_objects(prefix, objects, &mut remove).await?;
        cursor = next;
        if cursor.is_none() {
            return Ok(());
        }
    }
}

/// The caller holds the workspace build lock. Generations keep retired cleanup
/// from addressing a replacement; the workspace prefix makes crashes reclaimable.
async fn reclaim_build_vms(prefix: &str) -> Result<(), String> {
    reclaim_build_pages(
        prefix,
        |cursor| async move {
            let page = Sandbox::list_with(|list| match cursor {
                Some(cursor) => list.cursor(cursor),
                None => list,
            })
            .await
            .map_err(|e| e.to_string())?;
            Ok((
                page.sandboxes
                    .into_iter()
                    .map(|vm| (vm.name().to_owned(), vm))
                    .collect(),
                page.next_cursor,
            ))
        },
        |vm: microsandbox::sandbox::SandboxHandle| async move {
            match vm.destroy().await {
                Ok(()) | Err(microsandbox::MicrosandboxError::SandboxNotFound(_)) => Ok(()),
                Err(e) => Err(e.to_string()),
            }
        },
    )
    .await?;
    let volumes = microsandbox::Volume::list()
        .await
        .map_err(|e| e.to_string())?;
    reclaim_build_objects(
        prefix,
        volumes
            .into_iter()
            .map(|disk| (disk.name().to_owned(), disk)),
        |disk| async move {
            match gb_vm::remove_retired_volume(disk.name()).await {
                Ok(()) | Err(microsandbox::MicrosandboxError::VolumeNotFound(_)) => Ok(()),
                Err(e) => Err(e.to_string()),
            }
        },
    )
    .await
}

pub(crate) async fn build_lifecycle<T, Booting, Run, Ran, Close, Closed>(
    boot: Booting,
    cancelled: tokio_util::sync::CancellationToken,
    run: Run,
) -> Result<PathBuf, String>
where
    Booting: Future<Output = Result<(T, Close), String>>,
    Run: FnOnce(T) -> Ran,
    Ran: Future<Output = Result<PathBuf, String>>,
    Close: FnOnce() -> Closed,
    Closed: Future<Output = ()>,
{
    // Owned boot and cleanup tasks survive this waiter; each build has its own VM.
    let (vm, close) = tokio::select! {
        biased;
        _ = cancelled.cancelled() => return Err("Environment build cancelled".into()),
        result = boot => result?,
    };
    let result = tokio::select! {
        biased;
        _ = cancelled.cancelled() => Err("Environment build cancelled".into()),
        result = run(vm) => result,
    };
    tokio::select! {
        biased;
        _ = cancelled.cancelled() => Err("Environment build cancelled".into()),
        _ = close() => result,
    }
}

pub async fn build_snapshot(
    plan: Build<'_>,
    on_line: impl Fn(&str),
    cancelled: tokio_util::sync::CancellationToken,
) -> Result<PathBuf, String> {
    let Build {
        home,
        directory,
        recipe,
        image,
        expected_image_digest,
        pull,
        resources,
        nameservers,
    } = plan;
    #[cfg(feature = "test-support")]
    if double::get(home).is_some() {
        let path = directory.join(recipe.name(expected_image_digest));
        std::fs::create_dir_all(&path).map_err(|e| e.to_string())?;
        return Ok(path);
    }
    tokio::select! {
        biased;
        _ = cancelled.cancelled() => return Err("Environment build cancelled".into()),
        result = backend(home) => result.map_err(|e| format!("{e:?}"))?,
    }
    let prefix = build_vm_prefix(directory)?;
    let vm_name = build_vm_name(&prefix);
    let builder = build_builder(
        Sandbox::builder(&vm_name),
        image,
        pull,
        resources,
        nameservers,
    )?;
    let images = home.join(IMAGE_LOCK);
    let expected = expected_image_digest.map(|digest| (image.to_owned(), digest.to_owned()));
    // The SDK futures make debug-build poll frames too large for a worker's
    // stack if they are stored inline across the lifecycle's selects.
    let boot = Box::pin(async move {
        Box::pin(reclaim_build_vms(&prefix)).await?;
        let vm = boot_holding(&images, async move {
            if let Some((reference, expected)) = expected {
                let held = microsandbox::Image::inspect(&reference)
                    .await
                    .map_err(|e| e.to_string())?;
                gb_vm::verify_cached_image(&held.handle).await?;
                if held.handle.architecture() != Some(crate::image::device_architecture())
                    || held.config.is_none_or(|config| config.digest != expected)
                {
                    return Err(format!("The cached image {reference} changed before boot"));
                }
            }
            Box::pin(OwnedVm::start(builder, ()))
                .await
                .map_err(|e| e.to_string())
        })
        .await?;
        let (sandbox, cleanup) = vm.into_parts();
        Ok((sandbox, move || cleanup.finish()))
    });
    let run = |guest: Sandbox| async move {
        let built = serde_json::to_value(guest.config()).map_err(|e| e.to_string())?;
        let manifest = built["manifest_digest"]
            .as_str()
            .ok_or("Build VM has no image manifest")?;
        let images = microsandbox::Image::list()
            .await
            .map_err(|e| e.to_string())?
            .into_iter()
            .filter_map(|handle| {
                Some((
                    handle.reference().to_owned(),
                    handle.manifest_digest()?.to_owned(),
                ))
            })
            .collect();
        let name = built_recipe_name(recipe, pull, manifest, images, |reference| async move {
            let detail = microsandbox::Image::inspect(&reference)
                .await
                .map_err(|e| e.to_string())?;
            Ok((
                detail.handle.manifest_digest().map(str::to_owned),
                detail.config.map(|c| c.digest),
            ))
        })
        .await?;
        if expected_image_digest.is_some_and(|digest| name != recipe.name(Some(digest))) {
            return Err("The build VM did not start from the declared image".into());
        }
        let guest = &guest;
        let output = &on_line;
        run_recipe(
            recipe,
            &on_line,
            |script| async move {
                let mut stream = guest
                    .exec_stream_with("sh", |e| {
                        e.args(["-ec", script.as_str()])
                            .env("HOME", crate::GUEST_HOME)
                            .env("DEBIAN_FRONTEND", "noninteractive")
                    })
                    .await
                    .map_err(|e| e.to_string())?;
                while let Some(event) = stream.recv().await {
                    match event {
                        ExecEvent::Stdout(bytes) | ExecEvent::Stderr(bytes) => {
                            output(&String::from_utf8_lossy(&bytes))
                        }
                        ExecEvent::Exited { code } => return Ok(code),
                        ExecEvent::Failed(error) => return Err(error.message),
                        _ => {}
                    }
                }
                Ok(-1)
            },
            || async {
                guest
                    .stop_with_timeout(STOP_TIMEOUT)
                    .await
                    .map_err(|e| e.to_string())
            },
            || capture_snapshot(directory, &name, &vm_name),
        )
        .await
    };
    build_lifecycle(boot, cancelled, |guest| Box::pin(run(guest))).await
}

#[cfg(test)]
mod build_tests {
    use super::*;
    fn recipe() -> crate::recipe::Recipe {
        crate::recipe::Recipe {
            image: "base:1".into(),
            steps: vec![
                crate::recipe::Step {
                    label: "first".into(),
                    script: "first script".into(),
                },
                crate::recipe::Step {
                    label: "second".into(),
                    script: "second script".into(),
                },
            ],
        }
    }
    // This fixture installs the runtime embedded in Hub builds.
    #[cfg(feature = "host")]
    #[tokio::test(flavor = "multi_thread", worker_threads = 1)]
    async fn a_snapshot_build_can_report_a_missing_local_image_on_a_worker() {
        let workspace = if cfg!(unix) {
            tempfile::tempdir_in("/tmp")
        } else {
            tempfile::tempdir()
        }
        .unwrap();
        let home = workspace.path().join("runtime");
        gb_vm::ensure(&home).unwrap();
        let recipe = recipe();
        let missing = "local/missing-stack-fixture:1";
        let result = crate::snapshot::build(
            workspace.path(),
            &recipe.name(None),
            "snapshot build timed out".into(),
            move |directory, cancelled| async move {
                Box::pin(build_snapshot(
                    Build {
                        home: &home,
                        directory: &directory,
                        recipe: &recipe,
                        image: missing,
                        expected_image_digest: None,
                        pull: false,
                        resources: gb_config::agent_environment::Resources {
                            memory_mib: 512,
                            cpus: 1,
                        },
                        nameservers: &[],
                    },
                    |_| {},
                    cancelled,
                ))
                .await
            },
        )
        .await;
        let error = result.unwrap_err();
        assert!(error.contains(missing), "{error}");
    }
    #[tokio::test]
    async fn next_build_reclaims_its_crashed_generations_and_disks_across_all_pages() {
        let first = tempfile::tempdir().unwrap();
        let sibling = tempfile::tempdir().unwrap();
        let prefix = build_vm_prefix(first.path()).unwrap();
        assert_eq!(prefix, build_vm_prefix(&first.path().join(".")).unwrap());
        let other_prefix = build_vm_prefix(sibling.path()).unwrap();
        assert_ne!(prefix, other_prefix);
        let old = build_vm_name(&prefix);
        let sibling_vm = build_vm_name(&other_prefix);
        let older = build_vm_name(&prefix);
        let mut pages = std::collections::VecDeque::from([
            (
                None,
                vec![
                    (sibling_vm.clone(), sibling_vm.clone()),
                    (format!("{prefix}unrelated"), "unrelated".into()),
                ],
                Some("next".into()),
            ),
            (
                Some("next".into()),
                vec![(old.clone(), old.clone())],
                Some("last".into()),
            ),
            (
                Some("last".into()),
                vec![(older.clone(), older.clone())],
                None,
            ),
        ]);
        let removed = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
        let records = removed.clone();
        reclaim_build_pages(
            &prefix,
            move |cursor| {
                let (expected, objects, next) = pages.pop_front().unwrap();
                assert_eq!(cursor, expected);
                async { Ok((objects, next)) }
            },
            move |name| {
                records.lock().unwrap().push(name);
                async { Ok(()) }
            },
        )
        .await
        .unwrap();
        assert_eq!(*removed.lock().unwrap(), vec![old.clone(), older.clone()]);
        let disks = [
            format!("{old}-0"),
            format!("{older}-0"),
            format!("{sibling_vm}-0"),
        ];
        let records = removed.clone();
        reclaim_build_objects(
            &prefix,
            disks.into_iter().map(|name| (name.clone(), name)),
            move |name| {
                records.lock().unwrap().push(name);
                async { Ok(()) }
            },
        )
        .await
        .unwrap();
        assert_eq!(
            *removed.lock().unwrap(),
            vec![
                old.clone(),
                older.clone(),
                format!("{old}-0"),
                format!("{older}-0")
            ]
        );
        let replacement = build_vm_name(&prefix);
        assert_ne!(replacement, old);
        assert!(!removed.lock().unwrap().contains(&replacement));
    }
    #[test]
    fn every_build_uses_a_distinct_vm_identity() {
        let first = build_vm_name("guildbotics-build-fixture-");
        let replacement = build_vm_name("guildbotics-build-fixture-");
        assert_ne!(first, replacement);
        assert!(first.starts_with("guildbotics-build-"));
    }
    #[tokio::test]
    async fn cancelled_late_boot_and_cleanup_cannot_remove_a_replacement_vm() {
        for cancel_during_cleanup in [false, true] {
            let first = build_vm_name("guildbotics-build-fixture-");
            let second = build_vm_name("guildbotics-build-fixture-");
            let registry =
                std::sync::Arc::new(std::sync::Mutex::new(std::collections::HashSet::new()));
            registry.lock().unwrap().insert(second.clone());
            let owned = registry.clone();
            let (boot_started, started) = tokio::sync::oneshot::channel();
            let (boot_release, boot_released) = tokio::sync::oneshot::channel();
            let (cleanup_started, cleaning) = tokio::sync::oneshot::channel();
            let (cleanup_release, cleanup_released) = tokio::sync::oneshot::channel();
            let (cleaned, done) = tokio::sync::oneshot::channel();
            let token = tokio_util::sync::CancellationToken::new();
            let cancelled = token.clone();
            let waiter = tokio::spawn(async move {
                build_lifecycle(
                    async move {
                        owned_boot(async move {
                            let _ = boot_started.send(());
                            let _ = boot_released.await;
                            owned.lock().unwrap().insert(first.clone());
                            let cleanup = Cleanup::new(async move {
                                let _ = cleanup_started.send(());
                                let _ = cleanup_released.await;
                                owned.lock().unwrap().remove(&first);
                                let _ = cleaned.send(());
                            });
                            Ok(((), move || cleanup.finish()))
                        })
                        .await
                    },
                    cancelled,
                    |_| async { Ok(PathBuf::from("saved")) },
                )
                .await
            });
            started.await.unwrap();
            if cancel_during_cleanup {
                boot_release.send(()).unwrap();
                cleaning.await.unwrap();
                token.cancel();
            } else {
                token.cancel();
                tokio::time::timeout(Duration::from_millis(100), waiter)
                    .await
                    .unwrap()
                    .unwrap()
                    .unwrap_err();
                boot_release.send(()).unwrap();
                cleaning.await.unwrap();
                cleanup_release.send(()).unwrap();
                done.await.unwrap();
                assert_eq!(
                    *registry.lock().unwrap(),
                    std::collections::HashSet::from([second])
                );
                continue;
            }
            tokio::time::timeout(Duration::from_millis(100), waiter)
                .await
                .unwrap()
                .unwrap()
                .unwrap_err();
            cleanup_release.send(()).unwrap();
            done.await.unwrap();
            assert_eq!(
                *registry.lock().unwrap(),
                std::collections::HashSet::from([second])
            );
        }
    }
    #[tokio::test]
    async fn builds_are_anonymous_and_local_images_never_pull_with_exact_resources_and_dns() {
        for pull in [true, false] {
            let mut config = microsandbox::sandbox::SandboxConfig::default();
            config.spec.name = "guildbotics-build".into();
            let builder = microsandbox::sandbox::SandboxBuilder::from(config);
            let config = build_builder(
                builder,
                "local/image:1",
                pull,
                gb_config::agent_environment::Resources {
                    memory_mib: 512,
                    cpus: 2,
                },
                &["1.1.1.1".into()],
            )
            .unwrap()
            .build()
            .await
            .unwrap();
            assert!(config.replace_existing);
            assert!(matches!(
                config.registry_auth,
                Some(microsandbox::RegistryAuth::Anonymous)
            ));
            assert_eq!(
                config.spec.pull_policy,
                if pull {
                    microsandbox::sandbox::PullPolicy::IfMissing
                } else {
                    microsandbox::sandbox::PullPolicy::Never
                }
            );
            assert_eq!(config.spec.resources.memory_mib, 512);
            assert_eq!(config.spec.resources.cpus, 2);
            assert_eq!(
                config.spec.network.dns.unwrap().nameservers,
                vec!["1.1.1.1:53"]
            );
            assert_eq!(config.spec.runtime.workdir.as_deref(), Some("/"));
        }
    }
    #[tokio::test]
    async fn snapshot_name_uses_only_the_config_digest_of_the_manifest_actually_built() {
        let recipe = recipe();
        for (inspected, digest, pull) in [
            (Some("built"), Some("sha256:actual"), false),
            (Some("retagged"), Some("sha256:wrong"), false),
            (Some("built"), None, false),
            (Some("built"), None, true),
        ] {
            let name = built_recipe_name(
                &recipe,
                pull,
                "built",
                vec![("local/image:1".into(), "built".into())],
                |_| async move { Ok((inspected.map(str::to_owned), digest.map(str::to_owned))) },
            )
            .await;
            if pull {
                assert_eq!(name.unwrap(), recipe.name(None));
            } else if inspected == Some("built") && digest.is_some() {
                assert_eq!(name.unwrap(), recipe.name(digest));
            } else {
                assert_eq!(
                    name,
                    Err("The image actually used for this build cannot be identified".into())
                );
            }
        }
        let missing = built_recipe_name(
            &recipe,
            false,
            "built",
            vec![("wrong".into(), "other-manifest".into())],
            |_| async { panic!("unrelated manifest must not be inspected") },
        )
        .await;
        assert!(missing.is_err());
        let broken = built_recipe_name(
            &recipe,
            false,
            "built",
            vec![("right".into(), "built".into())],
            |_| async { Err("store unavailable".into()) },
        )
        .await;
        assert_eq!(broken, Err("store unavailable".into()));
    }
    #[test]
    fn links_are_made_in_the_microvm_home_with_their_directories() {
        let links = [
            crate::contract::Link {
                name: "Documents/GuildBotics".into(),
                target: "/Users/me/Documents/GuildBotics".into(),
            },
            crate::contract::Link {
                name: ".cache/uv".into(),
                target: "/c/Users/me/.cache/my uv".into(),
            },
        ];
        assert_eq!(
            links.each_ref().map(link_script),
            [
                "mkdir -p -- /opt/guildbotics/home/Documents\nln -sT -- /Users/me/Documents/GuildBotics /opt/guildbotics/home/Documents/GuildBotics",
                "mkdir -p -- /opt/guildbotics/home/.cache\nln -sT -- '/c/Users/me/.cache/my uv' /opt/guildbotics/home/.cache/uv",
            ]
        );
    }
    #[tokio::test]
    async fn recipe_runs_in_order_and_only_snapshots_after_successful_stop() {
        for failure in [None, Some("first script"), Some("stop")] {
            let events = std::sync::Arc::new(std::sync::Mutex::new(Vec::<String>::new()));
            let ran = events.clone();
            let stopped = events.clone();
            let saved = events.clone();
            let lines = std::sync::Mutex::new(Vec::<String>::new());
            let result = run_recipe(
                &recipe(),
                |line| lines.lock().unwrap().push(line.to_owned()),
                move |script| {
                    ran.lock().unwrap().push(script.clone());
                    std::future::ready(Ok(if failure == Some(script.as_str()) {
                        13
                    } else {
                        0
                    }))
                },
                move || {
                    stopped.lock().unwrap().push("stop".into());
                    std::future::ready(if failure == Some("stop") {
                        Err("stop failed".into())
                    } else {
                        Ok(())
                    })
                },
                move || {
                    saved.lock().unwrap().push("snapshot".into());
                    std::future::ready(Ok(PathBuf::from("/snapshot")))
                },
            )
            .await;
            assert_eq!(
                *lines.lock().unwrap(),
                if failure == Some("first script") {
                    vec!["[first]"]
                } else {
                    vec!["[first]", "[second]"]
                }
            );
            let events = events.lock().unwrap();
            assert_eq!(
                events[0],
                "echo 1 > /proc/sys/net/ipv6/conf/all/disable_ipv6"
            );
            assert_eq!(events[1], "first script");
            match failure {
                None => {
                    assert_eq!(result.unwrap(), PathBuf::from("/snapshot"));
                    assert_eq!(&events[2..], ["second script", "stop", "snapshot"]);
                }
                Some("first script") => {
                    assert_eq!(result, Err("Build step first exited with 13".into()));
                    assert_eq!(events.len(), 2);
                }
                _ => {
                    assert_eq!(result, Err("stop failed".into()));
                    assert!(!events.iter().any(|event| event == "snapshot"));
                }
            }
        }
    }
}

/// Where a capture stays until it is whole. The SDK files a capture under a
/// group of its own, a directory nothing but the SDK may read as a snapshot.
const CAPTURE_DIR: &str = ".capture";

/// Capture the stopped VM as `directory`'s snapshot `name`. The caller holds
/// the directory's build lock.
async fn capture_snapshot(directory: &Path, name: &str, vm_name: &str) -> Result<PathBuf, String> {
    let captures = directory.join(CAPTURE_DIR);
    if captures.try_exists().map_err(|e| e.to_string())? {
        // An interrupted build left it: listing settles the capture it was
        // publishing, which the index cannot once the capture is gone.
        microsandbox::Snapshot::list()
            .await
            .map_err(|e| e.to_string())?;
        std::fs::remove_dir_all(&captures).map_err(|e| e.to_string())?;
    }
    let captured = microsandbox::Snapshot::builder(name)
        .from_sandbox(vm_name)
        .dest_dir(&captures)
        .group("build")
        .create()
        .await
        .and_then(|snapshot| snapshot.path().map(Path::to_path_buf))
        .map_err(|e| e.to_string())?;
    place_snapshot(directory, name, &captured).await
}

/// Move a whole capture to `directory`'s snapshot `name`, in place of the one
/// there, and have the index of snapshots, which keeps its image, follow.
pub async fn place_snapshot(
    directory: &Path,
    name: &str,
    captured: &Path,
) -> Result<PathBuf, String> {
    let captures = directory.join(CAPTURE_DIR);
    let path = directory.join(name);
    // As the index names it, which only an existing path tells.
    let captured = captured.canonicalize().map_err(|e| e.to_string())?;
    if path.try_exists().map_err(|e| e.to_string())? {
        std::fs::rename(&path, captures.join("replaced")).map_err(|e| e.to_string())?;
    }
    std::fs::rename(&captured, &path).map_err(|e| e.to_string())?;
    // The snapshot is there; the next sweep of images settles what stays.
    let settled = async {
        std::fs::remove_dir_all(&captures)?;
        microsandbox::Snapshot::reindex(directory).await?;
        microsandbox::Snapshot::remove(&captured.to_string_lossy(), true).await
    };
    if let Err(error) = settled.await {
        tracing::warn!("Settling the index after a snapshot build failed: {error}");
    }
    Ok(path)
}

/// Run `operation` against the runtime at `home` without binding this
/// process to it.
async fn in_runtime<T>(home: &Path, operation: impl Future<Output = T>) -> Result<T, String> {
    let backend = microsandbox::LocalBackend::builder()
        .home(home)
        .build()
        .await
        .map_err(|e| e.to_string())?;
    Ok(microsandbox::with_backend(backend, operation).await)
}

/// The keys of the named disks at `home` whose names start with `prefix`.
pub async fn volume_keys(
    home: &Path,
    prefix: &str,
) -> Result<std::collections::BTreeSet<String>, String> {
    #[cfg(feature = "test-support")]
    if double::get(home).is_some() {
        return Ok(Default::default());
    }
    in_runtime(home, async {
        let volumes = microsandbox::Volume::list()
            .await
            .map_err(|e| e.to_string())?;
        Ok(volumes
            .iter()
            .filter_map(|volume| volume.name().strip_prefix(prefix).map(str::to_owned))
            .collect())
    })
    .await?
}

/// Create named disks at `home` like the ones member commands attach.
#[cfg(feature = "test-support")]
pub async fn create_disks(
    home: &Path,
    names: impl IntoIterator<Item = String>,
    capacity_mib: u32,
) -> Result<(), String> {
    in_runtime(home, async {
        for name in names {
            microsandbox::Volume::builder(name)
                .disk()
                .size(capacity_mib)
                .create()
                .await
                .map_err(|e| e.to_string())?;
        }
        Ok(())
    })
    .await?
}

/// Delete the named disk at `home`; one already gone counts as deleted. A
/// disk a microVM still has attached stays, and the error says so. The name
/// stays usable: a later command may attach a new disk of the same name.
pub async fn remove_volume(home: &Path, name: &str) -> Result<(), String> {
    #[cfg(feature = "test-support")]
    if double::get(home).is_some() {
        return Ok(());
    }
    in_runtime(home, async {
        match microsandbox::Volume::remove(name).await {
            Ok(()) | Err(microsandbox::MicrosandboxError::VolumeNotFound(_)) => Ok(()),
            Err(error) => Err(error.to_string()),
        }
    })
    .await?
}

/// Delete the runtime's snapshot registration together with its files.
pub async fn remove_snapshot(path: PathBuf) -> Result<(), String> {
    #[cfg(feature = "test-support")]
    if path.ancestors().any(|home| double::get(home).is_some()) {
        return std::fs::remove_dir_all(&path).map_err(|e| e.to_string());
    }
    microsandbox::Snapshot::remove(&path.to_string_lossy(), true)
        .await
        .map_err(|e| e.to_string())
}

/// After a build of a declared image, which every version boots: remove the
/// workspace's recipes of another image, then the images no longer used.
/// Recipes of the built image stay, so one prebuilt for an update survives.
#[cfg(feature = "host")]
pub async fn retire(
    home: &Path,
    workspace: &Path,
    name: &str,
    indexed: &[PathBuf],
) -> Result<(), String> {
    ensure(home).map_err(|e| format!("{e:?}"))?;
    backend(home).await.map_err(|e| format!("{e:?}"))?;
    let current = base_image(&crate::snapshot::snapshots_dir(workspace).join(name)).await?;
    crate::snapshot::prune(workspace, name, |path| {
        let current = current.clone();
        async move {
            if base_image(&path).await.is_ok_and(|image| image == current) {
                return Ok(false);
            }
            remove_snapshot(path).await?;
            Ok(true)
        }
    })
    .await?;
    sweep_images(home, indexed).await
}

/// The manifest digest of the image a snapshot was built from.
#[cfg(feature = "host")]
async fn base_image(path: &Path) -> Result<String, String> {
    microsandbox::Snapshot::open(path.to_string_lossy())
        .await
        .map(|snapshot| snapshot.manifest().image.manifest_digest.clone())
        .map_err(|e| e.to_string())
}

/// Retire unused images after restoring the snapshot index.
#[cfg(feature = "host")]
pub async fn sweep_images(home: &Path, indexed: &[PathBuf]) -> Result<(), String> {
    ensure(home).map_err(|e| format!("{e:?}"))?;
    gb_vm::sweep_images(home, indexed).await
}

/// Remove SDK metadata together with artifacts while retaining provider logins.
#[cfg(feature = "host")]
pub async fn remove_snapshots(home: &Path, workspace: &Path) -> Result<Vec<String>, Failure> {
    ensure(home)?;
    backend(home).await?;
    crate::snapshot::remove(workspace, remove_snapshot)
        .await
        .map_err(|error| Failure::Command(Sentence::Text(error)))
}

fn worktree_argv(operation: &str, copy: &crate::worktree::Copy) -> Vec<String> {
    let mut argv = vec![
        "/opt/guildbotics/venv/bin/python".into(),
        "-B".into(),
        "-m".into(),
        "guildbotics.guest.worktree_copy".into(),
        operation.into(),
        crate::worktree::SOURCE.into(),
        copy.guest.clone(),
    ];
    argv.extend(copy.excluded.iter().cloned());
    argv
}

/// Links the name under the microVM's home to its target, making the
/// directories it is in. No link is inside another, so making it never goes
/// through one; one already there, as what the snapshot left, fails it.
fn link_script(link: &crate::contract::Link) -> String {
    let path = format!("{}/{}", crate::GUEST_HOME, link.name);
    let parent = path.rsplit_once('/').map_or("/", |(parent, _)| parent);
    [
        gb_base::shell::join(&["mkdir".into(), "-p".into(), "--".into(), parent.into()]),
        gb_base::shell::join(&[
            "ln".into(),
            "-sT".into(),
            "--".into(),
            link.target.clone(),
            path,
        ]),
    ]
    .join("\n")
}

async fn capture(
    vm: &Sandbox,
    argv: &[String],
    input: &[u8],
    env: &[(String, String)],
    limit: usize,
) -> Result<Vec<u8>, Failure> {
    let fail = |e: String| Failure::Command(Sentence::Text(e));
    let (program, args) = argv.split_first().expect("program");
    let mut handle = vm
        .exec_stream_with(program, |e| batch(e, args, "/", env.iter().cloned(), input))
        .await
        .map_err(|e| fail(e.to_string()))?;
    capture_events(&mut handle, program, limit).await
}
async fn capture_events(
    next: &mut impl CommandEvents,
    program: &str,
    limit: usize,
) -> Result<Vec<u8>, Failure> {
    let fail = |e: String| Failure::Command(Sentence::Text(e));
    let mut output = Vec::new();
    let mut code = -1;
    while let Some(event) = next.next().await {
        match event {
            ExecEvent::Stdout(bytes) => {
                output.extend(bytes);
                if output.len() > limit {
                    return Err(fail("Worktree output exceeds its limit".into()));
                }
            }
            ExecEvent::Stderr(bytes) => tracing::warn!("{}", String::from_utf8_lossy(&bytes)),
            ExecEvent::Exited { code: c } => {
                code = c;
                break;
            }
            ExecEvent::Failed(e) => return Err(fail(e.message)),
            _ => {}
        }
    }
    if code != 0 {
        return Err(fail(format!("{program} exited with {code}")));
    }
    Ok(output)
}

async fn create_vm(boot: &Boot<'_>, scratch_mib: u32) -> Result<OwnedVm, Failure> {
    backend(boot.home).await?;
    let name = format!(
        "{NAME_PREFIX}{}",
        &uuid::Uuid::new_v4().simple().to_string()[..12]
    );
    // RestoreBuilder starts detached and does not expose DNS overrides.
    let base = Sandbox::builder(&name).override_snapshot(boot.snapshot.to_string_lossy());
    let builder = command_builder(base, boot, &name, scratch_mib)?;
    remove_stale_disks().await;
    if let Some(copy) = boot.worktree.filter(|copy| copy.upload.is_none()) {
        copy.validate()
            .map_err(|e| Failure::Command(Sentence::Text(e.to_string())))?;
    }
    // The disks stay held until the microVM has stopped.
    let held = hold_disks(boot.mounts).await;
    let sandbox = OwnedVm::start(builder, (boot.files.clone(), held))
        .await
        .map_err(|e| {
            Failure::Runtime(Sentence::Key(
                "intelligences.agent_environment.runtime.start_failed",
                vec![
                    ("memory_mib", boot.memory_mib.to_string()),
                    ("cpus", boot.cpus.to_string()),
                    ("error", e.to_string()),
                ],
            ))
        })?;
    Ok(sandbox)
}

/// A named disk attaches to one microVM at a time, and a microVM keeps its
/// disks until it has stopped, which a cancelled command leaves to happen in
/// the background. The next microVM with one of the disks waits for that.
async fn hold_disks(mounts: &[Mount]) -> Vec<tokio::sync::OwnedMutexGuard<()>> {
    type Held = std::collections::HashMap<String, std::sync::Arc<tokio::sync::Mutex<()>>>;
    static HELD: std::sync::LazyLock<std::sync::Mutex<Held>> =
        std::sync::LazyLock::new(Default::default);
    // Taking them in one order keeps two microVMs from waiting on each other.
    let names: std::collections::BTreeSet<_> =
        mounts.iter().filter_map(|m| m.volume.clone()).collect();
    let mut held = vec![];
    for name in names {
        let disk = HELD.lock().unwrap().entry(name).or_default().clone();
        held.push(disk.lock_owned().await);
    }
    held
}

fn command_builder(
    base: microsandbox::sandbox::SandboxBuilder,
    boot: &Boot<'_>,
    name: &str,
    scratch_mib: u32,
) -> Result<microsandbox::sandbox::SandboxBuilder, Failure> {
    let policy = boot
        .network
        .policy()
        .map_err(|e| Failure::Command(Sentence::Text(e)))?;
    let nameservers = boot
        .network
        .nameservers
        .iter()
        .map(|s| s.parse::<std::net::IpAddr>())
        .collect::<Result<Vec<_>, _>>()
        .map_err(|e| Failure::Command(Sentence::Text(e.to_string())))?;
    let mut builder = base
        .ephemeral(true)
        .memory(boot.memory_mib)
        .cpus(boot.cpus)
        .workdir("/")
        // Strict mode closes every TLS connection a domain rule allows unless TLS is intercepted.
        .network(|n| {
            n.strict(false)
                .policy(policy)
                .dns(|d| d.nameservers(nameservers))
        })
        .volume("/tmp", |m| {
            m.named_with(format!("{name}-0"), |v| v.create().disk().size(4096))
        });
    for (index, mount) in boot.mounts.iter().enumerate() {
        let mount = mount.clone();
        let disk_name = format!("{name}-{}", index + 1);
        builder = builder.volume(mount.guest.clone(), move |m| {
            volume(m, &mount, scratch_mib, &disk_name)
        });
    }
    if let Some(copy) = boot.worktree.filter(|copy| copy.upload.is_none()) {
        builder = builder.volume(crate::worktree::SOURCE, |m| m.bind(&copy.host).readonly());
    }
    Ok(builder)
}

/// Reuse or create the named disk, bind the host directory, create a private
/// disk of the declared capacity, or use tmpfs for an empty scratch directory.
fn volume(m: MountBuilder, mount: &Mount, scratch_mib: u32, disk_name: &str) -> MountBuilder {
    let m = match (&mount.volume, &mount.host, mount.quota_mib) {
        (Some(name), _, capacity) => m.named_with(name, |v| {
            v.ensure_exists().disk().size(capacity.unwrap_or_default())
        }),
        (None, Some(host), Some(quota)) => m.bind(host).quota(quota),
        (None, Some(host), None) => m.bind(host),
        (None, None, Some(capacity)) => {
            m.named_with(disk_name, |v| v.create().disk().size(capacity))
        }
        (None, None, None) => m.tmpfs().size(scratch_mib),
    };
    if mount.readonly { m.readonly() } else { m }
}

#[cfg(test)]
mod volume_tests {
    use super::*;
    use microsandbox::sandbox::VolumeMount;

    #[tokio::test]
    async fn command_vm_never_publishes_gateway_ports_and_disables_strict_tls() {
        let network = Network {
            domains: vec!["api.example.test".into()],
            host_ports: vec![12345, 23456],
            ..Default::default()
        };
        let boot = Boot {
            files: None,
            home: Path::new("/fixture/runtime"),
            snapshot: Path::new("/fixture/snapshot"),
            memory_mib: 512,
            cpus: 1,
            mounts: &[],
            links: &[],
            network: &network,
            worktree: None,
        };
        let name = "guildbotics-fixture";
        let base = Sandbox::builder(name).image("alpine:3");
        let config = command_builder(base, &boot, name, SCRATCH_MIB)
            .unwrap()
            .build()
            .await
            .unwrap();
        assert!(config.spec.network.ports.is_empty());
        assert!(!config.spec.network.strict);
    }

    #[tokio::test]
    async fn vm_runs_host_processes_until_cancelled_and_timed_out_runs_have_settled() {
        use std::cell::Cell;
        let timeout = serde_json::from_value(serde_json::json!({
            "text_output": "", "failure": {"command":false,"type":"AgentRuntimeError","message":"timed out",
                                            "cli_agent_result":{"error_category":"timeout"}}
        }))
        .unwrap();
        for (reply, cancelled) in [
            (
                Err(Failure::Command(Sentence::key(
                    "cli.server.member_runner_interrupted",
                ))),
                true,
            ),
            (Ok(timeout), false),
        ] {
            let sent = Cell::new(false);
            let stopped = tokio_util::sync::CancellationToken::new();
            // A write the member window accepted runs its processes in the
            // microVM while the reply settles.
            let (jobs, mut served) = tokio::sync::mpsc::unbounded_channel::<&str>();
            let guest = async {
                loop {
                    tokio::select! {
                        biased;
                        job = served.recv() => assert_eq!(job, Some("git push")),
                        () = stopped.cancelled() => break,
                    }
                }
                assert!(served.try_recv().is_err());
                assert!(sent.get(), "the guest ends only after the reply settled");
            };
            let result = settle_before_stopping(
                async { reply },
                async |reply| {
                    if cancelled {
                        assert!(reply.is_err());
                    } else {
                        assert!(reply.unwrap().failure.is_some());
                    }
                    jobs.send("git push").unwrap();
                    tokio::task::yield_now().await;
                    sent.set(true);
                    Err::<(), _>(Failure::Runtime(Sentence::Text(
                        "fixture settlement failure".into(),
                    )))
                },
                guest,
                &stopped,
            )
            .await;
            assert!(result.is_err());
        }
    }

    fn built(mount: &Mount) -> VolumeMount {
        volume(
            MountBuilder::new(mount.guest.clone()),
            mount,
            SCRATCH_MIB,
            "guildbotics-0123456789ab-1",
        )
        .build()
        .unwrap()
    }

    #[test]
    fn only_a_mount_naming_a_quota_lets_the_guest_add_more_than_the_runtime_default() {
        let dir = tempfile::tempdir().unwrap();
        let mount = |host: Option<PathBuf>, readonly, quota_mib| Mount {
            guest: "/work".into(),
            host,
            readonly,
            quota_mib,
            volume: None,
        };
        let host = Some(dir.path().to_path_buf());
        let quota = Some(crate::contract::CLONE_QUOTA_MIB);
        for readonly in [false, true] {
            match built(&mount(host.clone(), readonly, quota)) {
                VolumeMount::Bind { quota_mib, .. } => assert_eq!(quota_mib, quota),
                other => panic!("{other:?}"),
            }
            match built(&mount(host.clone(), readonly, None)) {
                VolumeMount::Bind { quota_mib, .. } => assert_eq!(quota_mib, None),
                other => panic!("{other:?}"),
            }
        }
        assert!(matches!(
            built(&mount(None, false, None)),
            VolumeMount::Tmpfs {
                size_mib: Some(SCRATCH_MIB),
                ..
            }
        ));
    }

    #[test]
    fn a_private_copy_uses_a_clone_sized_disk_instead_of_guest_memory() {
        let mount = Mount {
            guest: "/work".into(),
            host: None,
            readonly: false,
            quota_mib: Some(crate::contract::CLONE_QUOTA_MIB),
            volume: None,
        };
        match built(&mount) {
            VolumeMount::Named {
                create: Some(create),
                ..
            } => {
                assert_eq!(create.kind, microsandbox::VolumeKind::Disk);
                assert_eq!(create.capacity_mib, Some(16 * 1024));
            }
            other => panic!("{other:?}"),
        }
    }

    #[tokio::test]
    async fn a_microvm_waits_for_the_one_still_holding_its_disks() {
        let disk = |guest: &str, name: &str| Mount {
            guest: guest.into(),
            host: None,
            readonly: false,
            quota_mib: Some(4096),
            volume: Some(name.into()),
        };
        let first = hold_disks(&[disk("/a", "fixture-a"), disk("/b", "fixture-b")]).await;
        // Another disk is free at once; a shared one waits for the stop.
        drop(hold_disks(&[disk("/c", "fixture-c")]).await);
        let shared = [disk("/b", "fixture-b")];
        let mut next = std::pin::pin!(hold_disks(&shared));
        let mut context = std::task::Context::from_waker(std::task::Waker::noop());
        assert!(next.as_mut().poll(&mut context).is_pending());
        drop(first);
        assert_eq!(next.await.len(), 1);
    }

    #[test]
    fn a_named_disk_is_reused_as_the_last_microvm_left_it_and_outlives_the_vm() {
        let name = crate::contract::clone_volume("fixture");
        let mount = Mount {
            guest: "/clones".into(),
            host: None,
            readonly: false,
            quota_mib: Some(crate::contract::CLONE_VOLUME_MIB),
            volume: Some(name.clone()),
        };
        let built = built(&mount);
        match &built {
            VolumeMount::Named {
                name: attached,
                create: Some(create),
                ..
            } => {
                assert_eq!(attached, &name);
                assert!(matches!(
                    create.mode,
                    microsandbox::sandbox::NamedVolumeMode::EnsureExists
                ));
                assert_eq!(create.kind, microsandbox::VolumeKind::Disk);
                assert_eq!(create.capacity_mib, Some(256 * 1024));
            }
            other => panic!("{other:?}"),
        }
        // Removing the microVM's own disks leaves it for the next run.
        assert_eq!(
            gb_vm::temporary_disk_names("guildbotics-0123456789ab", &[built]).count(),
            0
        );
    }

    #[test]
    fn cleanup_selects_every_own_disk_and_no_other_mount() {
        let vm = "guildbotics-0123456789ab";
        let names = [format!("{vm}-0"), format!("{vm}-7")];
        let dir = tempfile::tempdir().unwrap();
        let named = |guest: &str, name: &str| {
            MountBuilder::new(guest)
                .named_with(name, |v| v.create().disk().size(4096))
                .build()
                .unwrap()
        };
        let mounts = [
            named("/tmp", &names[0]),
            named("/copy", &names[1]),
            // Persisted configurations omit creation metadata.
            MountBuilder::new("/persisted")
                .named(format!("{vm}-12"))
                .build()
                .unwrap(),
            named("/another-vm", "guildbotics-abcdef012345-7"),
            named("/similar-vm", "guildbotics-0123456789abcd-7"),
            MountBuilder::new("/bound")
                .bind(dir.path())
                .build()
                .unwrap(),
            MountBuilder::new("/scratch").tmpfs().build().unwrap(),
        ];
        assert_eq!(
            gb_vm::temporary_disk_names(vm, &mounts).collect::<Vec<_>>(),
            [&names[0], &names[1], &format!("{vm}-12")]
        );
    }
}

async fn execute_private(
    sandbox: &Sandbox,
    process: &Process<'_>,
    on_output: impl Fn(&[u8]) + Send + Sync,
) -> Result<Ended, Failure> {
    execute_private_tty(sandbox, process, on_output, false).await
}

async fn execute_private_tty(
    sandbox: &Sandbox,
    process: &Process<'_>,
    on_output: impl Fn(&[u8]) + Send + Sync,
    interactive: bool,
) -> Result<Ended, Failure> {
    execute_private_tty_cancelled(
        sandbox,
        process,
        on_output,
        interactive,
        std::future::pending(),
    )
    .await
}

async fn execute_private_tty_cancelled(
    sandbox: &Sandbox,
    process: &Process<'_>,
    on_output: impl Fn(&[u8]) + Send + Sync,
    interactive: bool,
    cancelled: impl Future<Output = ()> + Send,
) -> Result<Ended, Failure> {
    execute_private_io(sandbox, process, on_output, interactive, None, cancelled).await
}

async fn execute_private_io(
    sandbox: &Sandbox,
    process: &Process<'_>,
    on_output: impl Fn(&[u8]) + Send + Sync,
    interactive: bool,
    mut remote: Option<tokio::sync::mpsc::Receiver<Vec<u8>>>,
    cancelled: impl Future<Output = ()> + Send,
) -> Result<Ended, Failure> {
    let failure = || Failure::Runtime(Sentence::Text("The private provider process failed".into()));
    let (program, args) = process.argv.split_first().ok_or_else(failure)?;
    let mut handle = sandbox
        .exec_stream_with(program, |e| {
            e.args(args.iter().cloned())
                .cwd(process.cwd)
                .envs(process.env.iter().cloned())
                .stdin_pipe()
                .tty(interactive)
        })
        .await
        .map_err(|_| failure())?;
    let stdin = handle.take_stdin().ok_or_else(failure)?;
    let mut bridge = if interactive && remote.is_none() {
        Some(InputBridge::start().map_err(|_| failure())?)
    } else {
        None
    };
    let work = tokio::time::timeout(
        Duration::from_secs(if interactive { 1800 } else { 90 }),
        private_dialogue(
            &mut handle,
            &stdin,
            process.stdin,
            remote
                .as_mut()
                .or_else(|| bridge.as_mut().map(|input| &mut input.receiver)),
            on_output,
        ),
    );
    let result = tokio::select! {
        _ = cancelled => Ok(Err(Failure::Runtime(Sentence::Text("Private provider process cancelled".into())))),
        result = work => result,
    };
    match result {
        Ok(Ok(ended)) => Ok(ended),
        failed => {
            let _ = handle.kill().await;
            // Capture refresh state only after its writer has stopped.
            let _ = tokio::time::timeout(STOP_TIMEOUT, async {
                while let Some(event) = handle.recv().await {
                    if matches!(event, ExecEvent::Exited { .. } | ExecEvent::Failed(_)) {
                        break;
                    }
                }
            })
            .await;
            match failed {
                Ok(Err(error)) => Err(error),
                _ => Err(Failure::Runtime(Sentence::Text(
                    "Private provider process timed out".into(),
                ))),
            }
        }
    }
}

trait PrivateInput: Send + Sync {
    /// Sends `bytes`, or the end of the input, and says whether it was sent.
    fn send<'a>(&'a self, bytes: Option<&'a [u8]>) -> impl Future<Output = bool> + Send + 'a;
}
impl PrivateInput for microsandbox::sandbox::exec::ExecSink {
    async fn send<'a>(&'a self, bytes: Option<&'a [u8]>) -> bool {
        match bytes {
            Some(bytes) => self.write(bytes).await,
            None => self.close().await,
        }
        .is_ok()
    }
}
async fn private_dialogue(
    next: &mut impl CommandEvents,
    stdin: &impl PrivateInput,
    initial: &[u8],
    mut input: Option<&mut tokio::sync::mpsc::Receiver<Vec<u8>>>,
    on_output: impl Fn(&[u8]) + Send + Sync,
) -> Result<Ended, Failure> {
    let failed = || Failure::Runtime(Sentence::Text("The private provider process failed".into()));
    let mut sent = stdin.send(Some(initial)).await;
    if sent && input.is_none() {
        sent = stdin.send(None).await;
    }
    // Sending fails at random once the process has exited, and then its exit
    // says how it ended. A process still waiting for the input has failed.
    let refused = tokio::time::sleep(STOP_TIMEOUT);
    tokio::pin!(refused);
    let mut reply = Vec::new();
    let mut code = -1;
    loop {
        let event = tokio::select! {
            event = next.next() => event,
            bytes = async { input.as_mut().expect("open input").recv().await },
                if sent && input.is_some() =>
            {
                sent = stdin.send(bytes.as_deref()).await;
                if bytes.is_none() {
                    input = None;
                }
                if !sent {
                    let limit = tokio::time::Instant::now() + STOP_TIMEOUT;
                    refused.as_mut().reset(limit);
                }
                continue;
            }
            () = &mut refused, if !sent => return Err(failed()),
        };
        let Some(event) = event else {
            if !sent {
                return Err(failed());
            }
            break;
        };
        match event {
            ExecEvent::Stdout(data) => {
                on_output(&data);
                reply.extend(data);
                if reply.len() > REPLY_LIMIT {
                    return Err(failed());
                }
            }
            ExecEvent::Stderr(data) => on_output(&data),
            ExecEvent::Exited { code: c } => {
                code = c;
                break;
            }
            ExecEvent::Failed(_) => return Err(failed()),
            _ => {}
        }
    }
    Ok(Ended { reply, code })
}

#[cfg(test)]
mod dialogue_tests {
    use super::*;
    struct Input {
        sent: std::sync::Mutex<Vec<Option<Vec<u8>>>>,
        output: tokio::sync::mpsc::UnboundedSender<ExecEvent>,
        fail_at: Option<usize>,
    }
    impl PrivateInput for Input {
        async fn send<'a>(&'a self, bytes: Option<&'a [u8]>) -> bool {
            let count = self.sent.lock().unwrap().len();
            self.sent.lock().unwrap().push(bytes.map(<[u8]>::to_vec));
            if bytes == Some(b"verification code\n".as_slice()) {
                self.output
                    .send(ExecEvent::Stdout(b"logged in\n".to_vec().into()))
                    .unwrap();
                self.output.send(ExecEvent::Exited { code: 0 }).unwrap();
            }
            self.fail_at != Some(count)
        }
    }

    /// Runs a dialogue whose line is typed, whose process exits with 3, and
    /// whose `fail_at`th send fails, counting the initial bytes as 0.
    async fn dialogue(
        fail_at: Option<usize>,
        typed: Option<Duration>,
        exit: Option<Duration>,
    ) -> Result<Ended, Failure> {
        let (output, mut events) = tokio::sync::mpsc::unbounded_channel();
        let process = output.clone();
        let stdin = Input {
            sent: Default::default(),
            output,
            fail_at,
        };
        let (line, mut input) = tokio::sync::mpsc::channel(1);
        tokio::spawn(async move {
            tokio::time::sleep(typed.unwrap_or_default()).await;
            let _ = line.send(b"code".to_vec()).await;
        });
        if let Some(after) = exit {
            tokio::spawn(async move {
                tokio::time::sleep(after).await;
                let _ = process.send(ExecEvent::Exited { code: 3 });
            });
        }
        private_dialogue(
            &mut events,
            &stdin,
            b"",
            typed.is_some().then_some(&mut input),
            |_| {},
        )
        .await
    }

    #[tokio::test(start_paused = true)]
    async fn only_an_exit_outweighs_input_that_could_not_be_sent() {
        const EARLY: Duration = Duration::from_millis(1);
        for typed in [Duration::ZERO, STOP_TIMEOUT * 3] {
            for fail_at in [0, 1, 2] {
                let refused = if fail_at == 0 { Duration::ZERO } else { typed };
                let limit = refused + STOP_TIMEOUT;
                let case = format!("typed={typed:?} fail_at={fail_at}");
                let ended = dialogue(Some(fail_at), Some(typed), Some(limit - EARLY)).await;
                assert_eq!(ended.expect(&case).code, 3, "{case}");
                for exit in [Some(limit + EARLY), None] {
                    let started = tokio::time::Instant::now();
                    let ended = dialogue(Some(fail_at), Some(typed), exit).await;
                    assert!(ended.is_err(), "{case} exit={exit:?}");
                    assert!(started.elapsed() <= limit + EARLY, "{case} exit={exit:?}");
                }
            }
        }
        for fail_at in [0, 1] {
            assert!(dialogue(Some(fail_at), None, None).await.is_err());
        }
    }

    #[tokio::test(start_paused = true)]
    async fn a_dialogue_whose_input_is_sent_waits_for_the_exit() {
        for typed in [None, Some(Duration::ZERO), Some(STOP_TIMEOUT * 3)] {
            let ended = dialogue(None, typed, Some(STOP_TIMEOUT * 6)).await;
            assert_eq!(ended.unwrap().code, 3, "{typed:?}");
        }
    }

    #[tokio::test]
    async fn a_stream_that_ends_after_a_refused_send_is_a_failure() {
        let (output, mut events) = tokio::sync::mpsc::unbounded_channel();
        events.close();
        let stdin = Input {
            sent: Default::default(),
            output,
            fail_at: Some(0),
        };
        let ended = private_dialogue(&mut events, &stdin, b"", None, |_| {}).await;
        assert!(ended.is_err());
    }

    #[tokio::test]
    async fn interactive_dialogue_relays_input_and_both_output_streams_without_logging_secrets() {
        let (output, mut events) = tokio::sync::mpsc::unbounded_channel();
        output
            .send(ExecEvent::Stderr(b"open browser\n".to_vec().into()))
            .unwrap();
        let stdin = Input {
            sent: Default::default(),
            output,
            fail_at: None,
        };
        let (typed, mut input) = tokio::sync::mpsc::channel(1);
        typed.send(b"verification code\n".to_vec()).await.unwrap();
        drop(typed);
        let displayed = std::sync::Mutex::new(Vec::new());
        let ended = private_dialogue(
            &mut events,
            &stdin,
            b"initial bytes",
            Some(&mut input),
            |bytes| displayed.lock().unwrap().extend_from_slice(bytes),
        )
        .await
        .unwrap();
        assert_eq!(ended.code, 0);
        assert_eq!(ended.reply, b"logged in\n");
        assert_eq!(*displayed.lock().unwrap(), b"open browser\nlogged in\n");
        let sent = stdin.sent.lock().unwrap();
        assert_eq!(sent[0], Some(b"initial bytes".to_vec()));
        assert_eq!(sent[1], Some(b"verification code\n".to_vec()));
    }
}

pub struct PrivateSession {
    pub ended: Result<Ended, Failure>,
    pub files: Result<std::collections::BTreeMap<String, Vec<u8>>, Failure>,
}
/// Writes the files on its standard input, which the runtime does not record.
const PRIVATE_FILES: &str = r#"
import base64,json,os,sys
from pathlib import Path
for name,data in json.load(sys.stdin).items():
 p=Path(name)
 if not p.is_absolute() or '..' in p.parts: raise ValueError('invalid private path')
 for parent in [p,*p.parents]:
  if parent.is_symlink(): raise ValueError('private path is a link')
 p.parent.mkdir(parents=True,exist_ok=True,mode=0o700)
 fd=os.open(p,os.O_WRONLY|os.O_CREAT|os.O_TRUNC|os.O_NOFOLLOW,0o600)
 with os.fdopen(fd,'wb') as out: out.write(base64.b64decode(data,validate=True))
"#;

/// A guest path as capture sees it, without following a link.
enum GuestEntry {
    Missing,
    Link,
    File { size: u64 },
    Other,
}
trait GuestFiles: Sync {
    fn entry<'a>(
        &'a self,
        path: &'a str,
    ) -> impl Future<Output = Result<GuestEntry, Failure>> + Send + 'a;
    /// Reads the file, refusing more than `size` bytes.
    fn read<'a>(
        &'a self,
        path: &'a str,
        size: u64,
    ) -> impl Future<Output = Result<Vec<u8>, Failure>> + Send + 'a;
}
fn capture_failed() -> Failure {
    Failure::Runtime(Sentence::Text("Private credential transfer failed".into()))
}
impl GuestFiles for Sandbox {
    async fn entry<'a>(&'a self, path: &'a str) -> Result<GuestEntry, Failure> {
        use microsandbox::sandbox::FsEntryKind;
        match self.fs().stat_with_follow(path, false).await {
            Ok(entry) => Ok(match entry.kind {
                FsEntryKind::File => GuestEntry::File { size: entry.size },
                FsEntryKind::Symlink => GuestEntry::Link,
                _ => GuestEntry::Other,
            }),
            // The agent reports a missing path as a failed file operation.
            Err(microsandbox::MicrosandboxError::SandboxFsOps(_)) => Ok(GuestEntry::Missing),
            Err(_) => Err(capture_failed()),
        }
    }
    async fn read<'a>(&'a self, path: &'a str, size: u64) -> Result<Vec<u8>, Failure> {
        // What is read is bounded: the file may have become a link to a device.
        let mut stream = self
            .fs()
            .read_stream(path)
            .await
            .map_err(|_| capture_failed())?;
        let mut data = Vec::new();
        while let Some(chunk) = stream.recv().await.map_err(|_| capture_failed())? {
            data.extend_from_slice(&chunk);
            if data.len() as u64 > size {
                return Err(capture_failed());
            }
        }
        Ok(data)
    }
}

/// Reads the regular files at `names`, skipping missing ones, through the
/// guest agent's file operations: the runtime copies every command's output
/// into its exec log on the host's disk, but not a file read.
async fn capture_files(
    guest: &impl GuestFiles,
    names: &[String],
) -> Result<std::collections::BTreeMap<String, Vec<u8>>, Failure> {
    let mut files = std::collections::BTreeMap::new();
    let mut total = 0;
    'names: for name in names {
        if !name.starts_with('/') || name.split('/').any(|part| part == "..") {
            return Err(capture_failed());
        }
        let mut path = String::new();
        let mut entry = GuestEntry::Other;
        for part in name.split('/').filter(|part| !part.is_empty()) {
            path = format!("{path}/{part}");
            entry = guest.entry(&path).await?;
            match entry {
                GuestEntry::Missing => continue 'names,
                GuestEntry::Link => return Err(capture_failed()),
                _ => {}
            }
        }
        let GuestEntry::File { size } = entry else {
            return Err(capture_failed());
        };
        total += size;
        if total > REPLY_LIMIT as u64 {
            return Err(capture_failed());
        }
        files.insert(name.clone(), guest.read(name, size).await?);
    }
    Ok(files)
}

/// Credentials enter the guest on standard input and leave it through file
/// reads, neither of which the runtime records. Capture precedes shutdown
/// even when the provider fails or reaches its time limit.
/// Login/probe output reaches only the caller, never the host's logger. The
/// microVM runtime still copies it into its exec log on the host's disk, so it
/// must carry no credential.
pub async fn run_private_session_cancelled(
    boot: &Boot<'_>,
    process: &Process<'_>,
    files: &std::collections::BTreeMap<String, Vec<u8>>,
    capture: &[String],
    on_output: impl Fn(&[u8]) + Send + Sync,
    cancelled: impl Future<Output = ()> + Send,
) -> Result<PrivateSession, Failure> {
    private_session_inner(
        boot,
        process,
        files,
        capture,
        on_output,
        (false, None),
        cancelled,
    )
    .await
}

pub async fn run_private_login(
    boot: &Boot<'_>,
    process: &Process<'_>,
    files: &std::collections::BTreeMap<String, Vec<u8>>,
    capture: &[String],
    on_output: impl Fn(&[u8]) + Send + Sync,
) -> Result<PrivateSession, Failure> {
    private_session_inner(
        boot,
        process,
        files,
        capture,
        on_output,
        (true, None),
        std::future::pending(),
    )
    .await
}

/// A browser-owned login never reads the server process's terminal.
pub async fn run_private_login_remote(
    boot: &Boot<'_>,
    process: &Process<'_>,
    files: &std::collections::BTreeMap<String, Vec<u8>>,
    capture: &[String],
    on_output: impl Fn(&[u8]) + Send + Sync,
    input: tokio::sync::mpsc::Receiver<Vec<u8>>,
    cancelled: impl Future<Output = ()> + Send,
) -> Result<PrivateSession, Failure> {
    private_session_inner(
        boot,
        process,
        files,
        capture,
        on_output,
        (true, Some(input)),
        cancelled,
    )
    .await
}

async fn private_session_inner(
    boot: &Boot<'_>,
    process: &Process<'_>,
    files: &std::collections::BTreeMap<String, Vec<u8>>,
    capture: &[String],
    on_output: impl Fn(&[u8]) + Send + Sync,
    dialogue: (bool, Option<tokio::sync::mpsc::Receiver<Vec<u8>>>),
    cancelled: impl Future<Output = ()> + Send,
) -> Result<PrivateSession, Failure> {
    let (interactive, remote_input) = dialogue;
    use base64::{Engine, engine::general_purpose::STANDARD};
    let vm = create_vm(boot, PRIVATE_HOME_MIB).await?;
    let argv = vec![
        "/opt/guildbotics/venv/bin/python".into(),
        "-B".into(),
        "-c".into(),
        PRIVATE_FILES.into(),
    ];
    let encoded: std::collections::BTreeMap<_, _> = files
        .iter()
        .map(|(name, data)| (name.clone(), STANDARD.encode(data)))
        .collect();
    let input = serde_json::to_vec(&encoded).map_err(|_| capture_failed())?;
    let setup = execute_private(
        &vm,
        &Process {
            argv: &argv,
            cwd: "/",
            env: &[],
            stdin: &input,
        },
        |_| {},
    )
    .await;
    if !setup.is_ok_and(|ended| ended.code == 0) {
        vm.close().await;
        return Err(capture_failed());
    }
    let execute = async |vm: &OwnedVm| {
        execute_private_io(vm, process, on_output, interactive, remote_input, cancelled).await
    };
    // A process the provider left running cannot hold the capture, nor the
    // microVM's shutdown after it, open.
    let capture = async |vm: &OwnedVm| {
        tokio::time::timeout(CAPTURE_TIMEOUT, capture_files(&**vm, capture))
            .await
            .unwrap_or_else(|_| Err(capture_failed()))
    };
    Ok(private_transaction(vm, execute, capture, OwnedVm::close).await)
}

async fn private_transaction<VM>(
    vm: VM,
    execute: impl AsyncFnOnce(&VM) -> Result<Ended, Failure>,
    capture: impl AsyncFnOnce(&VM) -> Result<std::collections::BTreeMap<String, Vec<u8>>, Failure>,
    close: impl AsyncFnOnce(VM),
) -> PrivateSession {
    let ended = execute(&vm).await;
    let files = capture(&vm).await;
    close(vm).await;
    PrivateSession { ended, files }
}

#[cfg(test)]
mod private_transaction_tests {
    use super::*;
    #[tokio::test]
    async fn cancelled_provider_still_captures_its_new_login_before_vm_shutdown() {
        for capture_failed in [false, true] {
            let events = std::sync::Mutex::new(Vec::new());
            let vm = std::sync::Arc::new(());
            let released = std::sync::Arc::downgrade(&vm);
            let session = private_transaction(
                vm,
                async |_| {
                    events.lock().unwrap().push("provider killed");
                    Err(Failure::Runtime(Sentence::Text("cancelled".into())))
                },
                async |_| {
                    assert_eq!(*events.lock().unwrap(), vec!["provider killed"]);
                    events.lock().unwrap().push("capture");
                    if capture_failed {
                        Err(Failure::Runtime(Sentence::Text("capture failed".into())))
                    } else {
                        Ok(std::collections::BTreeMap::from([(
                            "auth.json".into(),
                            b"refreshed fixture".to_vec(),
                        )]))
                    }
                },
                async |vm| {
                    assert_eq!(*events.lock().unwrap(), vec!["provider killed", "capture"]);
                    drop(vm);
                    assert!(released.upgrade().is_none());
                    events.lock().unwrap().push("close");
                },
            )
            .await;
            assert_eq!(
                session.ended.err(),
                Some(Failure::Runtime(Sentence::Text("cancelled".into())))
            );
            if capture_failed {
                assert!(session.files.is_err());
            } else {
                assert_eq!(session.files.unwrap()["auth.json"], b"refreshed fixture");
            }
            assert_eq!(
                *events.lock().unwrap(),
                vec!["provider killed", "capture", "close"]
            );
        }
    }
}

/// Whether `id` follows [`NAME_PREFIX`] in the name of a microVM
/// [`create_vm`] made.
fn own_id(id: &str) -> bool {
    id.len() == 12 && id.bytes().all(|b| b.is_ascii_hexdigit())
}

/// Removes the runtime's exec logs from GuildBotics' microVM directories,
/// which a crash leaves behind: an earlier release captured logins through a
/// command's output, which the runtime copies into them. A running microVM
/// keeps writing to its unlinked log, which goes with it.
pub fn remove_exec_logs(home: &Path) {
    let vms = match std::fs::read_dir(home.join("sandboxes")) {
        Ok(vms) => vms,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return,
        Err(error) => {
            tracing::warn!("Cannot list the microVM directories: {error}");
            return;
        }
    };
    for vm in vms.flatten() {
        let name = vm.file_name();
        if !name
            .to_str()
            .and_then(|name| name.strip_prefix(NAME_PREFIX))
            .is_some_and(own_id)
        {
            continue;
        }
        let Ok(logs) = std::fs::read_dir(vm.path().join("logs")) else {
            continue;
        };
        for log in logs.flatten() {
            let name = log.file_name();
            let name = name.to_string_lossy();
            if (name == "exec.log" || name.starts_with("exec.log."))
                && let Err(error) = std::fs::remove_file(log.path())
            {
                tracing::warn!("Cannot remove {}: {error}", log.path().display());
            }
        }
    }
}

#[cfg(test)]
mod exec_log_tests {
    #[test]
    fn startup_removes_only_the_exec_logs_of_guildbotics_microvms() {
        let home = tempfile::tempdir().unwrap();
        let logs = |vm: &str| {
            let dir = home.path().join("sandboxes").join(vm).join("logs");
            std::fs::create_dir_all(&dir).unwrap();
            for name in ["exec.log", "exec.log.1", "runtime.log"] {
                std::fs::write(dir.join(name), "synthetic").unwrap();
            }
            dir
        };
        let ours = logs("guildbotics-0123456789ab");
        let others = [
            logs("bv-job-att_01"),
            logs("guildbotics-shared-test-1"),
            logs("guildbotics-0123456789abcd"),
        ];
        super::remove_exec_logs(home.path());
        let names = |dir: &std::path::Path| {
            let mut names: Vec<_> = std::fs::read_dir(dir)
                .unwrap()
                .map(|e| e.unwrap().file_name().into_string().unwrap())
                .collect();
            names.sort();
            names
        };
        assert_eq!(names(&ours), ["runtime.log"]);
        for dir in others {
            assert_eq!(names(&dir), ["exec.log", "exec.log.1", "runtime.log"]);
        }
        super::remove_exec_logs(&home.path().join("missing"));
    }
}

async fn remove_stale_disks() {
    let age = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap_or_default()
        .as_millis() as i64
        - 600_000;
    if let Ok(volumes) = microsandbox::Volume::list().await {
        for volume in volumes {
            let name = volume.name();
            let ours = name
                .strip_prefix(NAME_PREFIX)
                .and_then(|n| n.split_once('-'))
                .is_some_and(|(id, index)| own_id(id) && index.parse::<u32>().is_ok());
            if ours
                && volume.kind() == microsandbox::VolumeKind::Disk
                && volume
                    .created_at()
                    .is_some_and(|t| t.timestamp_millis() < age)
            {
                let _ = gb_vm::remove_retired_volume(name).await;
            }
        }
    }
}

struct InputBridge {
    receiver: tokio::sync::mpsc::Receiver<Vec<u8>>,
    stop: std::sync::Arc<std::sync::atomic::AtomicBool>,
    thread: Option<std::thread::JoinHandle<()>>,
}
impl InputBridge {
    #[cfg(unix)]
    fn start() -> std::io::Result<Self> {
        use std::sync::Arc;
        use std::sync::atomic::{AtomicBool, Ordering};
        let (sender, receiver) = tokio::sync::mpsc::channel(8);
        let stop = Arc::new(AtomicBool::new(false));
        let halted = stop.clone();
        let thread = std::thread::Builder::new()
            .name("guildbotics-login-input".into())
            .spawn(move || {
                let mut poll = libc::pollfd {
                    fd: 0,
                    events: libc::POLLIN,
                    revents: 0,
                };
                while !halted.load(Ordering::Relaxed) {
                    let ready = unsafe { libc::poll(&mut poll, 1, 100) };
                    if ready <= 0 {
                        continue;
                    }
                    let mut bytes = vec![0u8; 4096];
                    let n = unsafe { libc::read(0, bytes.as_mut_ptr().cast(), bytes.len()) };
                    if n <= 0 {
                        break;
                    }
                    bytes.truncate(n as usize);
                    if sender.blocking_send(bytes).is_err() {
                        break;
                    }
                }
            })?;
        Ok(Self {
            receiver,
            stop,
            thread: Some(thread),
        })
    }
    #[cfg(windows)]
    fn start() -> std::io::Result<Self> {
        use std::io::Read;
        use std::sync::{
            Arc,
            atomic::{AtomicBool, Ordering},
        };
        let (sender, receiver) = tokio::sync::mpsc::channel(8);
        let stop = Arc::new(AtomicBool::new(false));
        let halted = stop.clone();
        let thread = std::thread::Builder::new()
            .name("guildbotics-login-input".into())
            .spawn(move || {
                let mut input = std::io::stdin();
                while !halted.load(Ordering::Relaxed) {
                    let mut bytes = vec![0; 4096];
                    match input.read(&mut bytes) {
                        Ok(0) | Err(_) => break,
                        Ok(n) => bytes.truncate(n),
                    }
                    if sender.blocking_send(bytes).is_err() {
                        break;
                    }
                }
            })?;
        Ok(Self {
            receiver,
            stop,
            thread: Some(thread),
        })
    }
    #[cfg(not(any(unix, windows)))]
    fn start() -> std::io::Result<Self> {
        Err(std::io::Error::new(
            std::io::ErrorKind::Unsupported,
            "Interactive login is unavailable on this platform",
        ))
    }
}
impl Drop for InputBridge {
    fn drop(&mut self) {
        self.stop.store(true, std::sync::atomic::Ordering::Relaxed);
        self.receiver.close();
        if let Some(thread) = self.thread.take() {
            #[cfg(windows)]
            {
                use std::os::windows::io::AsRawHandle;
                #[link(name = "kernel32")]
                unsafe extern "system" {
                    fn CancelSynchronousIo(thread: *mut std::ffi::c_void) -> i32;
                }
                // Interrupt only this owned reader before joining it. No input
                // thread may survive and consume the next terminal command.
                unsafe {
                    CancelSynchronousIo(thread.as_raw_handle());
                }
            }
            let _ = thread.join();
        }
    }
}

// These tests run the guest's side on the host: the Python script with the
// host's Python, and capture against the host's own files.
#[cfg(all(test, unix))]
mod private_files_tests {
    use super::*;
    use std::io::Write;

    struct HostFiles;
    impl GuestFiles for HostFiles {
        async fn entry<'a>(&'a self, path: &'a str) -> Result<GuestEntry, Failure> {
            Ok(match std::fs::symlink_metadata(path) {
                Ok(meta) if meta.is_symlink() => GuestEntry::Link,
                Ok(meta) if meta.is_file() => GuestEntry::File { size: meta.len() },
                Ok(_) => GuestEntry::Other,
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => GuestEntry::Missing,
                Err(_) => return Err(capture_failed()),
            })
        }
        async fn read<'a>(&'a self, path: &'a str, size: u64) -> Result<Vec<u8>, Failure> {
            let data = std::fs::read(path).map_err(|_| capture_failed())?;
            if data.len() as u64 > size {
                return Err(capture_failed());
            }
            Ok(data)
        }
    }
    async fn capture(
        names: &[&std::path::Path],
    ) -> Result<std::collections::BTreeMap<String, Vec<u8>>, Failure> {
        let names: Vec<_> = names
            .iter()
            .map(|p| p.to_str().unwrap().to_owned())
            .collect();
        capture_files(&HostFiles, &names).await
    }

    #[tokio::test]
    async fn credentials_enter_on_stdin_and_leave_only_as_regular_unlinked_files() {
        let dir = tempfile::tempdir().unwrap();
        // Both directions refuse any linked ancestor; macOS temporary directories have one.
        let root = dir.path().canonicalize().unwrap();
        let path = root.join("tool/auth.json");
        let put = |path: &std::path::Path| {
            let request = serde_json::json!({path.to_str().unwrap(): "Zml4dHVyZQ=="});
            let mut child = std::process::Command::new("python3")
                .args(["-I", "-c", PRIVATE_FILES])
                .stdin(std::process::Stdio::piped())
                .stdout(std::process::Stdio::piped())
                .stderr(std::process::Stdio::piped())
                .spawn()
                .unwrap();
            child
                .stdin
                .take()
                .unwrap()
                .write_all(serde_json::to_string(&request).unwrap().as_bytes())
                .unwrap();
            child.wait_with_output().unwrap()
        };
        let written = put(&path);
        assert!(written.status.success());
        assert!(written.stdout.is_empty());
        assert_eq!(std::fs::read(&path).unwrap(), b"fixture");
        let missing = root.join("tool/missing.json");
        let files = capture(&[&path, &missing]).await.unwrap();
        assert_eq!(
            files,
            [(path.to_str().unwrap().to_owned(), b"fixture".to_vec())].into()
        );

        // Only a regular file at an absolute path without `..` is captured.
        let relative = std::path::Path::new("tool/auth.json");
        let parent = root.join("tool/../tool/auth.json");
        for refused in [relative, &parent, &root.join("tool")] {
            assert!(capture(&[refused]).await.is_err(), "{refused:?}");
        }
        // A capture larger than a reply refuses the whole capture.
        let large = root.join("tool/large");
        std::fs::File::create(&large)
            .unwrap()
            .set_len(REPLY_LIMIT as u64 + 1)
            .unwrap();
        assert!(capture(&[&path, &large]).await.is_err());
        std::fs::remove_file(&large).unwrap();

        // A link at the file or at any ancestor refuses both directions.
        let linked = root.join("linked");
        std::os::unix::fs::symlink(root.join("tool"), &linked).unwrap();
        assert!(capture(&[&linked.join("auth.json")]).await.is_err());
        assert!(!put(&linked.join("other.json")).status.success());
        std::fs::remove_file(&path).unwrap();
        std::os::unix::fs::symlink(&missing, &path).unwrap();
        assert!(capture(&[&path]).await.is_err());
        assert!(!put(&path).status.success());
    }
}

#[cfg(all(test, unix, feature = "host"))]
mod real_device;

#[cfg(test)]
mod stdin_tests;
