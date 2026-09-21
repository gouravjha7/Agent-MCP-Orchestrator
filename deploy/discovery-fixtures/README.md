# Local discovery fixtures

These deterministic containers exercise registration, capability discovery, pagination,
and validation. They do not call models, execute MCP tools, or run A2A tasks. Descriptions
in their advertised metadata make this limitation explicit.

The image has no dependencies beyond Python's standard library. Compose runs separate
containers with `MODE=mcp` and `MODE=a2a`, listening internally on port `8090`. Set
`PUBLIC_BASE_URL` to the service's reachable HTTP origin; the default is
`http://fixture-${MODE}:8090`. Agent interface URLs use this configured origin rather
than the untrusted request Host header. These fixtures have no authentication and
belong on the private local Docker network.

| Mode | Endpoint | Behavior |
| --- | --- | --- |
| Both | `GET /healthz` | Reports fixture mode and readiness. |
| MCP | `POST /mcp` | MCP `2025-11-25` initialization, initialized notification, and two `tools/list` pages. |
| MCP | `POST /mcp-modern` | MCP `2026-07-28` metadata and header validation, `server/discover`, and two `tools/list` pages. |
| MCP | `POST /mcp-broken` | Always returns HTTP 503 for discovery failure tests. |
| MCP | `POST /mcp-loop` | Repeats the second page cursor to test bounded pagination. |
| A2A | `GET /.well-known/agent-card.json` | A2A 1.0 card with `research` and `summarize` skills. |
| A2A | `GET /legacy-card.json` | A2A 0.3.0 card for compatibility tests. |
| A2A | `GET /bad-card.json` | Invalid metadata for card validation tests. |
| A2A | `POST /a2a` | Returns a method-not-found error; execution is unavailable. |

The `/mcp` fixture rejects `server/discover` with JSON-RPC `-32601` because that
endpoint supports the explicitly selected 2025 protocol. It returns JSON responses,
acknowledges `notifications/initialized` with HTTP 202 and an empty body,
and requires `MCP-Protocol-Version: 2025-11-25` after initialization. Its tool pages
contain `research.search` and `text.summarize`. `tools/call` returns method-not-found.
The fixture returns HTTP 405 to MCP GET requests because it does not provide an SSE
stream. Pagination cursors are fixed metadata, so discovery does not mutate server state.

Run the HTTP tests from the repository root:

```sh
python3 -m unittest discover -s deploy/discovery-fixtures -v
docker build --target test -f deploy/discovery-fixtures/Dockerfile .
```

The implementation follows the discovery shapes in the official
[MCP lifecycle](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle),
[tool discovery](https://modelcontextprotocol.io/specification/2025-11-25/server/tools),
[HTTP transport](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports),
[MCP 2026 discovery](https://modelcontextprotocol.io/specification/2026-07-28/server/discover),
[MCP 2026 HTTP headers](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http),
[A2A 1.0 Agent Card](https://a2a-protocol.org/latest/specification/#441-agentcard), and
[A2A 0.3 specification](https://a2a-protocol.org/v0.3.0/specification/).
These are deliberately limited discovery test doubles, not complete protocol servers.
