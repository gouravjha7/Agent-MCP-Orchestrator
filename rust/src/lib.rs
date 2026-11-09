use reqwest::{redirect::Policy, Client, StatusCode, Url};
use serde::{de::DeserializeOwned, Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::{sync::Arc, time::Duration};
use subtle::ConstantTimeEq;
use tokio::sync::Semaphore;
use tonic::{Request, Response, Status};
use uuid::Uuid;

pub mod proto {
    tonic::include_proto!("orchestrator.executor.v1");
}

use proto::{executor_server::Executor, CapabilityResponse, ExecuteRequest, ExecuteResponse};

mod capability;
mod mcp;

pub const MAX_CONTENT_BYTES: usize = 32 * 1024;
const MAX_CONTROL_RESPONSE_BYTES: usize = 256 * 1024; // Accounts for JSON escaping.
const MAX_RPC_SECONDS: u64 = 30;
const CONTENT_TYPE: &str = "text/markdown; charset=utf-8";

/// Configuration is deliberately not Debug: it contains bearer credentials.
#[derive(Clone)]
pub struct Config {
    pub control_url: Url,
    pub control_token: String,
    pub executor_token: String,
    pub upload_allowed_host: String,
    pub mcp_allowed_origins: Vec<Url>,
}

impl Config {
    pub fn validate(&self) -> Result<(), &'static str> {
        if self.control_token.len() < 16 || self.executor_token.len() < 16 {
            return Err("executor tokens must each contain at least 16 bytes");
        }
        if self.control_token == self.executor_token {
            return Err("executor and control credentials must be distinct");
        }
        if !matches!(self.control_url.scheme(), "http" | "https")
            || self.control_url.host_str().is_none()
            || !self.control_url.username().is_empty()
            || self.control_url.password().is_some()
            || self.control_url.query().is_some()
            || self.control_url.fragment().is_some()
            || self.control_url.path() != "/"
        {
            return Err("CONTROL_URL must be an HTTP(S) origin without credentials");
        }
        let authority = Url::parse(&format!("http://{}/", self.upload_allowed_host))
            .map_err(|_| "UPLOAD_ALLOWED_HOST must be a hostname:port authority")?;
        if authority.host_str().is_none()
            || !authority.username().is_empty()
            || authority.password().is_some()
            || authority.path() != "/"
            || authority.query().is_some()
            || authority.fragment().is_some()
            || authority_text(&authority) != self.upload_allowed_host
        {
            return Err("UPLOAD_ALLOWED_HOST must be a lowercase hostname:port authority");
        }
        if self.mcp_allowed_origins.len() > 32
            || self
                .mcp_allowed_origins
                .iter()
                .any(|url| !mcp::valid_origin(url))
        {
            return Err("MCP_ALLOWED_ORIGINS must contain at most 32 HTTP(S) origins");
        }
        Ok(())
    }
}

#[derive(Clone)]
pub struct BoundedExecutor {
    config: Config,
    client: Client,
    slots: Arc<Semaphore>,
    capability_slots: Arc<Semaphore>,
}

impl BoundedExecutor {
    pub fn new(config: Config) -> Result<Self, Box<dyn std::error::Error>> {
        config.validate()?;
        let client = Client::builder()
            .redirect(Policy::none())
            .no_proxy()
            .connect_timeout(Duration::from_secs(3))
            .timeout(Duration::from_secs(10))
            .pool_max_idle_per_host(8)
            .user_agent("orchestrator-executor/0.1")
            .build()?;
        Ok(Self {
            config,
            client,
            slots: Arc::new(Semaphore::new(32)),
            capability_slots: Arc::new(Semaphore::new(8)),
        })
    }

    fn authenticate(&self, request: &Request<ExecuteRequest>) -> Result<(), Status> {
        let provided = request
            .metadata()
            .get("authorization")
            .and_then(|value| value.to_str().ok())
            .and_then(|value| value.strip_prefix("Bearer "))
            .ok_or_else(|| Status::unauthenticated("executor authentication required"))?;
        if !bool::from(
            provided
                .as_bytes()
                .ct_eq(self.config.executor_token.as_bytes()),
        ) {
            return Err(Status::unauthenticated("invalid executor credentials"));
        }
        Ok(())
    }

    async fn control_post<T: Serialize, R: DeserializeOwned>(
        &self,
        operation_id: &str,
        action: &str,
        body: &T,
    ) -> Result<R, Status> {
        self.control_post_route("operations", operation_id, action, body)
            .await
    }

    async fn control_post_route<T: Serialize, R: DeserializeOwned>(
        &self,
        route: &str,
        operation_id: &str,
        action: &str,
        body: &T,
    ) -> Result<R, Status> {
        let url = self
            .config
            .control_url
            .join(&format!("/internal/{route}/{operation_id}/{action}"))
            .map_err(|_| Status::internal("control URL configuration invalid"))?;
        let response = self
            .client
            .post(url)
            .bearer_auth(&self.config.control_token)
            .json(body)
            .send()
            .await
            .map_err(|_| Status::unavailable("operation control request failed"))?;
        if !response.status().is_success() {
            return Err(map_control_status(response.status()));
        }
        let bytes = read_bounded(response, MAX_CONTROL_RESPONSE_BYTES).await?;
        serde_json::from_slice(&bytes)
            .map_err(|_| Status::data_loss("operation control response is invalid"))
    }

    async fn execute_inner(&self, input: ExecuteRequest) -> Result<ExecuteResponse, Status> {
        let claim: Claim = self
            .control_post(
                &input.operation_id,
                "claim",
                &OperationIdentity {
                    run_id: &input.run_id,
                    action_digest: &input.action_digest,
                },
            )
            .await?;
        let receipt = match claim {
            Claim::Completed {
                artifact_key,
                content_sha256,
            } => {
                let receipt = Receipt {
                    artifact_key,
                    content_sha256,
                };
                validate_receipt(&receipt)?;
                receipt
            }
            Claim::Execute {
                upload_url,
                content,
                content_type,
                artifact_key,
                content_sha256,
            } => {
                let expected = Receipt {
                    artifact_key,
                    content_sha256,
                };
                validate_receipt(&expected)?;
                validate_content(&content, &content_type, &expected.content_sha256)?;
                let upload_url =
                    validate_upload_url(&upload_url, &self.config.upload_allowed_host)?;
                // This client has no bearer default headers: the control credential must
                // never be attached to S3, even when both services share a Docker network.
                let response = self
                    .client
                    .put(upload_url)
                    .header(reqwest::header::CONTENT_TYPE, content_type)
                    .body(content)
                    .timeout(Duration::from_secs(15))
                    .send()
                    .await
                    .map_err(|_| Status::unavailable("artifact upload failed"))?;
                if !response.status().is_success() {
                    return Err(Status::unavailable("artifact store rejected upload"));
                }
                // Do not read an untrusted or unlimited S3 response body.
                drop(response);
                let receipt: Receipt = self
                    .control_post(
                        &input.operation_id,
                        "complete",
                        &CompleteOperation {
                            run_id: &input.run_id,
                            action_digest: &input.action_digest,
                            content_sha256: &expected.content_sha256,
                        },
                    )
                    .await?;
                validate_receipt(&receipt)?;
                if receipt != expected {
                    return Err(Status::data_loss(
                        "completion receipt does not match approved artifact",
                    ));
                }
                receipt
            }
        };
        Ok(ExecuteResponse {
            operation_id: input.operation_id,
            artifact_key: receipt.artifact_key,
            content_sha256: receipt.content_sha256,
            status: "SUCCEEDED".into(),
        })
    }
}

#[tonic::async_trait]
impl Executor for BoundedExecutor {
    async fn execute_capability(
        &self,
        request: Request<ExecuteRequest>,
    ) -> Result<Response<CapabilityResponse>, Status> {
        self.authenticate(&request)?;
        let input = request.into_inner();
        validate_request(&input)?;
        let _slot = self
            .capability_slots
            .try_acquire()
            .map_err(|_| Status::resource_exhausted("capability executor capacity exhausted"))?;
        let run_id = input.run_id.clone();
        let operation_id = input.operation_id.clone();
        let result = tokio::time::timeout(
            Duration::from_secs(55),
            self.execute_capability_inner(input),
        )
        .await
        .map_err(|_| Status::deadline_exceeded("capability executor time limit exceeded"))?;
        match result {
            Ok(response) => {
                tracing::info!(%run_id, %operation_id, status = %response.status, "capability operation finished");
                Ok(Response::new(response))
            }
            Err(status) => {
                tracing::warn!(%run_id, %operation_id, code = ?status.code(), "capability operation failed");
                Err(status)
            }
        }
    }

    async fn execute(
        &self,
        request: Request<ExecuteRequest>,
    ) -> Result<Response<ExecuteResponse>, Status> {
        self.authenticate(&request)?;
        let input = request.into_inner();
        validate_request(&input)?;
        let _slot = self
            .slots
            .try_acquire()
            .map_err(|_| Status::resource_exhausted("executor capacity exhausted"))?;
        let run_id = input.run_id.clone();
        let operation_id = input.operation_id.clone();
        let result = tokio::time::timeout(
            Duration::from_secs(MAX_RPC_SECONDS),
            self.execute_inner(input),
        )
        .await
        .map_err(|_| Status::deadline_exceeded("executor time limit exceeded"))?;
        match result {
            Ok(response) => {
                tracing::info!(%run_id, %operation_id, status = "SUCCEEDED", "artifact operation finished");
                Ok(Response::new(response))
            }
            Err(status) => {
                // Only identifiers and status code are logged, never content, URLs or tokens.
                tracing::warn!(%run_id, %operation_id, code = ?status.code(), "artifact operation failed");
                Err(status)
            }
        }
    }
}

#[derive(Serialize)]
struct OperationIdentity<'a> {
    run_id: &'a str,
    action_digest: &'a str,
}

#[derive(Serialize)]
struct CompleteOperation<'a> {
    run_id: &'a str,
    action_digest: &'a str,
    content_sha256: &'a str,
}

#[derive(Deserialize)]
#[serde(tag = "state", rename_all = "lowercase", deny_unknown_fields)]
enum Claim {
    Execute {
        upload_url: String,
        content: String,
        content_type: String,
        artifact_key: String,
        content_sha256: String,
    },
    Completed {
        artifact_key: String,
        content_sha256: String,
    },
}

#[derive(Deserialize, Debug, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
struct Receipt {
    artifact_key: String,
    content_sha256: String,
}

fn validate_request(input: &ExecuteRequest) -> Result<(), Status> {
    if input.schema_version != "1" {
        return Err(Status::invalid_argument("unsupported schema_version"));
    }
    for id in [&input.run_id, &input.operation_id] {
        let parsed = Uuid::parse_str(id)
            .map_err(|_| Status::invalid_argument("invalid run or operation identifier"))?;
        if parsed.is_nil() || parsed.hyphenated().to_string() != *id {
            return Err(Status::invalid_argument(
                "identifiers must be canonical non-nil UUIDs",
            ));
        }
    }
    if !is_sha256(&input.action_digest) {
        return Err(Status::invalid_argument(
            "action_digest must be lowercase SHA-256 hex",
        ));
    }
    Ok(())
}

fn is_sha256(value: &str) -> bool {
    value.len() == 64
        && value
            .bytes()
            .all(|c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
}

fn validate_receipt(receipt: &Receipt) -> Result<(), Status> {
    if receipt.artifact_key.is_empty()
        || receipt.artifact_key.len() > 1024
        || receipt.artifact_key.chars().any(char::is_control)
        || !is_sha256(&receipt.content_sha256)
    {
        return Err(Status::data_loss("artifact receipt is invalid"));
    }
    Ok(())
}

fn validate_content(content: &str, content_type: &str, expected_hash: &str) -> Result<(), Status> {
    if content.is_empty() || content.len() > MAX_CONTENT_BYTES {
        return Err(Status::resource_exhausted(
            "approved artifact exceeds content bounds",
        ));
    }
    if content_type != CONTENT_TYPE {
        return Err(Status::failed_precondition(
            "unsupported artifact content type",
        ));
    }
    if !is_sha256(expected_hash)
        || format!("{:x}", Sha256::digest(content.as_bytes())) != expected_hash
    {
        return Err(Status::data_loss("approved artifact content hash mismatch"));
    }
    Ok(())
}

fn authority_text(url: &Url) -> String {
    format!(
        "{}:{}",
        url.host_str().unwrap_or_default(),
        url.port_or_known_default().unwrap_or(0)
    )
}

fn validate_upload_url(raw: &str, allowed_host: &str) -> Result<Url, Status> {
    if raw.len() > 8192 {
        return Err(Status::failed_precondition(
            "artifact upload URL exceeds bounds",
        ));
    }
    let url =
        Url::parse(raw).map_err(|_| Status::failed_precondition("invalid artifact upload URL"))?;
    if !matches!(url.scheme(), "http" | "https")
        || authority_text(&url) != allowed_host
        || !url.username().is_empty()
        || url.password().is_some()
        || url.fragment().is_some()
    {
        return Err(Status::permission_denied(
            "artifact upload destination is not allowed",
        ));
    }
    Ok(url)
}

async fn read_bounded(mut response: reqwest::Response, limit: usize) -> Result<Vec<u8>, Status> {
    if response
        .content_length()
        .is_some_and(|length| length > limit as u64)
    {
        return Err(Status::resource_exhausted(
            "operation control response exceeds bounds",
        ));
    }
    let mut bytes = Vec::new();
    while let Some(chunk) = response
        .chunk()
        .await
        .map_err(|_| Status::unavailable("operation control response interrupted"))?
    {
        if chunk.len() > limit.saturating_sub(bytes.len()) {
            return Err(Status::resource_exhausted(
                "operation control response exceeds bounds",
            ));
        }
        bytes.extend_from_slice(&chunk);
    }
    Ok(bytes)
}

fn map_control_status(status: StatusCode) -> Status {
    match status {
        StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN => {
            Status::permission_denied("operation control denied request")
        }
        StatusCode::BAD_REQUEST | StatusCode::UNPROCESSABLE_ENTITY => {
            Status::invalid_argument("operation control rejected input")
        }
        StatusCode::NOT_FOUND => Status::not_found("operation not found"),
        StatusCode::CONFLICT | StatusCode::GONE | StatusCode::PRECONDITION_FAILED => {
            Status::failed_precondition("operation is not dispatchable")
        }
        StatusCode::TOO_MANY_REQUESTS => {
            Status::resource_exhausted("operation control capacity exhausted")
        }
        _ => Status::unavailable("operation control unavailable"),
    }
}

#[cfg(test)]
mod tests;
