# MCP and A2A registration and discovery

The Go API stores MCP server and A2A agent registrations in PostgreSQL, validates remote metadata, and publishes a shared capability catalog. The Python worker reads this catalog before an uncached model turn. Other agent systems can discover capabilities through REST or the orchestrator's read-only MCP endpoint.

This module implements registration and discovery. The separate [capability workflow](n8n-integration.md) now executes approved MCP calls and A2A research tasks against real n8n services. The existing report workflow still uses descriptions only for planning and executes approved artifact publication. Stdio process launch and autonomous multi-agent workflows remain unimplemented.

The [n8n integration guide](n8n-integration.md) covers the installed workflows, separate execution authorization, and supported protocol versions. Catalog discovery alone does not authorize execution.

## Local demonstration

```sh
make up
python3 scripts/registry.py register mcp local-tools http://fixture-mcp:8090/mcp --tag local
python3 scripts/registry.py register a2a research-agent http://fixture-a2a:8090/.well-known/agent-card.json --tag local
python3 scripts/registry.py discover
python3 scripts/registry.py discover --kind a2a --query research
python3 scripts/demo.py start "Plan research using the registered capabilities"
```

At `WAITING_APPROVAL`, the report lists the capabilities visible to the worker and explicitly says that none were invoked. Docker fixtures serve discovery metadata only. The CLI also provides `list [KIND]`, `get KIND ID`, `refresh KIND ID`, `disable KIND ID`, and `enable KIND ID`, where `KIND` is `mcp` or `a2a`. It reads `.env` without printing credentials.

## Protocol support

| Boundary | Implemented support |
| --- | --- |
| Registered MCP server | Streamable HTTP `2025-11-25` by default; explicit `2026-07-28`; bounded tool pagination and JSON/request-scoped SSE responses |
| Registered A2A agent | Agent Cards for `1.0` and `0.3`/`0.3.0`; skills, interfaces, modes, security declarations, and capabilities |
| Catalog MCP endpoint | `POST /mcp`, protocol `2025-11-25`; actual read-only tools `catalog.search` and `catalog.resolve` |
| Shared REST catalog | `GET /v1/discovery` and `GET /v1/discovery/{registration_id}` |
| Orchestrator worker catalog | `GET /internal/discovery`, authenticated using the control credential |

MCP registration takes the exact HTTP endpoint; A2A registration takes the exact Agent Card URL, normally `/.well-known/agent-card.json`. For modern MCP, add `--protocol-version 2026-07-28`. The local modern fixture is `http://fixture-mcp:8090/mcp-modern`. Protocol versions are explicit; discovery does not automatically switch exchanges after a failure.

## Registry API

Management requires `ORCH_API_KEY`. Resources use the authenticated development tenant; request bodies cannot choose a tenant. `{kind}` below means `mcp-servers` or `a2a-agents`.

| Request | Behavior |
| --- | --- |
| `POST /v1/registry/{kind}` | Register and perform initial discovery |
| `GET /v1/registry/{kind}` | List healthy, failed, and disabled registrations |
| `GET /v1/registry/{kind}/{id}` | Inspect configuration and current metadata snapshot |
| `POST /v1/registry/{kind}/{id}/refresh` with `{}` | Refresh metadata |
| `PATCH /v1/registry/{kind}/{id}` with `{"enabled":false}` | Hide from new discovery results |
| Same PATCH with `{"enabled":true}` | Re-enable and refresh before publishing capabilities |
| `GET /v1/registry/{kind}/{id}/events` | Read the latest 100 registry audit events |

Example registration body:

```json
{"name":"local-tools","endpoint":"http://fixture-mcp:8090/mcp","tags":["local"],"protocol_version":"2025-11-25"}
```

Optional `credential_ref` references an operator-created Secrets Manager record under `orchestrator/registry/`, whose JSON value contains `bearer_token`. Tokens are resolved only for probing the configured endpoint. Inline secrets, arbitrary headers, commands, and environment variables are rejected. Moto secret records are ephemeral and must be recreated after emulator data loss.

Identical submissions return the same registration ID. Conflicting reuse of a name or endpoint returns 409. Configuration is immutable; disable obsolete registrations and use new name/endpoint versions for replacements. The local limit is 128 registrations per tenant. Creation returns 201 even if discovery fails: inspect `status` and `last_error`. Failed records remain inspectable but are not discoverable.

## Sharing discovery with other agents

`DISCOVERY_TOKEN` is a separate read-only credential for REST discovery and `/mcp`. It cannot register services, alter records, start workflows, approve actions, or access internal controls. `scripts/dev-env.py` adds missing registry settings to an existing `.env` while preserving existing credentials. The operator key can also read discovery.

REST results contain `schema_version`, `entries`, `truncated`, and optional `next_cursor`. Entries carry registration ID, kind, capability ID, qualified name, description, tags, protocol version, and snapshot digest. Examples: `mcp/local-tools/research.search` and `a2a/research-agent/research`. Small MCP input schemas are included; resolution provides full schemas and A2A interfaces while removing credential references.

Filter using `kind=mcp|a2a`, `q`, and `tag`; paginate using `limit` and `cursor`. Pages contain at most 128 entries and approximately 240 KiB. Cursors follow qualified-name ordering; they do not freeze a catalog across concurrent registration changes. CLI equivalents are `--kind`, `--query`, `--tag`, `--limit`, and `--cursor`.

MCP clients connect to `http://localhost:18080/mcp` with `Authorization: Bearer <DISCOVERY_TOKEN>`. Services in this Compose network use `http://api:8080/mcp`; external Docker projects need a reachable network address. `catalog.search` supports the same filters and cursor; `catalog.resolve` accepts a registration ID. These tools read metadata and never forward business tool calls. Browser Origin requests are rejected. This service does not expose an A2A task-execution endpoint.

The Python worker reads one bounded catalog page before an uncached model turn. At most 32 entries and 8 KiB of description context reach the model; schemas and transport details are omitted. Metadata is labeled untrusted and no discovered capability is installed as an executable function. Cached model results skip discovery. Model-request budgets and output validation remain enforced.

## Persistence and refresh

PostgreSQL retains registrations, immutable snapshots, and registry audit events. Metadata/schema digests expose changes. Failed refreshes preserve the previous snapshot for inspection and immediately exclude the registration from discovery. Enable/disable and refresh updates use generation checks, so a late probe cannot undo a committed disable or newer result. Network probes run outside database locks.

Background polling runs bounded batches of four probes and schedules refreshes roughly five minutes apart. Metadata older than 15 minutes is excluded. This is cached discovery health, not an invocation-time availability guarantee. Manual refresh is available. Registry audit events currently stay in PostgreSQL and are separate from workflow events exported to SQS.

`REGISTRY_ALLOWED_ORIGINS` is an operator-controlled comma-separated list including scheme and port; defaults permit only the fixtures. Add real service origins deliberately and recreate `api`. Advertised A2A interface origins must also be allowed. Discovery rejects redirects, URL credentials, query strings/fragments, metadata/link-local destinations, and environment proxies. DNS results are checked before dialing. Approved private origins support local networking; production egress policy remains a deployment responsibility.

Remote metadata is bounded and validated. Schema `$ref` targets are never fetched. Reflected bearer credentials cause discovery to fail. Agent Card signature verification, OAuth acquisition, per-agent identities, and authorization to execute discovered capabilities remain outside this registry.

## Verification

```sh
make registry-smoke
python3 scripts/registry-smoke.py --recovery
```

Checks cover concurrent registration, both MCP versions and A2A card shapes, malformed metadata, origin restrictions, read-only credentials, search/pagination, enable/disable, MCP catalog access, and discovery inside a real Temporal/Python run. Recovery testing temporarily stops the MCP fixture and restarts the API. Successful runs write `.local/registry-smoke-result.json`. Tests require deterministic model mode and use only local fixtures.

See the [protocol client README](../go/internal/discovery/README.md) for exact limits and official protocol references, and the [runtime contract](../contracts/runtime-v1.md) for the business execution boundary.
