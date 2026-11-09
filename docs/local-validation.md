# Local validation record

Validated 22 September 2026 (Asia/Kolkata), using Docker on this workstation. These results describe the local implementation; they do not establish production AWS behavior or capacity.

## Results

| Check | Result |
| --- | --- |
| Go control, workflow, and activity tests in Docker | Passed |
| Go `go test -race ./internal/...` | Passed |
| Python worker tests in Docker, including catalog context and pagination parsing | 51 passed |
| Python Ruff checks | Passed |
| Rust executor tests in Docker, including MCP execution and artifact regression | 24 passed |
| Rust release container startup, health, nonroot UID/GID | Passed |
| `python3 scripts/smoke.py --recovery` | 10 integration checks passed |
| `python3 scripts/races.py --recovery` | 3 concurrency/ordering checks passed |
| `python3 scripts/persistence.py` | 2 persistence checks passed |
| Local demo CLI status and artifact retrieval after recreation | Passed; artifact SHA-256 matched the smoke record |
| Running agent model-mode guard | Verified `deterministic` |
| Temporal UI | HTTP 200 on localhost:8088 |
| Host helper/bootstrap Python syntax validation | Passed |
| MCP/A2A discovery fixture HTTP tests | 13 passed |
| Registry CLI unit tests | 5 passed |
| `python3 scripts/registry-smoke.py --recovery` | 13 registry integration checks passed |
| Existing `python3 scripts/smoke.py` after registry rollout | 9 workflow regression checks passed |
| Registry CLI against running API and final container health | Passed |
| n8n A2A gateway tests and Ruff | 22 tests passed; Ruff passed |
| Real PostgreSQL A2A task and capability receipt lifecycle tests | Passed with the Go race detector enabled |
| `python3 scripts/n8n-smoke.py --recovery` | 12 integration/recovery checks passed |
| Original workflow regression after n8n rollout | 9 checks passed |
| Registry regression with n8n capabilities present | 11 checks passed |
| Final `make up` including bootstrap and n8n registration | Passed; 15 services running and all configured health checks passed |

The n8n increment ran against the actual pinned n8n 2.39.10 container, native MCP `2025-11-25`, and a Python A2A `0.3.0` gateway. Before invoking anything, the smoke harness compared deployed draft and published workflows against the deterministic release fixtures, normalizing only verified editor defaults and layout. Eight concurrent admissions shared one run; execution waited for the exact-action approval. Both the Rust MCP path and Go/Python A2A path returned actual n8n results with matching operation IDs. Denial, cancellation, expiry, and disabling a registration prevented new dispatch. A worker crash preserved a pending approval; API, gateway, and n8n restarts preserved completed receipts and A2A tasks. The report is `.local/n8n-smoke-result.json`.

Go `go test -race ./internal/...` also ran with `A2A_TEST_DATABASE_URL` set to local PostgreSQL. The two database suites exercised concurrent task admission, exclusive dispatch claims, conflicting replay, lease expiry without redispatch, cancellation, authorization boundaries, immutable completion receipts, and a late authentic capability receipt after parent cancellation. Test data used isolated tenants and was removed afterward. Rust transport tests cover bounded JSON/SSE, sessions, approved origins/DNS, credential isolation, ambiguous outcomes, and receipt reuse; gateway tests cover webhook ambiguity and persistence contracts.

The registry increment also passed the complete Go suite and `go test -race ./internal/...`, covering control, discovery clients, and workflow activities. Discovery-client tests cover both supported MCP versions, SSE/session behavior, A2A card normalization, malformed/oversized metadata, endpoint restrictions, and credential redaction. The catalog MCP tests cover its read-only protocol surface, pagination, and free-form skill tags.

Registry integration exercised eight concurrent identical registrations, secret-reference resolution through emulated Secrets Manager, MCP/A2A metadata validation, origin restrictions, separate reader credentials, shared discovery for multiple clients, search/pagination, enable/disable, catalog MCP calls, and visibility in a real Temporal/Python model turn. Fixture outage/recovery removed and restored capabilities; an API restart preserved registrations and snapshot digests. `.local/registry-smoke-result.json` records the successful checks. This establishes registration/discovery behavior, not remote tool or A2A task execution.

Smoke tested public authentication, separate internal identities, strict request parsing, duplicate admission, typed Go/Python activity results, exact-action approval, worker crash recovery, authenticated Go/Rust gRPC, approved S3 PUT and verified receipt, ordered events, cancellation, denial, timeout, and emulated SQS delivery.

The concurrency tests sent 16 identical admission requests simultaneously and checked that PostgreSQL contained one run, one start command, one committed model turn, and one attempt. They also checked that a cancellation committed after approval but before worker resumption prevented dispatch, and that cancellation before the first workflow task consumed no model requests.

The persistence test removed and recreated all Compose containers without deleting volumes. A completed run's events and exact artifact bytes survived. A waiting run retained its approval and model result, then processed cancellation after restart. Moto resources were recreated; its prior queue backlog is intentionally not persistent.

The machine-readable records are generated locally under `.local/`, including `smoke-result.json`, `registry-smoke-result.json`, `n8n-smoke-result.json`, `races-result.json`, and `persistence-result.json`. They contain run IDs, completed checks, timestamps, and artifact hashes without credentials. Re-running tests replaces the corresponding record; the latest workflow and registry reports contain 9 and 11 checks respectively, while earlier recovery evidence is described above.

## Scope still unqualified

No live model provider or real AWS account was used. These tests do not prove IAM/VPC/KMS behavior, S3/SQS service parity, multi-tenant isolation, load objectives, regional recovery, worker upgrade compatibility, or arbitrary-tool exactly-once execution. A crash exactly between external PUT and receipt commit has not yet been injected; the implemented PUT remains safe to retry because its approved key and bytes are stable.

The production gates remain in the [delivery plan](delivery-plan.md). The [local AWS guide](local-aws.md) documents the fixed workflow, emulation gaps, initial-schema limitation, persistence, and commands for repeating these checks.

n8n editor changes are preserved, and runtime schema snapshots do not pin the internal workflow graph. Immutable release enforcement, general asynchronous task reconciliation, model budgets inside n8n, additional typed agent contracts, and production runner isolation remain unqualified. The included workflows have no paid model calls or external business writes. An uncertain remote outcome remains visible and is not automatically redispatched.
