package temporalworker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	executorv1 "orchestrator/gen/executor/v1"

	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestControlHTTPFailureClassification(t *testing.T) {
	for _, code := range []int{400, 401, 403, 404, 409, 429, 500, 503} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Header.Get("Authorization") != "Bearer private-control-key" {
					t.Error("missing control authentication")
				}
				w.WriteHeader(code)
				_, _ = w.Write([]byte("secret-token upstream content"))
			}))
			defer server.Close()
			activities := &Activities{controlURL: server.URL, controlToken: "private-control-key", httpClient: server.Client()}
			err := activities.SetStatus(context.Background(), StatusInput{RunID: testRunID, Status: "RUNNING"})
			var applicationError *temporal.ApplicationError
			if !errors.As(err, &applicationError) || applicationError.NonRetryable() != (code < 500) || strings.Contains(err.Error(), "secret") || calls != 1 {
				t.Fatalf("unsafe retry/error classification: status=%d calls=%d error=%v", code, calls, err)
			}
		})
	}
}

func TestPreparePersistsExactPythonResult(t *testing.T) {
	decision := Decision{Title: "Title", Markdown: "# Approved content\n", ModelMode: "deterministic", InputTokens: 3, OutputTokens: 7}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/runs/"+testRunID+"/prepare" || r.Method != http.MethodPost {
			t.Errorf("unexpected path or method: %s %s", r.Method, r.URL.Path)
		}
		var received map[string]any
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
		}
		if len(received) != 5 || received["markdown"] != decision.Markdown || received["title"] != decision.Title || received["model_mode"] != "deterministic" {
			t.Errorf("unexpected preparation body: %+v", received)
		}
		_ = json.NewEncoder(w).Encode(testPrepared())
	}))
	defer server.Close()
	activities := &Activities{controlURL: server.URL, httpClient: server.Client()}
	prepared, err := activities.Prepare(context.Background(), PrepareInput{RunID: testRunID, Decision: decision})
	if err != nil || prepared != testPrepared() {
		t.Fatalf("prepare failed: %+v %v", prepared, err)
	}
}

type executorStub func(context.Context, *executorv1.ExecuteRequest) (*executorv1.ExecuteResponse, error)

func (f executorStub) Execute(ctx context.Context, request *executorv1.ExecuteRequest, _ ...grpc.CallOption) (*executorv1.ExecuteResponse, error) {
	return f(ctx, request)
}

func (f executorStub) ExecuteCapability(context.Context, *executorv1.ExecuteRequest, ...grpc.CallOption) (*executorv1.CapabilityResponse, error) {
	return nil, errors.New("capability RPC is not configured in this artifact test")
}

func TestExecutorReceiptBinding(t *testing.T) {
	for _, mutation := range []string{"none", "operation", "hash", "key", "status"} {
		t.Run(mutation, func(t *testing.T) {
			activities := &Activities{executorToken: "executor-secret", executor: executorStub(func(ctx context.Context, request *executorv1.ExecuteRequest) (*executorv1.ExecuteResponse, error) {
				md, _ := metadata.FromOutgoingContext(ctx)
				if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer executor-secret" {
					t.Error("executor bearer token absent")
				}
				if _, ok := ctx.Deadline(); !ok || request.SchemaVersion != "1" || request.RunId != testRunID || request.ActionDigest != testDigest {
					t.Error("executor request lacks bounded deadline or exact approval binding")
				}
				response := &executorv1.ExecuteResponse{OperationId: testOperationID, ArtifactKey: testPrepared().ArtifactKey, ContentSha256: testContentHash, Status: "SUCCEEDED"}
				switch mutation {
				case "operation":
					response.OperationId = testRunID
				case "hash":
					response.ContentSha256 = testDigest
				case "key":
					response.ArtifactKey = "wrong/key.md"
				case "status":
					response.Status = "FAILED"
				}
				return response, nil
			})}
			result, err := activities.Publish(context.Background(), PublishInput{RunID: testRunID, PreparedOperation: testPrepared()})
			if mutation == "none" {
				if err != nil || result.ArtifactKey != testPrepared().ArtifactKey || result.Status != "SUCCEEDED" {
					t.Fatalf("valid receipt rejected: %+v %v", result, err)
				}
				return
			}
			var applicationError *temporal.ApplicationError
			if !errors.As(err, &applicationError) || !applicationError.NonRetryable() {
				t.Fatalf("unbound receipt was not rejected: %+v %v", result, err)
			}
		})
	}
}

func TestExecutorFailureClassification(t *testing.T) {
	for _, code := range []codes.Code{codes.Unauthenticated, codes.PermissionDenied, codes.InvalidArgument, codes.FailedPrecondition, codes.ResourceExhausted, codes.Unavailable, codes.DeadlineExceeded} {
		t.Run(code.String(), func(t *testing.T) {
			activities := &Activities{executor: executorStub(func(context.Context, *executorv1.ExecuteRequest) (*executorv1.ExecuteResponse, error) {
				return nil, status.Error(code, "secret upstream response")
			})}
			_, err := activities.Publish(context.Background(), PublishInput{RunID: testRunID, PreparedOperation: testPrepared()})
			var applicationError *temporal.ApplicationError
			wantNonRetryable := code != codes.Unavailable && code != codes.DeadlineExceeded
			if !errors.As(err, &applicationError) || applicationError.NonRetryable() != wantNonRetryable || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unsafe executor error classification: %v", err)
			}
		})
	}
}
