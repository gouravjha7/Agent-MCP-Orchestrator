package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"orchestrator/internal/temporalworker"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

func main() {
	if err := run(); err != nil {
		slog.Error("Worker stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	activities, err := temporalworker.NewActivities(env("CONTROL_URL", "http://api:8080"), os.Getenv("CONTROL_TOKEN"), env("EXECUTOR_ADDRESS", "executor:50051"), os.Getenv("EXECUTOR_TOKEN"))
	if err != nil {
		return err
	}
	defer activities.Close()
	connectCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	temporalClient, err := client.DialContext(connectCtx, client.Options{HostPort: env("TEMPORAL_ADDRESS", "temporal:7233"), Namespace: env("TEMPORAL_NAMESPACE", "default")})
	if err != nil {
		return errors.New("could not connect to Temporal before startup deadline")
	}
	defer temporalClient.Close()

	options := worker.Options{
		WorkerStopTimeout:                      30 * time.Second,
		MaxConcurrentActivityExecutionSize:     20,
		MaxConcurrentWorkflowTaskExecutionSize: 20,
		DisableRegistrationAliasing:            true,
	}
	workflowWorker := worker.New(temporalClient, temporalworker.WorkflowQueue, options)
	workflowWorker.RegisterWorkflowWithOptions(temporalworker.ResearchPublishWorkflow, workflow.RegisterOptions{Name: temporalworker.WorkflowName})
	workflowWorker.RegisterWorkflowWithOptions(temporalworker.CapabilityWorkflow, workflow.RegisterOptions{Name: temporalworker.CapabilityWorkflowName})
	controlWorker := worker.New(temporalClient, temporalworker.ControlQueue, options)
	controlWorker.RegisterActivityWithOptions(activities.SetStatus, activity.RegisterOptions{Name: temporalworker.StatusActivity})
	controlWorker.RegisterActivityWithOptions(activities.Prepare, activity.RegisterOptions{Name: temporalworker.PrepareActivity})
	toolWorker := worker.New(temporalClient, temporalworker.ToolQueue, options)
	toolWorker.RegisterActivityWithOptions(activities.Publish, activity.RegisterOptions{Name: temporalworker.PublishActivity})
	toolWorker.RegisterActivityWithOptions(activities.ExecuteCapability, activity.RegisterOptions{Name: temporalworker.CapabilityActivity})

	for _, w := range []worker.Worker{workflowWorker, controlWorker, toolWorker} {
		if err := w.Start(); err != nil {
			return errors.New("could not start Temporal worker polling")
		}
		defer w.Stop()
	}
	// The private health port is served only after all three pollers start.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"status\":\"ok\"}\n"))
	})
	health := &http.Server{Addr: env("HEALTH_BIND", ":8091"), Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	healthError := make(chan error, 1)
	go func() { healthError <- health.ListenAndServe() }()
	slog.Info("Workflow, control, and tool bridge workers started")
	select {
	case <-ctx.Done():
	case err := <-healthError:
		if !errors.Is(err, http.ErrServerClosed) {
			return errors.New("worker health server failed")
		}
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	return health.Shutdown(shutdownCtx)
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
