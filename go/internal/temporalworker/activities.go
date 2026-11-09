package temporalworker

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	executorv1 "orchestrator/gen/executor/v1"

	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type Activities struct {
	controlURL    string
	controlToken  string
	executorToken string
	httpClient    *http.Client
	executor      executorv1.ExecutorClient
	connection    *grpc.ClientConn
}

// NewActivities uses the private Compose network. Production deployments must
// replace plaintext transport with authenticated TLS between these services.
func NewActivities(controlURL, controlToken, executorAddress, executorToken string) (*Activities, error) {
	parsed, err := url.Parse(controlURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("CONTROL_URL must be an HTTP service origin")
	}
	if strings.TrimSpace(controlToken) == "" || strings.TrimSpace(executorToken) == "" || strings.TrimSpace(executorAddress) == "" {
		return nil, errors.New("control and executor credentials and address are required")
	}
	conn, err := grpc.NewClient(executorAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(256<<10), grpc.MaxCallSendMsgSize(64<<10)),
	)
	if err != nil {
		return nil, errors.New("could not configure executor connection")
	}
	return &Activities{
		controlURL:    strings.TrimRight(controlURL, "/"),
		controlToken:  controlToken,
		executorToken: executorToken,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
			// A redirect must never forward an internal credential to another
			// origin, nor implicitly replay a mutating request.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		executor:   executorv1.NewExecutorClient(conn),
		connection: conn,
	}, nil
}

func (a *Activities) Close() error {
	if a.connection != nil {
		return a.connection.Close()
	}
	return nil
}

func (a *Activities) SetStatus(ctx context.Context, input StatusInput) error {
	if !validUUID(input.RunID) {
		return reject("Invalid run identifier.", "InvalidActivityInput")
	}
	body := struct {
		Status      string `json:"status"`
		Error       string `json:"error,omitempty"`
		ArtifactKey string `json:"artifact_key,omitempty"`
	}{input.Status, input.Error, input.ArtifactKey}
	return a.post(ctx, "/internal/runs/"+input.RunID+"/status", body, nil)
}

func (a *Activities) Prepare(ctx context.Context, input PrepareInput) (PreparedOperation, error) {
	var prepared PreparedOperation
	if !validUUID(input.RunID) || len(input.Decision.Markdown) == 0 || len(input.Decision.Markdown) > 32<<10 {
		return prepared, reject("Invalid publish content.", "InvalidActivityInput")
	}
	if err := a.post(ctx, "/internal/runs/"+input.RunID+"/prepare", input.Decision, &prepared); err != nil {
		return prepared, err
	}
	if !validUUID(prepared.OperationID) || !validDigest(prepared.ActionDigest) || !validDigest(prepared.ContentSHA256) || prepared.ArtifactKey == "" || prepared.ExpiresAt.IsZero() {
		return PreparedOperation{}, reject("Invalid prepared operation response.", "ControlProtocolError")
	}
	return prepared, nil
}

func (a *Activities) Publish(ctx context.Context, input PublishInput) (RunResult, error) {
	var result RunResult
	if !validUUID(input.RunID) || !validUUID(input.OperationID) || !validDigest(input.ActionDigest) || !validDigest(input.ContentSHA256) || input.ArtifactKey == "" {
		return result, reject("Invalid executor request.", "InvalidActivityInput")
	}
	// This specific operation is bounded to 25 seconds, less than the activity
	// timeout. Only Temporal retries it, using the same durable operation ID.
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	callCtx = metadata.AppendToOutgoingContext(callCtx, "authorization", "Bearer "+a.executorToken)
	response, err := a.executor.Execute(callCtx, &executorv1.ExecuteRequest{
		SchemaVersion: "1", RunId: input.RunID, OperationId: input.OperationID, ActionDigest: input.ActionDigest,
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return result, temporal.NewCanceledError()
		}
		switch status.Code(err) {
		case codes.InvalidArgument, codes.Unauthenticated, codes.PermissionDenied, codes.NotFound, codes.AlreadyExists, codes.FailedPrecondition, codes.OutOfRange, codes.ResourceExhausted, codes.Unimplemented:
			return result, reject("Executor request rejected.", "ExecutorRejected")
		default:
			return result, temporal.NewApplicationError("Executor is temporarily unavailable.", "ExecutorUnavailable")
		}
	}
	if response == nil || response.Status != "SUCCEEDED" || response.OperationId != input.OperationID || response.ArtifactKey != input.ArtifactKey || response.ContentSha256 != input.ContentSHA256 {
		return result, reject("Executor receipt does not match the approved operation.", "ExecutorProtocolError")
	}
	return RunResult{RunID: input.RunID, Status: "SUCCEEDED", ArtifactKey: response.ArtifactKey, ContentSHA256: response.ContentSha256}, nil
}

func (a *Activities) post(ctx context.Context, path string, payload, output any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return reject("Cannot encode control request.", "InvalidActivityInput")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.controlURL+path, bytes.NewReader(body))
	if err != nil {
		return reject("Invalid control request configuration.", "InvalidActivityInput")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+a.controlToken)
	response, err := a.httpClient.Do(request)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return temporal.NewCanceledError()
		}
		return temporal.NewApplicationError("Control service is temporarily unavailable.", "ControlUnavailable")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// Response bodies may contain sensitive content. Never embed them in
		// errors. All 4xx responses (including budget exhaustion) are final.
		if response.StatusCode >= 500 {
			return temporal.NewApplicationError("Control service is temporarily unavailable.", "ControlUnavailable")
		}
		return reject("Control request rejected.", "ControlRejected")
	}
	if output == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (256<<10)+1))
	if err != nil {
		return temporal.NewApplicationError("Control response could not be read.", "ControlUnavailable")
	}
	if len(data) > 256<<10 || json.Unmarshal(data, output) != nil {
		return reject("Invalid control response.", "ControlProtocolError")
	}
	return nil
}

func reject(message, errorType string) error {
	return temporal.NewNonRetryableApplicationError(message, errorType, nil)
}

func validUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil && len(decoded) == 16
}

func validDigest(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
