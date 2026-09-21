import json
import threading
import unittest
import urllib.error
import urllib.request

from server import MODERN_PROTOCOL_VERSION, PROTOCOL_VERSION, FixtureServer


class HTTPFixtureTest(unittest.TestCase):
    mode = "mcp"

    @classmethod
    def setUpClass(cls):
        cls.server = FixtureServer(
            ("127.0.0.1", 0), mode=cls.mode, public_base_url="http://example.invalid"
        )
        cls.base_url = f"http://127.0.0.1:{cls.server.server_port}"
        cls.server.public_base_url = cls.base_url
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join(timeout=2)

    def request(self, path, payload=None, *, headers=None, raw=None):
        request_headers = {
            "Accept": "application/json, text/event-stream",
            "Content-Type": "application/json",
            "MCP-Protocol-Version": PROTOCOL_VERSION,
        }
        request_headers.update(headers or {})
        data = (
            raw
            if raw is not None
            else json.dumps(payload).encode()
            if payload
            else None
        )
        request = urllib.request.Request(
            self.base_url + path, data=data, headers=request_headers
        )
        try:
            response = self.opener.open(request, timeout=2)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            body = response.read()
            return response.status, json.loads(body) if body else None

    def rpc(self, method, *, params=None, path="/mcp", request_id=1):
        request = {"jsonrpc": "2.0", "method": method, "params": params or {}}
        if request_id is not None:
            request["id"] = request_id
        return self.request(path, request)

    def test_health_and_origin_validation(self):
        self.assertEqual(
            self.request("/healthz"), (200, {"status": "ok", "mode": self.mode})
        )
        status, _ = self.request(
            "/healthz", headers={"Origin": "https://malicious.invalid"}
        )
        self.assertEqual(status, 403)


class MCPFixtureTest(HTTPFixtureTest):
    def test_fallback_initialize_and_two_page_discovery(self):
        status, body = self.rpc("server/discover", request_id="discover")
        self.assertEqual(
            (status, body["id"], body["error"]["code"]), (200, "discover", -32601)
        )
        status, body = self.rpc(
            "initialize",
            params={
                "protocolVersion": PROTOCOL_VERSION,
                "capabilities": {},
                "clientInfo": {"name": "registry-test", "version": "1.0"},
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(body["result"]["protocolVersion"], PROTOCOL_VERSION)
        self.assertIn("tools", body["result"]["capabilities"])
        self.assertEqual(
            self.rpc("notifications/initialized", request_id=None), (202, None)
        )
        status, first = self.rpc("tools/list")
        self.assertEqual(status, 200)
        status, second = self.rpc(
            "tools/list", params={"cursor": first["result"]["nextCursor"]}
        )
        self.assertEqual(status, 200)
        tools = first["result"]["tools"] + second["result"]["tools"]
        self.assertEqual(
            [tool["name"] for tool in tools], ["research.search", "text.summarize"]
        )
        self.assertNotIn("nextCursor", second["result"])
        for tool in tools:
            self.assertEqual(tool["inputSchema"]["type"], "object")

    def test_no_execution_or_unbounded_stream(self):
        self.assertEqual(self.rpc("tools/call")[1]["error"]["code"], -32601)
        self.assertEqual(self.request("/mcp")[0], 405)

    def test_failure_fixtures(self):
        self.assertEqual(self.rpc("initialize", path="/mcp-broken")[0], 503)
        _, page = self.rpc(
            "tools/list", path="/mcp-loop", params={"cursor": "summary-page"}
        )
        self.assertEqual(page["result"]["nextCursor"], "summary-page")

    def test_invalid_payload_and_cursor(self):
        self.assertEqual(
            self.request("/mcp", raw=b"{bad-json")[1]["error"]["code"], -32700
        )
        self.assertEqual(self.request("/mcp", raw=b"[]")[1]["error"]["code"], -32600)
        self.assertEqual(
            self.rpc("tools/list", params={"cursor": "unknown"})[1]["error"]["code"],
            -32602,
        )
        self.assertEqual(
            self.rpc("tools/list", params={"cursor": []})[1]["error"]["code"], -32602
        )
        self.assertEqual(self.request("/mcp", raw=b"x" * 65_537)[0], 413)

    def test_protocol_header_is_required_after_initialization(self):
        status, _ = self.request(
            "/mcp",
            {"jsonrpc": "2.0", "id": 1, "method": "tools/list"},
            headers={"MCP-Protocol-Version": "invalid"},
        )
        self.assertEqual(status, 400)

    def modern_rpc(self, method, *, cursor=None, headers=None):
        request_headers = {
            "MCP-Protocol-Version": MODERN_PROTOCOL_VERSION,
            "Mcp-Method": method,
        }
        request_headers.update(headers or {})
        params = {
            "_meta": {
                "io.modelcontextprotocol/protocolVersion": MODERN_PROTOCOL_VERSION,
                "io.modelcontextprotocol/clientCapabilities": {},
                "io.modelcontextprotocol/clientInfo": {
                    "name": "test",
                    "version": "1.0.0",
                },
            }
        }
        if cursor is not None:
            params["cursor"] = cursor
        return self.request(
            "/mcp-modern",
            {"jsonrpc": "2.0", "id": "modern-test", "method": method, "params": params},
            headers=request_headers,
        )

    def test_modern_discovery_and_pagination(self):
        status, body = self.modern_rpc("server/discover")
        self.assertEqual(status, 200)
        self.assertEqual(body["result"]["supportedVersions"], [MODERN_PROTOCOL_VERSION])
        self.assertEqual(body["result"]["resultType"], "complete")
        _, first = self.modern_rpc("tools/list")
        _, second = self.modern_rpc("tools/list", cursor=first["result"]["nextCursor"])
        self.assertEqual(first["result"]["tools"][0]["name"], "research.search")
        self.assertEqual(second["result"]["tools"][0]["name"], "text.summarize")
        self.assertNotIn("nextCursor", second["result"])

    def test_modern_metadata_and_headers_are_enforced(self):
        status, body = self.rpc("server/discover", path="/mcp-modern")
        self.assertEqual((status, body["error"]["code"]), (400, -32602))
        status, body = self.modern_rpc(
            "server/discover", headers={"Mcp-Method": "tools/list"}
        )
        self.assertEqual((status, body["error"]["code"]), (400, -32020))
        status, body = self.modern_rpc("tools/call")
        self.assertEqual((status, body["error"]["code"]), (404, -32601))


class A2AFixtureTest(HTTPFixtureTest):
    mode = "a2a"

    def test_modern_card_and_same_origin_interface(self):
        status, card = self.request("/.well-known/agent-card.json")
        self.assertEqual(status, 200)
        self.assertEqual(card["name"], "local-research-agent")
        self.assertEqual(
            [skill["id"] for skill in card["skills"]], ["research", "summarize"]
        )
        self.assertEqual(
            card["supportedInterfaces"],
            [
                {
                    "url": self.base_url + "/a2a",
                    "protocolBinding": "JSONRPC",
                    "protocolVersion": "1.0",
                }
            ],
        )
        self.assertEqual(card["capabilities"], {})

    def test_legacy_card(self):
        status, card = self.request("/legacy-card.json")
        self.assertEqual(status, 200)
        self.assertEqual(card["protocolVersion"], "0.3.0")
        self.assertEqual(card["url"], self.base_url + "/a2a")
        self.assertEqual(card["preferredTransport"], "JSONRPC")

    def test_invalid_card_and_no_task_execution(self):
        status, card = self.request("/bad-card.json")
        self.assertEqual(status, 200)
        self.assertNotIn("supportedInterfaces", card)
        status, body = self.rpc("SendMessage", path="/a2a")
        self.assertEqual((status, body["error"]["code"]), (200, -32601))


if __name__ == "__main__":
    unittest.main()
