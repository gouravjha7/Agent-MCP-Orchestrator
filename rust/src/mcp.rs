//! A deliberately bounded Streamable HTTP client. No sampling, elicitation,
//! server-request execution, automatic reconnect, or tools/call retry is allowed.
use reqwest::{header, redirect, Client, Method, Response, Url};
use serde_json::{json, Value};
use std::{
    net::{IpAddr, SocketAddr},
    time::Duration,
};

pub(super) const MAX_RESULT_BYTES: usize = 120 * 1024;
const MAX_WIRE_BYTES: usize = 256 * 1024;
const MAX_ARGUMENT_BYTES: usize = 64 * 1024;
const SUPPORTED_VERSIONS: [&str; 3] = ["2025-03-26", "2025-06-18", "2025-11-25"];

// Not Debug: endpoint credentials and tool arguments are confidential.
pub(super) struct CallSpec {
    pub kind: String,
    pub endpoint: String,
    pub protocol_version: String,
    pub bearer_token: String,
    pub capability_id: String,
    pub arguments: Value,
}

pub(super) struct Invocation {
    pub outcome: &'static str,
    pub result: Value,
    pub error_code: &'static str,
}

impl Invocation {
    fn error(dispatched: bool, code: &'static str) -> Self {
        Self {
            outcome: if dispatched { "UNKNOWN" } else { "FAILED" },
            result: json!({"error": {"code": code}}),
            error_code: code,
        }
    }
}

pub(super) fn valid_origin(url: &Url) -> bool {
    matches!(url.scheme(), "http" | "https")
        && url.host_str().is_some()
        && url.username().is_empty()
        && url.password().is_none()
        && url.query().is_none()
        && url.fragment().is_none()
        && url.path() == "/"
}

fn validate_spec(spec: &CallSpec, allowed: &[Url]) -> Result<Url, &'static str> {
    if spec.kind != "mcp"
        || !SUPPORTED_VERSIONS.contains(&spec.protocol_version.as_str())
        || spec.capability_id.is_empty()
        || spec.capability_id.len() > 128
        || spec.capability_id.chars().any(char::is_control)
        || !spec.arguments.is_object()
        || serde_json::to_vec(&spec.arguments).map_or(true, |v| v.len() > MAX_ARGUMENT_BYTES)
        || spec.bearer_token.len() > 4096
        || spec
            .bearer_token
            .bytes()
            .any(|b| !(0x21..=0x7e).contains(&b))
        || spec.endpoint.len() > 2048
    {
        return Err("MCP_INVALID_CLAIM");
    }
    let url = Url::parse(&spec.endpoint).map_err(|_| "MCP_INVALID_ENDPOINT")?;
    if !matches!(url.scheme(), "http" | "https")
        || url.host_str().is_none()
        || !url.username().is_empty()
        || url.password().is_some()
        || url.query().is_some()
        || url.fragment().is_some()
        || !allowed.iter().any(|origin| origin.origin() == url.origin())
    {
        return Err("MCP_ENDPOINT_DENIED");
    }
    Ok(url)
}

fn denied_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => {
            let octets = v4.octets();
            v4.is_unspecified()
                || v4.is_link_local()
                || v4.is_multicast()
                || v4.is_broadcast()
                || octets[0] == 0
                || octets[0] >= 240
                || octets == [100, 100, 100, 200]
                || octets == [168, 63, 129, 16]
        }
        IpAddr::V6(v6) => {
            v6.is_unspecified()
                || v6.is_multicast()
                || v6.is_unicast_link_local()
                || v6.segments() == [0xfd00, 0x0ec2, 0, 0, 0, 0, 0, 0x0254]
                || v6.segments() == [0xfd20, 0x00ce, 0, 0, 0, 0, 0, 0x0254]
                || v6
                    .to_ipv4_mapped()
                    .is_some_and(|v4| denied_ip(IpAddr::V4(v4)))
        }
    }
}

async fn pinned_client(url: &Url) -> Result<Client, &'static str> {
    let host = url.host_str().ok_or("MCP_INVALID_ENDPOINT")?;
    // Resolve once, validate every address, then pin all HTTP requests to exactly
    // those IPs. A later DNS answer cannot redirect an approved name to metadata.
    let lookup_host = host.trim_start_matches('[').trim_end_matches(']');
    let addresses: Vec<SocketAddr> = tokio::net::lookup_host((
        lookup_host,
        url.port_or_known_default().ok_or("MCP_INVALID_ENDPOINT")?,
    ))
    .await
    .map_err(|_| "MCP_DNS_FAILED")?
    .collect();
    if addresses.is_empty()
        || addresses.len() > 16
        || addresses.iter().any(|address| denied_ip(address.ip()))
    {
        return Err("MCP_ADDRESS_DENIED");
    }
    Client::builder()
        .resolve_to_addrs(host, &addresses)
        .redirect(redirect::Policy::none())
        .retry(reqwest::retry::never())
        .no_proxy()
        .connect_timeout(Duration::from_secs(3))
        .timeout(Duration::from_secs(25))
        .user_agent("orchestrator-executor/0.1")
        .build()
        .map_err(|_| "MCP_TRANSPORT_FAILED")
}

pub(super) async fn invoke(spec: &CallSpec, allowed: &[Url], secrets: &[&str]) -> Invocation {
    let mut dispatched = false;
    let result = tokio::time::timeout(
        Duration::from_secs(30),
        exchange(spec, allowed, &mut dispatched),
    )
    .await;
    let mut invocation = match result {
        Ok(Ok(result)) => {
            if !valid_tool_result(&result) {
                Invocation::error(dispatched, "MCP_INVALID_RESULT")
            } else if serde_json::to_vec(&result).map_or(true, |v| v.len() > MAX_RESULT_BYTES) {
                Invocation::error(dispatched, "MCP_RESULT_TOO_LARGE")
            } else {
                let failed = result
                    .get("isError")
                    .and_then(Value::as_bool)
                    .unwrap_or(false);
                Invocation {
                    outcome: if failed { "FAILED" } else { "SUCCEEDED" },
                    result,
                    error_code: if failed { "MCP_TOOL_ERROR" } else { "" },
                }
            }
        }
        Ok(Err((definite, code))) => Invocation::error(dispatched && !definite, code),
        Err(_) => Invocation::error(dispatched, "MCP_DEADLINE_EXCEEDED"),
    };
    let mut all_secrets = secrets.to_vec();
    all_secrets.push(&spec.bearer_token);
    if contains_secret(&invocation.result, &all_secrets) {
        invocation = Invocation::error(dispatched, "MCP_RESULT_REDACTED");
    }
    invocation
}

fn valid_tool_result(value: &Value) -> bool {
    value.is_object()
        && !contains_secret(value, &["\0"])
        && value.get("content").is_some_and(Value::is_array)
        && value.get("structuredContent").is_none_or(Value::is_object)
        && value.get("isError").is_none_or(Value::is_boolean)
}

pub(super) fn contains_secret(value: &Value, secrets: &[&str]) -> bool {
    let sensitive = |text: &str| {
        secrets
            .iter()
            .any(|secret| !secret.is_empty() && text.contains(secret))
    };
    match value {
        Value::String(text) => sensitive(text),
        Value::Array(values) => values.iter().any(|v| contains_secret(v, secrets)),
        Value::Object(values) => values
            .iter()
            .any(|(key, value)| sensitive(key) || contains_secret(value, secrets)),
        _ => false,
    }
}

// Error bool means the server definitively rejected the invocation; false means
// the outcome may be ambiguous if tools/call has already been transmitted.
type McpError = (bool, &'static str);

async fn exchange(
    spec: &CallSpec,
    allowed: &[Url],
    dispatched: &mut bool,
) -> Result<Value, McpError> {
    let url = validate_spec(spec, allowed).map_err(|code| (false, code))?;
    let client = pinned_client(&url).await.map_err(|code| (false, code))?;
    let mut session = None;
    let result = async {
        let response = request(&client, &url, spec, None, Method::POST)
            .json(&json!({
                "jsonrpc": "2.0", "id": 1, "method": "initialize",
                "params": {"protocolVersion": spec.protocol_version, "capabilities": {},
                    "clientInfo": {"name": "orchestrator-executor", "version": "0.1.0"}}
            }))
            .send()
            .await
            .map_err(|_| (false, "MCP_INITIALIZE_FAILED"))?;
        if let Some(value) = response.headers().get("mcp-session-id") {
            let value = value.to_str().map_err(|_| (false, "MCP_INVALID_SESSION"))?;
            if value.is_empty()
                || value.len() > 512
                || !value.bytes().all(|b| (0x21..=0x7e).contains(&b))
            {
                return Err((false, "MCP_INVALID_SESSION"));
            }
            session = Some(value.to_owned());
        }
        let initialized = rpc_response(response, 1).await?;
        if initialized.get("protocolVersion").and_then(Value::as_str)
            != Some(&spec.protocol_version)
            || !initialized
                .get("capabilities")
                .and_then(|c| c.get("tools"))
                .is_some_and(Value::is_object)
        {
            return Err((false, "MCP_UNSUPPORTED_CAPABILITIES"));
        }
        let response = request(&client, &url, spec, session.as_deref(), Method::POST)
            .json(&json!({"jsonrpc": "2.0", "method": "notifications/initialized"}))
            .send()
            .await
            .map_err(|_| (false, "MCP_INITIALIZED_FAILED"))?;
        if response.status() != reqwest::StatusCode::ACCEPTED {
            return Err((false, "MCP_INITIALIZED_REJECTED"));
        }
        drop(response);
        *dispatched = true;
        let response = request(&client, &url, spec, session.as_deref(), Method::POST)
            .json(&json!({"jsonrpc": "2.0", "id": 2, "method": "tools/call",
                "params": {"name": spec.capability_id, "arguments": spec.arguments}}))
            .send()
            .await
            .map_err(|_| (false, "MCP_CALL_INTERRUPTED"))?;
        rpc_response(response, 2).await
    }
    .await;
    if session.is_some() {
        // Cleanup never changes the known business result and cannot retry a call.
        let _ = request(&client, &url, spec, session.as_deref(), Method::DELETE)
            .timeout(Duration::from_secs(1))
            .send()
            .await;
    }
    result
}

fn request(
    client: &Client,
    url: &Url,
    spec: &CallSpec,
    session: Option<&str>,
    method: Method,
) -> reqwest::RequestBuilder {
    let mut request = client
        .request(method, url.clone())
        .header(header::ACCEPT, "application/json, text/event-stream")
        .header("MCP-Protocol-Version", &spec.protocol_version);
    if !spec.bearer_token.is_empty() {
        request = request.bearer_auth(&spec.bearer_token);
    }
    if let Some(session) = session {
        request = request.header("MCP-Session-Id", session);
    }
    request
}

async fn rpc_response(mut response: Response, id: u64) -> Result<Value, McpError> {
    if !response.status().is_success() {
        // An HTTP error may come from an intermediary after the upstream tool
        // started (for example 408/504). Only a valid JSON-RPC error proves a
        // protocol rejection; HTTP status alone never proves no side effect.
        return Err((false, "MCP_HTTP_REJECTED"));
    }
    let content_type = response
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("")
        .split(';')
        .next()
        .unwrap_or("")
        .trim();
    let sse = match content_type {
        "application/json" => false,
        "text/event-stream" => true,
        _ => return Err((false, "MCP_INVALID_CONTENT_TYPE")),
    };
    if response
        .content_length()
        .is_some_and(|n| n > MAX_WIRE_BYTES as u64)
    {
        return Err((false, "MCP_RESPONSE_TOO_LARGE"));
    }
    let mut bytes = Vec::new();
    let mut offset = 0;
    let mut data = Vec::new();
    let mut messages = 0;
    while let Some(chunk) = response
        .chunk()
        .await
        .map_err(|_| (false, "MCP_RESPONSE_INTERRUPTED"))?
    {
        if chunk.len() > MAX_WIRE_BYTES.saturating_sub(bytes.len()) {
            return Err((false, "MCP_RESPONSE_TOO_LARGE"));
        }
        bytes.extend_from_slice(&chunk);
        if sse {
            // Process complete lines incrementally so a server that keeps its SSE
            // stream open after its answer cannot hold the operation indefinitely.
            while let Some(end) = bytes[offset..].iter().position(|b| *b == b'\n') {
                let line = &bytes[offset..offset + end];
                offset += end + 1;
                let line = line.strip_suffix(b"\r").unwrap_or(line);
                if line.is_empty() {
                    if data.is_empty() {
                        continue;
                    }
                    messages += 1;
                    if messages > 32 {
                        return Err((false, "MCP_TOO_MANY_MESSAGES"));
                    }
                    let value: Value =
                        serde_json::from_slice(&data).map_err(|_| (false, "MCP_INVALID_JSON"))?;
                    data.clear();
                    if value.get("id") == Some(&json!(id)) {
                        return rpc_value(value, id);
                    }
                    // Ignore bounded notifications, but never service a server request.
                    if value.get("jsonrpc") != Some(&json!("2.0"))
                        || value.get("id").is_some()
                        || !value.get("method").is_some_and(Value::is_string)
                    {
                        return Err((false, "MCP_UNEXPECTED_MESSAGE"));
                    }
                } else if let Some(value) = line.strip_prefix(b"data:") {
                    if !data.is_empty() {
                        data.push(b'\n');
                    }
                    data.extend_from_slice(value.strip_prefix(b" ").unwrap_or(value));
                }
            }
        }
    }
    if sse {
        return Err((false, "MCP_RESPONSE_INTERRUPTED"));
    }
    let value = serde_json::from_slice(&bytes).map_err(|_| (false, "MCP_INVALID_JSON"))?;
    rpc_value(value, id)
}

fn rpc_value(value: Value, id: u64) -> Result<Value, McpError> {
    if value.get("jsonrpc") != Some(&json!("2.0")) || value.get("id") != Some(&json!(id)) {
        return Err((false, "MCP_INVALID_RESPONSE"));
    }
    if value.get("error").is_some() {
        if value.get("result").is_some()
            || !value["error"].is_object()
            || !value["error"]["code"].is_i64()
            || !value["error"]["message"].is_string()
        {
            return Err((false, "MCP_INVALID_RESPONSE"));
        }
        return Err((true, "MCP_RPC_REJECTED"));
    }
    value
        .get("result")
        .filter(|result| result.is_object())
        .cloned()
        .ok_or((false, "MCP_INVALID_RESPONSE"))
}

#[cfg(test)]
mod tests;
