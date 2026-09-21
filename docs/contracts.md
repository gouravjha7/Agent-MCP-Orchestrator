# Contracts and API

These are target platform contracts, not an implemented SDK. The narrower local API is specified in the [runtime contract](../contracts/runtime-v1.md). Version language-neutral JSON Schemas for domain documents and Protobuf definitions for internal RPC. Go, Python/Pydantic, and Rust implement or generate bindings against these contracts and pass the same compatibility fixtures. Publish OpenAPI for the Go HTTP API. Pydantic is the Python validator, not the universal wire format. Pin tested dependency versions; the platform's contract version is independent of framework versions.

## Identity and versioning

Every persisted object and message carries `schema_version` and server-derived `tenant_id`. Public IDs are opaque and confer no access. Every execution object also carries `run_id`, `trace_id`, and, when applicable, `parent_run_id`, `node_id`, `iteration`, and `operation_id`.

Distinguish these identities:

| Identity | Meaning |
| --- | --- |
| `session_id` | Conversation container spanning multiple runs |
| `run_id` | One logical workflow execution, stable across engine history rollover |
| `engine_execution_id` | One backend execution segment; an internal implementation detail |
| `invocation_id` | One agent-node invocation within a run |
| `turn_id` | One committed model decision within an invocation |
| `operation_id` | One logical model/tool action across transport and worker attempts |
| `attempt_id` | One execution attempt, separately accounted and observable |
| `command_id` | Deduplication identity for start, cancel, input, or approval delivery |
| `event_id` / `sequence` | Stable domain event identity and per-run committed order |

Definitions use an immutable `(kind, name, version)` key and content digest. A run resolves a bundle of definitions before admission. Changing an existing version is rejected; a new version creates a new digest. The bundle includes prompts, schemas, skill text, tool mappings, policy baseline, model route, and executable adapter image/version.

Configure Python input models with `extra='forbid'` to reject unknown fields; this is an explicit choice, not Pydantic's default. Configure equivalent rejection in Go/Rust command validation against schemas with `additionalProperties: false`. Use strict validation for IDs, enums, limits, and authorization-related values. Business validation follows structural validation. Store money as decimal values with a currency and pricing version, never binary floats. For inbound JSON, explicitly validate encoded timestamps and durations; strict mode is not an authorization mechanism. See [Pydantic strict validation](https://pydantic.dev/docs/validation/latest/concepts/strict_mode/).

Commands reject unsupported major contract versions. Event consumers tolerate additive fields and unknown event types while preserving cursors. Persisted historical payloads require explicit versioned readers or migrations; do not deserialize old history using an incompatible model.

## Definition contracts

| Object | Required content | Validation beyond schema |
| --- | --- | --- |
| `AgentDefinition` | Name/version, instruction reference, model route, input/model-output/node-output schemas, artifact output mapping, allowed tools, approved skills, limits | Tools exist, output mappings are typed, tool/model capabilities match, delegation is bounded |
| `WorkflowDefinition` | Name/version, input/output schemas, entry node, node graph, bindings, policy reference, limits | Reachability, reference/type compatibility, permitted edges, explicit joins and bounded loops |
| `ToolDefinition` | Qualified ID/version, argument/result schema, adapter reference, effect class, timeout, retry class, secret references | Adapter identity, allowed destinations, idempotency/reconciliation capabilities, execution isolation |
| `SkillDefinition` | Name/version, immutable instruction content, applicability metadata, declared capability requirements | Cannot grant authority or register executable hooks itself |
| `PolicyDefinition` | Policy version, resource scopes, deny/allow/approval rules, approver roles, quota ceilings | Organization restrictions cannot be relaxed by lower scopes |
| `ModelRoute` | Provider/model choices, capabilities, allowed fallback order, residency rules, attempt limits | Exact provider identifiers exist and each choice satisfies data-access policy |

Roles and descriptions explain purpose. They do not imply permission. A tool's registered effect class comes from trusted configuration and adapter review, not an LLM or an untrusted MCP annotation.

Configuration resolves organization → project → agent → request for ordinary defaults. Permissions use intersection and deny precedence; numeric limits use the most restrictive applicable ceiling. Secrets are references resolved at execution time. The resolved bundle is persisted, while emergency revocation and stricter current policy are rechecked on new dispatch.

## Workflow representation

Use a small declarative graph with typed nodes: `agent`, `tool`, `transform`, `branch`, `parallel`, `loop`, `human_input`, `child_workflow`, and `end`. The first example uses only agent, tool, branch, and end nodes. This is an authoring format compiled initially into a Go Temporal workflow interpreter, not dynamically generated code. Other engines require their own interpreter/adapter and must declare supported node semantics.

- An ordinary node has one `next` edge. Branch nodes select exactly one of `on_true` and `on_false`. End nodes have no outgoing edge.
- A parallel node declares child branches, a maximum concurrency, and an explicit join/merge policy. Merge handlers are versioned, registered pure functions.
- A loop has a declared condition and hard iteration bound. Reject raw graph cycles; iterations occur only inside that construct.
- Inputs use literals or restricted JSON Pointer bindings to run input or a prior node's output. Arbitrary Python, Jinja evaluation, imports, filesystem access, and shell substitution are not supported in definitions.
- Validate that every referenced output exists on every incoming path where it is used. Unknown routes, missing inputs, unresolved registry references, and incompatible schema bindings fail admission.
- Transform nodes reference registered code. Untrusted user code uses an isolated tool, never a control-process transform.

The [example workflow](../examples/research-and-publish.json) assumes these registered contracts:

| Registry reference | Shape or responsibility |
| --- | --- |
| `schema:research-request@1` | `{topic: string, destination: string}` with tenant-authorized destination |
| `schema:publication-result@1` | Discriminated result: `{status: published, publication_id: string}` or `{status: revision_required, feedback_artifact_id: string}` |
| `agent:researcher@1` | Input topic; model returns validated report content; platform materializes node output `{report_artifact_id: string}`; read-only research tools |
| `agent:reviewer@1` | Input topic and report artifact; model returns acceptance and feedback content; platform materializes `{accepted: boolean, feedback_artifact_id: string}`; no business write tools |
| `tool:knowledge-base/publish@1` | Inputs destination and immutable report artifact; output `{publication_id: string}`; idempotent write adapter |
| `policy:team-research@1` | Default deny; permits registered reads; publishing requires scoped human approval |

`value` denotes a literal. `from` is either `run_input` or `node_output`; `node_id` is required for the latter. `pointer` is a JSON Pointer, with an empty pointer selecting the whole object. Bindings resolve to values before proposal validation and approval hashing. The example contains no real destination, secret, model identifier, or deployed agent.

Artifact output mappings are declared by the pinned agent definition. After validating model output, a platform activity stores designated content and constructs the node result with server-issued artifact IDs. This idempotent storage step completes before a successor starts. Models cannot invent artifact IDs or grant access to them; passing an existing reference requires an ownership/access check.

## Execution contracts

`RunRequest` contains a workflow reference, typed input, optional session ID and expected session version, and client correlation metadata. Tenant identity, permissions, adapter identities, and secret values are not client-controlled fields. Deployment policy selects an approved `backend_ref` at admission; an optional client preference cannot select arbitrary endpoints or bypass backend capability checks. Persist the backend type, registered deployment reference, adapter version, and eventual engine handle. This binding cannot change during the run.

`RunContext` contains server-derived actor/tenant identity, resolved bundle digest, inherited capability scope, deadline, budget handle, trace linkage, and authorized artifact references. Agents receive only the subset needed for their task.

`TurnResult` has a common envelope containing invocation ID, turn ID, logical operation ID, committed history reference, and a usage receipt covering all physical attempt receipts. These fields apply to every variant, including delegation and requests for input. Its decision is a discriminated union:

| Variant | Required fields | Next action |
| --- | --- | --- |
| `final` | Output schema reference, validated result | Validate business completion conditions and materialize declared artifacts |
| `tool_requests` | Ordered call IDs, qualified tools, arguments | Validate each call, then policy/approval/dispatch |
| `delegate_requests` | Child definition, typed input, requested capabilities and budget | Intersect authority, reserve budget, start child |
| `needs_input` | Structured question/input schema, expiry | Persist request and enter durable wait |

Tool proposals have no credentials and carry no self-asserted approval. Persist the provider/SDK message history and call IDs server-side to reconstruct the continuation. Untrusted clients cannot inject tool results or replace the history reference.

`ToolRequest` contains operation identity, pinned tool reference, canonical arguments and their hash, input artifact digests, target scope, policy decision reference, optional approval reference, deadline, and execution preconditions. Inject credentials only inside the trusted adapter process.

`ToolReceipt` contains logical operation and attempt IDs, `succeeded | failed | unknown_outcome`, external operation ID if available, sanitized result or artifact reference, timing, usage, and structured error classification. A remote timeout after possible dispatch is `unknown_outcome`, not evidence of failure.

`ApprovalRecord` contains request identity, action hash, exact readable action preview, tenant/run/operation, resource preconditions, policy/version context, required approver scope, expiry, actor decision, and decision time. States are `pending`, `approved`, `denied`, `expired`, and `revoked`. Decisions and state changes are append-audited. A claimed role in a request body is ignored.

`BudgetReservation` associates run, optional child, operation, and attempt with reserved currency/tokens/concurrency. Requests reserve worst-case allowed usage before calling a provider. Settlement uses observed usage; uncertain attempts keep a conservative charge/reservation. Reconciliation is explicit and cannot silently release an unresolved charge.

## Adapter interfaces

The following signatures describe responsibilities; they are not executable APIs:

```text
AgentAdapter.propose(context_manifest, history_ref, agent_ref, budget_handle)
    -> TurnResult

ToolGateway.prepare(proposal, execution_context)
    -> AuthorizedOperation | ApprovalRequired | Denied

ToolGateway.execute(authorized_operation, attempt_id)
    -> ToolReceipt

ToolAdapter.lookup_outcome(operation_id, external_reference)
    -> ToolReceipt | StillUnknown

RemoteAgentAdapter.submit(task, submission_id)
    -> DurableTaskHandle
RemoteAgentAdapter.status(handle) -> TaskStatus
RemoteAgentAdapter.cancel(handle) -> CancellationReceipt
```

Every adapter declares whether it supports typed outputs, streaming, external tool deferral, cancellation, idempotent submission, status lookup, and usage reporting. Admission rejects an adapter that cannot satisfy a workflow requirement. A compatibility adapter cannot hide autonomous writes behind an apparently read-only call.

## API surface

All routes authenticate and authorize the specific object and tenant. Endpoints below are a proposed `/v1` API. Run creation, approval decisions, external input, and cancellation accept an `Idempotency-Key`. Scope it to tenant, authenticated caller, method, and resource; compare a canonical request hash and return `409` for key reuse with different content.

| Method and route | Behavior |
| --- | --- |
| `POST /definitions/{kind}` | Validate and register an immutable version; privileged operation |
| `GET /definitions/{kind}/{name}/versions/{version}` | Read an authorized definition and digest |
| `POST /sessions` | Create a conversation container |
| `POST /runs` | Atomically persist admission and start command; return `202`, run ID, and status/events links |
| `GET /runs/{run_id}` | Return projected status, typed result reference, state version, projection timestamp, and unresolved effect count |
| `GET /runs/{run_id}/events` | SSE domain events; resume with `Last-Event-ID` |
| `POST /runs/{run_id}/cancel` | Atomically persist cancellation command and dispatch fence; return `202` and command receipt |
| `POST /runs/{run_id}/inputs/{input_id}` | Validate requested input and persist a resume command |
| `GET /runs/{run_id}/approvals` | List exact proposed actions visible to this actor |
| `POST /approvals/{approval_id}/decision` | Commit authenticated approve/deny decision; return `202` and command receipt |
| `GET /commands/{command_id}` | Distinguish command persisted, delivered, applied, rejected, or expired |
| `GET /artifacts/{artifact_id}` | Authorize access and serve/redirect to content with a short-lived URL |
| `POST /operations/{operation_id}/reconciliations` | Privileged, audited resolution backed by external evidence; never implies automatic redispatch |

For a session, allow one active history-mutating run at a time in the first release. Admission atomically claims its slot and checks `expected_session_version`. A conflicting concurrent submission returns `409`. Parallel child branches have separate histories and merge explicit results. Stale session locks are reconciled against durable run state; they are not released solely because a worker heartbeat expired.

Use `401` for unauthenticated requests; conceal inaccessible object existence consistently; `409` for version/idempotency conflicts; `422` for invalid definitions or input; `429` for admission limits; and `503` when admission cannot be durably persisted. A `202` means the command is stored, not that the action is approved, dispatched, or completed. Duplicate retries return the original receipt.

## Domain events

Example event envelope:

```json
{
  "schema_version": "1",
  "event_id": "evt_example_42",
  "tenant_id": "tenant_example",
  "run_id": "run_example",
  "sequence": 42,
  "type": "approval.requested",
  "occurred_at": "2026-09-21T17:00:00Z",
  "recorded_at": "2026-09-21T17:00:01Z",
  "trace_id": "trace_example",
  "payload": {
    "approval_id": "approval_example",
    "operation_id": "operation_example"
  }
}
```

Events include run admission/status, node completion, approval requests/decisions, tool outcomes, budget limits, and artifact availability. Keep payloads small; content lives behind authorized references. Scope sequences to one run and use `event_id` for deduplication. Branch attempt diagnostics may arrive out of order and carry separate attempt sequences; only coordinator-committed domain events drive the durable run stream.

Clients reconnect using committed cursors and tolerate duplicates. An expired cursor returns an explicit recovery response with a fresh snapshot/cursor; never silently skip history. Best-effort token deltas live on a separate presentation channel and cannot substitute for final result events.

## Minimum persistence model

| Table or collection | Important keys and rules |
| --- | --- |
| `definition_versions` | Unique tenant/kind/name/version; immutable content digest |
| `sessions` | Tenant/session, optimistic version, active run slot |
| `run_admissions`, `run_control` | Tenant/run, request hash, bundle digest, backend binding/version, engine handle, admission tombstone, dispatch fence |
| `commands`, `command_outbox` | Unique command ID; delivery/applied receipts; transactional insertion |
| `run_views`, `run_events` | Tenant/run, monotonic version/sequence; unique logical event ID |
| `model_operations`, `model_attempts` | Tenant/operation, immutable request manifest, atomic canonical result slot, attempt-level usage and provider receipts |
| `continuation_histories` | Tenant/invocation/turn, immutable authorized message-history reference and tool-call correlation |
| `tool_operations`, `tool_attempts` | Unique tenant/operation; immutable request hash; external receipts and ambiguity status |
| `approvals`, `approval_audit` | Tenant/approval, exact operation binding, compare-and-set decision |
| `budget_reservations`, `usage_entries` | Atomic quota accounting; immutable attempt receipts and reconciliations |
| `artifacts` | Tenant/artifact, storage key, digest, retention and access metadata |
| `idempotency_records` | Caller/resource/key scope, request hash, original receipt, documented retention |

Foreign keys include tenant identity where applicable. Index pending commands, approval expiry, unresolved effects, and run event cursors. Credentials stay in a secret store; only references belong in these tables. Migration scripts and constraints are implementation deliverables, not supplied in this design package.
