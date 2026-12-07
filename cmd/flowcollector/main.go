// Command flowcollector receives flow records from the per-worker eBPF flow
// agents, names each flow's VM, sums per-minute rows, keeps 7 days of them,
// tracks agent coverage, optionally sends rows to IBM Cloud Logs, Splunk, QRadar or an
// IPFIX collector, and serves a
// read-only HTTP API for the BFF.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow/pbflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	httpAddr      = ":8080"
	grpcAddr      = ":9999"
	flushEvery    = 10 * time.Second
	maxGRPCMsg    = 64 << 20 // an agent batch of many thousand records
	defaultMaxGiB = 9        // of the default 10 GiB volume
)

// config is read from the environment.
type config struct {
	StoreDir          string
	StoreMaxBytes     int64
	AgentSelector     string
	AgentNamespace    string
	CloudLogsEndpoint string
	CloudLogsKeyFile  string
	APIToken          string
	// InternalRanges are flowMonitoring.internalRanges, from INTERNAL_RANGES.
	InternalRanges []netip.Prefix
	// AgentMetricsPort is the agents' metrics port on their hosts (0 = do not
	// read their dropped-flow counts).
	AgentMetricsPort int
}

func loadConfig(getenv func(string) string, readFile func(string) ([]byte, error)) (config, error) {
	c := config{
		StoreDir:          getenv("STORE_DIR"),
		AgentSelector:     getenv("AGENT_LABEL_SELECTOR"),
		AgentNamespace:    getenv("AGENT_NAMESPACE"),
		CloudLogsEndpoint: getenv("CLOUD_LOGS_ENDPOINT"),
		CloudLogsKeyFile:  getenv("CLOUD_LOGS_KEY_FILE"),
		StoreMaxBytes:     defaultMaxGiB << 30,
	}
	if c.StoreDir == "" {
		c.StoreDir = "/data"
	}
	if c.AgentSelector == "" {
		c.AgentSelector = "app.kubernetes.io/component=flow-agent"
	}
	if c.AgentNamespace == "" {
		b, err := readFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
		if err != nil {
			return c, errors.New("AGENT_NAMESPACE is not set and the pod's namespace cannot be read")
		}
		c.AgentNamespace = strings.TrimSpace(string(b))
	}
	if s := getenv("STORE_MAX_BYTES"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return c, fmt.Errorf("STORE_MAX_BYTES must be a whole number of bytes, got %q", s)
		}
		c.StoreMaxBytes = n
	}
	for _, r := range strings.Split(getenv("INTERNAL_RANGES"), ",") {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		p, err := netip.ParsePrefix(r)
		if err != nil {
			return c, fmt.Errorf("INTERNAL_RANGES: %q is not a CIDR", r)
		}
		c.InternalRanges = append(c.InternalRanges, p.Masked())
	}
	if s := getenv("AGENT_METRICS_PORT"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 65535 {
			return c, fmt.Errorf("AGENT_METRICS_PORT must be a port number, got %q", s)
		}
		c.AgentMetricsPort = n
	}
	tokenFile := getenv("FLOW_API_TOKEN_FILE")
	if tokenFile == "" {
		return c, errors.New("FLOW_API_TOKEN_FILE is required: the query API is not served without a token")
	}
	b, err := readFile(tokenFile)
	if err != nil {
		return c, fmt.Errorf("reading the API token file %s: %w", tokenFile, err)
	}
	if c.APIToken = strings.TrimSpace(string(b)); c.APIToken == "" {
		return c, fmt.Errorf("the API token file %s is empty", tokenFile)
	}
	if c.CloudLogsKeyFile != "" && c.CloudLogsEndpoint == "" {
		return c, errors.New("CLOUD_LOGS_KEY_FILE is set but CLOUD_LOGS_ENDPOINT is not")
	}
	return c, nil
}

// cloudLogsFromConfig builds the Cloud Logs sender, or nil when it is off.
// The API key is read from the mounted Secret file and never logged.
func cloudLogsFromConfig(c config, readFile func(string) ([]byte, error)) (*flow.CloudLogs, error) {
	if c.CloudLogsKeyFile == "" {
		return nil, nil
	}
	b, err := readFile(c.CloudLogsKeyFile)
	if err != nil {
		return nil, fmt.Errorf("reading the Cloud Logs API key file: %w", err)
	}
	key := strings.TrimSpace(string(b))
	if key == "" {
		return nil, errors.New("the Cloud Logs API key file is empty")
	}
	return flow.NewCloudLogs(flow.CloudLogsConfig{
		Endpoint:  strings.TrimRight(c.CloudLogsEndpoint, "/"),
		Token:     vpc.NewIAMTokenSource(key),
		App:       flow.CloudLogsApp,
		Subsystem: flow.CloudLogsSubsystem,
		HTTP:      &http.Client{Timeout: 30 * time.Second},
	}), nil
}

// exportersFromEnv builds the Splunk, QRadar and IPFIX exporters the EXPORT_*
// environment turns on. With the firewall rule on it also returns the loader
// that reads the policies; the caller runs it.
func exportersFromEnv(k8sConfig *rest.Config) ([]*flow.Exporter, *planLoader, error) {
	ec, err := loadExportConfig(os.Getenv, os.ReadFile)
	if err != nil {
		return nil, nil, err
	}
	sinks := ec.sinks()
	if len(sinks) == 0 {
		return nil, nil, nil
	}
	var (
		planner *planLoader
		resolve flow.RuleResolver
	)
	if ec.FirewallRule {
		scheme := runtime.NewScheme()
		if err := clientgoscheme.AddToScheme(scheme); err != nil {
			return nil, nil, err
		}
		if err := v1alpha1.AddToScheme(scheme); err != nil {
			return nil, nil, err
		}
		reader, err := client.New(k8sConfig, client.Options{Scheme: scheme})
		if err != nil {
			return nil, nil, fmt.Errorf("client for the firewall policies: %w", err)
		}
		planner = newPlanLoader(func(ctx context.Context) (firewall.Plan, error) { return loadPlan(ctx, reader) })
		resolve = flow.PlanResolver(planner.get)
	}
	var out []*flow.Exporter
	for _, s := range sinks {
		out = append(out, flow.NewExporter(s, resolve, time.Now))
		slog.Info("exporting flow rows", "target", s.Name(), "firewallRule", ec.FirewallRule)
	}
	return out, planner, nil
}

// openReceiver opens the gRPC listener and, from then on, counts as taking
// records again: every tracked node gets a gap from the collector's last
// heartbeat to now, since nothing was counted while it was down.
func openReceiver(addr string, cov *flow.Coverage, now func() time.Time) (net.Listener, error) {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("gRPC listen: %w", err)
	}
	cov.CollectorStarted(now())
	return lis, nil
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err := run(); err != nil {
		slog.Error("flow collector stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Getenv, os.ReadFile)
	if err != nil {
		return err
	}
	cloud, err := cloudLogsFromConfig(cfg, os.ReadFile)
	if err != nil {
		return err
	}
	auth, err := loadAuthConfig(os.Getenv)
	if err != nil {
		return err
	}

	store, err := flow.OpenStore(flow.StoreOptions{Dir: filepath.Join(cfg.StoreDir, "rows"), MaxBytes: cfg.StoreMaxBytes})
	if err != nil {
		return fmt.Errorf("opening the store: %w", err)
	}
	if h := store.RepairedHours(); len(h) > 0 {
		slog.Warn("store hours had a damaged tail and were repaired", "hours", h)
	}
	cov, err := flow.OpenCoverage(filepath.Join(cfg.StoreDir, "coverage.jsonl"))
	if err != nil {
		return fmt.Errorf("opening the coverage file: %w", err)
	}
	defer func() { _ = cov.Close() }()

	k8sConfig, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("in-cluster config: %w", err)
	}
	kube, err := kubernetes.NewForConfig(k8sConfig)
	if err != nil {
		return fmt.Errorf("kubernetes client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(k8sConfig)
	if err != nil {
		return fmt.Errorf("dynamic kubernetes client: %w", err)
	}

	exporters, planner, err := exportersFromEnv(k8sConfig)
	if err != nil {
		return err
	}

	index := flow.NewVMIndex()
	nodes := newNodeAddrs()
	agents := newAgentTracker(cov, time.Now)
	recv := &receiver{nodes: nodes, agentReady: agents.readyOn}
	var (
		enr         *enroller
		grpcOpts    = []grpc.ServerOption{grpc.MaxRecvMsgSize(maxGRPCMsg)}
		enrollTLS   *tls.Config
		enrollSetup = auth.Mode == authMTLS
	)
	if enrollSetup {
		setupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		ca, err := loadOrCreateCA(setupCtx, kube.CoreV1().Secrets(auth.Namespace), auth.CASecret, time.Now())
		cancel()
		if err != nil {
			return err
		}
		serving, err := newCertReloader(auth.ServingDir)
		if err != nil {
			return err
		}
		recv.mtls, recv.caPool = true, ca.Pool()
		enr = &enroller{
			ca: ca, reviewer: kubeReviewer{kube}, pods: kubePods{kube},
			namespace: cfg.AgentNamespace, serviceAccount: auth.AgentServiceAccount, ttl: auth.CertTTL,
		}
		grpcOpts = append(grpcOpts, grpc.Creds(credentials.NewTLS(mtlsServerConfig(serving.get, ca.Pool()))))
		enrollTLS = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: serving.get}
	}
	vmis := newVMITracker(index, cov, time.Now)
	vmis.internal = cfg.InternalRanges
	var drops *dropScraper
	if cfg.AgentMetricsPort > 0 {
		drops = newDropScraper(agents, cfg.AgentMetricsPort)
	}
	c := newCollector(collectorConfig{
		Store: store, Coverage: cov, Index: index, Agents: agents, VMIs: vmis, Drops: drops,
		Receiver: recv, Enroller: enr, CloudLogs: cloud, Exporters: exporters, Now: time.Now, APIToken: cfg.APIToken,
	})
	recv.sink = c.ingest

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := startInformers(ctx, informerConfig{
		Kube: kube, Dynamic: dyn, AgentNS: cfg.AgentNamespace, AgentSelector: cfg.AgentSelector,
	}, informerHandlers{
		Agents:   agents,
		Nodes:    &nodeTracker{addrs: nodes, cov: cov, agents: agents, now: time.Now},
		VMIs:     vmis,
		Coverage: cov,
		Now:      time.Now,
	}); err != nil {
		return err
	}
	slog.Info("watches synced", "agentNamespace", cfg.AgentNamespace, "agentSelector", cfg.AgentSelector)

	if drops != nil {
		go drops.run(ctx)
	}

	if planner != nil {
		go planner.run(ctx)
	}

	cloudCtx, stopCloud := context.WithCancel(context.Background())
	defer stopCloud()
	cloudDone := make(chan struct{})
	go func() { defer close(cloudDone); c.runCloud(cloudCtx) }()
	exportDone := make(chan struct{})
	go func() { defer close(exportDone); c.runExporters(cloudCtx) }()

	lis, err := openReceiver(grpcAddr, cov, time.Now)
	if err != nil {
		return err
	}
	gsrv := grpc.NewServer(grpcOpts...)
	pbflow.RegisterCollectorServer(gsrv, recv)
	hsrv := &http.Server{Addr: httpAddr, Handler: c.routes(), ReadHeaderTimeout: 10 * time.Second}

	errs := make(chan error, 3)
	var esrv *http.Server
	if enrollSetup {
		mux := http.NewServeMux()
		mux.Handle("/v1/enroll", enr)
		esrv = &http.Server{Addr: enrollAddr, Handler: mux, TLSConfig: enrollTLS, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Second}
		go func() {
			slog.Info("enrollment endpoint listening", "addr", enrollAddr)
			if err := esrv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- fmt.Errorf("enrollment server: %w", err)
			}
		}()
	}
	go func() {
		slog.Info("gRPC receiver listening", "addr", grpcAddr, "auth", auth.Mode)
		if err := gsrv.Serve(lis); err != nil {
			errs <- fmt.Errorf("gRPC server: %w", err)
		}
	}()
	go func() {
		slog.Info("query API listening", "addr", httpAddr, "cloudLogs", cloud != nil)
		if err := hsrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- fmt.Errorf("HTTP server: %w", err)
		}
	}()

	tick := time.NewTicker(flushEvery)
	defer tick.Stop()
	var runErr error
loop:
	for {
		select {
		case <-tick.C:
			c.flush()
			if err := cov.Err(); err != nil {
				slog.Error("coverage file write failed", "error", err)
			}
		case <-ctx.Done():
			slog.Info("shutting down")
			break loop
		case runErr = <-errs:
			break loop
		}
	}

	// Stop taking records, then write everything, the open minute too, so a
	// restart loses as little as possible.
	stopped := make(chan struct{})
	go func() { gsrv.GracefulStop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		gsrv.Stop()
	}
	c.flushAll()
	stopCloud()
	select {
	case <-cloudDone:
	case <-time.After(20 * time.Second):
		slog.Warn("Cloud Logs send still running at shutdown; leaving it")
	}
	select {
	case <-exportDone:
	case <-time.After(20 * time.Second):
		slog.Warn("an export is still running at shutdown; leaving it")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hsrv.Shutdown(shutdownCtx); err != nil {
		slog.Error("HTTP shutdown", "error", err)
	}
	if esrv != nil {
		if err := esrv.Shutdown(shutdownCtx); err != nil {
			slog.Error("enrollment shutdown", "error", err)
		}
	}
	return runErr
}
