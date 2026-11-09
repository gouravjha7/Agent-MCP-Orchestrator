package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This test deliberately uses disabled registrations and no Cloud/Discovery
// clients: completing or reconciling a previously admitted operation must not
// need another probe or any remote execution.
func TestPostgresCapabilityReceipts(t *testing.T) {
	dsn := os.Getenv("A2A_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set A2A_TEST_DATABASE_URL to test actual PostgreSQL capability receipts")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	tenant := "capability-test-" + uuid.NewString()
	t.Cleanup(func() {
		// Keep deletion scoped to the isolated test tenant and preserve existing
		// application data, schema, registrations and audit history.
		for _, query := range []string{
			`DELETE FROM capability_operations WHERE operation_id IN (SELECT o.id FROM operations o JOIN runs r ON r.id=o.run_id WHERE r.tenant_id=$1)`,
			`DELETE FROM events WHERE run_id IN (SELECT id FROM runs WHERE tenant_id=$1)`,
			`DELETE FROM commands WHERE run_id IN (SELECT id FROM runs WHERE tenant_id=$1)`,
			`DELETE FROM operations WHERE run_id IN (SELECT id FROM runs WHERE tenant_id=$1)`,
			`DELETE FROM runs WHERE tenant_id=$1`,
			`DELETE FROM registration_events WHERE tenant_id=$1`,
			`DELETE FROM registration_snapshots WHERE registration_id IN (SELECT id FROM registrations WHERE tenant_id=$1)`,
			`DELETE FROM registrations WHERE tenant_id=$1`,
		} {
			if _, err := pool.Exec(ctx, query, tenant); err != nil {
				t.Errorf("test cleanup failed: %v", err)
			}
		}
		pool.Close()
	})
	if _, err := pool.Exec(ctx, schema); err != nil {
		t.Fatal(err)
	}
	s := &Server{Config: Config{TenantID: tenant, ExecutorControlToken: "executor-test", ControlToken: "control-test", A2AControlToken: "gateway-test"}, DB: pool}
	registrations := map[string]string{}
	for _, kind := range []string{"mcp", "a2a"} {
		id := uuid.NewString()
		_, err := pool.Exec(ctx, `INSERT INTO registrations(id,tenant_id,kind,name,endpoint,config_hash,enabled) VALUES($1,$2,$3,$4,$5,$6,false)`, id, tenant, kind, "test-"+id, "http://disabled.invalid/"+id, strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		registrations[kind] = id
	}
	newOperation := func(kind, state string) (string, capabilityCompletion) {
		run, operation := uuid.NewString(), uuid.NewString()
		digest := strings.Repeat("b", 64)
		_, err := pool.Exec(ctx, `INSERT INTO runs(id,tenant_id,idempotency_key,request_hash,topic,max_model_requests,approval_timeout_seconds,status) VALUES($1,$2,$1,$3,'test capability',1,60,'WAITING_APPROVAL')`, run, tenant, strings.Repeat("c", 64))
		if err != nil {
			t.Fatal(err)
		}
		_, err = pool.Exec(ctx, `INSERT INTO operations(id,run_id,action_digest,content,content_sha256,artifact_key,state,approval,expires_at) VALUES($1,$2,$3,'test binding',$3,'',$4,'approved',now()+interval '60 seconds')`, operation, run, digest, state)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pool.Exec(ctx, `INSERT INTO capability_operations(operation_id,registration_id,kind,capability_id,snapshot_digest,arguments) VALUES($1,$2,$3,'research',$4,'{}')`, operation, registrations[kind], kind, strings.Repeat("d", 64))
		if err != nil {
			t.Fatal(err)
		}
		return operation, capabilityCompletion{RunID: run, Digest: digest, Outcome: "SUCCEEDED", Result: json.RawMessage(`{"reply":"actual result"}`)}
	}
	wantConflict := func(err error) {
		t.Helper()
		var problem apiError
		if !errors.As(err, &problem) || problem.code != 409 {
			t.Fatalf("expected conflict, got %v", err)
		}
	}
	request := func(operation, token string, completion capabilityCompletion) int {
		raw, _ := json.Marshal(completion)
		req := httptest.NewRequest("POST", "/internal/capability-operations/"+operation+"/complete", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		s.Routes().ServeHTTP(res, req)
		return res.Code
	}

	pending, pendingCompletion := newOperation("mcp", "PROPOSED")
	_, err = s.finishCapability(ctx, pending, pendingCompletion)
	wantConflict(err)
	if code := request(pending, "control-test", pendingCompletion); code != 401 {
		t.Fatalf("control identity admitted executor receipt: %d", code)
	}
	if code := request(pending, "gateway-test", pendingCompletion); code != 401 {
		t.Fatalf("gateway identity admitted executor receipt: %d", code)
	}
	if c, err := readCapability(ctx, pool, pending); err != nil || c.Outcome != "" {
		t.Fatal("unadmitted operation acquired an outcome")
	}

	operation, completion := newOperation("mcp", "DISPATCHED")
	mismatch := completion
	mismatch.Digest = strings.Repeat("f", 64)
	_, err = s.finishCapability(ctx, operation, mismatch)
	wantConflict(err)
	_, err = s.capabilityReceipt(ctx, operation, capabilityIdentity{RunID: completion.RunID, Digest: mismatch.Digest})
	wantConflict(err)
	mismatch = completion
	mismatch.RunID = pendingCompletion.RunID
	_, err = s.finishCapability(ctx, operation, mismatch)
	wantConflict(err)
	if code := request(operation, "executor-test", completion); code != 200 {
		t.Fatalf("authorized dispatched receipt rejected: %d", code)
	}
	if code := request(operation, "executor-test", completion); code != 200 {
		t.Fatalf("identical receipt rejected: %d", code)
	}
	mismatch = completion
	mismatch.ErrorCode = "contradictory_error"
	if code := request(operation, "executor-test", mismatch); code != 409 {
		t.Fatalf("conflicting error code accepted: %d", code)
	}
	mismatch = completion
	mismatch.Result = json.RawMessage(`{"reply":"overwritten"}`)
	if code := request(operation, "executor-test", mismatch); code != 409 {
		t.Fatalf("conflicting result accepted: %d", code)
	}

	a2aOperation, a2aCompletion := newOperation("a2a", "DISPATCHED")
	if code := request(a2aOperation, "executor-test", a2aCompletion); code != 409 {
		t.Fatalf("MCP executor completed an A2A operation: %d", code)
	}
	if c, err := readCapability(ctx, pool, a2aOperation); err != nil || c.Outcome != "" {
		t.Fatal("cross-transport receipt changed A2A outcome")
	}

	uncertain, late := newOperation("mcp", "DISPATCHED")
	identity := capabilityIdentity{RunID: late.RunID, Digest: late.Digest}
	receipt, err := s.claimCapability(ctx, uncertain, identity, "mcp")
	if err != nil || receipt["outcome"] != "UNKNOWN" {
		t.Fatalf("lost dispatch did not become uncertain without discovery: %v %+v", err, receipt)
	}
	if _, err := pool.Exec(ctx, `UPDATE runs SET cancelled=true,status='CANCELLED' WHERE id=$1`, late.RunID); err != nil {
		t.Fatal(err)
	}
	receipt, err = s.finishCapability(ctx, uncertain, late)
	if err != nil || receipt["outcome"] != "SUCCEEDED" {
		t.Fatalf("late authentic outcome was lost after cancellation: %v %+v", err, receipt)
	}
	run, err := s.readRun(ctx, pool, late.RunID, false)
	if err != nil || !run.Cancelled || run.Status != "CANCELLED" {
		t.Fatal("late receipt incorrectly rewrote canceled run status")
	}
	// Neither a disabled registration nor another claim may trigger an effect
	// after the authoritative outcome has already been recorded.
	receipt, err = s.claimCapability(ctx, uncertain, identity, "mcp")
	if err != nil || receipt["state"] != "completed" || receipt["outcome"] != "SUCCEEDED" {
		t.Fatalf("late completed receipt was not replayed: %v %+v", err, receipt)
	}
}
