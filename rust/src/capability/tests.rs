use super::*;
use crate::{proto::executor_server::Executor, Config};
use axum::{
    extract::State,
    http::{HeaderMap, HeaderValue, StatusCode},
    response::{IntoResponse, Response as HttpResponse},
    routing::post,
    Json, Router,
};
use reqwest::Url;
use serde_json::json;
use std::sync::{
    atomic::{AtomicUsize, Ordering},
    Arc, Mutex,
};
use tonic::{Code, Request};

const EXECUTOR_TOKEN: &str = "executor-test-credential";
const CONTROL_TOKEN: &str = "control-test-credential";
const MCP_TOKEN: &str = "mcp-endpoint-credential";

fn input() -> ExecuteRequest {
    ExecuteRequest {
        schema_version: "1".into(),
        run_id: "83b6e659-e3b2-4814-bfdf-e18c1ef8ee6d".into(),
        operation_id: "46b9c3f5-d4b5-419c-bcec-725207137794".into(),
        action_digest: "a".repeat(64),
    }
}
fn authenticated() -> Request<ExecuteRequest> {
    let mut request = Request::new(input());
    request.metadata_mut().insert(
        "authorization",
        format!("Bearer {EXECUTOR_TOKEN}").parse().unwrap(),
    );
    request
}

#[derive(Clone, Copy)]
enum Mode {
    Success,
    Sse,
    ToolError,
    RpcError,
    HttpFailure,
    Redirect,
    Oversized,
    SecretEcho,
    WrongVersion,
    WrongReceipt,
    Denied,
    Metadata,
    BadArguments,
    LostCompletion,
}
struct StateData {
    origin: String,
    mode: Mode,
    version: &'static str,
    claims: AtomicUsize,
    initializes: AtomicUsize,
    calls: AtomicUsize,
    completes: AtomicUsize,
    deletes: AtomicUsize,
    redirected: AtomicUsize,
    receipt: Mutex<Option<Value>>,
    completion: Mutex<Option<Value>>,
}
struct Harness {
    executor: BoundedExecutor,
    state: Arc<StateData>,
    server: tokio::task::JoinHandle<()>,
}
impl Drop for Harness {
    fn drop(&mut self) {
        self.server.abort();
    }
}
impl Harness {
    async fn start(mode: Mode, version: &'static str) -> Self {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let address = listener.local_addr().unwrap();
        let state = Arc::new(StateData {
            origin: format!("http://{address}"),
            mode,
            version,
            claims: AtomicUsize::new(0),
            initializes: AtomicUsize::new(0),
            calls: AtomicUsize::new(0),
            completes: AtomicUsize::new(0),
            deletes: AtomicUsize::new(0),
            redirected: AtomicUsize::new(0),
            receipt: Mutex::new(None),
            completion: Mutex::new(None),
        });
        let router = Router::new()
            .route("/internal/capability-operations/:id/claim", post(claim))
            .route(
                "/internal/capability-operations/:id/complete",
                post(complete),
            )
            .route("/mcp", post(mcp).delete(cleanup))
            .route("/unexpected", post(redirect_target))
            .with_state(state.clone());
        let server = tokio::spawn(async move {
            axum::serve(listener, router).await.unwrap();
        });
        let executor = BoundedExecutor::new(Config {
            control_url: Url::parse(&state.origin).unwrap(),
            control_token: CONTROL_TOKEN.into(),
            executor_token: EXECUTOR_TOKEN.into(),
            upload_allowed_host: address.to_string(),
            mcp_allowed_origins: vec![
                Url::parse(&state.origin).unwrap(),
                Url::parse("http://169.254.169.254").unwrap(),
            ],
        })
        .unwrap();
        Self {
            executor,
            state,
            server,
        }
    }
}
fn check_identity(headers: &HeaderMap, body: &Value) {
    assert_eq!(
        headers.get("authorization").unwrap(),
        &format!("Bearer {CONTROL_TOKEN}")
    );
    assert_eq!(body["run_id"], input().run_id);
    assert_eq!(body["action_digest"], input().action_digest);
}
async fn claim(
    State(state): State<Arc<StateData>>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> HttpResponse {
    check_identity(&headers, &body);
    let prior = state.claims.fetch_add(1, Ordering::SeqCst);
    if let Some(receipt) = state.receipt.lock().unwrap().clone() {
        return Json(receipt).into_response();
    }
    if prior > 0 || matches!(state.mode, Mode::Denied) {
        return StatusCode::CONFLICT.into_response();
    }
    Json(json!({"state": "execute", "kind": "mcp", "endpoint": if matches!(state.mode, Mode::Metadata) { "http://169.254.169.254/latest/meta-data/".into() } else { format!("{}/mcp", state.origin) }, "protocol_version": state.version, "bearer_token": MCP_TOKEN, "capability_id": "summarize", "arguments": if matches!(state.mode, Mode::BadArguments) { json!([]) } else { json!({"query": "hello"}) }})).into_response()
}
async fn complete(
    State(state): State<Arc<StateData>>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> HttpResponse {
    check_identity(&headers, &body);
    state.completes.fetch_add(1, Ordering::SeqCst);
    assert!(body["result"].is_object());
    assert!(!body.to_string().contains(MCP_TOKEN));
    assert!(!body.to_string().contains(CONTROL_TOKEN));
    assert!(body["error_code"]
        .as_str()
        .unwrap()
        .bytes()
        .all(|b| b.is_ascii_uppercase() || b == b'_'));
    *state.completion.lock().unwrap() = Some(body.clone());
    if matches!(state.mode, Mode::LostCompletion) {
        return StatusCode::SERVICE_UNAVAILABLE.into_response();
    }
    let result = json!({"state": "completed", "outcome": body["outcome"], "error_code": body["error_code"], "result": if matches!(state.mode, Mode::WrongReceipt) { json!({"wrong": true}) } else { body["result"].clone() }});
    *state.receipt.lock().unwrap() = Some(result.clone());
    Json(result).into_response()
}
fn check_mcp_auth(headers: &HeaderMap) {
    assert_eq!(
        headers.get("authorization").unwrap(),
        &format!("Bearer {MCP_TOKEN}")
    );
    assert_eq!(
        headers.get("accept").unwrap(),
        "application/json, text/event-stream"
    );
}
async fn mcp(
    State(state): State<Arc<StateData>>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> HttpResponse {
    check_mcp_auth(&headers);
    assert_eq!(headers.get("mcp-protocol-version").unwrap(), state.version);
    let value = match body["method"].as_str().unwrap() {
        "initialize" => {
            state.initializes.fetch_add(1, Ordering::SeqCst);
            assert!(headers.get("mcp-session-id").is_none());
            assert_eq!(body["params"]["protocolVersion"], state.version);
            json!({"jsonrpc": "2.0", "id": body["id"], "result": {"protocolVersion": if matches!(state.mode, Mode::WrongVersion) { "2024-11-05" } else { state.version }, "capabilities": {"tools": {}}, "serverInfo": {"name": "mock", "version": "1"}}})
        }
        "notifications/initialized" => {
            assert_eq!(headers.get("mcp-session-id").unwrap(), "session-123");
            return StatusCode::ACCEPTED.into_response();
        }
        "tools/call" => {
            assert_eq!(headers.get("mcp-session-id").unwrap(), "session-123");
            assert_eq!(body["params"]["name"], "summarize");
            assert_eq!(body["params"]["arguments"], json!({"query": "hello"}));
            state.calls.fetch_add(1, Ordering::SeqCst);
            match state.mode {
                Mode::HttpFailure => return StatusCode::INTERNAL_SERVER_ERROR.into_response(),
                Mode::Redirect => {
                    return (
                        StatusCode::TEMPORARY_REDIRECT,
                        [("location", format!("{}/unexpected", state.origin))],
                    )
                        .into_response()
                }
                Mode::Oversized => {
                    return (
                        [("content-type", "application/json")],
                        "x".repeat(256 * 1024 + 1),
                    )
                        .into_response()
                }
                Mode::RpcError => {
                    json!({"jsonrpc": "2.0", "id": body["id"], "error": {"code": -32602, "message": format!("bad input {MCP_TOKEN}")}})
                }
                _ => {
                    json!({"jsonrpc": "2.0", "id": body["id"], "result": {"content": [{"type": "text", "text": if matches!(state.mode, Mode::SecretEcho) { MCP_TOKEN } else { "summary" }}], "structuredContent": {"answer": "summary"}, "isError": matches!(state.mode, Mode::ToolError)}})
                }
            }
        }
        _ => panic!("unexpected MCP method"),
    };
    let mut response = if matches!(state.mode, Mode::Sse) {
        ([("content-type", "text/event-stream")], format!(": heartbeat\r\ndata: {{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}}\r\n\r\nevent: message\ndata: {value}\n\n")).into_response()
    } else {
        Json(value).into_response()
    };
    if body["method"] == "initialize" {
        response
            .headers_mut()
            .insert("mcp-session-id", HeaderValue::from_static("session-123"));
    }
    response
}
async fn cleanup(State(state): State<Arc<StateData>>, headers: HeaderMap) -> StatusCode {
    check_mcp_auth(&headers);
    assert_eq!(headers.get("mcp-session-id").unwrap(), "session-123");
    state.deletes.fetch_add(1, Ordering::SeqCst);
    StatusCode::NO_CONTENT
}
async fn redirect_target(State(state): State<Arc<StateData>>) -> StatusCode {
    state.redirected.fetch_add(1, Ordering::SeqCst);
    StatusCode::OK
}

#[tokio::test]
async fn real_streamable_http_exchange_and_replay_for_all_explicit_versions() {
    for version in ["2025-03-26", "2025-06-18", "2025-11-25"] {
        for mode in [Mode::Success, Mode::Sse] {
            let h = Harness::start(mode, version).await;
            for _ in 0..2 {
                let response = h
                    .executor
                    .execute_capability(authenticated())
                    .await
                    .unwrap()
                    .into_inner();
                assert_eq!(response.status, "SUCCEEDED");
                assert_eq!(response.operation_id, input().operation_id);
                let result: Value = serde_json::from_str(&response.result_json).unwrap();
                assert_eq!(result["structuredContent"]["answer"], "summary");
            }
            assert_eq!(h.state.claims.load(Ordering::SeqCst), 2);
            assert_eq!(h.state.initializes.load(Ordering::SeqCst), 1);
            assert_eq!(h.state.calls.load(Ordering::SeqCst), 1);
            assert_eq!(h.state.completes.load(Ordering::SeqCst), 1);
            assert_eq!(h.state.deletes.load(Ordering::SeqCst), 1);
        }
    }
}

#[tokio::test]
async fn rejection_errors_and_ambiguous_failures_have_distinct_persisted_outcomes() {
    for (mode, outcome, code, calls) in [
        (Mode::ToolError, "FAILED", "MCP_TOOL_ERROR", 1),
        (Mode::RpcError, "FAILED", "MCP_RPC_REJECTED", 1),
        (Mode::HttpFailure, "UNKNOWN", "MCP_HTTP_REJECTED", 1),
        (Mode::Redirect, "UNKNOWN", "MCP_HTTP_REJECTED", 1),
        (Mode::Oversized, "UNKNOWN", "MCP_RESPONSE_TOO_LARGE", 1),
        (Mode::SecretEcho, "UNKNOWN", "MCP_RESULT_REDACTED", 1),
        (
            Mode::WrongVersion,
            "FAILED",
            "MCP_UNSUPPORTED_CAPABILITIES",
            0,
        ),
        (Mode::Metadata, "FAILED", "MCP_ADDRESS_DENIED", 0),
        (Mode::BadArguments, "FAILED", "MCP_INVALID_CLAIM", 0),
    ] {
        let h = Harness::start(mode, "2025-11-25").await;
        for _ in 0..2 {
            assert_eq!(
                h.executor
                    .execute_capability(authenticated())
                    .await
                    .unwrap()
                    .into_inner()
                    .status,
                outcome
            );
        }
        assert_eq!(h.state.calls.load(Ordering::SeqCst), calls);
        assert_eq!(h.state.completes.load(Ordering::SeqCst), 1);
        assert_eq!(h.state.redirected.load(Ordering::SeqCst), 0);
        assert_eq!(
            h.state.completion.lock().unwrap().as_ref().unwrap()["error_code"],
            code
        );
    }
}

#[tokio::test]
async fn authentication_validation_capacity_and_denied_claim_prevent_dispatch() {
    let h = Harness::start(Mode::Denied, "2025-11-25").await;
    assert_eq!(
        h.executor
            .execute_capability(Request::new(input()))
            .await
            .unwrap_err()
            .code(),
        Code::Unauthenticated
    );
    let mut bad = authenticated();
    bad.get_mut().action_digest = "invalid".into();
    assert_eq!(
        h.executor.execute_capability(bad).await.unwrap_err().code(),
        Code::InvalidArgument
    );
    let slots = h.executor.capability_slots.acquire_many(8).await.unwrap();
    assert_eq!(
        h.executor
            .execute_capability(authenticated())
            .await
            .unwrap_err()
            .code(),
        Code::ResourceExhausted
    );
    drop(slots);
    assert_eq!(h.state.claims.load(Ordering::SeqCst), 0);
    assert_eq!(
        h.executor
            .execute_capability(authenticated())
            .await
            .unwrap_err()
            .code(),
        Code::FailedPrecondition
    );
    assert_eq!(h.state.calls.load(Ordering::SeqCst), 0);
    assert_eq!(h.state.completes.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn a_lost_completion_can_never_repeat_the_external_call() {
    let h = Harness::start(Mode::LostCompletion, "2025-11-25").await;
    assert_eq!(
        h.executor
            .execute_capability(authenticated())
            .await
            .unwrap_err()
            .code(),
        Code::Unavailable
    );
    assert_eq!(
        h.executor
            .execute_capability(authenticated())
            .await
            .unwrap_err()
            .code(),
        Code::FailedPrecondition
    );
    assert_eq!(h.state.calls.load(Ordering::SeqCst), 1);
    assert_eq!(h.state.completes.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn a_mismatched_receipt_cannot_be_reported_as_success() {
    let h = Harness::start(Mode::WrongReceipt, "2025-11-25").await;
    assert_eq!(
        h.executor
            .execute_capability(authenticated())
            .await
            .unwrap_err()
            .code(),
        Code::DataLoss
    );
    assert_eq!(h.state.calls.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn simultaneous_rpc_attempts_share_one_dispatch_grant() {
    let h = Harness::start(Mode::Success, "2025-11-25").await;
    let (first, second) = tokio::join!(
        h.executor.execute_capability(authenticated()),
        h.executor.execute_capability(authenticated())
    );
    assert!(first.is_ok() || second.is_ok());
    for error in [first.err(), second.err()].into_iter().flatten() {
        assert_eq!(error.code(), Code::FailedPrecondition);
    }
    assert_eq!(h.state.calls.load(Ordering::SeqCst), 1);
}
