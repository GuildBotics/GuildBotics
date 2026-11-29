//! Authority for a runner assignment and all streams opened under it.
use std::sync::Mutex;
use std::time::Duration;
use tokio::time::Instant;
use tokio_util::sync::CancellationToken;

use gb_runner::member_run::{Claim, LEASE_SECS};

pub struct Lease {
    runner: String,
    slot: String,
    snapshot: String,
    claim: Claim,
    state: Mutex<State>,
    changed: tokio::sync::Notify,
    expired: CancellationToken,
    socket: Mutex<Option<tokio::sync::oneshot::Sender<axum::extract::ws::WebSocket>>>,
    connection: tokio::sync::Mutex<tokio::sync::oneshot::Receiver<axum::extract::ws::WebSocket>>,
}

struct State {
    until: Instant,
    connected: bool,
}

impl Lease {
    pub fn new(id: String, runner: String, slot: String, snapshot: String) -> Self {
        let (socket, connection) = tokio::sync::oneshot::channel();
        Self {
            runner,
            slot,
            snapshot,
            claim: Claim {
                id,
                lease: uuid::Uuid::new_v4().simple().to_string(),
                lease_secs: LEASE_SECS,
            },
            state: Mutex::new(State {
                until: Self::deadline(),
                connected: false,
            }),
            changed: tokio::sync::Notify::new(),
            expired: CancellationToken::new(),
            socket: Mutex::new(Some(socket)),
            connection: tokio::sync::Mutex::new(connection),
        }
    }

    fn deadline() -> Instant {
        Instant::now() + Duration::from_secs(LEASE_SECS)
    }

    pub fn runner(&self) -> &str {
        &self.runner
    }

    pub fn slot(&self) -> &str {
        &self.slot
    }

    pub fn snapshot(&self) -> &str {
        &self.snapshot
    }

    pub fn claim(&self) -> Claim {
        self.claim.clone()
    }

    fn current(&self, state: &State) -> bool {
        if Instant::now() >= state.until {
            self.expired.cancel();
        }
        !self.expired.is_cancelled()
    }

    pub fn admitted(&self, runner: &str, lease: &str) -> bool {
        runner == self.runner
            && lease == self.claim.lease
            && self.current(&self.state.lock().unwrap())
    }

    pub fn connect(&self, runner: &str, lease: &str) -> bool {
        let mut state = self.state.lock().unwrap();
        if runner != self.runner
            || lease != self.claim.lease
            || !self.current(&state)
            || state.connected
        {
            return false;
        }
        state.connected = true;
        true
    }

    pub fn renew(&self, runner: &str, lease: &str) -> bool {
        let mut state = self.state.lock().unwrap();
        if runner != self.runner || lease != self.claim.lease || !self.current(&state) {
            return false;
        }
        state.until = Self::deadline();
        self.changed.notify_one();
        true
    }

    pub fn revoke(&self) {
        self.expired.cancel();
    }

    pub fn set_socket(&self, socket: axum::extract::ws::WebSocket) {
        if let Some(send) = self.socket.lock().unwrap().take() {
            let _ = send.send(socket);
        }
    }

    pub async fn socket(&self) -> Option<axum::extract::ws::WebSocket> {
        let mut connection = self.connection.lock().await;
        tokio::select! {
            biased;
            () = self.expired() => None,
            result = &mut *connection => result.ok(),
        }
    }

    pub async fn expired(&self) {
        loop {
            let until = self.state.lock().unwrap().until;
            tokio::select! {
                () = self.expired.cancelled() => return,
                () = self.changed.notified() => {},
                () = tokio::time::sleep_until(until) => {
                    if !self.current(&self.state.lock().unwrap()) {
                        return;
                    }
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test(start_paused = true)]
    async fn only_the_claimant_can_renew_or_connect_before_the_lease_expires() {
        let lease = Lease::new("run".into(), "one".into(), "slot".into(), "recipe".into());
        let claim = lease.claim();
        assert!(!lease.connect("two", &claim.lease));
        assert!(lease.connect("one", &claim.lease));
        assert!(!lease.connect("one", &claim.lease));
        tokio::time::advance(Duration::from_secs(59)).await;
        assert!(!lease.renew("two", &claim.lease));
        assert!(lease.renew("one", &claim.lease));
        tokio::time::advance(Duration::from_secs(59)).await;
        assert!(lease.admitted("one", &claim.lease));
        lease.expired().await;
        assert!(!lease.admitted("one", &claim.lease));
        assert!(!lease.renew("one", &claim.lease));
    }
}
