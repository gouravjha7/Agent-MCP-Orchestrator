package control

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"orchestrator/internal/discovery"
)

func serveCatalogMCP(t *testing.T, raw string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	server := &Server{}
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(raw))
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	if err := server.catalogMCP(response, request); err != nil {
		if problem, ok := err.(apiError); ok {
			write(response, problem.code, map[string]string{"error": problem.message})
		} else {
			t.Fatal(err)
		}
	}
	return response
}

func catalogResponse(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCatalogMCPInitializeNegotiatesPinnedVersion(t *testing.T) {
	response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":"init-1","method":"initialize","params":{"protocolVersion":"2099-01-01","capabilities":{},"clientInfo":{"name":"test","version":"1","title":"Example"},"_meta":{"custom":{"future":true}}}}`, nil)
	body := catalogResponse(t, response)
	if response.Code != http.StatusOK || body["id"] != "init-1" {
		t.Fatalf("unexpected initialization response: %d %s", response.Code, response.Body.String())
	}
	result := body["result"].(map[string]any)
	if result["protocolVersion"] != catalogMCPVersion || result["capabilities"].(map[string]any)["tools"] == nil {
		t.Fatalf("missing pinned protocol or tools capability: %#v", result)
	}
	if response.Header().Get("MCP-Session-Id") != "" {
		t.Fatal("stateless catalog must not mint session ids")
	}
}

func TestCatalogMCPListsOnlyReadOnlyCatalogTools(t *testing.T) {
	response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, map[string]string{"MCP-Protocol-Version": catalogMCPVersion})
	result := catalogResponse(t, response)["result"].(map[string]any)
	tools := result["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["name"] != "catalog.search" || tools[1].(map[string]any)["name"] != "catalog.resolve" {
		t.Fatalf("unexpected catalog tools: %#v", tools)
	}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		if tool["inputSchema"].(map[string]any)["additionalProperties"] != false || tool["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Fatalf("tool schema or read-only annotation missing: %#v", tool)
		}
	}
	if _, exists := result["nextCursor"]; exists {
		t.Fatal("fixed catalog tools must not imply another page")
	}
}

func TestCatalogMCPNotificationsHaveNoJSONRPCResponse(t *testing.T) {
	for _, method := range []string{"notifications/initialized", "notifications/cancelled", "unknown/notification"} {
		response := serveCatalogMCP(t, `{"jsonrpc":"2.0","method":"`+method+`","params":{}}`, nil)
		if response.Code != http.StatusAccepted || response.Body.Len() != 0 {
			t.Fatalf("notification %q received a response: %d %s", method, response.Code, response.Body.String())
		}
	}
}

func TestCatalogMCPRejectsMalformedAndAmbiguousRequests(t *testing.T) {
	tests := []struct {
		raw  string
		code float64
	}{
		{`{"jsonrpc":`, -32700},
		{`{"jsonrpc":"2.0","id":1,"id":2,"method":"ping"}`, -32700},
		{`[]`, -32600},
		{`null`, -32600},
		{`{"jsonrpc":"1.0","id":1,"method":"ping"}`, -32600},
		{`{"jsonrpc":"2.0","id":null,"method":"ping"}`, -32600},
		{`{"jsonrpc":"2.0","id":true,"method":"ping"}`, -32600},
		{`{"jsonrpc":"2.0","id":1.2,"method":"ping"}`, -32600},
		{`{"jsonrpc":"2.0","id":1,"method":"ping","tenant":"other"}`, -32600},
		{`{"jsonrpc":"2.0","id":1}`, -32600},
	}
	for _, test := range tests {
		response := serveCatalogMCP(t, test.raw, nil)
		body := catalogResponse(t, response)
		if response.Code != http.StatusBadRequest || body["error"].(map[string]any)["code"] != test.code || body["id"] != nil {
			t.Fatalf("bad request accepted or misclassified: %s -> %d %s", test.raw, response.Code, response.Body.String())
		}
	}
	response := serveCatalogMCP(t, strings.Repeat("x", 262145), nil)
	if response.Code != http.StatusBadRequest {
		t.Fatal("oversized request accepted")
	}
}

func TestCatalogMCPRejectsBrowserOriginsAndUnsupportedHeaders(t *testing.T) {
	for _, origin := range []string{"https://example.com", "http://localhost:18080", "null", ""} {
		response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"Origin": origin})
		if response.Code != http.StatusForbidden {
			t.Fatalf("browser origin %q accepted", origin)
		}
	}
	response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"MCP-Protocol-Version": "2026-07-28"})
	if response.Code != http.StatusBadRequest {
		t.Fatal("unsupported protocol header accepted")
	}
}

func TestCatalogMCPRejectsForwardingAndInvalidArgumentsBeforeDatabaseAccess(t *testing.T) {
	tests := []string{
		`{"name":"research.search","arguments":{"query":"example"}}`,
		`{"name":"catalog.search","arguments":{"kind":"other"}}`,
		`{"name":"catalog.search","arguments":{"kind":null}}`,
		`{"name":"catalog.search","arguments":{"tenant_id":"other"}}`,
		`{"name":"catalog.search","arguments":{"limit":0}}`,
		`{"name":"catalog.search","arguments":{"limit":129}}`,
		`{"name":"catalog.search","arguments":{"limit":null}}`,
		`{"name":"catalog.search","arguments":{"q":42}}`,
		`{"name":"catalog.search","arguments":{"tag":null}}`,
		`{"name":"catalog.search","arguments":{"tag":""}}`,
		`{"name":"catalog.search","arguments":{"cursor":"%invalid"}}`,
		`{"name":"catalog.search","arguments":null}`,
		`{"name":"catalog.resolve","arguments":{}}`,
		`{"name":"catalog.resolve","arguments":{"registration_id":"not-a-uuid"}}`,
		`{"name":"catalog.resolve","arguments":{"registration_id":"11111111-1111-1111-1111-111111111111","endpoint":"http://other"}}`,
	}
	for _, params := range tests {
		response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":"call-1","method":"tools/call","params":`+params+`}`, nil)
		body := catalogResponse(t, response)
		if response.Code != http.StatusOK || body["id"] != "call-1" || body["error"].(map[string]any)["code"] != float64(-32602) {
			t.Fatalf("invalid tool call accepted: %s -> %s", params, response.Body.String())
		}
	}
	for _, method := range []string{"registration/create", "tools/forward", "server/discover"} {
		response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":4,"method":"`+method+`"}`, nil)
		if catalogResponse(t, response)["error"].(map[string]any)["code"] != float64(-32601) {
			t.Fatalf("unsupported method %s accepted", method)
		}
	}
}

func TestCatalogMCPPingAndInvalidParams(t *testing.T) {
	response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":9007199254740993,"method":"ping","params":{"_meta":{"future":true}}}`, nil)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"id":9007199254740993`) {
		t.Fatalf("ping did not preserve integer id: %s", response.Body.String())
	}
	for _, params := range []string{`{"cursor":"unexpected"}`, `null`, `{"unknown":true}`} {
		response := serveCatalogMCP(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":`+params+`}`, nil)
		if catalogResponse(t, response)["error"].(map[string]any)["code"] != float64(-32602) {
			t.Fatalf("invalid list params accepted: %s", params)
		}
	}
}

func TestCatalogMCPArgumentNormalization(t *testing.T) {
	filter, err := catalogSearchArguments(json.RawMessage(`{"kind":"a2a","q":" Research ","tag":"team-a","limit":7}`))
	if err != nil || filter.Kind != "a2a" || filter.Query != "research" || filter.Tag != "team-a" || filter.Limit != 7 {
		t.Fatalf("unexpected filter: %#v %v", filter, err)
	}
	filter, err = catalogSearchArguments(nil)
	if err != nil || filter.Limit != 128 {
		t.Fatalf("default filter failed: %#v %v", filter, err)
	}
	id := "11111111-1111-1111-1111-111111111111"
	if resolved, err := catalogResolveArguments(json.RawMessage(`{"registration_id":"` + id + `"}`)); err != nil || resolved != id {
		t.Fatalf("valid registration id rejected: %s %v", resolved, err)
	}
}

func TestCatalogMCPSearchPaginationAndA2ASkillTags(t *testing.T) {
	after := "a2a/research-agent/summarize"
	cursor := base64.RawURLEncoding.EncodeToString([]byte(after))
	for _, tag := range []string{"Data Analysis", "Résumé 日本"} {
		raw, err := json.Marshal(map[string]any{"kind": "a2a", "tag": tag, "cursor": cursor, "limit": 1})
		if err != nil {
			t.Fatal(err)
		}
		filter, err := catalogSearchArguments(raw)
		if err != nil || filter.Tag != tag || filter.After != after || filter.Limit != 1 {
			t.Fatalf("A2A tag or page cursor rejected: %#v %v", filter, err)
		}
	}
	for _, arguments := range []map[string]any{
		{"cursor": "%invalid"},
		{"cursor": ""},
		{"cursor": strings.Repeat("a", 1025)},
		{"cursor": base64.RawURLEncoding.EncodeToString([]byte("before\x00after"))},
		{"tag": strings.Repeat("x", 129)},
		{"tag": "before\x00after"},
	} {
		raw, _ := json.Marshal(arguments)
		if _, err := catalogSearchArguments(raw); err == nil {
			t.Fatalf("invalid search arguments accepted: %#v", arguments)
		}
	}
	properties := catalogMCPTools()[0]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if properties["cursor"].(map[string]any)["maxLength"] != 1024 || properties["tag"].(map[string]any)["pattern"] != nil {
		t.Fatal("MCP search schema does not expose pagination and free-form skill tags")
	}
}

func TestCatalogMCPResolveRedactsCredentialsAndRequiresFreshSnapshot(t *testing.T) {
	now := time.Now()
	fresh := now.Add(-time.Minute)
	registration := Registration{ID: "example", Enabled: true, Status: "READY", CredentialRef: "orchestrator/registry/private", DiscoveredAt: &fresh, Snapshot: &discovery.Snapshot{}}
	public, available := publicCatalogRegistration(registration, now)
	if !available || public.CredentialRef != "" || registration.CredentialRef == "" {
		t.Fatal("fresh registration was not redacted without mutating source")
	}
	stale := now.Add(-registryFreshness)
	for _, mutate := range []func(*Registration){
		func(r *Registration) { r.Enabled = false },
		func(r *Registration) { r.Status = "ERROR" },
		func(r *Registration) { r.DiscoveredAt = nil },
		func(r *Registration) { r.DiscoveredAt = &stale },
		func(r *Registration) { r.Snapshot = nil },
	} {
		candidate := registration
		mutate(&candidate)
		if _, available := publicCatalogRegistration(candidate, now); available {
			t.Fatal("unavailable registration exposed")
		}
	}
}

func TestCatalogMCPToolResultContainsMatchingTextAndStructuredContent(t *testing.T) {
	response := httptest.NewRecorder()
	catalogMCPToolResult(response, json.RawMessage(`"result-1"`), Catalog{SchemaVersion: "1", Entries: []CatalogEntry{}}, false)
	result := catalogResponse(t, response)["result"].(map[string]any)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var decoded map[string]any
	if json.Unmarshal([]byte(text), &decoded) != nil || decoded["schema_version"] != "1" || result["structuredContent"].(map[string]any)["schema_version"] != "1" || result["isError"] != false {
		t.Fatalf("tool result is not interoperable: %#v", result)
	}
}
