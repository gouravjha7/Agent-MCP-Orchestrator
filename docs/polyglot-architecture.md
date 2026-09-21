# Go, Python, and Rust architecture

Design revision: 21 September 2026. The language choice is a user requirement. Temporal is the implemented execution backend; other backends remain candidates described in [durable backends](durable-backends.md). A fixed workflow now runs locally across these language boundaries; see the [local AWS guide](local-aws.md) for its exact scope. The generic graph interpreter and broader capabilities below remain targets.

## Responsibility split

| Boundary | Language | Responsibility |
| --- | --- | --- |
| Public API and CLI | Go | Authentication, admission, definition management, approval/cancel commands, SSE, operational CLI |
| Business control modules | Go | Policy, budgets, command outbox, operation ledger, audit, artifact access, query views |
| Workflow coordinator | Go | Deterministic Temporal graph interpreter, timers, branching, joins, bounded child runs |
| Agent/model workers | Python | PydanticAI turns, Pydantic validation, retrieval, prompt construction, evaluation integrations |
| Tool-bridge activities | Go | Temporal activity lifecycle, calls to Rust, heartbeats, receipt lookup, cancellation forwarding |
| Executor | Rust | Native/MCP tool adapters, subprocess supervision, bounded output streaming, sandbox lifecycle |

Go owns application database mutation rules. Python and Rust request authorized operations through private control APIs, preserving one implementation of transactional budgets, approvals, and dispatch fences. They do not receive general database credentials.

Python owns AI-specific behavior because the chosen agent integrations live there. Rust owns the process/execution boundary; using Rust alone does not sandbox a tool. Separate containers or VM isolation, filesystem policy, and network controls remain necessary. Limit independent deployment units to these boundaries, with internal modules inside each service.

## Default execution path

```mermaid
flowchart TD
    U[Client] --> A[Go API and control modules]
    A --> P[(PostgreSQL control data and outbox)]
    A --> O[(Artifact object store)]
    P --> D[Go outbox dispatcher]
    D --> T[Temporal service]
    T --> W[Go workflow worker]
    W -->|Schedule named activity via Temporal| PY[Python agent activity worker]
    PY --> M[Model providers]
    PY -->|Reserve usage and commit result| A
    W -->|Schedule named activity via Temporal| B[Go tool-bridge activity worker]
    B -->|Authenticated RPC| R[Rust executor]
    R -->|Claim dispatch and record receipts| A
    R --> X[Native tools / MCP / isolated code jobs]
    P -.-> E[Optional event outbox publisher]
    E -.-> N[NATS JetStream or existing Kafka]
```

Workflow-to-worker arrows represent Temporal scheduling, not network calls from deterministic Go workflow code. Database, provider, and executor calls occur in activities or service handlers.

1. Go authenticates the request, compiles and validates the plan, binds the backend/version, and commits admission plus its outbox command.
2. A Go Temporal workflow schedules `agent.decide.v1` on a Python activity queue. Python assembles context, obtains an attempt budget, and returns a committed typed decision plus history and usage references.
3. Go validates proposals, persists approval requests if needed, and waits through Temporal. No Python activity stays alive for a human decision.
4. A Go tool-bridge activity invokes the Rust execution API with a stable operation/execution identity. Rust rechecks the dispatch claim through Go control before starting work.
5. Rust executes within its granted scope and commits the receipt through Go control. The bridge returns the canonical receipt to Temporal, which continues the graph.

The Go control API is a business authority; authenticated Python/Rust workers have narrow identities and operation scopes. Network access to an internal endpoint is not sufficient authorization. Required registry versions, current policy, cancellation fences, and approval bindings are validated when claiming dispatch.

## Temporal queues and SDK interoperability

| Queue | Pollers | Registration |
| --- | --- | --- |
| `workflow-go-v1` | Compatible Go workflow workers | Platform workflow interpreter |
| `agent-python-v1` | Compatible Python activity workers | `agent.decide.v1`, bounded context/model activities |
| `tool-bridge-go-v1` | Compatible Go activity workers | Tool execution bridge and reconciliation activities |
| `control-go-v1` | Compatible Go activity workers | Policy/approval lookups, projection, artifact/control operations |

These are proposed logical names; deployment-version routing is an additional explicit concern. Do not let workers with incompatible activity registrations poll the same activity queue. Temporal does not choose a worker based on source language or inspect which activity implementation a poller has. Its [task queue rules](https://docs.temporal.io/task-queue) define this behavior.

Go can invoke an activity by its registered name, allowing a Python worker to execute it when both agree on serialization. See [Go activity invocation](https://docs.temporal.io/develop/go/activities/execution). Maintain workflow code in Go; use Python for bounded activities. Each successful model decision is a durable boundary, so a retried activity cannot silently re-run an entire tool-using agent conversation.

The reviewed official [Temporal Rust changelog](https://temporal.io/changelog/product-area/rust-sdk) identifies its native SDK as Public Preview, announced May 7, 2026. A native Rust SDK exists. The initial design uses Rust over RPC so its production qualification does not depend on adopting that preview SDK. Revisit native Rust activities if the selected SDK release and its lifecycle meet project requirements.

## Wire contracts

Use two deliberately separated contract surfaces:

- **Domain documents:** versioned JSON Schema for definitions, commands, decisions, events, and tool arguments/results. Generate or implement Go, Python/Pydantic, and Rust types against one agreed schema subset, with shared positive and negative fixtures. Python-specific validators cannot silently alter a public schema.
- **Service RPC:** versioned Protobuf definitions for control and executor methods. Generate Go/Python/Rust clients and servers. Dynamic tool arguments are validated JSON bytes associated with a schema ID/digest; avoid converting large integers or decimal amounts through a generic floating-point map.

Use an agreed `json/plain` representation for initial Go↔Python Temporal activity payloads. Send ordinary schema-conforming envelopes; do not assume a Python class or Pydantic object is automatically compatible with a Go struct. Match field names, absent/null semantics, enum values, UTC timestamps, and decimal-string representations. Use explicit bounds for integer fields and string encodings where cross-language precision is uncertain. Reject duplicate JSON object keys at ingress before canonical hashing.

Keep large or sensitive content behind authorized artifact references. Any payload compression/encryption codec must be available and compatible in both SDKs and operational tooling. Confirm defaults against the pinned packages; see [Temporal data converters](https://docs.temporal.io/default-custom-data-converters) and [Python Pydantic support](https://github.com/temporalio/sdk-python#pydantic-support).

Go control computes canonical action hashes from validated input using a single versioned canonicalization rule. Python and Rust carry that hash and verify the bound operation; they do not independently hash arbitrary serialized maps and assume identical bytes. Claims include tenant, operation, tool version, argument digest, deadline, and scope. Server-side checks still govern revocation and cancellation.

## Rust execution protocol

Proposed methods, not implemented APIs:

```text
StartExecution(operation_id, execution_id, request_digest, request_ref)
    -> ExecutionHandle
GetExecution(execution_id)
    -> Pending | Running | ToolReceipt
CancelExecution(execution_id, command_id)
    -> CancellationReceipt
StreamExecution(execution_id, cursor)
    -> bounded progress events
```

Go allocates execution identity and persists admission in the tool ledger. Rust claims it through a control transaction that verifies policy/fences and records dispatch intent before execution. Duplicate starts with the same identity and digest return the existing handle. Different content under that identity is a conflict. A bridge retry first looks up the existing execution; it does not automatically create a new tool attempt.

A known, safely retryable failure may result in a new executor attempt under the same logical operation and provider idempotency key. Unknown outcomes require reconciliation. Persist acceptance and receipts before acknowledging them. The Rust process's memory is never the only record that work was accepted or completed.

For long jobs, the Go bridge heartbeats, polls or reconnects to the same execution, and forwards cancellation. After a worker or host loss, use the sandbox/job platform's durable identity to establish whether the previous process still exists. If its outcome is uncertain, report uncertainty. Lease expiry or an RPC timeout cannot prove an external effect stopped. [Temporal activity lifecycle](https://docs.temporal.io/activity-execution) explains timeout/retry and cooperative cancellation boundaries.

For multi-hour execution, evaluate asynchronous activity completion or a durable wait/callback pattern instead of holding an ordinary request open. Preserve the same stable IDs and cancellation semantics. Progress streaming is bounded and best effort; terminal receipts and domain events are durable.

## Backend independence

The Python agent implementation exposes a transport-independent bounded `propose` operation. Its first wrapper is a Temporal Python activity; add an authenticated RPC wrapper only when a second backend needs one. That avoids coupling PydanticAI to every workflow engine.

The Rust executor already uses an engine-independent protocol. A Restate Go coordinator can call the same Python/Rust services through its own durable step boundaries. Its adapter must still journal nondeterministic operations, use stable operation IDs, preserve policy checks, and pass the platform's recovery suite. Backend engines do not share replay histories.

## Repository layout

Proposed future layout:

```text
contracts/
  jsonschema/             # Canonical domain schemas
  proto/                  # Control and executor RPC definitions
  fixtures/               # Valid, invalid, and historical wire payloads
go/
  cmd/api/                # Public/private control APIs
  cmd/workflow-worker/    # Temporal workflow entry point
  cmd/activity-worker/    # Control and tool-bridge activities
  cmd/cli/                # Operator/developer CLI
  internal/control/      # Policy, budgets, admission, audit, repositories
  internal/backends/     # Temporal first; qualified alternatives later
python/
  src/orchestrator_agents/ # PydanticAI, context, evaluation, transport wrappers
rust/
  crates/executor/       # Execution protocol and process supervision
  crates/tool_adapters/  # Native tools and MCP adapters
migrations/              # Go-owned application database schema
deploy/                  # Local and selected production deployment
tests/integration/       # Cross-language, recovery, and isolation checks
```

## Additional release gates

Prove Go→Python→Go activity round trips and Go→Rust RPC behavior using actual pinned SDKs, including historical payloads, invalid commands, unknown fields, decimals, enums, and absent/null values. Test incompatible worker routing, retry after receipt loss, duplicate executor submission, and cancellation while an RPC is disconnected.

Test rolling upgrades independently for Go, Python, and Rust. Record all three build versions with each resolved execution bundle. In-flight work retains compatible handlers and schema readers. No new backend is enabled merely because its SDK compiles or its name appears in configuration.
