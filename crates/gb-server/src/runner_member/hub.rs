//! Placement and assignment lifetimes live in the Hub.
use std::{
    collections::{BTreeMap, BTreeSet, VecDeque},
    path::{Path, PathBuf},
    sync::{Arc, Mutex},
    time::Duration,
};

use gb_config::agent_environment::{self, BaseImage};
use gb_environment::recipe::Recipe;
use gb_runner::{
    ci::{
        api::{LEASE_HEADER, Machine, RunnerReport, Usage},
        config::JobLimits,
        images::Image,
    },
    member_run::{ClaimedWork, Inventory, Preparation},
};
use tokio::{sync::oneshot, time::Instant};

use crate::dispatcher::{CapacityRefusal, DispatchFailure};

use super::lease::Lease;

const RELOCATE_AFTER: Duration = Duration::from_secs(600);
pub(crate) const HUB: &str = "hub-runner";

pub struct Work {
    pub id: String,
    pub key: String,
    pub repository: String,
    pub subject: Option<String>,
    pub snapshot: Option<Snapshot>,
    pub allocation: Usage,
}

pub enum Snapshot {
    Default(String),
    Custom {
        image: BaseImage,
        names: BTreeMap<String, String>,
    },
}

impl Snapshot {
    pub fn custom(image: BaseImage, recipe: &Recipe) -> Self {
        let names = image
            .digests
            .iter()
            .map(|(cpu, digest)| (cpu.clone(), recipe.name(Some(digest))))
            .collect();
        Self::Custom { image, names }
    }

    fn on<'a>(&'a self, runner: &ReadySnapshots) -> Option<&'a str> {
        let name = match self {
            Self::Default(name) => name,
            Self::Custom { image, names } => {
                let digest = image.digests.get(&runner.architecture)?;
                if !runner.images.iter().any(|held| {
                    held.architecture == runner.architecture
                        && held.digest == *digest
                        && held.supports(&image.reference)
                }) {
                    return None;
                }
                names.get(&runner.architecture)?
            }
        };
        runner.names.contains(name).then_some(name)
    }
}

#[derive(Default)]
struct ReadySnapshots {
    architecture: String,
    images: Vec<Image>,
    names: BTreeSet<String>,
}

#[derive(Default)]
pub struct Hub {
    state: Mutex<State>,
    file: Option<PathBuf>,
    pub changed: tokio::sync::Notify,
}

#[derive(Default)]
struct State {
    waiting: VecDeque<(Arc<Work>, oneshot::Sender<Admission>)>,
    active: BTreeMap<String, (Arc<Work>, Placement)>,
    locations: BTreeMap<String, Location>,
    runners: BTreeMap<String, Runner>,
    locations_dirty: bool,
}

#[derive(serde::Deserialize, serde::Serialize)]
struct Location {
    runner: String,
    slot: String,
    repository: String,
    subject: Option<String>,
    closed: bool,
    #[serde(skip)]
    waiting_since: Option<Instant>,
    #[serde(skip)]
    running: bool,
    #[serde(skip)]
    lost_checkout: bool,
}

struct Runner {
    checkouts: BTreeSet<String>,
    seen: Instant,
    capacity: Option<RunnerCapacity>,
}

struct RunnerCapacity {
    snapshots: Arc<ReadySnapshots>,
    machine: Machine,
    limits: JobLimits,
    ci: Usage,
}

#[derive(Clone)]
pub enum Placement {
    Hub { checkout: Option<String> },
    Remote(Arc<Lease>),
}

impl Placement {
    pub fn runner(&self) -> &str {
        match self {
            Self::Hub { .. } => HUB,
            Self::Remote(lease) => lease.runner(),
        }
    }
}

type Admission = Result<Placement, DispatchFailure>;

pub struct Wait {
    pub placement: oneshot::Receiver<Admission>,
    pub registration: Registration,
}

pub struct Registration {
    hub: Arc<Hub>,
    id: String,
}

impl Drop for Registration {
    fn drop(&mut self) {
        let mut state = self.hub.state.lock().unwrap();
        state.waiting.retain(|(work, _)| work.id != self.id);
        if let Some((work, place)) = state.active.remove(&self.id) {
            if let Placement::Remote(lease) = place {
                lease.revoke();
            }
            if let Some(location) = state.locations.get_mut(&work.key) {
                location.running = false;
            }
        }
        self.hub.changed.notify_waiters();
    }
}

impl Hub {
    pub async fn reserve(
        self: &Arc<Self>,
        branvil: &branvil::api::DataApi,
        work: Work,
        cancelled: &tokio_util::sync::CancellationToken,
    ) -> Result<(Placement, Registration), DispatchFailure> {
        let Wait {
            mut placement,
            registration,
        } = self.enqueue(work);
        let mut tick = tokio::time::interval(Duration::from_secs(2));
        tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
        loop {
            tokio::select! {
                biased;
                () = cancelled.cancelled() => return Err(DispatchFailure::Cancelled),
                result = &mut placement => {
                    return Ok((result.map_err(|_| DispatchFailure::Interrupted)??, registration));
                }
                capacity = async {
                    tokio::select! {
                        _ = tick.tick() => {},
                        () = self.changed.notified() => {},
                    }
                    branvil.member_run_capacity().await
                } => {
                    let capacity = capacity.map_err(|error| DispatchFailure::Journal(error.to_string()))?;
                    self.fill_local_capacity(&capacity);
                }
            }
        }
    }

    fn fill_local_capacity(&self, capacity: &branvil::api::MemberRunCapacity) {
        let machine = capacity
            .hub_enabled
            .then(gb_runner::runner::sample_machine)
            .flatten();
        let hub = capacity.hub_enabled.then(|| {
            (
                HUB,
                machine
                    .as_ref()
                    .map(|machine| Usage::capacity(machine, capacity.limits)),
            )
        });
        let remote = capacity
            .remote
            .iter()
            .map(|(name, total)| (name.as_str(), *total));
        self.state
            .lock()
            .unwrap()
            .reject_unplaceable(hub.into_iter().chain(remote));
        if let Some(machine) = machine {
            self.claim_hub(&machine, capacity.limits, capacity.ci);
        }
    }

    pub fn open(file: PathBuf) -> anyhow::Result<Self> {
        let locations = gb_base::files::read_if_present(&file)?
            .map(|bytes| serde_json::from_slice(&bytes))
            .transpose()?
            .unwrap_or_default();
        let hub = Self {
            state: Mutex::new(State {
                locations,
                ..Default::default()
            }),
            file: Some(file),
            changed: Default::default(),
        };
        let mut state = hub.state.lock().unwrap();
        if state.compact_hub() {
            hub.save(&mut state);
        }
        drop(state);
        Ok(hub)
    }

    pub fn subjects(&self, runner: Option<&str>) -> BTreeSet<String> {
        self.state
            .lock()
            .unwrap()
            .locations
            .values()
            .filter(|place| {
                runner.is_none_or(|runner| place.runner == runner || place.runner == HUB)
                    && !place.running
                    && !place.closed
            })
            .filter_map(|place| place.subject.clone())
            .collect()
    }

    pub fn close_subject(&self, subject: &str) {
        self.close_subjects(|candidate| candidate == subject);
    }

    fn close_subjects(&self, closed: impl Fn(&str) -> bool) {
        let mut state = self.state.lock().unwrap();
        let mut changed = false;
        for place in state.locations.values_mut() {
            if !place.running && !place.closed && place.subject.as_deref().is_some_and(&closed) {
                place.closed = true;
                changed = true;
            }
        }
        if changed {
            state.compact_hub();
            self.save(&mut state);
        }
    }

    pub(crate) async fn upkeep(api: crate::api::Shared) {
        let hub = &api.auth.member_runs;
        let mut tick = tokio::time::interval(Duration::from_secs(60));
        tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
        loop {
            tick.tick().await;
            let Some(data) = api.branvil.get() else {
                continue;
            };
            let mut closed = BTreeSet::new();
            for subject in hub.subjects(None) {
                if data.member_subject_closed(&subject).await {
                    closed.insert(subject);
                }
            }
            if !closed.is_empty() {
                hub.close_subjects(|subject| closed.contains(subject));
            }
            let mut workspaces: BTreeSet<_> = match data.execution_roots() {
                Ok(workspaces) => workspaces.into_iter().collect(),
                Err(error) => {
                    tracing::warn!("cannot read workspaces for member runner upkeep: {error}");
                    continue;
                }
            };
            workspaces.extend(api.selected().workspace.clone());
            let (registered, admission) = match data.member_runner_registry().await {
                Ok(registry) => registry,
                Err(error) => {
                    tracing::warn!("cannot read runner registry for member runner upkeep: {error}");
                    continue;
                }
            };
            let hub = hub.clone();
            let _ = tokio::task::spawn_blocking(move || {
                hub.collect(
                    |name| registered.contains(name),
                    workspaces.iter().map(PathBuf::as_path),
                );
                drop(admission);
                for workspace in &workspaces {
                    crate::member::git::remove_retired_runner_checkouts(workspace);
                }
            })
            .await;
        }
    }

    fn save(&self, state: &mut State) {
        state.locations_dirty = true;
        self.flush(state);
    }

    fn flush(&self, state: &mut State) {
        if state.locations_dirty
            && let Some(file) = &self.file
        {
            let result = serde_json::to_vec(&state.locations)
                .map_err(std::io::Error::other)
                .and_then(|bytes| gb_base::files::atomic_write(file, &bytes));
            if let Err(error) = result {
                tracing::warn!("cannot save member runner placement: {error}");
                return;
            }
        }
        state.locations_dirty = false;
    }

    pub fn forget_runner(&self, runner: &str, workspaces: &[PathBuf]) {
        self.collect(
            |name| !name.eq_ignore_ascii_case(runner),
            workspaces.iter().map(PathBuf::as_path),
        );
    }

    fn collect<'a>(
        &self,
        registered: impl Fn(&str) -> bool,
        workspaces: impl Iterator<Item = &'a Path>,
    ) {
        let mut state = self.state.lock().unwrap();
        let count = state.locations.len();
        state
            .locations
            .retain(|_, place| place.runner == HUB || place.running || registered(&place.runner));
        state.runners.retain(|runner, _| registered(runner));
        if state.locations.len() != count {
            state.locations_dirty = true;
        }
        self.flush(&mut state);
        if state.locations_dirty {
            return;
        }
        let mut keep = state
            .locations
            .values()
            .map(|place| (place.runner.as_str(), place.slot.as_str()))
            .map(crate::member::git::runner_checkout_key)
            .collect::<BTreeSet<_>>();
        keep.extend(state.active.values().filter_map(|(_, place)| {
            match place {
                Placement::Remote(lease) => Some(crate::member::git::runner_checkout_key((
                    lease.runner(),
                    lease.slot(),
                ))),
                Placement::Hub { checkout } => checkout
                    .as_deref()
                    .map(|slot| crate::member::git::runner_checkout_key((HUB, slot))),
            }
        }));
        for workspace in workspaces {
            crate::member::git::stage_runner_checkout_collection(workspace, &keep);
        }
    }

    pub fn remote_claim(
        &self,
        name: &str,
        report: &RunnerReport,
        limits: JobLimits,
        ci: Usage,
        enabled: bool,
        can_start: bool,
    ) -> Option<ClaimedWork> {
        let inventory = report.member_runs.as_ref()?;
        let machine = report
            .machine
            .as_ref()
            .filter(|_| enabled && can_start && !inventory.snapshots.is_empty());
        let snapshots = Arc::new(ReadySnapshots {
            architecture: report.architecture.clone(),
            images: report.images.clone(),
            names: inventory.snapshots.clone(),
        });
        self.observe(
            name,
            inventory,
            machine.map(|machine| RunnerCapacity {
                snapshots: snapshots.clone(),
                machine: machine.clone(),
                limits,
                ci,
            }),
        );
        let claim = machine.and_then(|machine| {
            match self.assign(name, Some(&snapshots), machine, limits, ci, false)? {
                Placement::Remote(lease) => Some(lease.claim()),
                Placement::Hub { .. } => None,
            }
        });
        let keep = self.keep(name);
        Some(match claim {
            Some(claim) => ClaimedWork::Member { claim, keep },
            None => ClaimedWork::Idle { keep },
        })
    }

    fn preparation_images(&self, templates: &Path) -> Vec<Image> {
        let mut images = BTreeSet::new();
        let mut add = |image: &BaseImage| {
            images.extend(image.digests.iter().map(|(architecture, digest)| Image {
                reference: image.reference.clone(),
                architecture: architecture.clone(),
                digest: digest.clone(),
            }));
        };
        if let Some(data) = self.file.as_deref().and_then(Path::parent) {
            match gb_environment::registered_workspaces(data) {
                Ok(workspaces) => {
                    for workspace in workspaces {
                        match agent_environment::image(
                            &workspace.join(".guildbotics/config"),
                            templates,
                        ) {
                            Ok(Some(image)) => add(&image),
                            Ok(None) => {}
                            Err(error) => tracing::warn!("cannot read member image: {error}"),
                        }
                    }
                }
                Err(error) => tracing::warn!("cannot read member workspaces: {error}"),
            }
        }
        // Also cover work from execution roots outside the workspace registry
        // and a declaration captured before the workspace was edited.
        let state = self.state.lock().unwrap();
        for (work, _) in &state.waiting {
            if let Some(Snapshot::Custom { image, .. }) = &work.snapshot {
                add(image);
            }
        }
        for (work, _) in state.active.values() {
            if let Some(Snapshot::Custom { image, .. }) = &work.snapshot {
                add(image);
            }
        }
        images.into_iter().collect()
    }

    pub async fn request(
        &self,
        runner: String,
        route: branvil::host::MemberRunnerRoute,
        request: axum::extract::Request,
    ) -> axum::response::Response {
        use axum::{
            extract::{FromRequestParts, ws::WebSocketUpgrade},
            http::StatusCode,
            response::IntoResponse,
        };
        use branvil::host::MemberRunnerRoute;

        let lease_of = |headers: &axum::http::HeaderMap| {
            headers
                .get(LEASE_HEADER)
                .and_then(|v| v.to_str().ok())
                .unwrap_or_default()
                .to_owned()
        };
        match route {
            MemberRunnerRoute::Preparation { enabled } => {
                let templates = gb_base::home::python_package().join("templates");
                let snapshot = enabled
                    .then(|| {
                        Recipe::load(&templates)
                            .map(|recipe| recipe.name(None))
                            .inspect_err(|error| {
                                tracing::warn!("cannot read the member snapshot recipe: {error}")
                            })
                            .ok()
                    })
                    .flatten();
                axum::Json(Preparation {
                    version: gb_base::BUILD_VERSION.into(),
                    enabled,
                    snapshot,
                    images: if enabled {
                        self.preparation_images(&templates)
                    } else {
                        Vec::new()
                    },
                })
                .into_response()
            }
            MemberRunnerRoute::Package => {
                let package = gb_base::home::python_package();
                match tokio::task::spawn_blocking(move || super::transfer::pack(&package)).await {
                    Ok(Ok(data)) => {
                        ([("x-guildbotics-version", gb_base::BUILD_VERSION)], data).into_response()
                    }
                    _ => StatusCode::INTERNAL_SERVER_ERROR.into_response(),
                }
            }
            MemberRunnerRoute::Heartbeat(id) => {
                let token = lease_of(request.headers());
                if self
                    .lease(&id)
                    .is_some_and(|lease| lease.renew(&runner, &token))
                {
                    StatusCode::NO_CONTENT.into_response()
                } else {
                    StatusCode::CONFLICT.into_response()
                }
            }
            MemberRunnerRoute::Stream(id) => {
                let (mut parts, _) = request.into_parts();
                let token = lease_of(&parts.headers);
                let Some(lease) = self
                    .lease(&id)
                    .filter(|lease| lease.admitted(&runner, &token))
                else {
                    return StatusCode::CONFLICT.into_response();
                };
                let Ok(upgrade) = WebSocketUpgrade::from_request_parts(&mut parts, &()).await
                else {
                    return StatusCode::BAD_REQUEST.into_response();
                };
                if !lease.connect(&runner, &token) {
                    return StatusCode::CONFLICT.into_response();
                }
                upgrade
                    .max_frame_size(128 * 1024)
                    .max_message_size(128 * 1024)
                    .on_upgrade(move |socket| async move {
                        lease.set_socket(socket);
                    })
            }
        }
    }

    pub fn enqueue(self: &Arc<Self>, work: Work) -> Wait {
        let (tx, placement) = oneshot::channel();
        let id = work.id.clone();
        let mut state = self.state.lock().unwrap();
        if let Some(place) = state.locations.get_mut(&work.key) {
            place.waiting_since = Some(Instant::now());
        }
        state.waiting.push_back((Arc::new(work), tx));
        self.changed.notify_waiters();
        Wait {
            placement,
            registration: Registration {
                hub: self.clone(),
                id,
            },
        }
    }

    fn observe(&self, name: &str, inventory: &Inventory, capacity: Option<RunnerCapacity>) {
        let mut state = self.state.lock().unwrap();
        let checkouts = inventory.checkouts.iter().cloned().collect::<BTreeSet<_>>();
        let expired = state.runners.get(name).is_none_or(|runner| {
            runner.seen.elapsed() >= Duration::from_secs(gb_runner::member_run::LEASE_SECS)
        });
        let count = state.locations.len();
        state.locations.retain(|_, place| {
            place.runner != name
                || !place.closed
                || place.running
                || (!expired && checkouts.contains(&place.slot))
        });
        if state.locations.len() != count {
            self.save(&mut state);
        }
        state.runners.insert(
            name.into(),
            Runner {
                checkouts,
                seen: Instant::now(),
                capacity,
            },
        );
        self.changed.notify_waiters();
    }

    pub fn keep(&self, name: &str) -> Vec<String> {
        self.state
            .lock()
            .unwrap()
            .locations
            .values()
            .filter(|place| place.runner == name)
            .map(|place| place.slot.clone())
            .collect()
    }

    pub fn lease(&self, id: &str) -> Option<Arc<Lease>> {
        let state = self.state.lock().unwrap();
        let (_, Placement::Remote(lease)) = state.active.get(id)? else {
            return None;
        };
        Some(lease.clone())
    }

    pub fn usage(&self, runner: &str) -> Usage {
        State::usage(&self.state.lock().unwrap(), runner)
    }

    pub fn lost_checkout(&self, id: &str) -> bool {
        let state = self.state.lock().unwrap();
        state
            .active
            .get(id)
            .and_then(|(work, _)| state.locations.get(&work.key))
            .is_some_and(|location| location.lost_checkout)
    }

    #[cfg(test)]
    fn claim(
        &self,
        runner: &str,
        snapshot: Option<&str>,
        machine: &Machine,
        limits: JobLimits,
        ci: Usage,
        hub_available: bool,
    ) -> Option<gb_runner::member_run::Claim> {
        let snapshots = ReadySnapshots {
            names: snapshot.into_iter().map(str::to_owned).collect(),
            ..Default::default()
        };
        match self.assign(runner, Some(&snapshots), machine, limits, ci, hub_available)? {
            Placement::Remote(lease) => Some(lease.claim()),
            Placement::Hub { .. } => None,
        }
    }

    pub fn claim_hub(&self, machine: &Machine, limits: JobLimits, ci: Usage) {
        self.assign(HUB, None, machine, limits, ci, true);
    }

    fn assign(
        &self,
        runner: &str,
        snapshots: Option<&ReadySnapshots>,
        machine: &Machine,
        limits: JobLimits,
        ci: Usage,
        hub_available: bool,
    ) -> Option<Placement> {
        let now = Instant::now();
        let mut state = self.state.lock().unwrap();
        let total = Usage::capacity(machine, limits);
        let usage = ci.plus(state.usage(runner));
        if usage.slots >= limits.max_jobs as usize {
            return None;
        }
        let mut best = None;
        for (index, (work, tx)) in state.waiting.iter().enumerate() {
            let snapshot = snapshots.and_then(|ready| work.snapshot.as_ref()?.on(ready));
            if tx.is_closed()
                || (runner != HUB && snapshot.is_none())
                || !work.allocation.within(total)
            {
                continue;
            }
            let location = state.locations.get(&work.key);
            let other_idle = state.locations.values().any(|place| {
                place.runner != runner
                    && place.closed
                    && !place.running
                    && place.repository == work.repository
                    && state.runners.get(&place.runner).is_some_and(|r| {
                        r.checkouts.contains(&place.slot)
                            && now.duration_since(r.seen)
                                < Duration::from_secs(gb_runner::member_run::LEASE_SECS)
                            && r.capacity.as_ref().is_some_and(|capacity| {
                                work.snapshot
                                    .as_ref()
                                    .and_then(|snapshot| snapshot.on(&capacity.snapshots))
                                    .is_some()
                                    && fits(
                                        &capacity.machine,
                                        capacity.limits,
                                        capacity.ci.plus(state.usage(&place.runner)),
                                        work.allocation,
                                    )
                            })
                    })
            });
            let rank = match location {
                Some(location) if location.running => continue,
                Some(location) if location.runner == runner => 0,
                Some(location)
                    if location
                        .waiting_since
                        .is_some_and(|since| now.duration_since(since) < RELOCATE_AFTER) =>
                {
                    continue;
                }
                _ if state.locations.values().any(|place| {
                    place.closed
                        && !place.running
                        && place.runner == runner
                        && place.repository == work.repository
                }) =>
                {
                    1
                }
                _ if other_idle => continue,
                _ if runner == HUB => 2,
                _ if hub_available => continue,
                _ => 3,
            };
            if best
                .as_ref()
                .is_none_or(|(_, best_rank, _)| rank < *best_rank)
            {
                best = Some((index, rank, snapshot.map(str::to_owned)));
            }
        }
        let (index, _, snapshot) = best?;
        let allocation = state.waiting[index].0.allocation;
        if !fits(machine, limits, usage, allocation) {
            return None;
        }
        let (work, reply) = state.waiting.remove(index)?;
        let previous = state.locations.get(&work.key);
        let lost_checkout = previous.is_some_and(|place| {
            place.runner != HUB
                && place.runner != runner
                && state.runners.get(&place.runner).is_none_or(|previous| {
                    previous.seen.elapsed()
                        >= Duration::from_secs(gb_runner::member_run::LEASE_SECS)
                })
        });
        let reusable = state
            .locations
            .iter()
            .find(|(_, place)| {
                place.closed
                    && !place.running
                    && place.runner == runner
                    && place.repository == work.repository
            })
            .map(|(key, place)| (key.clone(), place.slot.clone()));
        let (slot, reused) = match (previous, reusable) {
            (Some(place), _) if place.runner == runner => (place.slot.clone(), None),
            (_, Some((key, slot))) if runner != HUB => (slot, Some(key)),
            (Some(_), _) => {
                use sha2::{Digest, Sha256};
                let slot = loopback_auth::hex(&Sha256::digest(work.id.as_bytes()));
                (slot, None)
            }
            _ => (work.key.clone(), None),
        };
        let place = if runner == HUB {
            Placement::Hub {
                checkout: (slot != work.key).then(|| slot.clone()),
            }
        } else {
            Placement::Remote(Arc::new(Lease::new(
                work.id.clone(),
                runner.into(),
                slot.clone(),
                snapshot.expect("remote snapshot was matched"),
            )))
        };
        reply.send(Ok(place.clone())).ok()?;
        if let Some(reused) = reused {
            state.locations.remove(&reused);
        }
        if work.subject.is_some() {
            state.locations.insert(
                work.key.clone(),
                Location {
                    runner: runner.into(),
                    slot,
                    repository: work.repository.clone(),
                    subject: work.subject.clone(),
                    closed: false,
                    waiting_since: None,
                    running: true,
                    lost_checkout,
                },
            );
            self.save(&mut state);
        }
        state.active.insert(work.id.clone(), (work, place.clone()));
        self.changed.notify_waiters();
        Some(place)
    }
}

fn fits(machine: &Machine, limits: JobLimits, usage: Usage, allocation: Usage) -> bool {
    let reserve = limits.memory_reserve_mib(machine.total_memory_mib);
    allocation.memory_mib <= machine.available_memory_mib.saturating_sub(reserve)
        && usage.plus(allocation).fits(machine, limits)
        && machine.commit.as_ref().is_none_or(|commit| {
            allocation.memory_mib <= commit.available_mib.saturating_sub(usage.memory_mib)
        })
}

impl State {
    fn reject_unplaceable<'a>(&mut self, places: impl Iterator<Item = (&'a str, Option<Usage>)>) {
        let places = places.collect::<Vec<_>>();
        self.waiting = std::mem::take(&mut self.waiting)
            .into_iter()
            .filter_map(|(work, reply)| {
                if reply.is_closed() {
                    return None;
                }
                let eligible = || {
                    places
                        .iter()
                        .filter(|(name, _)| *name == HUB || work.snapshot.is_some())
                };
                if eligible()
                    .any(|(_, total)| total.is_none_or(|total| work.allocation.within(total)))
                {
                    return Some((work, reply));
                }
                let limits = eligible()
                    .filter_map(|(name, total)| total.map(|total| ((*name).to_owned(), total)))
                    .collect::<Vec<_>>();
                let failure = if limits.is_empty() {
                    DispatchFailure::RunnersDisabled
                } else {
                    DispatchFailure::RunnerCapacity(CapacityRefusal {
                        required: work.allocation,
                        limits,
                    })
                };
                let _ = reply.send(Err(failure));
                None
            })
            .collect();
    }

    fn compact_hub(&mut self) -> bool {
        let count = self.locations.len();
        let mut repositories = BTreeSet::new();
        self.locations.retain(|_, place| {
            place.runner != HUB
                || !place.closed
                || place.running
                || repositories.insert(place.repository.clone())
        });
        self.locations.len() != count
    }

    fn usage(&self, runner: &str) -> Usage {
        self.active
            .values()
            .filter_map(|(work, place)| (place.runner() == runner).then_some(work.allocation))
            .fold(Usage::default(), Usage::plus)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn work(id: &str, key: &str) -> Work {
        Work {
            id: id.into(),
            key: key.into(),
            repository: "example".into(),
            subject: Some(key.into()),
            snapshot: Some(Snapshot::Default("recipe".into())),
            allocation: Usage {
                slots: 1,
                cpus: 2,
                memory_mib: 4000,
            },
        }
    }

    fn machine() -> Machine {
        Machine {
            logical_cpus: 4,
            total_memory_mib: 16000,
            available_memory_mib: 16000,
            commit: None,
        }
    }

    fn report(limits: JobLimits) -> RunnerReport {
        RunnerReport {
            version: gb_base::BUILD_VERSION.into(),
            max_jobs: limits.max_jobs,
            architecture: "test".into(),
            executor: "test".into(),
            executor_state: gb_runner::ci::api::ExecutorState::Ready,
            executor_detail: None,
            images: vec![],
            accept: true,
            running_jobs: 0,
            machine: Some(machine()),
            cache_groups: None,
            ram_unsupported_images: BTreeSet::new(),
            member_runs: Some(Inventory {
                snapshots: BTreeSet::from(["recipe".into()]),
                checkouts: vec!["cached".into()],
                preparation: None,
            }),
        }
    }

    #[test]
    fn custom_work_requires_the_claiming_cpus_snapshot_and_current_image() {
        let hub = Arc::new(Hub::default());
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        let recipe = Recipe {
            image: "base:1".into(),
            steps: vec![],
        };
        let arm = "sha256:".to_owned() + &"a".repeat(64);
        let amd = "sha256:".to_owned() + &"b".repeat(64);
        let image = BaseImage {
            reference: "example/agent:dev".into(),
            digests: [("arm64".into(), arm.clone()), ("amd64".into(), amd.clone())].into(),
        };
        let mut custom = work("custom", "custom");
        custom.snapshot = Some(Snapshot::custom(image.clone(), &recipe));
        let mut waiting = hub.enqueue(custom);
        assert_eq!(hub.preparation_images(Path::new(".")).len(), 2);
        let mut report = report(limits);
        report.architecture = "amd64".into();
        let claim = |report: &RunnerReport| {
            hub.remote_claim("remote", report, limits, Usage::default(), true, true)
        };

        // An arm64 artifact plus the correct amd64 image cannot run the job.
        let advertised = report.member_runs.as_mut().unwrap();
        advertised.snapshots.insert(recipe.name(Some(&arm)));
        report.images.push(Image {
            reference: image.reference.clone(),
            architecture: "amd64".into(),
            digest: amd.clone(),
        });
        assert!(matches!(claim(&report), Some(ClaimedWork::Idle { .. })));

        let expected = recipe.name(Some(&amd));
        report
            .member_runs
            .as_mut()
            .unwrap()
            .snapshots
            .insert(expected.clone());
        for held in [
            vec![],
            vec![Image {
                digest: arm.clone(),
                ..report.images[0].clone()
            }],
            vec![Image {
                reference: "example/other:dev".into(),
                ..report.images[0].clone()
            }],
        ] {
            let mismatched = RunnerReport {
                images: held,
                ..report.clone()
            };
            assert!(matches!(claim(&mismatched), Some(ClaimedWork::Idle { .. })));
        }

        // A missing custom image does not prevent a default-image claim.
        let mut default = hub.enqueue(work("default", "default"));
        let missing = RunnerReport {
            images: vec![],
            ..report.clone()
        };
        assert!(matches!(claim(&missing), Some(ClaimedWork::Member { .. })));
        assert!(matches!(
            default.placement.try_recv(),
            Ok(Ok(Placement::Remote(_)))
        ));
        drop(default);
        assert!(matches!(claim(&report), Some(ClaimedWork::Member { .. })));
        let Ok(Ok(Placement::Remote(lease))) = waiting.placement.try_recv() else {
            panic!("custom work must be assigned");
        };
        assert_eq!(lease.snapshot(), expected);
    }

    #[test]
    fn oversized_work_is_refused_without_blocking_the_next_run() {
        let hub = Arc::new(Hub::default());
        let limits = JobLimits {
            cpu_multiplier_percent: 100,
            memory_reserve_percent: 10,
            ..JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default())
        };
        let mut oversized = work("large", "large");
        oversized.allocation.cpus = 5;
        oversized.allocation.memory_mib = 16000;
        let mut oversized = hub.enqueue(oversized);
        let mut next = hub.enqueue(work("next", "next"));
        let total = Usage::capacity(&machine(), limits);
        hub.claim_hub(&machine(), limits, Usage::default());
        assert!(matches!(
            next.placement.try_recv(),
            Ok(Ok(Placement::Hub { .. }))
        ));

        let remote = Usage { cpus: 1, ..total };
        hub.state
            .lock()
            .unwrap()
            .reject_unplaceable([(HUB, Some(total)), ("_east_", Some(remote))].into_iter());
        let Ok(Err(DispatchFailure::RunnerCapacity(reason))) = oversized.placement.try_recv()
        else {
            panic!("the oversized run must receive its refusal");
        };
        let english = reason.render("en");
        assert!(english.contains("5 vCPU and 16000 MiB"), "{english}");
        assert!(
            english.contains(
                "Limits by machine\n- `hub-runner` (4 vCPU, 14400 MiB of memory)\n- `_east_` (1 vCPU, 14400 MiB of memory)"
            ),
            "{english}"
        );
        assert!(
            english.contains("agent_environment.yml") && english.contains("Settings → CI"),
            "{english}"
        );
        let japanese = reason.render("ja");
        assert!(
            japanese.contains("CPU 5 個とメモリ 16000 MiB"),
            "{japanese}"
        );
        assert!(
            japanese.contains("実行先ごとの上限\n- `hub-runner`（CPU 4 個、メモリ 14400 MiB）\n- `_east_`（CPU 1 個、メモリ 14400 MiB）"),
            "{japanese}"
        );
        assert!(
            japanese.contains("agent_environment.yml") && japanese.contains("設定 → CI"),
            "{japanese}"
        );
    }

    #[test]
    fn manual_read_only_work_uses_only_the_hub_limit() {
        let hub = Arc::new(Hub::default());
        let mut manual = work("manual", "manual");
        manual.subject = None;
        manual.snapshot = None;
        let need = manual.allocation;
        let mut manual = hub.enqueue(manual);
        let hub_total = Usage {
            memory_mib: 2000,
            ..need
        };
        hub.state.lock().unwrap().reject_unplaceable(
            [
                (HUB, Some(hub_total)),
                ("offline", None),
                ("remote", Some(need)),
            ]
            .into_iter(),
        );
        let Ok(Err(DispatchFailure::RunnerCapacity(reason))) = manual.placement.try_recv() else {
            panic!("the Hub-only run must receive its refusal");
        };
        let message = reason.render("ja");
        assert!(message.contains("CPU 2 個とメモリ 4000 MiB"), "{message}");
        assert!(
            message.contains("- `hub-runner`（CPU 2 個、メモリ 2000 MiB）"),
            "{message}"
        );
        assert!(!message.contains("remote"), "{message}");
    }

    #[test]
    fn waiting_for_free_memory_reserves_the_first_run_until_capacity_changes() {
        let hub = Arc::new(Hub::default());
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        let mut machine = machine();
        machine.available_memory_mib = 5000;
        let mut first = hub.enqueue(work("first", "first"));
        let mut small = work("small", "small");
        small.allocation.memory_mib = 1000;
        let mut small = hub.enqueue(small);
        let check = |limits| {
            hub.state
                .lock()
                .unwrap()
                .reject_unplaceable([(HUB, Some(Usage::capacity(&machine, limits)))].into_iter())
        };
        check(limits);
        hub.claim_hub(&machine, limits, Usage::default());
        assert!(matches!(
            first.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));
        assert!(matches!(
            small.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));

        let limits = JobLimits {
            memory_reserve_percent: 80,
            ..limits
        };
        check(limits);
        assert!(matches!(
            first.placement.try_recv(),
            Ok(Err(DispatchFailure::RunnerCapacity(_)))
        ));
        machine.available_memory_mib = machine.total_memory_mib;
        hub.claim_hub(&machine, limits, Usage::default());
        assert!(matches!(
            small.placement.try_recv(),
            Ok(Ok(Placement::Hub { .. }))
        ));
    }

    #[test]
    fn eligible_runner_with_unknown_capacity_keeps_oversized_work_queued() {
        let hub = Arc::new(Hub::default());
        let run = work("waiting", "waiting");
        let total = Usage {
            memory_mib: 2000,
            ..run.allocation
        };
        let mut pending = hub.enqueue(run);
        hub.state
            .lock()
            .unwrap()
            .reject_unplaceable([(HUB, Some(total)), ("unknown", None)].into_iter());
        assert!(matches!(
            pending.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));
        hub.state
            .lock()
            .unwrap()
            .reject_unplaceable([(HUB, Some(total)), ("unknown", Some(total))].into_iter());
        assert!(matches!(
            pending.placement.try_recv(),
            Ok(Err(DispatchFailure::RunnerCapacity(_)))
        ));
    }

    #[test]
    fn hub_compacts_existing_records_and_keeps_idle_checkout_priority() {
        let root = tempfile::tempdir().unwrap();
        let file = root.path().join("placements.json");
        let locations = [
            ("old-1", "example", true),
            ("old-2", "example", true),
            ("other", "other", true),
            ("active-work", "example", false),
        ]
        .map(|(slot, repository, closed)| {
            (
                slot,
                Location {
                    runner: HUB.into(),
                    slot: slot.into(),
                    repository: repository.into(),
                    subject: Some(slot.into()),
                    closed,
                    waiting_since: None,
                    running: false,
                    lost_checkout: false,
                },
            )
        })
        .into_iter()
        .collect::<BTreeMap<_, _>>();
        std::fs::write(&file, serde_json::to_vec(&locations).unwrap()).unwrap();
        let hub = Arc::new(Hub::open(file.clone()).unwrap());
        let persisted: BTreeMap<String, Location> =
            serde_json::from_slice(&std::fs::read(file).unwrap()).unwrap();
        assert_eq!(
            persisted.keys().map(String::as_str).collect::<Vec<_>>(),
            ["active-work", "old-1", "other"]
        );
        hub.close_subject("active-work");
        assert_eq!(hub.keep(HUB).len(), 2);

        let mut first = work("first", "first");
        first.repository = "no-idle-checkout".into();
        let mut first = hub.enqueue(first);
        let mut preferred = hub.enqueue(work("preferred", "preferred"));
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        hub.claim_hub(&machine(), limits, Usage::default());
        assert!(matches!(
            first.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));
        assert!(matches!(
            preferred.placement.try_recv(),
            Ok(Ok(Placement::Hub { .. }))
        ));
    }

    #[tokio::test(start_paused = true)]
    async fn collection_preserves_disconnected_and_active_checkouts_and_removes_obsolete_records() {
        use crate::member::git::runner_checkout_key;
        let root = tempfile::tempdir().unwrap();
        let file = root.path().join("placements.json");
        let hub = Arc::new(Hub::open(file.clone()).unwrap());
        let checkout_dir = root
            .path()
            .join(".guildbotics/local/member_git/bot/runner-checkouts");
        let checkout = |runner: &str, slot: &str| {
            let path = checkout_dir.join(runner_checkout_key((runner, slot)));
            std::fs::create_dir_all(&path).unwrap();
            std::fs::write(path.join("checkout.json"), "{}").unwrap();
            path
        };
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        let start = |runner, id, key| {
            let run = hub.enqueue(work(id, key));
            hub.claim(
                runner,
                Some("recipe"),
                &machine(),
                limits,
                Usage::default(),
                false,
            )
            .unwrap();
            run.registration
        };
        for (runner, key) in [
            ("deleted", "deleted"),
            ("offline", "offline"),
            ("moving", "moving"),
            ("ending", "ending"),
        ] {
            drop(start(runner, key, key));
        }
        let deleted = checkout("deleted", "deleted");
        let offline = checkout("offline", "offline");
        let moved = checkout("moving", "moving");
        let ended = checkout("ending", "ending");
        let orphan = checkout("previously-deleted", "previously-relocated");
        let next = hub.enqueue(work("resumed", "moving"));
        tokio::time::advance(RELOCATE_AFTER).await;
        let claim = hub
            .claim(
                "new",
                Some("recipe"),
                &machine(),
                limits,
                Usage::default(),
                false,
            )
            .unwrap();
        let slot = hub.lease(&claim.id).unwrap().slot().to_owned();
        let active = checkout("new", &slot);
        hub.close_subject("offline");
        hub.close_subject("ending");
        hub.observe(
            "ending",
            &Inventory {
                snapshots: BTreeSet::from(["recipe".into()]),
                checkouts: vec!["ending".into()],
                preparation: None,
            },
            None,
        );
        let workspaces = [root.path().to_owned()];
        hub.forget_runner("DELETED", &workspaces);
        assert!(!deleted.exists());
        assert!(hub.keep("deleted").is_empty());
        hub.collect(
            |name| ["offline", "moving", "ending", "new"].contains(&name),
            std::iter::once(root.path()),
        );
        for path in [deleted, moved, ended, orphan] {
            assert!(!path.exists(), "{}", path.display());
        }
        assert!(offline.exists());
        assert!(active.exists());
        assert!(hub.keep("deleted").is_empty());
        assert_eq!(hub.keep("offline"), ["offline"]);
        drop(next.registration);
        assert_eq!(Hub::open(file).unwrap().keep("new"), [slot]);
    }

    #[tokio::test(start_paused = true)]
    async fn collection_retries_hub_clones_and_preserves_live_checkouts() {
        use crate::member::git::{remove_retired_runner_checkouts, runner_checkout_key};

        let root = tempfile::tempdir().unwrap();
        let hub = Arc::new(Hub::open(root.path().join("placements.json")).unwrap());
        let local = root.path().join(".guildbotics/local");
        let member = local.join("member_git/bot");
        let clones = local.join("clones/bot");
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());

        let warm = hub.enqueue(work("warm", "a-warm"));
        hub.claim_hub(&machine(), limits, Usage::default());
        drop(warm.registration);
        hub.close_subject("a-warm");

        let remote = hub.enqueue(work("remote-run", "ticket"));
        hub.claim(
            "runner",
            Some("recipe"),
            &machine(),
            limits,
            Usage::default(),
            false,
        )
        .unwrap();
        drop(remote.registration);
        let mut moved = hub.enqueue(work("hub-run", "ticket"));
        tokio::time::advance(RELOCATE_AFTER).await;
        hub.claim_hub(&machine(), limits, Usage::default());
        let Ok(Ok(Placement::Hub {
            checkout: Some(slot),
        })) = moved.placement.try_recv()
        else {
            panic!("the resumed work must have a Hub checkout");
        };

        let write_record = |group: &Path, slot: &str| {
            std::fs::create_dir_all(group).unwrap();
            std::fs::write(group.join(format!("{slot}.json")), "{}").unwrap();
        };
        let groups = member.join("runner-checkouts");
        let hub_key = runner_checkout_key((HUB, &slot));
        let hub_group = groups.join(&hub_key);
        let remote_group = groups.join(runner_checkout_key(("runner", "ticket")));
        let ordinary_group = member.join("checkouts");
        let hub_slot = "1".repeat(64);
        let remote_slot = "2".repeat(64);
        let ordinary_slot = "3".repeat(64);
        write_record(&hub_group, &hub_slot);
        write_record(&remote_group, &remote_slot);
        write_record(&ordinary_group, &ordinary_slot);
        let clone = clones.join(&hub_slot);
        let ordinary = clones.join(ordinary_slot);
        let unrecorded = clones.join("4".repeat(64));
        let remote_clone = root.path().join("runner-workspace").join(remote_slot);
        for path in [&clone, &ordinary, &unrecorded, &remote_clone] {
            std::fs::create_dir_all(path).unwrap();
        }

        let collect = || hub.collect(|name| name == "runner", std::iter::once(root.path()));
        hub.close_subject("ticket");
        collect();
        assert!(hub_group.is_dir() && clone.is_dir());
        assert!(!remote_group.exists());
        assert!(remote_clone.is_dir());

        drop(moved.registration);
        collect();
        assert!(hub_group.is_dir() && clone.is_dir());

        hub.close_subject("ticket");
        assert_eq!(hub.keep(HUB), ["a-warm"]);
        std::fs::remove_dir(&clone).unwrap();
        std::fs::write(&clone, "blocks directory removal").unwrap();
        collect();
        assert!(hub_group.is_dir() && clone.is_file());

        std::fs::remove_file(&clone).unwrap();
        std::fs::create_dir_all(clone.join("target")).unwrap();
        std::fs::write(clone.join("target/cache"), "old clone").unwrap();
        let unrelated = clones.join(format!(".retired-{hub_key}"));
        std::fs::create_dir_all(&unrelated).unwrap();
        collect();
        assert!(!hub_group.exists() && !clone.exists());
        let retired_records = groups.join(format!(".retired-{hub_key}"));
        assert!(
            retired_records.is_dir(),
            "retired records must survive the locked phase"
        );
        let retired = clones.join(
            std::fs::read_dir(&retired_records)
                .unwrap()
                .map(|entry| entry.unwrap().file_name())
                .find(|name| name.to_string_lossy().starts_with(".retired-"))
                .unwrap(),
        );
        assert!(retired.join("target/cache").is_file());
        let record = retired_records.join(format!("{hub_slot}.json"));
        assert!(record.is_file());

        // A deletion error keeps the detached records. A later checkout at the
        // same slot can be prepared independently while that deletion is retried.
        let blocked = retired.with_extension("blocked");
        std::fs::rename(&retired, &blocked).unwrap();
        std::fs::write(&retired, "blocks directory removal").unwrap();
        write_record(&hub_group, &hub_slot);
        std::fs::create_dir(&clone).unwrap();
        collect();
        remove_retired_runner_checkouts(root.path());
        assert!(record.is_file() && retired.is_file());
        assert!(hub_group.is_dir() && clone.is_dir());
        std::fs::remove_file(&retired).unwrap();
        std::fs::rename(blocked, &retired).unwrap();

        remove_retired_runner_checkouts(root.path());
        assert!(!retired_records.exists() && !retired.exists());
        assert!(hub_group.is_dir() && clone.is_dir());
        assert!(ordinary_group.is_dir() && ordinary.is_dir());
        assert!(unrecorded.is_dir());
        assert!(unrelated.is_dir());
        assert!(remote_clone.is_dir());
    }

    #[test]
    fn host_accounts_for_hub_member_usage_and_preserves_ci_reservations() {
        use branvil::host::Host as _;

        let root = tempfile::tempdir().unwrap();
        let host = crate::auth::ServerAuth::open(root.path(), 7878).unwrap();
        let hub = &host.member_runs;
        let limits = JobLimits {
            max_jobs: 1,
            ..JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default())
        };
        let mut pending = hub.enqueue(work("hub-job", "hub-job"));
        hub.claim_hub(&machine(), limits, Usage::default());
        assert!(matches!(
            pending.placement.try_recv(),
            Ok(Ok(Placement::Hub { .. }))
        ));
        let usage = host.member_usage(HUB);
        assert_eq!((usage.slots, usage.cpus, usage.memory_mib), (1, 2, 4000));
        drop(pending.registration);
        let usage = host.member_usage(HUB);
        assert_eq!((usage.slots, usage.cpus, usage.memory_mib), (0, 0, 0));

        let mut remote = hub.enqueue(work("remote-job", "remote-job"));
        let report = report(limits);
        let ci = Usage {
            slots: 1,
            cpus: 2,
            memory_mib: 4000,
        };
        assert!(matches!(
            host.member_runs_for_runner("remote", &report, limits, ci, true, true),
            Some(ClaimedWork::Idle { .. })
        ));
        assert!(matches!(
            remote.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));
        assert!(matches!(
            host.member_runs_for_runner("remote", &report, limits, Usage::default(), true, true),
            Some(ClaimedWork::Member { .. })
        ));
        assert!(matches!(
            remote.placement.try_recv(),
            Ok(Ok(Placement::Remote(_)))
        ));
    }

    #[test]
    fn an_idle_checkout_only_takes_priority_when_its_runner_can_fit_the_run() {
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        let run = work("next", "next");
        let mut report = report(limits);
        let hub = Arc::new(Hub::default());
        assert!(matches!(
            hub.remote_claim("remote", &report, limits, Usage::default(), true, true),
            Some(ClaimedWork::Idle { .. })
        ));
        hub.state.lock().unwrap().locations.insert(
            "finished".into(),
            Location {
                runner: "remote".into(),
                slot: "cached".into(),
                repository: run.repository.clone(),
                subject: Some("finished".into()),
                closed: true,
                waiting_since: None,
                running: false,
                lost_checkout: false,
            },
        );
        let mut pending = hub.enqueue(run);
        hub.claim_hub(&machine(), limits, Usage::default());
        assert!(matches!(
            pending.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));

        report.machine.as_mut().unwrap().available_memory_mib = 2000;
        assert!(matches!(
            hub.remote_claim("remote", &report, limits, Usage::default(), true, true),
            Some(ClaimedWork::Idle { .. })
        ));
        hub.claim_hub(&machine(), limits, Usage::default());
        assert!(matches!(
            pending.placement.try_recv(),
            Ok(Ok(Placement::Hub { .. }))
        ));
    }

    #[tokio::test(start_paused = true)]
    async fn a_work_stays_at_its_checkout_until_placement_times_out_then_old_slot_is_removed() {
        let hub = Arc::new(Hub::default());
        let first = hub.enqueue(work("first", "work"));
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        assert!(
            hub.claim("old", None, &machine(), limits, Usage::default(), false)
                .is_none()
        );
        assert!(
            hub.claim(
                "old",
                Some("recipe"),
                &machine(),
                limits,
                Usage::default(),
                false
            )
            .is_some()
        );
        assert!(matches!(
            first.placement.await.unwrap().unwrap(),
            Placement::Remote(_)
        ));
        assert_eq!(hub.keep("old"), ["work"]);
        drop(first.registration);

        let next = hub.enqueue(work("second", "work"));
        tokio::time::advance(RELOCATE_AFTER - Duration::from_secs(1)).await;
        assert!(
            hub.claim(
                "other",
                Some("recipe"),
                &machine(),
                limits,
                Usage::default(),
                false
            )
            .is_none()
        );
        tokio::time::advance(Duration::from_secs(1)).await;
        let ci = Usage {
            slots: 1,
            cpus: 2,
            memory_mib: 4000,
        };
        assert!(
            hub.claim("other", Some("recipe"), &machine(), limits, ci, false)
                .is_none()
        );
        assert!(
            hub.claim(
                "other",
                Some("recipe"),
                &machine(),
                limits,
                Usage::default(),
                false
            )
            .is_some()
        );
        assert!(hub.keep("old").is_empty());
        assert_eq!(hub.keep("other").len(), 1);
        assert_ne!(hub.keep("other")[0], "work");
        assert!(matches!(
            next.placement.await.unwrap().unwrap(),
            Placement::Remote(_)
        ));
    }
}
