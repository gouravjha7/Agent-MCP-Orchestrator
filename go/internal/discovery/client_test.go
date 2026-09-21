package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var actual *Error
	if !errors.As(err, &actual) || actual.Code != code {
		t.Fatalf("expected %s, got %v", code, err)
	}
}

func clientFor(t *testing.T, server *httptest.Server) *Client {
	t.Helper()
	client, err := NewClient([]string{server.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.http.CloseIdleConnections)
	return client
}

func TestEndpointPolicy(t *testing.T) {
	client, err := NewClient([]string{"http://fixture-mcp:8090", "https://EXAMPLE.com:443", "http://127.0.0.1:8090", "http://[::1]:8090"})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"http://fixture-mcp:8090/mcp", "https://example.com/mcp", "https://EXAMPLE.com:443/mcp", "http://127.0.0.1:8090/mcp", "http://[::1]:8090/mcp"} {
		if _, err := client.ValidateEndpoint(raw); err != nil {
			t.Errorf("valid origin %s: %v", raw, err)
		}
	}
	for _, raw := range []string{"http://evil:8090/mcp", "http://fixture-mcp:8091/mcp", "https://fixture-mcp:8090/mcp", "http://fixture-mcp.evil:8090/mcp", "http://169.254.169.254/latest/meta-data", "http://[fe80::1]/", "http://0.0.0.0/mcp"} {
		_, err := client.ValidateEndpoint(raw)
		requireCode(t, err, "forbidden_endpoint")
	}
	for _, raw := range []string{"file:///etc/passwd", "http://secret@fixture-mcp:8090/mcp", "http://fixture-mcp:8090/mcp?token=secret", "http://fixture-mcp:8090/mcp?", "http://fixture-mcp:8090/mcp#", "http://fixture-mcp:8090/mcp#fragment", " http://fixture-mcp:8090/mcp", "http://fixture-mcp:8090/\\evil", "http://fixture-mcp:/mcp", "http://fixture-mcp:99999/mcp"} {
		_, err := client.ValidateEndpoint(raw)
		requireCode(t, err, "invalid_endpoint")
	}
	denyAll, _ := NewClient(nil)
	_, err = denyAll.ValidateEndpoint("http://127.0.0.1/")
	requireCode(t, err, "forbidden_endpoint")
	_, err = NewClient([]string{"https://example.com/path"})
	requireCode(t, err, "invalid_endpoint")
}

func TestSafeDialRejectsMetadataIP(t *testing.T) {
	_, err := safeDial(context.Background(), "tcp", "169.254.169.254:80")
	requireCode(t, err, "forbidden_endpoint")
	for _, raw := range []string{"169.254.170.2", "fe80::1", "::", "ff02::1", "224.0.0.1"} {
		if !deniedIP(net.ParseIP(raw)) {
			t.Errorf("should reject %s", raw)
		}
	}
}

func TestDiscoveryNeverFollowsRedirectsOrUsesEnvironmentProxy(t *testing.T) {
	var redirected, proxied atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1); w.WriteHeader(200) }))
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied.Add(1); w.WriteHeader(502) }))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/secret", http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	client, _ := NewClient([]string{source.URL, target.URL})
	_, err := client.Discover(context.Background(), "a2a", source.URL, "bearer-secret")
	requireCode(t, err, "upstream_failure")
	if redirected.Load() != 0 || proxied.Load() != 0 {
		t.Fatal("redirect or proxy received discovery credentials")
	}
}

func TestMCPHandshakeSSEPaginationAndSession(t *testing.T) {
	var initialized, closed atomic.Bool
	var pages atomic.Int32
	const bearer = "secret-discovery-test"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			t.Error("bearer omitted")
		}
		if r.Method == http.MethodDelete {
			if r.Header.Get("MCP-Session-Id") != "session-test" {
				t.Error("session omitted on DELETE")
			}
			closed.Store(true)
			w.WriteHeader(204)
			return
		}
		var request struct {
			ID     string         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Error("invalid request")
		}
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			t.Error("SSE not advertised")
		}
		if request.Method != "initialize" && (r.Header.Get("MCP-Session-Id") != "session-test" || r.Header.Get("MCP-Protocol-Version") != MCPVersionLegacy) {
			t.Error("session or negotiated version omitted")
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case "initialize":
			if request.Params["protocolVersion"] != MCPVersionLegacy {
				t.Error("wrong version")
			}
			w.Header().Set("MCP-Session-Id", "session-test")
			writeRPC(w, request.ID, map[string]any{"protocolVersion": MCPVersionLegacy, "serverInfo": map[string]string{"name": "Fixture", "version": "1"}, "capabilities": map[string]any{"tools": map[string]any{}}})
		case "notifications/initialized":
			initialized.Store(true)
			w.WriteHeader(202)
		case "tools/list":
			if !initialized.Load() {
				t.Error("tools listed before initialized notification")
			}
			pages.Add(1)
			if request.Params["cursor"] == nil {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, ": keepalive\r\n\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}}\r\n\r\n")
				encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"tools": []any{testTool("zeta")}, "nextCursor": "next"}})
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", encoded)
			} else {
				if request.Params["cursor"] != "next" {
					t.Error("cursor not propagated")
				}
				writeRPC(w, request.ID, map[string]any{"tools": []any{testTool("alpha")}})
			}
		default:
			t.Errorf("unexpected method %s", request.Method)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	snapshot, err := clientFor(t, server).Discover(context.Background(), "mcp", server.URL+"/mcp", bearer)
	if err != nil {
		t.Fatal(err)
	}
	if pages.Load() != 2 || !closed.Load() {
		t.Fatal("did not paginate or close session")
	}
	if snapshot.ProtocolVersion != MCPVersionLegacy || len(snapshot.Tools) != 2 || snapshot.Tools[0].Name != "alpha" || len(snapshot.Tools[0].SchemaDigest) != 64 || len(snapshot.MetadataDigest) != 64 {
		t.Fatalf("invalid snapshot: %+v", snapshot)
	}
	if string(snapshot.Tools[0].InputSchema) != `{"properties":{"query":{"type":"string"}},"required":["query"],"type":"object"}` {
		t.Fatal("schema not canonicalized")
	}
}

func testTool(name string) map[string]any {
	return map[string]any{"name": name, "description": "Bounded search", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}, "required": []string{"query"}}}
}

func writeRPC(w http.ResponseWriter, id string, result any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func TestMCPModernMetadataAndUnsupportedVersions(t *testing.T) {
	for _, version := range []string{MCPVersionModern, "2030-01-01"} {
		t.Run(version, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				json.NewDecoder(r.Body).Decode(&request)
				if r.Header.Get("MCP-Protocol-Version") != MCPVersionModern || r.Header.Get("Mcp-Method") != request.Method || r.Header.Get("MCP-Session-Id") != "" {
					t.Error("invalid modern headers")
				}
				meta, ok := request.Params["_meta"].(map[string]any)
				if !ok || meta["io.modelcontextprotocol/protocolVersion"] != MCPVersionModern || meta["io.modelcontextprotocol/clientCapabilities"] == nil {
					t.Error("invalid modern metadata")
				}
				if request.Method == "server/discover" {
					writeRPC(w, request.ID, map[string]any{"resultType": "complete", "supportedVersions": []string{version}, "capabilities": map[string]any{"tools": map[string]any{}}, "_meta": map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{"name": "Modern", "version": "1"}}})
				} else if request.Method == "tools/list" {
					good := testTool("good")
					bad := testTool("bad")
					bad["inputSchema"] = map[string]any{"type": "object", "properties": map[string]any{"secret": map[string]any{"type": "string", "x-mcp-header": "X\r\nInjected"}}}
					writeRPC(w, request.ID, map[string]any{"resultType": "complete", "tools": []any{good, bad}})
				} else {
					t.Errorf("modern discovery sent %s", request.Method)
				}
			}))
			defer server.Close()
			snapshot, err := clientFor(t, server).Discover(context.Background(), "mcp", server.URL, "", MCPVersionModern)
			if version != MCPVersionModern {
				requireCode(t, err, "unsupported_protocol")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.Tools) != 1 || snapshot.Tools[0].Name != "good" {
				t.Fatal("modern invalid header schema was not excluded")
			}
		})
	}
}

func cardFor(base string, legacy bool) map[string]any {
	card := map[string]any{
		"name": "Research agent", "description": "Research and summarize", "version": "1.0.0", "capabilities": map[string]any{"streaming": true},
		"defaultInputModes": []string{"text/plain"}, "defaultOutputModes": []string{"text/plain"},
		"skills": []any{map[string]any{"id": "research", "name": "Research", "description": "Find information", "tags": []string{"search", "research", "search"}}},
	}
	if legacy {
		card["protocolVersion"] = "0.3.0"
		card["url"] = base + "/a2a"
		card["preferredTransport"] = "JSONRPC"
		card["security"] = []any{map[string]any{"bearer": []string{}}}
		card["securitySchemes"] = map[string]any{"bearer": map[string]any{"type": "http", "scheme": "bearer"}}
	} else {
		card["supportedInterfaces"] = []any{map[string]any{"url": base + "/a2a", "protocolVersion": "1.0", "protocolBinding": "JSONRPC", "tenant": "research-team"}}
		card["securityRequirements"] = []any{map[string]any{"schemes": map[string]any{"bearer": map[string]any{"scopes": []string{}}}}}
		card["securitySchemes"] = map[string]any{"bearer": map[string]any{"httpAuthSecurityScheme": map[string]any{"scheme": "Bearer"}}}
	}
	return card
}

func TestA2ACardVersionsAndInheritedModes(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy_%t", legacy), func(t *testing.T) {
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("agent discovery must use GET")
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				json.NewEncoder(w).Encode(cardFor(server.URL, legacy))
			}))
			defer server.Close()
			client := clientFor(t, server)
			snapshot, err := client.Discover(context.Background(), "a2a", server.URL+"/.well-known/agent-card.json", "")
			if err != nil {
				t.Fatal(err)
			}
			version := "1.0"
			if legacy {
				version = "0.3"
			}
			if snapshot.ProtocolVersion != version || len(snapshot.Interfaces) != 1 || len(snapshot.Skills) != 1 || snapshot.Skills[0].InputModes[0] != "text/plain" || len(snapshot.Skills[0].Tags) != 2 || len(snapshot.MetadataDigest) != 64 || len(snapshot.SecuritySchemes) == 0 || len(snapshot.SecurityRequirements) == 0 {
				t.Fatalf("bad card: %+v", snapshot)
			}
			again, err := client.Discover(context.Background(), "a2a", server.URL+"/.well-known/agent-card.json", "", version)
			if err != nil || again.MetadataDigest != snapshot.MetadataDigest {
				t.Fatal("discovery digest is not stable")
			}
			_, err = client.Discover(context.Background(), "a2a", server.URL, "", "2.0")
			requireCode(t, err, "unsupported_protocol")
		})
	}
}

func TestA2ARejectsOffOriginInterfaceAndCredentialReflection(t *testing.T) {
	for _, mode := range []string{"off_origin", "credential", "nul", "duplicate_skill", "missing_modes", "oversized", "duplicate_json"} {
		t.Run(mode, func(t *testing.T) {
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				card := cardFor(server.URL, false)
				switch mode {
				case "off_origin":
					card["supportedInterfaces"] = []any{map[string]any{"url": "http://169.254.169.254/a2a", "protocolVersion": "1.0", "protocolBinding": "JSONRPC"}}
				case "credential":
					card["description"] = "Reflected secret-bearer-value"
				case "nul":
					card["capabilities"] = map[string]any{"unknown": "bad\x00value"}
				case "duplicate_skill":
					card["skills"] = append(card["skills"].([]any), card["skills"].([]any)[0])
				case "missing_modes":
					delete(card, "defaultInputModes")
				case "oversized":
					fmt.Fprint(w, strings.Repeat(" ", MaxResponseBytes+1))
					return
				case "duplicate_json":
					fmt.Fprint(w, `{"name":"first","name":"second"}`)
					return
				}
				json.NewEncoder(w).Encode(card)
			}))
			defer server.Close()
			_, err := clientFor(t, server).Discover(context.Background(), "a2a", server.URL, "secret-bearer-value")
			code := "invalid_metadata"
			if mode == "off_origin" {
				code = "forbidden_endpoint"
			}
			requireCode(t, err, code)
			if strings.Contains(err.Error(), "secret-bearer-value") {
				t.Fatal("credential leaked")
			}
		})
	}
}

func TestContextDeadlineStopsDiscovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := clientFor(t, server).Discover(ctx, "a2a", server.URL, "")
	requireCode(t, err, "upstream_failure")
	if time.Since(started) > time.Second {
		t.Fatal("discovery ignored caller deadline")
	}
}

func TestMCPRejectsInvalidRPCAndPaginationLoops(t *testing.T) {
	for _, mode := range []string{"wrong_id", "duplicate_tool", "cursor_loop", "unsupported", "oversized", "missing_schema", "nul_schema"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ID     string `json:"id"`
					Method string `json:"method"`
				}
				json.NewDecoder(r.Body).Decode(&request)
				if request.Method == "initialize" {
					version := MCPVersionLegacy
					if mode == "unsupported" {
						version = "1900-01-01"
					}
					writeRPC(w, request.ID, map[string]any{"protocolVersion": version, "serverInfo": map[string]any{"name": "Fixture", "version": "1"}, "capabilities": map[string]any{"tools": map[string]any{}}})
					return
				}
				if request.Method == "notifications/initialized" {
					w.WriteHeader(202)
					return
				}
				tool := testTool("search")
				result := map[string]any{"tools": []any{tool}}
				switch mode {
				case "wrong_id":
					request.ID = "wrong-id"
				case "duplicate_tool":
					result["tools"] = []any{tool, tool}
				case "cursor_loop":
					result["nextCursor"] = "loop"
				case "oversized":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, strings.Repeat(" ", MaxResponseBytes+1))
					return
				case "missing_schema":
					delete(tool, "inputSchema")
				case "nul_schema":
					tool["inputSchema"] = map[string]any{"type": "object", "properties": map[string]any{"bad\x00key": map[string]any{"type": "string"}}}
				}
				writeRPC(w, request.ID, result)
			}))
			defer server.Close()
			_, err := clientFor(t, server).Discover(context.Background(), "mcp", server.URL, "")
			code := "invalid_metadata"
			if mode == "unsupported" {
				code = "unsupported_protocol"
			}
			requireCode(t, err, code)
		})
	}
}

func TestSSEStopsAtResultWithoutWaitingForConnectionClose(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ID     string `json:"id"`
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&request)
		if request.Method == "notifications/initialized" {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"protocolVersion": MCPVersionLegacy, "serverInfo": map[string]any{"name": "Fixture", "version": "1"}, "capabilities": map[string]any{}}})
		fmt.Fprintf(w, "data: %s\n\n", encoded)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	started := time.Now()
	snapshot, err := clientFor(t, server).Discover(context.Background(), "mcp", server.URL, "")
	if err != nil || snapshot == nil || time.Since(started) > time.Second {
		t.Fatalf("SSE did not finish at response: %v", err)
	}
}

func TestSafeJSONRejectsAmbiguityAndDeepNesting(t *testing.T) {
	for _, raw := range []string{`{"schema":{"x":1,"x":2}}`, `{"nul":"\u0000"}`, `{"\u0000":"value"}`, `{} {}`, strings.Repeat("[", 66) + "0" + strings.Repeat("]", 66), string([]byte{'"', 0xff, '"'})} {
		var value any
		requireCode(t, safeJSON([]byte(raw), &value), "invalid_metadata")
	}
}

func TestDiscoveryRejectsIncompleteCatalogInsteadOfTruncating(t *testing.T) {
	for _, mode := range []string{"tool_count", "page_count", "schema_size", "metadata_size"} {
		t.Run(mode, func(t *testing.T) {
			page := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ID     string `json:"id"`
					Method string `json:"method"`
				}
				json.NewDecoder(r.Body).Decode(&request)
				if request.Method == "initialize" {
					writeRPC(w, request.ID, map[string]any{"protocolVersion": MCPVersionLegacy, "serverInfo": map[string]any{"name": "Fixture", "version": "1"}, "capabilities": map[string]any{"tools": map[string]any{}}})
					return
				}
				if request.Method == "notifications/initialized" {
					w.WriteHeader(202)
					return
				}
				page++
				tool := testTool(fmt.Sprintf("tool%d", page))
				result := map[string]any{"tools": []any{tool}}
				switch mode {
				case "tool_count":
					tools := []any{}
					for n := 0; n <= MaxTools; n++ {
						tools = append(tools, testTool(fmt.Sprintf("tool%d", n)))
					}
					result["tools"] = tools
				case "page_count":
					result["nextCursor"] = fmt.Sprintf("cursor%d", page)
				case "schema_size":
					tool["inputSchema"] = map[string]any{"type": "object", "description": strings.Repeat("x", 64<<10)}
				case "metadata_size":
					tools := []any{}
					for n := 0; n < 100; n++ {
						largeTool := testTool(fmt.Sprintf("tool%d", n))
						largeTool["description"] = strings.Repeat("x", 8192)
						tools = append(tools, largeTool)
					}
					result["tools"] = tools
				}
				writeRPC(w, request.ID, result)
			}))
			defer server.Close()
			_, err := clientFor(t, server).Discover(context.Background(), "mcp", server.URL, "")
			requireCode(t, err, "invalid_metadata")
			if mode == "page_count" && page != MaxPages {
				t.Fatalf("expected %d bounded pages, got %d", MaxPages, page)
			}
		})
	}
}

func TestModernProtocolErrorIsSanitized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":"discovery-1","error":{"code":-32022,"message":"secret-must-not-leak","data":{"supported":["2030-01-01"]}}}`)
	}))
	defer server.Close()
	_, err := clientFor(t, server).Discover(context.Background(), "mcp", server.URL, "", MCPVersionModern)
	requireCode(t, err, "unsupported_protocol")
	if strings.Contains(err.Error(), "secret") {
		t.Fatal("remote error leaked")
	}
}
