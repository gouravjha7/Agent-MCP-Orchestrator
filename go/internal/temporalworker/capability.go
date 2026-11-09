package temporalworker

import (
	"context"
	"encoding/json"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/grpc/metadata"
	executorv1 "orchestrator/gen/executor/v1"
)

const CapabilityWorkflowName = "CapabilityWorkflow"
const CapabilityActivity = "capability.execute.v1"

type CapabilityInput struct {
	RunID                  string    `json:"run_id"`
	OperationID            string    `json:"operation_id"`
	ActionDigest           string    `json:"action_digest"`
	Kind                   string    `json:"kind"`
	ExpiresAt              time.Time `json:"expires_at"`
	ApprovalTimeoutSeconds int       `json:"approval_timeout_seconds"`
}
type CapabilityResult struct {
	Outcome string          `json:"outcome"`
	Result  json.RawMessage `json:"result"`
}

func CapabilityWorkflow(ctx workflow.Context, input CapabilityInput) (result RunResult, workflowErr error) {
	result.RunID = input.RunID
	status := "FAILED"
	reason := "Capability execution failed; inspect its persisted outcome."
	defer func() {
		if workflowErr == nil {
			return
		}
		if temporal.IsCanceledError(workflowErr) || ctx.Err() != nil {
			status = "CANCELLED"
			reason = "Run cancelled; an admitted remote action may still complete."
		}
		cleanup, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanup = workflow.WithActivityOptions(cleanup, activityOptions(ControlQueue, 20*time.Second, time.Minute))
		_ = workflow.ExecuteActivity(cleanup, StatusActivity, StatusInput{RunID: input.RunID, Status: status, Error: reason}).Get(cleanup, nil)
		result.Status = status
	}()
	if !validUUID(input.RunID) || !validUUID(input.OperationID) || !validDigest(input.ActionDigest) || (input.Kind != "mcp" && input.Kind != "a2a") || input.ExpiresAt.IsZero() {
		return result, reject("Invalid capability workflow input.", "InvalidWorkflowInput")
	}
	prepared := PreparedOperation{OperationID: input.OperationID, ActionDigest: input.ActionDigest, ExpiresAt: input.ExpiresAt}
	approval, timedOut, err := awaitApproval(ctx, prepared, input.ExpiresAt.Sub(workflow.Now(ctx)))
	if err != nil {
		return result, err
	}
	if timedOut {
		status = "TIMED_OUT"
		reason = "Approval deadline expired."
		return result, reject(reason, "ApprovalTimedOut")
	}
	if !approval.Approved {
		reason = "Capability execution was denied."
		return result, reject(reason, "ApprovalDenied")
	}
	controlCtx := workflow.WithActivityOptions(ctx, activityOptions(ControlQueue, 20*time.Second, time.Minute))
	if err = workflow.ExecuteActivity(controlCtx, StatusActivity, StatusInput{RunID: input.RunID, Status: "RUNNING"}).Get(controlCtx, nil); err != nil {
		return result, err
	}
	toolCtx := workflow.WithActivityOptions(ctx, activityOptions(ToolQueue, 120*time.Second, 4*time.Minute))
	var receipt CapabilityResult
	if err = workflow.ExecuteActivity(toolCtx, CapabilityActivity, input).Get(toolCtx, &receipt); err != nil {
		return result, err
	}
	if receipt.Outcome != "SUCCEEDED" {
		return result, reject("Remote operation did not report success.", "RemoteOutcome")
	}
	if err = workflow.ExecuteActivity(controlCtx, StatusActivity, StatusInput{RunID: input.RunID, Status: "SUCCEEDED"}).Get(controlCtx, nil); err != nil {
		return result, err
	}
	result.Status = "SUCCEEDED"
	return result, nil
}

func (a *Activities) ExecuteCapability(ctx context.Context, input CapabilityInput) (CapabilityResult, error) {
	var result CapabilityResult
	if !validUUID(input.RunID) || !validUUID(input.OperationID) || !validDigest(input.ActionDigest) {
		return result, reject("Invalid capability operation identity.", "InvalidActivityInput")
	}
	if input.Kind == "a2a" {
		// A separate client gives this bounded delegation its own deadline without
		// mutating the shared activity HTTP client concurrently.
		copy := *a
		clientCopy := *a.httpClient
		clientCopy.Timeout = 65 * time.Second
		copy.httpClient = &clientCopy
		err := copy.post(ctx, "/internal/capability-operations/"+input.OperationID+"/delegate", map[string]string{"run_id": input.RunID, "action_digest": input.ActionDigest}, &result)
		return result, err
	}
	if input.Kind != "mcp" {
		return result, reject("Unsupported capability transport.", "InvalidActivityInput")
	}
	callCtx, cancel := context.WithTimeout(ctx, 65*time.Second)
	defer cancel()
	callCtx = metadata.AppendToOutgoingContext(callCtx, "authorization", "Bearer "+a.executorToken)
	receipt, err := a.executor.ExecuteCapability(callCtx, &executorv1.ExecuteRequest{SchemaVersion: "1", RunId: input.RunID, OperationId: input.OperationID, ActionDigest: input.ActionDigest})
	if err != nil {
		if ctx.Err() != nil {
			return result, temporal.NewCanceledError()
		}
		return result, temporal.NewApplicationError("Capability executor unavailable; retry only reads or claims the existing operation.", "CapabilityExecutorUnavailable")
	}
	if receipt.OperationId != input.OperationID || len(receipt.ResultJson) > 128<<10 || !json.Valid([]byte(receipt.ResultJson)) {
		return result, reject("Invalid capability receipt.", "ExecutorProtocolError")
	}
	result.Outcome = receipt.Status
	result.Result = json.RawMessage(receipt.ResultJson)
	return result, nil
}
