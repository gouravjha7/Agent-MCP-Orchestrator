package temporalworker

import (
	"context"
	"encoding/json"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"sync/atomic"
	"testing"
	"time"
)

func TestCapabilityWorkflowApprovalFence(t *testing.T) {
	for _, tc := range []struct {
		name, decision, outcome, status string
		calls                           int32
	}{
		{"approved", "approve", "SUCCEEDED", "SUCCEEDED", 1}, {"denied", "deny", "SUCCEEDED", "FAILED", 0},
		{"expired", "none", "SUCCEEDED", "TIMED_OUT", 0}, {"cancelled", "cancel", "SUCCEEDED", "CANCELLED", 0},
		{"unknown_remote_result", "approve", "UNKNOWN", "FAILED", 1}, {"wrong_digest", "wrong", "SUCCEEDED", "TIMED_OUT", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.SetStartTime(testStartTime)
			var called atomic.Int32
			var terminal string
			env.RegisterActivityWithOptions(func(_ context.Context, in StatusInput) error { terminal = in.Status; return nil }, activity.RegisterOptions{Name: StatusActivity})
			env.RegisterActivityWithOptions(func(_ context.Context, in CapabilityInput) (CapabilityResult, error) {
				called.Add(1)
				return CapabilityResult{Outcome: tc.outcome, Result: json.RawMessage(`{}`)}, nil
			}, activity.RegisterOptions{Name: CapabilityActivity})
			if tc.decision != "none" {
				env.RegisterDelayedCallback(func() {
					if tc.decision == "cancel" {
						env.CancelWorkflow()
						return
					}
					signal := ApprovalSignal{Approved: tc.decision != "deny", OperationID: testOperationID, ActionDigest: testDigest}
					if tc.decision == "wrong" {
						signal.ActionDigest = testContentHash
					}
					env.SignalWorkflow(ApprovalSignalName, signal)
				}, time.Second)
			}
			env.ExecuteWorkflow(CapabilityWorkflow, CapabilityInput{RunID: testRunID, OperationID: testOperationID, ActionDigest: testDigest, Kind: "mcp", ExpiresAt: testStartTime.Add(10 * time.Second)})
			if !env.IsWorkflowCompleted() || terminal != tc.status || called.Load() != tc.calls {
				t.Fatalf("status %s, calls %d, error %v", terminal, called.Load(), env.GetWorkflowError())
			}
		})
	}
}
