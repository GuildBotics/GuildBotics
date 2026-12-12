//! Executors: where a job's commands run. The one implementation is
//! microsandbox (one microVM per job), driven through the SDK.
//! There is no host executor: when the executor is unusable, jobs conclude
//! `startup_failure`.

mod ram_workspace;
mod sdk;

use super::resources;
use crate::ci::queue::{AttemptResources, PhaseResources};
use gb_base::files::FileLock;
use std::collections::{BTreeMap, BTreeSet};
use std::future::Future;
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::time::{Duration, Instant};

use tokio::sync::{mpsc, watch};

use crate::ci::pipeline::JobDef;

/// How long pulling or loading an image may take (a GiB-sized archive).
pub const IMAGE_TRANSFER: Duration = Duration::from_secs(1800);

/// An image in the SDK cache.
#[derive(Clone, Debug, serde::Serialize)]
pub struct ImageInfo {
    pub reference: String,
    #[serde(skip)]
    pub architecture: Option<String>,
    /// The manifest digest, which `docker save` and `msb load` re-encode.
    pub digest: String,
    /// The configuration digest, which survives saving and loading: it
    /// tells which version of a tag a job ran on.
    pub config_digest: String,
    pub size_bytes: u64,
    pub created_at: String,
}

#[derive(Clone, Debug)]
pub struct Health {
    pub ready: bool,
    pub detail: Option<String>,
}

/// One job, with the CPUs, memory, and time limit the runner gives it.
pub struct JobRun<'a> {
    pub attempt_id: &'a str,
    pub peak_memory_mib: &'a mut Option<u64>,
    pub resources: &'a mut AttemptResources,
    /// Run by its `image`, the tag `Executor::resolve_image` checked.
    pub job: &'a JobDef,
    /// The lock that came with the image's check, held until the VM has
    /// picked the image.
    pub image_lock: ImageLock,
    pub cpus: u32,
    pub memory_mib: u64,
    pub ram_limits: Option<crate::ci::config::JobLimits>,
    /// What the job may write to `/work` beyond what it holds at the start.
    pub work_quota_mib: u64,
    pub timeout_secs: u64,
    /// A host directory of this job only that carries archives between the
    /// host and `/work`, a disk of the job's own: it holds [`CHECKOUT`] and
    /// receives [`ARTIFACTS`]. Never mounted where the job's commands run.
    pub io: &'a Path,
    /// A hard link to the published raw image, used only as read-only backing.
    pub cache_base: Option<&'a Path>,
    /// A host path for the new raw image when the job saves one.
    pub cache_disk: &'a Path,
    /// What the commit tracks, as its index records it.
    pub tree: &'a super::workspace::Tree,
    /// The bytes of data the file system of the cache entry's image holds.
    pub cache_data: Option<u64>,
    /// Whether the restored generation matched the requested key. Reusing
    /// it skips saving only if preparation actually made it into `/work`.
    pub exact_cache: bool,
    /// Set to the bytes of data the file system of the image left at
    /// `cache_disk` holds, as the VM that kept the cached paths measured
    /// them, once there is one.
    pub kept_data: &'a mut Option<u64>,
    /// Whether to keep the job's cached paths for the cache.
    pub save_cache: bool,
    /// The host directory of the checkout; once the job ended, it holds
    /// what the job left at its artifacts' paths.
    pub work: &'a Path,
    pub network: bool,
    /// Environment of the job's commands (no secrets: CI metadata only).
    pub env: Vec<(String, String)>,
}

#[derive(Debug, PartialEq)]
pub enum Outcome {
    /// The commands ran; the exit code of the first failing one (or 0).
    Exited(i32),
    TimedOut,
    Cancelled,
    /// The commands never started (the reason).
    StartupFailure(String),
}

impl Outcome {
    fn returns_artifacts(&self) -> bool {
        matches!(self, Self::Exited(_) | Self::TimedOut)
    }

    fn saves_cache(&self, requested: bool, used_exact_cache: bool) -> bool {
        *self == Self::Exited(0) && requested && !used_exact_cache
    }
}

/// A lock of the image cache ([`Microsandbox::lock_images`]), released when dropped.
#[derive(Default)]
pub struct ImageLock {
    _lock: Option<FileLock>,
    digest: Option<String>,
}

pub struct Inventory {
    pub images: Vec<crate::ci::images::Image>,
    pub detail: Option<String>,
}

pub trait Executor: Send + Sync {
    fn name(&self) -> &'static str;
    fn machine(&self) -> Option<crate::ci::api::Machine> {
        None
    }
    fn ram_unsupported_images(&self, _images: &[crate::ci::images::Image]) -> BTreeSet<String> {
        BTreeSet::new()
    }
    fn inventory(
        &self,
        api: &super::Api,
    ) -> impl Future<Output = Result<Inventory, super::ApiError>> + Send;
    fn synchronize(
        &self,
        _api: &super::Api,
    ) -> impl Future<Output = Result<(), super::ApiError>> + Send {
        async { Ok(()) }
    }
    fn health(&self) -> impl Future<Output = Health> + Send;
    /// The configuration digest of the image the cache holds under the
    /// job's `image`, or `None` when it holds none (telling `log` when it
    /// waits for a pull or a load). The lock that comes with the answer keeps
    /// the cache from re-pointing the tag until `run` has started the job, so
    /// that the job runs the image of that digest.
    fn resolve_image(
        &self,
        image: &str,
        log: &mpsc::Sender<Vec<u8>>,
    ) -> impl Future<Output = Result<(Option<String>, ImageLock), String>> + Send;
    /// Runs the job; output goes to `log`, `cancel` turning true stops it.
    fn run(
        &self,
        job: JobRun<'_>,
        log: mpsc::Sender<Vec<u8>>,
        cancel: watch::Receiver<bool>,
    ) -> impl Future<Output = Outcome> + Send;
    /// Removes leftovers of earlier runs of this runner.
    fn sweep(&self) -> impl Future<Output = ()> + Send;
}

// ---------------------------------------------------------------- microsandbox

/// `<machine root>/runner` (short on every OS, outside OS temp directories).
pub fn runner_home() -> PathBuf {
    gb_base::home::machine_root()
        .unwrap_or_else(|_| PathBuf::from(".guildbotics"))
        .join("runner")
}

/// A stand-in for the image cache of a runtime home in other crates' tests:
/// inspecting it finds only the images it holds, without the SDK.
#[cfg(feature = "test-support")]
pub mod double {
    use super::ImageInfo;
    use std::{
        collections::BTreeMap,
        path::{Path, PathBuf},
        sync::{LazyLock, Mutex},
    };
    static HELD: LazyLock<Mutex<BTreeMap<PathBuf, Vec<ImageInfo>>>> =
        LazyLock::new(Default::default);
    /// Removes the stand-in when dropped.
    pub struct Held(PathBuf);
    impl Drop for Held {
        fn drop(&mut self) {
            HELD.lock().unwrap().remove(&self.0);
        }
    }
    /// Stands `images` in for the image cache under the runtime home `home`.
    pub fn hold(home: &Path, images: Vec<ImageInfo>) -> Held {
        HELD.lock().unwrap().insert(home.to_owned(), images);
        Held(home.to_owned())
    }
    pub(super) fn held(home: &Path) -> Option<Vec<ImageInfo>> {
        HELD.lock().unwrap().get(home).cloned()
    }
}

pub struct Microsandbox {
    home: PathBuf,
    snapshots: Option<PathBuf>,
    /// Label value that marks this runner's sandboxes.
    runner: String,
    health: tokio::sync::Mutex<Option<(Instant, Health)>>,
    started: std::sync::Mutex<BTreeSet<String>>,
    ram_unsupported: std::sync::Mutex<BTreeMap<String, Instant>>,
}

impl Microsandbox {
    pub fn runner(home: PathBuf, runner: &str, snapshots: Option<PathBuf>) -> Self {
        Self {
            home,
            snapshots,
            runner: runner.to_owned(),
            health: tokio::sync::Mutex::new(None),
            started: std::sync::Mutex::new(BTreeSet::new()),
            ram_unsupported: std::sync::Mutex::new(BTreeMap::new()),
        }
    }

    #[cfg(feature = "host")]
    pub fn hub(home: PathBuf, runner: &str) -> Self {
        if let Err(error) = gb_vm::ensure(&home) {
            tracing::warn!("installing the Hub runtime failed: {error}");
        }
        Self::runner(home, runner, None)
    }

    pub fn home(&self) -> &Path {
        &self.home
    }

    /// The SDK's installed runtime executable, shown in CI settings.
    pub fn runtime_binary(&self) -> Result<PathBuf, String> {
        gb_vm::check_runtime(&self.home)?;
        let [binary, _] = gb_vm::placed_files(&self.home);
        Ok(binary)
    }

    /// The cached image `reference`, or `None` when the cache has none.
    pub async fn inspect(&self, reference: &str) -> Result<Option<ImageInfo>, String> {
        #[cfg(feature = "test-support")]
        if let Some(held) = double::held(&self.home) {
            return Ok(held.into_iter().find(|image| image.reference == reference));
        }
        self.sdk_inspect(reference).await
    }

    /// Every image of the cache a job can name by tag.
    pub async fn images(&self) -> Result<Vec<ImageInfo>, String> {
        let mut images = Vec::new();
        for reference in self.references().await? {
            if !gb_vm::digest_reference(&reference)
                && let Some(image) = self.inspect(&reference).await?
            {
                images.push(image);
            }
        }
        Ok(images)
    }

    /// The Hub sweeps all workspace snapshots separately.
    pub async fn collect(&self) {
        if let Some(snapshots) = &self.snapshots
            && let Err(error) =
                gb_vm::sweep_images(&self.home, std::slice::from_ref(snapshots)).await
        {
            tracing::warn!("collecting unused runner images failed: {error}");
        }
    }

    /// Locks the image cache. The lock is a file of `MSB_HOME`, so that it
    /// holds across the processes sharing the cache (the service, its
    /// runner, `guildbotics runner pull`). Pulls and loads hold it exclusively; a
    /// job holds it shared from checking its image until its VM has started.
    /// Waiting polls (`waiting` is called once when it starts), so that it
    /// ends with the future: a cancelled job or a stopping service leaves no
    /// thread blocked on the lock.
    pub async fn lock_images(
        &self,
        exclusive: bool,
        waiting: impl FnOnce(),
    ) -> Result<ImageLock, String> {
        let fail = |e: std::io::Error| format!("cannot lock the image cache: {e}");
        std::fs::create_dir_all(&self.home).map_err(fail)?;
        let mut file = std::fs::OpenOptions::new()
            .create(true)
            .truncate(false)
            .write(true)
            .open(self.home.join(gb_vm::IMAGE_LOCK))
            .map_err(fail)?;
        let mut waiting = Some(waiting);
        loop {
            match FileLock::try_whole_file(file, !exclusive).map_err(fail)? {
                Ok(lock) => {
                    return Ok(ImageLock {
                        _lock: Some(lock),
                        digest: None,
                    });
                }
                Err(unlocked) => file = unlocked,
            }
            if let Some(w) = waiting.take() {
                w();
            }
            tokio::time::sleep(Duration::from_millis(200)).await;
        }
    }

    /// Pulls a tag; the caller holds the exclusive image lock.
    pub async fn pull(&self, reference: &str) -> Result<(), String> {
        gb_vm::backend(&self.home).await?;
        tokio::time::timeout(IMAGE_TRANSFER, gb_vm::pull_image(reference))
            .await
            .map_err(|_| format!("pulling {reference} timed out"))?
    }

    /// Loads a docker save / OCI archive under the exclusive image lock.
    pub async fn load(&self, archive: &Path) -> Result<Vec<String>, String> {
        Ok(self
            .sdk_load(archive, Vec::new())
            .await?
            .into_iter()
            .map(|image| image.reference().to_owned())
            .collect())
    }

    /// Load one configuration under exactly the requested tag.
    pub async fn load_as(&self, archive: &Path, reference: &str) -> Result<(), String> {
        self.sdk_load(archive, vec![reference.to_owned()])
            .await
            .map(|_| ())
    }

    fn sandbox_name(id: &str) -> String {
        format!("bv-job-{}", id.to_lowercase())
    }

    /// The volume of a job's `/tmp`. Volumes carry no labels, so the name
    /// tells this runner's apart (`sweep`).
    fn tmp_volume(&self, id: &str) -> String {
        format!("bv-tmp-{}-{id}", self.runner)
    }

    /// The volume of a job's `/work`, named like its `/tmp`'s.
    fn work_volume(&self, id: &str) -> String {
        format!("bv-work-{}-{id}", self.runner)
    }

    fn cache_volume(&self, id: &str) -> String {
        format!("bv-cache-{}-{id}", self.runner)
    }

    /// The name of the new `/work` that replaces `name` when the cache entry
    /// is dropped.
    fn fresh_volume(name: &str) -> String {
        format!("{name}{FRESH}")
    }

    async fn problem(&self) -> Option<String> {
        if let Err(error) = gb_vm::check_runtime(&self.home) {
            return Some(error);
        }
        #[cfg(target_os = "linux")]
        if let Err(error) = std::fs::OpenOptions::new()
            .read(true)
            .write(true)
            .open("/dev/kvm")
        {
            return Some(format!("Cannot open /dev/kvm: {error}"));
        }
        let git = tokio::process::Command::new("git")
            .arg("--version")
            .stdin(Stdio::null())
            .output()
            .await;
        if !git.is_ok_and(|out| out.status.success()) {
            return Some(
                "git is not on the runner's PATH (the runner checks the source out with it)".into(),
            );
        }
        gb_vm::backend(&self.home).await.err()
    }
}

fn after_drive(dir: &str) -> &str {
    match dir.as_bytes() {
        [d, b':', b'\\', ..] if d.is_ascii_alphabetic() => &dir[2..],
        _ => dir,
    }
}

/// The spelling of the canonical directory that Git accepts. Use a plain
/// Windows drive path only if it names the same canonical directory.
pub fn plain_path(
    dir: PathBuf,
    resolve: impl Fn(&Path) -> std::io::Result<PathBuf>,
) -> std::io::Result<PathBuf> {
    let Some(plain) = dir.to_str().and_then(|s| s.strip_prefix(r"\\?\")) else {
        return Ok(dir);
    };
    if after_drive(plain).len() < plain.len() && resolve(Path::new(plain)).is_ok_and(|p| p == dir) {
        return Ok(PathBuf::from(plain));
    }
    Err(std::io::Error::other(format!(
        "{} has no drive path naming it",
        dir.display()
    )))
}

/// The uid and gid of the fixed non-root user a job's commands run as.
pub use crate::ci::pipeline::JOB_USER_ID;

/// The size of the disk a job's `/tmp` is on: the size of the root disk msb
/// gives a VM by default, which Branvil keeps.
const TMP_DISK_MIB: u32 = 4096;

/// Where the transfer directory ([`JobRun::io`]) is mounted in the VMs that
/// prepare and collect `/work`.
pub const IO_MOUNT: &str = "/.branvil-io";
/// Where the collector mounts a new cache disk when saving. microsandbox
/// names a disk after its mount point and refuses a name with other than
/// letters, digits, `_` and `-`, so the path has no `.`.
const CACHE_MOUNT: &str = "/branvil-cache";
/// The archives of the transfer directory: the checkout unpacked into
/// `/work`, and the artifacts collected from it.
pub const CHECKOUT: &str = "checkout.tar";
/// The names of the checkout's members, as the bytes of their headers, one
/// per line ([`super::workspace::list_members`]).
const MEMBERS: &str = "checkout.members";
pub const ARTIFACTS: &str = "artifacts.tar";
/// The marks the preparing VM leaves in the transfer directory when `/work`
/// could not keep the cache entry it started from, and when the image has
/// no `resize2fs` to grow the entry's file system to the disk.
const CACHE_DROPPED: &str = "cache.dropped";
const CACHE_UNGROWN: &str = "cache.ungrown";
/// The KiB used on the cache disk after the collecting VM copied the cached
/// paths and flushed the disk. Without this mark the disk is discarded.
const CACHE_KEPT: &str = "cache.kept";
/// The time limit of a VM that prepares or collects `/work`.
const HELPER_SECS: u64 = 3600;
/// How long a job stopped at its timeout may take to flush its disks.
const TIMEOUT_FLUSH: Duration = Duration::from_secs(30);

/// An ext4 block group: 32768 blocks of 4 KiB.
const GROUP_MIB: u64 = 128;

/// The suffix of the volume of a new `/work` ([`Microsandbox::fresh_volume`]).
const FRESH: &str = "-new";

/// The size of a job's `/work`, which the checkout's archive is unpacked
/// into: the quota, plus twice its size (a disk's blocks and inodes hold many
/// small files in more than the archive's bytes) and room for the file
/// system, plus the bytes of data the cache entry's image already holds,
/// rounded up to whole ext4 block groups: msb refuses a disk whose last,
/// partial group is too small for its metadata (16642 MiB, the default quota
/// with a small checkout, ends in a group of 2 MiB).
fn work_disk_mib(quota_mib: u64, checkout: u64, cached: u64) -> u64 {
    (quota_mib + 2 * checkout.div_ceil(1 << 20) + 256 + cached.div_ceil(1 << 20))
        .next_multiple_of(GROUP_MIB)
}

/// A shell loop over `paths`, quoted, that sets `q` to each without its
/// trailing `/` and `link` to the first of its components but the last that
/// is a symbolic link, if any; the commands `body` run for each, in the
/// current directory.
fn each_path(paths: &[&str], body: &str) -> String {
    let mut s = String::from("set -f\nfor p in");
    for p in paths {
        s.push_str(&format!(" '{}'", p.replace('\'', "'\\''")));
    }
    let check =
        "[ -n \"$link\" ] || [ -z \"$c\" ] || [ ! -h \"./$c\" ] || link=$c; c=${c:+$c/}$part";
    s.push_str(&format!(
        "; do\n  q=${{p%/}}; c=; link=\n  IFS=/; for part in $q; do {check}; done; unset IFS\n{body}\ndone\nset +f\n"
    ));
    s
}

/// How `/work` starts from a cache entry's image: whether its file system is
/// smaller than the disk, whether it leaves the quota without growing, and
/// its size.
struct Restore {
    grow: bool,
    ungrown_fits: bool,
    fs_mib: u64,
}

/// Unpacks the checkout into `work`, a disk msb gives to root. When the disk
/// is a cache entry's image (`restore`), which holds the cached paths only,
/// the checkout goes over them, after its file system was grown to the whole
/// disk when it is smaller (an image without `resize2fs` keeps the entry's
/// file system when that still leaves the quota, and [`CACHE_UNGROWN`] says
/// so). Should the growing fail, should a member of the checkout's archive
/// (`.git` included) be at or below a symbolic link of the entry (unpacking
/// would write through it, wherever it points: [`MEMBERS`] and the entry's
/// links, both as raw bytes and whatever their number, meet in `awk`; a
/// `find` that fails, which then prints no last `/`, and a link whose path
/// holds a newline anywhere, which a line cannot carry, count as links
/// there), or
/// should the checkout not unpack
/// over them, it stops there and [`CACHE_DROPPED`] says so: the runner then prepares a new, empty disk without the entry. The
/// entry's other links stay; a cached path through a link of the commit gets
/// no entry ([`super::workspace::Tree::link_on`]). Otherwise it hands `work`
/// to the job's user, and flushes: microsandbox stops the VM when its
/// command ends, and what the guest has not written to the disk can be lost.
fn helper_phase<'a>(resources: &'a mut AttemptResources, what: &str) -> &'a mut PhaseResources {
    if what == "collect" {
        &mut resources.save
    } else {
        &mut resources.restore
    }
}

fn prepare_script(work: &str, io: &str, restore: Option<&Restore>) -> String {
    let unpack = format!("tar -xf {io}/{CHECKOUT} -C {work}");
    let mut s = String::from("set -e\n");
    if let Some(r) = restore {
        let without = if r.ungrown_fits {
            format!("echo ungrown >{io}/{CACHE_UNGROWN}")
        } else {
            "false".into()
        };
        let grown = if r.grow {
            format!(
                "if command -v resize2fs >/dev/null; then resize2fs \"$(df -P {work} | awk 'NR == 2 {{print $1}}')\" >/dev/null; else {without}; fi"
            )
        } else {
            "true".into()
        };
        // Every component of every member against the entry's links.
        let below = format!(
            "(cd {work} && nl=$(printf '\\nx') && nl=${{nl%x}} && [ \"$(find . -type l -path \"*$nl*\" && echo /)\" = / ] && awk 'BEGIN {{ f = \"find . -type l && echo /\"; while ((f | getline l) > 0) {{ if (l == \"/\") done = 1; sub(/^\\.\\//, \"\", l); link[l] = 1 }} if (!done) bad = 1 }} {{ n = split($0, c, \"/\"); q = \"\"; for (i = 1; i <= n; i++) {{ if (c[i] == \"\") continue; q = (q == \"\") ? c[i] : (q \"/\" c[i]); if (q in link) bad = 1 }} }} END {{ exit bad }}' {io}/{MEMBERS})"
        );
        s.push_str(&format!(
            "grown() {{ {grown}; }}\nif ! grown || ! {below} || ! {unpack}; then\n  echo dropped >{io}/{CACHE_DROPPED}\n  exit 0\nfi\n"
        ));
    } else {
        s.push_str(&format!("{unpack}\n"));
    }
    s.push_str(&format!(
        "chown -R {JOB_USER_ID}:{JOB_USER_ID} {work}\nsync\n"
    ));
    s
}

/// Streams the selected paths into the new cache disk. The producer's
/// success mark and the extractor's exit status both gate CACHE_KEPT.
fn keep_script(disk: &str, io: &str, cached: &[&str]) -> String {
    let pick = pick_paths(cached);
    format!(
        "{pick}rm -f {packed}\nif [ $# -gt 0 ]; then\n  {{ tar -cf - \"$@\" && : >{packed}; }} | tar -xpf - -C {disk}\n  [ -f {packed} ]\nfi\nsync\nused=$(df -Pk {disk} | awk 'NR == 2 {{print $3}}')\n[ -n \"$used\" ]\necho \"$used\" >{io}/{CACHE_KEPT}\n",
        packed = format_args!("{io}/{CACHE_KEPT}.packed"),
    )
}

/// Retain a new cache image only after the guest completed and flushed it.
async fn keep_cache_disk(disk: PathBuf, returned: &Path, output: &Path) -> Result<u64, String> {
    let marker = returned.join(CACHE_KEPT);
    let bytes = crate::runner::workspace::open_returned(&marker, 64)
        .ok()
        .flatten()
        .and_then(|mut file| {
            let mut text = String::new();
            std::io::Read::read_to_string(&mut file, &mut text).ok()?;
            text.trim().parse::<u64>().ok()?.checked_mul(1024)
        });
    let _ = std::fs::remove_file(marker);
    let bytes = bytes.ok_or("copying the cached paths in the VM failed")?;
    let output = output.to_path_buf();
    super::blocking(move || {
        super::disk::flush(&disk)?;
        std::fs::hard_link(disk, output)
    })
    .await
    .map_err(|e| format!("keeping the cache image failed: {e}"))?;
    Ok(bytes)
}

/// Selects paths relative to the working directory without following links.
fn pick_paths(paths: &[&str]) -> String {
    let pick = each_path(
        paths,
        "  if [ -z \"$link\" ] && { [ -e \"./$q\" ] || [ -h \"./$q\" ]; }; then set -- \"$@\" \"./$q\"; fi",
    );
    format!("set --\n{pick}")
}

/// Packs those of `paths` (relative to the current directory) that exist
/// and go through no link (one at the end is packed as a link) into the
/// archive `name` of the directory `io`, an empty archive when there are
/// none, written in large blocks (writes through a mount are slow one by
/// one) and flushed (`conv=fsync`: the VM is removed once it ended, and a
/// write that does not reach `io` fails `dd`). It is written as
/// `<name>.part` and gets its name only once `tar` (whose status the
/// pipeline loses, so it leaves `<name>.packed`) and `dd` succeeded: a
/// failure, of any of them or of the marks, leaves no archive by that name.
fn pack_script(io: &str, name: &str, paths: &[&str]) -> String {
    let pick = pick_paths(paths);
    format!(
        "{pick}rm -f {done}\nif [ $# -gt 0 ]; then\n  {{ tar -cf - \"$@\" && : >{done}; }} | dd of={part} obs=4194304 conv=fsync 2>/dev/null || rm -f {done}\nelse\n  dd if=/dev/zero of={part} bs=10240 count=1 conv=fsync 2>/dev/null && : >{done} || rm -f {done}\nfi\nif [ -f {done} ]; then mv {part} {io}/{name}; fi\n",
        done = format!("{io}/{name}.packed"),
        part = format!("{io}/{name}.part"),
    )
}

/// Packs `artifacts` of `work` into their archive in `io`, which is not
/// there when it failed, then saves the cached paths to the new disk
/// ([`keep_script`]) when requested, in a shell of their own: [`CACHE_KEPT`] says that
/// all of it succeeded (and what the disk holds), and a failure of it only
/// keeps the disk out of the cache. A failure of the script itself (`work` not there, a mark that
/// cannot be removed, the rename) fails it, and the host keeps nothing.
fn collect_script(
    work: &str,
    io: &str,
    artifacts: &[&str],
    cache: Option<(&str, &[&str])>,
) -> String {
    let mut s = format!("set -e\ncd {work}\n");
    if !artifacts.is_empty() {
        s.push_str(&pack_script(io, ARTIFACTS, artifacts));
    }
    if let Some((disk, cached)) = cache {
        s.push_str(&format!(
            // No cached path holds a `:` (`pipeline::check_relative`): none
            // ends the here-document.
            "sh -e <<'BRANVIL:KEEP' || :\n{}BRANVIL:KEEP\n",
            keep_script(disk, io, cached)
        ));
    }
    s
}

/// The shell script a job runs: a flush when it exits (as for the helpers,
/// the VM stops when it ends), its output into the log file, `HOME` moved
/// to `/tmp/home` when the user cannot write the one the image gives it (or
/// it has none), then each command in its own shell.
fn job_script(commands: &[String]) -> String {
    let mut s = String::from("trap sync EXIT\n");
    s.push_str("[ -w \"$HOME\" ] || { export HOME=/tmp/home; mkdir -p \"$HOME\"; }\n");
    for c in commands {
        let q = c.replace('\'', "'\\''");
        s.push_str(&format!(
            "printf '\\n$ %s\\n' '{q}'\n/bin/sh -c '{q}' || exit $?\n"
        ));
    }
    s
}

struct JobDisk {
    name: String,
    /// The host file of the volume's image.
    path: PathBuf,
}

#[derive(Clone, Copy)]
enum DiskMount<'a> {
    Named(&'a str),
    Overlay(&'a Path),
}

struct HelperDisks<'a> {
    work: DiskMount<'a>,
    cache: Option<&'a JobDisk>,
}

impl<'a> HelperDisks<'a> {
    fn mounts(&self) -> impl Iterator<Item = (&'static str, DiskMount<'a>)> + use<'a> {
        [
            Some(("/work", self.work)),
            self.cache
                .map(|disk| (CACHE_MOUNT, DiskMount::Named(&disk.name))),
        ]
        .into_iter()
        .flatten()
    }
}

impl Executor for Microsandbox {
    fn machine(&self) -> Option<crate::ci::api::Machine> {
        let started = self.started.lock().unwrap();
        super::machine::sample(|| started.iter().cloned().collect())
    }

    fn ram_unsupported_images(&self, images: &[crate::ci::images::Image]) -> BTreeSet<String> {
        let mut unsupported = self.ram_unsupported.lock().unwrap();
        unsupported.retain(|digest, tested| {
            // A failed probe can be transient even when the image is unchanged.
            tested.elapsed() <= Duration::from_secs(300)
                && images.iter().any(|image| &image.digest == digest)
        });
        unsupported.keys().cloned().collect()
    }

    fn name(&self) -> &'static str {
        "microsandbox"
    }

    async fn synchronize(&self, api: &super::Api) -> Result<(), super::ApiError> {
        api.sync_images(self).await
    }
    async fn inventory(&self, _api: &super::Api) -> Result<Inventory, super::ApiError> {
        let mut images = Vec::new();
        let mut failures = Vec::new();
        for reference in self.references().await.map_err(super::ApiError::Other)? {
            if gb_vm::digest_reference(&reference) {
                continue;
            }
            match self.inspect(&reference).await {
                Ok(Some(i)) => images.push(crate::ci::images::Image {
                    reference: i.reference,
                    digest: i.config_digest,
                    architecture: crate::ci::images::architecture().into(),
                }),
                Ok(None) => failures.push(format!("Cached image {reference} was removed")),
                Err(e) => failures.push(format!("{reference}: {e}")),
            }
        }
        Ok(Inventory {
            images,
            detail: (!failures.is_empty())
                .then(|| format!("Cannot inspect cached images: {}", failures.join("; "))),
        })
    }

    async fn health(&self) -> Health {
        let mut cached = self.health.lock().await;
        if let Some((at, h)) = cached.as_ref()
            && at.elapsed() < Duration::from_secs(if h.ready { 300 } else { 30 })
        {
            return h.clone();
        }
        let problem = self.problem().await;
        let h = Health {
            ready: problem.is_none(),
            detail: problem,
        };
        *cached = Some((Instant::now(), h.clone()));
        h
    }

    async fn resolve_image(
        &self,
        image: &str,
        log: &mpsc::Sender<Vec<u8>>,
    ) -> Result<(Option<String>, ImageLock), String> {
        let mut lock = self
            .lock_images(false, || {
                let note = "[guildbotics] waiting for an image pull or load to finish\n";
                let _ = log.try_send(note.as_bytes().to_vec());
            })
            .await?;
        match self.inspect(image).await? {
            Some(i) if !crate::ci::pipeline::valid_digest(&i.config_digest) => Err(format!(
                "msb image inspect reports '{}' as the configuration digest of {image}, not sha256:<64 hex>",
                i.config_digest
            )),
            held => {
                lock.digest = held.map(|i| i.config_digest);
                Ok((lock.digest.clone(), lock))
            }
        }
    }

    async fn run(
        &self,
        mut job: JobRun<'_>,
        log: mpsc::Sender<Vec<u8>>,
        mut cancel: watch::Receiver<bool>,
    ) -> Outcome {
        let say = |text: String| {
            let log = log.clone();
            async move {
                let _ = log
                    .send(format!("[guildbotics] {text}\n").into_bytes())
                    .await;
            }
        };
        let checkout = std::fs::metadata(job.io.join(CHECKOUT)).map_or(0, |m| m.len());
        let cached_paths: Vec<&str> = job
            .job
            .cache
            .iter()
            .flat_map(|c| c.paths.iter().map(String::as_str))
            .collect();
        // A cached path through a link of the commit: unpacking the checkout
        // over an entry would write through it, so this run neither uses
        // nor keeps one.
        let linked = job.tree.link_on(cached_paths.iter().copied());
        let save_cache = job.save_cache && linked.is_none() && !cached_paths.is_empty();
        if let Some(p) = linked {
            say(format!("the cached path {p} goes through a symbolic link of the commit, which unpacking the checkout over the cache entry would write through; the job runs without the cache")).await;
        }
        let needed_mib = |cached: u64| {
            job.work_quota_mib + 2 * checkout.div_ceil(1 << 20) + 256 + cached.div_ceil(1 << 20)
        };
        let fresh_mib = work_disk_mib(job.work_quota_mib, checkout, 0);
        let mut disk_mib = fresh_mib;
        let name = self.work_volume(job.attempt_id);
        let overlay = job.cache_base.map(|base| base.with_file_name("work.qcow2"));
        let mut restore = None;
        if let (Some(base), Some(overlay), None) = (job.cache_base, &overlay, linked) {
            let (base, overlay) = (base.to_path_buf(), overlay.clone());
            let (archive, members) = (job.io.join(CHECKOUT), job.io.join(MEMBERS));
            let quota = job.work_quota_mib;
            let data = job.cache_data;
            match super::blocking(move || {
                let len = std::fs::metadata(&base)?.len();
                let fs = super::disk::ext4_bytes(&base)?;
                let data = data.unwrap_or_else(|| super::disk::allocated(&base).unwrap_or(len));
                // Keep at least the capacity of a prior, larger work disk.
                let mib = work_disk_mib(quota, checkout, data)
                    .max(len.div_ceil(1 << 20).next_multiple_of(GROUP_MIB));
                super::workspace::list_members(&archive, &members)?;
                let (created, mut usage) = resources::cache_operation(|| {
                    super::disk::create_work_overlay(&overlay, mib << 20)
                });
                let written = created?;
                usage.write_bytes = usage.write_bytes.or(Some(written));
                Ok((mib, fs, data, usage))
            })
            .await
            {
                Ok((mib, fs, data, usage)) => {
                    job.resources
                        .restore
                        .add_usage(usage.write_bytes, usage.cpu_ms);
                    disk_mib = mib;
                    restore = Some(Restore {
                        grow: fs < mib << 20,
                        // Without growing, it still leaves the quota.
                        ungrown_fits: fs >= needed_mib(data) << 20,
                        fs_mib: fs >> 20,
                    });
                }
                Err(e) => {
                    say(format!(
                        "the cache entry could not become /work ({e}); the job runs without it"
                    ))
                    .await
                }
            }
        }
        let mut disk = if let Some(overlay) = overlay.as_deref().filter(|_| restore.is_some()) {
            DiskMount::Overlay(overlay)
        } else {
            if let Err(e) = self.create_disk(&name, disk_mib).await {
                self.remove_volumes(Some(&[name])).await;
                return Outcome::StartupFailure(format!("Creating /work failed: {e}"));
            }
            DiskMount::Named(&name)
        };
        // The collecting VM may add an archive of /work's files to io.
        let collect_mib = disk_mib;
        let fresh_name = Self::fresh_volume(&name);
        let image_lock = std::mem::take(&mut job.image_lock);
        let preparing = Instant::now();
        let mut prep_script = prepare_script("/work", IO_MOUNT, restore.as_ref());
        if job.job.ram_workspace.is_some() && restore.is_some() {
            ram_workspace::probe(&mut prep_script, save_cache && !job.exact_cache);
        }
        let mut prepared = self
            .helper(
                &mut job,
                "prep",
                // It writes no more than a mark.
                1,
                HelperDisks {
                    work: disk,
                    cache: None,
                },
                &prep_script,
                &mut cancel,
            )
            .await;
        // When preparation drops the overlay, prepare an empty named
        // volume. The attempt directory keeps the overlay and its backing
        // file until all of the VMs have ended.
        let ungrown = std::fs::remove_file(job.io.join(CACHE_UNGROWN)).is_ok();
        let dropped = match &prepared {
            Ok(()) if std::fs::remove_file(job.io.join(CACHE_DROPPED)).is_ok() => {
                say("the cache entry was not kept (its file system could not grow to /work, a member of the checkout is at or below a symbolic link of the entry, or the checkout did not unpack over it); the job runs without it".into()).await;
                true
            }
            Err(Some(e)) if restore.is_some() => {
                say(format!(
                    "preparing /work from the cache entry failed ({e}); the job runs without it"
                ))
                .await;
                true
            }
            _ => false,
        };
        if dropped && *cancel.borrow() {
            prepared = Err(None);
        } else if dropped {
            disk_mib = fresh_mib;
            prepared = match self.create_disk(&fresh_name, disk_mib).await {
                Ok(_) => {
                    disk = DiskMount::Named(&fresh_name);
                    // A sandbox of its own name too.
                    self.helper(
                        &mut job,
                        "prep-new",
                        1,
                        HelperDisks {
                            work: disk,
                            cache: None,
                        },
                        &prepare_script("/work", IO_MOUNT, None),
                        &mut cancel,
                    )
                    .await
                }
                Err(e) => Err(Some(format!("creating a new /work: {e}"))),
            };
        } else if ungrown {
            let fs = restore.as_ref().map_or(0, |r| r.fs_mib);
            say(format!("the image has no resize2fs: /work keeps the cache entry's file system, {fs} MiB rather than {disk_mib} MiB")).await;
        }
        let restored = restore.is_some() && !dropped && prepared.is_ok();
        let used_exact_cache = job.exact_cache && restored;
        let cache_name = self.cache_volume(job.attempt_id);
        let make_cache = || async {
            match self.create_disk(&cache_name, disk_mib).await {
                Ok(path) => Some(JobDisk {
                    name: cache_name.clone(),
                    path,
                }),
                Err(e) => {
                    say(format!(
                        "cache save skipped: creating the cache volume failed: {e}"
                    ))
                    .await;
                    None
                }
            }
        };
        let mut ram = None;
        let mut outcome = match prepared {
            Err(e) => {
                drop(image_lock);
                match e {
                    None => Outcome::Cancelled,
                    Some(e) => Outcome::StartupFailure(format!("Preparing /work failed: {e}")),
                }
            }
            Ok(()) => {
                say(format!(
                    "/work prepared in {} ms",
                    preparing.elapsed().as_millis()
                ))
                .await;
                if let Some(config) = &job.job.ram_workspace
                    && restored
                {
                    let tools = ram_workspace::take_probe(&job);
                    if let Some(digest) = &image_lock.digest {
                        let mut unsupported = self.ram_unsupported.lock().unwrap();
                        if tools {
                            unsupported.remove(digest);
                        } else {
                            unsupported.insert(digest.clone(), Instant::now());
                        }
                    }
                    match ram_workspace::RamWorkspace::select(
                        config,
                        &job,
                        collect_mib,
                        save_cache && !used_exact_cache,
                        tools,
                        || self.machine(),
                    ) {
                        Ok(selected) => ram = Some(selected),
                        Err(reason) => {
                            say(format!("RAM workspace disabled: {reason}; using disk")).await
                        }
                    }
                } else if job.job.ram_workspace.is_some() {
                    say("RAM workspace disabled: no cache was restored; using disk".into()).await;
                }
                let running = Box::pin(self.sdk_job(
                    &mut job,
                    (disk, ram.as_ref()),
                    image_lock,
                    &log,
                    &mut cancel,
                ));
                if let Some(ram) = ram.as_ref().filter(|ram| ram.saving_cache()) {
                    let (outcome, provisioned) = ram.run_with_cache(running, make_cache()).await;
                    if let Err(error) = provisioned {
                        say(format!(
                            "cache save skipped: preparing the cache image failed: {error}"
                        ))
                        .await;
                    }
                    outcome
                } else {
                    running.await
                }
            }
        };
        let removing = Instant::now();
        // The job's VM has ended; only then is `/work` collected, so that
        // nothing it left running changes what is packed.
        if let Some(ram) = &ram
            && let Outcome::Exited(code) = outcome
            && !ram.active()
            && !ram.used_disk()
        {
            outcome = Outcome::StartupFailure(format!(
                "RAM workspace setup exited with code {code} before starting the job"
            ));
        }
        let artifacts: Vec<&str> = if outcome.returns_artifacts() {
            job.job
                .artifacts
                .iter()
                .flat_map(|a| a.paths.iter().map(String::as_str))
                .collect()
        } else {
            Vec::new()
        };
        let ram_archive = ram
            .as_ref()
            .filter(|ram| !ram.used_disk())
            .map(|ram| ram.returned.join(ARTIFACTS));
        let saving = outcome.saves_cache(save_cache, used_exact_cache);
        if outcome == Outcome::Exited(0) && save_cache && used_exact_cache {
            say("cache save skipped: /work used the exact key".into()).await;
        }
        let cache = if saving && ram_archive.is_none() {
            make_cache().await
        } else {
            None
        };
        // Only what the collecting VM writes counts: nothing an earlier VM
        // with `io` left there.
        for name in [ARTIFACTS, CACHE_KEPT] {
            for suffix in ["", ".part", ".packed"] {
                let _ = std::fs::remove_file(job.io.join(format!("{name}{suffix}")));
            }
        }
        let check_archive = if ram_archive.is_none() && (!artifacts.is_empty() || cache.is_some()) {
            let collecting = Instant::now();
            let script = collect_script(
                "/work",
                IO_MOUNT,
                &artifacts,
                cache
                    .as_ref()
                    .map(|_| (CACHE_MOUNT, cached_paths.as_slice())),
            );
            // As for the job's VM: the image the tag names stays put until
            // the VM has picked it.
            // A stop does not wait for a load that holds the cache.
            let locked = tokio::select! {
                l = self.lock_images(false, || {}) => l.map_err(Some),
                Ok(_) = cancel.wait_for(|stop| *stop) => Err(None),
            };
            let collected = match locked {
                Ok(_lock) => {
                    self.helper(
                        &mut job,
                        "collect",
                        collect_mib,
                        HelperDisks {
                            work: disk,
                            cache: cache.as_ref(),
                        },
                        &script,
                        &mut cancel,
                    )
                    .await
                }
                Err(e) => Err(e),
            };
            match collected {
                Ok(()) => {
                    say(format!(
                        "/work collected in {} ms",
                        collecting.elapsed().as_millis()
                    ))
                    .await;
                    true
                }
                Err(e) => {
                    // A stop while only the cache was collected leaves the
                    // job's end as it was.
                    if e.is_none() && !artifacts.is_empty() {
                        outcome = Outcome::Cancelled;
                    }
                    say(format!(
                        "collecting /work failed: {}",
                        e.as_deref().unwrap_or("stopped on request")
                    ))
                    .await;
                    // The artifacts' archive is named only once it was packed
                    // whole: what failed later (the cache's steps) leaves it.
                    let _ = std::fs::remove_file(job.io.join(CACHE_KEPT));
                    false
                }
            }
        } else {
            ram_archive.is_some()
        };
        let kept = if ram_archive.is_some() && saving && !*cancel.borrow() {
            ram.as_ref()
                .filter(|ram| ram.saving_cache())
                .and_then(|ram| {
                    let disk = ram.returned.join(ram_workspace::CACHE_IMAGE);
                    disk.is_file().then_some((disk, ram.returned.as_path()))
                })
        } else {
            cache.map(|disk| (disk.path, job.io))
        };
        if let Some((disk, returned)) = kept
            && check_archive
        {
            match keep_cache_disk(disk, returned, job.cache_disk).await {
                Ok(bytes) => *job.kept_data = Some(bytes),
                Err(e) => say(format!("cache save skipped: {e}")).await,
            }
        }
        // The volumes outlive their sandboxes.
        let volumes = [
            self.tmp_volume(job.attempt_id),
            self.work_volume(job.attempt_id),
            Self::fresh_volume(&self.work_volume(job.attempt_id)),
            cache_name,
        ];
        self.remove_volumes(Some(&volumes)).await;
        say(format!(
            "sandbox removed in {} ms",
            removing.elapsed().as_millis()
        ))
        .await;
        // The work directory holds what came back, and nothing of the
        // checkout: a path the job did not leave has no artifact.
        if !artifacts.is_empty() {
            let returned = ram_archive.unwrap_or_else(|| job.io.join(ARTIFACTS));
            // The archive is published only as a whole regular file.
            // An empty archive is valid; an absent file or a link is not.
            if check_archive && !std::fs::symlink_metadata(&returned).is_ok_and(|m| m.is_file()) {
                say(format!("packing {ARTIFACTS} failed")).await;
            }
            // Off the async threads, where the other jobs' heartbeats run.
            let work = job.work.to_path_buf();
            let unpacked = resources::measure_filesystem(
                move || {
                    std::fs::remove_dir_all(&work)?;
                    std::fs::create_dir(&work)?;
                    crate::runner::workspace::unpack_returned(&returned, collect_mib << 20, &work)
                },
                &mut job.resources.save,
            )
            .await;
            match unpacked {
                Ok(notes) => {
                    for n in notes {
                        say(format!("artifacts: {n}")).await;
                    }
                }
                Err(e) => say(format!("artifacts: unpacking failed: {e}")).await,
            }
        }
        outcome
    }

    async fn sweep(&self) {
        if gb_vm::ready(&self.home).is_err() {
            return;
        }
        if let Err(error) = self.sweep_sandboxes().await {
            tracing::warn!("removing leftover sandboxes failed: {error}");
            return;
        }
        self.remove_volumes(None).await;
    }
}

async fn log_peak_memory(log: &mpsc::Sender<Vec<u8>>, mib: u64) -> Option<u64> {
    (mib > 0).then_some(())?;
    let note = format!("[guildbotics] peak memory: {mib} MiB\n");
    let _ = log.send(note.into_bytes()).await;
    Some(mib)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[cfg(unix)]
    #[tokio::test]
    async fn dropping_an_image_lock_allows_sweeping_while_a_duplicate_remains_open() {
        let home = tempfile::tempdir().unwrap();
        let runner = Microsandbox::runner(home.path().to_owned(), "test", None);
        let path = home.path().join(gb_vm::IMAGE_LOCK);
        for exclusive in [false, true] {
            let lock = runner
                .lock_images(exclusive, || panic!("the image lock should be free"))
                .await
                .unwrap();
            // A child can keep this open file description alive until exec.
            let duplicate = lock._lock.as_ref().unwrap().file().try_clone().unwrap();
            assert!(FileLock::try_hold(&path).unwrap().is_none());
            drop(lock);
            assert!(FileLock::try_hold(&path).unwrap().is_some());
            drop(duplicate);
        }
    }

    #[tokio::test]
    async fn an_exclusive_image_lock_waits_for_shared_readers() {
        let home = tempfile::tempdir().unwrap();
        let runner = Microsandbox::runner(home.path().to_owned(), "test", None);
        let read = || runner.lock_images(false, || panic!("shared readers can coexist"));
        let first = read().await.unwrap();
        let second = read().await.unwrap();
        let waits = std::cell::Cell::new(0);
        let mut writer = std::pin::pin!(runner.lock_images(true, || waits.set(waits.get() + 1)));
        std::future::poll_fn(|cx| {
            assert!(writer.as_mut().poll(cx).is_pending());
            std::task::Poll::Ready(())
        })
        .await;
        drop(first);
        assert!(
            FileLock::try_hold(&home.path().join(gb_vm::IMAGE_LOCK))
                .unwrap()
                .is_none()
        );
        drop(second);
        let _writer = writer.await.unwrap();
        assert_eq!(waits.get(), 1);
    }

    #[test]
    fn windows_directories_reach_git_as_plain_drive_paths() {
        // Windows' canonical form of a plain path: it drops a component's
        // trailing dots and spaces, which the verbatim form keeps.
        let windows = |p: &Path| -> std::io::Result<PathBuf> {
            let parts: Vec<&str> = p
                .to_str()
                .unwrap()
                .split('\\')
                .map(|c| c.trim_end_matches(['.', ' ']))
                .collect();
            Ok(PathBuf::from(format!(r"\\?\{}", parts.join(r"\"))))
        };
        let missing =
            |_: &Path| -> std::io::Result<PathBuf> { Err(std::io::ErrorKind::NotFound.into()) };
        let unused = |p: &Path| -> std::io::Result<PathBuf> {
            panic!("{} has no verbatim prefix to resolve", p.display())
        };
        type Resolve<'a> = &'a dyn Fn(&Path) -> std::io::Result<PathBuf>;
        let cases: [(&str, Resolve, Option<&str>); 6] = [
            (
                r"\\?\C:\Users\x\.guildbotics\runner",
                &windows,
                Some(r"C:\Users\x\.guildbotics\runner"),
            ),
            (r"\\?\C:\Review\runner.", &windows, None),
            (r"\\?\C:\Review\runner ", &windows, None),
            (r"\\?\C:\gone", &missing, None),
            (r"\\?\UNC\srv\share\runner", &windows, None),
            ("/var/lib/runner", &unused, Some("/var/lib/runner")),
        ];
        for (dir, resolve, expected) in cases {
            match (plain_path(PathBuf::from(dir), resolve), expected) {
                (Ok(plain), Some(want)) => assert_eq!(plain, PathBuf::from(want), "{dir}"),
                (Err(e), None) => assert!(e.to_string().contains("no drive path"), "{dir}: {e}"),
                (got, want) => panic!("{dir}: {got:?}, expected {want:?}"),
            }
        }
        for (dir, body) in [
            (r"C:\runner\jobs\1\work", r"\runner\jobs\1\work"),
            (r"C:\a:b\work", r"\a:b\work"),
            (r"\\?\C:\work", r"\\?\C:\work"),
            ("C:relative", "C:relative"),
            ("/srv/C:/work", "/srv/C:/work"),
        ] {
            assert_eq!(after_drive(dir), body, "{dir}");
        }
    }

    #[tokio::test]
    async fn memory_logging_requires_a_positive_sample() {
        // Supply the collected peak directly: neither `ps` nor the lifetime
        // of a real process decides which branch this test exercises.
        for (peak_mib, expected) in [(0, None), (1, Some(1)), (2, Some(2))] {
            let (log, mut logs) = mpsc::channel(2);
            assert_eq!(log_peak_memory(&log, peak_mib).await, expected);
            drop(log);
            assert_eq!(
                logs.recv().await,
                expected.map(|mib| format!("[guildbotics] peak memory: {mib} MiB\n").into_bytes()),
                "peak {peak_mib} MiB"
            );
            assert_eq!(logs.recv().await, None);
        }
    }

    #[test]
    fn the_work_disk_is_whole_ext4_block_groups() {
        // The default quota with a checkout of a few bytes: msb refused
        // 16642 MiB, whose last group is 2 MiB.
        assert_eq!(work_disk_mib(16384, 1, 0), 16768);
        assert_eq!(work_disk_mib(2048, 0, 0), 2304);
        // The cache entry's data counts once: it is not unpacked.
        assert_eq!(work_disk_mib(2048, 0, 128 << 20), 2432);
        for quota in [0, 1, 127, 128, 2048, 16384, 16385] {
            for archive in [0u64, 1, 1 << 20, (1 << 20) + 1, 21_343_338, 2_132_153_879] {
                for cached in [0u64, 1, 5_740_625_920] {
                    let raw =
                        quota + 2 * archive.div_ceil(1 << 20) + 256 + cached.div_ceil(1 << 20);
                    let mib = work_disk_mib(quota, archive, cached);
                    let at = format!("{quota} MiB, {archive} + {cached} bytes: {mib}");
                    assert_eq!(mib % 128, 0, "{at}");
                    assert!((raw..raw + 128).contains(&mib), "{at}");
                }
            }
        }
    }

    #[test]
    fn the_script_quotes_every_command() {
        let s = job_script(&["echo 'a b'".into(), "exit 3".into()]);
        assert!(s.starts_with(
            "trap sync EXIT\n[ -w \"$HOME\" ] || { export HOME=/tmp/home; mkdir -p \"$HOME\"; }\n"
        ));
        assert!(s.contains("/bin/sh -c 'echo '\\''a b'\\''' || exit $?"));
        assert!(s.contains("/bin/sh -c 'exit 3' || exit $?"));
    }

    /// Writes an executable script. On Unix a child process writes it: a
    /// descriptor of it open for writing here could pass into a process that
    /// another test forks meanwhile, and running the script would then fail
    /// with "text file busy".
    #[cfg(unix)]
    fn write_script(path: &Path, body: &str) {
        use std::io::Write;

        let mut child = std::process::Command::new("/bin/sh")
            .args(["-c", "cat > \"$0\" && chmod 755 \"$0\""])
            .arg(path)
            .stdin(Stdio::piped())
            .spawn()
            .unwrap();
        let mut stdin = child.stdin.take().unwrap();
        stdin.write_all(body.as_bytes()).unwrap();
        drop(stdin);
        assert!(child.wait().unwrap().success());
    }

    #[cfg(unix)]
    #[test]
    fn the_pack_script_packs_existing_paths_through_no_link() {
        use std::os::unix::fs::symlink;
        let dir = tempfile::tempdir().unwrap();
        let (work, io) = (dir.path().join("work"), dir.path().join("io"));
        for d in ["out/sub", "secret", "it's $here"] {
            std::fs::create_dir_all(work.join(d)).unwrap();
        }
        std::fs::create_dir(&io).unwrap();
        for f in ["out/report.txt", "out/sub/x", "secret/s", "it's $here/f"] {
            std::fs::write(work.join(f), "x").unwrap();
        }
        symlink("secret", work.join("linked")).unwrap();
        symlink("../secret/s", work.join("out/l")).unwrap();
        let io_path = io.to_str().unwrap();
        let pack = |name: &str, paths: &[&str]| {
            let out = std::process::Command::new("/bin/sh")
                .args(["-c", &pack_script(io_path, name, paths)])
                .current_dir(&work)
                // The script runs in a Linux VM; macOS's tar would add an
                // AppleDouble `._` entry for each file's extended attributes.
                .env("COPYFILE_DISABLE", "1")
                .output()
                .unwrap();
            assert!(
                out.status.success(),
                "{}",
                String::from_utf8_lossy(&out.stderr)
            );
        };
        pack(
            "a.tar",
            &["out/", "linked/s", "it's $here", "missing", "linked/"],
        );
        let mut archive = tar::Archive::new(std::fs::File::open(io.join("a.tar")).unwrap());
        let mut names: Vec<(String, bool)> = archive
            .entries()
            .unwrap()
            .map(|e| e.unwrap())
            .filter(|e| e.header().entry_type() != tar::EntryType::Directory)
            .map(|e| {
                let link = e.header().entry_type() == tar::EntryType::Symlink;
                (e.path().unwrap().display().to_string(), link)
            })
            .collect();
        names.sort();
        assert_eq!(
            names,
            [
                ("./it's $here/f".to_string(), false),
                ("./linked".to_string(), true),
                ("./out/l".to_string(), true),
                ("./out/report.txt".to_string(), false),
                ("./out/sub/x".to_string(), false),
            ]
        );
        assert!(!io.join("a.tar.part").exists());
        pack("e.tar", &["missing"]);
        let mut empty = tar::Archive::new(std::fs::File::open(io.join("e.tar")).unwrap());
        assert_eq!(empty.entries().unwrap().count(), 0);
        // An archive that cannot be written gets no name.
        std::fs::create_dir(io.join("d.tar.part")).unwrap();
        pack("d.tar", &["out/"]);
        assert!(!io.join("d.tar").exists());
    }

    /// The collecting VM is removed once its script ends, and the host keeps
    /// an archive only when it is there by its name: every archive is
    /// flushed by the `dd` that writes it (`conv=fsync`) and named only once
    /// it was packed whole, whatever failed (`tar`, whose status the pipeline
    /// loses; `dd`; a mark); a failure of the script itself (a `/work` that is
    /// not there, a mark it cannot remove) fails it. With the system's
    /// `/bin/sh`, and a `tar` and a `dd` that fail on request (the `dd` noting
    /// its arguments).
    #[cfg(unix)]
    #[test]
    fn the_collect_script_flushes_and_fails_on_any_failure() {
        let dir = tempfile::tempdir().unwrap();
        let (work, io, bin) = (
            dir.path().join("work"),
            dir.path().join("io"),
            dir.path().join("bin"),
        );
        for d in [&work.join("out"), &io, &bin] {
            std::fs::create_dir_all(d).unwrap();
        }
        std::fs::write(work.join("out/report.txt"), "x").unwrap();
        let calls = dir.path().join("dd-calls");
        write_script(
            &bin.join("dd"),
            &format!(
                "#!/bin/sh\necho \"$*\" >> '{}'\n[ ! -e '{}' ] || {{ cat >/dev/null; exit 1; }}\nexec /bin/dd \"$@\"\n",
                calls.display(),
                dir.path().join("dd-fails").display()
            ),
        );
        // A `tar` that fails midway on request.
        write_script(
            &bin.join("tar"),
            &format!(
                "#!/bin/sh\nif [ -e '{}' ]; then printf partial; exit 1; fi\nexec /usr/bin/tar \"$@\"\n",
                dir.path().join("tar-fails").display()
            ),
        );
        let path = format!("{}:{}", bin.display(), std::env::var("PATH").unwrap());
        let collect = |work: &Path, artifacts: &[&str]| {
            let _ = std::fs::remove_file(&calls);
            let _ = std::fs::remove_file(io.join(ARTIFACTS));
            std::process::Command::new("/bin/sh")
                .args([
                    "-c",
                    &collect_script(
                        work.to_str().unwrap(),
                        io.to_str().unwrap(),
                        artifacts,
                        None,
                    ),
                ])
                .env("PATH", &path)
                .env("COPYFILE_DISABLE", "1")
                .output()
                .unwrap()
                .status
                .success()
        };
        // The archive is written and flushed, and so is an empty one.
        let calls_of = || std::fs::read_to_string(&calls).unwrap();
        let named = || io.join(ARTIFACTS).is_file();
        for paths in [&["out/"][..], &["missing"]] {
            assert!(collect(&work, paths));
            assert_eq!(calls_of().lines().count(), 1, "{}", calls_of());
            assert!(calls_of().contains("conv=fsync"), "{}", calls_of());
            assert!(named());
        }
        // A `dd` that fails once it read all (`tar` succeeded), of the empty
        // archive or one of paths, leaves none, and the script goes on.
        std::fs::write(dir.path().join("dd-fails"), "").unwrap();
        for paths in [&["out/"][..], &["missing"]] {
            assert!(collect(&work, paths));
            assert!(!named());
        }
        std::fs::remove_file(dir.path().join("dd-fails")).unwrap();
        // A `tar` that fails midway leaves no archive, though `dd` wrote
        // what it got.
        std::fs::write(dir.path().join("tar-fails"), "").unwrap();
        assert!(collect(&work, &["out/"]));
        assert!(!named());
        std::fs::remove_file(dir.path().join("tar-fails")).unwrap();
        // A mark that cannot be removed fails the script, and names nothing.
        let mark = io.join(format!("{ARTIFACTS}.packed"));
        std::fs::create_dir(&mark).unwrap();
        assert!(!collect(&work, &["out/"]));
        assert!(!named());
        std::fs::remove_dir(&mark).unwrap();
        // `/work` not there: nothing is packed from elsewhere.
        assert!(!collect(&dir.path().join("gone"), &["out/"]));
    }

    #[cfg(unix)]
    #[test]
    fn the_cache_script_streams_only_selected_paths_and_checks_both_tars() {
        use std::os::unix::fs::symlink;
        let dir = tempfile::tempdir().unwrap();
        let (work, io, disk, bin) = (
            dir.path().join("work"),
            dir.path().join("io"),
            dir.path().join("disk"),
            dir.path().join("bin"),
        );
        let cached_files = [
            "target/debug/a.o",
            ".ci/cargo-home/registry/index/i",
            "star*/x/f",
            "it's/f",
        ];
        let other_files = [
            "out/report.txt",
            "src/main.rs",
            "starry/x/f",
            "secret/inner/x",
        ];
        for file in cached_files.into_iter().chain(other_files) {
            let path = work.join(file);
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            std::fs::write(path, file).unwrap();
        }
        for d in [&io, &bin] {
            std::fs::create_dir(d).unwrap();
        }
        symlink("secret", work.join("linked")).unwrap();
        symlink("../secret", work.join("target/alias")).unwrap();
        let cached = [
            "target/",
            ".ci/cargo-home/registry",
            "linked/inner",
            "star*/x",
            "it's",
            "missing",
            "missing\nCACHE_KEEP\nBRANVIL\nx",
        ];
        // Both faults let tar copy all its bytes before returning an error.
        write_script(
            &bin.join("tar"),
            r#"#!/bin/sh
/usr/bin/tar "$@" || exit $?
case "$1:$3:$TAR_FAIL" in
  -cf:./target:producer | -xpf:-C:extractor) exit 1 ;;
esac
"#,
        );
        for fault in ["producer", "extractor", ""] {
            std::fs::create_dir(&disk).unwrap();
            let out = std::process::Command::new("/bin/sh")
                .args([
                    "-c",
                    &collect_script(
                        work.to_str().unwrap(),
                        io.to_str().unwrap(),
                        &["out/"],
                        Some((disk.to_str().unwrap(), &cached)),
                    ),
                ])
                .env("PATH", format!("{}:/usr/bin:/bin", bin.display()))
                .env("TAR_FAIL", fault)
                .env("COPYFILE_DISABLE", "1")
                .output()
                .unwrap();
            assert!(
                out.status.success(),
                "{}",
                String::from_utf8_lossy(&out.stderr)
            );
            assert!(io.join(ARTIFACTS).is_file());
            assert_eq!(io.join(CACHE_KEPT).is_file(), fault.is_empty(), "{fault}");
            for file in cached_files {
                assert_eq!(std::fs::read_to_string(disk.join(file)).unwrap(), file);
            }
            assert_eq!(
                std::fs::read_link(disk.join("target/alias")).unwrap(),
                Path::new("../secret")
            );
            assert!(!disk.join("linked").exists());
            for file in other_files {
                assert!(!disk.join(file).exists());
                assert_eq!(std::fs::read_to_string(work.join(file)).unwrap(), file);
            }
            assert!(work.join("linked").is_symlink());
            std::fs::remove_dir_all(&disk).unwrap();
        }
        let kib: u64 = std::fs::read_to_string(io.join(CACHE_KEPT))
            .unwrap()
            .trim()
            .parse()
            .unwrap();
        assert!(kib > 0);
    }

    /// `/work` starting from a cache entry's image gets the checkout over the
    /// cached paths once its file system grew to the disk; without
    /// `resize2fs`, the entry is kept only when its file system leaves the
    /// quota; a failed growing, a member of the checkout at or below a link
    /// of the entry (whatever bytes its name holds), or a `find` that fails
    /// drops the entry before anything is unpacked. With the system's
    /// `/bin/sh`, `tar`, `df`, `awk`, and `find`, a `resize2fs` that notes
    /// its argument and succeeds on request, and a `chown` that notes its
    /// arguments.
    #[cfg(unix)]
    #[test]
    fn the_prepare_script_keeps_the_entry_only_on_a_disk_it_fills() {
        let dir = tempfile::tempdir().unwrap();
        let (io, bin) = (dir.path().join("io"), dir.path().join("bin"));
        for d in [&io, &bin] {
            std::fs::create_dir(d).unwrap();
        }
        // The checkout: `src/main.rs` and `more` (a name ending in `/` is a
        // directory, as a submodule's is), and the list of its members the
        // runner writes.
        let checkout = |more: &[String]| {
            let mut tar = tar::Builder::new(Vec::new());
            for name in std::iter::once("src/main.rs").chain(more.iter().map(String::as_str)) {
                let mut h = tar::Header::new_gnu();
                if let Some(dir) = name.strip_suffix('/') {
                    h.set_entry_type(tar::EntryType::Directory);
                    h.set_size(0);
                    h.set_mode(0o755);
                    tar.append_data(&mut h, dir, &b""[..]).unwrap();
                } else {
                    h.set_size(2);
                    h.set_mode(0o644);
                    tar.append_data(&mut h, name, &b"ok"[..]).unwrap();
                }
            }
            std::fs::write(io.join(CHECKOUT), tar.into_inner().unwrap()).unwrap();
            super::super::workspace::list_members(&io.join(CHECKOUT), &io.join(MEMBERS)).unwrap();
        };
        let resized = dir.path().join("resized");
        let tool = bin.join("resize2fs");
        let tool_script = format!(
            "#!/bin/sh\necho \"$1\" >> '{}'\n[ ! -e '{}' ]\n",
            resized.display(),
            dir.path().join("resize-fails").display()
        );
        write_script(
            &bin.join("chown"),
            &format!(
                "#!/bin/sh\necho \"$*\" >> '{}'\n",
                dir.path().join("chowned").display()
            ),
        );
        let prepare = |name: &str, restore: Option<Restore>, resize2fs: bool| {
            // The entry: cached paths, one of them a link to another, and a
            // link inside the Git metadata.
            let work = dir.path().join(name);
            std::fs::create_dir_all(work.join("target/debug")).unwrap();
            std::fs::write(work.join("target/debug/a.o"), "cached").unwrap();
            std::os::unix::fs::symlink("target", work.join("target-link")).unwrap();
            std::fs::create_dir_all(work.join(".git")).unwrap();
            std::os::unix::fs::symlink("../target", work.join(".git/hooks")).unwrap();
            // Links whose names `tar -t` would escape, and one where the
            // commit has a directory member.
            if name == "newline-link" {
                std::os::unix::fs::symlink("/tmp", work.join("p\nq")).unwrap();
            }
            if name == "newline-parent" {
                std::fs::create_dir(work.join("p\nq")).unwrap();
                std::os::unix::fs::symlink("/tmp", work.join("p\nq/l")).unwrap();
            }
            for link in ["build/日本", "a\\b", "deps/module"] {
                let at = work.join(link);
                std::fs::create_dir_all(at.parent().unwrap()).unwrap();
                std::os::unix::fs::symlink("/tmp", at).unwrap();
            }
            let _ = std::fs::remove_file(&tool);
            if resize2fs {
                write_script(&tool, &tool_script);
            }
            let out = std::process::Command::new("/bin/sh")
                .args([
                    "-c",
                    &prepare_script(
                        work.to_str().unwrap(),
                        io.to_str().unwrap(),
                        restore.as_ref(),
                    ),
                ])
                .env("PATH", format!("{}:/usr/bin:/bin", bin.display()))
                .output()
                .unwrap();
            assert!(
                out.status.success(),
                "{name}: {}",
                String::from_utf8_lossy(&out.stderr)
            );
            let marks =
                [CACHE_UNGROWN, CACHE_DROPPED].map(|m| std::fs::remove_file(io.join(m)).is_ok());
            (work.join("target/debug/a.o").exists(), marks, work)
        };
        let grows = |fits| {
            Some(Restore {
                grow: true,
                ungrown_fits: fits,
                fs_mib: 128,
            })
        };
        // Many tracked directories, none below a link of the entry.
        checkout(
            &(0..4000)
                .map(|n| format!("vendor/d{n}/f"))
                .collect::<Vec<_>>(),
        );
        // Grown: the cached paths stay under the checkout, the entry's own
        // links among them; the device is the file system's.
        let (kept, marks, work) = prepare("grown", grows(false), true);
        assert!(kept && marks == [false, false]);
        assert!(std::fs::read_link(work.join("target-link")).unwrap() == Path::new("target"));
        assert_eq!(
            std::fs::read_to_string(work.join("src/main.rs")).unwrap(),
            "ok"
        );
        assert_eq!(
            std::fs::read_to_string(&resized).unwrap().lines().count(),
            1
        );
        assert!(
            std::fs::read_to_string(dir.path().join("chowned"))
                .unwrap()
                .contains(&format!("-R 1000:1000 {}", work.display()))
        );
        // No growing is needed: no resize2fs either.
        let (kept, marks, _) = prepare(
            "full",
            Some(Restore {
                grow: false,
                ungrown_fits: false,
                fs_mib: 128,
            }),
            false,
        );
        assert!(kept && marks == [false, false]);
        // No resize2fs: kept as it is when that leaves the quota, said.
        let (kept, marks, _) = prepare("fits", grows(true), false);
        assert!(kept && marks == [true, false]);
        // Otherwise, when growing fails, and when a member of the checkout
        // is below a link of the entry (which unpacking would write
        // through; the Git metadata the archive carries too), it stops
        // there and says so, before anything is unpacked: that disk never
        // goes to the job's user (the runner prepares a new one).
        let chowned = || std::fs::read_to_string(dir.path().join("chowned")).unwrap();
        for (name, resize2fs, member) in [
            ("small", false, None),
            ("failing", true, None),
            ("through", true, Some("target-link/x")),
            ("through-git", true, Some(".git/hooks/pre-commit")),
            ("through-unicode", true, Some("build/日本/a.txt")),
            ("through-backslash", true, Some("a\\b/x")),
            ("at-a-link", true, Some("deps/module/")),
            ("no-find", true, None),
            ("newline-link", true, None),
            ("newline-parent", true, None),
            ("no-path-find", true, None),
        ] {
            if name == "failing" {
                std::fs::write(dir.path().join("resize-fails"), "").unwrap();
            }
            // A `find` that fails lists no link.
            if name == "no-find" {
                write_script(&bin.join("find"), "#!/bin/sh\nexit 1\n");
            }
            // One that fails only to look for newlines.
            if name == "no-path-find" {
                write_script(
                    &bin.join("find"),
                    "#!/bin/sh\ncase \"$*\" in *-path*) exit 1 ;; esac\nexec /usr/bin/find \"$@\"\n",
                );
            }
            checkout(&member.map(String::from).into_iter().collect::<Vec<_>>());
            let (_, marks, work) = prepare(name, grows(false), resize2fs);
            let _ = std::fs::remove_file(bin.join("find"));
            assert!(!work.join("src").exists(), "{name}");
            let _ = std::fs::remove_file(dir.path().join("resize-fails"));
            assert_eq!(marks, [false, true], "{name}");
            assert!(!chowned().contains(&work.display().to_string()), "{name}");
        }
        // Without an entry, the checkout is unpacked as it is.
        checkout(&[]);
        let (kept, marks, work) = prepare("plain", None, false);
        assert!(kept && marks == [false, false]);
        assert!(work.join("src/main.rs").exists());
    }
}
