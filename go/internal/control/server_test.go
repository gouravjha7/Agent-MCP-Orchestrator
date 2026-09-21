package control

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRejectAmbiguousJSON(t *testing.T) {
	for _, raw := range []string{
		`{"approved":false,"approved":true}`,
		`{"approved":false,"Approved":true}`,
		`{"topic":"first","TOPIC":"second"}`,
		`{"status":"first","ſtatus":"second"}`,
		`{"key":1,"Key":2}`,
		`{"nested":{"a":1,"A":2}}`,
		`{} {}`, `{"a":`,
	} {
		if uniqueJSON([]byte(raw)) == nil {
			t.Fatalf("accepted ambiguous JSON: %s", raw)
		}
	}
	if err := uniqueJSON([]byte(`{"a":[1,{"b":true}],"c":null}`)); err != nil {
		t.Fatal(err)
	}
}

func TestJSONRejectsPostgresUnsupportedNullCharacters(t *testing.T) {
	for _, raw := range []string{
		`{"topic":"before\u0000after"}`,
		`{"bad\u0000key":"safe"}`,
		`{"nested":{"markdown":"before\u0000after"}}`,
		`{"items":["safe","\u0000"]}`,
	} {
		var input map[string]any
		r := httptest.NewRequest("POST", "/", strings.NewReader(raw))
		err := decode(r, &input)
		var apiErr apiError
		if !errors.As(err, &apiErr) || apiErr.code != 400 || !strings.Contains(apiErr.message, "U+0000") {
			t.Fatalf("Postgres-unsafe JSON was not rejected with a useful client error: %s: %v", raw, err)
		}
	}
	// A literal backslash followed by u0000 is ordinary, storable text.
	var input map[string]any
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"topic":"literal \\u0000 and Unicode café"}`))
	if err := decode(r, &input); err != nil {
		t.Fatalf("valid PostgreSQL text was rejected: %v", err)
	}
}

func TestIdempotencyKeyRejectsPostgresUnsupportedNullCharacter(t *testing.T) {
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("Idempotency-Key", "before\x00after")
	_, err := idempotency(r)
	var apiErr apiError
	if !errors.As(err, &apiErr) || apiErr.code != 400 || !strings.Contains(apiErr.message, "U+0000") {
		t.Fatalf("Postgres-unsafe idempotency key was not rejected: %v", err)
	}
}
func TestRequestRejectsUnknownFields(t *testing.T) {
	var input struct {
		Topic string `json:"topic"`
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"topic":"ok","tenant_id":"other"}`))
	if decode(r, &input) == nil {
		t.Fatal("accepted caller-controlled tenant field")
	}
}
func TestDistinctServiceIdentities(t *testing.T) {
	s := &Server{Config: Config{APIKey: "public", ControlToken: "worker", ExecutorControlToken: "executor"}}
	for _, path := range []string{"/v1/runs", "/internal/model-turns/reserve", "/internal/operations/x/claim"} {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer wrong")
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s accepted unauthenticated call", path)
		}
	}
}
func TestBoundedModelOutput(t *testing.T) {
	valid := Decision{Title: "report", Markdown: "content", ModelMode: "deterministic"}
	if err := validateDecision(valid); err != nil {
		t.Fatal(err)
	}
	valid.Markdown = strings.Repeat("x", 32769)
	if validateDecision(valid) == nil {
		t.Fatal("unbounded output accepted")
	}
}
