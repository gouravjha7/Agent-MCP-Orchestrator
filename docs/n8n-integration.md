# n8n integration

Implemented local integration, 22 September 2026. Docker runs real n8n 2.39.10, a separate PostgreSQL database, and a Python A2A gateway. The [registry](registry.md) discovers a native n8n MCP tool and an A2A research skill. A new approved capability workflow executes either path through Temporal. The supplied workflows return deterministic reports without model calls or external business writes.

Use n8n as the visual builder for tools and specialist agent workflows. Keep the orchestrator responsible for admission, capability selection, approvals, durable coordination, and operation receipts. n8n executes the published workflow behind an admitted tool call or delegated task.

## Run the integration

```sh
make up
python3 scripts/registry.py discover --tag n8n
python3 scripts/capability.py mcp/n8n-tools-v1/research_summary --topic "Plan a durable agent system"
# Use the returned run_id; review the exact action before approving:
python3 scripts/demo.py status RUN_ID
python3 scripts/demo.py approve RUN_ID
python3 scripts/demo.py status RUN_ID

python3 scripts/capability.py a2a/n8n-research-v1/research --topic "Plan a durable agent system"
# Review and approve this run in the same way.
make n8n-smoke
python3 scripts/n8n-smoke.py --recovery
```

Open the n8n editor at `http://localhost:5678` and complete its owner-account setup on first use. `make up` bootstraps the supplied workflows and credentials, starts services, and registers both endpoints. `make n8n-setup` repeats registration/refresh without starting a run. Secrets stay in the ignored `.env`, n8n credential store, and local Secrets Manager emulator; the gateway and MCP endpoint use separate credentials.

The run remains `WAITING_APPROVAL` until approved. Its `approval.content` contains the exact capability, snapshot digest, and arguments. The orchestrator allocates `operation_id`; clients cannot substitute one. Read results in `GET /v1/runs/{run_id}` under `capability.result`. MCP results use the protocol's content envelope; A2A results contain a task and artifacts. Capability runs do not produce the original report workflow's S3 artifact.

`POST /v1/capability-runs` requires the operator credential and `Idempotency-Key`, with `registration_id`, `capability_id`, `snapshot_digest`, `arguments`, and optional `approval_timeout_seconds`. The CLI supplies discovery fields automatically. Discovery credentials grant no execution or approval rights.

## Fintech signal-fetch MCP server (Tavily)

Retrieval only: the server finds and fetches fresh content for the approved signals. Entity extraction, account resolution, ICP gating, scoring, routing and storage belong to downstream agents.

Set `TAVILY_API_KEY` in `.env` and run `make up`. Bootstrap stores the key as the n8n credential "Tavily API" and publishes `deploy/n8n/workflows/fintech-v2.json`; setup registers `mcp/n8n-fintech-v2` at `http://n8n:5678/mcp/orchestrator-fintech-v2`. Without the key the workflows stay unpublished drafts and nothing is registered. The taxonomy, signal keywords, source definitions and press domains live in `scripts/n8n-fintech-workflows.py`; edit it, run it, then `make up` on a fresh n8n database or re-import the file.

| Tool | Purpose |
| --- | --- |
| `signal_scan` | Fresh content (default 48 hours) for one of the 14 approved signals |
| `source_scan` | One source type: `central_bank`, `regulatory_gazette`, `trade_press`, `earnings_call`, `conference_agenda`, `people_move`, optionally narrowed to a signal |
| `fetch_document` | Full text of one page or PDF (up to 25,000 characters), with language and country detection |
| `list_scopes` | The geography used to tag results, the 14 signals and the source types |

Scans search worldwide. Each runs English, French and Arabic queries (or one language via `language`), merges and de-duplicates the results, and returns the top `max_results` (default 10, up to 20), ranked by company mention, then the priority and negative tiers below, then reciprocal rank fusion across the language queries (so no language dominates and items found by several queries rise), then recency. Optional inputs are `company`, `query` (extra keywords), `hours` (1–720) and, for `source_scan`, `signal`. Central-bank scans search every mapped central-bank domain; trade-press scans search the press lists. No sites are excluded.

Signals follow the Industry Radar taxonomy (Slide 15) plus `partner_co_sell`, the sixth high-value buying signal (Slide 13), which is not one of the 14 approved signals. Each result carries `signal_bucket` and `high_value` (licence, platform pain, MNO carve-out, mandate/national rails, remittance corridor, partner co-sell), `buyer_types` (telco, bank, government, retailer, card network or SI), `priority_market` (Africa, Middle East, South Asia), `mature_market` (US and Western, Northern and Southern Europe) and `negative_signals` (`crypto_trading`, `card_issuing_only`, `competitor_lock_in`). These are keyword heuristics that rank results — priority markets first, mature-market and negative-signal stories last — but never drop them; true classification, the ICP gate and scoring happen downstream.

Geography is output metadata only: every result has `geo` (the first-mentioned country with its region, continent and sales region) and `detected_countries`, and carries `item_id` (hash of the canonical URL) and `content_hash` (hash of title, snippet and date) for change detection, plus `rank`, `published_date`, `language`, `company_mentioned`, `relevance` and `flags`. Results about embargoed countries (Cuba, Iran, Syria, North Korea, Russia, Belarus), meaning every country named in the headline, or every country mentioned at all, is embargoed, are dropped; results that mention them only in passing are kept, flagged `mentions_embargoed_country`, and the embargoed countries are left out of their geography. Results only about occupied Ukrainian territory are dropped; other mentions are flagged `occupied_ukraine_review`. Kyrgyzstan is flagged `no_hw_delivery`.

Limits: the 48-hour window is exact for dated news; regulator and gazette pages are often undated and are returned with `published_date: null`. People moves come from press coverage, not LinkedIn. Earnings-call transcripts are often paywalled, so expect coverage of results rather than transcripts. Results are untrusted live web content.

```sh
python3 scripts/capability.py mcp/n8n-fintech-v2/signal_scan \
  --arguments '{"signal": "wallet_launch"}'
python3 scripts/capability.py mcp/n8n-fintech-v2/source_scan \
  --arguments '{"source_type": "central_bank", "signal": "cbdc_preparation", "hours": 168}'
python3 scripts/demo.py approve RUN_ID
```

### Python version

`scripts/fintech_radar.py` is a standalone port of the same workflow with identical tools, queries and output (verified against the n8n code on recorded Tavily responses). It needs only Python 3.9+ and `TAVILY_API_KEY` from the environment or `.env`, and calls Tavily directly, outside orchestrator approval:

```sh
python3 scripts/fintech_radar.py signal_scan --signal mno_fintech_subsidiary --hours 168 --brief
python3 scripts/fintech_radar.py source_scan --source-type central_bank --signal cbdc_preparation --language fr
python3 scripts/fintech_radar.py fetch_document --url https://example.com/report.pdf
python3 scripts/fintech_radar.py list_scopes --continent Africa
```

As a library: `from fintech_radar import Radar; Radar().signal_scan('digital_bank_license', hours=168)`. Both versions read `scripts/fintech_taxonomy.py`; after editing it, run `scripts/n8n-fintech-workflows.py` to regenerate the n8n workflows (a unit test fails if they drift).

## Two integration paths

| User creates in n8n | Published boundary | What the orchestrator registers | Implemented execution |
| --- | --- | --- | --- |
| Business workflow exposed as a tool | Native MCP Server Trigger with a Custom n8n Workflow Tool | Exact production Streamable HTTP endpoint | Rust MCP `tools/call` adapter |
| Specialist agent workflow | Authenticated production webhook behind our A2A gateway | Gateway Agent Card URL | Go delegation activity/control handler and persistent Python gateway task lifecycle |

n8n's [MCP Server Trigger](https://docs.n8n.io/integrations/builtin/core-nodes/n8n-nodes-langchain.mcptrigger/) supports Streamable HTTP, bearer authentication, and attached workflow tools. Publish the workflow and use its production URL; test URLs are temporary. Copy the actual endpoint path from n8n. Use the native server for a curated set of business capabilities.

n8n also offers [instance-level MCP](https://docs.n8n.io/connect/connect-to-n8n-mcp-server/) at `/mcp-server/http`, with workflow discovery, execution, and authoring capabilities. The initial design uses workflow-specific MCP servers so the runtime receives a deliberately selected tool surface. A separate authoring integration can use instance-level MCP later.

Native A2A server support was not verified. n8n's [A2A article](https://blog.n8n.io/agent-to-agent-protocol/) points to a community node. Our gateway implements the external protocol using official SDK models and does not install that community node. An n8n AI Agent node, an Agent Card, or a webhook alone does not supply the complete external task lifecycle.

## Target topology

The following bounded execution paths are implemented. A planner does not autonomously dispatch discovered capabilities; the operator creates and approves a capability run.

```mermaid
flowchart LR
    Builder[User builds and publishes in n8n] --> N[n8n workflows]
    Publisher[Operator or release publisher] --> Registry[Go registry and discovery]
    Registry -->|Discover tools| MCP[n8n MCP endpoint]
    Registry -->|Read Agent Card| Gateway[Python A2A gateway]
    Agents[Orchestrator and other agent systems] -->|Find capabilities| Registry
    Agents -->|Admitted orchestrator run| Control[Go control and Temporal]
    Control -->|Go activity bridge| Rust[Rust MCP executor]
    Rust -->|tools/call| MCP
    MCP --> N
    Control -->|Go A2A client activity| Gateway
    Gateway -->|Authenticated webhook| N
    Gateway -->|Persist tasks through private API| Control
    N -->|Bounded webhook response| Gateway
```

Other agents can read the shared catalog. Execution additionally requires authorization; possession of `DISCOVERY_TOKEN` does not grant permission to invoke n8n or start orchestrator runs. Direct calls to n8n outside orchestrator admission do not inherit the orchestrator's approval or audit guarantees.

## Language and container responsibilities

| Component | Responsibility | Local deployment |
| --- | --- | --- |
| Go control and Temporal activities | Validate proposals, admit operations, pin metadata/arguments, enforce approvals, own durable operation and A2A task records | Existing `api` and `worker` |
| Rust executor | Bounded MCP calls using scoped credentials; return receipts through Go control | Existing `executor` |
| Python A2A gateway | Agent Card, protocol requests, typed webhook payloads/responses, task status and artifact mapping | `n8n-a2a` container |
| n8n | Visual authoring and execution of published tool/agent workflows | New `n8n` container with loopback editor access |
| n8n database | n8n's own configuration and execution data | New PostgreSQL database/service and persistent volume |
| Registry publisher | Register explicitly selected releases and request metadata refresh | Initial operator CLI; release automation later |

The A2A gateway uses narrowly scoped Go control APIs for task persistence, matching the [language architecture](polyglot-architecture.md). It does not receive general application database credentials. n8n owns its separate database; neither integration uses Temporal's database directly.

The local AWS-like environment uses the real n8n container, pinned by version and image digest in `deploy/n8n/Dockerfile`. Gateway dependencies are locked in `deploy/n8n-a2a/uv.lock`. Moto continues to emulate supported AWS services and the existing S3-compatible store retains artifacts. A future AWS deployment can place application containers on ECS or EKS and use RDS, S3, and Secrets Manager; local Docker does not establish AWS availability or IAM parity.

## Publication and discovery

1. Build a workflow with explicit input/output contracts and a stable release identifier.
2. For MCP, attach it as a workflow tool to an MCP Server Trigger and publish. For A2A, publish an authenticated webhook and configure the gateway's skill-to-workflow mapping.
3. Add the exact n8n/gateway origins to `REGISTRY_ALLOWED_ORIGINS`. Provision separate bearer credentials through Secrets Manager references, never through descriptions or inline registration payloads.
4. Register the MCP production URL or gateway Agent Card using the existing registry API/CLI. The A2A card advertises the gateway interface, not the n8n webhook.
5. Require a successful metadata probe before the capability appears in discovery. Existing background refresh keeps registered endpoints current; it does not discover new n8n servers automatically.
6. Propose a discovered capability using `capability.py`. Go validates MCP arguments against the registered JSON Schema, validates the A2A research input, checks approval/cancellation, and probes the current metadata before a single dispatch grant.

The current registry supports bearer secret references, not OAuth token acquisition or arbitrary header injection. Configure bearer auth for MCP and the gateway. Keep the gateway-to-n8n webhook credential separate; n8n supports authenticated [production webhooks](https://docs.n8n.io/integrations/builtin/core-nodes/n8n-nodes-base.webhook/).

n8n workflows can also discover other registered capabilities through `GET /v1/discovery` with `DISCOVERY_TOKEN`. Using the orchestrator's `/mcp` catalog from an n8n MCP client is an additional interoperability test. These endpoints return metadata; they do not proxy execution of the discovered tools.

## A2A gateway contract

The gateway uses models from the [official Python SDK](https://github.com/a2aproject/a2a-python), pinned to `a2a-sdk==0.3.25`, and implements A2A 0.3 JSON-RPC `message/send`, `tasks/get`, and `tasks/cancel`. The registry also parses 1.0 cards, but this execution adapter supports only 0.3 JSON-RPC. MCP interoperability is verified with n8n's `2025-11-25` handshake; modern stateless MCP execution is not enabled.

Gateway task admission and dispatch claims persist through narrowly scoped Go APIs in application PostgreSQL. Repeated message IDs with matching input return the same task; changed input conflicts. A single claim admits the n8n webhook. Its bounded response becomes a task artifact. Lost replies, timeouts, or expired dispatch leases produce an explicit unknown outcome and never cause an automatic resend. Task lookup survives gateway restarts. Cancellation succeeds before dispatch; after dispatch it reports that the task cannot be cancelled. Streaming, callbacks, and general long-running n8n execution reconciliation are not implemented.

The supplied gateway exposes one `research` skill with `{topic, operation_id}` input. Additional agent contracts require gateway configuration/code and their own tests; publishing a new n8n agent workflow does not automatically create an A2A service or registry entry.

## Durable execution and remaining production work

Temporal owns orchestration of the parent run. n8n owns its internal workflow execution. The implemented dispatch ledger grants one remote call per operation. Retries reuse a committed receipt or surface uncertainty; they do not blindly start another n8n execution. Completion receipts remain recordable after parent cancellation, accurately representing already admitted effects.

- Stable operation IDs and argument digests are implemented at orchestrator admission; A2A additionally deduplicates messages/tasks. A workflow-entry claim and provider-level idempotency remain necessary before enabling safe automatic retries of business writes inside n8n. MCP and A2A request IDs alone are not proof of business idempotency.
- If dispatch may have succeeded but the reply was lost, reconcile through persisted correlation and receipts. An unresolved outcome remains unknown; do not automatically repeat a non-idempotent write. Provider effects inside n8n need their own idempotency or reconciliation contracts.
- Execution and approvals bind the discovered schema/metadata snapshot and exact arguments. The supplied versioned workflow exports are reproducible, but n8n editor changes are not prohibited. A schema digest does not detect edits to internal actions; immutable release enforcement remains production work.
- Record proposed, admitted, dispatched, and completed work with common run/operation/task identifiers. Bound request size, duration, concurrency, and result size. Validate results before advancing the parent run.
- Treat remote descriptions and outputs as untrusted data. Apply invocation-time authorization, endpoint restrictions, and cancellation fences even when discovery succeeded earlier.
- Approving a delegated workflow authorizes its declared scope. Fine-grained approval of internal n8n actions requires additional control callbacks. The current Python model budget does not automatically account for models called inside n8n; require usage reporting and enforceable limits before claiming a shared budget.

## Further qualification

The native MCP and wrapped A2A paths are implemented for the deterministic demo. Further work includes automatic publication of new capabilities, arbitrary typed agent inputs, durable asynchronous callbacks, n8n execution-ID reconciliation, immutable releases, shared model budgets, and production identities/deployment.

Acceptance requires duplicate-dispatch tests, lost-response reconciliation, API/gateway/n8n restarts, authenticated callback replay/conflict handling, cancellation races, disabled-registration enforcement, workflow-release changes, and bounded malformed/oversized responses. For a write workflow, demonstrate that retry does not duplicate the external effect and that approval binds the exact permitted action.

`make n8n-smoke` exercises the real n8n containers. The optional recovery mode restarts local services. See `.local/n8n-smoke-result.json` and the [validation record](local-validation.md) for the latest recorded evidence; local tests do not establish production readiness.
