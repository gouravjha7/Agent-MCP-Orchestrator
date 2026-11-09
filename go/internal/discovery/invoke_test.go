package discovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestA2AInvocationBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"valid", `{"jsonrpc":"2.0","id":"operation","result":{"kind":"task","status":{"state":"completed"}}}`, true},
		{"wrong_id", `{"jsonrpc":"2.0","id":"different","result":{}}`, false},
		{"duplicate", `{"jsonrpc":"2.0","id":"operation","result":{},"result":{}}`, false},
		{"reflected_credential", `{"jsonrpc":"2.0","id":"operation","result":{"secret":"test-bearer-secret"}}`, false},
		{"rpc_error", `{"jsonrpc":"2.0","id":"operation","error":{"code":-32603}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-bearer-secret" {
					t.Error("missing scoped bearer")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			c, _ := NewClient([]string{server.URL})
			_, err := c.CallA2A(context.Background(), server.URL, "test-bearer-secret", map[string]any{"jsonrpc": "2.0", "id": "operation", "method": "message/send"})
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected result %v", err)
			}
		})
	}
}
