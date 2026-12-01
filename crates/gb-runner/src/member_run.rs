//! Runner wire types for member executions.
use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use crate::ci::images::Image;

pub const LEASE_SECS: u64 = 60;

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
pub struct Inventory {
    #[serde(default)]
    pub snapshots: BTreeSet<String>,
    pub checkouts: Vec<String>,
    pub preparation: Option<PreparationState>,
}

#[derive(Clone, Copy, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(tag = "state", rename_all = "snake_case")]
pub enum PreparationState {
    Preparing,
    Ready,
    Failed { reason: PreparationFailure },
}

#[derive(Clone, Copy, Debug, Deserialize, Serialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum PreparationFailure {
    Check,
    Runtime,
    Package,
    ImageMissing,
    ImageMismatch,
    ImageArchitecture,
    Snapshot,
}

#[derive(Clone, Deserialize, Serialize)]
pub struct Claim {
    pub id: String,
    pub lease: String,
    pub lease_secs: u64,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct Preparation {
    pub version: String,
    pub enabled: bool,
    pub snapshot: Option<String>,
    pub images: Vec<Image>,
    /// Present when the Hub could read the workspace and member registry.
    pub build_caches: Option<BTreeSet<String>>,
}

#[derive(Deserialize, Serialize)]
#[serde(tag = "work", rename_all = "snake_case")]
pub enum ClaimedWork {
    Member { claim: Claim, keep: Vec<String> },
    Idle { keep: Vec<String> },
}
