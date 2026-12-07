package main

import (
	"context"
	"flag"
	"os"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/cis"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/cudn"
	firewallctrl "github.com/IBM/rovs-vpc-cni-lite/pkg/controller/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/floatingip"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	loadbalancerctrl "github.com/IBM/rovs-vpc-cni-lite/pkg/controller/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/networkgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/node"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/sitevpn"
	tenantctrl "github.com/IBM/rovs-vpc-cni-lite/pkg/controller/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/udn"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/vlanattachment"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/vni"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/vpcsite"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/vpcsubnet"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/vpcvm"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/dnssvcs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))
}

func main() {
	var metricsAddr string
	var metricsSecure bool
	var probeAddr string
	var leaderElect bool

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.BoolVar(&metricsSecure, "metrics-secure", true, "Serve metrics over TLS and require a token that may get /metrics.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&leaderElect, "leader-elect", true, "Enable leader election so only one replica reconciles.")
	var leaseDuration, renewDeadline, retryPeriod time.Duration
	flag.DurationVar(&leaseDuration, "leader-election-lease-duration", defaultLeaseDuration, "How long a lease holds before a challenger may take it. Must exceed the renew deadline.")
	flag.DurationVar(&renewDeadline, "leader-election-renew-deadline", defaultRenewDeadline, "How long the leader keeps trying to renew before it stops leading. Must exceed 1.2 x the retry period.")
	flag.DurationVar(&retryPeriod, "leader-election-retry-period", defaultRetryPeriod, "How often a candidate tries to take, and the leader to renew, the lease.")
	flag.Parse()

	opts := zap.Options{Development: false}
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// Read required configuration from environment variables.
	apiKey := os.Getenv("VPC_API_KEY")
	region := os.Getenv("VPC_REGION")
	clusterID := os.Getenv("CLUSTER_ID")
	vpcID := os.Getenv("VPC_ID")
	vpcZone := os.Getenv("VPC_ZONE")
	// Resource group for every VPC resource the operator creates. Without it the
	// VPC API falls back to the caller identity's default resource group, which a
	// scoped service ID has no permission to use.
	vpcResourceGroupID := os.Getenv("VPC_RESOURCE_GROUP_ID")
	// Operator-level default public gateway attached to new LocalNet subnets for
	// outbound internet egress; a per-CUDN public-gateway-id annotation overrides it.
	vpcPublicGatewayID := os.Getenv("VPC_PUBLIC_GATEWAY_ID")
	// Router image for every gateway pod. Gateways cannot choose their own.
	gatewayImage := os.Getenv("GATEWAY_IMAGE")

	if gatewayImage == "" {
		setupLog.Error(nil, "GATEWAY_IMAGE environment variable is required")
		os.Exit(1)
	}
	if apiKey == "" {
		setupLog.Error(nil, "VPC_API_KEY environment variable is required")
		os.Exit(1)
	}
	if region == "" {
		setupLog.Error(nil, "VPC_REGION environment variable is required")
		os.Exit(1)
	}
	if clusterID == "" {
		setupLog.Error(nil, "CLUSTER_ID environment variable is required")
		os.Exit(1)
	}
	if vpcID == "" {
		setupLog.Error(nil, "VPC_ID environment variable is required")
		os.Exit(1)
	}
	if vpcZone == "" {
		setupLog.Error(nil, "VPC_ZONE environment variable is required")
		os.Exit(1)
	}
	// Required rather than optional: without it the VPC API silently falls back
	// to the caller identity's default resource group. A scoped service ID then
	// fails every create with "user does not have permission to use default
	// resource group", which reads like a permissions problem rather than the
	// missing setting it actually is.
	if vpcResourceGroupID == "" {
		setupLog.Error(nil, "VPC_RESOURCE_GROUP_ID environment variable is required "+
			"(Helm: vpc.resourceGroupID); without it VPC resources are created in the "+
			"API caller's default resource group")
		os.Exit(1)
	}

	// Create VPC client.
	// ExtendedClient (a superset of Client) so the manager can also read the
	// VPC's advertised DNS resolvers at startup; every reconciler still takes
	// the narrower Client.
	vpcClient, err := vpc.NewExtendedClient(vpc.ClientConfig{
		APIKey:          apiKey,
		Region:          region,
		ResourceGroupID: vpcResourceGroupID,
		ClusterID:       clusterID,
	})
	if err != nil {
		setupLog.Error(err, "Failed to create VPC client")
		os.Exit(1)
	}
	// Every VPC API call is counted and timed (vpc_api_calls_total,
	// vpc_api_latency_seconds).
	vpcClient = vpc.NewInstrumentedExtendedClient(vpcClient)

	// Create controller-runtime manager. No webhooks are registered, so the
	// manager never starts a webhook server.
	mgrOpts := ctrl.Options{
		Scheme:                  scheme,
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          leaderElect,
		LeaderElectionID:        "rovs-vpc-cni-lite.vpc.rovs.ibm.com",
		LeaderElectionNamespace: network.OperatorNamespace(),
		Metrics:                 metricsOptions(metricsAddr, metricsSecure),
	}
	if err := applyLeaderElectionTimings(&mgrOpts, leaseDuration, renewDeadline, retryPeriod); err != nil {
		setupLog.Error(err, "Invalid leader election timings")
		os.Exit(1)
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), mgrOpts)
	if err != nil {
		setupLog.Error(err, "Failed to create manager")
		os.Exit(1)
	}

	// NNCP config for CUDN/UDN controllers (disabled by default; enable via env).
	nncpConfig := network.NNCPConfig{
		Enabled:      os.Getenv("NNCP_ENABLED") == "true",
		BridgeName:   envOrDefault("NNCP_BRIDGE_NAME", "br-localnet"),
		SecondaryNIC: os.Getenv("NNCP_SECONDARY_NIC"),
	}

	// ROVS mode — default to unmanaged.
	clusterMode := rovs.ModeUnmanaged
	if os.Getenv("CLUSTER_MODE") == "rovs" {
		clusterMode = rovs.ModeROVS
	}

	// Build a ROVS GraphQL client when in ROVS mode; nil otherwise.
	var rovsClient rovs.ROVSClient
	if clusterMode == rovs.ModeROVS {
		rovsClient, err = rovs.NewClient(rovs.ROVSClientConfig{
			ClusterID:   clusterID,
			TokenSource: vpc.NewIAMTokenSource(apiKey),
		})
		if err != nil {
			setupLog.Error(err, "Failed to create ROVS client")
			os.Exit(1)
		}
	}

	// Resolver addresses for LocalNet guests. LocalNet runs with IPAM disabled,
	// so guests get no DHCP and IBM's docs make static DNS configuration the
	// caller's responsibility. Resolve once here rather than per reconcile: the
	// value is effectively static and GetVPC is rate-limited.
	//
	// The VPC advertises the correct pair for its own configuration —
	// 161.26.0.10/.11 for default resolution, 161.26.0.7/.8 when DNS Services
	// private DNS is bound — so prefer it over any hardcoded default, and let
	// VPC_DNS_SERVERS override for custom resolvers.
	vmDNSServers := splitAndTrim(os.Getenv("VPC_DNS_SERVERS"))
	if len(vmDNSServers) > 0 {
		setupLog.Info("Using DNS servers from VPC_DNS_SERVERS", "servers", vmDNSServers)
	} else if vpcInfo, err := vpcClient.GetVPC(context.Background(), vpcID); err != nil {
		// Non-fatal: VMs still get IP connectivity, just no resolver. Log loudly
		// so the cause is obvious rather than surfacing as "DNS is broken".
		setupLog.Error(err, "Could not read the VPC's DNS resolvers; LocalNet VMs will boot without DNS. Set VPC_DNS_SERVERS to configure them explicitly")
	} else {
		vmDNSServers = vpcInfo.DNSServers
		setupLog.Info("Using DNS servers advertised by the VPC", "servers", vmDNSServers)
	}

	// Register controllers.
	if err := (&cudn.Reconciler{
		Client:          mgr.GetClient(),
		Scheme:          mgr.GetScheme(),
		VPC:             vpcClient,
		ClusterID:       clusterID,
		VPCID:           vpcID,
		Zone:            vpcZone,
		PublicGatewayID: vpcPublicGatewayID,
		NNCPConfig:      nncpConfig,
		Mode:            clusterMode,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up CUDN controller")
		os.Exit(1)
	}

	if err := (&udn.Reconciler{
		Client:          mgr.GetClient(),
		Scheme:          mgr.GetScheme(),
		VPC:             vpcClient,
		ClusterID:       clusterID,
		VPCID:           vpcID,
		Zone:            vpcZone,
		PublicGatewayID: vpcPublicGatewayID,
		NNCPConfig:      nncpConfig,
		Mode:            clusterMode,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up UDN controller")
		os.Exit(1)
	}

	if err := (&node.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		VPC:       vpcClient,
		ClusterID: clusterID,
		Zone:      vpcZone,
		Mode:      clusterMode,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up Node controller")
		os.Exit(1)
	}

	// One ID checker for every reconciler that uses VPC IDs a resource names.
	ids := &idcheck.Checker{
		VPC:             vpcClient,
		Nodes:           mgr.GetClient(),
		VPCID:           vpcID,
		Zone:            vpcZone,
		ResourceGroupID: vpcResourceGroupID,
		ClusterID:       clusterID,
	}

	// One admitter for every reconciler that creates something a tenant limits.
	// With no Tenant objects it admits everything, as before.
	accountLimits, err := tenant.ParseAccountLimits(os.Getenv("VPC_ACCOUNT_LIMITS"))
	if err != nil {
		setupLog.Error(err, "Invalid VPC_ACCOUNT_LIMITS")
		os.Exit(1)
	}
	headroom := &tenant.HeadroomReader{VPC: vpcClient, Zone: vpcZone, Limits: accountLimits, TTL: time.Minute, Now: time.Now}
	admitter := &tenant.Admitter{
		Dir: &tenant.Directory{Reader: mgr.GetClient()}, Reader: mgr.GetClient(), Headroom: headroom,
		OwnUDN: tenant.OwnUDNLookup(mgr.GetClient()),
	}

	if err := (&tenantctrl.Reconciler{
		Client:          mgr.GetClient(),
		Admit:           admitter,
		Headroom:        headroom,
		Limits:          accountLimits,
		NetworkResolver: network.NewCUDNAnnotationResolver(mgr.GetClient()),
		VPC:             vpcClient,
		ClusterID:       clusterID,
		ManageAccess:    os.Getenv("TENANT_ACCESS") == "true",
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up Tenant controller")
		os.Exit(1)
	}

	if err := (&firewallctrl.Reconciler{
		Client:          mgr.GetClient(),
		VPC:             vpcClient,
		VPCID:           vpcID,
		ResourceGroupID: vpcResourceGroupID,
		ClusterID:       clusterID,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up firewall controller")
		os.Exit(1)
	}

	if err := (&vpcsubnet.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		VPC:       vpcClient,
		IDs:       ids,
		ClusterID: clusterID,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VPCSubnet controller")
		os.Exit(1)
	}

	if err := (&vni.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		VPC:       vpcClient,
		IDs:       ids,
		ROVS:      rovsClient,
		Tenants:   admitter,
		ClusterID: clusterID,
		Mode:      clusterMode,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VNI controller")
		os.Exit(1)
	}

	if err := (&vlanattachment.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		VPC:       vpcClient,
		ClusterID: clusterID,
		Mode:      clusterMode,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VLANAttachment controller")
		os.Exit(1)
	}

	if err := (&floatingip.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		VPC:       vpcClient,
		IDs:       ids,
		Tenants:   admitter,
		ClusterID: clusterID,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up FloatingIP controller")
		os.Exit(1)
	}

	if err := (&loadbalancerctrl.Reconciler{
		Client:          mgr.GetClient(),
		VPC:             vpcClient,
		IDs:             ids,
		VPCID:           vpcID,
		Zone:            vpcZone,
		ResourceGroupID: vpcResourceGroupID,
		ClusterID:       clusterID,
		Secrets:         mgr.GetAPIReader(),
		Tenants:         admitter,

		AllowedSecretsManagerInstances: splitAndTrim(os.Getenv("LB_SECRETS_MANAGER_INSTANCES")),
		StaticMemberCIDRs:              splitAndTrim(os.Getenv("LB_STATIC_MEMBER_CIDRS")),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VPCLoadBalancer controller")
		os.Exit(1)
	}

	if err := (&sitevpn.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		VPC:       vpcClient,
		Secrets:   mgr.GetAPIReader(),
		ClusterID: clusterID,
		VPCID:     vpcID,
		Tenants:   admitter,

		NetworkResolver:        network.NewCUDNAnnotationResolver(mgr.GetClient()),
		AllowedRoutingTableIDs: splitAndTrim(os.Getenv("SITE_VPN_ROUTING_TABLE_IDS")),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VPCSiteVPN controller")
		os.Exit(1)
	}

	gatewayReconciler := &networkgateway.Reconciler{
		StaticMemberCIDRs:  splitAndTrim(os.Getenv("LB_STATIC_MEMBER_CIDRS")),
		Client:             mgr.GetClient(),
		Scheme:             mgr.GetScheme(),
		VPC:                vpcClient,
		IDs:                ids,
		ClusterID:          clusterID,
		GatewayImage:       gatewayImage,
		VPCID:              vpcID,
		Zone:               vpcZone,
		Mode:               clusterMode,
		ROVS:               rovsClient,
		DNSServers:         vmDNSServers,
		PodMonitorInterval: os.Getenv("GATEWAY_PODMONITOR_INTERVAL"),
		DNSPublishAllow:    splitAndTrim(os.Getenv("DNS_PUBLISH_ALLOW")),
		DNSPublisher:       dnssvcs.New(dnssvcs.Config{TokenSource: vpc.NewIAMTokenSource(apiKey)}),
		SiteName:           os.Getenv("SITE_NAME"),
		SCCClusterRole:     os.Getenv("GATEWAY_SCC_CLUSTERROLE"),
		ImagePullNamespace: os.Getenv("GATEWAY_IMAGE_PULL_NAMESPACE"),
		APIReader:          mgr.GetAPIReader(),
		Tenants:            admitter,
		MemberClient:       networkgateway.NewHTTPMemberClient(),
		NetworkResolver:    network.NewCUDNAnnotationResolver(mgr.GetClient()),
		BMServerPicker: func(ctx context.Context) (string, error) {
			return network.PickBMServer(ctx, mgr.GetClient(), vpcClient, vpcID)
		},
	}
	if err := gatewayReconciler.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VPCNetworkGateway controller")
		os.Exit(1)
	}
	// The failure detector for high availability gateways ticks on its own, on
	// every replica. Only the leader does the upkeep; a backup acts only when the
	// leader's Lease goes stale.
	gatewayReconciler.PodName = os.Getenv("POD_NAME")
	heartbeat, err := networkgateway.NewHeartbeat(gatewayReconciler, mgr.Elected(), mgr.GetAPIReader(), mgrOpts.LeaderElectionNamespace, mgrOpts.LeaderElectionID)
	if err != nil {
		setupLog.Error(err, "Failed to build the gateway heartbeat")
		os.Exit(1)
	}
	if err := mgr.Add(heartbeat); err != nil {
		setupLog.Error(err, "Failed to add the gateway heartbeat")
		os.Exit(1)
	}

	// Earlier versions granted the router SCC to a per-namespace
	// ServiceAccount. Remove every such grant once, as leader. A failure is
	// logged, not fatal: each live gateway's reconcile removes its own.
	if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		backoff := wait.Backoff{Duration: 5 * time.Second, Factor: 2, Steps: 6}
		if err := networkgateway.SweepLegacySCCRoleBindingsWithRetry(ctx, mgr.GetAPIReader(), mgr.GetClient(), backoff); err != nil {
			setupLog.Error(err, "Failed to remove legacy router SCC RoleBindings")
		}
		return nil
	})); err != nil {
		setupLog.Error(err, "Failed to set up legacy router SCC sweep")
		os.Exit(1)
	}

	if err := (&vpcvm.Reconciler{
		Client:          mgr.GetClient(),
		Scheme:          mgr.GetScheme(),
		VPC:             vpcClient,
		VPCID:           vpcID,
		IDs:             ids,
		ClusterID:       clusterID,
		Zone:            vpcZone,
		Mode:            clusterMode,
		DNSServers:      vmDNSServers,
		Tenants:         admitter,
		NetworkResolver: network.NewCUDNAnnotationResolver(mgr.GetClient()),
		BMServerPicker: func(ctx context.Context) (string, error) {
			return network.PickBMServer(ctx, mgr.GetClient(), vpcClient, vpcID)
		},
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VPCVirtualMachine controller")
		os.Exit(1)
	}

	siteHeartbeat, err := vpcsite.HeartbeatFromEnv(os.Getenv)
	if err != nil {
		setupLog.Error(err, "Invalid site heartbeat configuration")
		os.Exit(1)
	}

	// VPCSite: which site's subnets the transit gateway carries. SITE_NAME
	// empty leaves every VPCSite blocked with a reason, never acting.
	if err := (&vpcsite.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		TGW:       transitgateway.New(transitgateway.Config{TokenSource: vpc.NewIAMTokenSource(apiKey)}),
		Tags:      vpcClient,
		ClusterID: clusterID,
		SiteName:  os.Getenv("SITE_NAME"),
		Region:    region,
		CIS:       cis.New(cis.Config{TokenSource: vpc.NewIAMTokenSource(apiKey)}),
		VPN:       vpcClient,
		Heartbeat: siteHeartbeat,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to set up VPCSite controller")
		os.Exit(1)
	}

	// Health probes.
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	vpcProbe := func(ctx context.Context) error {
		_, err := vpcClient.GetVPC(ctx, vpcID)
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", readinessCheck(mgr.GetCache(), vpcProbe, 30*time.Second, time.Now)); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager",
		"clusterID", clusterID,
		"region", region,
		"vpcID", vpcID,
		"vpcZone", vpcZone,
		"clusterMode", clusterMode,
	)

	// Say which pod leads and when it took the lease: the answer to "who was
	// running the operator when the worker died" in a failover run.
	go func() {
		<-mgr.Elected()
		host, _ := os.Hostname()
		setupLog.Info("This pod now holds the operator lease and is reconciling",
			"holder", host, "lease", mgrOpts.LeaderElectionID, "namespace", mgrOpts.LeaderElectionNamespace,
			"leaseDuration", leaseDuration.String(), "renewDeadline", renewDeadline.String(), "retryPeriod", retryPeriod.String())
	}()
	setupLog.Info("Operator started; waiting for the lease", "leaderElection", leaderElect)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Manager exited with error")
		os.Exit(1)
	}
}

// envOrDefault returns the environment variable value or a default if not set.
func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// splitAndTrim parses a comma-separated env value into a slice, dropping empty
// entries and surrounding whitespace.
func splitAndTrim(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// metricsOptions serves metrics over TLS (a certificate the manager makes for
// itself) and asks the API server whether each caller's token may get /metrics.
// Plain HTTP with no check is for local runs only.
func metricsOptions(addr string, secure bool) metricsserver.Options {
	o := metricsserver.Options{BindAddress: addr}
	if secure {
		o.SecureServing = true
		o.FilterProvider = metricsFilter
	}
	return o
}
