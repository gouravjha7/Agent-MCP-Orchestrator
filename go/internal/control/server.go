package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"orchestrator/internal/discovery"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/client"
)

//go:embed schema.sql
var schema string

type Server struct {
	Config    Config
	DB        *pgxpool.Pool
	Temporal  client.Client
	Cloud     *Cloud
	Discovery *discovery.Client
}
type apiError struct {
	code    int
	message string
}

func (e apiError) Error() string             { return e.message }
func problem(code int, message string) error { return apiError{code, message} }
func digest(data []byte) string              { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func terminal(status string) bool {
	return status == "SUCCEEDED" || status == "FAILED" || status == "CANCELLED" || status == "TIMED_OUT"
}

type Run struct {
	ID               string    `json:"run_id"`
	Tenant           string    `json:"-"`
	Topic            string    `json:"topic"`
	Status           string    `json:"status"`
	MaxModelRequests int       `json:"max_model_requests"`
	ModelRequests    int       `json:"model_requests"`
	ApprovalTimeout  int       `json:"approval_timeout_seconds"`
	Cancelled        bool      `json:"cancel_requested"`
	ArtifactKey      string    `json:"artifact_key,omitempty"`
	Error            string    `json:"error,omitempty"`
	Version          int64     `json:"state_version"`
	CreatedAt        time.Time `json:"created_at"`
}
type Decision struct {
	Title        string `json:"title"`
	Markdown     string `json:"markdown"`
	ModelMode    string `json:"model_mode"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}
type Operation struct {
	ID           string    `json:"operation_id"`
	RunID        string    `json:"-"`
	ActionDigest string    `json:"action_digest"`
	Content      string    `json:"content"`
	ContentSHA   string    `json:"content_sha256"`
	ArtifactKey  string    `json:"artifact_key"`
	State        string    `json:"state"`
	Approval     string    `json:"approval"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func New(ctx context.Context, c Config) (*Server, error) {
	discoveryClient, err := discovery.NewClient(c.RegistryAllowedOrigins)
	if err != nil {
		return nil, err
	}
	db, err := pgxpool.New(ctx, c.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if err = db.Ping(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.Exec(ctx, schema); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.Exec(ctx, a2aSchema); err != nil {
		db.Close()
		return nil, err
	}
	temporal, err := client.Dial(client.Options{HostPort: c.TemporalAddress, Namespace: c.Namespace})
	if err != nil {
		db.Close()
		return nil, err
	}
	cloud, err := NewCloud(ctx, c)
	if err != nil {
		db.Close()
		temporal.Close()
		return nil, err
	}
	return &Server{Config: c, DB: db, Temporal: temporal, Cloud: cloud, Discovery: discoveryClient}, nil
}
func (s *Server) Close() { s.Temporal.Close(); s.DB.Close() }

type handler func(http.ResponseWriter, *http.Request) error

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	bind := func(pattern, identity string, h handler) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			var token string
			switch identity {
			case "public":
				token = s.Config.APIKey
			case "control":
				token = s.Config.ControlToken
			case "executor":
				token = s.Config.ExecutorControlToken
			case "a2a-gateway":
				token = s.Config.A2AControlToken
			case "catalog":
				token = s.Config.DiscoveryToken
				if s.Config.APIKey != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.Config.APIKey)) == 1 {
					token = s.Config.APIKey
				}
			}
			if identity != "" && (token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1) {
				write(w, 401, map[string]string{"error": "unauthorized"})
				return
			}
			if err := h(w, r); err != nil {
				var ae apiError
				if errors.As(err, &ae) {
					write(w, ae.code, map[string]string{"error": ae.message})
				} else if errors.Is(err, pgx.ErrNoRows) {
					write(w, 404, map[string]string{"error": "not found"})
				} else {
					slog.Error("request failed", "route", pattern, "error_type", fmt.Sprintf("%T", err))
					write(w, 503, map[string]string{"error": "service unavailable"})
				}
			}
		})
	}
	bind("GET /healthz", "", func(w http.ResponseWriter, r *http.Request) error {
		write(w, 200, map[string]string{"status": "ok"})
		return nil
	})
	bind("GET /readyz", "", func(w http.ResponseWriter, r *http.Request) error {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := s.DB.Ping(ctx); err != nil {
			return err
		}
		if _, err := s.Temporal.CheckHealth(ctx, &client.CheckHealthRequest{}); err != nil {
			return err
		}
		write(w, 200, map[string]string{"status": "ready"})
		return nil
	})
	bind("POST /v1/runs", "public", s.createRun)
	bind("POST /v1/capability-runs", "public", s.createCapabilityRun)
	bind("GET /v1/runs/{run}", "public", s.getRun)
	bind("POST /v1/runs/{run}/approval", "public", s.approve)
	bind("POST /v1/runs/{run}/cancel", "public", s.cancelRun)
	bind("GET /v1/runs/{run}/events", "public", s.getEvents)
	bind("GET /v1/runs/{run}/artifact", "public", s.getArtifact)
	bind("POST /internal/runs/{run}/status", "control", s.setStatus)
	bind("POST /internal/runs/{run}/prepare", "control", s.prepare)
	bind("POST /internal/model-turns/reserve", "control", s.reserve)
	bind("POST /internal/model-turns/commit", "control", s.commit)
	bind("POST /internal/operations/{operation}/claim", "executor", s.claim)
	bind("POST /internal/operations/{operation}/complete", "executor", s.complete)
	bind("POST /internal/capability-operations/{operation}/claim", "executor", s.claimRemote)
	bind("POST /internal/capability-operations/{operation}/complete", "executor", s.completeRemote)
	bind("POST /internal/capability-operations/{operation}/delegate", "control", s.delegateRemote)
	s.bindA2ARoutes(bind)
	bind("POST /v1/registry/{kind}", "public", s.register)
	bind("GET /v1/registry/{kind}", "public", s.listRegistrations)
	bind("GET /v1/registry/{kind}/{registration}", "public", s.getRegistration)
	bind("PATCH /v1/registry/{kind}/{registration}", "public", s.toggleRegistration)
	bind("POST /v1/registry/{kind}/{registration}/refresh", "public", s.refreshRegistration)
	bind("GET /v1/registry/{kind}/{registration}/events", "public", s.registrationEvents)
	bind("GET /v1/discovery", "catalog", s.discoverCatalog)
	bind("GET /internal/discovery", "control", s.discoverCatalog)
	bind("GET /v1/discovery/{registration}", "catalog", s.resolveRegistration)
	bind("POST /mcp", "catalog", s.catalogMCP)
	return mux
}

func write(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func decode(r *http.Request, value any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 262145))
	if err != nil || len(raw) > 262144 || !utf8.Valid(raw) {
		return problem(400, "invalid or oversized JSON")
	}
	if err = uniqueJSON(raw); err != nil {
		if errors.Is(err, errJSONNullCharacter) {
			return problem(400, errJSONNullCharacter.Error())
		}
		return problem(400, "invalid JSON or duplicate fields")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(value); err != nil {
		return problem(400, "invalid request fields")
	}
	return nil
}

var errJSONNullCharacter = errors.New("JSON strings and keys must not contain U+0000")

// encoding/json matches struct fields with Unicode simple folding. Use the same
// equivalence classes so changing key capitalization cannot bypass duplicate
// checks on policy-relevant fields. PostgreSQL TEXT cannot store U+0000.
func foldedJSONKey(name string) string {
	return strings.Map(func(r rune) rune {
		lowest := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < lowest {
				lowest = next
			}
		}
		return lowest
	}, name)
}

// Reject duplicate keys and unsupported text before decoding, including nested objects.
func uniqueJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var visit func() error
	visit = func() error {
		token, err := d.Token()
		if err != nil {
			return err
		}
		if value, ok := token.(string); ok && strings.ContainsRune(value, '\x00') {
			return errJSONNullCharacter
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return fmt.Errorf("invalid object key")
				}
				if strings.ContainsRune(name, '\x00') {
					return errJSONNullCharacter
				}
				folded := foldedJSONKey(name)
				if seen[folded] {
					return fmt.Errorf("duplicate field")
				}
				seen[folded] = true
				if err = visit(); err != nil {
					return err
				}
			}
		case '[':
			for d.More() {
				if err := visit(); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("invalid delimiter")
		}
		_, err = d.Token()
		return err
	}
	if err := visit(); err != nil {
		return err
	}
	_, err := d.Token()
	if err != io.EOF {
		return fmt.Errorf("trailing JSON")
	}
	return nil
}
func idempotency(r *http.Request) (string, error) {
	key := r.Header.Get("Idempotency-Key")
	if strings.ContainsRune(key, '\x00') {
		return "", problem(400, "Idempotency-Key must not contain U+0000")
	}
	if len(key) < 1 || len(key) > 128 {
		return "", problem(400, "Idempotency-Key of 1..128 characters required")
	}
	return key, nil
}
func (s *Server) readRun(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id string, lock bool) (Run, error) {
	var run Run
	query := `SELECT id,tenant_id,topic,status,max_model_requests,model_requests,approval_timeout_seconds,cancelled,artifact_key,error,version,created_at FROM runs WHERE id=$1 AND tenant_id=$2`
	if lock {
		query += " FOR UPDATE"
	}
	err := q.QueryRow(ctx, query, id, s.Config.TenantID).Scan(&run.ID, &run.Tenant, &run.Topic, &run.Status, &run.MaxModelRequests, &run.ModelRequests, &run.ApprovalTimeout, &run.Cancelled, &run.ArtifactKey, &run.Error, &run.Version, &run.CreatedAt)
	return run, err
}
func readOperation(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, runID string) (Operation, error) {
	var o Operation
	err := q.QueryRow(ctx, `SELECT id,run_id,action_digest,content,content_sha256,artifact_key,state,approval,expires_at FROM operations WHERE run_id=$1`, runID).Scan(&o.ID, &o.RunID, &o.ActionDigest, &o.Content, &o.ContentSHA, &o.ArtifactKey, &o.State, &o.Approval, &o.ExpiresAt)
	return o, err
}
func event(ctx context.Context, tx pgx.Tx, runID, kind string, payload any) error {
	var seq int64
	if err := tx.QueryRow(ctx, `UPDATE runs SET version=version+1,updated_at=NOW() WHERE id=$1 RETURNING version`, runID).Scan(&seq); err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO events(id,run_id,sequence,type,payload) VALUES($1,$2,$3,$4,$5)`, uuid.NewString(), runID, seq, kind, body)
	return err
}
func command(ctx context.Context, tx pgx.Tx, runID, kind string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO commands(id,run_id,kind,payload) VALUES($1,$2,$3,$4) ON CONFLICT(run_id,kind) DO NOTHING`, uuid.NewString(), runID, kind, body)
	return err
}

func (s *Server) createRun(w http.ResponseWriter, r *http.Request) error {
	key, err := idempotency(r)
	if err != nil {
		return err
	}
	input := struct {
		Topic   string `json:"topic"`
		Max     int    `json:"max_model_requests"`
		Timeout int    `json:"approval_timeout_seconds"`
	}{Max: 3, Timeout: 86400}
	if err = decode(r, &input); err != nil {
		return err
	}
	input.Topic = strings.TrimSpace(input.Topic)
	if len(input.Topic) < 1 || len(input.Topic) > 2000 || input.Max < 1 || input.Max > 10 || input.Timeout < 1 || input.Timeout > 604800 {
		return problem(422, "topic or execution limits out of range")
	}
	body, _ := json.Marshal(input)
	hash := digest(body)
	id := uuid.NewString()
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	result, err := tx.Exec(ctx, `INSERT INTO runs(id,tenant_id,idempotency_key,request_hash,topic,max_model_requests,approval_timeout_seconds) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(tenant_id,idempotency_key) DO NOTHING`, id, s.Config.TenantID, key, hash, input.Topic, input.Max, input.Timeout)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		var stored string
		var status string
		if err = tx.QueryRow(ctx, `SELECT id,request_hash,status FROM runs WHERE tenant_id=$1 AND idempotency_key=$2`, s.Config.TenantID, key).Scan(&id, &stored, &status); err != nil {
			return err
		}
		if stored != hash {
			return problem(409, "idempotency key reused with different input")
		}
		write(w, 202, map[string]string{"run_id": id, "status": status})
		return nil
	}
	if err = command(ctx, tx, id, "start", map[string]any{"run_id": id, "topic": input.Topic, "approval_timeout_seconds": input.Timeout}); err != nil {
		return err
	}
	if err = event(ctx, tx, id, "run.accepted", map[string]string{"status": "ACCEPTED"}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 202, map[string]string{"run_id": id, "status": "ACCEPTED"})
	return nil
}
func (s *Server) getRun(w http.ResponseWriter, r *http.Request) error {
	run, err := s.readRun(r.Context(), s.DB, r.PathValue("run"), false)
	if err != nil {
		return err
	}
	var approval *Operation
	var capability *capabilityRecord
	o, err := readOperation(r.Context(), s.DB, run.ID)
	if err == nil {
		approval = &o
		c, e := readCapability(r.Context(), s.DB, o.ID)
		if e == nil {
			capability = &c
		} else if !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	write(w, 200, struct {
		Run
		Approval   *Operation        `json:"approval,omitempty"`
		Capability *capabilityRecord `json:"capability,omitempty"`
	}{run, approval, capability})
	return nil
}
func (s *Server) getEvents(w http.ResponseWriter, r *http.Request) error {
	run, err := s.readRun(r.Context(), s.DB, r.PathValue("run"), false)
	if err != nil {
		return err
	}
	rows, err := s.DB.Query(r.Context(), `SELECT id,sequence,type,payload,created_at FROM events WHERE run_id=$1 ORDER BY sequence`, run.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	result := []map[string]any{}
	for rows.Next() {
		var id, kind string
		var seq int64
		var body json.RawMessage
		var created time.Time
		if err = rows.Scan(&id, &seq, &kind, &body, &created); err != nil {
			return err
		}
		result = append(result, map[string]any{"event_id": id, "run_id": run.ID, "sequence": seq, "type": kind, "payload": body, "recorded_at": created})
	}
	if err = rows.Err(); err != nil {
		return err
	}
	write(w, 200, result)
	return nil
}
func (s *Server) getArtifact(w http.ResponseWriter, r *http.Request) error {
	run, err := s.readRun(r.Context(), s.DB, r.PathValue("run"), false)
	if err != nil {
		return err
	}
	o, err := readOperation(r.Context(), s.DB, run.ID)
	if err != nil {
		return err
	}
	if o.State != "SUCCEEDED" {
		return problem(409, "artifact has not been committed")
	}
	if o.ArtifactKey == "" {
		return problem(409, "capability results are available in run status")
	}
	body, err := s.Cloud.ReadArtifact(r.Context(), o.ArtifactKey)
	if err != nil {
		return err
	}
	if digest(body) != o.ContentSHA {
		return problem(503, "artifact integrity check failed")
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "attachment; filename=report.md")
	w.WriteHeader(200)
	_, err = w.Write(body)
	return err
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) error {
	if _, err := idempotency(r); err != nil {
		return err
	}
	var input struct {
		Approved    *bool  `json:"approved"`
		OperationID string `json:"operation_id"`
		Digest      string `json:"action_digest"`
	}
	if err := decode(r, &input); err != nil {
		return err
	}
	if input.Approved == nil {
		return problem(422, "approved must be explicit")
	}
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, r.PathValue("run"), true)
	if err != nil {
		return err
	}
	o, err := readOperation(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	if input.OperationID != o.ID || input.Digest != o.ActionDigest {
		return problem(409, "approval does not match the exact proposed action")
	}
	decision := "denied"
	if *input.Approved {
		decision = "approved"
	}
	if o.Approval == decision {
		write(w, 202, map[string]string{"status": decision})
		return nil
	}
	if o.Approval != "pending" || run.Cancelled || terminal(run.Status) || time.Now().After(o.ExpiresAt) {
		return problem(409, "approval is no longer actionable")
	}
	if _, err = tx.Exec(ctx, `UPDATE operations SET approval=$2 WHERE id=$1`, o.ID, decision); err != nil {
		return err
	}
	if err = command(ctx, tx, run.ID, "approval", map[string]any{"approved": *input.Approved, "operation_id": o.ID, "action_digest": o.ActionDigest}); err != nil {
		return err
	}
	if err = event(ctx, tx, run.ID, "approval.decided", map[string]any{"operation_id": o.ID, "decision": decision}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 202, map[string]string{"status": decision})
	return nil
}
func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) error {
	if _, err := idempotency(r); err != nil {
		return err
	}
	var input struct{}
	if err := decode(r, &input); err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, r.PathValue("run"), true)
	if err != nil {
		return err
	}
	if terminal(run.Status) || run.Cancelled {
		write(w, 202, map[string]string{"run_id": run.ID, "status": run.Status})
		return nil
	}
	if _, err = tx.Exec(ctx, `UPDATE runs SET cancelled=TRUE,status='CANCEL_REQUESTED' WHERE id=$1`, run.ID); err != nil {
		return err
	}
	if err = command(ctx, tx, run.ID, "cancel", map[string]string{"run_id": run.ID}); err != nil {
		return err
	}
	if err = event(ctx, tx, run.ID, "run.cancel_requested", map[string]string{"status": "CANCEL_REQUESTED"}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 202, map[string]string{"run_id": run.ID, "status": "CANCEL_REQUESTED"})
	return nil
}

func (s *Server) setStatus(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Status   string `json:"status"`
		Error    string `json:"error"`
		Artifact string `json:"artifact_key"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if err := s.transition(r.Context(), r.PathValue("run"), in.Status, in.Error, in.Artifact); err != nil {
		return err
	}
	write(w, 200, map[string]string{"status": in.Status})
	return nil
}
func (s *Server) transition(ctx context.Context, id, status, reason, key string) error {
	if status != "RUNNING" && status != "SUCCEEDED" && status != "FAILED" && status != "TIMED_OUT" && status != "CANCELLED" {
		return problem(422, "invalid state transition")
	}
	if len(reason) > 500 {
		return problem(422, "error message exceeds limit")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, id, true)
	if err != nil {
		return err
	}
	if run.Status == status {
		return nil
	}
	if terminal(run.Status) {
		return problem(409, "run is terminal")
	}
	if run.Cancelled && status != "CANCELLED" {
		return problem(409, "run cancellation fence is set")
	}
	if status == "SUCCEEDED" {
		o, err := readOperation(ctx, tx, id)
		if err != nil {
			return err
		}
		if o.State != "SUCCEEDED" || key != o.ArtifactKey {
			return problem(409, "successful run requires a verified artifact receipt")
		}
	}
	if status == "CANCELLED" && !run.Cancelled {
		if _, err = tx.Exec(ctx, `UPDATE runs SET cancelled=TRUE WHERE id=$1`, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE runs SET status=$2,error=$3,artifact_key=CASE WHEN $4<>'' THEN $4 ELSE artifact_key END WHERE id=$1`, id, status, reason, key); err != nil {
		return err
	}
	if err = event(ctx, tx, id, "run.status", map[string]string{"status": status, "artifact_key": key}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) reserve(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		RunID     string `json:"run_id"`
		TurnID    string `json:"turn_id"`
		AttemptID string `json:"attempt_id"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.TurnID != "research/0" || len(in.AttemptID) < 1 || len(in.AttemptID) > 256 {
		return problem(422, "invalid turn identity")
	}
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, in.RunID, true)
	if err != nil {
		return err
	}
	var cached json.RawMessage
	err = tx.QueryRow(ctx, `SELECT result FROM model_turns WHERE run_id=$1 AND turn_id=$2`, run.ID, in.TurnID).Scan(&cached)
	if err == nil {
		write(w, 200, map[string]any{"cached": true, "result": cached})
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if run.Cancelled || terminal(run.Status) {
		return problem(409, "run cannot admit new model attempts")
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM model_attempts WHERE run_id=$1 AND turn_id=$2 AND attempt_id=$3)`, run.ID, in.TurnID, in.AttemptID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if run.ModelRequests >= run.MaxModelRequests {
			return problem(429, "model request budget exhausted")
		}
		if _, err = tx.Exec(ctx, `INSERT INTO model_attempts(run_id,turn_id,attempt_id) VALUES($1,$2,$3)`, run.ID, in.TurnID, in.AttemptID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE runs SET model_requests=model_requests+1 WHERE id=$1`, run.ID); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 200, map[string]any{"cached": false})
	return nil
}
func validateDecision(d Decision) error {
	if len(d.Title) < 1 || len(d.Title) > 500 || len(d.Markdown) < 1 || len(d.Markdown) > 32768 || d.InputTokens < 0 || d.OutputTokens < 0 || (d.ModelMode != "deterministic" && d.ModelMode != "live") {
		return problem(422, "invalid bounded model output")
	}
	return nil
}
func (s *Server) commit(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		RunID     string   `json:"run_id"`
		TurnID    string   `json:"turn_id"`
		AttemptID string   `json:"attempt_id"`
		Result    Decision `json:"result"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if err := validateDecision(in.Result); err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, in.RunID, true)
	if err != nil {
		return err
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM model_attempts WHERE run_id=$1 AND turn_id=$2 AND attempt_id=$3)`, run.ID, in.TurnID, in.AttemptID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return problem(409, "model attempt has no budget reservation")
	}
	body, _ := json.Marshal(in.Result)
	result, err := tx.Exec(ctx, `INSERT INTO model_turns(run_id,turn_id,result) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, run.ID, in.TurnID, body)
	if err != nil {
		return err
	}
	if result.RowsAffected() > 0 {
		if err = event(ctx, tx, run.ID, "model.committed", map[string]string{"turn_id": in.TurnID, "model_mode": in.Result.ModelMode}); err != nil {
			return err
		}
	}
	var canonical json.RawMessage
	if err = tx.QueryRow(ctx, `SELECT result FROM model_turns WHERE run_id=$1 AND turn_id=$2`, run.ID, in.TurnID).Scan(&canonical); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 200, canonical)
	return nil
}

func (s *Server) prepare(w http.ResponseWriter, r *http.Request) error {
	var in Decision
	if err := decode(r, &in); err != nil {
		return err
	}
	if err := validateDecision(in); err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, r.PathValue("run"), true)
	if err != nil {
		return err
	}
	if run.Cancelled || terminal(run.Status) {
		return problem(409, "run cannot prepare a new write")
	}
	var raw []byte
	if err = tx.QueryRow(ctx, `SELECT result FROM model_turns WHERE run_id=$1 AND turn_id='research/0'`, run.ID).Scan(&raw); err != nil {
		return err
	}
	var saved Decision
	if err = json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	if saved != in {
		return problem(409, "proposal differs from committed model result")
	}
	sha := digest([]byte(in.Markdown))
	key := "tenants/" + run.Tenant + "/runs/" + run.ID + "/report.md"
	bound, _ := json.Marshal(struct{ Tool, Key, SHA string }{"artifact.publish@1", key, sha})
	action := digest(bound)
	existing, err := readOperation(ctx, tx, run.ID)
	if err == nil {
		if existing.ActionDigest != action {
			return problem(409, "operation identity conflict")
		}
		write(w, 200, map[string]string{"operation_id": existing.ID, "action_digest": existing.ActionDigest, "artifact_key": existing.ArtifactKey, "content_sha256": existing.ContentSHA, "expires_at": existing.ExpiresAt.UTC().Format(time.RFC3339Nano)})
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	id := uuid.NewString()
	var expiresAt time.Time
	err = tx.QueryRow(ctx, `INSERT INTO operations(id,run_id,action_digest,content,content_sha256,artifact_key,expires_at) VALUES($1,$2,$3,$4,$5,$6,NOW()+($7 * INTERVAL '1 second')) RETURNING expires_at`, id, run.ID, action, in.Markdown, sha, key, run.ApprovalTimeout).Scan(&expiresAt)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE runs SET status='WAITING_APPROVAL' WHERE id=$1`, run.ID); err != nil {
		return err
	}
	if err = event(ctx, tx, run.ID, "approval.requested", map[string]string{"operation_id": id, "action_digest": action, "status": "WAITING_APPROVAL"}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 200, map[string]string{"operation_id": id, "action_digest": action, "artifact_key": key, "content_sha256": sha, "expires_at": expiresAt.UTC().Format(time.RFC3339Nano)})
	return nil
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		RunID  string `json:"run_id"`
		Digest string `json:"action_digest"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	run, err := s.readRun(ctx, tx, in.RunID, true)
	if err != nil {
		return err
	}
	o, err := readOperation(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	if o.ID != r.PathValue("operation") || o.ActionDigest != in.Digest {
		return problem(409, "operation binding mismatch")
	}
	if o.ArtifactKey == "" {
		return problem(409, "operation requires the capability executor")
	}
	if o.State == "SUCCEEDED" {
		write(w, 200, map[string]string{"state": "completed", "artifact_key": o.ArtifactKey, "content_sha256": o.ContentSHA})
		return nil
	}
	if run.Cancelled || terminal(run.Status) || o.Approval != "approved" || time.Now().After(o.ExpiresAt) {
		return problem(409, "dispatch not authorized")
	}
	upload, err := s.Cloud.UploadURL(ctx, o.ArtifactKey, o.Content)
	if err != nil {
		return err
	}
	if o.State != "DISPATCHED" {
		if _, err = tx.Exec(ctx, `UPDATE operations SET state='DISPATCHED' WHERE id=$1`, o.ID); err != nil {
			return err
		}
		if err = event(ctx, tx, run.ID, "tool.dispatch_intent", map[string]string{"operation_id": o.ID}); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 200, map[string]string{"state": "execute", "upload_url": upload, "content": o.Content, "content_type": contentType, "artifact_key": o.ArtifactKey, "content_sha256": o.ContentSHA})
	return nil
}
func (s *Server) complete(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		RunID  string `json:"run_id"`
		Digest string `json:"action_digest"`
		SHA    string `json:"content_sha256"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	run, err := s.readRun(ctx, s.DB, in.RunID, false)
	if err != nil {
		return err
	}
	o, err := readOperation(ctx, s.DB, run.ID)
	if err != nil {
		return err
	}
	if o.ID != r.PathValue("operation") || o.ActionDigest != in.Digest || o.ContentSHA != in.SHA {
		return problem(409, "completion binding mismatch")
	}
	if o.State != "DISPATCHED" && o.State != "SUCCEEDED" {
		return problem(409, "operation was never admitted for dispatch")
	}
	data, err := s.Cloud.ReadArtifact(ctx, o.ArtifactKey)
	if err != nil {
		return err
	}
	if digest(data) != o.ContentSHA {
		return problem(409, "published artifact differs from approved content")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = s.readRun(ctx, tx, run.ID, true); err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `UPDATE operations SET state='SUCCEEDED',completed_at=NOW() WHERE id=$1 AND state='DISPATCHED'`, o.ID)
	if err != nil {
		return err
	}
	if result.RowsAffected() > 0 {
		if err = event(ctx, tx, run.ID, "tool.succeeded", map[string]string{"operation_id": o.ID, "artifact_key": o.ArtifactKey}); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	write(w, 200, map[string]string{"artifact_key": o.ArtifactKey, "content_sha256": o.ContentSHA})
	return nil
}
