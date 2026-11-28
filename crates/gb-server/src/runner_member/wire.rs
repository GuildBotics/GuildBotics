use serde::{Deserialize, Serialize};

#[derive(Serialize, Deserialize)]
pub struct Plan {
    pub key: String,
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
    Error,
    Stop,
    Finish {
        reply: Option<Box<gb_wire::CommandReply>>,
    },
    Finished,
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
