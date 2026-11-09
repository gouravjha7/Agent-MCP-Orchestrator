# Local runtime implementation contract

This implements fixed `research-and-publish@1` and approved `capability-call@1` workflows, not yet the full declarative graph compiler. All public calls require `Authorization: Bearer ${ORCH_API_KEY}`. Development tenant is derived from that key. Internal control calls require `${CONTROL_TOKEN}`; executor claim/complete calls require `${EXECUTOR_CONTROL_TOKEN}`. Rust gRPC requires `${EXECUTOR_TOKEN}`. Gateway task persistence requires `${A2A_CONTROL_TOKEN}`. Tokens are distinct local credentials.

## Go Temporal workflow and activities

- Workflow registration: `ResearchPublishWorkflow`; workflow queue `workflow-go-v1`.
- Input JSON: `{ "run_id": "uuid", "topic": "text", "approval_timeout_seconds": 86400 }`.
- Python activity `agent.decide.v1` on `agent-python-v1`: input `{ "run_id": "uuid", "topic": "text", "turn_id": "research/0" }`; returns `{ "title": "text", "markdown": "text", "model_mode": "deterministic", "input_tokens": 0, "output_tokens": 0 }`.
- Go control activities on `control-go-v1`, Rust bridge on `tool-bridge-go-v1`.
- Approval signal `approval`: `{ "approved": true, "operation_id": "uuid", "action_digest": "sha256hex" }`.
- Status lifecycle: ACCEPTED, RUNNING, WAITING_APPROVAL, CANCEL_REQUESTED, CANCELLED, SUCCEEDED, FAILED, TIMED_OUT.
- Worker transitions via POST `/internal/runs/{run_id}/status` body `{ "status": "RUNNING", "error": "optional", "artifact_key": "optional" }`.
- Prepare publish via POST `/internal/runs/{run_id}/prepare` body equal to the Python result. Returns `{ "operation_id": "uuid", "action_digest": "hex", "artifact_key": "key", "content_sha256": "hex", "expires_at": "RFC3339 timestamp" }`. Control persists exact content, operation, approval, and WAITING_APPROVAL atomically. Repeated identical prepare returns the original response including its fixed deadline; changed content conflicts.
- Wait durably for matching approval or the absolute `expires_at` deadline. Retries and worker downtime cannot extend that deadline. On denial set FAILED. On timeout set TIMED_OUT. On approval call Rust Execute using the proto. The gateway independently verifies persisted approval at dispatch.
- On cancellation use disconnected workflow cleanup context to record CANCELLED; never override SUCCEEDED/FAILED terminal state. Main workflow catches activity failures and records FAILED unless cancelled. Bound activity retries (max 3), timeouts, and run execution deadline.
- Retry policies must not retry malformed inputs/auth denials. Workflow error details are sanitized before public persistence.
- Worker configuration: `TEMPORAL_ADDRESS=temporal:7233`, `TEMPORAL_NAMESPACE=default`, `CONTROL_URL=http://api:8080`, `CONTROL_TOKEN`, `EXECUTOR_ADDRESS=executor:50051`, `EXECUTOR_TOKEN`.

## Python model-turn persistence

An uncached attempt reads `GET /internal/discovery` using `CONTROL_TOKEN` with a three-second deadline. The model receives bounded, untrusted descriptions from the shared MCP/A2A catalog; no discovered tool or agent is invoked. Cached model results bypass discovery. The result shape is unchanged, and the Go agent activity has a 105-second start-to-close deadline.

POST `/internal/model-turns/reserve` body `{ "run_id": "uuid", "turn_id": "research/0", "attempt_id": "stable Temporal activity attempt identity" }`.
Response `{ "cached": false }` or `{ "cached": true, "result": <Python result> }`. HTTP 409 means cancelled/terminal; 429 means model request budget exhausted. Reserve before every actual model call. Activity retries use distinct attempt identity and consume limits unless a result was already committed.

POST `/internal/model-turns/commit` body `{ "run_id": "uuid", "turn_id": "research/0", "attempt_id": "identity", "result": <Python result> }`. Returns the canonical committed result directly. Requires an existing reserved attempt; first committed result wins. Never put secrets in the result. Markdown output limited to 32 KiB.

Default `MODEL_MODE=deterministic` must exercise PydanticAI with a deterministic test/function model and typed output; clearly label simulated content. Optional real provider via `MODEL_MODE=live`, `MODEL_NAME` and normal provider credentials; no live requests by default. All native business tools remain unavailable inside the model call. Limit to one provider request per reserved attempt (disable schema repair/retry loops). Python configuration also includes CONTROL_URL, CONTROL_TOKEN, TEMPORAL_ADDRESS, TEMPORAL_NAMESPACE.

## Rust bounded executor

The original `Execute` RPC supports `artifact.publish`: PUT exact approved bytes to a stable S3 object key. This is an idempotent, bounded operation. The separate `ExecuteCapability` RPC now supports approved registered MCP calls; its contract is below. No shell or untrusted code execution is enabled. MCP destinations additionally require the executor's `MCP_ALLOWED_ORIGINS` policy.

Executor authenticates gRPC bearer token and checks schema_version `1`. Execute calls POST `/internal/operations/{operation_id}/claim` with `{ "run_id": "uuid", "action_digest": "hex" }`, authenticated using EXECUTOR_CONTROL_TOKEN.

Claim response is `{ "state": "execute", "upload_url": "presigned S3 URL", "content": "markdown", "content_type": "text/markdown; charset=utf-8", "artifact_key": "key", "content_sha256": "hex" }`, or `{ "state": "completed", "artifact_key": "key", "content_sha256": "hex" }`. Control rechecks current cancellation fence, exact digest, approval and expiry before a new dispatch. A completed receipt may still be returned after cancellation. DISPATCHED claims can reissue the identical approved PUT because this one registered operation is idempotent.

Rust validates SHA-256 of content, PUTs only the control-issued URL with the exact Content-Type, then POSTs `/internal/operations/{operation_id}/complete` body `{ "run_id": "uuid", "action_digest": "hex", "content_sha256": "hex" }`. Control independently GETs the S3 object, verifies size/hash, then durably records completion. Returns `{ "artifact_key": "key", "content_sha256": "hex" }`. Execute returns proto status `SUCCEEDED` with those fields. Repeated Execute returns same receipt. No internal write retries; the Temporal bridge owns bounded retries.

Configuration: `CONTROL_URL`, `EXECUTOR_CONTROL_TOKEN`, `EXECUTOR_TOKEN`, `EXECUTOR_BIND=0.0.0.0:50051`, `HEALTH_BIND=0.0.0.0:8092`. Health endpoint `/healthz` is private. Runtime enforces RPC/body/output time limits and does not log presigned URLs/tokens/content.

## Approved capability execution

`POST /v1/capability-runs` takes an `Idempotency-Key` and `{ "registration_id": "uuid", "capability_id": "research_summary", "snapshot_digest": "sha256", "arguments": { "topic": "text" }, "approval_timeout_seconds": 86400 }`. It atomically creates a run, operation, exact-action approval, and Temporal start command. Matching duplicate input returns the same run; changed input conflicts. The service injects `operation_id` into arguments. Input is bounded to 32 KiB, MCP arguments are validated against the registered JSON Schema with external reference loading disabled, and A2A research input has a bounded topic contract.

`CapabilityWorkflow` waits on the existing approval signal and fixed absolute deadline. It then calls `capability.execute.v1`. Cancellation blocks new dispatch. Go rechecks registration health, enablement, snapshot/generation, approval, expiry, and the run cancellation fence. A live discovery probe must match the approved snapshot before the dispatch transaction commits.

For MCP, the Go activity calls Rust `ExecuteCapability(ExecuteRequest)`. Rust uses executor-authenticated `POST /internal/capability-operations/{operation}/claim` with `{run_id, action_digest}` to obtain either a stored receipt or one dispatch grant with endpoint, protocol, scoped bearer, tool name, and arguments. These secrets never enter workflow history. Rust initializes the MCP session and calls the tool once, then sends `/complete` with `{run_id, action_digest, outcome, result, error_code}`. Outcomes are `SUCCEEDED`, `FAILED`, or `UNKNOWN`. The response is `CapabilityResponse {operation_id,status,result_json}`. The tested n8n dialect is MCP `2025-11-25`; stateless modern MCP invocation is not enabled.

For A2A, the Go activity calls control-authenticated `/internal/capability-operations/{operation}/delegate`. Go sends a 0.3 JSON-RPC `message/send` to the registered gateway with the operation ID as message ID. A completed task yields a success receipt; an unknown gateway outcome stays `UNKNOWN`. The gateway owns a separate persisted task lifecycle through scoped `/internal/a2a/tasks` APIs, and supports authenticated `tasks/get` after restart. It can cancel tasks before dispatch; it cannot promise to stop a webhook after dispatch.

Every remote dispatch is admitted once. A lost response or interrupted dispatch does not grant a second remote call; it produces a stored receipt or visible uncertainty. A genuine late capability completion may resolve an unknown outcome and is retained after parent cancellation. The original artifact PUT retains its separate safe-retry behavior. Arbitrary remote business writes are not claimed to have exactly-once semantics.

Existing status/approve/deny/cancel/events routes operate on capability runs. `GET /v1/runs/{run_id}` includes `capability` with approved arguments, outcome, protocol result, and safe error code. Unknown outcomes cause the parent run to fail while remaining explicitly visible in the receipt. The artifact-download endpoint applies only to artifact-publication runs.

The supplied n8n workflows are deterministic fixtures. Approvals pin metadata and input, not the internal n8n graph; enforce immutable releases before relying on approvals for mutable business workflows. See the [n8n guide](../docs/n8n-integration.md) for Docker setup, execution, and limitations.

## Public API

- `GET /healthz`, `GET /readyz` unauthenticated health.
- `POST /v1/runs` with Idempotency-Key and `{ "topic": "text", "max_model_requests": 3, "approval_timeout_seconds": 86400 }`; defaults 3 and 86400. Returns 202 `{ "run_id", "status" }`; same key+content returns same run; changed content gives 409.
- `GET /v1/runs/{run_id}` returns run state/topic/model_requests/artifact_key/error plus optional `approval` containing `operation_id`, `action_digest`, `content_sha256`, `content`, `state`, `expires_at`.
- `POST /v1/runs/{run_id}/approval` with Idempotency-Key and `{ "approved": true, "operation_id": "uuid", "action_digest": "hex" }`. Approval decision and signal outbox committed together. Repeated same decision is idempotent; conflicting/stale decisions rejected.
- `POST /v1/runs/{run_id}/cancel` with Idempotency-Key, body `{}`. Atomically persist cancellation fence and cancellation outbox; stop new admission, preserve completed effects.
- `GET /v1/runs/{run_id}/events` returns durable JSON events ordered by sequence (SSE deferred).
- `GET /v1/runs/{run_id}/artifact` authorizes tenant and streams verified published S3 content through Go; no presigned internal hostname exposed to host client.

Go commits events and event outbox atomically, then publishes to AWS SQS with stable event_id. Duplicate deliveries are permitted; database events remain authoritative. PostgreSQL and S3 persist across application/worker restarts. Moto SQS/Secrets Manager emulator state is ephemeral and bootstrap recreates local resources after emulator restart. Local API keys are development identities, not production OIDC or IAM verification.
