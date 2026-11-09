# n8n A2A gateway

This container exposes the pinned official `a2a-sdk==0.3.25` Agent Card and task
models over A2A 0.3 JSON-RPC. It invokes the real authenticated n8n webhook at
`/webhook/orchestrator-research-v1`. The supplied workflow produces a deterministic
summary; it does not research the web or make model calls.

The public card is `GET /.well-known/agent-card.json`. `POST /a2a` requires
`Authorization: Bearer $A2A_GATEWAY_TOKEN` and supports:

- `message/send`: one user data part with `topic` and `operation_id`, plus a stable
  `messageId`. `operation_id` can instead be in message metadata. Topic is limited
  to 512 characters / 2048 UTF-8 bytes. Identifiers are 1–128 ASCII letters,
  digits, hyphens, underscores, periods or colons, starting with a letter/digit.
- `tasks/get`: returns the persisted task, including completed artifacts after
  gateway or API restarts.
- `tasks/cancel`: cancels a submitted task before its dispatch claim. A working
  or completed task returns `TaskNotCancelableError`; the gateway never promises
  to stop an external effect that may already have happened.

The card advertises one `research` skill and JSON input/output. Streaming, push
notifications, nonblocking submission and continuation of an existing task are
not supported. The JSON-RPC transport is a small bounded Starlette handler;
requests, card and task responses use the official SDK's Pydantic models.

## Persistence and retry behavior

Only Go accesses PostgreSQL. The gateway's distinct `A2A_CONTROL_TOKEN` can access
`/internal/a2a/tasks` and its task subresources; it cannot create orchestrator
runs, approve execution or use Rust executor callbacks.

Admission persists the topic, operation/message identity and a canonical request
digest. The single configured gateway bearer maps to a stable principal so token
rotation preserves ownership and idempotency. Reusing a message ID with different
input, or reusing an operation ID with another message ID, is rejected. Supporting
multiple external principals requires verified identity mapping; request-provided
owner fields are deliberately absent.

An atomic Go transition from `submitted` to `working` grants exactly one dispatch
claim. The gateway waits at most 25 seconds for n8n and attempts to persist the
result once. Task admission, claim and completion requests have independent
5-second total bounds. n8n response bodies are limited to 32 KiB; redirects,
environment proxies, compressed responses and credential reflection are rejected.

If the webhook fails, times out, returns invalid data or its response is lost,
the task becomes `failed` with `metadata.outcome="unknown"`. If the gateway dies
after claiming, the 60-second lease produces the same state on the next task
read. The gateway never grants another dispatch after a claim. A lost completion
receipt therefore requires reconciliation with n8n, even when n8n actually
succeeded. This prevents automatic duplicate effects; it does not provide an
exactly-once transaction with n8n. Task IDs and terminal results survive restarts.

## Private Go HTTP contract

All routes require the dedicated gateway control bearer. They are internal
implementation APIs, separate from public A2A JSON-RPC.

| Method/path | Body or result |
|---|---|
| `POST /internal/a2a/tasks` | `{message_id,operation_id,topic,context_id?}`; returns task record; 201 new, 200 duplicate, 409 conflict |
| `GET /internal/a2a/tasks/{id}` | Returns task record; expires an abandoned claim before returning it |
| `POST /internal/a2a/tasks/{id}/claim` | `{}` → `{claimed,claim_token?,task}` |
| `POST /internal/a2a/tasks/{id}/complete` | `{claim_token,state:"completed",result:{…}}` or `{claim_token,state:"failed",failure_code:"webhook_outcome_unknown"}` |
| `POST /internal/a2a/tasks/{id}/cancel` | `{}`; succeeds only before dispatch or for an already canceled task |

`task_id`, `message_id`, `operation_id`, `context_id`, `topic`, `state`, `updated_at`
and `created_at` are in task records. Completed records include `result`. Failures
include a fixed `failure_code`. Claim tokens are only in successful claim
responses and are never emitted in public A2A task responses.

## Validation

Run `uv sync --frozen --project deploy/n8n-a2a`, then
`deploy/n8n-a2a/.venv/bin/pytest -q deploy/n8n-a2a/test_gateway.py`.
The Dockerfile also has a `test` build target. Python tests use HTTP transport
contract doubles and assert dispatch count, public protocol shape, authentication,
conflicts, uncertain outcomes and recreation of the gateway over durable state.

The Go unit suite verifies identity boundaries and input/receipt validation.
`A2A_TEST_DATABASE_URL=<test-postgres-url> go test ./internal/control -run TestA2APostgresTaskLifecycle`
runs concurrent admission/claim, receipt immutability, cancellation and expired
lease tests against actual PostgreSQL. It creates a unique test tenant and removes
that tenant's task rows after the test.
