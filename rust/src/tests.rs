use super::*;
use axum::{
    body::Bytes,
    extract::State,
    http::{HeaderMap, HeaderValue},
    response::{IntoResponse, Response as HttpResponse},
    routing::{post, put},
    Json, Router,
};
use serde_json::{json, Value};
use std::sync::atomic::{AtomicUsize, Ordering};
use tonic::Code;

const EXECUTOR_TOKEN: &str = "executor-test-credential";
const CONTROL_TOKEN: &str = "control-test-credential";
const CONTENT: &str = "# Simulated research\n\nUnicode remains exact: λ and 🦀.\n";

fn request() -> ExecuteRequest {
    ExecuteRequest {
        schema_version: "1".into(),
        run_id: "83b6e659-e3b2-4814-bfdf-e18c1ef8ee6d".into(),
        operation_id: "46b9c3f5-d4b5-419c-bcec-725207137794".into(),
        action_digest: "a".repeat(64),
    }
}

fn authenticated(input: ExecuteRequest) -> Request<ExecuteRequest> {
    let mut request = Request::new(input);
    request.metadata_mut().insert(
        "authorization",
        format!("Bearer {EXECUTOR_TOKEN}").parse().unwrap(),
    );
    request
}

#[derive(Clone, Copy)]
enum Mode {
    Publish,
    Completed,
    Denied,
    BadHash,
    Redirect,
    WrongReceipt,
    OversizedBody,
}

struct MockState {
    origin: String,
    mode: Mode,
    claims: AtomicUsize,
    uploads: AtomicUsize,
    completes: AtomicUsize,
    redirected: AtomicUsize,
}

struct Harness {
    state: Arc<MockState>,
    executor: BoundedExecutor,
    server: tokio::task::JoinHandle<()>,
}

impl Drop for Harness {
    fn drop(&mut self) {
        self.server.abort();
    }
}

impl Harness {
    async fn start(mode: Mode) -> Self {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let address = listener.local_addr().unwrap();
        let state = Arc::new(MockState {
            origin: format!("http://{address}"),
            mode,
            claims: AtomicUsize::new(0),
            uploads: AtomicUsize::new(0),
            completes: AtomicUsize::new(0),
            redirected: AtomicUsize::new(0),
        });
        let router = Router::new()
            .route("/internal/operations/:operation_id/claim", post(claim))
            .route(
                "/internal/operations/:operation_id/complete",
                post(complete),
            )
            .route("/bucket/artifacts/test.md", put(upload))
            .route("/unexpected", put(redirect_target))
            .with_state(state.clone());
        let server = tokio::spawn(async move {
            axum::serve(listener, router).await.unwrap();
        });
        let executor = BoundedExecutor::new(Config {
            control_url: Url::parse(&state.origin).unwrap(),
            control_token: CONTROL_TOKEN.into(),
            executor_token: EXECUTOR_TOKEN.into(),
            upload_allowed_host: address.to_string(),
            mcp_allowed_origins: vec![],
        })
        .unwrap();
        Self {
            state,
            executor,
            server,
        }
    }
}

fn hash() -> String {
    format!("{:x}", Sha256::digest(CONTENT.as_bytes()))
}

async fn claim(
    State(state): State<Arc<MockState>>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> HttpResponse {
    state.claims.fetch_add(1, Ordering::SeqCst);
    assert_eq!(
        headers.get("authorization").unwrap(),
        &format!("Bearer {CONTROL_TOKEN}")
    );
    assert_eq!(body["run_id"], request().run_id);
    assert_eq!(body["action_digest"], request().action_digest);
    if matches!(state.mode, Mode::Denied) {
        return (StatusCode::CONFLICT, Json(json!({"error": "not approved"}))).into_response();
    }
    if matches!(state.mode, Mode::OversizedBody) {
        return "x".repeat(MAX_CONTROL_RESPONSE_BYTES + 1).into_response();
    }
    if matches!(state.mode, Mode::Completed) {
        return Json(json!({"state": "completed", "artifact_key": "artifacts/test.md", "content_sha256": hash()})).into_response();
    }
    Json(json!({
        "state": "execute",
        "upload_url": format!("{}/bucket/artifacts/test.md?X-Amz-Signature=fake", state.origin),
        "content": CONTENT,
        "content_type": CONTENT_TYPE,
        "artifact_key": "artifacts/test.md",
        "content_sha256": if matches!(state.mode, Mode::BadHash) { "0".repeat(64) } else { hash() },
    }))
    .into_response()
}

async fn upload(
    State(state): State<Arc<MockState>>,
    headers: HeaderMap,
    body: Bytes,
) -> HttpResponse {
    state.uploads.fetch_add(1, Ordering::SeqCst);
    assert!(
        headers.get("authorization").is_none(),
        "control credential leaked to object store"
    );
    assert_eq!(headers.get("content-type").unwrap(), CONTENT_TYPE);
    assert_eq!(&body[..], CONTENT.as_bytes());
    if matches!(state.mode, Mode::Redirect) {
        let mut headers = HeaderMap::new();
        headers.insert(
            "location",
            HeaderValue::from_str(&format!("{}/unexpected", state.origin)).unwrap(),
        );
        return (StatusCode::TEMPORARY_REDIRECT, headers, "").into_response();
    }
    StatusCode::OK.into_response()
}

async fn redirect_target(State(state): State<Arc<MockState>>) -> StatusCode {
    state.redirected.fetch_add(1, Ordering::SeqCst);
    StatusCode::OK
}

async fn complete(
    State(state): State<Arc<MockState>>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> Json<Value> {
    state.completes.fetch_add(1, Ordering::SeqCst);
    assert_eq!(
        headers.get("authorization").unwrap(),
        &format!("Bearer {CONTROL_TOKEN}")
    );
    assert_eq!(body["run_id"], request().run_id);
    assert_eq!(body["action_digest"], request().action_digest);
    assert_eq!(body["content_sha256"], hash());
    Json(json!({
        "artifact_key": if matches!(state.mode, Mode::WrongReceipt) { "wrong/key" } else { "artifacts/test.md" },
        "content_sha256": hash(),
    }))
}

#[tokio::test]
async fn publishes_exact_approved_bytes_and_returns_verified_receipt() {
    let h = Harness::start(Mode::Publish).await;
    let response = h
        .executor
        .execute(authenticated(request()))
        .await
        .unwrap()
        .into_inner();
    assert_eq!(response.status, "SUCCEEDED");
    assert_eq!(response.operation_id, request().operation_id);
    assert_eq!(response.artifact_key, "artifacts/test.md");
    assert_eq!(response.content_sha256, hash());
    assert_eq!(h.state.claims.load(Ordering::SeqCst), 1);
    assert_eq!(h.state.uploads.load(Ordering::SeqCst), 1);
    assert_eq!(h.state.completes.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn completed_replay_never_repeats_external_effect() {
    let h = Harness::start(Mode::Completed).await;
    let response = h
        .executor
        .execute(authenticated(request()))
        .await
        .unwrap()
        .into_inner();
    assert_eq!(response.status, "SUCCEEDED");
    assert_eq!(response.content_sha256, hash());
    assert_eq!(h.state.uploads.load(Ordering::SeqCst), 0);
    assert_eq!(h.state.completes.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn missing_or_wrong_authentication_cannot_reach_control() {
    let h = Harness::start(Mode::Publish).await;
    let mut wrong = Request::new(request());
    wrong
        .metadata_mut()
        .insert("authorization", "Bearer wrong-credential".parse().unwrap());
    for input in [Request::new(request()), wrong] {
        assert_eq!(
            h.executor.execute(input).await.unwrap_err().code(),
            Code::Unauthenticated
        );
    }
    assert_eq!(h.state.claims.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn malformed_input_cannot_reach_control() {
    let h = Harness::start(Mode::Publish).await;
    let mut schema = request();
    schema.schema_version = "2".into();
    let mut run = request();
    run.run_id = "../../admin".into();
    let mut operation = request();
    operation.operation_id = Uuid::nil().to_string();
    let mut digest = request();
    digest.action_digest = "F".repeat(64);
    for input in [schema, run, operation, digest] {
        assert_eq!(
            h.executor
                .execute(authenticated(input))
                .await
                .unwrap_err()
                .code(),
            Code::InvalidArgument
        );
    }
    assert_eq!(h.state.claims.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn denied_claim_or_hash_mismatch_cannot_upload() {
    for (mode, expected_code) in [
        (Mode::Denied, Code::FailedPrecondition),
        (Mode::BadHash, Code::DataLoss),
    ] {
        let h = Harness::start(mode).await;
        assert_eq!(
            h.executor
                .execute(authenticated(request()))
                .await
                .unwrap_err()
                .code(),
            expected_code
        );
        assert_eq!(h.state.uploads.load(Ordering::SeqCst), 0);
        assert_eq!(h.state.completes.load(Ordering::SeqCst), 0);
    }
}

#[tokio::test]
async fn upload_redirects_are_never_followed_or_completed() {
    let h = Harness::start(Mode::Redirect).await;
    assert_eq!(
        h.executor
            .execute(authenticated(request()))
            .await
            .unwrap_err()
            .code(),
        Code::Unavailable
    );
    assert_eq!(h.state.uploads.load(Ordering::SeqCst), 1);
    assert_eq!(h.state.redirected.load(Ordering::SeqCst), 0);
    assert_eq!(h.state.completes.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn mismatched_completion_receipt_does_not_report_success() {
    let h = Harness::start(Mode::WrongReceipt).await;
    assert_eq!(
        h.executor
            .execute(authenticated(request()))
            .await
            .unwrap_err()
            .code(),
        Code::DataLoss
    );
    assert_eq!(h.state.uploads.load(Ordering::SeqCst), 1);
    assert_eq!(h.state.completes.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn oversized_control_response_is_rejected_before_upload() {
    let h = Harness::start(Mode::OversizedBody).await;
    assert_eq!(
        h.executor
            .execute(authenticated(request()))
            .await
            .unwrap_err()
            .code(),
        Code::ResourceExhausted
    );
    assert_eq!(h.state.uploads.load(Ordering::SeqCst), 0);
}

#[test]
fn upload_allowlist_rejects_authority_confusion_and_metadata_targets() {
    assert!(validate_upload_url(
        "http://object-store:9000/bucket/key?X-Amz-Signature=example",
        "object-store:9000"
    )
    .is_ok());
    for url in [
        "http://169.254.169.254/latest/meta-data/",
        "http://object-store:9001/bucket/key",
        "http://object-store.attacker.invalid:9000/bucket/key",
        "http://object-store:9000@attacker.invalid/bucket/key",
        "http://attacker@object-store:9000/bucket/key",
        "http://object-store:9000/bucket/key#fragment",
        "ftp://object-store:9000/bucket/key",
        "file:///etc/passwd",
    ] {
        assert!(
            validate_upload_url(url, "object-store:9000").is_err(),
            "allowed unsafe URL {url}"
        );
    }
}

#[test]
fn content_limits_count_utf8_bytes_and_require_exact_type_and_hash() {
    assert!(validate_content(CONTENT, CONTENT_TYPE, &hash()).is_ok());
    let large = "🦀".repeat(MAX_CONTENT_BYTES / 4 + 1);
    assert_eq!(
        validate_content(&large, CONTENT_TYPE, &"0".repeat(64))
            .unwrap_err()
            .code(),
        Code::ResourceExhausted
    );
    assert_eq!(
        validate_content(CONTENT, "application/octet-stream", &hash())
            .unwrap_err()
            .code(),
        Code::FailedPrecondition
    );
    assert_eq!(
        validate_content(CONTENT, CONTENT_TYPE, &"0".repeat(64))
            .unwrap_err()
            .code(),
        Code::DataLoss
    );
}
