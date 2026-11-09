package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"orchestrator/internal/discovery"
)

type capabilityInput struct {
	RegistrationID string          `json:"registration_id"`
	CapabilityID   string          `json:"capability_id"`
	SnapshotDigest string          `json:"snapshot_digest"`
	Arguments      json.RawMessage `json:"arguments"`
	Timeout        int             `json:"approval_timeout_seconds"`
}

type capabilityRecord struct {
	OperationID    string          `json:"operation_id"`
	RegistrationID string          `json:"registration_id"`
	Kind           string          `json:"kind"`
	CapabilityID   string          `json:"capability_id"`
	SnapshotDigest string          `json:"snapshot_digest"`
	Arguments      json.RawMessage `json:"arguments"`
	Outcome        string          `json:"outcome"`
	Result         json.RawMessage `json:"result,omitempty"`
	ErrorCode      string          `json:"error_code,omitempty"`
}

type capabilityIdentity struct {
	RunID  string `json:"run_id"`
	Digest string `json:"action_digest"`
}
type capabilityCompletion struct {
	RunID     string          `json:"run_id"`
	Digest    string          `json:"action_digest"`
	Outcome   string          `json:"outcome"`
	Result    json.RawMessage `json:"result"`
	ErrorCode string          `json:"error_code"`
}

func readCapability(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, operation string) (capabilityRecord, error) {
	var c capabilityRecord
	err := q.QueryRow(ctx, `SELECT operation_id,registration_id,kind,capability_id,snapshot_digest,arguments,outcome,result,error_code FROM capability_operations WHERE operation_id=$1`, operation).Scan(&c.OperationID, &c.RegistrationID, &c.Kind, &c.CapabilityID, &c.SnapshotDigest, &c.Arguments, &c.Outcome, &c.Result, &c.ErrorCode)
	return c, err
}

func canonicalObject(raw json.RawMessage, limit int) (map[string]any, json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > limit || uniqueJSON(raw) != nil {
		return nil, nil, problem(422, "invalid bounded JSON object")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value map[string]any
	if d.Decode(&value) != nil || value == nil {
		return nil, nil, problem(422, "expected JSON object")
	}
	canonical, err := json.Marshal(value)
	if len(canonical) > limit {
		return nil, nil, problem(422, "canonical JSON object exceeds limit")
	}
	return value, canonical, err
}

// No loader is configured: schema references cannot read files or access the network.
func validateToolArguments(schema, arguments json.RawMessage) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return problem(422, "invalid tool schema")
	}
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(nil)
	if err = compiler.AddResource("https://schemas.orchestrator.invalid/tool", doc); err != nil {
		return problem(422, "unsupported tool schema")
	}
	compiled, err := compiler.Compile("https://schemas.orchestrator.invalid/tool")
	if err != nil {
		return problem(422, "tool schema could not be compiled without external references")
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(arguments))
	if err != nil {
		return problem(422, "invalid tool arguments")
	}
	if compiled.Validate(value) != nil {
		return problem(422, "arguments do not match registered tool schema")
	}
	return nil
}

func freshRegistration(reg Registration) bool {
	return reg.Enabled && reg.Status == "READY" && reg.Snapshot != nil && reg.DiscoveredAt != nil && time.Since(*reg.DiscoveredAt) < registryFreshness
}

func capabilityEndpoint(reg Registration, capability string, args json.RawMessage) (string, error) {
	if !freshRegistration(reg) {
		return "", problem(409, "registration is disabled, unhealthy, or stale")
	}
	if reg.Kind == "mcp" {
		if reg.Snapshot.ProtocolVersion == discovery.MCPVersionModern {
			return "", problem(422, "MCP execution currently requires the initialize-based protocol")
		}
		for _, tool := range reg.Snapshot.Tools {
			if tool.Name == capability {
				return reg.Endpoint, validateToolArguments(tool.InputSchema, args)
			}
		}
	} else {
		found := false
		for _, skill := range reg.Snapshot.Skills {
			if skill.ID == capability {
				found = true
			}
		}
		if found {
			var input struct {
				Topic       string `json:"topic"`
				OperationID string `json:"operation_id"`
			}
			d := json.NewDecoder(bytes.NewReader(args))
			d.DisallowUnknownFields()
			if d.Decode(&input) != nil || len(strings.TrimSpace(input.Topic)) == 0 || len(input.Topic) > 2048 || utf8.RuneCountInString(input.Topic) > 512 {
				return "", problem(422, "A2A research input requires a bounded topic")
			}
			for _, iface := range reg.Snapshot.Interfaces {
				if iface.ProtocolVersion == "0.3" && iface.ProtocolBinding == "JSONRPC" {
					return iface.URL, nil
				}
			}
			return "", problem(422, "A2A execution currently requires a 0.3 JSONRPC interface")
		}
	}
	return "", problem(422, "capability is absent from the pinned snapshot")
}

func (s *Server) createCapabilityRun(w http.ResponseWriter, r *http.Request) error {
	key, err := idempotency(r)
	if err != nil {
		return err
	}
	input := capabilityInput{Timeout: 86400}
	if err = decode(r, &input); err != nil {
		return err
	}
	if _, err = uuid.Parse(input.RegistrationID); err != nil || input.CapabilityID == "" || len(input.CapabilityID) > 256 || len(input.SnapshotDigest) != 64 || input.Timeout < 1 || input.Timeout > 604800 {
		return problem(422, "invalid capability identity or execution limits")
	}
	args, canonical, err := canonicalObject(input.Arguments, 32<<10)
	if err != nil {
		return err
	}
	if _, ok := args["operation_id"]; ok {
		return problem(422, "operation_id is allocated by the orchestrator")
	}
	input.Arguments = canonical
	body, _ := json.Marshal(input)
	hash := digest(append([]byte("capability-run@1\n"), body...))
	ctx := r.Context()
	var oldID, oldHash, oldStatus string
	err = s.DB.QueryRow(ctx, `SELECT id,request_hash,status FROM runs WHERE tenant_id=$1 AND idempotency_key=$2`, s.Config.TenantID, key).Scan(&oldID, &oldHash, &oldStatus)
	if err == nil {
		if oldHash != hash {
			return problem(409, "idempotency key reused with different input")
		}
		write(w, 202, map[string]string{"run_id": oldID, "status": oldStatus})
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	reg, err := s.readRegistration(ctx, input.RegistrationID)
	if err != nil {
		return err
	}
	if reg.SnapshotDigest != input.SnapshotDigest {
		return problem(409, "metadata snapshot changed")
	}
	opID := uuid.NewString()
	args["operation_id"] = opID
	arguments, _ := json.Marshal(args)
	if len(arguments) > 32<<10 {
		return problem(422, "arguments including operation identity exceed limit")
	}
	if _, err = capabilityEndpoint(reg, input.CapabilityID, arguments); err != nil {
		return err
	}
	bound, _ := json.Marshal(map[string]any{"version": "capability-call@1", "registration_id": reg.ID, "kind": reg.Kind, "capability_id": input.CapabilityID, "snapshot_digest": reg.SnapshotDigest, "arguments": json.RawMessage(arguments)})
	action := digest(bound)
	id := uuid.NewString()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	inserted, err := tx.Exec(ctx, `INSERT INTO runs(id,tenant_id,idempotency_key,request_hash,topic,max_model_requests,approval_timeout_seconds,status) VALUES($1,$2,$3,$4,$5,1,$6,'WAITING_APPROVAL') ON CONFLICT(tenant_id,idempotency_key) DO NOTHING`, id, s.Config.TenantID, key, hash, reg.Kind+"/"+reg.Name+"/"+input.CapabilityID, input.Timeout)
	if err != nil {
		return err
	}
	if inserted.RowsAffected() == 0 {
		if err = tx.QueryRow(ctx, `SELECT id,request_hash,status FROM runs WHERE tenant_id=$1 AND idempotency_key=$2`, s.Config.TenantID, key).Scan(&oldID, &oldHash, &oldStatus); err != nil {
			return err
		}
		if oldHash != hash {
			return problem(409, "idempotency key reused with different input")
		}
		write(w, 202, map[string]string{"run_id": oldID, "status": oldStatus})
		return nil
	}
	var expiry time.Time
	err = tx.QueryRow(ctx, `INSERT INTO operations(id,run_id,action_digest,content,content_sha256,artifact_key,expires_at) VALUES($1,$2,$3,$4,$3,'',NOW()+($5*INTERVAL '1 second')) RETURNING expires_at`, opID, id, action, string(bound), input.Timeout).Scan(&expiry)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO capability_operations(operation_id,registration_id,kind,capability_id,snapshot_digest,arguments) VALUES($1,$2,$3,$4,$5,$6)`, opID, reg.ID, reg.Kind, input.CapabilityID, reg.SnapshotDigest, arguments)
	if err != nil {
		return err
	}
	if err = command(ctx, tx, id, "start-capability", map[string]any{"run_id": id, "operation_id": opID, "action_digest": action, "kind": reg.Kind, "expires_at": expiry, "approval_timeout_seconds": input.Timeout}); err != nil {
		return err
	}
	if err = event(ctx, tx, id, "approval.requested", map[string]string{"operation_id": opID, "action_digest": action, "status": "WAITING_APPROVAL", "kind": reg.Kind}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 202, map[string]string{"run_id": id, "status": "WAITING_APPROVAL"})
	return nil
}

// claimCapability resolves credentials and probes outside locks, then serializes
// dispatch with cancellation, approval, and registry enable/refresh changes.
// A lost claim response never grants a second remote dispatch.
func (s *Server) claimCapability(ctx context.Context, id string, in capabilityIdentity, kind string) (map[string]any, error) {
	c, err := readCapability(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	if c.Kind != kind {
		return nil, problem(409, "wrong execution transport")
	}
	// Receipts must remain readable even if the server is now disabled/unavailable.
	if c.Outcome != "" {
		return s.capabilityReceipt(ctx, id, in)
	}
	// Resolve interrupted dispatches before any dependency probe. An unavailable
	// or subsequently disabled server cannot turn an admitted effect into a new
	// call, or hide its uncertain outcome behind a discovery error.
	opBefore, err := readOperation(ctx, s.DB, in.RunID)
	if err != nil {
		return nil, err
	}
	if opBefore.ID != id || opBefore.ActionDigest != in.Digest {
		return nil, problem(409, "operation binding mismatch")
	}
	if opBefore.State == "DISPATCHED" || opBefore.State == "UNKNOWN" {
		return s.finishCapability(ctx, id, capabilityCompletion{RunID: in.RunID, Digest: in.Digest, Outcome: "UNKNOWN", Result: json.RawMessage(`{}`), ErrorCode: "dispatch_outcome_unknown"})
	}
	reg, err := s.readRegistration(ctx, c.RegistrationID)
	if err != nil {
		return nil, err
	}
	if reg.SnapshotDigest != c.SnapshotDigest {
		return nil, problem(409, "metadata snapshot changed")
	}
	endpoint, err := capabilityEndpoint(reg, c.CapabilityID, c.Arguments)
	if err != nil {
		return nil, err
	}
	bearer, err := s.registryCredential(ctx, reg.CredentialRef)
	if err != nil {
		return nil, err
	}
	live, err := s.Discovery.Discover(ctx, reg.Kind, reg.Endpoint, bearer, reg.RequestedProtocol)
	if err != nil {
		return nil, problem(503, "capability preflight failed")
	}
	liveBytes, _ := json.Marshal(live)
	if digest(liveBytes) != c.SnapshotDigest {
		return nil, problem(409, "remote metadata changed; refresh registration and create a new proposal")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, in.RunID, true)
	if err != nil {
		return nil, err
	}
	op, err := readOperation(ctx, tx, in.RunID)
	if err != nil {
		return nil, err
	}
	if op.ID != id || op.ActionDigest != in.Digest {
		return nil, problem(409, "operation binding mismatch")
	}
	c, err = readCapability(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if c.Outcome != "" {
		return capabilityReceiptValue(c), nil
	}
	if op.State == "DISPATCHED" || op.State == "UNKNOWN" {
		if _, err = tx.Exec(ctx, `UPDATE operations SET state='UNKNOWN' WHERE id=$1`, id); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE capability_operations SET outcome='UNKNOWN',error_code='dispatch_outcome_unknown' WHERE operation_id=$1`, id); err != nil {
			return nil, err
		}
		if err = event(ctx, tx, run.ID, "capability.unknown", map[string]string{"operation_id": id}); err != nil {
			return nil, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, err
		}
		return nil, problem(409, "dispatch already admitted; outcome requires reconciliation")
	}
	if run.Cancelled || terminal(run.Status) || op.Approval != "approved" || time.Now().After(op.ExpiresAt) {
		return nil, problem(409, "dispatch not authorized")
	}
	var enabled bool
	var status, snapshot string
	var generation int64
	var discovered *time.Time
	err = tx.QueryRow(ctx, `SELECT enabled,status,snapshot_digest,generation,discovered_at FROM registrations WHERE id=$1 AND tenant_id=$2 FOR SHARE`, reg.ID, s.Config.TenantID).Scan(&enabled, &status, &snapshot, &generation, &discovered)
	if err != nil {
		return nil, err
	}
	if !enabled || status != "READY" || snapshot != c.SnapshotDigest || generation != reg.Generation || discovered == nil || time.Since(*discovered) > registryFreshness {
		return nil, problem(409, "registration changed during dispatch")
	}
	if _, err = tx.Exec(ctx, `UPDATE operations SET state='DISPATCHED' WHERE id=$1`, id); err != nil {
		return nil, err
	}
	if err = event(ctx, tx, run.ID, "capability.dispatch_intent", map[string]string{"operation_id": id, "kind": kind}); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return map[string]any{"state": "execute", "kind": kind, "endpoint": endpoint, "protocol_version": reg.Snapshot.ProtocolVersion, "bearer_token": bearer, "capability_id": c.CapabilityID, "arguments": c.Arguments}, nil
}

func capabilityReceiptValue(c capabilityRecord) map[string]any {
	result := c.Result
	if len(result) == 0 {
		result = json.RawMessage(`{}`)
	}
	return map[string]any{"state": "completed", "outcome": c.Outcome, "result": result, "error_code": c.ErrorCode}
}
func (s *Server) capabilityReceipt(ctx context.Context, id string, in capabilityIdentity) (map[string]any, error) {
	run, err := s.readRun(ctx, s.DB, in.RunID, false)
	if err != nil {
		return nil, err
	}
	op, err := readOperation(ctx, s.DB, run.ID)
	if err != nil {
		return nil, err
	}
	if op.ID != id || op.ActionDigest != in.Digest {
		return nil, problem(409, "operation binding mismatch")
	}
	c, err := readCapability(ctx, s.DB, id)
	if err != nil {
		return nil, err
	}
	return capabilityReceiptValue(c), nil
}
func (s *Server) claimRemote(w http.ResponseWriter, r *http.Request) error {
	var in capabilityIdentity
	if err := decode(r, &in); err != nil {
		return err
	}
	result, err := s.claimCapability(r.Context(), r.PathValue("operation"), in, "mcp")
	if err != nil {
		return err
	}
	write(w, 200, result)
	return nil
}
func (s *Server) finishCapability(ctx context.Context, id string, in capabilityCompletion) (map[string]any, error) {
	if in.Outcome != "SUCCEEDED" && in.Outcome != "FAILED" && in.Outcome != "UNKNOWN" {
		return nil, problem(422, "invalid capability outcome")
	}
	if len(in.ErrorCode) > 100 || strings.IndexFunc(in.ErrorCode, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	}) >= 0 {
		return nil, problem(422, "invalid error code")
	}
	_, result, err := canonicalObject(in.Result, 128<<10)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, in.RunID, true)
	if err != nil {
		return nil, err
	}
	op, err := readOperation(ctx, tx, run.ID)
	if err != nil {
		return nil, err
	}
	if op.ID != id || op.ActionDigest != in.Digest {
		return nil, problem(409, "completion binding mismatch")
	}
	c, err := readCapability(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if c.Outcome != "" && c.Outcome != "UNKNOWN" {
		_, prior, e := canonicalObject(c.Result, 128<<10)
		if e != nil {
			return nil, e
		}
		if c.Outcome != in.Outcome || c.ErrorCode != in.ErrorCode || !bytes.Equal(prior, result) {
			return nil, problem(409, "conflicting completion")
		}
		return capabilityReceiptValue(c), nil
	}
	if op.State != "DISPATCHED" && op.State != "UNKNOWN" {
		return nil, problem(409, "operation was never admitted for dispatch")
	}
	if _, err = tx.Exec(ctx, `UPDATE capability_operations SET outcome=$2,result=$3,error_code=$4 WHERE operation_id=$1`, id, in.Outcome, result, in.ErrorCode); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `UPDATE operations SET state=$2,completed_at=NOW() WHERE id=$1`, id, in.Outcome); err != nil {
		return nil, err
	}
	if err = event(ctx, tx, run.ID, "capability.completed", map[string]string{"operation_id": id, "outcome": in.Outcome}); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	c.Outcome = in.Outcome
	c.Result = result
	c.ErrorCode = in.ErrorCode
	return capabilityReceiptValue(c), nil
}
func (s *Server) completeRemote(w http.ResponseWriter, r *http.Request) error {
	var in capabilityCompletion
	if err := decode(r, &in); err != nil {
		return err
	}
	c, err := readCapability(r.Context(), s.DB, r.PathValue("operation"))
	if err != nil {
		return err
	}
	if c.Kind != "mcp" {
		return problem(409, "wrong execution transport")
	}
	result, err := s.finishCapability(r.Context(), r.PathValue("operation"), in)
	if err != nil {
		return err
	}
	write(w, 200, result)
	return nil
}

func (s *Server) delegateRemote(w http.ResponseWriter, r *http.Request) error {
	var in capabilityIdentity
	if err := decode(r, &in); err != nil {
		return err
	}
	id := r.PathValue("operation")
	claim, err := s.claimCapability(r.Context(), id, in, "a2a")
	if err != nil {
		return err
	}
	if claim["state"] == "completed" {
		write(w, 200, claim)
		return nil
	}
	endpoint := claim["endpoint"].(string)
	bearer := claim["bearer_token"].(string)
	rpc := map[string]any{"jsonrpc": "2.0", "id": id, "method": "message/send", "params": map[string]any{"message": map[string]any{"role": "user", "messageId": id, "parts": []any{map[string]any{"kind": "data", "data": claim["arguments"]}}}}}
	result, callErr := s.Discovery.CallA2A(r.Context(), endpoint, bearer, rpc)
	completion := capabilityCompletion{RunID: in.RunID, Digest: in.Digest, Outcome: "UNKNOWN", Result: json.RawMessage(`{}`), ErrorCode: "a2a_outcome_unknown"}
	if callErr == nil {
		completion.Result = result
		var task struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Outcome string `json:"outcome"`
			} `json:"metadata"`
			Status struct {
				State string `json:"state"`
			} `json:"status"`
		}
		if json.Unmarshal(result, &task) == nil && task.Kind == "task" {
			switch task.Status.State {
			case "completed":
				completion.Outcome = "SUCCEEDED"
				completion.ErrorCode = ""
			case "failed", "rejected", "canceled":
				completion.Outcome = "FAILED"
				completion.ErrorCode = "a2a_task_failed"
			}
			if task.Metadata.Outcome == "unknown" {
				completion.Outcome = "UNKNOWN"
				completion.ErrorCode = "a2a_outcome_unknown"
			}
		}
	}
	// Persist uncertain outcomes even if the waiting HTTP client disconnected.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	receipt, err := s.finishCapability(ctx, id, completion)
	if err != nil {
		return err
	}
	write(w, 200, receipt)
	return nil
}
