package temporalworker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
)

const testRunID = "0d457603-35d7-4404-b390-074874236ea0"
const testOperationID = "edc0d3d8-583c-42c1-b253-84c3b23d1c8a"
const testDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const testContentHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

var testStartTime = time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)

func testPrepared() PreparedOperation {
	return PreparedOperation{OperationID: testOperationID, ActionDigest: testDigest, ArtifactKey: "runs/" + testRunID + "/article.md", ContentSHA256: testContentHash, ExpiresAt: testStartTime.Add(10 * time.Second)}
}

func TestWorkflowApprovalAndCancellation(t *testing.T) {
	for _, test := range []struct {
		name        string
		decision    string
		wantStatus  string
		wantPublish int32
	}{
		{"approved", "approve", "SUCCEEDED", 1},
		{"denied", "deny", "FAILED", 0},
		{"deadline", "none", "TIMED_OUT", 0},
		{"cancelled", "cancel", "CANCELLED", 0},
		{"stale_operation_ignored", "stale_then_approve", "SUCCEEDED", 1},
		{"wrong_digest_ignored", "wrong_digest", "TIMED_OUT", 0},
		{"prepare_retry_keeps_original_deadline", "short_deadline", "TIMED_OUT", 0},
		{"expired_prepare_response_times_out_immediately", "expired_deadline", "TIMED_OUT", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.SetStartTime(testStartTime)
			var mu sync.Mutex
			var statuses []StatusInput
			var published atomic.Int32
			env.RegisterActivityWithOptions(func(_ context.Context, input StatusInput) error {
				mu.Lock()
				defer mu.Unlock()
				statuses = append(statuses, input)
				return nil
			}, activity.RegisterOptions{Name: StatusActivity})
			env.RegisterActivityWithOptions(func(_ context.Context, input DecisionInput) (Decision, error) {
				if input.RunID != testRunID || input.TurnID != "research/0" || input.Topic != "durable agents" {
					return Decision{}, temporal.NewNonRetryableApplicationError("bad Python activity input", "TestFailure", nil)
				}
				return Decision{Title: "Simulated research", Markdown: "# Simulated research\n", ModelMode: "deterministic"}, nil
			}, activity.RegisterOptions{Name: AgentActivity})
			env.RegisterActivityWithOptions(func(_ context.Context, input PrepareInput) (PreparedOperation, error) {
				if input.RunID != testRunID || input.Decision.ModelMode != "deterministic" {
					return PreparedOperation{}, temporal.NewNonRetryableApplicationError("bad prepare input", "TestFailure", nil)
				}
				prepared := testPrepared()
				if test.decision == "short_deadline" {
					prepared.ExpiresAt = testStartTime.Add(500 * time.Millisecond)
				} else if test.decision == "expired_deadline" {
					prepared.ExpiresAt = testStartTime.Add(-time.Second)
				}
				return prepared, nil
			}, activity.RegisterOptions{Name: PrepareActivity})
			env.RegisterActivityWithOptions(func(_ context.Context, input PublishInput) (RunResult, error) {
				published.Add(1)
				if input.OperationID != testOperationID || input.ActionDigest != testDigest {
					return RunResult{}, temporal.NewNonRetryableApplicationError("bad executor binding", "TestFailure", nil)
				}
				return RunResult{RunID: testRunID, Status: "SUCCEEDED", ArtifactKey: input.ArtifactKey, ContentSHA256: input.ContentSHA256}, nil
			}, activity.RegisterOptions{Name: PublishActivity})
			if test.decision != "none" {
				env.RegisterDelayedCallback(func() {
					signal := ApprovalSignal{Approved: true, OperationID: testOperationID, ActionDigest: testDigest}
					switch test.decision {
					case "cancel":
						env.CancelWorkflow()
						return
					case "deny":
						signal.Approved = false
					case "stale_then_approve":
						signal.OperationID = testRunID
					case "wrong_digest":
						signal.ActionDigest = testContentHash
					}
					env.SignalWorkflow(ApprovalSignalName, signal)
				}, time.Second)
			}
			if test.decision == "stale_then_approve" {
				env.RegisterDelayedCallback(func() {
					env.SignalWorkflow(ApprovalSignalName, ApprovalSignal{Approved: true, OperationID: testOperationID, ActionDigest: testDigest})
				}, 2*time.Second)
			}
			env.ExecuteWorkflow(ResearchPublishWorkflow, RunInput{RunID: testRunID, Topic: "durable agents", ApprovalTimeoutSeconds: 10})
			if !env.IsWorkflowCompleted() {
				t.Fatal("workflow did not complete")
			}
			workflowErr := env.GetWorkflowError()
			if (workflowErr == nil) != (test.wantStatus == "SUCCEEDED") {
				t.Fatalf("unexpected workflow error: %v", workflowErr)
			}
			if test.wantStatus == "CANCELLED" && !temporal.IsCanceledError(workflowErr) {
				t.Fatalf("expected Temporal cancellation, got %v", workflowErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(statuses) != 2 || statuses[0].Status != "RUNNING" || statuses[1].Status != test.wantStatus {
				t.Fatalf("unexpected status transitions: %+v", statuses)
			}
			if published.Load() != test.wantPublish {
				t.Fatalf("published %d operations; want %d", published.Load(), test.wantPublish)
			}
			if test.wantStatus == "SUCCEEDED" {
				var result RunResult
				if err := env.GetWorkflowResult(&result); err != nil || result.ArtifactKey != testPrepared().ArtifactKey {
					t.Fatalf("unexpected workflow result: %+v, %v", result, err)
				}
			}
		})
	}
}

func TestModelFailureRetriesAreBoundedAndPublicErrorIsSanitized(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	var attempts atomic.Int32
	var mu sync.Mutex
	var terminal StatusInput
	env.RegisterActivityWithOptions(func(_ context.Context, input StatusInput) error {
		mu.Lock()
		defer mu.Unlock()
		terminal = input
		return nil
	}, activity.RegisterOptions{Name: StatusActivity})
	env.RegisterActivityWithOptions(func(context.Context, DecisionInput) (Decision, error) {
		attempts.Add(1)
		return Decision{}, errors.New("provider response: secret-token and private-source-content")
	}, activity.RegisterOptions{Name: AgentActivity})
	env.ExecuteWorkflow(ResearchPublishWorkflow, RunInput{RunID: testRunID, Topic: "failure", ApprovalTimeoutSeconds: 10})
	if env.GetWorkflowError() == nil || attempts.Load() != 3 {
		t.Fatalf("expected exactly three failed attempts; attempts=%d err=%v", attempts.Load(), env.GetWorkflowError())
	}
	mu.Lock()
	defer mu.Unlock()
	if terminal.Status != "FAILED" || terminal.Error != "The agent could not complete its model turn." || strings.Contains(terminal.Error, "secret") {
		t.Fatalf("incorrect public failure projection: %+v", terminal)
	}
}

func TestNonRetryableModelFailureIsNotRepeated(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	var attempts atomic.Int32
	env.RegisterActivityWithOptions(func(context.Context, StatusInput) error { return nil }, activity.RegisterOptions{Name: StatusActivity})
	env.RegisterActivityWithOptions(func(context.Context, DecisionInput) (Decision, error) {
		attempts.Add(1)
		return Decision{}, temporal.NewNonRetryableApplicationError("budget exhausted", "BudgetExceeded", nil)
	}, activity.RegisterOptions{Name: AgentActivity})
	env.ExecuteWorkflow(ResearchPublishWorkflow, RunInput{RunID: testRunID, Topic: "budget", ApprovalTimeoutSeconds: 10})
	if env.GetWorkflowError() == nil || attempts.Load() != 1 {
		t.Fatalf("budget denial retried: attempts=%d err=%v", attempts.Load(), env.GetWorkflowError())
	}
}

func TestCrossLanguageJSONPayloads(t *testing.T) {
	dc := converter.GetDefaultDataConverter()
	payload, err := dc.ToPayload(DecisionInput{RunID: testRunID, Topic: "typed agents", TurnID: "research/0"})
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]any
	if err := json.Unmarshal(payload.Data, &input); err != nil {
		t.Fatal(err)
	}
	if len(input) != 3 || input["run_id"] != testRunID || input["topic"] != "typed agents" || input["turn_id"] != "research/0" {
		t.Fatalf("Go activity input does not match Python protocol: %s", payload.Data)
	}
	payload.Data = []byte(`{"title":"Typed","markdown":"# Markdown","model_mode":"deterministic","input_tokens":12,"output_tokens":34}`)
	var decision Decision
	if err := dc.FromPayload(payload, &decision); err != nil || decision.Markdown != "# Markdown" || decision.InputTokens != 12 || decision.OutputTokens != 34 {
		t.Fatalf("Python activity result cannot bind to Go: %+v, %v", decision, err)
	}
	payload.Data = []byte(`{"approved":true,"operation_id":"` + testOperationID + `","action_digest":"` + testDigest + `"}`)
	var approval ApprovalSignal
	if err := dc.FromPayload(payload, &approval); err != nil || !approval.Approved || approval.OperationID != testOperationID || approval.ActionDigest != testDigest {
		t.Fatalf("approval signal cannot bind to Go: %+v, %v", approval, err)
	}
}
