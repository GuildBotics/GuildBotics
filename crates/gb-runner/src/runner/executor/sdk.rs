use super::*;
use gb_vm::sdk::sandbox::{PullPolicy, SandboxBuilder};
use gb_vm::sdk::{
    ExecEvent, Image, MicrosandboxError, NetworkPolicy, NetworkProfile, RegistryAuth, Sandbox,
};
use gb_vm::{OwnedVm, owned_boot};

impl DiskMount<'_> {
    fn attach_to_sdk(self, builder: SandboxBuilder, at: &str) -> SandboxBuilder {
        match self {
            Self::Named(name) => builder.volume(at, |m| m.named(name)),
            Self::Overlay(path) => builder.volume(at, |m| m.disk(path).fstype("ext4")),
        }
    }
}

impl HelperDisks<'_> {
    fn attach_to_sdk(&self, builder: SandboxBuilder) -> SandboxBuilder {
        self.mounts().fold(builder, |builder, (at, disk)| {
            disk.attach_to_sdk(builder, at)
        })
    }
}

impl Microsandbox {
    fn mount_job_tmp_sdk(
        &self,
        builder: SandboxBuilder,
        attempt_id: &str,
        tmpfs_mib: Option<u32>,
    ) -> SandboxBuilder {
        builder.volume("/tmp", |m| match tmpfs_mib {
            // Agentd defaults to mode 1777 for tmpfs mounts at /tmp.
            Some(mib) => m.tmpfs().size(mib),
            None => m.named_with(self.tmp_volume(attempt_id), |v| {
                v.create().disk().size(TMP_DISK_MIB)
            }),
        })
    }

    pub(super) async fn sdk_inspect(&self, reference: &str) -> Result<Option<ImageInfo>, String> {
        gb_vm::backend(&self.home).await?;
        let detail = match Image::inspect(reference).await {
            Err(MicrosandboxError::ImageNotFound(_)) => {
                let Some(alias) = Image::list()
                    .await
                    .map_err(|error| error.to_string())?
                    .into_iter()
                    .find(|image| crate::ci::images::same_reference(reference, image.reference()))
                else {
                    return Ok(None);
                };
                Image::inspect(alias.reference()).await
            }
            result => result,
        };
        let detail = match detail {
            Ok(detail) => detail,
            Err(MicrosandboxError::ImageNotFound(_)) => return Ok(None),
            Err(error) => return Err(error.to_string()),
        };
        let handle = detail.handle;
        gb_vm::verify_cached_image(&handle).await?;
        let config = detail
            .config
            .ok_or_else(|| format!("Missing image configuration for {reference}"))?;
        Ok(Some(ImageInfo {
            reference: handle.reference().to_owned(),
            architecture: handle.architecture().map(str::to_owned),
            digest: handle.manifest_digest().unwrap_or_default().to_owned(),
            config_digest: config.digest,
            size_bytes: handle
                .size_bytes()
                .and_then(|size| u64::try_from(size).ok())
                .unwrap_or_default(),
            created_at: handle
                .created_at()
                .map(|time| time.to_rfc3339())
                .unwrap_or_default(),
        }))
    }

    pub(super) async fn references(&self) -> Result<Vec<String>, String> {
        gb_vm::backend(&self.home).await?;
        let images = Image::list().await.map_err(|e| e.to_string())?;
        Ok(images
            .into_iter()
            .map(|image| image.reference().to_owned())
            .collect())
    }

    pub(super) async fn sweep_sandboxes(&self) -> Result<(), String> {
        gb_vm::backend(&self.home).await?;
        let mut cursor = None;
        loop {
            let page = Sandbox::list_with(|list| {
                let list = list.label("branvil.runner", &self.runner);
                match cursor {
                    Some(cursor) => list.cursor(cursor),
                    None => list,
                }
            })
            .await
            .map_err(|error| error.to_string())?;
            for vm in page.sandboxes {
                if let Err(error) = vm.destroy().await {
                    tracing::warn!("removing leftover sandbox {} failed: {error}", vm.name());
                }
            }
            cursor = page.next_cursor;
            if cursor.is_none() {
                return Ok(());
            }
        }
    }

    pub(super) async fn remove_volumes(&self, pick: impl Fn(&str) -> bool) {
        use gb_vm::sdk::Volume;

        match Volume::list().await {
            Ok(volumes) => {
                for volume in volumes.into_iter().filter(|volume| pick(volume.name())) {
                    if let Err(error) = volume.remove().await {
                        tracing::warn!("removing volume {} failed: {error}", volume.name());
                    }
                }
            }
            Err(error) => tracing::warn!("listing volumes failed: {error}"),
        }
    }

    pub(super) async fn sdk_load(
        &self,
        archive: &Path,
        tags: Vec<String>,
    ) -> Result<Vec<gb_vm::sdk::ImageHandle>, String> {
        gb_vm::backend(&self.home).await?;
        tokio::time::timeout(IMAGE_TRANSFER, gb_vm::load_image(archive, tags))
            .await
            .map_err(|_| format!("loading {} timed out", archive.display()))?
    }

    async fn builder(&self, job: &JobRun<'_>, name: &str) -> Result<SandboxBuilder, String> {
        gb_vm::backend(&self.home).await?;
        Ok(Sandbox::builder(name)
            .image(job.job.image.as_str())
            .pull_policy(PullPolicy::Never)
            .registry(|r| r.auth(RegistryAuth::Anonymous))
            .labels([
                ("branvil.runner", self.runner.as_str()),
                ("branvil.job", job.attempt_id),
            ])
            .ephemeral(true))
    }

    pub(super) async fn create_disk(&self, name: &str, mib: u64) -> Result<PathBuf, String> {
        gb_vm::backend(&self.home).await?;
        let volume = gb_vm::sdk::Volume::builder(name)
            .disk()
            .size(mib as u32)
            .create()
            .await
            .map_err(|error| error.to_string())?;
        volume
            .disk_path()
            .ok_or_else(|| format!("{name} is not a disk volume"))
    }

    pub(super) async fn helper(
        &self,
        job: &mut JobRun<'_>,
        what: &str,
        quota_mib: u64,
        disks: HelperDisks<'_>,
        script: &str,
        cancel: &mut watch::Receiver<bool>,
    ) -> Result<(), Option<String>> {
        let name = format!("bv-{what}-{}", job.attempt_id.to_lowercase());
        let builder = self
            .builder(job, &name)
            .await
            .map_err(Some)?
            .user("0:0")
            .max_duration(HELPER_SECS)
            .disable_network()
            .volume(IO_MOUNT, |m| m.bind(job.io).quota(quota_mib as u32));
        let builder = disks.attach_to_sdk(builder);
        let vm = OwnedVm::start(builder, ())
            .await
            .map_err(|error| Some(error.to_string()))?;
        let pid = vm_pid(&vm).await;
        let sample = || pid.map_or_else(resources::Process::default, resources::process);
        let mut meter = resources::Meter::start();
        let result = resources::observe(
            async {
                tokio::select! {
                    biased;
                    _ = cancel.wait_for(|stop| *stop) => Err(None),
                    result = vm.exec("/bin/sh", ["-c", script]) => {
                        match result {
                            Ok(output) if output.status().success => Ok(()),
                            Ok(output) => Err(Some(format!("{}: {}", output.status().code,
                                output.stderr().unwrap_or_default()))),
                            Err(error) => Err(Some(error.to_string())),
                        }
                    }
                }
            },
            || std::future::ready(sample()),
            |process| meter.sample(process),
        )
        .await;
        meter.sample(sample());
        meter.finish(helper_phase(job.resources, what));
        vm.close().await;
        result
    }

    pub(super) async fn sdk_job(
        &self,
        job: &mut JobRun<'_>,
        (disk, ram): (DiskMount<'_>, Option<&ram_workspace::RamWorkspace<'_>>),
        image_lock: ImageLock,
        log: &mpsc::Sender<Vec<u8>>,
        cancel: &mut watch::Receiver<bool>,
    ) -> Outcome {
        let started = Instant::now();
        let name = Self::sandbox_name(job.attempt_id);
        let builder = match self.builder(job, &name).await {
            Ok(builder) => builder,
            Err(error) => return Outcome::StartupFailure(error),
        };
        let builder = disk
            .attach_to_sdk(builder, "/work")
            .cpus(job.cpus as u8)
            .memory(job.memory_mib as u32)
            .metrics_sample_interval(resources::INTERVAL)
            .workdir("/work")
            .max_duration(ram_workspace::vm_timeout_secs(job.timeout_secs, ram));
        let builder = if let Some(ram) = ram {
            builder
                .user("0:0")
                .volume(ram_workspace::RETURN_MOUNT, |m| {
                    m.bind(&ram.returned)
                        .owner(0, 0)
                        .quota(ram.quota_mib as u32)
                })
        } else {
            builder.user(format!("{JOB_USER_ID}:{JOB_USER_ID}"))
        };
        let builder = self.mount_job_tmp_sdk(builder, job.attempt_id, job.job.tmpfs_mib);
        let builder = if job.network {
            // Allow public destinations only; the host and private networks stay blocked.
            builder.network(|network| {
                network.policy(NetworkPolicy::from_profiles([NetworkProfile::Public]))
            })
        } else {
            builder.disable_network()
        };
        let vm = match owned_boot(async move {
            let vm = OwnedVm::start(builder, ()).await;
            drop(image_lock);
            vm
        })
        .await
        {
            Ok(vm) => vm,
            Err(error) => return Outcome::StartupFailure(error.to_string()),
        };
        let deadline = tokio::time::Instant::now()
            + Duration::from_secs(job.timeout_secs).saturating_sub(started.elapsed());
        let pid = vm_pid(&vm).await;
        if cfg!(windows) {
            self.started.lock().unwrap().insert(job.attempt_id.into());
        }
        let mut meter = resources::CommandMeter::start();
        let sample = || {
            let process = pid.map_or_else(resources::Process::default, resources::process);
            (process, ram.is_some_and(|r| r.exit_code().is_some()))
        };
        let has_artifacts = !job.job.artifacts.is_empty();
        let outcome = resources::observe(
            settle_commands(
                stream_job(&vm, job, ram, log, started),
                async {
                    let result = if ram.is_some() {
                        vm.exec(
                            "/bin/sh",
                            ["-c", &ram_workspace::RamWorkspace::flush_script()],
                        )
                        .await
                    } else {
                        vm.exec("sync", [] as [&str; 0]).await
                    };
                    result.is_ok_and(|out| out.status().success)
                },
                cancel,
                deadline,
                ram,
                has_artifacts,
                log,
            ),
            || std::future::ready(sample()),
            |(process, collecting)| meter.sample(process, collecting),
        )
        .await;
        let (process, collecting) = sample();
        meter.sample(process, collecting);
        let host = meter.finish(job.resources).map(|kib| kib.div_ceil(1024));
        *job.peak_memory_mib = (*job.peak_memory_mib).max(host);
        sample_guest(&vm, job).await;
        if cfg!(windows) {
            self.started.lock().unwrap().remove(job.attempt_id);
        }
        vm.close().await;
        *job.peak_memory_mib =
            log_peak_memory(log, job.peak_memory_mib.unwrap_or_default() * 1024).await;
        outcome
    }
}

async fn settle_commands(
    commands: impl Future<Output = Outcome>,
    flush: impl Future<Output = bool>,
    cancel: &mut watch::Receiver<bool>,
    deadline: tokio::time::Instant,
    ram: Option<&ram_workspace::RamWorkspace<'_>>,
    has_artifacts: bool,
    log: &mpsc::Sender<Vec<u8>>,
) -> Outcome {
    tokio::pin!(commands);
    let mut outcome = tokio::select! {
        biased;
        Ok(()) = async { cancel.wait_for(|stop| *stop).await.map(|_| ()) } => ram_workspace::cancelled_outcome(ram, has_artifacts),
        result = &mut commands => result,
        _ = tokio::time::sleep_until(deadline) => Outcome::TimedOut,
    };
    if outcome == Outcome::TimedOut
        && let Some(timeout) = ram_workspace::timeout_flush(ram, has_artifacts)
    {
        outcome = tokio::select! {
            biased;
            Ok(()) = async { cancel.wait_for(|stop| *stop).await.map(|_| ()) } => ram_workspace::cancelled_outcome(ram, has_artifacts),
            flushed = tokio::time::timeout(timeout, flush) => {
                if !flushed.is_ok_and(|success| success) {
                    let _ = log.send(b"[guildbotics] flushing the job at its timeout failed: returned files may be incomplete\n".to_vec()).await;
                }
                Outcome::TimedOut
            }
        };
    }
    if outcome == Outcome::TimedOut
        && let Some(code) = ram.and_then(|ram| ram.exit_code())
    {
        outcome = Outcome::Exited(code);
    }
    outcome
}

async fn vm_pid(vm: &Sandbox) -> Option<u32> {
    Some(vm.local()?.handle.as_ref()?.lock().await.pid())
}

async fn sample_guest(vm: &Sandbox, job: &mut JobRun<'_>) {
    if let Ok(sample) = vm.metrics().await {
        let host = sample
            .memory_host_resident_bytes
            .map(|bytes| bytes.div_ceil(1 << 20));
        *job.peak_memory_mib = (*job.peak_memory_mib).max(host);
        if sample.memory_available_bytes.is_some() && sample.memory_bytes > 0 {
            let guest = sample.memory_bytes.div_ceil(1 << 20);
            job.resources.guest_peak_memory_mib =
                job.resources.guest_peak_memory_mib.max(Some(guest));
        }
    }
}

async fn stream_job(
    vm: &Sandbox,
    job: &mut JobRun<'_>,
    ram: Option<&ram_workspace::RamWorkspace<'_>>,
    log: &mpsc::Sender<Vec<u8>>,
    boot_started: Instant,
) -> Outcome {
    let script = ram.map_or_else(|| job_script(&job.job.commands), |ram| ram.script(job.job));
    let mut exec = match vm
        .exec_stream_with("/bin/sh", |exec| {
            exec.args(["-c", &script]).envs(job.env.iter().cloned())
        })
        .await
    {
        Ok(exec) => exec,
        Err(error) => return Outcome::StartupFailure(error.to_string()),
    };
    let mut memory = tokio::time::interval(resources::INTERVAL);
    memory.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
    let mut started = None;
    let outcome = loop {
        tokio::select! {
            _ = memory.tick() => sample_guest(vm, job).await,
            event = exec.recv() => match event {
                Some(ExecEvent::Started {..}) => {
                    started = Some(Instant::now());
                    let _ = log.send(format!("[guildbotics] sandbox started in {} ms\n", boot_started.elapsed().as_millis()).into_bytes()).await;
                }
                Some(ExecEvent::Stdout(bytes) | ExecEvent::Stderr(bytes)) => {
                    let _ = log.send(bytes.to_vec()).await;
                }
                Some(ExecEvent::Exited { code }) => break Outcome::Exited(code),
                Some(ExecEvent::Failed(error)) => break Outcome::StartupFailure(error.message),
                Some(ExecEvent::StdinError(_)) => {},
                None => break Outcome::StartupFailure("The microVM disconnected before reporting an exit status".into()),
            }
        }
    };
    if let Some(at) = started {
        let _ = log
            .send(
                format!(
                    "[guildbotics] commands ran for {} ms\n",
                    at.elapsed().as_millis()
                )
                .into_bytes(),
            )
            .await;
    }
    outcome
}

#[cfg(test)]
mod tests {
    use super::*;
    use gb_vm::sdk::sandbox::{SandboxConfig, VolumeMount};

    #[tokio::test]
    async fn sdk_command_outcomes_control_artifacts_and_cache() {
        use std::{cell::Cell, future};

        let (log, _lines) = mpsc::channel(4);
        for (stopped, exit, expected, artifacts, cache) in [
            (true, None, Outcome::Cancelled, false, false),
            (false, None, Outcome::TimedOut, true, false),
            (false, Some(1), Outcome::Exited(1), true, false),
            (false, Some(0), Outcome::Exited(0), true, true),
        ] {
            let (_stop, mut cancel) = watch::channel(stopped);
            let flushed = Cell::new(false);
            let result = settle_commands(
                async {
                    match exit {
                        Some(code) => Outcome::Exited(code),
                        None => future::pending().await,
                    }
                },
                async {
                    flushed.set(true);
                    true
                },
                &mut cancel,
                tokio::time::Instant::now(),
                None,
                true,
                &log,
            )
            .await;
            assert_eq!(result, expected);
            assert_eq!(flushed.get(), result == Outcome::TimedOut);
            assert_eq!(result.returns_artifacts(), artifacts);
            assert_eq!(result.saves_cache(true, false), cache);
            assert!(!result.saves_cache(true, true));
        }
    }

    #[tokio::test]
    async fn cancellation_interrupts_timeout_flush() {
        let (log, mut lines) = mpsc::channel(1);
        let (stop, mut cancel) = watch::channel(false);
        let outcome = settle_commands(
            std::future::pending(),
            async {
                stop.send(true).unwrap();
                std::future::pending().await
            },
            &mut cancel,
            tokio::time::Instant::now(),
            None,
            true,
            &log,
        )
        .await;
        assert_eq!(outcome, Outcome::Cancelled);
        assert!(!outcome.returns_artifacts());
        assert!(lines.try_recv().is_err());
    }

    #[tokio::test]
    async fn sdk_job_tmp_mount_is_executable_and_matches_the_requested_storage() {
        let runner = Microsandbox::runner(PathBuf::new(), "fixture", None);
        for size in [None, Some(2048)] {
            let builder = Sandbox::builder("job").image("img:dev");
            let config = runner
                .mount_job_tmp_sdk(builder, "attempt", size)
                .build()
                .await
                .unwrap();
            match (size, config.spec.mounts.as_slice()) {
                (
                    Some(mib),
                    [
                        VolumeMount::Tmpfs {
                            guest,
                            size_mib,
                            options,
                        },
                    ],
                ) => {
                    assert_eq!(guest, "/tmp");
                    assert_eq!(*size_mib, Some(mib));
                    assert!(!options.noexec && !options.readonly);
                }
                (
                    None,
                    [
                        VolumeMount::Named {
                            guest,
                            name,
                            create: Some(create),
                            ..
                        },
                    ],
                ) => {
                    assert_eq!(guest, "/tmp");
                    assert_eq!(name, "bv-tmp-fixture-attempt");
                    assert_eq!(create.capacity_mib, Some(4096));
                }
                (_, mounts) => panic!("unexpected job mounts: {mounts:?}"),
            }
        }
    }

    #[tokio::test]
    async fn sdk_mounts_use_the_same_work_disk_for_preparation_job_and_collection() {
        use gb_vm::sdk::sandbox::DiskImageFormat;

        let dir = tempfile::tempdir().unwrap();
        let overlay = dir.path().join("work.qcow2");
        crate::runner::disk::create_work_overlay(&overlay, 128 << 20).unwrap();
        let cache = JobDisk {
            name: "cache".into(),
            path: PathBuf::new(),
        };
        for work in [DiskMount::Named("work"), DiskMount::Overlay(&overlay)] {
            for phase in ["prep", "job", "collect"] {
                let mut config = SandboxConfig::default();
                config.spec.name = phase.into();
                let builder = SandboxBuilder::from(config).image("img:dev");
                let builder = if phase == "job" {
                    work.attach_to_sdk(builder, "/work")
                } else {
                    HelperDisks {
                        work,
                        cache: (phase == "collect").then_some(&cache),
                    }
                    .attach_to_sdk(builder)
                };
                let config = builder.build().await.unwrap();
                let mounts = &config.spec.mounts;
                let collecting = phase == "collect";
                assert_eq!(mounts.len(), 1 + usize::from(collecting));
                let work_mount = mounts
                    .iter()
                    .find(|mount| mount.guest() == "/work")
                    .unwrap();
                match (work, work_mount) {
                    (DiskMount::Named(_), VolumeMount::Named { name, .. }) => {
                        assert_eq!(name, "work");
                    }
                    (
                        DiskMount::Overlay(_),
                        VolumeMount::DiskImage {
                            host,
                            format,
                            fstype,
                            ..
                        },
                    ) => {
                        assert_eq!(host, &overlay);
                        assert_eq!(*format, DiskImageFormat::Qcow2);
                        assert_eq!(fstype.as_deref(), Some("ext4"));
                    }
                    (_, other) => panic!("unexpected /work mount: {other:?}"),
                }
                if collecting {
                    let mount = mounts.iter().find(|mount| mount.guest() == CACHE_MOUNT);
                    assert!(
                        matches!(mount, Some(VolumeMount::Named { name, .. }) if name == "cache")
                    );
                }
            }
        }
    }

    #[cfg(unix)]
    #[tokio::test]
    #[ignore = "requires an attending owner and a disposable microVM runtime with Alpine loaded"]
    async fn work_disks_reopen_while_an_unrelated_vm_is_running() {
        assert_eq!(
            std::env::var("GUILDBOTICS_REAL_EXECUTOR").as_deref(),
            Ok("1")
        );
        assert!(std::env::var_os("CI").is_none());
        let data = PathBuf::from(std::env::var_os("GUILDBOTICS_REAL_EXECUTOR_DATA").unwrap());
        assert!(data.is_absolute());
        let home = gb_vm::home(&data);
        gb_vm::check_runtime(&home).unwrap();
        let name = format!("disk-handoff-{}", std::process::id());
        let runner = Microsandbox::runner(home, &name, None);
        let size_mib = 128;
        let volume = runner.create_disk(&name, size_mib).await.unwrap();
        let temp = tempfile::tempdir().unwrap();
        let seed = temp.path().canonicalize().unwrap();
        std::fs::copy(&volume, seed.join(crate::runner::disk::CACHE_BASE)).unwrap();
        let overlay = seed.join("work.qcow2");
        crate::runner::disk::create_work_overlay(&overlay, size_mib << 20).unwrap();

        let mut results = Vec::new();
        for (kind, disk) in [
            ("named", DiskMount::Named(&name)),
            ("qcow2", DiskMount::Overlay(&overlay)),
        ] {
            let result = check_work_disk_handoff(&format!("{name}-{kind}"), disk).await;
            results.push((kind, result));
        }
        runner.remove_volumes(|volume| volume == name).await;
        assert!(
            results.iter().all(|(_, result)| result.is_ok()),
            "disk handoff results: {results:?}"
        );
    }

    #[cfg(unix)]
    async fn check_work_disk_handoff(name: &str, disk: DiskMount<'_>) -> anyhow::Result<()> {
        let builder = |phase| {
            Sandbox::builder(format!("{name}-{phase}"))
                .image("docker.io/library/alpine:3.22")
                .pull_policy(PullPolicy::Never)
                .disable_network()
                .ephemeral(true)
                .user("0:0")
                .cpus(1)
                .memory(256)
                .max_duration(90)
        };
        let prep = OwnedVm::start(disk.attach_to_sdk(builder("prep"), "/work"), ()).await?;
        let started = async {
            let written = prep
                .exec("/bin/sh", ["-ec", "echo prepared >/work/marker; sync"])
                .await?;
            anyhow::ensure!(written.status().success, "preparation did not write /work");
            // With 0.6.17 this supervisor inherits the prep VM's disk lock from our process.
            OwnedVm::start(builder("unrelated"), ())
                .await
                .map_err(Into::into)
        }
        .await;
        eprintln!("{name}: closing prep VM {:?}", vm_pid(&prep).await);
        prep.close().await;
        let unrelated = started?;
        eprintln!(
            "{name}: reopening /work while VM {:?} is running",
            vm_pid(&unrelated).await
        );
        let result = async {
            let job = OwnedVm::start(disk.attach_to_sdk(builder("job"), "/work"), ()).await?;
            let read = job.exec("/bin/cat", ["/work/marker"]).await;
            job.close().await;
            let read = read?;
            anyhow::ensure!(
                read.status().success && read.stdout()? == "prepared\n",
                "job did not read the prepared /work"
            );
            let live = unrelated.exec("/bin/true", [] as [&str; 0]).await?;
            anyhow::ensure!(
                live.status().success,
                "the unrelated VM stopped during the handoff"
            );
            Ok(())
        }
        .await;
        eprintln!("{name}: {result:?}");
        unrelated.close().await;
        result
    }
}
