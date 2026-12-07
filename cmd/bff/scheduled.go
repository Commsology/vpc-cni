package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/client-go/dynamic"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/handler"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/scheduledtrace"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// minTraceInterval keeps a run from starting before the last one could finish:
// each run reads the cluster's policies and the VPC snapshot.
const minTraceInterval = time.Minute

// scheduledTraceSettings reads where the saved traces are, how often they run
// and where the metrics are served.
func scheduledTraceSettings(getenv func(string) string) (file string, every time.Duration, addr string, err error) {
	if file = getenv("SCHEDULED_TRACES_FILE"); file == "" {
		return "", 0, "", errors.New("SCHEDULED_TRACES_FILE is required")
	}
	raw := getenv("SCHEDULED_TRACES_INTERVAL")
	if raw == "" {
		return "", 0, "", errors.New("SCHEDULED_TRACES_INTERVAL is required")
	}
	if every, err = time.ParseDuration(raw); err != nil {
		return "", 0, "", fmt.Errorf("SCHEDULED_TRACES_INTERVAL: %w", err)
	}
	if every < minTraceInterval {
		return "", 0, "", fmt.Errorf("SCHEDULED_TRACES_INTERVAL must be at least %s", minTraceInterval)
	}
	if addr = getenv("SCHEDULED_TRACES_METRICS_ADDR"); addr == "" {
		addr = ":9090"
	}
	return file, every, addr, nil
}

// runScheduledTraces is the BFF image in its other mode: it serves no console
// requests. It re-runs the saved traces with this pod's own service account,
// which only reads, and serves the findings as metrics.
func runScheduledTraces(ctx context.Context, vpcClient vpc.ExtendedClient, dyn dynamic.Interface, vpcID string) {
	file, every, addr, err := scheduledTraceSettings(os.Getenv)
	if err != nil {
		slog.ErrorContext(ctx, err.Error())
		os.Exit(1)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		slog.ErrorContext(ctx, "cannot read the saved traces", "error", err)
		os.Exit(1)
	}
	traces, err := scheduledtrace.ParseConfig(data)
	if err != nil {
		slog.ErrorContext(ctx, err.Error())
		os.Exit(1)
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	snapshots := handler.NewVPCSnapshotCache(vpcClient, vpcID)
	go snapshots.Run(runCtx)
	runner := scheduledtrace.NewRunner(traces, handler.NewTraceflowHandler(dyn, snapshots), every, slog.Default())

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(runner.Registry(), promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", handler.HealthHandler)
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.ErrorContext(ctx, "metrics server error", "error", err)
			os.Exit(1)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sig; stop() }()
	if err := runner.Run(runCtx); err != nil {
		slog.ErrorContext(ctx, err.Error())
		os.Exit(1)
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
}
