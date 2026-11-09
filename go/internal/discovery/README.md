# Protocol discovery client

This package retrieves capability metadata for the registry. Discovery never executes tools or agents. The separate `CallA2A` helper performs a bounded JSON-RPC exchange only when called by the admitted capability execution path; it shares the endpoint/DNS policy, rejects reflected credentials, and never retries. MCP execution lives in Rust. OAuth flows and Agent Card signature verification are not implemented. Descriptions, annotations, security declarations, and schemas remain untrusted remote data.

```go
client, err := discovery.NewClient([]string{"https://tools.example.com", "https://agents.example.com"})
snapshot, err := client.Discover(ctx, "mcp", "https://tools.example.com/mcp", bearer)
snapshot, err = client.Discover(ctx, "mcp", "https://tools.example.com/mcp", bearer, "2026-07-28")
snapshot, err = client.Discover(ctx, "a2a", "https://agents.example.com/.well-known/agent-card.json", bearer)
```

The bearer value is optional, is sent only to the configured discovery endpoint, and is never included in returned errors or snapshots. A remote server that reflects the supplied credential into retained metadata causes discovery to fail. The caller resolves credential references and controls their permitted use.

| Protocol | Implemented discovery exchange |
|---|---|
| MCP `2025-11-25` (default) | Streamable HTTP `initialize`, `notifications/initialized`, paginated `tools/list`, optional session header and best effort session `DELETE` |
| MCP `2026-07-28` (explicit) | Stateless `server/discover` and `tools/list`, matching per-request version/client metadata and HTTP headers, exclusion of invalid `x-mcp-header` tool definitions |
| A2A `1.0` | Fetch explicit Agent Card URL; normalize skills, capabilities, modes, security declarations, and ordered `supportedInterfaces` |
| A2A `0.3` | Normalize legacy `url`/`preferredTransport`/`additionalInterfaces` card shape; accept `0.3.0` release spelling |

MCP accepts JSON responses and request-scoped SSE, ending discovery as soon as the matching JSON-RPC response arrives. Earlier MCP discovery versions, stdio, legacy HTTP+SSE, and automatic version fallback are unsupported. A2A interface URLs must be absolute HTTP(S) URLs even for an advertised gRPC binding. The execution control currently selects only 0.3 JSON-RPC interfaces.

All target and advertised interface origins must match the operator allowlist, including scheme and port. Userinfo, query strings, fragments, redirects, and environment proxies are disabled. Link-local, multicast, and unspecified IPs are rejected before dialing, including addresses returned by DNS. Explicitly approved private addresses and loopback support local containers and tests. The allowlist trusts the operator's DNS and services; it is not a replacement for network egress policy.

Bounds are eight seconds for the whole discovery attempt, ten MCP pages, 128 tools or A2A skills, 16 A2A interfaces, 1 MiB per HTTP response, 64 KiB per tool schema, and 512 KiB per normalized snapshot. JSON must have unique object members, valid UTF-8, no NUL strings, and at most 64 nested containers. Schema references are retained as data and never fetched. Schemas receive SHA-256 digests; snapshots receive a separate digest after tool/skill sorting and JSON member normalization. A2A interface order stays intact because it expresses preference. Limits reject incomplete catalogs rather than silently truncating them.

Official protocol references:

- [MCP 2025-11-25 Streamable HTTP](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)
- [MCP 2025-11-25 tools](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)
- [MCP 2026-07-28 discovery](https://modelcontextprotocol.io/specification/2026-07-28/server/discover)
- [MCP 2026-07-28 Streamable HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http)
- [A2A 1.0 Agent Card specification](https://a2a-protocol.org/v1.0.0/specification/#441-agentcard)
- [A2A 0.3 Agent Card specification](https://a2a-protocol.org/v0.3.0/specification/#55-agentcard-object-structure)
