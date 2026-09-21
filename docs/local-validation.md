# Local validation record

Validated 22 September 2026 (Asia/Kolkata), using Docker on this workstation. These results describe the local implementation; they do not establish production AWS behavior or capacity.

## Results

| Check | Result |
| --- | --- |
| Go control, workflow, and activity tests in Docker | Passed |
| Go `go test -race ./internal/...` | Passed |
| Python worker tests in Docker, including catalog context and pagination parsing | 51 passed |
| Python Ruff checks | Passed |
| Rust executor tests in Docker | 10 passed |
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

The registry increment also passed the complete Go suite and `go test -race ./internal/...`, covering control, discovery clients, and workflow activities. Discovery-client tests cover both supported MCP versions, SSE/session behavior, A2A card normalization, malformed/oversized metadata, endpoint restrictions, and credential redaction. The catalog MCP tests cover its read-only protocol surface, pagination, and free-form skill tags.

Registry integration exercised eight concurrent identical registrations, secret-reference resolution through emulated Secrets Manager, MCP/A2A metadata validation, origin restrictions, separate reader credentials, shared discovery for multiple clients, search/pagination, enable/disable, catalog MCP calls, and visibility in a real Temporal/Python model turn. Fixture outage/recovery removed and restored capabilities; an API restart preserved registrations and snapshot digests. `.local/registry-smoke-result.json` records the successful checks. This establishes registration/discovery behavior, not remote tool or A2A task execution.

Smoke tested public authentication, separate internal identities, strict request parsing, duplicate admission, typed Go/Python activity results, exact-action approval, worker crash recovery, authenticated Go/Rust gRPC, approved S3 PUT and verified receipt, ordered events, cancellation, denial, timeout, and emulated SQS delivery.

The concurrency tests sent 16 identical admission requests simultaneously and checked that PostgreSQL contained one run, one start command, one committed model turn, and one attempt. They also checked that a cancellation committed after approval but before worker resumption prevented dispatch, and that cancellation before the first workflow task consumed no model requests.

The persistence test removed and recreated all Compose containers without deleting volumes. A completed run's events and exact artifact bytes survived. A waiting run retained its approval and model result, then processed cancellation after restart. Moto resources were recreated; its prior queue backlog is intentionally not persistent.

The machine-readable records are generated locally at `.local/smoke-result.json`, `.local/races-result.json`, and `.local/persistence-result.json`. They contain run IDs, completed checks, timestamps, and artifact hashes without credentials. Re-running tests replaces the corresponding record.

## Scope still unqualified

No live model provider or real AWS account was used. These tests do not prove IAM/VPC/KMS behavior, S3/SQS service parity, multi-tenant isolation, load objectives, regional recovery, worker upgrade compatibility, or arbitrary-tool exactly-once execution. A crash exactly between external PUT and receipt commit has not yet been injected; the implemented PUT remains safe to retry because its approved key and bytes are stable.

The production gates remain in the [delivery plan](delivery-plan.md). The [local AWS guide](local-aws.md) documents the fixed workflow, emulation gaps, initial-schema limitation, persistence, and commands for repeating these checks.
