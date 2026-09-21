// Package temporalworker implements the version-one research-and-publish workflow.
package temporalworker

import (
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

const (
	WorkflowName        = "ResearchPublishWorkflow"
	WorkflowQueue       = "workflow-go-v1"
	ControlQueue        = "control-go-v1"
	ToolQueue           = "tool-bridge-go-v1"
	AgentQueue          = "agent-python-v1"
	AgentActivity       = "agent.decide.v1"
	StatusActivity      = "control.status.v1"
	PrepareActivity     = "control.prepare.v1"
	PublishActivity     = "tool.publish.v1"
	ApprovalSignalName  = "approval"
	DefaultApprovalWait = 86400
	MaxApprovalWait     = 604800
)

// Input and output JSON names are a cross-language protocol. Do not change them
// without introducing a new workflow/activity version.
type RunInput struct {
	RunID                  string `json:"run_id"`
	Topic                  string `json:"topic"`
	ApprovalTimeoutSeconds int    `json:"approval_timeout_seconds"`
}

type DecisionInput struct {
	RunID  string `json:"run_id"`
	Topic  string `json:"topic"`
	TurnID string `json:"turn_id"`
}

type Decision struct {
	Title        string `json:"title"`
	Markdown     string `json:"markdown"`
	ModelMode    string `json:"model_mode"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

type PrepareInput struct {
	RunID    string   `json:"run_id"`
	Decision Decision `json:"decision"`
}

type PreparedOperation struct {
	OperationID   string    `json:"operation_id"`
	ActionDigest  string    `json:"action_digest"`
	ArtifactKey   string    `json:"artifact_key"`
	ContentSHA256 string    `json:"content_sha256"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type ApprovalSignal struct {
	Approved     bool   `json:"approved"`
	OperationID  string `json:"operation_id"`
	ActionDigest string `json:"action_digest"`
}

type StatusInput struct {
	RunID       string `json:"run_id"`
	Status      string `json:"status"`
	Error       string `json:"error,omitempty"`
	ArtifactKey string `json:"artifact_key,omitempty"`
}

type PublishInput struct {
	RunID string `json:"run_id"`
	PreparedOperation
}

type RunResult struct {
	RunID         string `json:"run_id"`
	Status        string `json:"status"`
	ArtifactKey   string `json:"artifact_key,omitempty"`
	ContentSHA256 string `json:"content_sha256,omitempty"`
}

func activityOptions(queue string, startToClose, scheduleToClose time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		TaskQueue:              queue,
		StartToCloseTimeout:    startToClose,
		ScheduleToCloseTimeout: scheduleToClose,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    5 * time.Second,
			MaximumAttempts:    3,
		},
	}
}

// ResearchPublishWorkflow keeps all external I/O in activities. Timers, signals,
// decisions, and activity results survive worker restarts in Temporal history.
func ResearchPublishWorkflow(ctx workflow.Context, input RunInput) (result RunResult, workflowErr error) {
	result.RunID = input.RunID
	controlCtx := workflow.WithActivityOptions(ctx, activityOptions(ControlQueue, 20*time.Second, time.Minute))
	terminalStatus := "FAILED"
	publicError := "Workflow execution failed."

	// Even cancellation needs a durable status write. The control plane owns the
	// terminal-state compare-and-set, so this cannot overwrite a completed effect.
	defer func() {
		if workflowErr == nil {
			return
		}
		if temporal.IsCanceledError(workflowErr) || temporal.IsCanceledError(ctx.Err()) {
			terminalStatus = "CANCELLED"
			publicError = "Run cancelled."
		} else if temporal.IsTimeoutError(workflowErr) {
			terminalStatus = "TIMED_OUT"
			publicError = "An execution step exceeded its deadline."
		}
		cleanupCtx, cancel := workflow.NewDisconnectedContext(ctx)
		defer cancel()
		cleanupCtx = workflow.WithActivityOptions(cleanupCtx, activityOptions(ControlQueue, 20*time.Second, time.Minute))
		status := StatusInput{RunID: input.RunID, Status: terminalStatus, Error: publicError}
		if err := workflow.ExecuteActivity(cleanupCtx, StatusActivity, status).Get(cleanupCtx, nil); err != nil {
			// Avoid provider response bodies, URLs, and credentials in persisted
			// public errors or logs. The API reconciles terminal Temporal states.
			workflow.GetLogger(ctx).Error("Terminal status persistence failed", "run_id", input.RunID, "status", terminalStatus)
		}
		result.Status = terminalStatus
	}()

	if !validUUID(input.RunID) || strings.TrimSpace(input.Topic) == "" {
		publicError = "Invalid workflow input."
		return result, temporal.NewNonRetryableApplicationError(publicError, "InvalidWorkflowInput", nil)
	}
	if input.ApprovalTimeoutSeconds == 0 {
		input.ApprovalTimeoutSeconds = DefaultApprovalWait
	}
	if input.ApprovalTimeoutSeconds < 1 || input.ApprovalTimeoutSeconds > MaxApprovalWait {
		publicError = "Invalid approval deadline."
		return result, temporal.NewNonRetryableApplicationError(publicError, "InvalidWorkflowInput", nil)
	}
	if err := workflow.ExecuteActivity(controlCtx, StatusActivity, StatusInput{RunID: input.RunID, Status: "RUNNING"}).Get(controlCtx, nil); err != nil {
		return result, err
	}

	agentOptions := activityOptions(AgentQueue, 105*time.Second, 5*time.Minute)
	agentOptions.HeartbeatTimeout = 15 * time.Second
	agentCtx := workflow.WithActivityOptions(ctx, agentOptions)
	var decision Decision
	if err := workflow.ExecuteActivity(agentCtx, AgentActivity, DecisionInput{RunID: input.RunID, Topic: input.Topic, TurnID: "research/0"}).Get(agentCtx, &decision); err != nil {
		publicError = "The agent could not complete its model turn."
		return result, err
	}
	var prepared PreparedOperation
	if err := workflow.ExecuteActivity(controlCtx, PrepareActivity, PrepareInput{RunID: input.RunID, Decision: decision}).Get(controlCtx, &prepared); err != nil {
		publicError = "The publish operation could not be prepared."
		return result, err
	}

	// Prepare atomically persists the exact proposed content and WAITING_APPROVAL.
	// The first successful prepare fixes the deadline. A lost response, activity
	// retry, or paused worker must not grant a fresh approval interval.
	approval, timedOut, err := awaitApproval(ctx, prepared, prepared.ExpiresAt.Sub(workflow.Now(ctx)))
	if err != nil {
		return result, err
	}
	if timedOut {
		terminalStatus = "TIMED_OUT"
		publicError = "Approval deadline expired."
		return result, temporal.NewNonRetryableApplicationError(publicError, "ApprovalTimedOut", nil)
	}
	if !approval.Approved {
		publicError = "The publish operation was denied."
		return result, temporal.NewNonRetryableApplicationError(publicError, "ApprovalDenied", nil)
	}

	toolCtx := workflow.WithActivityOptions(ctx, activityOptions(ToolQueue, 30*time.Second, 90*time.Second))
	if err := workflow.ExecuteActivity(toolCtx, PublishActivity, PublishInput{RunID: input.RunID, PreparedOperation: prepared}).Get(toolCtx, &result); err != nil {
		publicError = "The approved publish operation could not complete."
		return result, err
	}
	if err := workflow.ExecuteActivity(controlCtx, StatusActivity, StatusInput{RunID: input.RunID, Status: "SUCCEEDED", ArtifactKey: result.ArtifactKey}).Get(controlCtx, nil); err != nil {
		publicError = "The publish completion could not be confirmed."
		return result, err
	}
	return result, nil
}

func awaitApproval(ctx workflow.Context, prepared PreparedOperation, timeout time.Duration) (ApprovalSignal, bool, error) {
	if timeout <= 0 {
		return ApprovalSignal{}, true, nil
	}
	signals := workflow.GetSignalChannel(ctx, ApprovalSignalName)
	timerCtx, cancelTimer := workflow.WithCancel(ctx)
	defer cancelTimer()
	timer := workflow.NewTimer(timerCtx, timeout)
	var accepted *ApprovalSignal
	timedOut := false
	for accepted == nil && !timedOut {
		selector := workflow.NewSelector(ctx)
		selector.AddReceive(signals, func(ch workflow.ReceiveChannel, _ bool) {
			var candidate ApprovalSignal
			ch.Receive(ctx, &candidate)
			// Stale signals and approvals for a different content digest cannot
			// authorize this operation. The executor checks the stored decision too.
			if candidate.OperationID == prepared.OperationID && candidate.ActionDigest == prepared.ActionDigest {
				accepted = &candidate
			}
		})
		selector.AddFuture(timer, func(f workflow.Future) {
			if f.Get(ctx, nil) == nil {
				timedOut = true
			}
		})
		selector.AddReceive(ctx.Done(), func(workflow.ReceiveChannel, bool) {})
		selector.Select(ctx)
		if ctx.Err() != nil {
			return ApprovalSignal{}, false, ctx.Err()
		}
	}
	if timedOut {
		return ApprovalSignal{}, true, nil
	}
	return *accepted, false, nil
}
