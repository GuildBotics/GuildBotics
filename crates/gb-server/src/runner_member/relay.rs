//! Multiplex TCP connections without inspecting TLS or HTTP payloads.
use std::{
    collections::{BTreeMap, BTreeSet},
    net::Ipv4Addr,
    sync::{
        Arc, Mutex,
        atomic::{AtomicU32, Ordering},
    },
};

use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::{TcpListener, TcpStream},
    sync::{mpsc, oneshot},
};
use tokio_util::sync::CancellationToken;

const CHUNK: usize = 32 * 1024;
const MAX_STREAMS: usize = 64;
const OPEN: u8 = 1;
const DATA: u8 = 2;
const FIN: u8 = 3;
const RESET: u8 = 4;
const CONTROL: u8 = 5;
const CONTROL_END: u8 = 6;
const CONTROL_LIMIT: usize = (1 << 30) + (1 << 24);

type StreamData = (u8, Vec<u8>);

pub struct Outgoing {
    bytes: Vec<u8>,
    flushed: Option<oneshot::Sender<()>>,
}

pub struct Relay {
    out: mpsc::Sender<Outgoing>,
    streams: Mutex<BTreeMap<u32, mpsc::Sender<StreamData>>>,
    ports: BTreeSet<u16>,
    stop: CancellationToken,
    next: AtomicU32,
    incoming: Mutex<Vec<u8>>,
    control: tokio::sync::Mutex<()>,
}

impl Relay {
    pub fn new(
        ports: BTreeSet<u16>,
        stop: CancellationToken,
    ) -> (Arc<Self>, mpsc::Receiver<Outgoing>) {
        let (out, receive) = mpsc::channel(16);
        let relay = Self {
            out,
            streams: Mutex::new(BTreeMap::new()),
            ports,
            stop,
            next: AtomicU32::new(1),
            incoming: Mutex::new(Vec::new()),
            control: tokio::sync::Mutex::new(()),
        };
        (Arc::new(relay), receive)
    }

    async fn send(&self, id: u32, op: u8, payload: &[u8]) -> anyhow::Result<()> {
        let mut frame = Vec::with_capacity(5 + payload.len());
        frame.extend_from_slice(&id.to_be_bytes());
        frame.push(op);
        frame.extend_from_slice(payload);
        let (flushed, flush) = if op == CONTROL_END {
            let (tx, rx) = oneshot::channel();
            (Some(tx), Some(rx))
        } else {
            (None, None)
        };
        tokio::select! {
            biased;
            () = self.stop.cancelled() => anyhow::bail!("member relay closed"),
            result = self.out.send(Outgoing { bytes: frame, flushed }) => result?,
        }
        if let Some(flush) = flush {
            tokio::select! {
                biased;
                () = self.stop.cancelled() => anyhow::bail!("member relay closed"),
                result = flush => result?,
            }
        }
        Ok(())
    }

    pub async fn send_control(&self, payload: &[u8]) -> anyhow::Result<()> {
        anyhow::ensure!(
            payload.len() <= CONTROL_LIMIT,
            "member relay control exceeds limit"
        );
        let _held = self.control.lock().await;
        for chunk in payload.chunks(CHUNK) {
            self.send(0, CONTROL, chunk).await?;
        }
        self.send(0, CONTROL_END, &[]).await
    }

    fn insert(&self, id: u32) -> Option<mpsc::Receiver<StreamData>> {
        let (tx, rx) = mpsc::channel(4);
        let mut streams = self.streams.lock().unwrap();
        if streams.len() >= MAX_STREAMS || streams.contains_key(&id) {
            return None;
        }
        streams.insert(id, tx);
        Some(rx)
    }

    /// Only the Hub has ports in its allowlist. A peer cannot dial its network.
    pub async fn receive(self: &Arc<Self>, frame: &[u8]) -> anyhow::Result<Option<Vec<u8>>> {
        let (id, rest) = frame.split_first_chunk::<4>().ok_or_else(bad_frame)?;
        let id = u32::from_be_bytes(*id);
        let (&op, payload) = rest.split_first().ok_or_else(bad_frame)?;
        if self.stop.is_cancelled() {
            anyhow::bail!("member relay closed");
        }
        match (id, op) {
            (0, CONTROL) => {
                let mut incoming = self.incoming.lock().unwrap();
                if payload.len() > CHUNK || incoming.len() + payload.len() > CONTROL_LIMIT {
                    return Err(bad_frame());
                }
                incoming.extend_from_slice(payload);
            }
            (0, CONTROL_END) if payload.is_empty() => {
                return Ok(Some(std::mem::take(&mut *self.incoming.lock().unwrap())));
            }
            (0, _) | (_, CONTROL | CONTROL_END) => return Err(bad_frame()),
            (_, OPEN) => {
                let port = u16::from_be_bytes(payload.try_into().map_err(|_| bad_frame())?);
                if self.ports.contains(&port)
                    && let Some(rx) = self.insert(id)
                {
                    let relay = self.clone();
                    tokio::spawn(async move {
                        let connected = tokio::select! {
                            () = relay.stop.cancelled() => return,
                            result = TcpStream::connect((Ipv4Addr::LOCALHOST, port)) => result,
                        };
                        match connected {
                            Ok(stream) => relay.pump(id, stream, rx).await,
                            Err(_) => relay.reset(id).await,
                        }
                    });
                } else {
                    self.send(id, RESET, &[]).await?;
                }
            }
            (_, DATA | FIN | RESET) => {
                if payload.len() > CHUNK || (op != DATA && !payload.is_empty()) {
                    return Err(bad_frame());
                }
                let tx = self.streams.lock().unwrap().get(&id).cloned();
                if let Some(tx) = tx {
                    tokio::select! {
                        biased;
                        () = self.stop.cancelled() => anyhow::bail!("member relay closed"),
                        _ = tx.send((op, payload.to_vec())) => {},
                    }
                }
            }
            _ => return Err(bad_frame()),
        }
        Ok(None)
    }

    pub async fn listen(self: &Arc<Self>, listener: TcpListener, port: u16) -> anyhow::Result<()> {
        loop {
            let (stream, _) = tokio::select! {
                biased;
                () = self.stop.cancelled() => return Ok(()),
                result = listener.accept() => result?,
            };
            let id = self.next.fetch_add(1, Ordering::Relaxed);
            if id == 0 {
                anyhow::bail!("member relay stream identifiers exhausted");
            }
            if let Some(rx) = self.insert(id) {
                let relay = self.clone();
                tokio::spawn(async move {
                    match relay.send(id, OPEN, &port.to_be_bytes()).await {
                        Ok(()) => relay.pump(id, stream, rx).await,
                        Err(_) => relay.reset(id).await,
                    }
                });
            }
        }
    }

    async fn reset(&self, id: u32) {
        self.streams.lock().unwrap().remove(&id);
        let _ = self.send(id, RESET, &[]).await;
    }

    async fn pump(&self, id: u32, stream: TcpStream, mut inbox: mpsc::Receiver<StreamData>) {
        let (mut read, mut write) = stream.into_split();
        let outbound = async {
            let mut buf = vec![0; CHUNK];
            loop {
                let n = read.read(&mut buf).await?;
                if n == 0 {
                    return self.send(id, FIN, &[]).await;
                }
                self.send(id, DATA, &buf[..n]).await?;
            }
        };
        let inbound = async {
            while let Some((op, data)) = inbox.recv().await {
                match op {
                    DATA => write.write_all(&data).await?,
                    FIN => {
                        write.shutdown().await?;
                        return Ok(());
                    }
                    _ => anyhow::bail!("member relay stream reset"),
                }
            }
            anyhow::bail!("member relay stream closed")
        };
        let failed = tokio::select! {
            () = self.stop.cancelled() => false,
            result = async { tokio::try_join!(outbound, inbound) } => result.is_err(),
        };
        if failed {
            self.reset(id).await;
        } else {
            self.streams.lock().unwrap().remove(&id);
        }
    }
}

fn bad_frame() -> anyhow::Error {
    anyhow::anyhow!("invalid member relay frame")
}

pub async fn connect<Msg, E>(
    socket: impl futures_util::Stream<Item = Result<Msg, E>>
    + futures_util::Sink<Msg, Error = E>
    + Unpin,
    relay: Arc<Relay>,
    mut out: mpsc::Receiver<Outgoing>,
    controls: mpsc::Sender<Vec<u8>>,
    binary: impl Fn(Msg) -> Option<Vec<u8>>,
    message: impl Fn(Vec<u8>) -> Msg,
) {
    use futures_util::{SinkExt, StreamExt};
    let (mut write, mut read) = socket.split();
    let send = async {
        while let Some(frame) = out.recv().await {
            if write.send(message(frame.bytes)).await.is_err() {
                break;
            }
            if let Some(flushed) = frame.flushed {
                let _ = flushed.send(());
            }
        }
    };
    let receive = async {
        while let Some(Ok(msg)) = read.next().await {
            if let Some(bytes) = binary(msg) {
                match relay.receive(&bytes).await {
                    Ok(Some(bytes)) => {
                        if controls.send(bytes).await.is_err() {
                            break;
                        }
                    }
                    Err(_) => break,
                    _ => {}
                }
            }
        }
    };
    tokio::select! {
        () = relay.stop.cancelled() => {},
        () = send => {},
        () = receive => {},
    }
    relay.stop.cancel();
}

#[cfg(test)]
pub(super) mod tests {
    use super::*;
    use tokio_tungstenite::{
        WebSocketStream,
        tungstenite::{Message, protocol::Role},
    };

    pub(in super::super) struct TestRelay {
        pub hub: Arc<Relay>,
        pub runner: Arc<Relay>,
        pub hub_in: mpsc::Receiver<Vec<u8>>,
        pub runner_in: mpsc::Receiver<Vec<u8>>,
    }

    pub(in super::super) async fn paired_relays(
        ports: BTreeSet<u16>,
        stop: &CancellationToken,
        drivers: &mut tokio::task::JoinSet<()>,
    ) -> TestRelay {
        let (hub_net, remote_net) = tokio::io::duplex(96 * 1024);
        let (hub, hub_out) = Relay::new(ports, stop.clone());
        let (runner, runner_out) = Relay::new(BTreeSet::new(), stop.clone());
        let (hub_control, hub_in) = mpsc::channel(2);
        let (runner_control, runner_in) = mpsc::channel(2);
        let binary = |msg| match msg {
            Message::Binary(bytes) => Some(bytes.to_vec()),
            _ => None,
        };
        let message = |bytes: Vec<_>| Message::Binary(bytes.into());
        let hub_socket = WebSocketStream::from_raw_socket(hub_net, Role::Server, None).await;
        let runner_socket = WebSocketStream::from_raw_socket(remote_net, Role::Client, None).await;
        drivers.spawn(connect(
            hub_socket,
            hub.clone(),
            hub_out,
            hub_control,
            binary,
            message,
        ));
        drivers.spawn(connect(
            runner_socket,
            runner.clone(),
            runner_out,
            runner_control,
            binary,
            message,
        ));
        TestRelay {
            hub,
            runner,
            hub_in,
            runner_in,
        }
    }

    #[tokio::test]
    async fn one_socket_multiplexes_binary_streams_and_control_and_refuses_another_port() {
        let upstream = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let allowed = upstream.local_addr().unwrap().port();
        let disallowed = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();

        let stop = CancellationToken::new();
        let mut drivers = tokio::task::JoinSet::new();
        let TestRelay {
            hub,
            runner,
            mut hub_in,
            mut runner_in,
        } = paired_relays([allowed].into(), &stop, &mut drivers).await;
        let allowed_local = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let allowed_addr = allowed_local.local_addr().unwrap();
        let blocked_local = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let blocked_addr = blocked_local.local_addr().unwrap();
        let blocked_port = disallowed.local_addr().unwrap().port();
        let listener = runner.clone();
        let allowed_driver =
            tokio::spawn(async move { listener.listen(allowed_local, allowed).await });
        let listener = runner.clone();
        let blocked_driver =
            tokio::spawn(async move { listener.listen(blocked_local, blocked_port).await });

        let mut first = TcpStream::connect(allowed_addr).await.unwrap();
        let (mut first_hub, _) = upstream.accept().await.unwrap();
        let mut second = TcpStream::connect(allowed_addr).await.unwrap();
        let (mut second_hub, _) = upstream.accept().await.unwrap();
        first.write_all(b"\x01\xff\0").await.unwrap();
        second.write_all(b"two").await.unwrap();
        let mut bytes = [0; 3];
        first_hub.read_exact(&mut bytes).await.unwrap();
        assert_eq!(&bytes, b"\x01\xff\0");
        second_hub.read_exact(&mut bytes).await.unwrap();
        assert_eq!(&bytes, b"two");
        first_hub.write_all(b"SSE").await.unwrap();
        first.read_exact(&mut bytes).await.unwrap();
        assert_eq!(&bytes, b"SSE");
        runner.send_control(&vec![2; 43_000]).await.unwrap();
        assert_eq!(hub_in.recv().await.unwrap(), vec![2; 43_000]);
        assert!(runner_in.try_recv().is_err());
        let mut refused = TcpStream::connect(blocked_addr).await.unwrap();
        assert!(matches!(refused.read(&mut bytes).await, Ok(0) | Err(_)));
        assert!(
            tokio::time::timeout(std::time::Duration::from_millis(10), disallowed.accept())
                .await
                .is_err()
        );
        #[cfg(feature = "server")]
        exercise_guest_commands(&hub, &runner, &mut hub_in, &mut runner_in).await;
        stop.cancel();
        while let Some(result) = drivers.join_next().await {
            result.unwrap();
        }
        allowed_driver.await.unwrap().unwrap();
        blocked_driver.await.unwrap().unwrap();
    }

    #[cfg(feature = "server")]
    async fn exercise_guest_commands(
        hub: &Arc<Relay>,
        runner: &Arc<Relay>,
        hub_in: &mut mpsc::Receiver<Vec<u8>>,
        runner_in: &mut mpsc::Receiver<Vec<u8>>,
    ) {
        use super::super::{
            execution,
            wire::{self, Control, RemoteFailure},
            worker,
        };
        use gb_environment::{Failure, Sentence, guest_process};
        let stop = gb_environment::runtime::Stop::default();
        let hub_jobs = guest_process::Channel::new();
        let vm_jobs = guest_process::Channel::new();
        let mut vm_receiver = vm_jobs.take().await.unwrap();
        let vm = async {
            for expected in 0..3 {
                let job = vm_receiver.recv().await.unwrap();
                assert_eq!(job.process.stdin, [expected]);
                let result = if expected == 1 {
                    Err(Failure::Command(Sentence::key(
                        "capabilities.member_git.guest_timeout",
                    )))
                } else {
                    Ok(guest_process::Output {
                        code: 0,
                        stdout: vec![expected],
                        stderr: vec![],
                    })
                };
                assert!(job.reply.send(result).is_ok());
            }
        };
        let caller = async {
            for input in 0..3 {
                let result = hub_jobs
                    .execute(guest_process::Process {
                        argv: vec!["git".into(), "status".into()],
                        cwd: "/work".into(),
                        env: vec![],
                        stdin: vec![input],
                        limit: 32,
                    })
                    .await;
                if input == 1 {
                    assert_eq!(
                        result.err(),
                        Some(Failure::Command(Sentence::Text(
                            "Guest process timed out.".into(),
                        )))
                    );
                } else {
                    assert_eq!(result.unwrap().stdout, [input]);
                }
            }
            runner
                .send_control(
                    &wire::encode(
                        Control::Finish {
                            reply: Err(RemoteFailure::Runtime("fixture VM failure".into())),
                        },
                        &[],
                    )
                    .unwrap(),
                )
                .await
                .unwrap();
        };
        let host = async {
            let packet = execution::run_commands(hub, hub_in, &hub_jobs, &stop, None, None)
                .await
                .unwrap();
            assert!(matches!(
                wire::decode(&packet).unwrap(),
                (
                    Control::Finish {
                        reply: Err(RemoteFailure::Runtime(_))
                    },
                    []
                )
            ));
            hub.send_control(&wire::encode(Control::Finished, &[]).unwrap())
                .await
                .unwrap();
        };
        let session_dirs = BTreeMap::new();
        let worker =
            worker::serve_commands(&vm_jobs, runner, runner_in, &stop, "en", &session_dirs);
        let ((), (), (), worker) = tokio::join!(vm, caller, host, worker);
        worker.unwrap();
    }
}
