# Local Docker environment and AWS mapping

The local environment runs real PostgreSQL and Temporal, an S3-compatible object store, and a Moto AWS API emulator. Application code uses AWS SDKs with explicit local endpoints. No AWS account, cloud provisioning, or paid model request is needed for the default demo.

## Services

| Compose service | Local responsibility | Intended AWS deployment equivalent |
| --- | --- | --- |
| `api` | Go API, policy/control records, command/event dispatch, reconciliation | Container service on ECS/Fargate or EKS behind an authenticated ingress |
| `worker` | Go Temporal workflows, control activities, Rust bridge | Separate ECS/EKS worker deployment |
| `agent` | Python PydanticAI activity; deterministic model by default | Separate worker deployment with scoped model credentials |
| `executor` | Rust gRPC service executing approved artifact PUTs and bounded MCP calls | Isolated service with workload identity and controlled egress |
| `postgres` | Runs, model attempts/results, approvals, operations, outboxes | Amazon RDS PostgreSQL with backups and HA |
| `temporal` + `temporal-postgres` | Durable scheduling/history and its own database | Temporal Cloud, or qualified self-hosted Temporal with supported persistence |
| `object-store` | Persistent S3-compatible bucket | Private Amazon S3 bucket |
| `aws` | Moto SQS and Secrets Manager APIs | Amazon SQS and AWS Secrets Manager |
| `aws-init` | Idempotent bucket, queue, runtime-record creation | Reviewed infrastructure provisioning and workload configuration |
| `temporal-ui` | Local workflow inspection | Authenticated operator UI |
| `fixture-mcp` + `fixture-a2a` | Protocol discovery fixtures | Operator-approved MCP services and A2A agents |
| `n8n` + `n8n-init` | Visual editor, native MCP workflows, authenticated agent webhook, idempotent bootstrap | Application container deployments |
| `n8n-postgres` | n8n workflow, credential, and execution persistence | Separate RDS PostgreSQL database |
| `n8n-a2a` | Python A2A gateway; tasks persist through Go control in application PostgreSQL | Authenticated agent service |

This maps service contracts and failure boundaries. Docker networking does not reproduce VPCs, IAM evaluation, KMS, AZ failures, managed backups, or AWS operational limits. PostgreSQL containers exercise the database protocol, not the managed RDS control plane. Production infrastructure is not provisioned by this repository.

Moto provides a [standalone HTTP server](https://docs.getmoto.org/en/stable/docs/server_mode.html), so Go and bootstrap Python use their normal AWS SDK clients. Local SQS is a standard queue: delivery may duplicate and reorder events. Consumers must deduplicate `event_id` and use per-run `sequence`; PostgreSQL is the authoritative event record.

The object store does not implement AWS's public-access-block API. Bootstrap creates a bucket without an anonymous policy and verifies anonymous bucket access returns 403. Production S3 still needs native public-access-block settings, IAM policies, and encryption configuration.

The pinned MinIO image is a local S3 compatibility fixture, not a production recommendation. Its upstream [repository is archived](https://github.com/minio/minio). Services share the Compose network; the object-store ports are not published to the host. The intended production object store is Amazon S3. Requalify any replacement against presigned PUT, GET/hash verification, and restart persistence.

## Start and interact

```sh
make up
make status
python3 scripts/demo.py start "Evaluate a durable orchestration design"
python3 scripts/demo.py status RUN_ID
python3 scripts/demo.py events RUN_ID
python3 scripts/demo.py approve RUN_ID
python3 scripts/demo.py artifact RUN_ID --output report.md
```

Before approval, inspect the returned report under `approval.content`. The run remains `WAITING_APPROVAL` until an explicit decision or its deadline. `deny RUN_ID` rejects the current action; `cancel RUN_ID` requests cancellation. A report is downloadable only after the operation's bytes have been verified in object storage.

The API listens on `127.0.0.1:18080`; Temporal UI listens on `127.0.0.1:8088`; the n8n editor listens on `127.0.0.1:5678`. Override the corresponding ports in `.env` if needed. Temporal UI has no application login; n8n requires initial owner setup. All are intended for local use. Databases, the A2A gateway, AWS emulators, Temporal gRPC, worker health ports, and Rust gRPC have no host port mappings.

`scripts/dev-env.py` creates `.env` with random, separate credentials and restrictive file permissions. It preserves an existing file. Public commands use `ORCH_API_KEY`; control activities and executor callbacks have distinct internal tokens. Credentials and presigned URLs are not printed by the demo helper. These credentials represent development service identities, not production OIDC/IAM authentication. The local tenant is `local-team`.

## What happens in a run

1. Go validates the request and commits a run plus a start command in one database transaction. Reusing an admission idempotency key with the same request returns the same run; changed input conflicts.
2. A dispatcher starts one Temporal workflow with a stable workflow ID. A crash after Temporal accepts the start can cause another delivery; the stable identity prevents another execution.
3. Temporal schedules the named Python activity. Python reserves an attempt through Go before calling PydanticAI. The first committed typed response is canonical; subsequent retries reuse it. A lost response before commit may require another model call and consumes another reservation.
4. Go binds a publish operation to the exact report bytes, object key, and SHA-256. It persists the approval request and deadline, then Temporal waits durably.
5. An authenticated approval records the exact operation/digest and an approval signal command atomically. A changed digest, conflicting decision, expired approval, or cancellation fence prevents new dispatch.
6. The Go activity bridge calls Rust over authenticated gRPC. Rust obtains a dispatch claim and a short-lived upload URL from Go, validates the content hash and allowed destination, and PUTs the exact approved bytes.
7. Go independently reads and hashes the stored object before recording completion. Rust returns the receipt, and Temporal completes the run. The API authorizes and verifies artifact downloads.
8. A separate event outbox publishes database events to emulated SQS. Command delivery, event publishing, and terminal-state reconciliation run independently, so an SQS outage does not stall approval commands.

The one implemented write is idempotent because every retry PUTs the same bytes to the same object key. This is not an exactly-once guarantee for arbitrary external tools. An already admitted PUT can finish after cancellation; the operation receipt remains visible, and cancellation does not undo the external effect. A new claim after cancellation is denied.

## Persistence and restart behavior

Named volumes retain application PostgreSQL, Temporal PostgreSQL, n8n PostgreSQL/configuration, and S3 objects. `make down` removes containers and the Compose network while retaining those volumes. `make up` recreates the services. Keep `.env` with the volumes so database credentials and n8n's encryption key remain consistent.

Moto state is ephemeral. Restarting its container loses its SQS backlog and runtime metadata. Run `docker compose run --rm aws-init` after a standalone Moto restart to recreate those resources. Starting the full stack with `make up` reruns the bootstrap service. Already marked published events are not automatically re-enqueued after emulator data loss; they remain available through the database event API. This emulator does not establish SQS durability guarantees.

Secrets Manager stores non-secret runtime metadata and scoped n8n MCP/A2A bearer records, seeded from `.env`. The Go registry/execution control resolves those references only when needed. Local service credentials still come from `.env`; production rotation, IAM policies, and workload identity are future work.

Do not remove volumes unless you intend to erase local runs and artifacts. There is no destructive reset in the Makefile. There is no migration upgrade system yet: application startup installs an initial `CREATE TABLE IF NOT EXISTS` schema. Future schema changes require explicit versioned migrations before use with existing data.

## Validation

```sh
make test
make smoke
python3 scripts/smoke.py --recovery
make races
make persistence
```

The Docker test targets run Go workflow/control tests, Python activity/model tests, and Rust executor tests. Smoke tests use real local Temporal, PostgreSQL, S3-compatible storage, Moto, and the three application languages. They cover:

- Public authentication, internal identity separation, and strict input validation.
- Duplicate admission and conflicting idempotency input.
- Typed Go/Python activity results and one committed model request.
- Exact-action approval, duplicate/conflicting decisions, and artifact verification.
- Ordered durable domain events and delivery to emulated SQS.
- Cancellation, rejection, and approval expiry without publication.
- With `--recovery`, a forced Go worker crash while approval is pending, followed by approval and successful continuation without recomputing the committed model response.

Each successful smoke run writes `.local/smoke-result.json` with the completed checks, run ID, and artifact hash. It refuses live model mode. This recovery scenario does not inject a crash precisely between external PUT and receipt commit; that boundary needs a separate failure-injection test before adding non-idempotent tools.

`make races` submits 16 concurrent duplicate admissions, then tests queued approval followed by cancellation and cancellation before the first workflow task. It inspects database counts and requires zero tool dispatch after the cancellation fence. `make persistence` recreates the full Compose environment without removing volumes, checks a completed run's events and artifact bytes, and resumes a pending approval with its original model result. Run it after a successful smoke test. These commands briefly stop workers or containers and write `.local/races-result.json` and `.local/persistence-result.json` on success.

## Optional model configuration

The default `MODEL_MODE=deterministic` uses PydanticAI's typed function model. Its reports are simulated and do not perform web research. Python can opt into live OpenAI model calls by setting `MODEL_MODE=live`, `MODEL_NAME=openai:<model-name>`, and `OPENAI_API_KEY` in the local environment file, then recreating `agent`. This opt-in uses the configured provider and may incur charges. It does not grant model-generated code or business tool execution.

Each attempt permits one provider request; transport retries and schema-repair loops are disabled. The default maximum is three reserved attempts per run. This is a request-count budget, not a monetary or token-cost guarantee. Failed or uncertain attempts remain charged to that count.

## Before production AWS deployment

The [delivery plan](delivery-plan.md) remains the release gate. Complete identity and tenant isolation, TLS/service authentication, IAM roles, private networking and egress, supported/patched release images, versioned migrations, backup/restore drills, telemetry/alerts, load qualification, Temporal worker versioning/replay tests, credential rotation, and additional failure injection. Replace local emulator endpoints with service configuration and AWS credential discovery; the current local bootstrap deliberately refuses non-local endpoints.

The workflows remain fixed. [MCP/A2A registration and discovery](registry.md) provide shared catalog access and Python planning context; [n8n capability runs](n8n-integration.md) add separately approved MCP execution and A2A research delegation. Definition compilation, generic graphs, parallel branches, autonomous child agents, retrieval, arbitrary code execution, production evaluation pipelines, and alternative durable backends are not implemented. Restate remains the next candidate for a separately qualified backend; a run must have one durable execution owner.
