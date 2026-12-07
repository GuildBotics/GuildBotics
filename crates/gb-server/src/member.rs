//! Interactive member transport. A worker owns the invocation until it has
//! settled, even when the HTTP caller disconnects or its response times out.
pub mod chat;
pub mod chat_updates;
pub mod control;
#[cfg(test)]
mod entry_commands;
pub mod events;
pub mod git;
mod identity;
pub mod native;
pub mod repository;
pub mod session;
use crate::api::{ApiError, Shared};
use axum::{
    body::Body,
    extract::{FromRequest, Request, State},
    http::{HeaderMap, StatusCode, header},
    response::{IntoResponse, Response},
};
pub use gb_member::command::{grammar, usage};
#[cfg(test)]
use serde_json::Value;
use std::{
    future::Future,
    path::{Path, PathBuf},
    pin::Pin,
    sync::Arc,
    time::Duration,
};
use tokio::io::{AsyncReadExt, AsyncWriteExt};

/// A member's agents on the embedded Branvil, each acting within the
/// workspace the project names for its service.
pub struct Agents {
    data: Option<branvil::api::DataApi>,
    tickets: String,
    code: String,
    person_id: String,
    display_name: String,
    members: std::collections::BTreeMap<String, String>,
}
fn service_scope(project: &serde_json::Value, workspace: Option<&str>, kind: &str) -> String {
    workspace
        .filter(|_| {
            project["services"][kind]["name"]
                .as_str()
                .is_some_and(|name| name.eq_ignore_ascii_case("branvil"))
        })
        .unwrap_or_default()
        .to_owned()
}

impl Agents {
    pub fn has_tickets(&self) -> bool {
        !self.tickets.is_empty()
    }

    pub fn has_code(&self) -> bool {
        !self.code.is_empty()
    }

    pub fn new(
        data: Option<&branvil::api::DataApi>,
        project: &serde_json::Value,
        workspace: Option<&str>,
        person: &gb_member::context::PublicMember,
        roster: &[gb_member::context::PublicMember],
    ) -> Self {
        Self {
            data: data.cloned(),
            tickets: service_scope(project, workspace, "ticket_service"),
            code: service_scope(project, workspace, "code_hosting_service"),
            person_id: person.person_id.clone(),
            display_name: person.name.clone(),
            members: roster
                .iter()
                .filter_map(|v| {
                    v.accounts
                        .get("branvil")
                        .map(|a| (a.clone(), v.name.clone()))
                })
                .collect(),
        }
    }
    fn data(
        &self,
        workspace: &str,
    ) -> std::result::Result<branvil::api::DataApi, gb_base::service::ServiceError> {
        if workspace.is_empty() {
            return Err(gb_base::service::ServiceError::Unsupported);
        }
        self.data
            .clone()
            .ok_or(gb_base::service::ServiceError::Unavailable)
    }
    pub fn tickets(
        &self,
    ) -> std::result::Result<Arc<branvil::agent::TicketAgent>, gb_base::service::ServiceError> {
        Ok(Arc::new(
            branvil::agent::TicketAgent::new(
                self.data(&self.tickets)?,
                self.tickets.clone(),
                self.person_id.clone(),
                self.display_name.clone(),
            )
            .with_members(&self.members),
        ))
    }
    pub fn code(
        &self,
    ) -> std::result::Result<Arc<branvil::agent::CodeAgent>, gb_base::service::ServiceError> {
        Ok(Arc::new(
            branvil::agent::CodeAgent::new(
                self.data(&self.code)?,
                self.code.clone(),
                self.person_id.clone(),
                self.display_name.clone(),
            )
            .with_members(&self.members),
        ))
    }
}

const MAX_METADATA: usize = 4 << 20;
pub use crate::member_protocol::{MAX_ATTACHMENT, MAX_BUNDLE, MemberRequest, Phase, Result};
pub type Execution<'a> = Pin<Box<dyn Future<Output = Result> + Send + 'a>>;
/// The application supplies the member command grammar and service assembly.
/// Transport metadata can never assign a run, guest, lease, or identity.
pub trait Executor: Send + Sync {
    fn tracker(&self) -> Option<tokio_util::task::TaskTracker>;
    fn broker(
        &self,
        invocation: gb_environment::broker::Invocation,
        guest: gb_environment::guest_process::Channel,
    ) -> Option<gb_environment::broker::Handler>;
    fn execute<'a>(
        &'a self,
        request: MemberRequest,
        describe: bool,
        incoming: Option<&'a Path>,
        outgoing: &'a Path,
    ) -> Execution<'a>;
}
pub struct Backend {
    pub version: String,
    pub workspace_id: String,
    pub executor: Arc<dyn Executor>,
    pub timeout: Duration,
}
impl MemberRequest {
    fn validate(
        &self,
        backend: &Backend,
        exchange: bool,
    ) -> std::result::Result<(), (StatusCode, &'static str)> {
        if self.version != backend.version {
            return Err((StatusCode::CONFLICT, "member_version_mismatch"));
        }
        if self.workspace_id != backend.workspace_id {
            return Err((StatusCode::CONFLICT, "member_workspace_mismatch"));
        }
        if self.phase.is_some() && !exchange {
            return Err((StatusCode::UNPROCESSABLE_ENTITY, "member_invalid_request"));
        }
        if self.arguments.len() > 128
            || self.arguments.iter().map(|v| v.len()).sum::<usize>() > 64 << 10
            || self.stdin.len() > 2 << 20
            || self.interactive_host.len() > 1024
            || self.interactive_thread_key.len() > 4096
        {
            return Err((StatusCode::PAYLOAD_TOO_LARGE, "member_request_too_large"));
        }
        if self.arguments.iter().any(|v| v.contains('\0')) {
            return Err((StatusCode::UNPROCESSABLE_ENTITY, "member_invalid_request"));
        }
        // Only root options are recognized here. Option values after a
        // subcommand belong to that command's grammar, including --workspace.
        let mut index = 0;
        while let Some(argument) = self.arguments.get(index) {
            if argument == "--workspace" || argument.starts_with("--workspace=") {
                return Err((
                    StatusCode::UNPROCESSABLE_ENTITY,
                    "member_workspace_argument",
                ));
            }
            if !argument.starts_with('-') {
                break;
            }
            index += if argument == "--person" { 2 } else { 1 };
        }
        Ok(())
    }
}
#[tracing::instrument(target = "member_timing", name = "run", skip_all)]
pub(crate) async fn execute(State(api): State<Shared>, request: Request) -> Response {
    let headers = request.headers().clone();
    if headers
        .get(header::CONTENT_TYPE)
        .is_some_and(|value| value == "application/octet-stream")
    {
        return binary_exchange(api, headers, request.into_body(), true).await;
    }
    match crate::api::Body::<MemberRequest>::from_request(request, &api).await {
        Ok(crate::api::Body(body)) => start(api, headers, body, false, None).await,
        Err(error) => error.into_response(),
    }
}
#[tracing::instrument(target = "member_timing", name = "plan", skip_all)]
pub(crate) async fn describe(
    State(api): State<Shared>,
    headers: HeaderMap,
    crate::api::Body(body): crate::api::Body<MemberRequest>,
) -> Response {
    start(api, headers, body, true, None).await
}
struct Exchange {
    temporary: tempfile::TempDir,
    incoming: Option<PathBuf>,
}
pub(crate) async fn exchange(State(api): State<Shared>, request: Request) -> Response {
    let headers = request.headers().clone();
    binary_exchange(api, headers, request.into_body(), false).await
}
async fn binary_exchange(
    api: Shared,
    headers: HeaderMap,
    body: Body,
    attachment: bool,
) -> Response {
    match receive(body, attachment).await {
        Ok((body, exchange)) => start(api, headers, body, false, Some(exchange)).await,
        Err((status, key)) => ApiError::new(status, key, &headers).into_response(),
    }
}
fn is_attachment_upload(body: &MemberRequest) -> bool {
    body.arguments
        .iter()
        .take(3)
        .map(String::as_str)
        .eq(["ticket", "attachment", "upload"])
}
async fn receive(
    body: Body,
    attachment: bool,
) -> std::result::Result<(MemberRequest, Exchange), (StatusCode, &'static str)> {
    use futures_util::StreamExt;
    let invalid = || (StatusCode::UNPROCESSABLE_ENTITY, "member_invalid_request");
    let too_large = || (StatusCode::PAYLOAD_TOO_LARGE, "member_request_too_large");
    let limit = if attachment {
        MAX_ATTACHMENT
    } else {
        MAX_BUNDLE
    };
    let temporary = tempfile::tempdir().map_err(|_| invalid())?;
    let incoming = temporary.path().join("incoming");
    let mut output = tokio::fs::File::create(&incoming)
        .await
        .map_err(|_| invalid())?;
    let mut stream = body.into_data_stream();
    let mut metadata = vec![];
    let mut parsed = None;
    let mut size = 0usize;
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|_| invalid())?;
        let tail = if parsed.is_none() {
            if let Some(newline) = chunk.iter().position(|v| *v == b'\n') {
                if metadata.len() + newline > MAX_METADATA {
                    return Err(too_large());
                }
                metadata.extend_from_slice(&chunk[..newline]);
                let request: MemberRequest =
                    serde_json::from_slice(&metadata).map_err(|_| invalid())?;
                if is_attachment_upload(&request) != attachment
                    || (attachment && request.phase.is_some())
                {
                    return Err(invalid());
                }
                parsed = Some(request);
                &chunk[newline + 1..]
            } else {
                if metadata.len() + chunk.len() > MAX_METADATA {
                    return Err(too_large());
                }
                metadata.extend_from_slice(&chunk);
                continue;
            }
        } else {
            &chunk[..]
        };
        size = size.checked_add(tail.len()).ok_or_else(too_large)?;
        if size > limit {
            let key = if attachment {
                "member_attachment_too_large"
            } else {
                "member_request_too_large"
            };
            return Err((StatusCode::PAYLOAD_TOO_LARGE, key));
        }
        output.write_all(tail).await.map_err(|_| invalid())?;
    }
    output.flush().await.map_err(|_| invalid())?;
    Ok((
        parsed.ok_or_else(invalid)?,
        Exchange {
            temporary,
            incoming: (size > 0 || attachment).then_some(incoming),
        },
    ))
}
async fn start(
    api: Shared,
    headers: HeaderMap,
    body: MemberRequest,
    describe: bool,
    exchange: Option<Exchange>,
) -> Response {
    // Held until the run ends: the workspace it runs for stays selected.
    let Some(admitted) = api.admit() else {
        return ApiError::new(StatusCode::CONFLICT, "command_workspace_changing", &headers)
            .into_response();
    };
    let Some(backend) = api.selected().member.clone() else {
        return ApiError::new(StatusCode::CONFLICT, "member_workspace_mismatch", &headers)
            .key(
                "member_workspace_mismatch",
                vec![(
                    "workspace",
                    api.selected()
                        .workspace
                        .as_ref()
                        .map(|path| path.display().to_string())
                        .unwrap_or_else(|| "—".into()),
                )],
            )
            .into_response();
    };
    if api.cancelled.is_cancelled() || api.member_work.is_closed() {
        return ApiError::new(StatusCode::CONFLICT, "member_backend_closing", &headers)
            .into_response();
    }
    if let Err((status, key)) = body.validate(&backend, exchange.is_some()) {
        return ApiError::new(status, key, &headers)
            .key(
                key,
                if key == "member_workspace_mismatch" {
                    vec![(
                        "workspace",
                        api.selected()
                            .workspace
                            .as_ref()
                            .map(|p| p.display().to_string())
                            .unwrap_or_else(|| "—".into()),
                    )]
                } else {
                    vec![]
                },
            )
            .into_response();
    }
    let exchange = match exchange {
        Some(exchange) => exchange,
        None => match tempfile::tempdir() {
            Ok(temporary) => Exchange {
                temporary,
                incoming: None,
            },
            Err(_) => {
                return ApiError::new(
                    StatusCode::INTERNAL_SERVER_ERROR,
                    "member_invalid_request",
                    &headers,
                )
                .into_response();
            }
        },
    };
    let timeout = backend.timeout;
    let (send, receive) = tokio::sync::oneshot::channel();
    api.member_work.spawn(async move {
        let _admitted = admitted;
        let outgoing = exchange.temporary.path().join("out.bundle");
        let mut result = backend
            .executor
            .execute(body, describe, exchange.incoming.as_deref(), &outgoing)
            .await;
        let stream = tokio::fs::File::open(outgoing).await.ok();
        if let Some(file) = &stream
            && let Ok(metadata) = file.metadata().await
        {
            result.metadata.insert("size".into(), metadata.len().into());
        }
        let _ = send.send((result, stream, exchange.temporary));
    });
    let response = tokio::time::timeout(timeout, receive).await;
    let Ok(Ok((result, file, temporary))) = response else {
        let result = Result {
            exit_code: 124,
            stderr: crate::i18n::t(
                crate::i18n::language(
                    headers
                        .get("x-guildbotics-language")
                        .and_then(|v| v.to_str().ok())
                        .unwrap_or(""),
                ),
                "app_api.errors.member_timed_out",
                &[],
            ),
            ..Default::default()
        };
        return (
            [("content-type", "application/octet-stream")],
            format!("{}\n", serde_json::to_string(&result).unwrap()),
        )
            .into_response();
    };
    let first = Some(format!("{}\n", serde_json::to_string(&result).unwrap()).into_bytes());
    let stream = futures_util::stream::unfold(
        (first, file, temporary),
        |(first, mut file, temporary)| async move {
            if let Some(first) = first {
                return Some((Ok::<_, std::io::Error>(first), (None, file, temporary)));
            }
            let file_reader = file.as_mut()?;
            let mut buffer = vec![0; 1 << 16];
            match file_reader.read(&mut buffer).await {
                Ok(0) => None,
                Ok(size) => {
                    buffer.truncate(size);
                    Some((Ok(buffer), (None, file, temporary)))
                }
                Err(error) => Some((Err(error), (None, None, temporary))),
            }
        },
    );
    (
        [("content-type", "application/octet-stream")],
        Body::from_stream(stream),
    )
        .into_response()
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tower::ServiceExt;
    struct Echo {
        calls: Arc<AtomicUsize>,
        delay: bool,
    }
    impl Executor for Echo {
        fn tracker(&self) -> Option<tokio_util::task::TaskTracker> {
            None
        }
        fn broker(
            &self,
            _: gb_environment::broker::Invocation,
            _: gb_environment::guest_process::Channel,
        ) -> Option<gb_environment::broker::Handler> {
            None
        }
        fn execute<'a>(
            &'a self,
            request: MemberRequest,
            describe: bool,
            incoming: Option<&'a Path>,
            outgoing: &'a Path,
        ) -> Execution<'a> {
            Box::pin(async move {
                self.calls.fetch_add(1, Ordering::SeqCst);
                if self.delay {
                    tokio::time::sleep(Duration::from_millis(30)).await;
                }
                if let Some(incoming) = incoming {
                    tokio::fs::copy(incoming, outgoing).await.unwrap();
                }
                Result{stdout:serde_json::to_string(&json!({"stdin":request.stdin,"describe":describe,"arguments":request.arguments})).unwrap(),..Default::default()}
            })
        }
    }
    fn api(root: &Path, delay: bool) -> (Shared, Arc<AtomicUsize>) {
        let (api, calls) = api_for_port(root, 8765, Arc::new(AtomicUsize::new(0)), delay);
        (Arc::new(api), calls)
    }
    fn api_for_port(
        root: &Path,
        port: u16,
        calls: Arc<AtomicUsize>,
        delay: bool,
    ) -> (crate::api::Api, Arc<AtomicUsize>) {
        (
            crate::api::Api::new(
                crate::api::Selected {
                    member: Some(Arc::new(Backend {
                        version: "build-1".into(),
                        workspace_id: "workspace".into(),
                        executor: Arc::new(Echo {
                            calls: calls.clone(),
                            delay,
                        }),
                        timeout: if delay {
                            Duration::from_millis(1)
                        } else {
                            Duration::from_secs(30)
                        },
                    })),
                    ..Default::default()
                },
                crate::input_files::InputFileStore::deferred(&root.join("inputs")),
                crate::auth::ServerAuth::open(root, port).unwrap(),
                "fixture".into(),
                root.into(),
            ),
            calls,
        )
    }
    fn body() -> Value {
        json!({"version":"build-1","workspace_id":"workspace","arguments":["help"]})
    }
    async fn request(api: Shared, path: &str, bytes: Vec<u8>, authorized: bool) -> Response {
        let mut builder = axum::http::Request::builder()
            .method("POST")
            .uri(path)
            .header("host", "127.0.0.1:8765")
            .header("content-type", "application/json");
        if authorized {
            let token = std::fs::read_to_string(api.auth.owner_token_path()).unwrap();
            builder = builder.header("authorization", format!("Bearer {}", token.trim()));
        }
        crate::api::router(api)
            .oneshot(builder.body(Body::from(bytes)).unwrap())
            .await
            .unwrap()
    }
    async fn bytes(response: Response) -> Vec<u8> {
        axum::body::to_bytes(response.into_body(), MAX_METADATA)
            .await
            .unwrap()
            .to_vec()
    }
    #[tokio::test]
    async fn client_without_workspace_uses_consent_for_health_and_member_reads_and_writes() {
        let hub = tempfile::tempdir().unwrap();
        let client_data = tempfile::tempdir().unwrap();
        let calls = Arc::new(AtomicUsize::new(0));
        let listener = tokio::net::TcpListener::bind(("127.0.0.1", 0))
            .await
            .unwrap();
        let port = listener.local_addr().unwrap().port();
        // The Host guard must match the actual listener.
        let (mut selected_api, _) = api_for_port(hub.path(), port, calls.clone(), false);
        let consent = selected_api.auth.test_consent();
        selected_api.identity_root = hub.path().join("identity");
        let server = tokio::spawn(async move {
            axum::serve(listener, crate::api::router(Arc::new(selected_api)))
                .await
                .unwrap()
        });
        assert!(
            crate::client::OwnerClient::connect(client_data.path(), port, "en")
                .await
                .unwrap()
                .is_none()
        );
        let owner = crate::client::consent_client(port, "en", |_| Ok(Some(consent.clone())))
            .await
            .unwrap();
        let health = owner.health().await.unwrap();
        for arguments in [json!(["ticket", "read"]), json!(["ticket", "comment"])] {
            let request = json!({"version":"build-1", "workspace_id":health["workspace_id"], "arguments":arguments, "stdin":"fixture content"});
            for path in ["/member/plan", "/member/run"] {
                let response = owner
                    .request(reqwest::Method::POST, path)
                    .json(&request)
                    .send()
                    .await
                    .unwrap();
                assert_eq!(response.status(), StatusCode::OK);
                assert!(response.text().await.unwrap().contains("fixture content"));
            }
        }
        assert_eq!(calls.load(Ordering::SeqCst), 4);
        for token in [None, Some("gbt_0123456789abcdef_revoked".into())] {
            let error = crate::client::consent_client(port, "en", |_| Ok(token))
                .await
                .err()
                .unwrap();
            assert!(error.to_string().contains("guildbotics connect"));
        }
        server.abort();
    }

    #[tokio::test]
    async fn authority_version_workspace_and_client_assigned_identity_fail_before_execution() {
        let temp = tempfile::tempdir().unwrap();
        let (api, calls) = api(temp.path(), false);
        assert_eq!(
            request(
                api.clone(),
                "/-/guildbotics/api/member/run",
                serde_json::to_vec(&body()).unwrap(),
                false
            )
            .await
            .status(),
            StatusCode::UNAUTHORIZED
        );
        for (key, value, status) in [
            ("version", json!("build-2"), StatusCode::CONFLICT),
            ("workspace_id", json!("other"), StatusCode::CONFLICT),
            ("run_id", json!("forged"), StatusCode::UNPROCESSABLE_ENTITY),
            ("phase", json!("push"), StatusCode::UNPROCESSABLE_ENTITY),
            (
                "arguments",
                json!(["--workspace", "/caller"]),
                StatusCode::UNPROCESSABLE_ENTITY,
            ),
        ] {
            let mut input = body();
            input[key] = value;
            assert_eq!(
                request(
                    api.clone(),
                    "/-/guildbotics/api/member/run",
                    serde_json::to_vec(&input).unwrap(),
                    true
                )
                .await
                .status(),
                status,
                "{key}"
            );
        }
        // Oversized and NUL-bearing inputs are refused with their own codes.
        for (key, value, status, code) in [
            (
                "arguments",
                json!(vec!["help"; 129]),
                StatusCode::PAYLOAD_TOO_LARGE,
                "member_request_too_large",
            ),
            (
                "stdin",
                json!("x".repeat((2 << 20) + 1)),
                StatusCode::PAYLOAD_TOO_LARGE,
                "member_request_too_large",
            ),
            (
                "arguments",
                json!(["help\0"]),
                StatusCode::UNPROCESSABLE_ENTITY,
                "member_invalid_request",
            ),
        ] {
            let mut input = body();
            input[key] = value;
            let response = request(
                api.clone(),
                "/-/guildbotics/api/member/run",
                serde_json::to_vec(&input).unwrap(),
                true,
            )
            .await;
            assert_eq!(response.status(), status, "{key}");
            let payload: Value = serde_json::from_slice(&bytes(response).await).unwrap();
            assert_eq!(payload["code"], code, "{key}");
        }
        assert_eq!(calls.load(Ordering::SeqCst), 0);
    }
    #[tokio::test]
    async fn plan_and_run_preserve_content_and_option_values_without_opening_caller_paths() {
        let temp = tempfile::tempdir().unwrap();
        let (api, calls) = api(temp.path(), false);
        for (path, describe) in [
            ("/-/guildbotics/api/member/plan", true),
            ("/-/guildbotics/api/member/run", false),
        ] {
            // A root `--person` takes its value, so a person spelled like the
            // root workspace option is not taken for one.
            for arguments in [
                json!([
                    "ticket",
                    "comment",
                    "--title",
                    "--workspace",
                    "--content-stdin"
                ]),
                json!(["--person", "--workspace", "context"]),
            ] {
                let mut input = body();
                input["arguments"] = arguments;
                input["stdin"] = "日本語の本文\n".into();
                let response =
                    request(api.clone(), path, serde_json::to_vec(&input).unwrap(), true).await;
                assert_eq!(response.status(), StatusCode::OK);
                let metadata: Value = serde_json::from_slice(&bytes(response).await).unwrap();
                let payload: Value =
                    serde_json::from_str(metadata["stdout"].as_str().unwrap()).unwrap();
                assert_eq!(payload["stdin"], input["stdin"]);
                assert_eq!(payload["arguments"], input["arguments"]);
                assert_eq!(payload["describe"], describe);
            }
        }
        assert_eq!(calls.load(Ordering::SeqCst), 4);
    }
    #[tokio::test]
    async fn exchange_returns_metadata_line_then_the_exact_raw_bundle() {
        let temp = tempfile::tempdir().unwrap();
        let (api, _) = api(temp.path(), false);
        let mut input = body();
        input["phase"] = "tracking".into();
        let mut wire = serde_json::to_vec(&input).unwrap();
        wire.push(b'\n');
        wire.extend(b"raw\0bundle\xff");
        let response = request(api, "/-/guildbotics/api/member/git", wire, true).await;
        assert_eq!(response.status(), StatusCode::OK);
        let response = bytes(response).await;
        let newline = response.iter().position(|v| *v == b'\n').unwrap();
        let metadata: Value = serde_json::from_slice(&response[..newline]).unwrap();
        assert_eq!(metadata["size"], 11);
        assert_eq!(&response[newline + 1..], b"raw\0bundle\xff");
    }

    #[tokio::test]
    async fn attachment_exchange_has_its_own_command_and_size_limit() {
        let mut input = body();
        input["arguments"] = json!(["ticket", "attachment", "upload"]);
        let mut wire = serde_json::to_vec(&input).unwrap();
        wire.push(b'\n');
        wire.extend(b"\x89PNG\r\n\x1a\n\0\xff");
        assert!(receive(Body::from(wire.clone()), false).await.is_err());
        let (_, exchange) = receive(Body::from(wire.clone()), true).await.unwrap();
        assert_eq!(
            std::fs::read(exchange.incoming.unwrap()).unwrap(),
            b"\x89PNG\r\n\x1a\n\0\xff"
        );

        let temp = tempfile::tempdir().unwrap();
        let (api, calls) = api(temp.path(), false);
        let send = |body: Body| {
            crate::api::router(api.clone()).oneshot(
                axum::http::Request::builder()
                    .method("POST")
                    .uri("/-/guildbotics/api/member/run")
                    .header("host", "127.0.0.1:8765")
                    .header("content-type", "application/octet-stream")
                    .header(
                        "authorization",
                        format!(
                            "Bearer {}",
                            std::fs::read_to_string(api.auth.owner_token_path())
                                .unwrap()
                                .trim()
                        ),
                    )
                    .body(body)
                    .unwrap(),
            )
        };
        let metadata_len = wire.iter().position(|&b| b == b'\n').unwrap() + 1;
        // A body arriving in several chunks, its metadata line split too, is
        // reassembled: the image the executor reads is the one sent.
        let chunks = [
            &wire[..4],
            &wire[4..metadata_len + 3],
            &wire[metadata_len + 3..],
        ]
        .map(<[u8]>::to_vec);
        let chunked = Body::from_stream(futures_util::stream::iter(
            chunks.map(Ok::<_, std::io::Error>),
        ));
        let response = send(chunked).await.unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let response = bytes(response).await;
        let newline = response.iter().position(|v| *v == b'\n').unwrap();
        assert_eq!(&response[newline + 1..], b"\x89PNG\r\n\x1a\n\0\xff");
        wire.resize(metadata_len + MAX_ATTACHMENT, 0);
        assert_eq!(
            send(Body::from(wire.clone())).await.unwrap().status(),
            StatusCode::OK
        );
        wire.push(0);
        assert_eq!(
            send(Body::from(wire)).await.unwrap().status(),
            StatusCode::PAYLOAD_TOO_LARGE
        );
        assert_eq!(calls.load(Ordering::SeqCst), 2);
    }
    #[tokio::test]
    async fn a_stopping_server_answers_members_until_its_drain_ends() {
        let temp = tempfile::tempdir().unwrap();
        let (api, calls) = api(temp.path(), false);
        let run = async || {
            request(
                api.clone(),
                "/-/guildbotics/api/member/run",
                serde_json::to_vec(&body()).unwrap(),
                true,
            )
            .await
            .status()
        };
        // The server's work is closed while it waits for runs and CI.
        api.shutdown.request(false);
        api.work.close();
        assert_eq!(run().await, axum::http::StatusCode::OK);
        // Its last step closes the members' work too.
        api.member_work.close();
        api.member_work.wait().await;
        assert_eq!(calls.load(Ordering::SeqCst), 1);
        assert_eq!(run().await, axum::http::StatusCode::CONFLICT);
    }
    #[tokio::test]
    async fn timeout_keeps_the_worker_tracked_until_it_finishes() {
        let temp = tempfile::tempdir().unwrap();
        let (api, calls) = api(temp.path(), true);
        let response = request(
            api.clone(),
            "/-/guildbotics/api/member/run",
            serde_json::to_vec(&body()).unwrap(),
            true,
        )
        .await;
        let metadata: Value = serde_json::from_slice(&bytes(response).await).unwrap();
        assert_eq!(metadata["exit_code"], 124);
        assert_eq!(api.member_work.len(), 1);
        api.member_work.close();
        api.member_work.wait().await;
        assert_eq!(calls.load(Ordering::SeqCst), 1);
    }
    #[tokio::test]
    async fn invalid_exchange_and_oversized_metadata_are_refused_without_a_worker() {
        let temp = tempfile::tempdir().unwrap();
        let (api, calls) = api(temp.path(), false);
        for wire in [
            b"no-newline".to_vec(),
            b"{}\n".to_vec(),
            vec![b'x'; MAX_METADATA + 1],
        ] {
            assert!(
                request(api.clone(), "/-/guildbotics/api/member/git", wire, true)
                    .await
                    .status()
                    .is_client_error()
            );
        }
        // A bundle over its bound is refused before it is stored. The zeroed
        // chunk is never touched, so it costs no resident memory.
        let mut metadata = body();
        metadata["phase"] = "tracking".into();
        let mut line = serde_json::to_vec(&metadata).unwrap();
        line.push(b'\n');
        let chunks = [line, vec![0; MAX_BUNDLE + 1]];
        let token = std::fs::read_to_string(api.auth.owner_token_path()).unwrap();
        let response = crate::api::router(api)
            .oneshot(
                axum::http::Request::builder()
                    .method("POST")
                    .uri("/-/guildbotics/api/member/git")
                    .header("host", "127.0.0.1:8765")
                    .header("content-type", "application/octet-stream")
                    .header("authorization", format!("Bearer {}", token.trim()))
                    .body(Body::from_stream(futures_util::stream::iter(
                        chunks.map(Ok::<_, std::io::Error>),
                    )))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::PAYLOAD_TOO_LARGE);
        let payload: Value = serde_json::from_slice(&bytes(response).await).unwrap();
        assert_eq!(payload["code"], "member_request_too_large");
        assert_eq!(calls.load(Ordering::SeqCst), 0);
    }
    #[tokio::test]
    async fn health_advertises_the_backends_build_version_and_workspace_identity() {
        let temp = tempfile::tempdir().unwrap();
        let (api, _) = api(temp.path(), false);
        let token = std::fs::read_to_string(api.auth.owner_token_path()).unwrap();
        let response = crate::api::router(api)
            .oneshot(
                axum::http::Request::builder()
                    .uri("/-/guildbotics/api/health")
                    .header("host", "127.0.0.1:8765")
                    .header("authorization", format!("Bearer {}", token.trim()))
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let payload: Value = serde_json::from_slice(&bytes(response).await).unwrap();
        assert_eq!(payload["version"], "build-1");
        assert_eq!(payload["workspace_id"], "workspace");
    }
    #[tokio::test]
    async fn mismatched_workspace_and_shutdown_return_localized_restart_guidance() {
        for language in ["en", "ja"] {
            let temp = tempfile::tempdir().unwrap();
            let (api, _) = api(temp.path(), false);
            let selected = temp.path().join("selected-workspace");
            api.select(crate::api::Selected {
                workspace: Some(selected.clone()),
                member: api.selected().member.clone(),
                ..Default::default()
            });
            let token = std::fs::read_to_string(api.auth.owner_token_path()).unwrap();
            let body = json!({"version":"build-1","workspace_id":"other","arguments":["help"]});
            let response = crate::api::router(api.clone())
                .oneshot(
                    axum::http::Request::builder()
                        .method("POST")
                        .uri("/-/guildbotics/api/member/run")
                        .header("host", "127.0.0.1:8765")
                        .header("authorization", format!("Bearer {}", token.trim()))
                        .header("content-type", "application/json")
                        .header("x-guildbotics-language", language)
                        .body(Body::from(body.to_string()))
                        .unwrap(),
                )
                .await
                .unwrap();
            assert_eq!(response.status(), StatusCode::CONFLICT);
            let payload: Value = serde_json::from_slice(&bytes(response).await).unwrap();
            assert_eq!(payload["code"], "member_workspace_mismatch");
            let message = payload["message"].as_str().unwrap();
            assert!(message.contains(selected.to_str().unwrap()));
            assert!(!message.contains("%{"));
            assert!(!message.contains("guildbotics server stop"));
            api.cancelled.cancel();
            let response = request(
                api,
                "/-/guildbotics/api/member/run",
                body.to_string().into_bytes(),
                true,
            )
            .await;
            assert_eq!(response.status(), StatusCode::CONFLICT);
            let payload: Value = serde_json::from_slice(&bytes(response).await).unwrap();
            assert_eq!(payload["code"], "member_backend_closing");
        }
    }
    #[tokio::test]
    async fn missing_member_backend_guides_workspace_recovery_in_both_languages() {
        for language in ["en", "ja"] {
            for selected in [false, true] {
                for path in [
                    "/-/guildbotics/api/member/plan",
                    "/-/guildbotics/api/member/run",
                ] {
                    let temp = tempfile::tempdir().unwrap();
                    let (api, _) = api(temp.path(), false);
                    api.select(Default::default());
                    let expected = if selected {
                        temp.path().display().to_string()
                    } else {
                        "—".into()
                    };
                    if selected {
                        api.select(crate::api::Selected {
                            workspace: Some(temp.path().into()),
                            ..Default::default()
                        });
                    }
                    let token = std::fs::read_to_string(api.auth.owner_token_path()).unwrap();
                    let response = crate::api::router(api)
                        .oneshot(
                            axum::http::Request::builder()
                                .method("POST")
                                .uri(path)
                                .header("host", "127.0.0.1:8765")
                                .header("authorization", format!("Bearer {}", token.trim()))
                                .header("content-type", "application/json")
                                .header("x-guildbotics-language", language)
                                .body(Body::from(body().to_string()))
                                .unwrap(),
                        )
                        .await
                        .unwrap();
                    assert_eq!(response.status(), StatusCode::CONFLICT);
                    let result: Value = serde_json::from_slice(&bytes(response).await).unwrap();
                    assert_eq!(result["code"], "member_workspace_mismatch");
                    let message = result["message"].as_str().unwrap();
                    assert!(message.contains(&expected));
                    assert!(!message.contains("%{"));
                    assert!(!message.contains("guildbotics server stop"));
                    assert!(!message.contains("guildbotics workspace use"));
                }
            }
        }
    }
    #[test]
    fn timeout_guidance_warns_of_late_completion_before_retrying() {
        for (language, late, retry) in [
            ("en", "it may still complete", "Before running it again"),
            ("ja", "このあと完了する可能性", "再実行する前に"),
        ] {
            let message = crate::i18n::t(language, "app_api.errors.member_timed_out", &[]);
            assert!(message.contains(late));
            assert!(message.contains(retry));
        }
    }
}
