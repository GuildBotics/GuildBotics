//! A CI executor that interprets a few words (`echo`, `write`, `exit`, `wait`,
//! and `git`, which runs the host's Git in the work directory) and never
//! starts a VM: the stand-in for the runner's microVMs.
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use gb_runner::runner::{
    Api, ApiError,
    executor::{self, Executor, Health, ImageLock, JobRun, Outcome},
};
use tokio::sync::{mpsc, watch};

/// What a run got: (image, cpus, memory MiB, timeout s, work quota MiB).
pub type Ran = (String, u32, u64, u64, u64);

pub struct Fake {
    pub(crate) ready: AtomicBool,
    pub(crate) controlled: bool,
    pub(crate) finishes: Mutex<std::collections::BTreeMap<String, Arc<tokio::sync::Notify>>>,
    pub(crate) sync_blocked: AtomicBool,
    pub(crate) sync_failed: AtomicBool,
    /// The image cache is held (by a pull or a load): checks wait.
    pub(crate) hold_images: AtomicBool,
    pub(crate) change_image_on_resolve: AtomicBool,
    pub(crate) changed_image: AtomicBool,
    /// What every run got.
    pub(crate) ran: std::sync::Mutex<Vec<Ran>>,
    /// Jobs that reached `wait`, after source fetching and checkout.
    pub(crate) waiting: std::sync::atomic::AtomicUsize,
    /// `wait`s that saw the stop (an aborted run never does).
    pub(crate) stopped: std::sync::atomic::AtomicUsize,
}

impl Default for Fake {
    fn default() -> Self {
        Self::new()
    }
}

impl Fake {
    pub fn new() -> Self {
        Self {
            ready: AtomicBool::new(true),
            controlled: false,
            finishes: Default::default(),
            sync_blocked: AtomicBool::new(false),
            sync_failed: AtomicBool::new(false),
            hold_images: AtomicBool::new(false),
            change_image_on_resolve: AtomicBool::new(false),
            changed_image: AtomicBool::new(false),
            ran: Default::default(),
            waiting: Default::default(),
            stopped: Default::default(),
        }
    }

    fn held_digest(&self, image: &str) -> String {
        if self.changed_image.load(Ordering::SeqCst) {
            digest_of(&format!("updated-{image}"))
        } else {
            digest_of(image)
        }
    }
}

impl Fake {
    pub(crate) async fn wait(&self, id: &str, mut cancel: watch::Receiver<bool>) -> Outcome {
        self.waiting.fetch_add(1, Ordering::SeqCst);
        let finish = Arc::new(tokio::sync::Notify::new());
        if self.controlled {
            self.finishes
                .lock()
                .unwrap()
                .insert(id.into(), finish.clone());
        }
        tokio::select! {
            biased;
            _ = cancel.wait_for(|stop| *stop) => {
                self.stopped.fetch_add(1, Ordering::SeqCst);
                Outcome::Cancelled
            }
            _ = finish.notified(), if self.controlled => Outcome::Exited(0),
        }
    }
}

/// The configuration digest the fake cache holds `image` as.
pub(crate) fn digest_of(image: &str) -> String {
    format!(
        "sha256:{}",
        crate::util::hex(&crate::util::sha256(image.as_bytes()))
    )
}

impl Executor for Fake {
    async fn synchronize(&self, _api: &Api) -> Result<(), ApiError> {
        if self.sync_blocked.load(Ordering::SeqCst) {
            std::future::pending::<()>().await;
        }
        if self.sync_failed.load(Ordering::SeqCst) {
            return Err(ApiError::Other("broken archive".into()));
        }
        Ok(())
    }
    async fn inventory(&self, _api: &Api) -> Result<executor::Inventory, ApiError> {
        Ok(executor::Inventory {
            detail: None,
            images: vec![crate::ci::images::Image {
                reference: "alpine".into(),
                architecture: crate::ci::images::architecture().into(),
                digest: self.held_digest("alpine"),
            }],
        })
    }
    fn name(&self) -> &'static str {
        "fake"
    }
    async fn health(&self) -> Health {
        let ready = self.ready.load(Ordering::SeqCst);
        Health {
            ready,
            detail: (!ready).then(|| "fake executor switched off".to_string()),
        }
    }
    async fn resolve_image(
        &self,
        image: &str,
        _: &mpsc::Sender<Vec<u8>>,
    ) -> Result<(Option<String>, ImageLock), String> {
        if self.hold_images.load(Ordering::SeqCst) {
            std::future::pending::<()>().await;
        }
        if self.change_image_on_resolve.swap(false, Ordering::SeqCst) {
            self.changed_image.store(true, Ordering::SeqCst);
        }
        Ok((Some(self.held_digest(image)), ImageLock::default()))
    }
    async fn run(
        &self,
        job: JobRun<'_>,
        log: mpsc::Sender<Vec<u8>>,
        cancel: watch::Receiver<bool>,
    ) -> Outcome {
        self.ran.lock().unwrap().push((
            job.job.image.clone(),
            job.cpus,
            job.memory_mib,
            job.timeout_secs,
            job.work_quota_mib,
        ));
        for c in &job.job.commands {
            let words: Vec<&str> = c.split_whitespace().collect();
            match words.as_slice() {
                ["echo", rest @ ..] => {
                    let _ = log.send(format!("{}\n", rest.join(" ")).into_bytes()).await;
                }
                ["write", path, content] => {
                    let p = job.work.join(path);
                    std::fs::create_dir_all(p.parent().unwrap()).unwrap();
                    std::fs::write(p, content).unwrap();
                }
                ["git", args @ ..] => {
                    let _ = log.send(git(job.work, args).into_bytes()).await;
                }
                ["print-env", name] => {
                    let value = job.env.iter().find(|(key, _)| key == name);
                    let text = value.map_or("(unset)", |(_, value)| value.as_str());
                    log.send(format!("{name}={text}\n").into_bytes())
                        .await
                        .unwrap();
                }
                ["exit", code] => return Outcome::Exited(code.parse().unwrap()),
                ["wait"] => return self.wait(job.attempt_id, cancel).await,
                _ => return Outcome::Exited(127),
            }
        }
        // The image of `/work` the collecting VM left for the cache.
        if job.save_cache && job.job.cache.is_some() {
            std::fs::write(job.cache_disk, b"cached").unwrap();
            *job.kept_data = Some(6);
        }
        Outcome::Exited(0)
    }
    async fn sweep(&self) {}
}

/// Runs Git isolated from the user's configuration; returns its output.
pub(crate) fn git(dir: &Path, args: &[&str]) -> String {
    let home = dir.join("..").join("git-home");
    std::fs::create_dir_all(&home).unwrap();
    let global = home.join("gitconfig");
    std::fs::write(&global, "").unwrap();
    let out = std::process::Command::new("git")
        .current_dir(dir)
        .args(["-c", "credential.helper=", "-c", "core.askPass="])
        .args(args)
        .env("HOME", &home)
        .env("GIT_CONFIG_NOSYSTEM", "1")
        .env("GIT_CONFIG_GLOBAL", &global)
        .env("GIT_TERMINAL_PROMPT", "0")
        .env("GIT_ASKPASS", "/usr/bin/false")
        .env("GIT_AUTHOR_NAME", "Test")
        .env("GIT_AUTHOR_EMAIL", "test@example.invalid")
        .env("GIT_COMMITTER_NAME", "Test")
        .env("GIT_COMMITTER_EMAIL", "test@example.invalid")
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8(out.stdout).unwrap()
}
