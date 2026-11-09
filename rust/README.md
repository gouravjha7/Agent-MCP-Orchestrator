# Bounded artifact and MCP executor

This Rust service implements the shared `Executor.Execute` gRPC contract for the
single registered `artifact.publish` tool. It accepts operation references, obtains
the exact approved bytes and S3 PUT URL from control, verifies the content hash,
uploads once, and obtains a durable completion receipt. The Go Temporal activity
bridge owns retries; the stable object key makes repeated identical PUTs idempotent.

The additional `Executor.ExecuteCapability` RPC executes a registered MCP tool
after control grants an approved operation one dispatch attempt. It initializes
the MCP session, sends `notifications/initialized`, invokes `tools/call`, and
persists the result through control. Both JSON and SSE responses are supported.
The selected protocol version must be explicitly `2025-03-26`, `2025-06-18`, or
`2025-11-25`; a server negotiating another version fails before tool invocation.

Successful replays return the durable receipt. Tool errors and protocol rejections
are `FAILED`; ambiguous transport failures after dispatch are `UNKNOWN`. A lost
response or completion never triggers another tool call. Control must reconcile
an unknown attempt before further action. This provides at-most-one dispatch per
operation, not exactly-once execution by an external system.

There is no shell execution or code sandbox. Rust is not itself an isolation
boundary. Registered MCP endpoints are untrusted, and remote outputs remain data.

| Variable | Default / requirement |
| --- | --- |
| `CONTROL_URL` | `http://api:8080`; HTTP(S) origin only |
| `EXECUTOR_CONTROL_TOKEN` | Required; at least 16 bytes; private claim/complete credential |
| `EXECUTOR_TOKEN` | Required; at least 16 bytes; distinct gRPC bearer credential |
| `UPLOAD_ALLOWED_HOST` | `object-store:9000`; one exact lowercase hostname:port authority |
| `MCP_ALLOWED_ORIGINS` | `http://n8n:5678`; comma-separated exact HTTP(S) origins, at most 32; empty disables MCP dispatch |
| `EXECUTOR_BIND` | `0.0.0.0:50051` |
| `HEALTH_BIND` | `0.0.0.0:8092`; private HTTP `/healthz` |

Content is limited to 32 KiB, decoded gRPC input to 4 KiB, encoded output to 256 KiB, signed URLs to
8 KiB, and control JSON responses to 256 KiB (including JSON escaping). There
are at most 32 active artifact operations, a 30 second artifact RPC deadline, 3 second connect
timeout, 10 second control HTTP timeout, and 15 second PUT timeout. Redirects
and environment-configured HTTP proxies are disabled. Logs exclude content,
credentials, and signed URLs. Private local HTTP is for the Compose network;
production requires authenticated/encrypted service transport and egress policy.

MCP has a separate limit of eight concurrent operations, a 55 second RPC deadline,
and a 30 second exchange deadline. Arguments are limited to 64 KiB; wire responses
to 256 KiB; stored results to 120 KiB. SSE permits at most 32 messages and stops at
the matching response without waiting for the server to close the stream. No
server-initiated requests, automatic reconnect, or automatic request retry occur.
Session deletion is best effort with a one second timeout. Control calls retain
the ten second timeout. The gRPC server transport timeout is 60 seconds.

An approved origin does not bypass address validation: DNS results are validated
and pinned for the entire exchange, and metadata, link-local, multicast, and
reserved destinations are blocked. Explicitly approved private/loopback origins
support Docker and local testing. URL credentials, query strings, fragments,
redirects, and environment proxies are rejected or disabled. Bearer tokens are
sent only to that MCP endpoint, never reflected into persisted results. Results
containing an exact credential are replaced by a safe error code; this is not a
general-purpose DLP filter for transformed or derived secrets.

Build and test from the repository root:

```sh
docker build -f rust/Dockerfile --target test -t orchestrator-executor-test .
docker build -f rust/Dockerfile -t orchestrator-executor .
```

Dependencies are resolved in `Cargo.lock`. The container uses the pinned Rust
1.90.0 toolchain and generates Rust server bindings from the shared protobuf.
