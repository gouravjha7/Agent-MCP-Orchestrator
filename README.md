# Durable orchestrator: Go, Python, and Rust

Local Docker implementation and target architecture · 22 September 2026.

Run a durable workflow through a Go API and Temporal worker, a Python PydanticAI activity, and a Rust executor. Review the generated report, approve its exact contents, and publish it to persistent S3-compatible storage. PostgreSQL holds admission, model budgets, approvals, operation receipts, and event outboxes.

The default model is deterministic and produces clearly labeled simulated content. Running the demo does not require AWS credentials or a paid model API. This is a working local foundation; production qualification and the broader graph/multi-agent platform remain on the delivery plan.

The [validation record](docs/local-validation.md) reports passing language suites, workflow recovery checks, 13 registry integration checks, and the limits of that evidence.

## Run locally

Requires Docker with Compose v2, Python 3.9+, and Make. Go, Rust, and Python dependencies build inside Docker. The first build downloads the container images and dependencies.

```sh
make up
python3 scripts/demo.py start "Design a durable agent workflow"
# Use the run_id returned above:
python3 scripts/demo.py status RUN_ID
python3 scripts/demo.py approve RUN_ID
python3 scripts/demo.py artifact RUN_ID --output report.md
```

Run `status` until the run reaches `WAITING_APPROVAL`, review `approval.content`, and then approve or deny. Download the artifact after `SUCCEEDED`. The helper reads local credentials from the generated `.env`; keep that file private.

- API: http://localhost:18080/healthz
- Temporal UI: http://localhost:8088
- `make smoke`: exercise admission, approvals, publication, cancellation, timeout, and SQS delivery.
- `python3 scripts/smoke.py --recovery`: additionally kill and restart the Go worker while a run awaits approval.
- `make races`: test concurrent duplicate admission and cancellation ordering with worker stops.
- `make persistence`: recreate containers, retain volumes, and verify state/artifacts survive; run after a successful smoke test.
- `make test`: run the Go, Python, and Rust suites in Docker.
- `make down`: stop containers while retaining database and artifact volumes.

See the [local AWS guide](docs/local-aws.md) for service mappings, persistence, failure behavior, and production gaps. The [runtime contract](contracts/runtime-v1.md) describes the implemented API. The JSON workflow example below remains a future compiler fixture. Recovery, race, and persistence tests interrupt local workers or containers; run them when no unrelated local demo is in progress.

```mermaid
flowchart LR
    CLI[Local demo CLI] --> API[Go API and control]
    API --> DB[(Application PostgreSQL)]
    API --> T[Temporal]
    T --> W[Go workflow and activity worker]
    T --> PY[Python PydanticAI activity]
    PY -->|Reserve attempt and commit result| API
    W -->|Control activities| API
    W -->|Authenticated gRPC| R[Rust executor]
    R -->|Claim and complete| API
    R -->|Approved PUT| S3[(S3-compatible storage)]
    API -->|Verify and download| S3
    API --> M[Moto SQS and Secrets Manager]
    T --> TDB[(Temporal PostgreSQL)]
```

## Implemented scope

One fixed `research-and-publish@1` workflow supports typed model output, bounded model attempts, committed result reuse, exact-content approval, durable timers, cancellation fences, idempotent report publication, and ordered database events. Internal worker identities are separate from the public API credential. Only the API and Temporal UI expose loopback host ports.

**MCP and A2A registration/discovery are implemented.** Register MCP servers and A2A Agent Cards, discover tools/skills, refresh metadata, and enable/disable registrations. PostgreSQL retains configuration, snapshots, and audit events. The Python agent sees a bounded planning catalog; other agent systems access it through REST or the read-only MCP catalog. See the [registry guide](docs/registry.md).

```sh
python3 scripts/registry.py register mcp local-tools http://fixture-mcp:8090/mcp --tag local
python3 scripts/registry.py register a2a research-agent http://fixture-a2a:8090/.well-known/agent-card.json --tag local
python3 scripts/registry.py discover
make registry-smoke
```

No arbitrary code execution or shell tool is enabled. The Rust executor implements one bounded `artifact.publish` operation. Live model calls are opt-in. Registered MCP tool execution, A2A task delegation, generic graphs, child agents, OIDC, alternate durable backends, and AWS deployment are not implemented yet.

## Target platform

| Layer | Initial choice | Purpose |
| --- | --- | --- |
| API and control plane | Go; versioned JSON Schema and Protobuf contracts | Identity, admission, definitions, approvals, quotas, operation records |
| Agent adapter | Python, Pydantic, PydanticAI | Model access, typed responses, deferred tool proposals |
| Durable execution | Temporal with Go workflows | Scheduling, recovery, timers, child runs, cancellation, and waiting for people |
| Additional execution backend | Restate as the next candidate | Selectable per run after compatibility and recovery qualification |
| Tool execution | Rust executor; Go policy authority and Temporal activity bridge | Native/MCP execution, process supervision, isolation, effect receipts |
| Application data | PostgreSQL | Definitions, command outbox, approvals, usage, operation ledger, query views |
| Large content | S3-compatible object store | Versioned artifacts, transcripts, and large tool outputs |
| Optional durable event delivery | NATS JetStream, or an existing Kafka platform | Event fanout and integration consumers; add when needed |
| Operations | OpenTelemetry and an established metrics/logging backend | Traces, metrics, redacted diagnostics, and service objectives |

Temporal is the implemented engine. Restate, DBOS, and Dapr Workflow are evaluated as additional choices in [durable backends](docs/durable-backends.md); each run retains one execution owner. The [language architecture](docs/polyglot-architecture.md) describes the broader target. Optional integrations in the table are design choices, not installed components.

## Component references

| Reference | What this design takes |
| --- | --- |
| AutoGen | Agent identities, typed messages, explicit delegation and team policies |
| PydanticAI | Typed model boundary, dependencies, deferred tools, instrumentation |
| Pydantic | Validation, discriminated unions, serialization, JSON Schema |
| CrewAI | Agent/task separation, task deliverables, role-oriented authoring |
| Agent Stack, formerly BeeAI Platform | Framework-neutral agent service packaging and scoped capabilities |
| agentstack-ai/AgentStack | Project templates and developer scaffolding |
| BeeAI Framework | Tool prerequisites, bounded iteration, composable workflows |
| LangGraph | Explicit state, conditional edges, reducers, interrupts |
| Google ADK | Separate sessions, invocations, events, memory, and artifacts |
| Pasted Amazon Q reference | Layer separation, declarative capabilities, tool namespacing |

These are architectural influences. The first release does not install every framework. Verified sources, current project status, and important limitations are documented in [framework references](docs/framework-references.md).

## Read the design

1. [Architecture](docs/architecture.md): components, execution semantics, storage ownership, failure handling, security, and deployment.
2. [Contracts and API](docs/contracts.md): platform objects, configuration semantics, run endpoints, event format, and adapter boundaries.
3. [Framework references](docs/framework-references.md): component provenance and corrections to the pasted reference.
4. [Delivery plan](docs/delivery-plan.md): implementation order and measurable production acceptance gates.
5. [Example workflow](examples/research-and-publish.json): proposed configuration for research, review, and an approved external write.
6. [Durable backend options](docs/durable-backends.md): Temporal, Restate, DBOS, Dapr, and supporting stores/event systems.
7. [Go, Python, and Rust architecture](docs/polyglot-architecture.md): ownership, service contracts, queues, and implementation layout.

The example is a design fixture, not an executable SDK configuration. It uses placeholder registry references. The local implementation proves a narrower end-to-end path; production readiness requires the remaining implementation and validation described in the delivery plan.
