package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestA2ATaskAdmissionValidation(t *testing.T) {
	valid := a2aAdmission{MessageID: "message-1", OperationID: "operation-1", Topic: "durable agents"}
	if err := validateA2AAdmission(valid); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"message", "operation", "context", "empty-topic", "long-topic", "nul-topic", "invalid-utf8"} {
		bad := valid
		switch field {
		case "message":
			bad.MessageID = ""
		case "operation":
			bad.OperationID = "../another-operation"
		case "context":
			bad.ContextID = strings.Repeat("c", 129)
		case "empty-topic":
			bad.Topic = " \t\n"
		case "long-topic":
			bad.Topic = strings.Repeat("é", 513)
		case "nul-topic":
			bad.Topic = "hello\x00world"
		case "invalid-utf8":
			bad.Topic = string([]byte{0xff})
		}
		if validateA2AAdmission(bad) == nil {
			t.Errorf("accepted invalid %s", field)
		}
	}
}

func TestA2ATaskCompletionValidation(t *testing.T) {
	claim := uuid.NewString()
	for _, valid := range []a2aCompletion{
		{ClaimToken: claim, State: "completed", Result: json.RawMessage(`{"summary":"actual result"}`)},
		{ClaimToken: claim, State: "failed", FailureCode: "webhook_outcome_unknown"},
	} {
		if err := validateA2ACompletion(valid); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []a2aCompletion{
		{ClaimToken: "bad", State: "failed", FailureCode: "webhook_outcome_unknown"},
		{ClaimToken: claim, State: "working"},
		{ClaimToken: claim, State: "completed", Result: json.RawMessage(`null`)},
		{ClaimToken: claim, State: "completed", Result: json.RawMessage(`[]`)},
		{ClaimToken: claim, State: "completed", Result: json.RawMessage(`{"summary":"\u0000"}`)},
		{ClaimToken: claim, State: "completed", Result: json.RawMessage(`{"summary":"` + strings.Repeat("x", 32769) + `"}`)},
		{ClaimToken: claim, State: "failed", FailureCode: "arbitrary error with secrets"},
		{ClaimToken: claim, State: "failed", FailureCode: "webhook_outcome_unknown", Result: json.RawMessage(`{}`)},
	} {
		if validateA2ACompletion(invalid) == nil {
			t.Fatalf("accepted invalid completion: %+v", invalid)
		}
	}
}

func TestA2ATaskRoutesRequireDedicatedIdentity(t *testing.T) {
	s := &Server{Config: Config{APIKey: "operator", ControlToken: "control", ExecutorControlToken: "executor", DiscoveryToken: "reader", A2AControlToken: "gateway"}}
	paths := []string{"/internal/a2a/tasks", "/internal/a2a/tasks/bad", "/internal/a2a/tasks/bad/claim", "/internal/a2a/tasks/bad/complete", "/internal/a2a/tasks/bad/cancel"}
	for _, path := range paths {
		for _, token := range []string{"", "operator", "control", "executor", "reader"} {
			req := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
			if path == "/internal/a2a/tasks/bad" {
				req.Method = "GET"
			}
			req.Header.Set("Authorization", "Bearer "+token)
			res := httptest.NewRecorder()
			s.Routes().ServeHTTP(res, req)
			if res.Code != 401 {
				t.Fatalf("identity %q admitted %s: %d", token, path, res.Code)
			}
		}
	}
	for _, path := range []string{"/v1/runs", "/v1/registry/mcp-servers", "/internal/model-turns/reserve", "/internal/operations/bad/claim"} {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer gateway")
		res := httptest.NewRecorder()
		s.Routes().ServeHTTP(res, req)
		if res.Code != 401 {
			t.Fatalf("gateway credential escaped its scope: %s returned %d", path, res.Code)
		}
	}
}

func TestA2APostgresTaskLifecycle(t *testing.T) {
	dsn := os.Getenv("A2A_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set A2A_TEST_DATABASE_URL to run the real PostgreSQL admission/claim/receipt test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	tenant := "a2a-test-" + uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM a2a_tasks WHERE tenant_id=$1`, tenant)
		pool.Close()
	})
	if _, err = pool.Exec(ctx, a2aSchema); err != nil {
		t.Fatal(err)
	}
	config := Config{TenantID: tenant, A2AControlToken: "gateway-test-token"}
	s := &Server{Config: config, DB: pool}
	call := func(server *Server, method, path string, body any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer gateway-test-token")
		res := httptest.NewRecorder()
		server.Routes().ServeHTTP(res, req)
		var result map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
			t.Errorf("invalid response: %v", err)
		}
		return res.Code, result
	}
	input := a2aAdmission{MessageID: "msg-1", OperationID: "op-1", Topic: "durable agents"}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var ids []string
	created := 0
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, result := call(s, "POST", "/internal/a2a/tasks", input)
			mu.Lock()
			defer mu.Unlock()
			if status == 201 {
				created++
			} else if status != 200 {
				t.Errorf("admission failed: %d %+v", status, result)
				return
			}
			ids = append(ids, result["task_id"].(string))
		}()
	}
	wg.Wait()
	if created != 1 || len(ids) != 12 {
		t.Fatalf("unexpected duplicate admission: created=%d results=%d", created, len(ids))
	}
	id := ids[0]
	for _, got := range ids {
		if got != id {
			t.Fatal("duplicate admitted different tasks")
		}
	}
	changed := input
	changed.Topic = "changed"
	if code, _ := call(s, "POST", "/internal/a2a/tasks", changed); code != 409 {
		t.Fatal("same message changed input accepted")
	}
	changed = input
	changed.MessageID = "another-message"
	if code, _ := call(s, "POST", "/internal/a2a/tasks", changed); code != 409 {
		t.Fatal("same operation admitted twice")
	}
	claims := 0
	claimToken := ""
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, result := call(s, "POST", "/internal/a2a/tasks/"+id+"/claim", map[string]any{})
			if code != 200 {
				t.Errorf("claim failed: %d", code)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if result["claimed"] == true {
				claims++
				claimToken = result["claim_token"].(string)
			}
		}()
	}
	wg.Wait()
	if claims != 1 {
		t.Fatalf("expected exclusive dispatch; got %d claims", claims)
	}
	if code, _ := call(s, "POST", "/internal/a2a/tasks/"+id+"/cancel", map[string]any{}); code != 409 {
		t.Fatal("claimed task reported canceled")
	}
	completion := a2aCompletion{ClaimToken: claimToken, State: "completed", Result: json.RawMessage(`{"summary":"actual result"}`)}
	for range 2 {
		if code, _ := call(s, "POST", "/internal/a2a/tasks/"+id+"/complete", completion); code != 200 {
			t.Fatal("valid receipt or its repeat rejected")
		}
	}
	completion.Result = json.RawMessage(`{"summary":"different result"}`)
	if code, _ := call(s, "POST", "/internal/a2a/tasks/"+id+"/complete", completion); code != 409 {
		t.Fatal("task completion overwritten")
	}
	// A new server instance reads the exact same durable outcome.
	restarted := &Server{Config: config, DB: pool}
	if code, result := call(restarted, "GET", "/internal/a2a/tasks/"+id, nil); code != 200 || result["state"] != "completed" {
		t.Fatalf("task lost after server recreation: %d %+v", code, result)
	}
	_, uncertain := call(s, "POST", "/internal/a2a/tasks", a2aAdmission{MessageID: "msg-2", OperationID: "op-2", Topic: "uncertain"})
	uncertainID := uncertain["task_id"].(string)
	_, oldClaim := call(s, "POST", "/internal/a2a/tasks/"+uncertainID+"/claim", map[string]any{})
	if _, err = pool.Exec(ctx, `UPDATE a2a_tasks SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, uncertainID); err != nil {
		t.Fatal(err)
	}
	if code, result := call(restarted, "GET", "/internal/a2a/tasks/"+uncertainID, nil); code != 200 || result["state"] != "failed" || result["failure_code"] != "webhook_outcome_unknown" {
		t.Fatalf("expired claim lost uncertainty: %d %+v", code, result)
	}
	if _, result := call(s, "POST", "/internal/a2a/tasks/"+uncertainID+"/claim", map[string]any{}); result["claimed"] != false {
		t.Fatal("uncertain webhook dispatch was retried")
	}
	completion.ClaimToken = oldClaim["claim_token"].(string)
	if code, _ := call(s, "POST", "/internal/a2a/tasks/"+uncertainID+"/complete", completion); code != http.StatusConflict {
		t.Fatal("late receipt overwrote expired claim")
	}
	_, pending := call(s, "POST", "/internal/a2a/tasks", a2aAdmission{MessageID: "msg-3", OperationID: "op-3", Topic: "cancel before dispatch"})
	pendingID := pending["task_id"].(string)
	if code, result := call(s, "POST", "/internal/a2a/tasks/"+pendingID+"/cancel", map[string]any{}); code != 200 || result["state"] != "canceled" {
		t.Fatal("pending task cancellation failed")
	}
	if _, result := call(s, "POST", "/internal/a2a/tasks/"+pendingID+"/claim", map[string]any{}); result["claimed"] != false {
		t.Fatal("canceled task dispatched")
	}
}
