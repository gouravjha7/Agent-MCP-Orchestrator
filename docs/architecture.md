# Architecture proposal

Status: target architecture with a narrower local Docker implementation. Research checked 21 September 2026. See the [local AWS guide](local-aws.md) and [runtime contract](../contracts/runtime-v1.md) for implemented behavior. Service targets and broader capabilities below remain design choices to validate with representative workloads.

## Product boundary

The orchestrator accepts a versioned workflow and typed input, coordinates deterministic steps and bounded agent reasoning, executes permitted tools, pauses for people, and produces a typed result plus an auditable execution record.

The initial product is a self-hosted service for trusted teams. It supports interactive requests and background work lasting minutes to days. Go implements the control plane and workflow coordination, Python implements agent/model activities, and Rust implements the tool executor. Tenant-aware contracts are required immediately; public SaaS isolation remains a separate release gate. No cloud provider is assumed.

The first release supports single agents, sequential workflows, conditional routes, bounded parallel branches with explicit joins, and bounded child-agent delegation. Arbitrary self-modifying workflows, unrestricted agent societies, a visual workflow editor, active-active regions, and in-process execution of user-supplied Python are deferred.

## Architectural invariants

1. One durable engine owns the progress of each run. An SDK callback, API replica, or database projection cannot advance it independently.
2. Every external action crosses the same authorization and accounting boundary, including actions requested by another agent.
3. Definitions, model configuration, prompts, schemas, tool versions, and adapter versions are resolved and pinned when a run starts.
4. Every logical operation has a stable identity across attempts. Retry attempts never silently become new business operations.
5. Parallel branches return isolated results; explicit merge functions decide how state changes.
6. Every loop, child run, provider request, and tool call consumes shared, enforced limits.
7. Data validation, business validation, and authorization are separate decisions.
8. A lost external response can leave the outcome unknown. Unknown outcomes are represented and reconciled.

## Execution engine decision

**Choose Temporal as the first durable backend.** The platform owns workflow semantics and domain state; Temporal owns durable scheduling and execution history. The expected workload includes delayed approvals, remote tools, worker replacement, and child runs. This justifies a dedicated workflow service.

Temporal workflow code must remain deterministic; network calls, model inference, database reads, and tool execution belong in activities. A workflow replay uses recorded activity outcomes. Activity retries can execute external code again, so downstream idempotency remains necessary. These constraints follow Temporal's [architecture](https://github.com/temporalio/temporal/blob/main/docs/architecture/README.md) and [activity documentation](https://docs.temporal.io/activities).

The main cost is operating another stateful system and maintaining replay-compatible workflow code. Use a managed Temporal service if acceptable, or a supported self-hosted installation with its own persistence, backups, and operators. Application tables must not access Temporal's internal database schema.

**Restate is the next backend candidate** for the Go/Python/Rust design. DBOS is worth evaluating when minimizing separate orchestration infrastructure matters; Dapr Workflow is a candidate where Dapr is already operated. Backend support requires a separate execution adapter and qualification; each run pins its backend and engine handle. Details and current SDK caveats are in [durable backends](durable-backends.md).

**LangGraph remains a specialized alternative** if the first product is primarily an interactive graph application and its team accepts responsibility for dispatch, worker ownership, and surrounding service operations. It would replace Temporal as that run's execution owner, use a durable checkpointer, and require the same tool gateway. Its durability modes have different recovery properties; choose deliberately. See [LangGraph durable execution](https://docs.langchain.com/oss/python/langgraph/durable-execution).

Do not run both engines over the same nodes. An imported framework with its own runtime is a separately owned remote subrun with an idempotent submit operation and durable handle, or it is a bounded adapter without its own persistent scheduler.

## System components

Start with one repository containing a modular Go control plane and workflow worker, Python agent workers, and a Rust executor. These are explicit process and trust boundaries; avoid creating another service for every internal module. Go owns application database mutations for policy, budget, command, and operation records. Python and Rust workers use authenticated control APIs rather than separate implementations of those transactional rules. The [language architecture](polyglot-architecture.md) defines the execution path.

| Component | Owns | Contract |
| --- | --- | --- |
| API and identity | Authentication, tenant resolution, request validation, idempotent admission | Validated command; never executes tools in HTTP handlers |
| Definition registry | Immutable versions of agents, workflows, tools, skills, schemas, and policies | Resolved definition bundle plus digest |
| Definition compiler | Schema checking, binding validation, explicit joins/loops, limit checks | Immutable execution plan; cannot execute arbitrary config expressions |
| Workflow coordinator | Run state, dependencies, child lifecycles, waiting, retry schedules | Temporal workflow per logical run |
| Agent-turn adapter | Context preparation interface, model requests, typed decisions | A bounded `TurnResult`; no external business effects |
| Model gateway | Provider credentials, allowed model routes, request accounting, transport timeouts | Authorized provider attempt plus recorded usage |
| Tool gateway | Tool resolution, policy, approvals, operation ledger, dispatch | Authorized `ToolRequest` to `ToolReceipt` |
| Context service | Prompt assembly, retrieval, compaction, provenance | Versioned context manifest with tenant-filtered references |
| Approval service | Exact proposed actions, approver identity, expiry, revocation | Single decision tied to a logical operation |
| Budget service | Reservations, actual usage, conservative unknown usage, tenant quotas | Atomic reserve/settle operations |
| Event projector | Query views and resumable domain event stream | Idempotent ordered event append |
| Artifact service | Immutable blobs, hashes, access control, retention | Artifact IDs and short-lived authorized download links |
| Operations | Health, traces, metrics, audit export, incident controls | Observable service and controlled recovery |

## Two control loops

The **workflow loop** selects the next eligible node, waits for children, merges results, and handles durable timers and human input. Its control flow is deterministic.

The **agent loop** is bounded reasoning within an agent node. One model-turn activity returns `final`, `tool_requests`, `delegate_requests`, or `needs_input`. The workflow validates that result and decides what follows. An LLM can propose a plan; only the compiler and policy layer can admit its bounded execution.

PydanticAI implements the model-turn adapter using typed output and deferred external tools. Use a schema-only `ExternalToolset` and return `DeferredToolRequests`; supply completed external results through `DeferredToolResults.calls` with persisted message history on continuation. All business tools are deferred. Exclude inline resolvers and approval callbacks that execute tools inside inference. SDK continuation segments can have new SDK run IDs; platform invocation/turn IDs maintain correlation. Tool-specific argument validation occurs against the pinned registry schema. See [deferred tools](https://pydantic.dev/docs/ai/tools-toolsets/deferred-tools/).

The first implementation uses Go Temporal workflows scheduling named Python activities around these turns. PydanticAI's [TemporalDurability integration](https://pydantic.dev/docs/ai/capabilities/durable_execution/temporal/) is relevant to a separately owned Python workflow implementation; it is not needed inside the selected Go-coordinated model-turn activity. Any later adoption must preserve a single owner for progress and the same policy, effect, budget, and replay boundaries.

Provider output is nondeterministic. Persist the first committed turn result under a stable operation ID using an atomic commit-once result slot before returning from its activity. Overlapping attempts must return that canonical result and discard competing proposals. If a worker dies before committing a result, repeating inference can produce a different result and incur another charge. All attempts count; schema repair and provider fallback cannot bypass limits.

## Run lifecycle

```mermaid
stateDiagram-v2
    [*] --> ACCEPTED
    ACCEPTED --> QUEUED: durable start command delivered
    QUEUED --> RUNNING: execution begins
    RUNNING --> WAITING_APPROVAL: protected action proposed
    WAITING_APPROVAL --> RUNNING: valid decision processed
    RUNNING --> WAITING_INPUT: user information required
    WAITING_INPUT --> RUNNING: validated input delivered
    RUNNING --> WAITING_RECONCILIATION: external outcome unknown
    WAITING_RECONCILIATION --> RUNNING: receipt reconciled
    RUNNING --> SUCCEEDED: all required nodes complete
    RUNNING --> FAILED: unrecoverable error or exhausted limits
    WAITING_APPROVAL --> FAILED: required action rejected or expired
    WAITING_INPUT --> TIMED_OUT: deadline reached
    WAITING_RECONCILIATION --> FAILED: unresolved by deadline
    RUNNING --> TIMED_OUT: deadline reached
    RUNNING --> CANCEL_REQUESTED
    WAITING_APPROVAL --> CANCEL_REQUESTED
    WAITING_INPUT --> CANCEL_REQUESTED
    WAITING_RECONCILIATION --> CANCEL_REQUESTED
    ACCEPTED --> CANCEL_REQUESTED
    QUEUED --> CANCEL_REQUESTED
    CANCEL_REQUESTED --> CANCELLED: dispatch stopped and status recorded
    SUCCEEDED --> [*]
    FAILED --> [*]
    TIMED_OUT --> [*]
    CANCELLED --> [*]
```

The diagram shows the main paths. The deadline applies to every nonterminal state. Terminal states are immutable; an operator retry or rerun creates a linked run. Run status and effect status are separate: a cancelled or failed run may still have an external action awaiting reconciliation.

Approval denial fails a required step unless the pinned workflow explicitly defines a denial route. It must not cause a model to silently choose a different tool for the same denied effect. Waiting states release worker slots and use durable timers. Cancellation propagates to children and requests cancellation of active tools; it cannot reverse completed effects or guarantee that a remote request stopped.

The cancellation API atomically persists its command and a dispatch fence in the control database. Model/tool attempt admission and child admission check the applicable run/ancestor fence under the same locking protocol before committing dispatch intent. Operations admitted before the fence are already in flight and may still take effect. `202` acknowledges the fence and command; `CANCELLED` follows durable workflow processing and records outstanding effects. Late receipts update the effect ledger without reopening terminal run state.

Session history is a separate concept. A session can contain many runs; a run can contain many steps and child invocations. Session IDs, Temporal execution IDs, tool operation IDs, and trace IDs are not interchangeable. Initially, allow one active history-mutating run per session. Admission claims a session slot and snapshots its revision; final append uses a revision check. Conflicting submissions receive `409`. Parallel child branches have independent histories and merge explicit results.

## Example execution: research, review, publish

1. The API resolves identity, validates input and definitions, then commits an admission record and start-command outbox entry in one PostgreSQL transaction.
2. The dispatcher starts a workflow using a stable workflow ID derived from tenant and logical run ID, with duplicate/conflict rejection for running and completed executions. Re-delivery also consults the durable admission record; it does not start a second logical execution.
3. The workflow starts researcher and reviewer steps according to the pinned plan. The researcher can request only allowed read tools. The reviewer receives the research artifact and returns typed findings.
4. A deterministic route publishes only an accepted report. The publish step creates a proposed write with exact arguments, target, artifact digest, and logical operation ID.
5. Policy requires an authenticated approval. The workflow waits without holding a tool process or database transaction open.
6. Approval delivery resumes that exact operation. The gateway rechecks current authorization, expiry, revocation, and target preconditions before dispatch.
7. The tool adapter uses the same idempotency key for all safe retries. The receipt is stored durably, the workflow records completion, and query events make the result visible.

## Storage ownership and consistency

| Store | Authoritative for | Not authoritative for |
| --- | --- | --- |
| Temporal history | Execution progress, scheduled operations, accepted workflow messages, timers | Product search, external provider effects |
| PostgreSQL control tables | Definition versions, authenticated commands, approvals, budgets, tool ledger | Deciding the next workflow node independently |
| PostgreSQL run/event views | Durable user-facing events and last projected run state | Fresh execution state when the projection lags |
| Object store | Immutable content referenced by digest and tenant-scoped metadata | Permission checks based solely on possession of an ID |
| Optional cache | Disposable caches and wake-up hints | Run ownership, approval truth, durable quotas |

There is no atomic transaction spanning PostgreSQL, Temporal, and an arbitrary tool provider. Bridge each boundary explicitly:

- **Commands into Temporal:** persist a command and outbox entry atomically. Deliver using a stable command ID and workflow ID; deduplicate inside the workflow. Keep admission tombstones across the complete client/outbox redelivery window, independent of Temporal history retention. Never recreate an already started or terminal run. If start acknowledgement is uncertain and backend history has expired, quarantine the command for reconciliation instead of assuming no execution occurred. Linked reruns use new logical IDs.
- **Approval into Temporal:** the approval API commits an immutable decision and outbox entry. The workflow receives a decision reference; an activity reads and validates the record before the decision is applied. Duplicate delivery returns the recorded decision.
- **Events out of Temporal:** a projection activity atomically appends a domain event and updates the run view. Its logical event ID is stable and unique per run; a retry returns the existing append. Order committed domain events per run; parallel branch results are recorded through the parent coordinator. There is no global event ordering guarantee.
- **Blob and database:** upload immutable content before committing its reference. Hash-check reads; garbage-collect unreferenced uploads after a grace period. Never commit a reference to an incomplete upload.

Query APIs expose `state_version` and projection timestamps. A stale view cannot authorize an action. For an operation needing current workflow acceptance, use a workflow message with a receipt rather than assuming the dashboard status is current. Temporal distinguishes asynchronous Signals from acknowledged Updates in its [message passing documentation](https://docs.temporal.io/develop/python/workflows/message-passing).

## External effects and retry policy

The tool ledger records `PROPOSED → AUTHORIZED → DISPATCHED → SUCCEEDED | FAILED | UNKNOWN_OUTCOME`. `AUTHORIZED` requires a durable audit record before a consequential write leaves the gateway. Commit dispatch intent, attempt identity, and ownership checks before sending the external request. `DISPATCHED` therefore means dispatch may have happened; a crash between commit and send is conservatively ambiguous. Never treat that gap as proof that an unprotected write is safe to repeat.

Use a stable operation ID derived from tenant, logical run, node path, loop iteration, invocation ID, durable turn ordinal, and call index. Deterministic tool nodes use a fixed turn ordinal. A later agent turn can legitimately call the same tool again; retries of the same call retain their original identity. Bind the operation to canonical arguments and tool version. Reusing an ID with different arguments is a conflict. Store each attempt separately from its logical operation.

| Tool category | Retry rule |
| --- | --- |
| Read-only operation | Retry classified transient errors with bounded backoff and deadline |
| Write with documented provider idempotency | Reuse the same key and request hash; honor the provider's key retention window |
| Write with a reliable status lookup | On ambiguity, reconcile by external operation ID before considering another dispatch |
| Write without idempotency or status lookup | Do not automatically retry after dispatch may have occurred; mark unknown and require reconciliation |

A local unique row prevents duplicate local admission. It cannot prove that a remote effect happened once. An activity timeout also does not prove that an older worker stopped. Fence local ownership, prevent overlapping dispatch, and use provider-side idempotency where available; a local lease alone cannot fence an arbitrary remote service.

Compensation is an explicit business operation with its own permission check, idempotency key, and possible failure. It is not rollback. Maintain an operator queue for unresolved effects, including effects belonging to terminal runs.

The workflow/activity retry policy is the owner of platform retries. Disable adapter-level write retries; account for unavoidable transport/provider retry behavior. Model retries have their own bounded request allowance and are charged. A maximum-attempts setting on one layer must not multiply through hidden nested loops.

## Delegation, parallelism, and shared limits

A delegated task carries a typed input/output contract, allowed capabilities, deadline, parent reference, and reserved budget. Child permissions are the intersection of parent authority, child definition, tenant policy, and tool policy. Children cannot grant themselves additional tools or mint broader credentials.

Give each child an isolated agent instance and message history. A parent passes explicit input and artifact references, not its entire conversation by default. Handoffs are validated events, not name matching inside free text.

Parallel outputs are keyed by branch ID. The workflow uses an explicit merge mode: `all`, `any_success`, or a declared quorum. The first release implements `all` and `any_success`; cancellation of losing branches remains best effort. A merge cannot use nondeterministic completion order for a business decision unless that behavior is explicitly part of the contract.

Reserve tokens, maximum permitted request/response cost, and concurrency atomically in a shared ledger before each physical provider attempt. Additional retries require new attempt identities and new reservations; a logical operation reservation cannot cover multiple billable attempts. Request caps include repairs, retries, fallback, compaction, and children. Enforce tenant ceilings and run/child sub-budgets. A parent allocates child budget from its own allowance. Unknown provider charges retain a conservative reservation until settled. In-memory SDK usage counters are insufficient for distributed limits. Exact monetary ceilings require bounded provider billing terms; routes whose maximum charge cannot be bounded need an explicit spend-risk policy and cannot advertise a hard currency cap.

Starting defaults: 20 model requests per run, 40 tool proposals, 4 concurrent children, delegation depth 2, 2 schema-repair attempts included in the model request cap, 60 seconds per ordinary tool attempt, and a 30-minute active-work budget. Approval waits have a separate 24-hour expiry and count against the overall run deadline. Each workflow must explicitly declare cost and overall deadline limits; these example defaults are not provider guarantees.

Provider fallback follows a pinned route with explicit capability, data residency, and confidentiality constraints. Failover cannot send confidential context to an unapproved provider. Record the model identifier, prompt version, attempts, usage, pricing version, and fallback reason.

## Context, memory, and artifacts

Keep four stores conceptually separate: run state, conversation history, reusable memory, and binary/document artifacts. Start with transcript plus artifact retrieval; add vector memory only when a measured workload needs it.

Build each prompt from a versioned manifest of instructions, approved skills, bounded recent history, and tenant-filtered retrieved references. Apply access filters before retrieval results enter the prompt. Tool output, retrieved documents, and agent messages remain untrusted content; they cannot alter executable policy or grant permissions.

Compaction is a versioned model activity with source references. Persist the original transcript according to retention policy; summaries are not the audit record. Exclude credentials and internal reasoning traces from prompts, audit exports, and routine logs. Store concise observable decisions and receipts instead.

Artifacts are immutable and content-addressed within tenant-scoped metadata. A changed report produces a new artifact/version and requires a new approval for a write that uses it. Sensitive content can be encrypted with tenant-aware keys; delete expired blobs, retrieval indexes, and derived summaries together.

## Authorization, plugins, and MCP

Authenticate users with an existing OIDC provider and services with workload identities. Derive tenant from authenticated membership, never from an unverified request header. Enforce object access in APIs, database queries, object retrieval, event streams, caches, and tool dispatch. PostgreSQL row-level security can provide defense in depth; application roles must not bypass it.

Keep policy separate from agent instructions. Effective permissions are restrictive intersections; a project configuration cannot relax an organization deny. Validate policy-relevant data strictly. An approval is bound to tenant, run, operation, tool version, normalized arguments, target, artifact digests, approver scope, and expiry. Changed arguments invalidate it. Revocation and current access restrictions apply immediately before execution.

An approval authorizes a logical operation, including documented safe retries of that same operation. Atomically associate the approval with that operation in the ledger; a replay must not consume another approval or permit a different action. Reject stale resource versions using provider preconditions where supported.

The MCP adapter owns lifecycle negotiation, tool discovery, qualified names, schema snapshots, credential isolation, and output limits. Persist the qualified-to-model-facing name mapping for each run. A server changing its schema cannot silently change an approved operation. Required servers failing initialization fail their dependent step; optional servers can be marked unavailable and omitted before a turn.

Support standard `stdio` and Streamable HTTP. Legacy HTTP+SSE is an explicit compatibility option. Initialization has bounded timeouts, and reconnection must not silently re-execute an outstanding call. These transport distinctions are specified in the [MCP transport specification](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports).

Treat an MCP server as a separately trusted executor. It receives only scoped credentials and authorized calls; its tool descriptions are not policy. Enforce URL/redirect/DNS egress rules, token audience validation, and approved server identities. Do not pass upstream access tokens indiscriminately to downstream services. The [MCP security guidance](https://modelcontextprotocol.io/docs/2025-11-25/tutorials/security/security_best_practices) describes these risks.

Remote agents use a dedicated task protocol adapter, optionally A2A. MCP tool invocation does not by itself define remote agent task ownership, cancellation, or recovery. Such adapters must provide stable submission IDs, durable task handles, status lookup, and scoped access.

Skill files provide versioned instructions and examples. They cannot add tools or execute hooks without registration and authorization. Native plugins and hooks are trusted application code or run in an isolated worker; importing untrusted Python in the control process is prohibited.

For coding tools, use disposable workspaces, restricted filesystem mounts, non-root processes, CPU/memory/time limits, and controlled network egress. No host Docker socket, cloud instance credentials, or shared home directory. For mutually untrusted tenants, validate stronger VM or microVM isolation before enabling arbitrary code execution.

## Deployment and operations

Local development uses the same API, Temporal workflows, PostgreSQL, and an object-store emulator with smaller resource settings. A lightweight in-memory harness may help unit development, but it cannot demonstrate recovery behavior.

The first production deployment is a single region with redundant API replicas, replaceable workflow/activity workers, highly available PostgreSQL and Temporal persistence, encrypted object storage, a secrets manager, and a telemetry collector. Temporal and application databases may share an operated database service only with separate databases/roles and tested resource isolation; do not couple their schema migrations.

Use separate task queues and worker identities for Go workflows, Python inference activities, and Go tool-bridge activities. The bridge invokes the Rust executor over authenticated RPC; untrusted tool code runs in isolated jobs, never in the Go or Python workers. Enforce per-tenant concurrency and admission limits before expensive work. Autoscale on queue delay and active work, not CPU alone. Bound output sizes, model context, event payloads, artifact sizes, and event retention. SSE clients are backpressured and can reconnect from a persisted domain event cursor.

Add NATS JetStream only when durable event fanout or independent integration consumers are needed; an existing Kafka deployment can fill that role. Publish through an outbox and make consumers idempotent. The event system does not replace Temporal's activity queues or own workflow transitions. PostgreSQL remains authoritative for business control data, and the object store holds artifacts.

Token streaming is a best-effort presentation channel carrying attempt and sequence IDs. It is not durable workflow history. A failed attempt emits reset/invalidation; the final committed result is authoritative. Slow subscribers cannot block tools or grow unbounded buffers.

Use OpenTelemetry spans across API, workflow, activity, model, tool, and child boundaries. Metrics include queue age, active runs, unknown outcomes, retry rates, approval age, provider errors, token/cost reservations, and projection lag. Avoid tenant/run IDs as high-cardinality metric labels. Redact prompt and tool content by default.

Operational telemetry can use bounded asynchronous buffers and a documented drop policy. Security decisions and consequential tool dispatch require durable audit persistence. If the audit or budget store is unavailable, new protected dispatch pauses or fails closed; losing a diagnostics exporter alone must not stop ordinary work.

Deploy immutable worker versions. Replay recorded histories in CI, keep compatible old workers for active workflows, and use explicit version changes for control-flow alterations. Bound history growth with child workflows or continue-as-new, preserving logical IDs, budgets, processed command IDs, and outstanding approvals across the chain. See Temporal's [worker versioning guidance](https://docs.temporal.io/production-deployment/worker-deployments/worker-versioning).

Back up both execution history and application control data. Restore them as a coordinated recovery point; stop external writes until ledgers, commands, and external receipts are reconciled. Define artifact/history retention together so resumable runs never outlive required inputs or idempotency records. Release acceptance, reliability targets, and failure drills are specified in the [delivery plan](delivery-plan.md).
