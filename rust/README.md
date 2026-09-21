# Bounded artifact executor

This Rust service implements the shared `Executor.Execute` gRPC contract for the
single registered `artifact.publish` tool. It accepts operation references, obtains
the exact approved bytes and S3 PUT URL from control, verifies the content hash,
uploads once, and obtains a durable completion receipt. The Go Temporal activity
bridge owns retries; the stable object key makes repeated identical PUTs idempotent.

There is no shell execution, arbitrary user URL fetching, code sandbox, or MCP
execution in this implementation. Rust is not itself an isolation boundary.

| Variable | Default / requirement |
| --- | --- |
| `CONTROL_URL` | `http://api:8080`; HTTP(S) origin only |
| `EXECUTOR_CONTROL_TOKEN` | Required; at least 16 bytes; private claim/complete credential |
| `EXECUTOR_TOKEN` | Required; at least 16 bytes; distinct gRPC bearer credential |
| `UPLOAD_ALLOWED_HOST` | `object-store:9000`; one exact lowercase hostname:port authority |
| `EXECUTOR_BIND` | `0.0.0.0:50051` |
| `HEALTH_BIND` | `0.0.0.0:8092`; private HTTP `/healthz` |

Content is limited to 32 KiB, decoded gRPC input/output to 4 KiB, signed URLs to
8 KiB, and control JSON responses to 256 KiB (including JSON escaping). There
are at most 32 active operations, a 30 second RPC deadline, 3 second connect
timeout, 10 second control HTTP timeout, and 15 second PUT timeout. Redirects
and environment-configured HTTP proxies are disabled. Logs exclude content,
credentials, and signed URLs. Private local HTTP is for the Compose network;
production requires authenticated/encrypted service transport and egress policy.

Build and test from the repository root:

```sh
docker build -f rust/Dockerfile --target test -t orchestrator-executor-test .
docker build -f rust/Dockerfile -t orchestrator-executor .
```

Dependencies are resolved in `Cargo.lock`. The container uses the pinned Rust
1.90.0 toolchain and generates Rust server bindings from the shared protobuf.
