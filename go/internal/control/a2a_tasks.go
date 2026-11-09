package control

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed a2a_schema.sql
var a2aSchema string

// One configured bearer credential maps to this stable principal. Rotating the
// credential must not change ownership or erase idempotency. Multi-principal
// gateways must derive this value from verified credentials, never request JSON.
const a2aCaller = "n8n-a2a-caller"

var a2aIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

type a2aTask struct {
	ID             string          `json:"task_id"`
	MessageID      string          `json:"message_id"`
	OperationID    string          `json:"operation_id"`
	ContextID      string          `json:"context_id"`
	Topic          string          `json:"topic"`
	State          string          `json:"state"`
	Result         json.RawMessage `json:"result,omitempty"`
	FailureCode    string          `json:"failure_code,omitempty"`
	LeaseExpiresAt *time.Time      `json:"lease_expires_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type a2aAdmission struct {
	MessageID   string `json:"message_id"`
	OperationID string `json:"operation_id"`
	ContextID   string `json:"context_id,omitempty"`
	Topic       string `json:"topic"`
}

func validateA2AAdmission(in a2aAdmission) error {
	if !a2aIdentifier.MatchString(in.MessageID) || !a2aIdentifier.MatchString(in.OperationID) || (in.ContextID != "" && !a2aIdentifier.MatchString(in.ContextID)) {
		return problem(422, "invalid A2A message, operation or context identifier")
	}
	if !utf8.ValidString(in.Topic) || strings.TrimSpace(in.Topic) == "" || len(in.Topic) > 2048 || utf8.RuneCountInString(in.Topic) > 512 || strings.ContainsRune(in.Topic, 0) {
		return problem(422, "topic must contain 1..512 characters and at most 2048 bytes")
	}
	return nil
}

func (s *Server) bindA2ARoutes(bind func(string, string, handler)) {
	bind("POST /internal/a2a/tasks", "a2a-gateway", s.admitA2ATask)
	bind("GET /internal/a2a/tasks/{task}", "a2a-gateway", s.getA2ATask)
	bind("POST /internal/a2a/tasks/{task}/claim", "a2a-gateway", s.claimA2ATask)
	bind("POST /internal/a2a/tasks/{task}/complete", "a2a-gateway", s.completeA2ATask)
	bind("POST /internal/a2a/tasks/{task}/cancel", "a2a-gateway", s.cancelA2ATask)
}

const a2aTaskColumns = `id,message_id,operation_id,context_id,topic,state,result,failure_code,lease_expires_at,created_at,updated_at`

func scanA2ATask(row scanner) (a2aTask, error) {
	var task a2aTask
	err := row.Scan(&task.ID, &task.MessageID, &task.OperationID, &task.ContextID, &task.Topic, &task.State, &task.Result, &task.FailureCode, &task.LeaseExpiresAt, &task.CreatedAt, &task.UpdatedAt)
	return task, err
}

func (s *Server) expireA2ATask(ctx context.Context, id string) error {
	_, err := s.DB.Exec(ctx, `UPDATE a2a_tasks SET state='failed',failure_code='webhook_outcome_unknown',updated_at=now() WHERE id=$1 AND tenant_id=$2 AND caller_id=$3 AND state='working' AND lease_expires_at <= now()`, id, s.Config.TenantID, a2aCaller)
	return err
}

func (s *Server) readA2ATask(ctx context.Context, id string) (a2aTask, error) {
	if _, err := uuid.Parse(id); err != nil {
		return a2aTask{}, pgx.ErrNoRows
	}
	if err := s.expireA2ATask(ctx, id); err != nil {
		return a2aTask{}, err
	}
	return scanA2ATask(s.DB.QueryRow(ctx, `SELECT `+a2aTaskColumns+` FROM a2a_tasks WHERE id=$1 AND tenant_id=$2 AND caller_id=$3`, id, s.Config.TenantID, a2aCaller))
}

func (s *Server) admitA2ATask(w http.ResponseWriter, r *http.Request) error {
	var in a2aAdmission
	if err := decode(r, &in); err != nil {
		return err
	}
	if err := validateA2AAdmission(in); err != nil {
		return err
	}
	raw, _ := json.Marshal(in)
	requestHash := digest(raw)
	contextID := in.ContextID
	if contextID == "" {
		contextID = uuid.NewString()
	}
	id := uuid.NewString()
	row, err := s.DB.Exec(r.Context(), `INSERT INTO a2a_tasks(id,tenant_id,caller_id,message_id,operation_id,context_id,topic,request_hash,state) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'submitted') ON CONFLICT(tenant_id,caller_id,message_id) DO NOTHING`, id, s.Config.TenantID, a2aCaller, in.MessageID, in.OperationID, contextID, in.Topic, requestHash)
	if err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			return problem(409, "operation_id is already assigned to another message")
		}
		return err
	}
	created := row.RowsAffected() == 1
	if !created {
		var storedHash string
		if err := s.DB.QueryRow(r.Context(), `SELECT id,request_hash FROM a2a_tasks WHERE tenant_id=$1 AND caller_id=$2 AND message_id=$3`, s.Config.TenantID, a2aCaller, in.MessageID).Scan(&id, &storedHash); err != nil {
			return err
		}
		if storedHash != requestHash {
			return problem(409, "message_id was already admitted with different input")
		}
	}
	task, err := s.readA2ATask(r.Context(), id)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	write(w, status, task)
	return nil
}

func (s *Server) getA2ATask(w http.ResponseWriter, r *http.Request) error {
	task, err := s.readA2ATask(r.Context(), r.PathValue("task"))
	if err != nil {
		return err
	}
	write(w, 200, task)
	return nil
}

func (s *Server) claimA2ATask(w http.ResponseWriter, r *http.Request) error {
	var empty struct{}
	if err := decode(r, &empty); err != nil {
		return err
	}
	id := r.PathValue("task")
	if _, err := uuid.Parse(id); err != nil {
		return pgx.ErrNoRows
	}
	claim := uuid.NewString()
	row, err := s.DB.Exec(r.Context(), `UPDATE a2a_tasks SET state='working',claim_token=$4,lease_expires_at=now()+interval '60 seconds',updated_at=now() WHERE id=$1 AND tenant_id=$2 AND caller_id=$3 AND state='submitted'`, id, s.Config.TenantID, a2aCaller, claim)
	if err != nil {
		return err
	}
	claimed := row.RowsAffected() == 1
	if !claimed {
		claim = ""
	}
	task, err := s.readA2ATask(r.Context(), id)
	if err != nil {
		return err
	}
	write(w, 200, struct {
		Claimed    bool    `json:"claimed"`
		ClaimToken string  `json:"claim_token,omitempty"`
		Task       a2aTask `json:"task"`
	}{claimed, claim, task})
	return nil
}

type a2aCompletion struct {
	ClaimToken  string          `json:"claim_token"`
	State       string          `json:"state"`
	Result      json.RawMessage `json:"result,omitempty"`
	FailureCode string          `json:"failure_code,omitempty"`
}

func validateA2ACompletion(in a2aCompletion) error {
	if _, err := uuid.Parse(in.ClaimToken); err != nil {
		return problem(422, "invalid task claim")
	}
	if in.State == "completed" {
		var result map[string]any
		if in.FailureCode != "" || len(in.Result) == 0 || len(in.Result) > 32768 || json.Unmarshal(in.Result, &result) != nil || result == nil || !postgresJSONSafe(in.Result) {
			return problem(422, "completed tasks require a bounded JSON object result")
		}
		return nil
	}
	if in.State != "failed" || len(in.Result) != 0 || in.FailureCode != "webhook_outcome_unknown" {
		return problem(422, "invalid terminal task outcome")
	}
	return nil
}

func (s *Server) completeA2ATask(w http.ResponseWriter, r *http.Request) error {
	var in a2aCompletion
	if err := decode(r, &in); err != nil {
		return err
	}
	if err := validateA2ACompletion(in); err != nil {
		return err
	}
	id := r.PathValue("task")
	if _, err := uuid.Parse(id); err != nil {
		return pgx.ErrNoRows
	}
	// Normalize JSON before hashing so harmless object ordering or whitespace does
	// not turn a repeated receipt into a conflicting outcome.
	if len(in.Result) > 0 {
		var normalized any
		if err := json.Unmarshal(in.Result, &normalized); err != nil {
			return err
		}
		in.Result, _ = json.Marshal(normalized)
	}
	raw, _ := json.Marshal(in)
	completionHash := digest(raw)
	row, err := s.DB.Exec(r.Context(), `UPDATE a2a_tasks SET state=$5,result=$6,failure_code=$7,completion_hash=$8,updated_at=now() WHERE id=$1 AND tenant_id=$2 AND caller_id=$3 AND claim_token=$4 AND state='working' AND lease_expires_at>now()`, id, s.Config.TenantID, a2aCaller, in.ClaimToken, in.State, nullableJSON(in.Result), in.FailureCode, completionHash)
	if err != nil {
		return err
	}
	if row.RowsAffected() == 0 {
		var stored string
		if err = s.DB.QueryRow(r.Context(), `SELECT completion_hash FROM a2a_tasks WHERE id=$1 AND tenant_id=$2 AND caller_id=$3`, id, s.Config.TenantID, a2aCaller).Scan(&stored); err != nil {
			return err
		}
		if stored != completionHash {
			return problem(409, "task outcome is final or claim expired")
		}
	}
	task, err := s.readA2ATask(r.Context(), id)
	if err != nil {
		return err
	}
	write(w, 200, task)
	return nil
}

func nullableJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return []byte(raw)
}

func (s *Server) cancelA2ATask(w http.ResponseWriter, r *http.Request) error {
	var empty struct{}
	if err := decode(r, &empty); err != nil {
		return err
	}
	id := r.PathValue("task")
	if _, err := uuid.Parse(id); err != nil {
		return pgx.ErrNoRows
	}
	// Cancellation wins only before the dispatch claim. Once the webhook may
	// have run, no local flag can truthfully promise that its effect was stopped.
	row, err := s.DB.Exec(r.Context(), `UPDATE a2a_tasks SET state='canceled',updated_at=now() WHERE id=$1 AND tenant_id=$2 AND caller_id=$3 AND state='submitted'`, id, s.Config.TenantID, a2aCaller)
	if err != nil {
		return err
	}
	task, err := s.readA2ATask(r.Context(), id)
	if err != nil {
		return err
	}
	if row.RowsAffected() == 0 && task.State != "canceled" {
		return problem(409, "task cannot be canceled after dispatch or completion")
	}
	write(w, 200, task)
	return nil
}
