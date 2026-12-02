//! Placement and assignment lifetimes live in the Hub.
use std::{
    cmp::Reverse,
    collections::{BTreeMap, BTreeSet, VecDeque},
    io,
    path::{Path, PathBuf},
    sync::{Arc, Mutex},
    time::{Duration, SystemTime},
};

use branvil::api::{CiAdmission, MemberRunCapacity};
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
    id: String,
    checkout: Option<Checkout>,
    allocation: Usage,
}

pub struct Checkout {
    pub key: String,
    pub repository: String,
    pub subject: String,
    pub snapshot: Snapshot,
}

impl Work {
    pub fn with_checkout(id: String, checkout: Checkout, allocation: Usage) -> Self {
        Self {
            id,
            checkout: Some(checkout),
            allocation,
        }
    }

    pub fn hub_only(allocation: Usage) -> Self {
        // A helper can share its parent's run ID, but needs its own reservation.
        let id = format!(
            "hub-{}",
            loopback_auth::hex(&loopback_auth::random_bytes::<16>())
        );
        Self {
            id,
            checkout: None,
            allocation,
        }
    }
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

    fn on<'a>(&'a self, runner: &RunnerReport) -> Option<&'a str> {
        let inventory = runner.member_runs.as_ref()?;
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
        inventory.snapshots.contains(name).then_some(name)
    }
}

#[derive(Default)]
pub struct Hub {
    state: Mutex<State>,
    file: Option<PathBuf>,
    pub changed: tokio::sync::Notify,
}

#[derive(Default)]
struct State {
    waiting: VecDeque<Waiter>,
    active: BTreeMap<String, (Arc<Work>, Placement)>,
    locations: BTreeMap<String, Location>,
    runner_seen: BTreeMap<String, Instant>,
    locations_dirty: bool,
}

struct Waiter {
    work: Arc<Work>,
    reply: oneshot::Sender<Admission>,
    queued_at: SystemTime,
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

struct Candidate<'a> {
    name: &'a str,
    report: Option<&'a RunnerReport>,
    machine: &'a Machine,
    limits: JobLimits,
    usage: Usage,
    ci: CiAdmission,
    member_slots: usize,
    planned_memory_mib: u64,
    idle_repositories: BTreeSet<&'a str>,
}

#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
enum Rank {
    Existing,
    Idle,
    Runner,
    Hub,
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

impl Registration {
    pub fn lost_checkout(&self) -> bool {
        let state = self.hub.state.lock().unwrap();
        state
            .active
            .get(&self.id)
            .and_then(|(work, _)| work.checkout.as_ref())
            .and_then(|checkout| state.locations.get(&checkout.key))
            .is_some_and(|location| location.lost_checkout)
    }
}

impl Drop for Registration {
    fn drop(&mut self) {
        let mut state = self.hub.state.lock().unwrap();
        state.waiting.retain(|waiter| waiter.work.id != self.id);
        if let Some((work, place)) = state.active.remove(&self.id) {
            if let Placement::Remote(lease) = place {
                lease.revoke();
            }
            if let Some(checkout) = &work.checkout
                && let Some(location) = state.locations.get_mut(&checkout.key)
            {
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
                    let (capacity, _admission) = capacity
                        .map_err(|error| DispatchFailure::Journal(error.to_string()))?;
                    self.fill_local_capacity(&capacity);
                }
            }
        }
    }

    pub(crate) fn fill_local_capacity(&self, capacity: &MemberRunCapacity) -> bool {
        let machine = capacity.hub_machine.as_ref();
        let hub = capacity.hub_enabled.then(|| {
            (
                HUB,
                machine.map(|machine| Usage::capacity(machine, capacity.limits)),
            )
        });
        let remote = capacity
            .remote
            .iter()
            .map(|runner| (runner.name.as_str(), runner.total));
        let mut state = self.state.lock().unwrap();
        state.reject_unplaceable(hub.into_iter().chain(remote));
        self.assign(&mut state, HUB, machine, capacity).is_some()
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
        if State::compact(&mut state.locations, |runner| runner == HUB) {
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
            let State {
                locations,
                runner_seen,
                ..
            } = &mut *state;
            State::compact(locations, |runner| {
                runner == HUB || runner_seen.contains_key(runner)
            });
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
        state.runner_seen.retain(|runner, _| registered(runner));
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
        capacity: Option<&MemberRunCapacity>,
    ) -> Option<ClaimedWork> {
        let inventory = report.member_runs.as_ref()?;
        let machine = capacity.and_then(|capacity| capacity.hub_machine.as_ref());
        let mut state = self.state.lock().unwrap();
        self.observe(&mut state, name, inventory);
        let claim = capacity.and_then(|capacity| {
            match self.assign(&mut state, name, machine, capacity)? {
                Placement::Remote(lease) => Some(lease.claim()),
                Placement::Hub { .. } => None,
            }
        });
        let keep = state.keep(name);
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
        for Waiter { work, .. } in &state.waiting {
            if let Some(Snapshot::Custom { image, .. }) =
                work.checkout.as_ref().map(|checkout| &checkout.snapshot)
            {
                add(image);
            }
        }
        for (work, _) in state.active.values() {
            if let Some(Snapshot::Custom { image, .. }) =
                work.checkout.as_ref().map(|checkout| &checkout.snapshot)
            {
                add(image);
            }
        }
        images.into_iter().collect()
    }

    fn preparation_build_caches(&self) -> Option<BTreeSet<String>> {
        let data = self.file.as_deref()?.parent()?;
        let read = || Self::build_caches(data, &gb_base::home::identity_root()?);
        read()
            .inspect_err(|error| {
                tracing::warn!("cannot read member build cache owners: {error}");
            })
            .ok()
    }

    fn build_caches(data: &Path, identity: &Path) -> anyhow::Result<BTreeSet<String>> {
        let mut keep = BTreeSet::new();
        for workspace in gb_environment::registered_workspaces(data).map_err(anyhow::Error::msg)? {
            let config = workspace.join(".guildbotics/config");
            let team = match gb_config::team::Team::load(&config, identity) {
                Ok(team) => team,
                Err(error)
                    if error
                        .downcast_ref::<io::Error>()
                        .is_some_and(|source| source.kind() == io::ErrorKind::NotFound)
                        && error
                            .downcast_ref::<gb_config::ConfigFile>()
                            .is_some_and(|file| file.path() == config.join("team/project.yml")) =>
                {
                    continue;
                }
                Err(error) => return Err(error),
            };
            for member in team.members {
                keep.insert(super::wire::build_cache_key(&workspace, &member.person_id)?);
            }
        }
        Ok(keep)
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
                    build_caches: self.preparation_build_caches(),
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
        if let Some(checkout) = &work.checkout
            && let Some(place) = state.locations.get_mut(&checkout.key)
        {
            place.waiting_since = Some(Instant::now());
        }
        state.waiting.push_back(Waiter {
            work: Arc::new(work),
            reply: tx,
            queued_at: SystemTime::now(),
        });
        self.changed.notify_waiters();
        Wait {
            placement,
            registration: Registration {
                hub: self.clone(),
                id,
            },
        }
    }

    fn observe(&self, state: &mut State, name: &str, inventory: &Inventory) {
        let count = state.locations.len();
        let checkouts: BTreeSet<_> = inventory.checkouts.iter().collect();
        state.locations.retain(|_, place| {
            place.runner != name
                || !place.closed
                || place.running
                || checkouts.contains(&place.slot)
        });
        State::compact(&mut state.locations, |runner| runner == name);
        if state.locations.len() != count {
            self.save(state);
        }
        state.runner_seen.insert(name.into(), Instant::now());
        self.changed.notify_waiters();
    }

    pub fn lease(&self, id: &str) -> Option<Arc<Lease>> {
        let state = self.state.lock().unwrap();
        let (_, Placement::Remote(lease)) = state.active.get(id)? else {
            return None;
        };
        Some(lease.clone())
    }

    pub fn waiting(&self) -> bool {
        self.state
            .lock()
            .unwrap()
            .waiting
            .iter()
            .any(|waiter| !waiter.reply.is_closed())
    }

    pub fn usage(&self, runner: &str) -> Usage {
        State::usage(&self.state.lock().unwrap(), runner)
    }

    #[cfg(test)]
    fn claim_hub(&self, machine: &Machine, limits: JobLimits, ci: Usage) {
        let capacity = MemberRunCapacity {
            hub_enabled: true,
            hub_machine: Some(machine.clone()),
            remote: vec![],
            limits,
            ci: CiAdmission {
                usage: ci,
                ..Default::default()
            },
        };
        self.assign(
            &mut self.state.lock().unwrap(),
            HUB,
            Some(machine),
            &capacity,
        );
    }

    fn assign(
        &self,
        state: &mut State,
        runner: &str,
        hub: Option<&Machine>,
        capacity: &MemberRunCapacity,
    ) -> Option<Placement> {
        let (index, snapshot) = state.next_assignment(runner, hub, capacity)?;
        let Waiter { work, reply, .. } = state.waiting.remove(index)?;
        let (place, updated_location) = if let Some(checkout) = &work.checkout {
            let (placement, location, reused) =
                state.place_checkout(&work.id, checkout, runner, snapshot);
            (placement, Some((&checkout.key, location, reused)))
        } else {
            (Placement::Hub { checkout: None }, None)
        };
        reply.send(Ok(place.clone())).ok()?;
        if let Some((key, location, reused)) = updated_location {
            if let Some(reused) = reused {
                state.locations.remove(&reused);
            }
            state.locations.insert(key.clone(), location);
            self.save(state);
        }
        state.active.insert(work.id.clone(), (work, place.clone()));
        self.changed.notify_waiters();
        Some(place)
    }
}

impl Candidate<'_> {
    fn snapshot<'w>(&self, work: &'w Work) -> Option<&'w str> {
        work.checkout.as_ref()?.snapshot.on(self.report?)
    }

    fn rank(&self, work: &Work, state: &State, now: Instant) -> Option<Rank> {
        if (self.report.is_some() && self.snapshot(work).is_none())
            || !work.allocation.fits(self.machine, self.limits)
        {
            return None;
        }
        let Some(checkout) = &work.checkout else {
            return (self.name == HUB).then_some(Rank::Hub);
        };
        if let Some(location) = state.locations.get(&checkout.key) {
            if location.running {
                return None;
            }
            if location.runner == self.name {
                return Some(Rank::Existing);
            }
            if location
                .waiting_since
                .is_some_and(|since| now.duration_since(since) < RELOCATE_AFTER)
            {
                return None;
            }
        }
        Some(
            if self
                .idle_repositories
                .contains(checkout.repository.as_str())
            {
                Rank::Idle
            } else if self.name == HUB {
                Rank::Hub
            } else {
                Rank::Runner
            },
        )
    }

    fn fits(&self, allocation: Usage) -> bool {
        let reserve = self
            .limits
            .memory_reserve_mib(self.machine.total_memory_mib);
        self.planned_memory_mib
            .saturating_add(allocation.memory_mib)
            <= self.machine.available_memory_mib.saturating_sub(reserve)
            && self.usage.plus(allocation).fits(self.machine, self.limits)
            && self.machine.commit.as_ref().is_none_or(|commit| {
                allocation.memory_mib <= commit.available_mib.saturating_sub(self.usage.memory_mib)
            })
    }

    fn remaining(&self) -> usize {
        (self.limits.max_jobs as usize).saturating_sub(self.usage.slots)
    }
}

impl State {
    fn place_checkout(
        &self,
        id: &str,
        checkout: &Checkout,
        runner: &str,
        snapshot: Option<String>,
    ) -> (Placement, Location, Option<String>) {
        let previous = self.locations.get(&checkout.key);
        let lost_checkout = previous.is_some_and(|place| {
            place.runner != HUB
                && place.runner != runner
                && self.runner_seen.get(&place.runner).is_none_or(|seen| {
                    seen.elapsed() >= Duration::from_secs(gb_runner::member_run::LEASE_SECS)
                })
        });
        let reusable = self
            .locations
            .iter()
            .find(|(_, place)| {
                place.closed
                    && !place.running
                    && place.runner == runner
                    && place.repository == checkout.repository
            })
            .map(|(key, place)| (key.clone(), place.slot.clone()));
        let (slot, reused) = match (previous, reusable) {
            (Some(place), _) if place.runner == runner => (place.slot.clone(), None),
            (_, Some((key, slot))) if runner != HUB => (slot, Some(key)),
            (Some(_), _) => {
                use sha2::{Digest, Sha256};
                let slot = loopback_auth::hex(&Sha256::digest(id.as_bytes()));
                (slot, None)
            }
            _ => (checkout.key.clone(), None),
        };
        let place = if runner == HUB {
            Placement::Hub {
                checkout: (slot != checkout.key).then(|| slot.clone()),
            }
        } else {
            Placement::Remote(Arc::new(Lease::new(
                id.to_owned(),
                runner.into(),
                slot.clone(),
                snapshot.expect("remote snapshot was matched"),
            )))
        };
        let location = Location {
            runner: runner.into(),
            slot,
            repository: checkout.repository.clone(),
            subject: Some(checkout.subject.clone()),
            closed: false,
            waiting_since: None,
            running: true,
            lost_checkout,
        };
        (place, location, reused)
    }

    fn idle_repositories(&self, runner: &str, inventory: Option<&Inventory>) -> BTreeSet<&str> {
        self.locations
            .values()
            .filter(|place| {
                place.runner == runner
                    && place.closed
                    && !place.running
                    && inventory.is_none_or(|inventory| inventory.checkouts.contains(&place.slot))
            })
            .map(|place| place.repository.as_str())
            .collect()
    }

    fn next_assignment(
        &self,
        requesting: &str,
        hub: Option<&Machine>,
        capacity: &MemberRunCapacity,
    ) -> Option<(usize, Option<String>)> {
        let remote = capacity.remote.iter().filter_map(|runner| {
            let ready = runner.ready.as_ref()?;
            let machine = ready.report.machine.as_ref()?;
            let members = self.usage(&runner.name);
            let mut usage = ready.ci.usage.plus(members);
            usage.slots = usage.slots.max(ready.report.running_jobs);
            Some(Candidate {
                name: &runner.name,
                report: Some(&ready.report),
                machine,
                usage,
                limits: ready.limits,
                ci: ready.ci,
                member_slots: members.slots,
                planned_memory_mib: 0,
                idle_repositories: self
                    .idle_repositories(&runner.name, ready.report.member_runs.as_ref()),
            })
        });
        let hub_members = self.usage(HUB);
        let mut candidates = hub
            .into_iter()
            .map(|machine| Candidate {
                name: HUB,
                report: None,
                machine,
                limits: capacity.limits,
                usage: capacity.ci.usage.plus(hub_members),
                ci: capacity.ci,
                member_slots: hub_members.slots,
                planned_memory_mib: 0,
                idle_repositories: self.idle_repositories(HUB, None),
            })
            .chain(remote)
            .collect::<Vec<_>>();
        if !candidates
            .iter()
            .any(|candidate| candidate.name == requesting)
        {
            return None;
        }

        let now = Instant::now();
        let mut waiting = self
            .waiting
            .iter()
            .enumerate()
            .filter_map(
                |(
                    index,
                    Waiter {
                        work,
                        reply,
                        queued_at,
                    },
                )| {
                    if reply.is_closed() {
                        return None;
                    }
                    let rank = candidates
                        .iter()
                        .filter_map(|candidate| {
                            let rank = candidate.rank(work, self, now)?;
                            (candidate.name == HUB || candidate.fits(work.allocation))
                                .then_some(rank)
                        })
                        .min()?;
                    Some((rank, index, work, *queued_at))
                },
            )
            .collect::<Vec<_>>();
        waiting.sort_unstable_by_key(|&(rank, index, _, _)| (rank, index));

        // Account for earlier waiters without granting a remote lease before
        // its runner polls. The Hub can take overflow in the same pass.
        let mut hub_blocked = false;
        for (_, index, work, queued_at) in waiting {
            let mut hub_eligible = false;
            let selected = candidates
                .iter_mut()
                .filter_map(|candidate| {
                    let rank = candidate.rank(work, self, now)?;
                    let is_hub = candidate.name == HUB;
                    hub_eligible |= is_hub;
                    if (is_hub && hub_blocked)
                        || !candidate.fits(work.allocation)
                        || !candidate.ci.allows_member(
                            candidate.limits.max_jobs,
                            candidate.member_slots,
                            queued_at,
                        )
                    {
                        return None;
                    }
                    let score = (
                        rank,
                        is_hub,
                        Reverse(candidate.remaining()),
                        candidate.name != requesting,
                    );
                    Some((score, candidate))
                })
                .min_by_key(|(score, _)| *score);
            let Some(((rank, _, _, _), candidate)) = selected else {
                // Preserve the Hub's head-of-queue resource reservation.
                hub_blocked |= hub_eligible;
                continue;
            };
            if candidate.name == requesting {
                return Some((index, candidate.snapshot(work).map(str::to_owned)));
            }
            candidate.usage = candidate.usage.plus(work.allocation);
            candidate.member_slots += work.allocation.slots;
            candidate.planned_memory_mib += work.allocation.memory_mib;
            if let Some(checkout) = &work.checkout
                && (rank == Rank::Idle
                    || (rank == Rank::Existing && self.locations[&checkout.key].closed))
            {
                candidate
                    .idle_repositories
                    .remove(checkout.repository.as_str());
            }
        }
        None
    }

    fn reject_unplaceable<'a>(&mut self, places: impl Iterator<Item = (&'a str, Option<Usage>)>) {
        let places = places.collect::<Vec<_>>();
        self.waiting = std::mem::take(&mut self.waiting)
            .into_iter()
            .filter_map(|waiter| {
                let work = &waiter.work;
                if waiter.reply.is_closed() {
                    return None;
                }
                let eligible = || {
                    places
                        .iter()
                        .filter(|(name, _)| *name == HUB || work.checkout.is_some())
                };
                if eligible()
                    .any(|(_, total)| total.is_none_or(|total| work.allocation.within(total)))
                {
                    return Some(waiter);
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
                let _ = waiter.reply.send(Err(failure));
                None
            })
            .collect();
    }

    fn compact(locations: &mut BTreeMap<String, Location>, collect: impl Fn(&str) -> bool) -> bool {
        let count = locations.len();
        let mut repositories = BTreeSet::new();
        locations.retain(|_, place| {
            !collect(&place.runner)
                || !place.closed
                || place.running
                || repositories.insert((place.runner.clone(), place.repository.clone()))
        });
        locations.len() != count
    }

    fn keep(&self, name: &str) -> Vec<String> {
        self.locations
            .values()
            .filter(|place| place.runner == name)
            .map(|place| place.slot.clone())
            .collect()
    }

    fn usage(&self, runner: &str) -> Usage {
        self.active
            .values()
            .filter_map(|(work, place)| (place.runner() == runner).then_some(work.allocation))
            .fold(Usage::default(), Usage::plus)
    }
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;

    const ALLOCATION: Usage = Usage {
        slots: 1,
        cpus: 2,
        memory_mib: 4000,
    };

    fn work(id: &str, key: &str) -> Work {
        Work::with_checkout(
            id.into(),
            Checkout {
                key: key.into(),
                repository: "example".into(),
                subject: key.into(),
                snapshot: Snapshot::Default("recipe".into()),
            },
            ALLOCATION,
        )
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

    pub(crate) fn capacity(
        limits: JobLimits,
        hub_enabled: bool,
        remote: &[(&str, &RunnerReport, Usage)],
    ) -> MemberRunCapacity {
        use branvil::api::{RemoteMemberCapacity, RemoteMemberReady};
        let remote = remote
            .iter()
            .map(|(name, report, ci)| RemoteMemberCapacity {
                name: (*name).into(),
                total: report
                    .machine
                    .as_ref()
                    .map(|machine| Usage::capacity(machine, limits)),
                ready: Some(RemoteMemberReady {
                    report: (*report).clone(),
                    limits,
                    ci: CiAdmission {
                        usage: *ci,
                        ..Default::default()
                    },
                }),
            })
            .collect();
        MemberRunCapacity {
            hub_enabled,
            hub_machine: hub_enabled.then(machine),
            remote,
            limits,
            ci: CiAdmission::default(),
        }
    }

    impl Hub {
        fn keep(&self, name: &str) -> Vec<String> {
            self.state.lock().unwrap().keep(name)
        }

        fn claim(
            &self,
            runner: &str,
            snapshot: Option<&str>,
            machine: &Machine,
            limits: JobLimits,
            ci: Usage,
        ) -> Option<gb_runner::member_run::Claim> {
            let mut report = report(limits);
            report.machine = Some(machine.clone());
            report.member_runs.as_mut().unwrap().snapshots =
                snapshot.into_iter().map(str::to_owned).collect();
            match self.remote_claim(
                runner,
                &report,
                Some(&capacity(limits, false, &[(runner, &report, ci)])),
            )? {
                ClaimedWork::Member { claim, .. } => Some(claim),
                ClaimedWork::Idle { .. } => None,
            }
        }

        fn hub_with(&self, capacity: &MemberRunCapacity) {
            self.assign(
                &mut self.state.lock().unwrap(),
                HUB,
                Some(&machine()),
                capacity,
            );
        }
    }

    #[test]
    fn local_placement_and_remote_claim_use_the_same_slot_priority() {
        let ci_queued = SystemTime::UNIX_EPOCH + Duration::from_secs(10);
        let older = ci_queued - Duration::from_secs(1);
        let newer = ci_queued + Duration::from_secs(1);
        // Both kinds running requires a third slot to test which gets it.
        for runner in [HUB, "runner"] {
            for (slots, ci_running, members_running, ci_waiting, age, fits, expected) in [
                (2, 1, 0, true, newer, true, &[true][..]),
                (2, 0, 1, true, older, true, &[false]),
                (2, 0, 0, true, older, true, &[true, false]),
                (2, 0, 0, true, newer, true, &[false]),
                (3, 1, 1, true, older, true, &[true]),
                (3, 1, 1, true, newer, true, &[false]),
                (2, 0, 0, false, newer, true, &[true, true]),
                (2, 0, 1, false, newer, true, &[true]),
                (2, 1, 0, true, older, false, &[false]),
                (1, 0, 0, true, older, true, &[false]),
            ] {
                let limits = JobLimits {
                    max_jobs: slots,
                    ..JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default())
                };
                let hub = Arc::new(Hub::default());
                let mut report = report(limits);
                let claim = |hub: &Hub, capacity: &MemberRunCapacity, report: &RunnerReport| {
                    if runner == HUB {
                        hub.fill_local_capacity(capacity)
                    } else {
                        matches!(
                            hub.remote_claim(runner, report, Some(capacity)),
                            Some(ClaimedWork::Member { .. })
                        )
                    }
                };
                let snapshot = |report: &RunnerReport, ci: CiAdmission| {
                    if runner == HUB {
                        let mut capacity = capacity(limits, true, &[]);
                        capacity.hub_machine = report.machine.clone();
                        capacity.ci = ci;
                        capacity
                    } else {
                        let mut capacity = capacity(limits, false, &[(runner, report, ci.usage)]);
                        capacity.remote[0].ready.as_mut().unwrap().ci = ci;
                        capacity
                    }
                };
                let _active = (0..members_running)
                    .map(|n| {
                        let mut run =
                            hub.enqueue(work(&format!("active-{n}"), &format!("active-{n}")));
                        assert!(claim(
                            &hub,
                            &snapshot(&report, CiAdmission::default()),
                            &report
                        ));
                        assert_eq!(run.placement.try_recv().unwrap().unwrap().runner(), runner);
                        run
                    })
                    .collect::<Vec<_>>();

                let mut waits = [
                    hub.enqueue(work("first", "first")),
                    hub.enqueue(work("second", "second")),
                ];
                for waiter in &mut hub.state.lock().unwrap().waiting {
                    waiter.queued_at = age;
                }
                if !fits {
                    report.machine.as_mut().unwrap().available_memory_mib = 1;
                }
                let capacity = snapshot(
                    &report,
                    CiAdmission {
                        usage: Usage {
                            slots: ci_running,
                            ..Usage::default()
                        },
                        queued_at: ci_waiting.then_some(ci_queued),
                    },
                );
                for (wait, &granted) in waits.iter_mut().zip(expected) {
                    assert_eq!(
                        claim(&hub, &capacity, &report),
                        granted,
                        "{runner}, slots {slots}, running CI {ci_running}, running members {members_running}, expected {expected:?}",
                    );
                    assert_eq!(
                        wait.placement
                            .try_recv()
                            .ok()
                            .map(|p| p.unwrap().runner().to_owned()),
                        granted.then(|| runner.to_owned())
                    );
                }
            }
        }
    }

    #[test]
    fn hub_takes_only_overflow_and_hub_only_work_when_it_polls_first() {
        let hub = Arc::new(Hub::default());
        let defaults = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        let remote_limits = JobLimits {
            max_jobs: 1,
            ..defaults
        };
        let report = report(remote_limits);
        let mut candidates = capacity(
            remote_limits,
            true,
            &[("runner", &report, Usage::default())],
        );
        candidates.limits.max_jobs = 2;

        let mut first = hub.enqueue(work("first", "first"));
        let mut overflow = hub.enqueue(work("overflow", "overflow"));
        let mut manual = hub.enqueue(Work::hub_only(ALLOCATION));

        hub.hub_with(&candidates);
        assert!(first.placement.try_recv().is_err());
        assert_eq!(
            overflow.placement.try_recv().unwrap().unwrap().runner(),
            HUB
        );
        hub.hub_with(&candidates);
        assert_eq!(manual.placement.try_recv().unwrap().unwrap().runner(), HUB);
        hub.remote_claim("runner", &report, Some(&candidates))
            .unwrap();
        assert_eq!(
            first.placement.try_recv().unwrap().unwrap().runner(),
            "runner"
        );
    }

    #[tokio::test(start_paused = true)]
    async fn hub_only_work_does_not_wait_for_or_change_a_checkout() {
        let limits = JobLimits {
            max_jobs: 2,
            ..JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default())
        };
        for runner in ["runner", HUB] {
            for running in [false, true] {
                let hub = Arc::new(Hub::default());
                let mut original = Some(hub.enqueue(work("original", "work")));
                if runner == HUB {
                    hub.claim_hub(&machine(), limits, Usage::default());
                } else {
                    hub.claim(runner, Some("recipe"), &machine(), limits, Usage::default())
                        .unwrap();
                }
                if !running {
                    drop(original.take());
                }

                {
                    let mut state = hub.state.lock().unwrap();
                    let location = state.locations.get_mut("work").unwrap();
                    location.slot = "reused-slot".into();
                    location.lost_checkout = true;
                }
                let check_location = || {
                    let state = hub.state.lock().unwrap();
                    let location = &state.locations["work"];
                    assert_eq!(state.locations.len(), 1);
                    assert_eq!(location.runner, runner);
                    assert_eq!(location.slot, "reused-slot");
                    assert_eq!(location.running, running);
                    assert_eq!(location.waiting_since, None);
                    assert!(location.lost_checkout);
                };
                let hub_slots = hub.usage(HUB).slots;
                let mut diagnostic = hub.enqueue(Work::hub_only(ALLOCATION));

                hub.claim_hub(&machine(), limits, Usage::default());
                assert!(
                    matches!(
                        diagnostic.placement.try_recv(),
                        Ok(Ok(Placement::Hub { checkout: None }))
                    ),
                    "Hub-only work must start beside the checkout on {runner} (running={running})"
                );
                assert!(!diagnostic.registration.lost_checkout());
                assert_eq!(hub.usage(HUB).slots, hub_slots + 1);
                check_location();

                drop(diagnostic.registration);
                assert_eq!(hub.usage(HUB).slots, hub_slots);
                assert_eq!(hub.lease("original").is_some(), runner != HUB && running);
                check_location();
            }
        }
    }

    #[test]
    fn an_idle_checkout_outranks_a_cold_runner_and_the_runner_wins_an_idle_tie() {
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        for (hub_idle, remote_idle, expected) in [
            (false, false, "runner"),
            (false, true, "runner"),
            (true, false, HUB),
            (true, true, "runner"),
        ] {
            let hub = Arc::new(Hub::default());
            let mut report = report(limits);
            if hub_idle {
                let run = hub.enqueue(work("hub-old", "hub-old"));
                hub.claim_hub(&machine(), limits, Usage::default());
                drop(run);
                hub.close_subject("hub-old");
            }
            if remote_idle {
                let old = hub.enqueue(work("runner-old", "runner-old"));
                hub.claim(
                    "runner",
                    Some("recipe"),
                    &machine(),
                    limits,
                    Usage::default(),
                )
                .unwrap();
                drop(old);
                hub.close_subject("runner-old");
                report
                    .member_runs
                    .as_mut()
                    .unwrap()
                    .checkouts
                    .push("runner-old".into());
            }
            let candidates = capacity(limits, true, &[("runner", &report, Usage::default())]);
            let mut next = hub.enqueue(work("next", "next"));
            let claim = |place| {
                hub.assign(
                    &mut hub.state.lock().unwrap(),
                    place,
                    Some(&machine()),
                    &candidates,
                )
            };
            assert!(claim(if expected == HUB { "runner" } else { HUB }).is_none());
            let assigned = claim(expected).unwrap();
            assert_eq!(
                next.placement.try_recv().unwrap().unwrap().runner(),
                expected
            );
            if remote_idle {
                let Placement::Remote(lease) = assigned else {
                    panic!("expected runner")
                };
                assert_eq!(lease.slot(), "runner-old");
            }
        }
    }

    #[test]
    fn remote_ties_prefer_the_most_free_slots_then_the_first_poll() {
        let base = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        let limits = JobLimits {
            max_jobs: 2,
            ..base
        };
        let ci = Usage {
            slots: 1,
            ..Usage::default()
        };
        for (left, right, winner) in [
            (ci, Usage::default(), "second"),
            (Usage::default(), Usage::default(), "first"),
        ] {
            let hub = Arc::new(Hub::default());
            let report = report(limits);
            let candidates = capacity(
                limits,
                false,
                &[("second", &report, right), ("first", &report, left)],
            );
            let mut run = hub.enqueue(work("job", "job"));
            let claim = |runner| {
                hub.remote_claim(runner, &report, Some(&candidates))
                    .unwrap()
            };
            let first = claim("first");
            if winner == "second" {
                assert!(matches!(first, ClaimedWork::Idle { .. }));
                assert!(matches!(claim("second"), ClaimedWork::Member { .. }));
            } else {
                assert!(matches!(first, ClaimedWork::Member { .. }));
            }
            assert_eq!(run.placement.try_recv().unwrap().unwrap().runner(), winner);
        }
    }

    #[tokio::test(start_paused = true)]
    async fn disconnected_and_restarted_runners_reuse_a_reported_closed_checkout() {
        let root = tempfile::tempdir().unwrap();
        let file = root.path().join("placements.json");
        let hub = Arc::new(Hub::open(file.clone()).unwrap());
        let limits = JobLimits::from(&gb_runner::ci::config::ExecutorConfig::default());
        let mut report = report(limits);
        {
            let mut locations = hub.state.lock().unwrap();
            for (key, repository) in [
                ("missing", "example"),
                ("one", "example"),
                ("two", "example"),
                ("other", "other"),
            ] {
                locations.locations.insert(
                    key.into(),
                    Location {
                        runner: "runner".into(),
                        slot: key.into(),
                        repository: repository.into(),
                        subject: Some(key.into()),
                        closed: true,
                        waiting_since: None,
                        running: false,
                        lost_checkout: false,
                    },
                );
            }
            locations
                .runner_seen
                .insert("runner".into(), Instant::now());
            hub.save(&mut locations);
        }

        tokio::time::advance(Duration::from_secs(gb_runner::member_run::LEASE_SECS + 1)).await;
        report.member_runs.as_mut().unwrap().checkouts =
            ["one", "two", "other"].map(str::to_owned).into();
        let observe = |hub: &Hub| {
            let Some(ClaimedWork::Idle { keep }) = hub.remote_claim("runner", &report, None) else {
                panic!("expected an idle report");
            };
            assert_eq!(keep, ["one", "other"]);
        };
        observe(&hub);
        drop(hub);

        let hub = Arc::new(Hub::open(file).unwrap());
        observe(&hub);
        let mut next = hub.enqueue(work("next", "next"));
        let candidates = capacity(limits, false, &[("runner", &report, Usage::default())]);
        hub.remote_claim("runner", &report, Some(&candidates))
            .unwrap();
        let Ok(Ok(Placement::Remote(lease))) = next.placement.try_recv() else {
            panic!("the runner must reuse a checkout");
        };
        assert_eq!(lease.slot(), "one");
    }

    #[test]
    fn build_cache_owners_follow_workspace_registration_and_member_participation() {
        use crate::runner_member::wire::build_cache_key;

        let temp = tempfile::tempdir().unwrap();
        let root = temp.path();
        let identity = root.join("identity");
        let first = root.join("first");
        let second = root.join("second");
        let without_team = root.join("without-team");
        std::fs::create_dir(&without_team).unwrap();
        let registry = root.join("workspaces.json");
        let register = |paths: &[&Path]| {
            std::fs::write(&registry, serde_json::to_vec(paths).unwrap()).unwrap();
        };
        let write = |path: &Path, content: &str| {
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            std::fs::write(path, content).unwrap();
        };
        for (workspace, id) in [(&first, "alice"), (&first, "bob"), (&second, "alice")] {
            let team = workspace.join(".guildbotics/config/team");
            write(&team.join("project.yml"), "name: example");
            write(
                &team.join(format!("members/{id}/member.yml")),
                "is_active: true",
            );
            let member = identity.join(format!(
                ".guildbotics/config/team/members/{id}/identity.yml"
            ));
            write(&member, &format!("person_id: {id}\nname: Test member"));
        }

        register(&[&first, &without_team, &second]);
        let first_alice = build_cache_key(&first, "alice").unwrap();
        let first_bob = build_cache_key(&first, "bob").unwrap();
        let second_alice = build_cache_key(&second, "alice").unwrap();
        let keep = || Hub::build_caches(root, &identity).unwrap();
        assert_eq!(keep().len(), 3);
        assert_eq!(
            keep(),
            BTreeSet::from([first_alice.clone(), first_bob, second_alice])
        );

        std::fs::remove_file(first.join(".guildbotics/config/team/members/bob/member.yml"))
            .unwrap();
        register(&[&first]);
        assert_eq!(keep(), BTreeSet::from([first_alice]));
    }

    #[test]
    fn build_cache_owners_reject_broken_project_configuration() {
        let temp = tempfile::tempdir().unwrap();
        let root = temp.path();
        let workspace = root.join("workspace");
        let project = workspace.join(".guildbotics/config/team/project.yml");
        std::fs::write(
            root.join("workspaces.json"),
            serde_json::to_vec(&[workspace]).unwrap(),
        )
        .unwrap();

        std::fs::create_dir_all(&project).unwrap();
        let error = Hub::build_caches(root, &root.join("identity")).unwrap_err();
        assert_ne!(
            error.downcast_ref::<io::Error>().unwrap().kind(),
            io::ErrorKind::NotFound
        );

        std::fs::remove_dir(&project).unwrap();
        std::fs::write(&project, "[").unwrap();
        let error = Hub::build_caches(root, &root.join("identity")).unwrap_err();
        let file = error.downcast_ref::<gb_config::ConfigFile>().unwrap();
        assert_eq!(file.path(), project);
        assert_eq!(file.reason(), "configuration is not a YAML mapping");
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
        custom.checkout.as_mut().unwrap().snapshot = Snapshot::custom(image.clone(), &recipe);
        let mut waiting = hub.enqueue(custom);
        assert_eq!(hub.preparation_images(Path::new(".")).len(), 2);
        let mut report = report(limits);
        report.architecture = "amd64".into();
        let claim = |report: &RunnerReport| {
            hub.remote_claim(
                "remote",
                report,
                Some(&capacity(
                    limits,
                    false,
                    &[("remote", report, Usage::default())],
                )),
            )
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
        let manual = Work::hub_only(ALLOCATION);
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
        first.checkout.as_mut().unwrap().repository = "no-idle-checkout".into();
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
            hub.claim(runner, Some("recipe"), &machine(), limits, Usage::default())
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
            .claim("new", Some("recipe"), &machine(), limits, Usage::default())
            .unwrap();
        let slot = hub.lease(&claim.id).unwrap().slot().to_owned();
        let active = checkout("new", &slot);
        hub.close_subject("offline");
        hub.close_subject("ending");
        hub.observe(
            &mut hub.state.lock().unwrap(),
            "ending",
            &Inventory {
                snapshots: BTreeSet::from(["recipe".into()]),
                checkouts: vec!["ending".into()],
                preparation: None,
            },
        );
        let workspaces = [root.path().to_owned()];
        hub.forget_runner("DELETED", &workspaces);
        assert!(!deleted.exists());
        assert!(hub.keep("deleted").is_empty());
        hub.collect(
            |name| ["offline", "moving", "ending", "new"].contains(&name),
            std::iter::once(root.path()),
        );
        for path in [deleted, moved, orphan] {
            assert!(!path.exists(), "{}", path.display());
        }
        assert!(offline.exists());
        assert!(ended.exists());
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
            host.member_runs_for_runner(
                "remote",
                &report,
                Some(&capacity(limits, false, &[("remote", &report, ci)]))
            ),
            Some(ClaimedWork::Idle { .. })
        ));
        assert!(matches!(
            remote.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));
        assert!(matches!(
            host.member_runs_for_runner(
                "remote",
                &report,
                Some(&capacity(
                    limits,
                    false,
                    &[("remote", &report, Usage::default())]
                ))
            ),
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
        let hub = Arc::new(Hub::default());
        let mut report = report(limits);
        report
            .member_runs
            .as_mut()
            .unwrap()
            .checkouts
            .push("cached".into());
        let finished = hub.enqueue(work("finished", "cached"));
        hub.remote_claim(
            "remote",
            &report,
            Some(&capacity(
                limits,
                false,
                &[("remote", &report, Usage::default())],
            )),
        );
        drop(finished);
        hub.close_subject("cached");

        let mut pending = hub.enqueue(work("next", "next"));
        let candidates =
            |report: &RunnerReport| capacity(limits, true, &[("remote", report, Usage::default())]);
        hub.hub_with(&candidates(&report));
        assert!(matches!(
            pending.placement.try_recv(),
            Err(oneshot::error::TryRecvError::Empty)
        ));

        report.machine.as_mut().unwrap().available_memory_mib = 2000;
        hub.hub_with(&candidates(&report));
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
            hub.claim("old", None, &machine(), limits, Usage::default())
                .is_none()
        );
        assert!(
            hub.claim("old", Some("recipe"), &machine(), limits, Usage::default())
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
                Usage::default()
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
            hub.claim("other", Some("recipe"), &machine(), limits, ci)
                .is_none()
        );
        assert!(
            hub.claim(
                "other",
                Some("recipe"),
                &machine(),
                limits,
                Usage::default()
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
