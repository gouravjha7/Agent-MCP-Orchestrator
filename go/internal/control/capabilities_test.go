package control

import (
	"encoding/json"
	"orchestrator/internal/discovery"
	"testing"
	"time"
)

func TestCapabilityArgumentSchema(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"topic":{"type":"string","minLength":1},"operation_id":{"type":"string"}},"required":["topic"],"additionalProperties":false}`)
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{`{"topic":"research","operation_id":"id"}`, true}, {`{"topic":3}`, false}, {`{}`, false}, {`{"topic":"ok","shell":"echo bad"}`, false},
	} {
		if err := validateToolArguments(schema, json.RawMessage(tc.body)); (err == nil) != tc.valid {
			t.Fatalf("arguments %s validity %v: %v", tc.body, tc.valid, err)
		}
	}
	for _, ref := range []string{"file:///etc/passwd", "http://169.254.169.254/latest/meta-data"} {
		external, _ := json.Marshal(map[string]string{"$ref": ref})
		if validateToolArguments(external, json.RawMessage(`{}`)) == nil {
			t.Fatal("external schema reference allowed")
		}
	}
}
func TestCapabilityObjectCanonicalization(t *testing.T) {
	_, one, err := canonicalObject(json.RawMessage(`{"number":9007199254740993,"topic":"a"}`), 1024)
	if err != nil {
		t.Fatal(err)
	}
	_, two, err := canonicalObject(json.RawMessage(`{"topic":"a", "number":9007199254740993}`), 1024)
	if err != nil || string(one) != string(two) {
		t.Fatal("lossy or unstable canonicalization")
	}
	for _, raw := range []string{`null`, `[]`, `{"x":1,"X":2}`, `{"x":"\u0000"}`, `{} {}`} {
		if _, _, err = canonicalObject(json.RawMessage(raw), 1024); err == nil {
			t.Fatalf("accepted invalid object %s", raw)
		}
	}
}
func TestCapabilityEndpointPolicy(t *testing.T) {
	now := time.Now()
	reg := Registration{Enabled: true, Status: "READY", DiscoveredAt: &now, Kind: "a2a", Snapshot: &discovery.Snapshot{Skills: []discovery.Skill{{ID: "research"}}, Interfaces: []discovery.Interface{{URL: "http://gateway:8095/a2a", ProtocolVersion: "0.3", ProtocolBinding: "JSONRPC"}}}}
	args := json.RawMessage(`{"topic":"research","operation_id":"operation"}`)
	if _, err := capabilityEndpoint(reg, "research", args); err != nil {
		t.Fatal(err)
	}
	reg.Enabled = false
	if _, err := capabilityEndpoint(reg, "research", args); err == nil {
		t.Fatal("disabled registration authorized")
	}
	reg.Enabled = true
	old := now.Add(-16 * time.Minute)
	reg.DiscoveredAt = &old
	if _, err := capabilityEndpoint(reg, "research", args); err == nil {
		t.Fatal("stale registration authorized")
	}
	reg.DiscoveredAt = &now
	if _, err := capabilityEndpoint(reg, "unknown", args); err == nil {
		t.Fatal("unknown skill authorized")
	}
	reg.Snapshot.Interfaces[0].ProtocolVersion = "1.0"
	if _, err := capabilityEndpoint(reg, "research", args); err == nil {
		t.Fatal("unsupported invocation dialect authorized")
	}
}
