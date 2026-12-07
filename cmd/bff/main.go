package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/credentials"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/handler"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// maxConcurrentRequests is how many requests the BFF serves at once; the next
// one is told to retry. The console makes a handful of calls per page, so this
// is far above normal use.
const maxConcurrentRequests = 64

func main() {
	ctx := context.Background()

	// Setup structured logging
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	// Load VPC credentials
	apiKey, err := credentials.LoadCredentials(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "failed to load credentials", "error", err)
		os.Exit(1)
	}

	// Create VPC client
	vpcClient, err := vpc.NewExtendedClient(vpc.ClientConfig{
		APIKey:          apiKey,
		Region:          os.Getenv("VPC_REGION"),
		ResourceGroupID: os.Getenv("VPC_RESOURCE_GROUP_ID"),
	})
	if err != nil {
		slog.ErrorContext(ctx, "failed to create VPC client", "error", err)
		os.Exit(1)
	}

	// Create Kubernetes client
	k8sConfig, err := rest.InClusterConfig()
	if err != nil {
		slog.ErrorContext(ctx, "failed to get in-cluster K8s config", "error", err)
		os.Exit(1)
	}

	// Every read and change the BFF makes for a user is made with that user's
	// own token, so what a user sees and does is limited to their own rights.
	// Only the two review questions (who a token is, whether someone may do
	// something) keep the BFF's service account. The service account's own
	// client is used once, below, to tell what kind of cluster this is.
	callerConfig := handler.AsCaller(k8sConfig)
	k8sClient, err := kubernetes.NewForConfig(callerConfig)
	if err != nil {
		slog.ErrorContext(ctx, "failed to create K8s client", "error", err)
		os.Exit(1)
	}

	// Create dynamic client for unstructured resources (CUDN, UDN)
	dynClient, err := dynamic.NewForConfig(callerConfig)
	if err != nil {
		slog.ErrorContext(ctx, "failed to create dynamic K8s client", "error", err)
		os.Exit(1)
	}
	ownKubeClient, err := kubernetes.NewForConfig(k8sConfig)
	if err != nil {
		slog.ErrorContext(ctx, "failed to create the BFF account Kubernetes client", "error", err)
		os.Exit(1)
	}
	ownDynClient, err := dynamic.NewForConfig(k8sConfig)
	if err != nil {
		slog.ErrorContext(ctx, "failed to create the BFF's own dynamic K8s client", "error", err)
		os.Exit(1)
	}

	// Determine cluster mode (ROVS vs unmanaged).
	clusterMode := clusterModeFrom(os.Getenv, func() string { return detectClusterPlatform(ctx, ownDynClient) })

	// VPC_ID scopes every VPC call; refuse to start without a valid one.
	vpcID := os.Getenv("VPC_ID")
	if vpcID == "" {
		slog.ErrorContext(ctx, "VPC_ID is required")
		os.Exit(1)
	}
	if _, err := vpcClient.GetVPC(ctx, vpcID); err != nil {
		slog.ErrorContext(ctx, "VPC_ID validation failed", "vpcID", vpcID, "error", err)
		os.Exit(1)
	}
	slog.InfoContext(ctx, "VPC_ID validated successfully", "vpcID", vpcID)

	// The same image runs the saved traces for the alerts, under its own
	// service account, instead of serving the console.
	if os.Getenv("BFF_MODE") == "scheduled-trace" {
		runScheduledTraces(ctx, vpcClient, ownDynClient, vpcID)
		return
	}

	clusterID, err := clusterIDFrom(os.Getenv)
	if err != nil {
		slog.ErrorContext(ctx, err.Error())
		os.Exit(1)
	}

	slog.InfoContext(ctx, "cluster info",
		"mode", clusterMode,
		"region", os.Getenv("VPC_REGION"),
		"vpcID", vpcID,
		"clusterID", clusterID,
	)
	if os.Getenv("VPC_REGION") == "" {
		slog.WarnContext(ctx, "VPC_REGION is empty — zone listing will fail")
	}

	// Create HTTP server. serverCtx ends at shutdown and stops the background
	// work the routes start.
	serverCtx, stopBackground := context.WithCancel(ctx)
	defer stopBackground()
	mux := http.NewServeMux()
	handler.SetupRoutesWithClusterInfo(serverCtx, mux, vpcClient, k8sClient, dynClient, handler.ClusterInfo{
		Mode:   clusterMode,
		Region: os.Getenv("VPC_REGION"),
		VPCID:  vpcID,

		ClusterID: clusterID,

		FlowCollectorURL: os.Getenv("FLOW_COLLECTOR_URL"),
		FlowAPITokenFile: os.Getenv("FLOW_API_TOKEN_FILE"),
		CaptureImage:     os.Getenv("CAPTURE_IMAGE"),
		CaptureKube:      ownKubeClient,
		TraceProbe:       os.Getenv("TRACE_PROBE") == "true",
		ProbeExec:        handler.NewPodExecutor(k8sConfig, ownKubeClient),
		ProbeRouterSA:    os.Getenv("ROUTER_SERVICE_ACCOUNT"),
		OwnDyn:           ownDynClient,
		TenantFirewall:   os.Getenv("TENANT_FIREWALL") == "true",
		TransitGateway:   transitGatewayFrom(os.Getenv, apiKey),
	}, callerConfig)

	listenAddr := os.Getenv("BFF_LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = ":8443"
	}

	// TLS cert/key paths (provided by OpenShift service-serving-cert-signer).
	// The BFF carries bearer tokens, so it never serves plain HTTP.
	tlsCert := os.Getenv("BFF_TLS_CERT")
	tlsKey := os.Getenv("BFF_TLS_KEY")
	if tlsCert == "" || tlsKey == "" {
		slog.ErrorContext(ctx, "BFF_TLS_CERT and BFF_TLS_KEY are required")
		os.Exit(1)
	}

	server := &http.Server{
		Addr: listenAddr,
		Handler: handler.SecurityHeaders(handler.LimitConcurrency(maxConcurrentRequests, auth.GateWithOptions(
			handler.LimitBody(handler.LoggingMiddleware(handler.WithCallerClients(k8sConfig, mux))),
			auth.NewTokenReviewer(k8sClient, 60*time.Second),
			auth.NewAuthorizer(k8sClient),
			// Tenant users: found with the BFF's own account. No route is open to
			// them yet, so for now every tenant user is still refused.
			auth.GateOptions{Tenants: auth.NewTenantResolver(
				auth.NewTenantLister(ownDynClient),
				auth.NewTenantAccessChecker(ownKubeClient),
				30*time.Second, time.Now,
			)},
		))),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Start server in background
	errs := make(chan error, 1)
	go func() {
		slog.InfoContext(ctx, "starting BFF server with TLS", "addr", listenAddr, "cert", tlsCert)
		if err := server.ListenAndServeTLS(tlsCert, tlsKey); err != nil && err != http.ErrServerClosed {
			errs <- err
		}
	}()

	// Setup graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errs:
		slog.ErrorContext(ctx, "server error", "error", err)
		os.Exit(1)
	case sig := <-sigChan:
		slog.InfoContext(ctx, "received signal", "signal", sig)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			slog.ErrorContext(ctx, "shutdown error", "error", err)
			os.Exit(1)
		}
		// Requests in flight during Shutdown may still read the VPC
		// snapshot, so background work stops only once they are done.
		stopBackground()
		slog.InfoContext(ctx, "server shutdown successfully")
	}
}

// clusterIDFrom reads CLUSTER_ID, which names and tags this cluster's VPC
// resources; the BFF refuses to start without it.
func clusterIDFrom(getenv func(string) string) (string, error) {
	id := getenv("CLUSTER_ID")
	if id == "" {
		return "", errors.New("CLUSTER_ID is required")
	}
	return id, nil
}

// clusterModeFrom picks the cluster mode: the BFF_CLUSTER_MODE override, then
// the operator's CLUSTER_MODE (the chart sets both from one value), then
// auto-detection.
func clusterModeFrom(getenv func(string) string, detect func() string) string {
	for _, key := range []string{"BFF_CLUSTER_MODE", "CLUSTER_MODE"} {
		if m := getenv(key); m != "" {
			return m
		}
	}
	return detect()
}

// detectClusterPlatform queries the OpenShift Infrastructure CR to determine
// whether this is a ROVS (IBMCloud) cluster or an unmanaged cluster.
func detectClusterPlatform(ctx context.Context, dynClient dynamic.Interface) string {
	infraGVR := schema.GroupVersionResource{
		Group: "config.openshift.io", Version: "v1", Resource: "infrastructures",
	}
	obj, err := dynClient.Resource(infraGVR).Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		slog.WarnContext(ctx, "could not read Infrastructure object, defaulting to unmanaged", "error", err)
		return "unmanaged"
	}
	platform, _, _ := unstructured.NestedString(obj.Object, "status", "platform")
	if platform == "IBMCloud" {
		slog.InfoContext(ctx, "auto-detected ROVS cluster", "platform", platform)
		return "rovs"
	}
	slog.InfoContext(ctx, "detected non-ROVS cluster", "platform", platform)
	return "unmanaged"
}

// transitGatewayFrom returns the Transit Gateway client the trace reads
// through, or nil unless TRANSIT_GATEWAY_TRACE is "true". It uses the same API
// key as the VPC reads.
func transitGatewayFrom(getenv func(string) string, apiKey string) transitgateway.Client {
	if getenv("TRANSIT_GATEWAY_TRACE") != "true" {
		return nil
	}
	return transitgateway.New(transitgateway.Config{TokenSource: vpc.NewIAMTokenSource(apiKey)})
}
