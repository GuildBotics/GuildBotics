use gb_environment::Failure;
#[cfg(feature = "server")]
use gb_environment::Sentence;
use serde::{Deserialize, Serialize};

#[cfg(feature = "server")]
pub(super) fn build_cache_key(workspace: &std::path::Path, person: &str) -> anyhow::Result<String> {
    use sha2::{Digest, Sha256};
    let path = gb_environment::contract::sccache_dir(workspace, person);
    Ok(loopback_auth::hex(&Sha256::digest(serde_json::to_vec(
        &path,
    )?)))
}

#[derive(Serialize, Deserialize)]
pub struct Plan {
    pub key: String,
    pub build_cache: String,
    pub snapshot: String,
    pub memory_mib: u32,
    pub cpus: u8,
    pub mounts: Vec<Mount>,
    pub connection_ports: Vec<u16>,
    pub domains: Vec<String>,
    pub unrestricted: bool,
    pub local_network: bool,
    pub nameservers: Vec<String>,
    pub cwd: String,
    pub env: Vec<(String, String)>,
    pub request: gb_wire::CommandRequest,
}

#[derive(Serialize, Deserialize)]
pub struct Mount {
    pub at: String,
    pub source: Source,
    pub quota_mib: Option<u32>,
    pub generated: Vec<(String, usize)>,
}

#[derive(Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Source {
    Code,
    Checkout,
    BuildCache,
    Artifacts,
    ReadOnly,
    StandIn,
    SessionDir,
    SessionFile,
}

#[derive(Serialize, Deserialize)]
pub enum Control {
    Start(Box<Plan>),
    Run {
        argv: Vec<String>,
        cwd: String,
        environment: Vec<(String, String)>,
        limit: usize,
        timeout_ms: u64,
    },
    Output {
        code: i32,
        stdout_len: usize,
    },
    Error(RemoteFailure),
    CaptureSession {
        index: usize,
        id: String,
        patterns: Vec<String>,
    },
    SessionCaptured,
    /// Ask the entry to interrupt its work so that a later run resumes it.
    Interrupt,
    Stop,
    Finish {
        reply: MemberReply,
    },
    Finished,
}

pub type MemberReply = Result<Box<gb_wire::CommandReply>, RemoteFailure>;

#[derive(Serialize, Deserialize)]
pub enum RemoteFailure {
    Command(String),
    Runtime(String),
}

impl RemoteFailure {
    pub fn from_failure(failure: Failure, language: &str) -> Self {
        match failure {
            Failure::Command(sentence) => Self::Command(crate::i18n::say(sentence, language)),
            Failure::Runtime(sentence) => Self::Runtime(crate::i18n::say(sentence, language)),
        }
    }
}

#[cfg(feature = "server")]
impl From<RemoteFailure> for Failure {
    fn from(failure: RemoteFailure) -> Self {
        match failure {
            RemoteFailure::Command(text) => Self::Command(Sentence::Text(text)),
            RemoteFailure::Runtime(text) => Self::Runtime(Sentence::Text(text)),
        }
    }
}

pub fn encode(control: Control, payload: &[u8]) -> anyhow::Result<Vec<u8>> {
    let json = serde_json::to_vec(&control)?;
    let len = u32::try_from(json.len())?;
    let mut packet = Vec::with_capacity(4 + json.len() + payload.len());
    packet.extend_from_slice(&len.to_be_bytes());
    packet.extend_from_slice(&json);
    packet.extend_from_slice(payload);
    Ok(packet)
}

pub fn decode(packet: &[u8]) -> anyhow::Result<(Control, &[u8])> {
    let (len, contents) = packet.split_first_chunk::<4>().ok_or_else(invalid)?;
    let (json, payload) = contents
        .split_at_checked(u32::from_be_bytes(*len) as usize)
        .ok_or_else(invalid)?;
    Ok((serde_json::from_slice(json)?, payload))
}

fn invalid() -> anyhow::Error {
    anyhow::anyhow!("invalid member control packet")
}
