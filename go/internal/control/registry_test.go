package control

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"orchestrator/internal/discovery"
	"strings"
	"testing"
)

func TestRegistryReadIdentityCannotMutate(t *testing.T) {
	s := &Server{Config: Config{APIKey: "operator-key", ControlToken: "control-key", ExecutorControlToken: "executor-key", DiscoveryToken: "reader-key"}}
	for _, path := range []string{"/v1/registry/mcp-servers", "/v1/registry/a2a-agents", "/v1/runs", "/internal/discovery"} {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		if path == "/internal/discovery" {
			req.Method = "GET"
		}
		req.Header.Set("Authorization", "Bearer reader-key")
		res := httptest.NewRecorder()
		s.Routes().ServeHTTP(res, req)
		if res.Code != 401 {
			t.Fatalf("read credential admitted %s with %d", path, res.Code)
		}
	}
	for _, token := range []string{"", "executor-key", "control-key"} {
		req := httptest.NewRequest("GET", "/v1/discovery", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		s.Routes().ServeHTTP(res, req)
		if res.Code != 401 {
			t.Fatalf("unauthorized credential admitted catalog with %d", res.Code)
		}
	}
}

func TestRegistryConfigurationValidation(t *testing.T) {
	good := registrationInput{Name: "local-tools", Tags: []string{"research", "local", "research"}}
	if err := validateRegistrationInput("mcp", &good); err != nil {
		t.Fatal(err)
	}
	if good.ProtocolVersion != "2025-11-25" || strings.Join(good.Tags, ",") != "local,research" {
		t.Fatalf("unexpected normalized config: %+v", good)
	}
	for _, bad := range []registrationInput{
		{Name: "../escape"}, {Name: "valid", CredentialRef: "orchestrator/local/runtime"},
		{Name: "valid", ProtocolVersion: "unknown"}, {Name: "valid", Tags: []string{"nested/tag"}},
	} {
		if validateRegistrationInput("mcp", &bad) == nil {
			t.Fatalf("unsafe registry configuration accepted: %+v", bad)
		}
	}
}

func TestCatalogFiltersAndCursor(t *testing.T) {
	cursor := base64.RawURLEncoding.EncodeToString([]byte("mcp/local-tools/research.search"))
	req := httptest.NewRequest("GET", "/v1/discovery?kind=mcp&q=RESEARCH&tag=local&limit=2&cursor="+cursor, nil)
	f, err := parseCatalogFilter(req)
	if err != nil {
		t.Fatal(err)
	}
	if f.Query != "research" || f.Limit != 2 || f.After != "mcp/local-tools/research.search" {
		t.Fatalf("unexpected filters: %+v", f)
	}
	for _, query := range []string{"kind=mcp&kind=a2a", "limit=0", "limit=129", "cursor=!!!", "tag=%00", "kind=unknown", "endpoint=http://host"} {
		if _, err := parseCatalogFilter(httptest.NewRequest("GET", "/v1/discovery?"+query, nil)); err == nil {
			t.Fatalf("unsafe filter accepted: %s", query)
		}
	}
	if _, err := parseCatalogFilter(httptest.NewRequest("GET", "/v1/discovery?tag=Data%20Analysis", nil)); err != nil {
		t.Fatal("remote skill tags should be searchable verbatim")
	}
	entry := CatalogEntry{Kind: "mcp", QualifiedName: "mcp/local-tools/text.summarize", Description: "Research summary", Tags: []string{"local"}}
	if !matchesCatalog(entry, f) {
		t.Fatal("eligible entry did not match")
	}
	entry.QualifiedName = f.After
	if matchesCatalog(entry, f) {
		t.Fatal("cursor returned the same entry twice")
	}
}

func TestCatalogKeepsSchemasAndCredentialsSeparated(t *testing.T) {
	reg := Registration{ID: "id", Kind: "mcp", Name: "local-tools", Endpoint: "http://private-service/mcp", CredentialRef: "orchestrator/registry/private", Tags: []string{"local"}, SnapshotDigest: strings.Repeat("a", 64), Snapshot: &discovery.Snapshot{ProtocolVersion: "2025-11-25", Tools: []discovery.Tool{
		{Name: "small", Description: "small tool", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "large", Description: "large tool", InputSchema: json.RawMessage(`{"type":"object","description":"` + strings.Repeat("x", 9000) + `"}`)},
	}}}
	entries := registrationCapabilities(reg)
	if len(entries) != 2 || entries[0].QualifiedName != "mcp/local-tools/large" || len(entries[0].InputSchema) != 0 || len(entries[1].InputSchema) == 0 {
		t.Fatal("catalog must retain small schemas and leave large schemas to resolution")
	}
	raw, _ := json.Marshal(entries)
	if strings.Contains(string(raw), "private-service") || strings.Contains(string(raw), "credential_ref") || strings.Contains(string(raw), "orchestrator/registry") {
		t.Fatal("catalog leaked transport or credential details")
	}
}

func TestRegistryMetadataHandlesCaseSensitiveSchemasButRejectsNUL(t *testing.T) {
	if !postgresJSONSafe([]byte(`{"properties":{"Name":{},"name":{}}}`)) {
		t.Fatal("case-sensitive schema rejected")
	}
	for _, bad := range []string{`{"description":"\u0000"}`, `{"properties":{"\u0000":{}}}`, `["\u0000"]`, `not-json`} {
		if postgresJSONSafe([]byte(bad)) {
			t.Fatalf("unsafe jsonb metadata accepted: %s", bad)
		}
	}
}
