package handler

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/thanos"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ClusterInfo holds cluster mode information passed to handlers.
type ClusterInfo struct {
	// Mode is "rovs" or "unmanaged"
	Mode string
	// Region is the VPC region (e.g. "eu-de")
	Region string
	// VPCID is the cluster's VPC ID for scoping API calls
	VPCID string
	// ClusterID identifies this cluster in resource names and tags
	ClusterID string
	// FlowCollectorURL is the flow collector's address; empty = flow monitoring is off
	FlowCollectorURL string
	// OwnDyn is the BFF's own dynamic client (not the caller's). A tenant user's
	// firewall groups and policies are read and written through it, after the
	// caller's tenant and role are checked.
	OwnDyn dynamic.Interface
	// TenantFirewall switches on tenant writes of firewall groups and policies.
	TenantFirewall bool
	// FlowAPITokenFile is the mounted file holding the collector's API token
	FlowAPITokenFile string
	// TransitGateway reads Transit Gateways for the trace's beyond-the-VPC hop;
	// nil = the trace does not read them.
	TransitGateway transitgateway.Client
	// CaptureImage is the image of the traffic capture container; empty = capture is off
	CaptureImage string
	// CaptureKube is the BFF's own Kubernetes client (not the caller's), used for
	// the pod work of a capture after the caller's right has been checked. Nil
	// falls back to the ordinary client (unit tests).
	CaptureKube kubernetes.Interface
	// TraceProbe turns on the real test packet of a trace (off by default).
	// ProbeExec runs its one command in a gateway router pod, as the BFF's own
	// account; with either missing the endpoint answers that it is off.
	TraceProbe bool
	ProbeExec  PodExecutor
	// ProbeRouterSA is the router service account (vng-router) when the operator
	// manages it; the probe then also requires a pod to run under it.
	ProbeRouterSA string
}

// SetupRoutesWithClusterInfo registers all HTTP handlers with cluster mode
// awareness. Background work it starts runs until ctx ends.
func SetupRoutesWithClusterInfo(ctx context.Context, mux *http.ServeMux, vpcClient vpc.ExtendedClient, k8sClient kubernetes.Interface, dynClient dynamic.Interface, clusterInfo ClusterInfo, restConfigs ...*rest.Config) {
	// Initialize Thanos client from environment (nil if THANOS_URL not set)
	thanosClient := thanos.NewClientFromEnv()

	// Extract optional rest.Config
	var restConfig *rest.Config
	if len(restConfigs) > 0 {
		restConfig = restConfigs[0]
	}

	// Health check endpoints
	mux.HandleFunc("/healthz", HealthHandler)
	mux.HandleFunc("/readyz", ReadyHandler)

	// The metrics handlers read Thanos with the BFF's own account, so each one
	// first asks whether the caller may read gateways in the namespace.
	metricsAccess := NewMetricsAccess(k8sClient)

	// Create handlers
	sgHandler := NewSecurityGroupHandler(vpcClient, clusterInfo.VPCID)
	aclHandler := NewNetworkACLHandler(vpcClient, clusterInfo.VPCID)
	vpcHandler := NewVPCHandler(vpcClient, clusterInfo.VPCID)
	zoneHandler := NewZoneHandler(vpcClient, clusterInfo.Region)

	// Security Group routes — GET only
	mux.HandleFunc("/api/v1/security-groups", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			sgHandler.ListSecurityGroups(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Security Group detail — GET only
	mux.HandleFunc("/api/v1/security-groups/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/security-groups/" {
			WriteError(w, http.StatusBadRequest, "invalid path", "INVALID_PATH")
			return
		}
		switch r.Method {
		case http.MethodGet:
			sgHandler.GetSecurityGroup(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Network ACL routes — GET only
	mux.HandleFunc("/api/v1/network-acls", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			aclHandler.ListNetworkACLs(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Network ACL detail — GET only
	mux.HandleFunc("/api/v1/network-acls/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/network-acls/" {
			WriteError(w, http.StatusBadRequest, "invalid path", "INVALID_PATH")
			return
		}
		switch r.Method {
		case http.MethodGet:
			aclHandler.GetNetworkACL(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// VPC routes
	mux.HandleFunc("/api/v1/vpcs", vpcHandler.ListVPCs)
	mux.HandleFunc("/api/v1/vpcs/", vpcHandler.GetVPC)

	// Zone routes
	mux.HandleFunc("/api/v1/zones", zoneHandler.ListZones)

	// Subnet routes
	subnetHandler := NewSubnetHandler(vpcClient, clusterInfo.VPCID)
	reservedIPHandler := NewReservedIPHandler(vpcClient, clusterInfo.VPCID)
	subnetMetricsHandler := NewSubnetMetricsHandler(thanosClient, dynClient, metricsAccess)
	mux.HandleFunc("/api/v1/subnets", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			subnetHandler.ListSubnets(w, r)
		case http.MethodPost:
			subnetHandler.CreateSubnet(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})
	mux.HandleFunc("/api/v1/subnets/", func(w http.ResponseWriter, r *http.Request) {
		seg := pathSegments(r.URL.Path, "/api/v1/subnets/")
		if segmentIs(seg, 1, "reserved-ips") {
			reservedIPHandler.ListSubnetReservedIPs(w, r)
			return
		}
		if segmentIs(seg, 1, "metrics") && subnetMetricsHandler != nil {
			subnetMetricsHandler.GetSubnetMetrics(w, r)
			return
		}
		subnetHandler.GetSubnet(w, r)
	})

	// VNI routes
	vniHandler := NewVNIHandler(vpcClient, clusterInfo.VPCID)
	mux.HandleFunc("/api/v1/vnis", vniHandler.ListVNIs)
	mux.HandleFunc("/api/v1/vnis/", vniHandler.GetVNI)

	// Floating IP routes
	fipHandler := NewFloatingIPHandler(vpcClient, clusterInfo.VPCID, clusterInfo.ClusterID).WithTenants(dynClient)
	mux.HandleFunc("/api/v1/floating-ips", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			fipHandler.ListFloatingIPs(w, r)
		case http.MethodPost:
			fipHandler.CreateFloatingIP(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})
	mux.HandleFunc("/api/v1/floating-ips/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			fipHandler.GetFloatingIP(w, r)
		case http.MethodPatch:
			fipHandler.UpdateFloatingIP(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Tenant routes: read tenants and their usage, list and assign console-made addresses.
	tenantHandler := NewTenantHandler(vpcClient, dynClient, clusterInfo.VPCID, clusterInfo.ClusterID).WithOwn(clusterInfo.OwnDyn)
	mux.HandleFunc("/api/v1/tenants", tenantHandler.Serve)
	mux.HandleFunc("/api/v1/tenants/", tenantHandler.Serve)

	// Route management routes
	routeHandler := NewRouteHandler(vpcClient, clusterInfo.VPCID)
	mux.HandleFunc("/api/v1/routing-tables", routeHandler.ListRoutingTables)
	mux.HandleFunc("/api/v1/routing-tables/", handleRoutingTableDetail(routeHandler))

	// Address Prefix routes
	apHandler := NewAddressPrefixHandler(vpcClient, clusterInfo.VPCID)
	mux.HandleFunc("/api/v1/address-prefixes", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			apHandler.ListAddressPrefixes(w, r)
		case http.MethodPost:
			apHandler.CreateAddressPrefix(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Public Gateway routes (read-only, for network creation dropdown)
	pgwHandler := NewPublicGatewayHandler(vpcClient, clusterInfo.VPCID)
	mux.HandleFunc("/api/v1/public-gateways", pgwHandler.ListPublicGateways)

	// Topology routes
	// The VPC snapshot is kept warm for as long as ctx lives, so opening the
	// page never waits for the VPC API.
	vpcSnapshots := NewVPCSnapshotCache(vpcClient, clusterInfo.VPCID)
	go vpcSnapshots.Run(ctx)
	topologyMapHandler := NewTopologyMapHandler(dynClient, vpcSnapshots, clusterInfo.Mode)
	mux.HandleFunc("/api/v1/topology/map", topologyMapHandler.GetMap)
	mux.HandleFunc("/api/v1/topology/vm-path", topologyMapHandler.GetVMPath)
	traceHandler := NewTraceflowHandler(dynClient, vpcSnapshots)
	if clusterInfo.TransitGateway != nil {
		traceHandler.WithTransit(clusterInfo.TransitGateway).WithTransitPrefixes(func(ctx context.Context, vpcID string) ([]string, error) {
			aps, err := vpcClient.ListVPCAddressPrefixes(ctx, vpcID)
			if err != nil {
				return nil, err
			}
			out := make([]string, 0, len(aps))
			for _, ap := range aps {
				out = append(out, ap.CIDR)
			}
			return out, nil
		})
	}
	mux.HandleFunc("/api/v1/traceflow", traceHandler.Get)
	// The real test packet: one probe from a gateway's router pod, admins only,
	// off unless the chart turns it on.
	probeKube := clusterInfo.CaptureKube
	if probeKube == nil {
		probeKube = k8sClient
	}
	mux.HandleFunc("/api/v1/traceflow/probe", NewProbeHandler(clusterInfo.TraceProbe, probeKube, clusterInfo.ProbeExec, traceHandler.trace).WithRouterServiceAccount(clusterInfo.ProbeRouterSA).Serve)

	// Traffic capture: header-only, one VM, at most an hour, admins only
	captureKube := clusterInfo.CaptureKube
	if captureKube == nil {
		captureKube = k8sClient
	}
	capturesHandler := NewCapturesHandler(captureKube, clusterInfo.CaptureImage)
	mux.HandleFunc("/api/v1/captures", capturesHandler.Serve)
	mux.HandleFunc("/api/v1/captures/", capturesHandler.Serve)

	// Flow monitoring routes (read-only proxy to the in-cluster collector)
	mux.Handle("/api/v1/flows/", NewFlowsHandlerFromFile(clusterInfo.FlowCollectorURL, clusterInfo.FlowAPITokenFile).WithFirewall(NewFirewallHandler(dynClient, "")))

	// Observability route (aggregate summary; responds even when Thanos is unwired)
	observabilityHandler := NewObservabilityHandler(thanosClient, metricsAccess)
	mux.HandleFunc("/api/v1/observability/summary", observabilityHandler.GetSummary)

	// Namespace routes
	nsHandler := NewNamespaceHandler(k8sClient)
	mux.HandleFunc("/api/v1/namespaces", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			nsHandler.ListNamespaces(w, r)
		case http.MethodPost:
			nsHandler.CreateNamespace(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Network (CUDN/UDN) routes
	networkHandler := NewNetworkHandler(k8sClient, dynClient, vpcClient, clusterInfo)

	mux.HandleFunc("/api/v1/cudns", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			networkHandler.ListCUDNs(w, r)
		case http.MethodPost:
			networkHandler.CreateCUDN(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	mux.HandleFunc("/api/v1/cudns/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			networkHandler.GetCUDN(w, r)
		case http.MethodDelete:
			networkHandler.DeleteCUDN(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	mux.HandleFunc("/api/v1/udns", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			networkHandler.ListUDNs(w, r)
		case http.MethodPost:
			networkHandler.CreateUDN(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	mux.HandleFunc("/api/v1/udns/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			networkHandler.GetUDN(w, r)
		case http.MethodDelete:
			networkHandler.DeleteUDN(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	mux.HandleFunc("/api/v1/network-types", networkHandler.GetNetworkTypes)

	// Public Address Range (PAR) routes
	parHandler := NewPARHandler(vpcClient, dynClient, clusterInfo.VPCID, clusterInfo.ClusterID)
	mux.HandleFunc("/api/v1/pars", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			parHandler.ListPARs(w, r)
		case http.MethodPost:
			parHandler.CreatePAR(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})
	mux.HandleFunc("/api/v1/pars/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			parHandler.GetPAR(w, r)
		case http.MethodDelete:
			parHandler.DeletePAR(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// VPCVirtualMachine routes
	vpcvmHandler := NewVPCVMHandler(dynClient)
	mux.HandleFunc("/api/v1/vpcvms", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			vpcvmHandler.List(w, r)
		case http.MethodPost:
			vpcvmHandler.Create(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})
	mux.HandleFunc("/api/v1/vpcvms/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			vpcvmHandler.Get(w, r)
		case http.MethodDelete:
			vpcvmHandler.Delete(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Network Gateway routes
	ngHandler := NewNetworkGatewayHandler(dynClient, k8sClient)
	ngMetricsHandler := NewNetworkGatewayMetricsHandler(thanosClient, metricsAccess)

	mux.HandleFunc("/api/v1/network-gateways", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			ngHandler.HandleListNetworkGateways(w, r)
		case http.MethodPost:
			ngHandler.HandleCreateNetworkGateway(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	mux.HandleFunc("/api/v1/network-gateways/", func(w http.ResponseWriter, r *http.Request) {
		seg := pathSegments(r.URL.Path, "/api/v1/network-gateways/")

		// Leases endpoint: /api/v1/network-gateways/{name}/leases
		if segmentIs(seg, 1, "leases") {
			ngHandler.HandleGetNetworkGatewayLeases(w, r)
			return
		}

		// Metrics endpoints: /api/v1/network-gateways/{name}/metrics/{sub}
		if segmentIs(seg, 1, "metrics") && ngMetricsHandler != nil {
			if segmentIs(seg, 2, "summary") {
				ngMetricsHandler.GetSummary(w, r)
			} else if segmentIs(seg, 2, "interfaces") {
				ngMetricsHandler.GetInterfaces(w, r)
			} else if segmentIs(seg, 2, "conntrack") {
				ngMetricsHandler.GetConntrack(w, r)
			} else if segmentIs(seg, 2, "dhcp") {
				ngMetricsHandler.GetDHCP(w, r)
			} else if segmentIs(seg, 2, "nft") {
				ngMetricsHandler.GetNFT(w, r)
			} else {
				WriteError(w, http.StatusNotFound, "metrics endpoint not found", "NOT_FOUND")
			}
			return
		}

		// Planned switch to the standby: /api/v1/network-gateways/{name}/switchover
		if segmentIs(seg, 1, "switchover") {
			ngHandler.HandleSwitchoverNetworkGateway(w, r)
			return
		}

		// One-to-one NAT mappings: /api/v1/network-gateways/{name}/one-to-one
		if segmentIs(seg, 1, "one-to-one") {
			ngHandler.HandleSetOneToOne(w, r)
			return
		}

		// Add network to gateway: /api/v1/network-gateways/{name}/networks
		if segmentIs(seg, 1, "networks") {
			ngHandler.HandleAddNetworkToGateway(w, r)
			return
		}

		// Single gateway CRUD: /api/v1/network-gateways/{name}
		switch r.Method {
		case http.MethodGet:
			ngHandler.HandleGetNetworkGateway(w, r)
		case http.MethodDelete:
			ngHandler.HandleDeleteNetworkGateway(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	})

	// Site VPNs: /api/v1/site-vpns and /api/v1/site-vpns/{name}[/connections/{conn}/enabled]
	siteVPNHandler := NewSiteVPNHandler(dynClient, k8sClient)
	mux.HandleFunc("/api/v1/site-vpns", siteVPNHandler.HandleSiteVPNs)
	mux.HandleFunc("/api/v1/site-vpns/", siteVPNHandler.HandleSiteVPN)

	// Sites: /api/v1/sites and /api/v1/sites/{name}[/activate|/deactivate]
	sitesHandler := NewSitesHandler(dynClient, k8sClient)
	mux.HandleFunc("/api/v1/sites", sitesHandler.HandleSites)
	mux.HandleFunc("/api/v1/sites/", sitesHandler.HandleSite)

	// Load balancers: /api/v1/loadbalancers, /api/v1/loadbalancers/{name}[/members], /api/v1/loadbalancers/preview
	lbHandler := NewLoadBalancerHandler(dynClient, k8sClient, vpcClient, clusterInfo.ClusterID)
	if restConfig != nil {
		if reader, err := newGatewayReader(restConfig); err != nil {
			slog.ErrorContext(ctx, "the load balancer preview will not show VMs found by DHCP lease", "error", err)
		} else {
			lbHandler.gateways = reader
		}
	}
	mux.HandleFunc("/api/v1/loadbalancers", lbHandler.HandleLoadBalancers)
	mux.HandleFunc("/api/v1/loadbalancers/", lbHandler.HandleLoadBalancer)
	mux.HandleFunc("/api/v1/loadbalancers/preview", lbHandler.HandlePreview)

	// Distributed firewall (read-only): rules, groups, effective rules per VM, preview
	firewallHandler := NewFirewallHandler(dynClient, clusterInfo.ClusterID).WithTenantWrites(clusterInfo.OwnDyn, clusterInfo.TenantFirewall)
	mux.HandleFunc("/api/v1/firewall/rules", firewallHandler.HandleRules)
	mux.HandleFunc("/api/v1/firewall/groups", firewallHandler.HandleGroups)
	mux.HandleFunc("/api/v1/firewall/groups/", firewallHandler.HandleGroup)
	mux.HandleFunc("/api/v1/firewall/policies", firewallHandler.HandlePolicies)
	mux.HandleFunc("/api/v1/firewall/policies/", firewallHandler.HandlePolicy)
	mux.HandleFunc("/api/v1/firewall/effective", firewallHandler.HandleEffective)
	mux.HandleFunc("/api/v1/firewall/preview", firewallHandler.HandlePreview)

	// Cluster info endpoint — tells the console plugin what mode the cluster is in
	mux.HandleFunc("/api/v1/cluster-info", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
			return
		}
		// Detect SR-IOV operator by checking for its API group
		sriovAvailable := false
		if k8sClient != nil {
			_, err := k8sClient.Discovery().ServerResourcesForGroupVersion("sriovnetwork.openshift.io/v1")
			if err == nil {
				sriovAvailable = true
			}
		}

		vpcID := clusterInfo.VPCID
		if tenantUser(r.Context()) {
			vpcID = "" // the VPC is the platform's; a tenant user has no use for its ID
		}
		WriteJSON(w, http.StatusOK, map[string]interface{}{
			"clusterMode": clusterInfo.Mode,
			"vpcId":       vpcID,
			"features": map[string]interface{}{
				"vniManagement":            true,
				"vlanAttachmentManagement": true,
				"subnetManagement":         true,
				"securityGroupManagement":  true,
				"networkACLManagement":     true,
				"floatingIPManagement":     true,
				"cudnManagement":           true,
				"udnManagement":            true,
				"layer2Support":            true,
				"multiNetworkVMs":          true,
				"routeManagement":          true,
				"parManagement":            true,
				"networkGatewayManagement": true,
				"sriovAvailable":           sriovAvailable,
				"networkGatewayMetrics":    thanosClient != nil,
			},
		})
	})
}

// handleRoutingTableDetail routes routing table detail and route operations
func handleRoutingTableDetail(h *RouteHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path

		if path == "/api/v1/routing-tables/" {
			WriteError(w, http.StatusBadRequest, "invalid path", "INVALID_PATH")
			return
		}

		// Route operation: /api/v1/routing-tables/{rtId}/routes[/{routeId}]
		if segmentIs(pathSegments(path, "/api/v1/routing-tables/"), 1, "routes") {
			switch r.Method {
			case http.MethodGet:
				h.ListRoutes(w, r)
			case http.MethodPost:
				h.CreateRoute(w, r)
			case http.MethodDelete:
				h.DeleteRoute(w, r)
			default:
				WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
			}
			return
		}

		// Single routing table operations
		switch r.Method {
		case http.MethodGet:
			h.GetRoutingTable(w, r)
		default:
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		}
	}
}

// pathSegments splits what follows prefix into path segments, so
// "/api/v1/subnets/s1/metrics" with prefix "/api/v1/subnets/" is
// ["s1", "metrics"].
func pathSegments(path, prefix string) []string {
	rest := strings.Trim(strings.TrimPrefix(path, prefix), "/")
	if rest == "" {
		return nil
	}
	return strings.Split(rest, "/")
}

// segmentIs reports whether segment i exists and equals want.
func segmentIs(seg []string, i int, want string) bool {
	return i < len(seg) && seg[i] == want
}

// newGatewayReader is an uncached client for the reads the gateway engine's
// member rules make. Each preview reads live, so nothing is watched.
func newGatewayReader(cfg *rest.Config) (client.Reader, error) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		return nil, err
	}
	return client.New(cfg, client.Options{Scheme: s})
}
