use std::sync::{Arc, Mutex};

use axum::http::StatusCode;
use gb_environment::RunCancellation;
use tokio_util::sync::CancellationToken;

/// The Hub's single writable manual slot. The run holds it through settlement.
#[derive(Clone, Default)]
pub(crate) struct Slot(Arc<Mutex<Option<Running>>>);

struct Running {
    trace: String,
    id: String,
    receipt: Option<String>,
    consent: Option<String>,
    cancellation: Arc<RunCancellation>,
    released: CancellationToken,
}

pub(super) struct Place {
    slot: Slot,
    pub(super) cancellation: Arc<RunCancellation>,
}

impl Slot {
    pub(super) fn take(
        &self,
        receipt: Option<String>,
        consent: Option<String>,
    ) -> Result<Place, (String, String)> {
        let mut held = self.0.lock().unwrap();
        if let Some(running) = held.as_ref() {
            return Err((running.trace.clone(), running.id.clone()));
        }
        let cancellation = Arc::new(RunCancellation::default());
        *held = Some(Running {
            receipt,
            consent,
            cancellation: cancellation.clone(),
            trace: String::new(),
            id: String::new(),
            released: CancellationToken::new(),
        });
        Ok(Place {
            slot: self.clone(),
            cancellation,
        })
    }

    pub(super) async fn cancel(
        &self,
        id: &str,
        consent: Option<&str>,
    ) -> Result<Option<String>, (StatusCode, &'static str)> {
        let (released, receipt) = {
            let held = self.0.lock().unwrap();
            let run = held
                .as_ref()
                .filter(|run| {
                    !run.id.is_empty() && (run.id == id || run.receipt.as_deref() == Some(id))
                })
                .ok_or((StatusCode::NOT_FOUND, "command_run_not_active"))?;
            if consent.is_some() && run.consent.as_deref() != consent {
                return Err((StatusCode::FORBIDDEN, "command_run_cancel_forbidden"));
            }
            if !run.cancellation.cancel() {
                return Err((StatusCode::CONFLICT, "command_run_finishing"));
            }
            (run.released.clone(), run.receipt.clone())
        };
        released.cancelled().await;
        Ok(receipt)
    }

    #[cfg(test)]
    pub(crate) fn is_empty(&self) -> bool {
        self.0.lock().unwrap().is_none()
    }

    #[cfg(test)]
    pub(crate) fn occupy(&self, trace: &str) -> impl Drop {
        let place = self.take(None, None).unwrap();
        place.hold(trace, trace);
        place
    }
}

impl Place {
    pub(super) fn hold(&self, trace: &str, id: &str) {
        let mut held = self.slot.0.lock().unwrap();
        let run = held.as_mut().unwrap();
        run.trace = trace.into();
        run.id = id.into();
    }
}

impl Drop for Place {
    fn drop(&mut self) {
        if let Some(run) = self.slot.0.lock().unwrap().take() {
            run.released.cancel();
        }
    }
}
