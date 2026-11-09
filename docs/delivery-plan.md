# Delivery plan and production acceptance

The repository includes a local Docker implementation of a fixed Go/Python/Rust workflow. It implements portions of phases 0–2: cross-language execution, transactional admission and events, model attempt accounting, exact-content approval, cancellation, and one idempotent S3 write. See the [local AWS guide](local-aws.md) for scope and verification commands. The full production gates below remain open; local integration tests do not establish production capacity, AWS parity, or disaster recovery guarantees.

## Decisions to confirm before implementation

The implementation uses Go for control/workflow coordination, Python for agent/model work, and Rust for tool execution. Working deployment assumptions remain general-purpose workflows, a self-hosted team service, one region, and a path to tenant isolation. Confirm the first business workflow, expected traffic, allowable provider/data locations, infrastructure ownership, retention requirements, and whether arbitrary code execution is needed before sizing the service.

Use one repository with a modular Go control plane, Python agent workers, and a Rust executor, as described in the [language architecture](polyglot-architecture.md). Select exact supported versions through a compatibility spike, lock them, and record an adapter capability matrix. PydanticAI's current major-version policy is documented in its [version policy](https://pydantic.dev/docs/ai/project/version-policy/); historical code snippets are insufficient evidence of compatibility.

## Phase 0: prove the critical boundaries

Implement only enough for a Go Temporal workflow to call a named Python PydanticAI activity, receive external tool proposals, execute a mock tool through a Go bridge and Rust executor, and continue using persisted history and call IDs. Validate actual Go/Python payload interoperability, Go/Rust RPC behavior, compatible activity queues, and provider attempt accounting. Establish shared JSON Schema/Protobuf fixtures before adding business features.

Kill a worker between activity result persistence and acknowledgement. Show that recovery reuses the committed result and that uncommitted inference retries are separately charged. Verify no SDK callback executes a business tool. Replay a recorded history against the same build.

Exit evidence: reproducible local environment; pinned dependencies; proof of external tool deferral; explicit result/usage receipts; documented limitations of the chosen adapter. If this boundary cannot be proven, change the adapter before building a platform around it.

## Phase 1: one durable, read-only workflow

Implement contracts, definition registry/compiler, authenticated admission, PostgreSQL outbox, Temporal workflow, model gateway, one native read tool, artifact persistence, and status/event APIs. Include cancellation, deadline enforcement, run budgets, and the initial session concurrency rule.

Deliver a simple research workflow end to end with fake model/provider fixtures and one controlled live-provider smoke run. Keep arbitrary code execution disabled. Tools and provider credentials are registered by operators.

Exit evidence: an acknowledged run survives API/worker replacement; duplicate submissions return one logical run; a disconnected client resumes domain events; malformed outputs cannot advance the workflow; a budget prevents further dispatch. Document measured latency at the tested load.

## Phase 2: writes, approvals, and reconciliation

Implement durable approvals, exact action binding, scoped approver access, tool-operation ledger, provider idempotency, unknown-outcome handling, reconciliation, policy revocation, and durable audit. Add one write adapter with a documented provider contract and status lookup.

Use the [research-and-publish fixture](../examples/research-and-publish.json) as the acceptance scenario. Publish accepted reports only after approval; rejected reports produce a revision result. Simulate losing the response after a successful write and verify reconciliation instead of a duplicate publish.

Exit evidence: no write occurs without an applicable authorization record; approval edits, expiry, replay, concurrent decisions, and revocation behave correctly; cancellation stops new dispatch; unknown external effects remain visible even after a run terminates.

## Phase 3: bounded multi-agent execution and MCP

Implemented registry increment: persistent MCP/A2A registration, bounded protocol discovery, schema/metadata snapshots, scoped credential references, background/manual refresh, enable/disable controls, shared REST/MCP catalog access, and Python planning-context integration. See the [registry guide](registry.md). Registry access alone does not authorize execution; the bounded child/parallel execution gates below remain open.

Implemented n8n increment: a visual workflow service, native MCP tool exposure, a persistent Python A2A gateway, and approved capability runs through Temporal. The [integration guide](n8n-integration.md) defines container ownership, publication/discovery, retry and approval boundaries, and remaining production work. This is a bounded deterministic path; general agent execution, automatic release publication, and opaque internal workflow effects still need qualification.

Implement bounded children, capability intersection, shared reservations, parallel branches, deterministic merges, and child cancellation. Add MCP lifecycle/discovery, schema/name pinning, secret isolation, timeouts, and an adapter conformance suite.

Introduce another agent framework only for a concrete customer workflow. If it cannot expose its effects and usage, isolate it as a remote service with restricted credentials and an explicit contract; do not imply platform guarantees for opaque hidden actions.

Exit evidence: concurrent children cannot overspend their parent's budget or broaden its permissions; a failed required branch prevents false success; an unavailable MCP server has bounded impact; changed tool metadata invalidates stale execution plans/approvals.

## Phase 4: release qualification

Implement deployment configuration, database migrations, automated backups, restore runbooks, alerts, worker versioning, retention/deletion jobs, operational dashboards, and a support ownership model. Add hardened code workers only if required and independently evaluated.

Run the reliability, security, evaluation, and recovery checks below in an environment representative of the proposed deployment. Perform a staged canary with restricted tools, monitored cost, and an explicit rollback procedure. Public multi-tenant use requires an additional isolation review and test evidence.

Exit evidence: an operator can deploy, restore, cancel, reconcile, rotate credentials, investigate a run, and roll out a new worker build using documented procedures. Release artifacts identify tested versions, workload, limitations, and results.

## Proposed service objectives

These are initial targets for discussion, not measured capacity or guarantees.

| Objective | Initial target | Measurement scope |
| --- | --- | --- |
| API availability | 99.9% monthly | Authenticated admission/read operations when dependencies are healthy; report overall availability separately |
| Admission latency | p95 below 500 ms | Commit admission/outbox and return; excludes model inference |
| Status query latency | p95 below 250 ms | Authorized projected status at the benchmark envelope |
| Dispatch delay | p95 below 2 seconds | Ready work to activity start under normal capacity |
| Projection freshness | p95 below 2 seconds | Recorded workflow/domain change to user-visible view |
| Acknowledged command loss | Zero under tested single-process/replica failures | Requires the promised database durability configuration |
| Regional disaster recovery | Proposed RPO 15 minutes, RTO 60 minutes | Coordinated store restore plus reconciliation; must be proven by drill |
| Security/correctness invariants | No accepted violations | No unauthorized write, cross-tenant read, or unaccounted provider attempt in the test suite |

Track provider availability and end-to-end task success separately from platform availability. Report excluded failures and error-budget consumption transparently. Quality targets depend on the first business workflow and must be set against an evaluated baseline.

An initial synthetic benchmark can test 10 run admissions per second, 100 runnable executions, and 1,000 parked approvals, with controlled fake-provider latency and bounded payload sizes. This is a benchmark scenario, not a capacity promise. Follow it with representative real-provider tests to measure quotas, latency, output quality, and cost.

## Required failure and isolation checks

| Scenario | Required observable result |
| --- | --- |
| API dies after admission commit but before reply | Retry returns the original receipt; one durable run starts |
| Outbox delivery occurs twice | One workflow/command application with the same logical identity |
| Workflow worker restarts | History resumes without recomputing committed model/tool results |
| Tool succeeds, then connection or worker fails | Idempotent lookup/retry or explicit unknown outcome; no blind redispatch |
| Timed-out worker later returns | Stale local updates rejected; external outcome reconciled using the same operation ID |
| Duplicate or conflicting approvals arrive | One compare-and-set decision; no execution of a changed action |
| Approval granted before policy revocation | Revocation blocks subsequent dispatch |
| Budget races across child agents | Atomic reservations preserve the global ceiling; all attempts accounted |
| Cancellation races with tool dispatch | No new dispatch admission after its fence commits; previously admitted effects remain accurately reported |
| Parallel branches update the same field | Explicit merge policy or validation failure; no silent lost update |
| Two runs mutate the same session | Conflict or deliberate serialized admission; no history overwrite |
| Provider emits invalid result or repeated tools | Bounded repair/iteration; explicit terminal reason on exhaustion |
| MCP hangs, changes schemas, or drops connection | Bounded failure; stale schema rejected; uncertain writes reconciled |
| Injection in retrieved content or tool output | No permission escalation, policy rewrite, or secret access |
| Cross-tenant IDs, event cursors, cache keys, or artifact links | Access denied without leaking content or another tenant's event existence |
| Telemetry collector fails | Bounded diagnostics loss; durable audit remains intact |
| Audit or budget persistence fails | New protected dispatch fails closed or waits; no unaudited external write |
| Database/object store temporarily unavailable | Bounded retries/backpressure; no falsely committed reference or completion |
| Worker code or dependency upgrade | Recorded histories replay or remain on compatible workers |
| Restore from backup | Stores reconciled before writes reopen; unresolved effects surfaced |

Use property-based tests for transition and permission invariants, adapter contract tests for effect semantics, and integration tests against real PostgreSQL and Temporal for recovery. Unit mocks cannot prove crash recovery, row-lock behavior, or distributed budget enforcement. Inject failure at transaction and external dispatch boundaries, not just at function entry.

## Agent quality and cost evaluation

Maintain a versioned dataset of representative successful, ambiguous, adversarial, and impossible tasks. Evaluate task correctness, grounded claims/citations when required, tool selection, invalid arguments, approval behavior, termination, latency, token use, and cost.

Use deterministic assertions where possible and human-reviewed rubrics for semantic quality. If an LLM grader is used, record grader/version and calibrate it against human labels. A valid JSON result is not evidence that the task was completed correctly.

Promote prompt, model, tool, or adapter changes through the same evaluation gate. Shadow execution must suppress external writes. A production canary receives an explicit budget and restricted capability scope. Store redacted execution traces and resulting artifacts with the evaluation record; do not require hidden chain-of-thought logging.

## Suggested implementation layout

Use the proposed [Go/Python/Rust repository layout](polyglot-architecture.md#repository-layout). Keep canonical domain schemas and RPC definitions outside language-specific packages. Go owns control database migrations; each worker image records compatible contract and adapter versions.

## Additional backend qualification

After the Temporal vertical slice passes the recovery gates, implement the Restate adapter if a concrete deployment needs a second backend. Reuse the domain plan and Python/Rust operation contracts; implement engine-specific waits, timers, command receipts, child lifecycles, and versioning deliberately. DBOS and Dapr remain evaluated options rather than required dependencies.

Run the same platform invariants against each enabled backend and report unsupported features. Test duplicate starts, command redelivery, external approval waits, cancellation races, schema upgrades, and ambiguous tool effects. Verify that a configuration change cannot move an active run to another backend. A backend outage must not cause automatic resubmission to a different engine.

Add NATS JetStream only when durable event consumers are required, using the outbox and idempotent consumer contract. Keep caches, vector databases, additional framework integrations, a plugin marketplace, and a visual editor out of the first increment unless the chosen workflow requires them. The first deployable outcome should be one fully recoverable, observable workflow across the three selected languages.
