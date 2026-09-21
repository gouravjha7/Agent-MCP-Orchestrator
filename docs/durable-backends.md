# Durable backends and supporting storage

Status: backend comparison and target design. Sources checked 21 September 2026. Temporal now powers the [local Docker implementation](local-aws.md); other engine adapters remain unimplemented. Listing another engine here does not adopt it.

## Recommended choices

Keep **Temporal as the default execution engine** and qualify **Restate as the next optional backend**. Consider **DBOS** when reducing infrastructure is more valuable than standardizing on a dedicated workflow service. Choose **Dapr Workflow** when the deployment already uses Dapr. Keep **LangGraph** as a graph-oriented alternative with its own operating model.

These are architecture recommendations for this platform, not comparative performance measurements. Each backend must pass the same platform acceptance gates before users can select it.

| Backend | Best fit in this design | Durability boundary and operational requirements |
| --- | --- | --- |
| Temporal | Default for long-lived runs, approvals, worker replacement, and child runs | Engine history and durable task dispatch; operate Temporal and its supported persistence, or use a managed service. External effects still need idempotency. |
| Restate | Next candidate for durable services, keyed state, and workflow coordination | Invocation journals and replicated engine log; self-host a server/cluster with storage and snapshots, or use a managed deployment. |
| DBOS | A smaller deployment built around PostgreSQL | Workflow/step checkpoints in PostgreSQL; distributed recovery needs Conductor or explicit coordination. |
| Dapr Workflow | Teams already operating Dapr sidecars and components | Workflow history in an actor-compatible state store, coordinated through Dapr actors, placement, and reminders. |
| LangGraph | Primarily interactive graph applications | Persistent graph checkpoints; qualify the surrounding executor, dispatch, ownership, recovery, and deployment model separately. |

Temporal dispatches activities through its own [task queues](https://docs.temporal.io/task-queue). Restate documents its [storage and cluster requirements](https://docs.restate.dev/server/overview). DBOS describes its [database and recovery model](https://docs.dbos.dev/architecture). Dapr explains its [workflow architecture](https://docs.dapr.io/developing-applications/building-blocks/workflow/workflow-architecture/). LangGraph distinguishes [persistent checkpoints from in-memory savers](https://docs.langchain.com/oss/python/langgraph/persistence).

## Go, Python, and Rust

For the first Temporal implementation, use Go for the platform API and deterministic coordinator, Python for bounded model-turn activities, and Rust for isolated tool execution behind versioned RPC. The Go activity adapter invokes the Rust service and persists/reconciles its effect receipt. Rust therefore does not need a native workflow SDK to participate.

Retain those service contracts when qualifying Restate. Its Go handler would own durable coordination; Python and Rust services remain bounded execution dependencies. Nondeterministic calls belong inside engine-supported activity/step boundaries, never ordinary replayed coordinator code. A LangGraph alternative would have a Python graph executor behind the Go control plane and requires its own qualification.

| Candidate | Go and Python | Rust caveat |
| --- | --- | --- |
| Restate | Official SDKs have 1.0 compatibility tracks | Official SDK exists; its README explicitly states active development and possible breaking releases. Pin and qualify the SDK/server pair before using it for coordination. |
| DBOS | Documented workflow SDKs; workers within one DBOS application use one language | Official Rust SDK exists, but its README reports no transactional step, and the open cross-SDK serialization issue blocks assuming interoperable Rust workflow payloads. |
| Dapr Workflow | Go/Python authoring SDKs supported | Rust SDK is in development; the published SDK matrix has no Rust Workflow support. Use Rust services called by Go/Python activities. |

Sources: Restate [Go SDK](https://github.com/restatedev/sdk-go), [Python SDK](https://github.com/restatedev/sdk-python), and [Rust SDK maturity](https://github.com/restatedev/sdk-rust); DBOS [application language constraints](https://docs.dbos.dev/architecture), [official Rust SDK](https://github.com/dbos-inc/dbos-transact-rust), and [open serialization issue #45](https://github.com/dbos-inc/dbos-transact-rust/issues/45); Dapr [SDK support matrix](https://docs.dapr.io/developing-applications/sdks/).

An engine being implemented in Rust does not establish the stability of its Rust application SDK. The platform can use all three requested languages while keeping coordination on qualified Go/Python SDKs.

## Supporting durability alongside Temporal

| Component | Proposed responsibility | Adoption rule |
| --- | --- | --- |
| PostgreSQL control database | Immutable definitions, admission and command outbox, approvals, budgets, effect ledger, audit/domain events, query views | Required; remains separate from the engine's internal persistence schema. |
| Object store | Versioned artifacts, transcripts, large inputs/outputs, content digests, retention | Required for durable large content; history carries references rather than large blobs. |
| NATS JetStream | Optional durable event fanout to integrations, projectors, and independent consumers | Add when polling the application event log no longer fits delivery needs; define retention, replication, and consumer recovery. |
| Existing Kafka platform | Alternative event distribution infrastructure | Reuse when the organization already operates it and needs that integration. Do not introduce both brokers without a concrete requirement. |
| Cache | Disposable lookups and wake-up hints | Optional; never authoritative for run progress, approvals, budgets, or operation outcomes. |

Neither NATS nor Kafka is required between Temporal and its activity workers. Temporal already owns that dispatch path through [durable task queues](https://docs.temporal.io/task-queue). Adding an event broker must not create another scheduler for the same workflow nodes.

For JetStream, publish committed domain events through an outbox and use stable `event_id` values. Consumers commit their own idempotent processing records before acknowledging. Plan for [redelivery after missing acknowledgments](https://docs.nats.io/learn/jetstream/acknowledgment), poison-message handling, and retention expiry. Use file storage and an appropriate replicated deployment; replication, persistent volumes, and disk-sync policy address different failures. A successful publish acknowledgment is not a universal guarantee against simultaneous storage loss. See [JetStream node-loss and storage behavior](https://docs.nats.io/learn/jetstream/surviving-node-loss).

Replicated stores, tested backups, restore procedures, and application reconciliation remain separate requirements. A second workflow engine does not provide a backup of the first engine's history.

## Proposed execution backend boundary

The control plane depends on a small interface. The following is contract notation, not an implemented SDK:

```text
ExecutionBackend
  submit(pinned_run, start_command_id) -> SubmissionReceipt
  deliver_command(engine_handle, command) -> CommandReceipt
  inspect(engine_handle) -> ExecutionObservation
  request_cancel(engine_handle, cancel_command) -> CommandReceipt
  capabilities(backend_ref) -> QualifiedCapabilities
```

`submit` uses the logical run identity and stable start command to prevent duplicate execution. A transport timeout has an unknown submission outcome; reconcile using that identity before retrying admission. `inspect` reports source, observation time, backend status, and available engine execution segments. It does not authorize workflow advancement.

`deliver_command` transports authenticated, persisted platform commands such as approval decisions and user input. Every command carries `command_id`, run identity, schema version, and applicable operation/transition preconditions. The durable owner deduplicates it and records the decision. `request_cancel` follows the same command protocol and the platform dispatch-fence rules.

Receipts distinguish **accepted** from **applied**. API admission means the command/outbox record is durable; backend acceptance means the engine accepted delivery; application means the durable coordinator processed the intended transition. A command can be accepted and later rejected as stale or invalid. Preserve each stage and its timestamp rather than reporting acceptance as successful execution. Retries reuse the same command ID.

There is no generic `checkpoint()` operation. Temporal histories, Restate journals, DBOS step records, and LangGraph checkpoints have different replay and lifecycle semantics. Portable domain state and effect receipts do not make those engine histories interchangeable.

## Pinning, registration, and compilation

Persist the following with run admission before delivering its start command:

| Field | Meaning |
| --- | --- |
| `backend_ref` | Registered deployment identity, such as `temporal-primary`; fixes where this run belongs. |
| `backend_type` | Engine family, such as `temporal` or `restate`. |
| `backend_adapter_version` | Qualified adapter implementation and protocol version. |
| `engine_handle` | Opaque durable execution locator; initialized from stable submission identity, then reconciled with engine-assigned details. |
| `workflow_version` | Immutable platform workflow definition version and execution-plan digest. |
| `backend_registration_revision` | Connection/routing and capability policy revision used at admission, excluding secret values. |

Keep an append-only mapping of engine execution segments when the engine rolls history forward. Credential rotation or a service endpoint change may update connection material while retaining the same registered engine identity; it must not silently route an existing run to a different cluster.

A runtime backend registration names an installed adapter, deployment endpoint/namespace, secret references, allowed tenants, limits, qualified capabilities, and enabled workflow versions. Registration is configuration of an already provisioned and verified service. It does not create a cluster, database, worker fleet, or recovery mechanism. An unavailable or unqualified registration cannot accept new runs.

The compiler validates a plan against the selected backend and produces an engine-specific execution artifact or interpreter binding. Equivalent domain behavior requires separate implementations and tests. Changing a configuration field is insufficient to turn Temporal workflow code into Restate handlers, DBOS functions, or a LangGraph graph.

**One engine owns each run for its entire lifetime.** New runs may choose another qualified backend. Existing runs stay pinned; there is no automatic cross-engine failover or history migration. Keep old compatible workers and adapters available until their runs finish or are resolved through an explicit operator procedure.

If another framework executes a remote subrun, record its stable submission key, handle, status, and cancellation contract as a separate owned execution. The parent owns the dependency; it does not independently schedule the remote subrun's internal nodes.

## Capability and production gates

The compiler rejects an unsupported requirement before admission. A capability is a tested semantic guarantee with limits, not a claim inferred from an engine's feature name.

| Capability | What the adapter must demonstrate |
| --- | --- |
| Durable timers | Deadlines survive restart; maximum duration, clock semantics, and history impact are known. |
| External waits | Input/approval waits release worker capacity; duplicate, early, late, and reordered commands are handled. |
| Cancellation | Dispatch fences, child propagation, in-flight work, cleanup, and late receipts preserve platform semantics. |
| Child workflows | Stable child identity, bounded fanout, joins, retries, and parent-failure behavior meet the plan's requirements. |
| Versioning | Old executions recover on compatible code during deployment and rollback; retention of old workers is explicit. |
| Event/history retention | Backend retention, platform audit retention, deduplication windows, and history rollover are independently specified. |
| Recovery and observation | Worker loss, engine outage, stale observations, duplicate submissions, and uncertain acknowledgments are reconciled. |

Do not silently emulate a missing durable timer with process sleep or an external wait with an in-memory callback. A validated platform-level implementation may satisfy a capability, but its storage, recovery ownership, and failure behavior must be specified and tested.

Crash-test the boundary between external effects and persisted receipts for every backend. None of these engines makes an arbitrary external API call atomic with its own history. Retain stable operation IDs, provider idempotency keys, result reconciliation, and explicit unknown outcomes. Temporal recommends [idempotent activities](https://docs.temporal.io/activities); Restate records nondeterministic results through [durable steps](https://docs.restate.dev/develop/go/durable-steps).

## Implementation order

1. Implement and qualify Temporal with Go coordination, Python bounded agent workers, Rust tool RPC, PostgreSQL control data, and object storage.
2. Stabilize admission, command receipts, effect identities, cancellation, portable contracts, and the acceptance suite.
3. Implement the Restate adapter and execution binding; run the same failure and contract tests before enabling a registration.
4. Add DBOS only for a confirmed PostgreSQL-focused deployment requirement; keep native Rust workflow interoperability outside its initial scope.
5. Add Dapr Workflow or LangGraph only when a concrete deployment/product requirement justifies another supported execution model.

The operational footprint grows with every supported backend. The [delivery plan](delivery-plan.md) must account for each adapter's worker upgrades, storage recovery, retention, load tests, and incident procedures before calling it production-ready.
