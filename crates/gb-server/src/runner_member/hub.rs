//! Placement and assignment lifetimes live in the Hub.
use std::{
    collections::{BTreeMap, BTreeSet, VecDeque},
    path::PathBuf,
    sync::{Arc, Mutex},
    time::Duration,
};

use gb_runner::{
    ci::{
        api::{LEASE_HEADER, Machine, RunnerReport, Usage},
        config::JobLimits,
    },
    member_run::{Claim, ClaimedWork, Inventory, Preparation},
};
use tokio::{sync::oneshot, time::Instant};

use super::lease::Lease;

const RELOCATE_AFTER: Duration = Duration::from_secs(600);
pub(crate) const HUB: &str = "hub-runner";

pub struct Work {
    pub id: String,
    pub key: String,
    pub repository: String,
    pub subject: Option<String>,
    pub snapshot: Option<String>,
    pub allocation: Usage,
}

#[derive(Default)]
pub struct Hub {
    state: Mutex<State>,
    file: Option<PathBuf>,
    pub changed: tokio::sync::Notify,
}

#[derive(Default)]
struct State {
    waiting: VecDeque<(Arc<Work>, oneshot::Sender<Placement>)>,
    active: BTreeMap<String, (Arc<Work>, Placement)>,
    locations: BTreeMap<String, Location>,
    runners: BTreeMap<String, Runner>,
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
    snapshot: Option<String>,
    checkouts: BTreeSet<String>,
    seen: Instant,
    capacity: Option<RunnerCapacity>,
}

struct RunnerCapacity {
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

pub struct Wait {
    pub placement: oneshot::Receiver<Placement>,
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
    ) -> Result<(Placement, Registration), crate::dispatcher::DispatchFailure> {
        use crate::dispatcher::DispatchFailure;
        let remotely_eligible = work.snapshot.is_some();
        let capacity = branvil
            .member_run_capacity()
            .await
            .map_err(|_| DispatchFailure::Journal)?;
        if !(capacity.hub_enabled || capacity.remote_enabled && remotely_eligible) {
            return Err(DispatchFailure::RunnersDisabled);
        }
        let Wait {
            mut placement,
            registration,
        } = self.enqueue(work);
        self.fill_local_capacity(&capacity);
        drop(capacity);
        let mut tick = tokio::time::interval(Duration::from_secs(2));
        loop {
            tokio::select! {
                biased;
                () = cancelled.cancelled() => return Err(DispatchFailure::Cancelled),
                result = &mut placement => {
                    return Ok((result.map_err(|_| DispatchFailure::Interrupted)?, registration));
                }
                _ = async {
                    tokio::select! {
                        _ = tick.tick() => {},
                        () = self.changed.notified() => {},
                    }
                } => {
                    let capacity = branvil.member_run_capacity().await.map_err(|_| DispatchFailure::Journal)?;
                    if !(capacity.hub_enabled || capacity.remote_enabled && remotely_eligible) {
                        return Err(DispatchFailure::RunnersDisabled);
                    }
                    self.fill_local_capacity(&capacity);
                }
            }
        }
    }

    fn fill_local_capacity(&self, capacity: &branvil::api::MemberRunCapacity) {
        if capacity.hub_enabled
            && let Some(machine) = gb_runner::runner::sample_machine()
        {
            self.claim_hub(&machine, capacity.limits, capacity.ci);
        }
    }

    pub fn open(file: PathBuf) -> anyhow::Result<Self> {
        let locations = gb_base::files::read_if_present(&file)?
            .map(|bytes| serde_json::from_slice(&bytes))
            .transpose()?
            .unwrap_or_default();
        Ok(Self {
            state: Mutex::new(State {
                locations,
                ..Default::default()
            }),
            file: Some(file),
            changed: Default::default(),
        })
    }

    pub fn subjects(&self, runner: &str) -> Vec<String> {
        self.state
            .lock()
            .unwrap()
            .locations
            .values()
            .filter(|place| {
                (place.runner == runner || place.runner == HUB) && !place.running && !place.closed
            })
            .filter_map(|place| place.subject.clone())
            .collect()
    }

    pub fn close_subject(&self, subject: &str) {
        let mut state = self.state.lock().unwrap();
        for place in state.locations.values_mut() {
            if !place.running && place.subject.as_deref() == Some(subject) {
                place.closed = true;
            }
        }
        self.save(&state);
    }

    fn save(&self, state: &State) {
        if let Some(file) = &self.file {
            let result = serde_json::to_vec(&state.locations)
                .map_err(std::io::Error::other)
                .and_then(|bytes| gb_base::files::atomic_write(file, &bytes));
            if let Err(error) = result {
                tracing::warn!("cannot save member runner placement: {error}");
            }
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
            .filter(|_| enabled && can_start && inventory.snapshot.is_some());
        self.observe(
            name,
            inventory,
            machine.map(|machine| RunnerCapacity {
                machine: machine.clone(),
                limits,
                ci,
            }),
        );
        let claim = machine.and_then(|machine| {
            self.claim(
                name,
                inventory.snapshot.as_deref(),
                machine,
                limits,
                ci,
                false,
            )
        });
        let keep = self.keep(name);
        Some(match claim {
            Some(claim) => ClaimedWork::Member { claim, keep },
            None => ClaimedWork::Idle { keep },
        })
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
                let snapshot = enabled
                    .then(|| {
                        gb_environment::recipe::Recipe::load(
                            &gb_base::home::python_package().join("templates"),
                        )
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
        let previous = state.runners.insert(
            name.into(),
            Runner {
                snapshot: inventory.snapshot.clone(),
                checkouts: inventory.checkouts.iter().cloned().collect(),
                seen: Instant::now(),
                capacity,
            },
        );
        if previous.is_none_or(|previous| {
            previous.seen.elapsed() >= Duration::from_secs(gb_runner::member_run::LEASE_SECS)
        }) {
            state
                .locations
                .retain(|_, place| place.runner != name || !place.closed);
            self.save(&state);
        }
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

    pub fn claim(
        &self,
        runner: &str,
        snapshot: Option<&str>,
        machine: &Machine,
        limits: JobLimits,
        ci: Usage,
        hub_available: bool,
    ) -> Option<Claim> {
        match self.assign(runner, snapshot, machine, limits, ci, hub_available)? {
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
        snapshot: Option<&str>,
        machine: &Machine,
        limits: JobLimits,
        ci: Usage,
        hub_available: bool,
    ) -> Option<Placement> {
        let now = Instant::now();
        let mut state = self.state.lock().unwrap();
        let usage = ci.plus(state.usage(runner));
        if usage.slots >= limits.max_jobs as usize {
            return None;
        }
        let mut best = None;
        for (index, (work, tx)) in state.waiting.iter().enumerate() {
            if tx.is_closed()
                || (runner != HUB && (snapshot.is_none() || work.snapshot.as_deref() != snapshot))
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
                        r.snapshot == work.snapshot
                            && r.checkouts.contains(&place.slot)
                            && now.duration_since(r.seen)
                                < Duration::from_secs(gb_runner::member_run::LEASE_SECS)
                            && r.capacity.as_ref().is_some_and(|capacity| {
                                fits(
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
            if best.is_none_or(|(_, best_rank)| rank < best_rank) {
                best = Some((index, rank));
            }
        }
        let (index, _) = best?;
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
            )))
        };
        reply.send(place.clone()).ok()?;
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
            self.save(&state);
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
            snapshot: Some("recipe".into()),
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
                snapshot: Some("recipe".into()),
                checkouts: vec!["cached".into()],
                preparation: None,
            }),
        }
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
            Ok(Placement::Hub { .. })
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
            Ok(Placement::Remote(_))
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
            Ok(Placement::Hub { .. })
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
            first.placement.await.unwrap(),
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
            next.placement.await.unwrap(),
            Placement::Remote(_)
        ));
    }
}
