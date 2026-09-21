package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"orchestrator/internal/control"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	config, err := control.LoadConfig()
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
	var app *control.Server
	for attempt := 0; attempt < 30; attempt++ {
		startup, cancel := context.WithTimeout(ctx, 10*time.Second)
		app, err = control.New(startup, config)
		cancel()
		if err == nil {
			break
		}
		slog.Warn("waiting for local dependencies", "attempt", attempt+1)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
	if err != nil {
		slog.Error("local dependencies unavailable")
		os.Exit(1)
	}
	defer app.Close()
	go app.Dispatch(ctx)
	go app.RefreshRegistry(ctx)
	server := &http.Server{Addr: control.Env("HTTP_BIND", ":8080"), Handler: app.Routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		slog.Info("Go control API ready", "address", server.Addr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("API stopped unexpectedly")
			stop()
		}
	}()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
}
