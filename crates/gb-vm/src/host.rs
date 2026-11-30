use std::path::{Path, PathBuf};
use std::time::Duration;

use microsandbox::{Image, ImageHandle, LocalBackend, Sandbox};
use microsandbox_image::{CachedImageMetadata, GlobalCache, Reference};
use tokio::sync::OnceCell;

use crate::{IMAGE_LOCK, RUNTIME_VERSION, digest_reference};

pub const STOP_TIMEOUT: Duration = Duration::from_secs(5);
static BACKEND: OnceCell<PathBuf> = OnceCell::const_new();

pub fn placed_files(home: &Path) -> [PathBuf; 2] {
    let os = std::env::consts::OS;
    [
        home.join(microsandbox_utils::BIN_SUBDIR)
            .join(microsandbox_utils::msb_binary_filename(os)),
        home.join(microsandbox_utils::LIB_SUBDIR)
            .join(microsandbox_utils::libkrunfw_filename(os)),
    ]
}

pub enum Readiness {
    Missing,
    Version(String),
}

pub fn ready(home: &Path) -> Result<(), Readiness> {
    if !placed_files(home).iter().all(|file| file.is_file()) {
        return Err(Readiness::Missing);
    }
    let placed = std::fs::read_to_string(home.join("version")).unwrap_or_default();
    if placed.trim() != RUNTIME_VERSION {
        return Err(Readiness::Version(placed.trim().to_owned()));
    }
    Ok(())
}

pub fn check_runtime(home: &Path) -> Result<(), String> {
    ready(home).map_err(|error| match error {
        Readiness::Missing => format!("The microVM runtime is missing under {}.", home.display()),
        Readiness::Version(version) => format!(
            "The microVM runtime under {} is version {version:?}, expected {RUNTIME_VERSION}.",
            home.display()
        ),
    })
}

/// Place the exact runtime carried by this executable, once per version.
#[cfg(feature = "embed-runtime")]
pub fn ensure(home: &Path) -> std::io::Result<()> {
    place(
        home,
        [
            include_bytes!(env!("GB_MSB")),
            include_bytes!(env!("GB_KRUN")),
        ],
    )
}

pub fn install_from(home: &Path, bundled: &Path) -> std::io::Result<()> {
    let [msb, lib] = placed_files(bundled);
    place(home, [&std::fs::read(msb)?, &std::fs::read(lib)?])
}

fn place(home: &Path, bytes: [&[u8]; 2]) -> std::io::Result<()> {
    let _held =
        gb_base::files::FileLock::hold(&home.join("install.lock"), Duration::from_secs(30))?;
    if ready(home).is_ok() {
        return Ok(());
    }
    for (i, path) in placed_files(home).iter().enumerate() {
        gb_base::files::atomic_write(path, bytes[i])?;
        #[cfg(unix)]
        if i == 0 {
            use std::os::unix::fs::PermissionsExt;
            std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o755))?;
        }
    }
    gb_base::files::atomic_write(&home.join("version"), RUNTIME_VERSION.as_bytes())
}

/// Bind this process to one runtime home for SDK operations.
pub async fn backend(home: &Path) -> Result<(), String> {
    let installed = BACKEND
        .get_or_try_init(|| async {
            let backend = LocalBackend::builder()
                .home(home)
                .build()
                .await
                .map_err(|e| format!("The microVM runtime cannot start: {e}"))?;
            microsandbox::set_default_backend(backend);
            Ok::<_, String>(home.to_path_buf())
        })
        .await?;
    if installed != home {
        return Err(format!(
            "The microVM runtime is at {}, not {}.",
            installed.display(),
            home.display()
        ));
    }
    Ok(())
}

/// Import an archive into the already selected local store. The caller holds
/// the image lock while changing references.
pub async fn load_image(path: &Path, tags: Vec<String>) -> Result<Vec<ImageHandle>, String> {
    use microsandbox_image::{ImageLoadOptions, load_archive};

    let backend = microsandbox::default_backend();
    let local = backend
        .as_local()
        .ok_or("The runtime has no local image store")?;
    let cache_dir = local.cache_dir();
    let cache = GlobalCache::new(&cache_dir).map_err(|e| e.to_string())?;
    let images = load_archive(
        &cache_dir,
        path,
        ImageLoadOptions {
            tags,
            progress: None,
        },
    )
    .await
    .map_err(|e| e.to_string())?;
    let mut handles = Vec::with_capacity(images.len());
    for image in images {
        let reference: Reference = image.reference.parse().map_err(|e| format!("{e}"))?;
        register_image(local, &cache, &reference, &image.reference, image.metadata).await?;
        handles.push(
            Image::get_local(local, &image.reference)
                .await
                .map_err(|e| e.to_string())?,
        );
    }
    Ok(handles)
}

/// Pull with anonymous registry access and register the tag and digest together.
pub async fn pull_image(name: &str) -> Result<(), String> {
    use microsandbox_image::{Platform, PullOptions, PullPolicy, Registry};

    let backend = microsandbox::default_backend();
    let local = backend
        .as_local()
        .ok_or("The runtime has no local image store")?;
    let cache = GlobalCache::new(&local.cache_dir()).map_err(|e| e.to_string())?;
    let reference: Reference = name.parse().map_err(|e| format!("{e}"))?;
    Registry::new(Platform::host_linux(), cache.clone())
        .map_err(|e| e.to_string())?
        .pull(
            &reference,
            &PullOptions {
                pull_policy: PullPolicy::Always,
                ..PullOptions::default()
            },
        )
        .await
        .map_err(|e| e.to_string())?;
    let metadata = cache
        .read_image_metadata_async(&reference)
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| format!("The runtime has no metadata for {name}"))?;
    register_image(local, &cache, &reference, name, metadata).await
}

/// Refuse a catalog entry that disagrees with the OCI metadata used to boot.
pub async fn verify_cached_image(image: &ImageHandle) -> Result<(), String> {
    let backend = microsandbox::default_backend();
    let local = backend
        .as_local()
        .ok_or("The runtime has no local image store")?;
    let cache = GlobalCache::new(&local.cache_dir()).map_err(|e| e.to_string())?;
    let name = image.reference();
    let reference: Reference = name.parse().map_err(|e| format!("{e}"))?;
    let manifest = cache
        .read_image_metadata_async(&reference)
        .await
        .map_err(|e| e.to_string())?
        .map(|metadata| metadata.manifest_digest.to_string());
    if manifest.is_some() && manifest.as_deref() == image.manifest_digest() {
        Ok(())
    } else {
        Err(format!(
            "Cached image {name} is not registered at the version used by the runtime; load or pull it again"
        ))
    }
}

async fn register_image(
    local: &LocalBackend,
    cache: &GlobalCache,
    reference: &Reference,
    name: &str,
    metadata: CachedImageMetadata,
) -> Result<(), String> {
    let pin = Reference::with_digest(
        reference.registry().to_owned(),
        reference.repository().to_owned(),
        metadata.manifest_digest.to_string(),
    );
    // Keep a removable reference when the tag moves. The manifest could
    // still be in use by a VM or snapshot at that point.
    cache
        .write_image_metadata_async(&pin, &metadata)
        .await
        .map_err(|e| e.to_string())?;
    Image::persist(local, &pin.whole(), metadata.clone())
        .await
        .map_err(|e| e.to_string())?;
    // The SDK looks up the raw tag in its database, but boots the image using
    // the canonical OCI reference in its cache. Update both spellings together.
    for alias in Image::list_local(local).await.map_err(|e| e.to_string())? {
        let alias = alias.reference();
        if alias != name
            && alias
                .parse::<Reference>()
                .is_ok_and(|key| &key == reference)
        {
            Image::persist(local, alias, metadata.clone())
                .await
                .map_err(|e| e.to_string())?;
        }
    }
    Image::persist(local, name, metadata)
        .await
        .map_err(|e| e.to_string())?;
    Ok(())
}

/// Rebuild the snapshot index under the image lock before retiring old versions.
pub async fn sweep_images(home: &Path, indexed: &[PathBuf]) -> Result<(), String> {
    backend(home).await?;
    let _held = gb_base::files::FileLock::try_hold(&home.join(IMAGE_LOCK))
        .map_err(|e| e.to_string())?
        .ok_or("An image load or a build is starting")?;
    for snapshot in microsandbox::Snapshot::list()
        .await
        .map_err(|e| e.to_string())?
    {
        let path = snapshot.path().map_err(|e| e.to_string())?;
        // A build in its directory may be putting a new artifact at the path.
        let held = match std::fs::File::open(path.with_file_name(crate::SNAPSHOT_BUILD_LOCK)) {
            Ok(file) => {
                match gb_base::files::FileLock::try_file(file).map_err(|e| e.to_string())? {
                    Some(held) => Some(held),
                    None => continue,
                }
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => None,
            Err(error) => return Err(error.to_string()),
        };
        if !path.try_exists().unwrap_or(true) {
            snapshot.remove(true).await.map_err(|e| e.to_string())?;
        }
        drop(held);
    }
    let directories: Vec<_> = indexed.iter().filter(|d| d.is_dir()).collect();
    for directory in &directories {
        microsandbox::Snapshot::reindex(directory)
            .await
            .map_err(|e| e.to_string())?;
    }
    // Reindex can skip an artifact, so verify its image is protected before pruning.
    let mut protected = std::collections::HashSet::new();
    for handle in microsandbox::Snapshot::list()
        .await
        .map_err(|e| e.to_string())?
    {
        // An unreadable row protects nothing here; that only refuses more.
        if let Ok(snapshot) = handle.open().await {
            protected.insert(snapshot.manifest().image.manifest_digest.clone());
        }
    }
    for directory in directories {
        for snapshot in microsandbox::Snapshot::list_dir(directory)
            .await
            .map_err(|e| e.to_string())?
        {
            if !protected.contains(&snapshot.manifest().image.manifest_digest) {
                return Err(format!(
                    "The image of {} is not protected by the snapshot index",
                    snapshot.path().map_err(|e| e.to_string())?.display()
                ));
            }
        }
    }
    collect_images().await
}

/// Drop old digest-only references without deleting tags or the base image
/// of a snapshot. The SDK's bulk prune also removes unused tagged images.
/// The caller holds the exclusive image lock.
async fn collect_images() -> Result<(), String> {
    use microsandbox::{Image, MicrosandboxError, Snapshot};
    use std::collections::HashSet;

    let images = Image::list().await.map_err(|e| e.to_string())?;
    let mut keep = HashSet::new();
    for image in images
        .iter()
        .filter(|image| !digest_reference(image.reference()))
    {
        verify_cached_image(image).await?;
        keep.extend(image.manifest_digest().map(str::to_owned));
    }
    for snapshot in Snapshot::list().await.map_err(|e| e.to_string())? {
        let Ok(opened) = snapshot.open().await else {
            // The build holding this directory may be replacing its snapshot.
            return Ok(());
        };
        keep.insert(opened.manifest().image.manifest_digest.clone());
    }
    for image in images {
        if digest_reference(image.reference())
            && image
                .manifest_digest()
                .is_some_and(|digest| !keep.contains(digest))
        {
            match Image::remove(image.reference(), false).await {
                Ok(()) | Err(MicrosandboxError::ImageInUse(_)) => {}
                Err(error) => return Err(error.to_string()),
            }
        }
    }
    Ok(())
}

static VM_TASKS: std::sync::LazyLock<tokio_util::task::TaskTracker> =
    std::sync::LazyLock::new(tokio_util::task::TaskTracker::new);

/// Drain late boots and shutdown tasks after callers stop accepting work.
pub async fn drain_vms() {
    drain_tasks(&VM_TASKS, STOP_TIMEOUT).await;
}
async fn drain_tasks(tasks: &tokio_util::task::TaskTracker, deadline: Duration) {
    tasks.close();
    let _ = tokio::time::timeout(deadline, tasks.wait()).await;
}

/// An owned cleanup task survives cancellation of the operation awaiting it.
pub struct Cleanup {
    start: Option<tokio::sync::oneshot::Sender<()>>,
    task: tokio::task::JoinHandle<()>,
}
impl Cleanup {
    pub fn new(work: impl Future<Output = ()> + Send + 'static) -> Self {
        Self::new_in(&VM_TASKS, work)
    }
    fn new_in(
        tasks: &tokio_util::task::TaskTracker,
        work: impl Future<Output = ()> + Send + 'static,
    ) -> Self {
        let (start, ready) = tokio::sync::oneshot::channel();
        let task = tasks.spawn(async move {
            let _ = ready.await;
            work.await;
        });
        Self {
            start: Some(start),
            task,
        }
    }
    pub async fn finish(mut self) {
        if let Some(start) = self.start.take() {
            let _ = start.send(());
        }
        let _ = (&mut self.task).await;
    }
}

pub struct OwnedVm {
    sandbox: Sandbox,
    cleanup: Cleanup,
}
impl OwnedVm {
    pub async fn start(
        builder: microsandbox::sandbox::SandboxBuilder,
        retain: impl Send + 'static,
    ) -> microsandbox::MicrosandboxResult<Self> {
        owned_boot(async move {
            let sandbox = builder.create().await?;
            let owned = sandbox.clone();
            let cleanup = Cleanup::new(async move {
                stop_vm(owned).await;
                drop(retain);
            });
            Ok(Self { sandbox, cleanup })
        })
        .await
    }

    pub fn into_parts(self) -> (Sandbox, Cleanup) {
        (self.sandbox, self.cleanup)
    }

    pub async fn close(self) {
        drop(self.sandbox);
        self.cleanup.finish().await;
    }
}
impl std::ops::Deref for OwnedVm {
    type Target = Sandbox;
    fn deref(&self) -> &Sandbox {
        &self.sandbox
    }
}
pub async fn owned_boot<T: Send + 'static>(boot: impl Future<Output = T> + Send + 'static) -> T {
    owned_boot_in(&VM_TASKS, boot).await
}
async fn owned_boot_in<T: Send + 'static>(
    tasks: &tokio_util::task::TaskTracker,
    boot: impl Future<Output = T> + Send + 'static,
) -> T {
    // Dropping the waiter detaches creation; its owned result still drops and cleans up.
    tasks.spawn(boot).await.expect("microVM boot task failed")
}
/// Only named volumes owned by this VM are removed after its destruction.
pub fn temporary_disk_names<'a>(
    vm: &str,
    mounts: &'a [microsandbox::sandbox::VolumeMount],
) -> impl Iterator<Item = &'a str> {
    let prefix = format!("{vm}-");
    mounts.iter().filter_map(move |mount| match mount {
        microsandbox::sandbox::VolumeMount::Named { name, .. } if name.starts_with(&prefix) => {
            Some(name.as_str())
        }
        _ => None,
    })
}

pub fn volume_name_locks_dir(volumes: &Path) -> PathBuf {
    volumes.join(".locks")
}

/// Remove a named volume belonging to a retired job or VM whose name is never reused.
pub async fn remove_retired_volume(name: &str) -> microsandbox::MicrosandboxResult<()> {
    let backend = microsandbox::default_backend();
    let result = backend.volumes().remove(backend.clone(), name).await;
    // The SDK can recreate the name lock even when a concurrent cleanup removed the volume.
    if matches!(
        result,
        Ok(()) | Err(microsandbox::MicrosandboxError::VolumeNotFound(_))
    ) && let Some(local) = backend.as_local()
    {
        remove_retired_volume_locks(local.volumes_dir(), [name.to_owned()]).await;
    }
    result
}

/// Reclaim msb name locks for known retired names with no remaining volume catalog entry.
pub async fn remove_retired_volume_locks(
    volumes: PathBuf,
    names: impl IntoIterator<Item = String> + Send + 'static,
) {
    if let Err(error) = tokio::task::spawn_blocking(move || {
        for name in names {
            if let Err(error) = remove_volume_lock(&volumes, &name)
                && error.kind() != std::io::ErrorKind::NotFound
            {
                tracing::warn!("removing volume lock {name} failed: {error}");
            }
        }
    })
    .await
    {
        tracing::warn!("cleaning up volume locks failed: {error}");
    }
}

fn remove_volume_lock(volumes: &Path, name: &str) -> std::io::Result<()> {
    // Until msb reclaims its name locks, unlink only locks for non-reused names.
    if Path::new(name).file_name() != Some(std::ffi::OsStr::new(name)) {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidInput,
            "invalid volume name",
        ));
    }
    let lock = volume_name_locks_dir(volumes).join(format!("{name}.lock"));
    if !std::fs::symlink_metadata(&lock)?.is_file() {
        return Ok(());
    }
    let file = std::fs::OpenOptions::new()
        .read(true)
        .write(true)
        .open(&lock)?;
    let Some(_held) = gb_base::files::FileLock::try_file(file)? else {
        return Ok(());
    };
    // Hold the name lock through unlink and preserve storage left without a catalog row.
    match std::fs::symlink_metadata(volumes.join(name)) {
        Ok(_) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => std::fs::remove_file(lock),
        Err(error) => Err(error),
    }
}

async fn stop_vm(sandbox: Sandbox) {
    let name = sandbox.name();
    let disks: Vec<_> = temporary_disk_names(name, &sandbox.config().spec.mounts)
        .map(str::to_owned)
        .collect();
    if let Err(e) = sandbox.stop_with_timeout(STOP_TIMEOUT).await {
        tracing::warn!("The microVM {name} did not stop, and is killed: {e}");
        if let Err(e) = sandbox.kill().await {
            tracing::warn!("The microVM {name} was not killed: {e}");
        }
    }
    let _ = sandbox.destroy().await;
    // Release any locks retained by the SDK handle before removing volumes.
    drop(sandbox);
    for disk in disks {
        let _ = remove_retired_volume(&disk).await;
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[tokio::test]
    async fn shutdown_drain_has_a_deadline_for_hanging_vm_tasks() {
        let tasks = tokio_util::task::TaskTracker::new();
        let task = tasks.spawn(std::future::pending::<()>());
        tokio::time::timeout(
            Duration::from_millis(100),
            drain_tasks(&tasks, Duration::from_millis(10)),
        )
        .await
        .unwrap();
        assert!(!tasks.is_empty());
        task.abort();
        let _ = task.await;
    }
    #[tokio::test]
    async fn shutdown_drain_waits_for_a_cancelled_late_boot_and_its_cleanup() {
        let tasks = tokio_util::task::TaskTracker::new();
        let boot_tasks = tasks.clone();
        let cleanup_tasks = tasks.clone();
        let (started, boot_started) = tokio::sync::oneshot::channel();
        let (boot_release, boot_released) = tokio::sync::oneshot::channel();
        let (cleanup_start, cleanup_started) = tokio::sync::oneshot::channel();
        let (cleanup_release, cleanup_released) = tokio::sync::oneshot::channel();
        let waiter = tokio::spawn(async move {
            owned_boot_in(&boot_tasks, async move {
                let _ = started.send(());
                let _ = boot_released.await;
                Cleanup::new_in(&cleanup_tasks, async move {
                    let _ = cleanup_start.send(());
                    let _ = cleanup_released.await;
                })
            })
            .await
        });
        boot_started.await.unwrap();
        waiter.abort();
        let _ = waiter.await;
        let mut drain = Box::pin(drain_tasks(&tasks, STOP_TIMEOUT));
        assert!(
            tokio::time::timeout(Duration::from_millis(10), &mut drain)
                .await
                .is_err()
        );
        boot_release.send(()).unwrap();
        cleanup_started.await.unwrap();
        assert!(
            tokio::time::timeout(Duration::from_millis(10), &mut drain)
                .await
                .is_err()
        );
        cleanup_release.send(()).unwrap();
        drain.await;
        assert!(tasks.is_empty());
    }
}
