package control

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/jackc/pgx/v5"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
)

func workflowID(runID string) string { return "local-team/" + runID }

func (s *Server) Dispatch(ctx context.Context) {
	// A slow event sink must not prevent approval/cancellation delivery or
	// terminal-state repair. Each bounded batch has an independent pump.
	runDispatchPumps(ctx,
		dispatchPump{time.Second, func(ctx context.Context) {
			for i := 0; i < 20; i++ {
				if !s.dispatchCommand(ctx) {
					break
				}
			}
		}},
		dispatchPump{time.Second, func(ctx context.Context) {
			for i := 0; i < 50; i++ {
				if !s.publishEvent(ctx) {
					break
				}
			}
		}},
		dispatchPump{10 * time.Second, s.reconcile},
	)
}

type dispatchPump struct {
	interval time.Duration
	work     func(context.Context)
}

func runDispatchPumps(ctx context.Context, pumps ...dispatchPump) {
	var workers sync.WaitGroup
	for _, pump := range pumps {
		workers.Add(1)
		go func(p dispatchPump) {
			defer workers.Done()
			ticker := time.NewTicker(p.interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					p.work(ctx)
				}
			}
		}(pump)
	}
	workers.Wait()
}

func (s *Server) dispatchCommand(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	var id, runID, kind string
	var raw []byte
	err := s.DB.QueryRow(ctx, `WITH pending AS (SELECT id FROM commands WHERE NOT delivered AND next_attempt_at<=NOW() ORDER BY next_attempt_at FOR UPDATE SKIP LOCKED LIMIT 1) UPDATE commands SET next_attempt_at=NOW()+INTERVAL '10 seconds',attempts=attempts+1 FROM pending WHERE commands.id=pending.id RETURNING commands.id,run_id,kind,payload`).Scan(&id, &runID, &kind, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		return false
	}
	switch kind {
	case "start-capability":
		var input map[string]any
		if err = json.Unmarshal(raw, &input); err == nil {
			timeout, _ := input["approval_timeout_seconds"].(float64)
			_, err = s.Temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: workflowID(runID), TaskQueue: "workflow-go-v1", WorkflowExecutionTimeout: time.Duration(timeout+900) * time.Second, WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}, "CapabilityWorkflow", input)
			var exists *serviceerror.WorkflowExecutionAlreadyStarted
			if errors.As(err, &exists) {
				err = nil
			}
		}
	case "start":
		var input struct {
			RunID   string `json:"run_id"`
			Topic   string `json:"topic"`
			Timeout int    `json:"approval_timeout_seconds"`
		}
		if err = json.Unmarshal(raw, &input); err == nil {
			_, err = s.Temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: workflowID(runID), TaskQueue: "workflow-go-v1", WorkflowExecutionTimeout: time.Duration(input.Timeout+900) * time.Second, WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}, "ResearchPublishWorkflow", input)
			var exists *serviceerror.WorkflowExecutionAlreadyStarted
			if errors.As(err, &exists) {
				err = nil
			}
		}
	case "approval":
		var signal map[string]any
		if err = json.Unmarshal(raw, &signal); err == nil {
			err = s.Temporal.SignalWorkflow(ctx, workflowID(runID), "", "approval", signal)
		}
	case "cancel":
		err = s.Temporal.CancelWorkflow(ctx, workflowID(runID), "")
	}
	if err != nil {
		var missing *serviceerror.NotFound
		if errors.As(err, &missing) && kind != "start" && kind != "start-capability" {
			var status string
			if e := s.DB.QueryRow(ctx, `SELECT status FROM runs WHERE id=$1`, runID).Scan(&status); e == nil && terminal(status) {
				err = nil
			}
		}
	}
	if err == nil {
		_, err = s.DB.Exec(ctx, `UPDATE commands SET delivered=TRUE WHERE id=$1`, id)
	}
	if err != nil {
		slog.Warn("command delivery pending", "kind", kind, "run_id", runID, "error_type", jsonType(err))
	}
	return true
}
func jsonType(err error) string {
	switch err.(type) {
	case *serviceerror.Unavailable:
		return "engine_unavailable"
	case *serviceerror.NotFound:
		return "engine_not_found"
	default:
		return "retryable_delivery_error"
	}
}

func (s *Server) publishEvent(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	var id, runID, kind string
	var sequence int64
	var payload json.RawMessage
	var created time.Time
	err := s.DB.QueryRow(ctx, `WITH pending AS (SELECT id FROM events WHERE NOT published AND next_attempt_at<=NOW() ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1) UPDATE events SET next_attempt_at=NOW()+INTERVAL '10 seconds' FROM pending WHERE events.id=pending.id RETURNING events.id,run_id,sequence,type,payload,created_at`).Scan(&id, &runID, &sequence, &kind, &payload, &created)
	if err != nil {
		return false
	}
	body, _ := json.Marshal(map[string]any{"schema_version": "1", "event_id": id, "tenant_id": s.Config.TenantID, "run_id": runID, "sequence": sequence, "type": kind, "payload": payload, "recorded_at": created})
	_, err = s.Cloud.SQS.SendMessage(ctx, &sqs.SendMessageInput{QueueUrl: aws.String(s.Cloud.QueueURL), MessageBody: aws.String(string(body))})
	if err == nil {
		_, err = s.DB.Exec(ctx, `UPDATE events SET published=TRUE WHERE id=$1`, id)
	}
	if err != nil {
		slog.Warn("event delivery pending", "event_id", id)
	}
	return true
}

// Repair a stale product view if a worker could not persist its bounded terminal cleanup.
func (s *Server) reconcile(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	rows, err := s.DB.Query(ctx, `SELECT r.id FROM runs r JOIN commands c ON c.run_id=r.id AND c.kind IN ('start','start-capability') AND c.delivered WHERE r.status NOT IN ('SUCCEEDED','FAILED','CANCELLED','TIMED_OUT') ORDER BY r.updated_at LIMIT 50`)
	if err != nil {
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		description, err := s.Temporal.DescribeWorkflowExecution(ctx, workflowID(id), "")
		if err != nil || description.WorkflowExecutionInfo == nil {
			continue
		}
		status := ""
		reason := ""
		key := ""
		switch description.WorkflowExecutionInfo.Status {
		case enumspb.WORKFLOW_EXECUTION_STATUS_CANCELED, enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED:
			status = "CANCELLED"
		case enumspb.WORKFLOW_EXECUTION_STATUS_FAILED:
			status = "FAILED"
			reason = "Workflow failed; inspect the local Temporal execution."
		case enumspb.WORKFLOW_EXECUTION_STATUS_TIMED_OUT:
			status = "TIMED_OUT"
			reason = "Workflow execution deadline exceeded."
		case enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED:
			op, e := readOperation(ctx, s.DB, id)
			if e == nil && op.State == "SUCCEEDED" {
				status = "SUCCEEDED"
				key = op.ArtifactKey
			} else {
				status = "FAILED"
				reason = "Workflow completed without a verified artifact."
			}
		}
		if status != "" {
			run, e := s.readRun(ctx, s.DB, id, false)
			if e == nil && run.Cancelled {
				status = "CANCELLED"
				reason = ""
				key = ""
			}
			_ = s.transition(ctx, id, status, reason, key)
		}
	}
}
