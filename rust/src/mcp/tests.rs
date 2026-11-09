use super::*;

fn spec(endpoint: &str) -> CallSpec {
    CallSpec {
        kind: "mcp".into(),
        endpoint: endpoint.into(),
        protocol_version: "2025-11-25".into(),
        bearer_token: "mcp-test-secret".into(),
        capability_id: "summarize".into(),
        arguments: json!({"query": "hello"}),
    }
}

#[test]
fn endpoint_policy_requires_exact_origin_and_rejects_credential_confusion() {
    let allowed = vec![Url::parse("http://n8n:5678").unwrap()];
    assert!(validate_spec(&spec("http://n8n:5678/mcp/tools"), &allowed).is_ok());
    for endpoint in [
        "http://n8n:5679/mcp",
        "https://n8n:5678/mcp",
        "http://n8n.attacker:5678/mcp",
        "http://n8n:5678@attacker/mcp",
        "http://attacker@n8n:5678/mcp",
        "http://n8n:5678/mcp?token=secret",
        "http://n8n:5678/mcp#fragment",
        "file:///etc/passwd",
        "http://169.254.169.254/latest/meta-data/",
    ] {
        assert!(
            validate_spec(&spec(endpoint), &allowed).is_err(),
            "{endpoint}"
        );
    }
    assert!(validate_spec(&spec("http://n8n:5678/mcp"), &[]).is_err());
}

#[test]
fn approved_private_addresses_work_but_metadata_and_linklocal_never_do() {
    for ip in ["10.0.0.2", "172.18.0.4", "127.0.0.1", "::1", "fd00::2"] {
        assert!(!denied_ip(ip.parse().unwrap()), "{ip}");
    }
    for ip in [
        "0.0.0.0",
        "0.0.0.1",
        "169.254.169.254",
        "169.254.170.2",
        "100.100.100.200",
        "168.63.129.16",
        "224.0.0.1",
        "255.255.255.255",
        "240.0.0.1",
        "::",
        "fe80::1",
        "ff02::1",
        "fd00:ec2::254",
        "fd20:ce::254",
        "::ffff:169.254.169.254",
    ] {
        assert!(denied_ip(ip.parse().unwrap()), "{ip}");
    }
}

#[test]
fn claims_are_bounded_and_protocol_versions_are_explicit() {
    let allowed = vec![Url::parse("http://n8n:5678").unwrap()];
    for version in SUPPORTED_VERSIONS {
        let mut input = spec("http://n8n:5678/mcp");
        input.protocol_version = version.into();
        assert!(validate_spec(&input, &allowed).is_ok());
    }
    let mut inputs = Vec::new();
    let mut input = spec("http://n8n:5678/mcp");
    input.protocol_version = "2026-07-28".into();
    inputs.push(input);
    let mut input = spec("http://n8n:5678/mcp");
    input.arguments = json!([]);
    inputs.push(input);
    let mut input = spec("http://n8n:5678/mcp");
    input.arguments = json!({"q": "x".repeat(MAX_ARGUMENT_BYTES)});
    inputs.push(input);
    let mut input = spec("http://n8n:5678/mcp");
    input.capability_id = "x".repeat(129);
    inputs.push(input);
    let mut input = spec("http://n8n:5678/mcp");
    input.bearer_token = "secret\nX-Injected: yes".into();
    inputs.push(input);
    for input in inputs {
        assert!(validate_spec(&input, &allowed).is_err());
    }
}

#[test]
fn rpc_errors_are_definite_but_malformed_responses_are_ambiguous() {
    assert_eq!(rpc_value(json!({"jsonrpc": "2.0", "id": 2, "error": {"code": -32602, "message": "untrusted secret"}}), 2).unwrap_err(), (true, "MCP_RPC_REJECTED"));
    for value in [
        json!({"jsonrpc": "2.0", "id": 3, "result": {}}),
        json!({"jsonrpc": "2.0", "id": 2, "result": [], "error": {}}),
        json!({"jsonrpc": "2.0", "id": 2, "error": "secret"}),
    ] {
        assert!(!rpc_value(value, 2).unwrap_err().0);
    }
}

#[test]
fn credentials_are_detected_in_nested_strings_and_keys() {
    assert!(contains_secret(
        &json!({"nested": [{"description": "echo Bearer secret-token"}]}),
        &["secret-token"]
    ));
    assert!(contains_secret(
        &json!({"secret-token": "data"}),
        &["secret-token"]
    ));
    assert!(!contains_secret(
        &json!({"content": [{"text": "ordinary output"}]}),
        &["secret-token", ""]
    ));
}

#[test]
fn tool_result_requires_content_and_typed_optional_fields() {
    assert!(valid_tool_result(
        &json!({"content": [], "structuredContent": {"ok": true}, "isError": false})
    ));
    for value in [
        json!({}),
        json!([]),
        json!({"content": {}}),
        json!({"content": [], "isError": "true"}),
        json!({"content": [], "structuredContent": []}),
        json!({"content": [{"type": "text", "text": "unsupported\0value"}]}),
        json!({"content": [], "structuredContent": {"key\0": "value"}}),
    ] {
        assert!(!valid_tool_result(&value));
    }
}

#[tokio::test]
async fn sse_returns_the_result_even_when_the_server_keeps_the_stream_open() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let server = tokio::spawn(async move {
        let (mut stream, _) = listener.accept().await.unwrap();
        let mut request = [0u8; 4096];
        let _ = stream.read(&mut request).await.unwrap();
        stream.write_all(b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n").await.unwrap();
        let body = "data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"λ🦀\"}]}}\r\n\r\n";
        // Split inside JSON and UTF-8 codepoints to exercise streaming assembly.
        for chunk in body.as_bytes().chunks(7) {
            let prefix = format!("{:x}\r\n", chunk.len());
            stream.write_all(prefix.as_bytes()).await.unwrap();
            stream.write_all(chunk).await.unwrap();
            stream.write_all(b"\r\n").await.unwrap();
        }
        std::future::pending::<()>().await;
    });
    let client = Client::builder().no_proxy().build().unwrap();
    let response = client
        .get(format!("http://{address}/mcp"))
        .send()
        .await
        .unwrap();
    let result = tokio::time::timeout(Duration::from_secs(2), rpc_response(response, 2))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(result["content"][0]["text"], "λ🦀");
    server.abort();
}

#[tokio::test]
async fn broken_response_body_is_ambiguous_and_is_not_reconnected() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let address = listener.local_addr().unwrap();
    let server = tokio::spawn(async move {
        let (mut stream, _) = listener.accept().await.unwrap();
        let mut request = [0u8; 4096];
        let _ = stream.read(&mut request).await.unwrap();
        stream.write_all(b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"partial\":").await.unwrap();
        stream.shutdown().await.unwrap();
    });
    let client = Client::builder()
        .no_proxy()
        .retry(reqwest::retry::never())
        .build()
        .unwrap();
    let response = client
        .get(format!("http://{address}/mcp"))
        .send()
        .await
        .unwrap();
    assert_eq!(
        rpc_response(response, 2).await.unwrap_err(),
        (false, "MCP_RESPONSE_INTERRUPTED")
    );
    server.await.unwrap();
}
