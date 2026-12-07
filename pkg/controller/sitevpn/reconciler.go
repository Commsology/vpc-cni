package sitevpn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	operatormetrics "github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	// pollInterval is how long to wait while VPC reports a VPN gateway that is
	// not yet stable, or a subnet that is not yet synced.
	pollInterval = 15 * time.Second
	// busyInterval is the look-again time while a connection is not Up.
	busyInterval = 30 * time.Second
	// quietInterval is the look-again time when every enabled connection is Up.
	quietInterval = 5 * time.Minute
	// refusedRetry is how long a refused spec waits before it is looked at again.
	// A change to the object or its subnet wakes it sooner.
	refusedRetry = time.Minute

	// nameHashLen is the length of the hash at the end of a generated name. It
	// is long enough that nobody can pick a namespace and name to collide with
	// another object's generated name.
	nameHashLen = 10
	// vpcNameMax is the longest name VPC accepts.
	vpcNameMax = 63
	// ownerKind marks VPC resources made for a VPCSiteVPN.
	ownerKind = "VPCSiteVPN"
)

// refusal is an error that a person must fix: the spec, a neighbouring
// resource or a tag. It becomes the Failed status message and is not retried
// with backoff.
type refusal string

func (e refusal) Error() string { return string(e) }

// vpcAPI is what the reconciler asks of VPC: the client plus the address
// prefixes, which it reads to keep peer networks out of the VPC's own space.
type vpcAPI interface {
	vpc.Client
	vpc.AddressPrefixService
}

// Reconciler reconciles VPCSiteVPN objects.
type Reconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	VPC      vpcAPI
	// Secrets reads pre-shared keys. It must be an uncached reader: the operator
	// may get Secrets but not list or watch them. nil uses Client.
	Secrets   client.Reader
	ClusterID string
	VPCID     string
	// AllowedRoutingTableIDs are the only routing tables a spec may name in
	// routingTableID. An empty list allows none; the VPC's default table is used
	// when a spec names nothing.
	AllowedRoutingTableIDs []string
	// NetworkResolver reads the CIDR of a gateway's uplink subnet (provider
	// gateway). nil leaves it unknown.
	NetworkResolver func(ctx context.Context, ref, namespace string) (network.ResolvedNetwork, error)
	// Tenants admits a VPC site VPN against its tenant's quota and the account
	// limits before the VPN gateway is made. nil admits everything.
	Tenants *tenant.Admitter
	// StatusFetch reads a router pod's status snapshot by pod IP (provider
	// gateway). nil reads the status port.
	StatusFetch func(ctx context.Context, podIP string) ([]byte, error)
}

// Reconcile builds the VPN gateway of a VPCSiteVPN and records it in status.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	vpn := &v1alpha1.VPCSiteVPN{}
	if err := r.Get(ctx, req.NamespacedName, vpn); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !vpn.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, vpn)
	}
	if err := finalizers.EnsureAdded(ctx, r.Client, vpn, finalizers.SiteVPNCleanup); err != nil {
		return ctrl.Result{}, err
	}
	if vpn.Spec.Provider == "gateway" {
		return r.reconcileGatewayProvider(ctx, vpn)
	}

	subnet := &v1alpha1.VPCSubnet{}
	err := r.Get(ctx, types.NamespacedName{Namespace: vpn.Namespace, Name: vpn.Spec.SubnetRef}, subnet)
	switch {
	case apierrors.IsNotFound(err):
		subnet = nil
	case err != nil:
		return ctrl.Result{}, err
	}
	if err := Validate(vpn, subnet); err != nil {
		return r.fail(ctx, vpn, err.Error())
	}
	if subnet.Status.SyncStatus != "Synced" || subnet.Status.SubnetID == "" {
		return r.setPhase(ctx, vpn, "Pending", fmt.Sprintf("waiting for subnet %q to be created in VPC", subnet.Name), pollInterval)
	}

	if vpn.Status.VPNGatewayID != "" && vpn.Status.Adopted != (vpn.Spec.GatewayID != "") {
		return r.fail(ctx, vpn, "gatewayID cannot be added or removed after the VPN gateway is recorded; delete the VPCSiteVPN and make a new one")
	}
	if err := r.checkNetworks(ctx, vpn); err != nil {
		if _, ok := err.(refusal); ok {
			return r.fail(ctx, vpn, err.Error())
		}
		return ctrl.Result{}, err
	}
	if res, stop, err := r.admitTenant(ctx, vpn); stop {
		return res, err
	}
	gw, err := r.ensureGateway(ctx, vpn, subnet.Status.SubnetID)
	if err != nil {
		if _, ok := err.(refusal); ok {
			return r.fail(ctx, vpn, err.Error())
		}
		return ctrl.Result{}, err
	}

	// Record the gateway before anything else: a restart must not lose it.
	vpn.Status.VPNGatewayID = gw.ID
	vpn.Status.Adopted = vpn.Spec.GatewayID != ""
	if !vpn.Status.Adopted {
		vpn.Status.CreatedName = gw.Name
	}
	vpn.Status.Zone = gw.Zone
	vpn.Status.PublicIPs = gw.PublicIPs
	if err := r.Status().Update(ctx, vpn); err != nil {
		return ctrl.Result{}, err
	}
	if gw.Status != "stable" {
		return r.setPhase(ctx, vpn, "Provisioning", fmt.Sprintf("VPN gateway %s is %s", gw.ID, gw.Status), pollInterval)
	}

	if err := r.ensureConnections(ctx, vpn, gw); err != nil {
		return ctrl.Result{}, err
	}
	conns, err := r.VPC.ListVPNConnections(ctx, gw.ID)
	if err != nil {
		return ctrl.Result{}, err
	}
	routeIDs, err := r.ensureRoutes(ctx, vpn, gw, conns)
	if err != nil {
		return ctrl.Result{}, err
	}
	vpn.Status.RouteIDs = routeIDs
	if err := r.pruneConnections(ctx, vpn, gw, conns); err != nil {
		return ctrl.Result{}, err
	}
	phase, msg := phaseOf(vpn)
	r.publishMetrics(vpn)
	wait := quietInterval
	if phase != "Ready" {
		wait = busyInterval
	}
	return r.setPhase(ctx, vpn, phase, msg, wait)
}

// phaseOf says how the VPN is doing from its connections. A disabled
// connection is a choice, not a fault, so it does not count. A connection that
// is Down makes the VPN Degraded; one that is still Connecting keeps it
// Provisioning.
func phaseOf(vpn *v1alpha1.VPCSiteVPN) (string, string) {
	var enabled, up, down int
	for _, c := range vpn.Status.Connections {
		switch c.State {
		case "Disabled":
			continue
		case "Up":
			up++
		case "Down":
			down++
		}
		enabled++
	}
	msg := fmt.Sprintf("%d of %d enabled connections are up", up, enabled)
	switch {
	case enabled == 0:
		return "Ready", "every connection is disabled"
	case up == enabled:
		return "Ready", msg
	case down > 0:
		return "Degraded", msg
	}
	return "Provisioning", msg
}

// publishMetrics sets the connection gauge from status and drops the series of
// connections that left the spec.
func (r *Reconciler) publishMetrics(vpn *v1alpha1.VPCSiteVPN) {
	forgetMetrics(vpn)
	for _, c := range vpn.Status.Connections {
		up := 0.0
		if c.State == "Up" {
			up = 1
		}
		operatormetrics.SiteVPNConnectionUp.WithLabelValues(vpn.Namespace, vpn.Name, c.Name).Set(up)
	}
}

// forgetMetrics removes every series of a VPCSiteVPN.
func forgetMetrics(vpn *v1alpha1.VPCSiteVPN) {
	operatormetrics.SiteVPNConnectionUp.DeletePartialMatch(prometheus.Labels{"namespace": vpn.Namespace, "name": vpn.Name})
}

// ensureGateway returns the VPN gateway of vpn: the one the admin named, the one
// already made under the generated name, or a new one. It makes nothing when the
// zone already holds another route-mode VPN gateway or the subnet is shared.
func (r *Reconciler) ensureGateway(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, subnetID string) (*vpc.VPNGateway, error) {
	subnet, err := r.VPC.GetSubnet(ctx, subnetID)
	if err != nil {
		return nil, err
	}

	if vpn.Spec.GatewayID != "" {
		return r.adoptGateway(ctx, vpn, subnet.Zone)
	}

	name := r.gatewayName(vpn)
	all, err := r.VPC.ListVPNGateways(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Name == name {
			if all[i].Mode != vpn.Spec.Mode {
				return nil, refusal(fmt.Sprintf("VPN gateway %s is in %s mode, but the spec asks for %s; mode cannot change, delete the VPCSiteVPN and make a new one", all[i].ID, all[i].Mode, vpn.Spec.Mode))
			}
			all[i].Zone = subnet.Zone
			return &all[i], nil
		}
	}

	if vpn.Spec.Mode == "route" {
		if err := r.checkZoneFree(ctx, all, name, subnet.Zone); err != nil {
			return nil, err
		}
	}
	rips, err := r.VPC.ListSubnetReservedIPs(ctx, subnetID)
	if err != nil {
		return nil, err
	}
	for _, rip := range rips {
		if rip.TargetID != "" {
			return nil, refusal(fmt.Sprintf("subnet has other resources in it (reserved IP %q); the VPN gateway needs a subnet of its own", rip.Name))
		}
	}

	gw, err := r.VPC.CreateVPNGateway(ctx, vpc.CreateVPNGatewayOptions{
		Name:      name,
		SubnetID:  subnetID,
		Mode:      vpn.Spec.Mode,
		ClusterID: r.ClusterID,
		OwnerKind: ownerKind,
		OwnerName: vpn.Namespace + "/" + vpn.Name,
	})
	if err != nil {
		return nil, err
	}
	gw.Zone = subnet.Zone
	return gw, nil
}

// adoptGateway returns the VPN gateway the admin named, only if it carries this
// cluster's tag.
func (r *Reconciler) adoptGateway(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, zone string) (*vpc.VPNGateway, error) {
	gw, err := r.VPC.GetVPNGateway(ctx, vpn.Spec.GatewayID)
	if err != nil {
		return nil, err
	}
	ours, err := vpc.IsOurs(ctx, r.VPC, gw.Name, gw.CRN, r.ClusterID)
	if err != nil {
		return nil, err
	}
	if !ours {
		return nil, refusal(fmt.Sprintf("VPN gateway %s does not carry this cluster's tag; it is not adopted", gw.ID))
	}
	if gw.Mode != vpn.Spec.Mode {
		return nil, refusal(fmt.Sprintf("VPN gateway %s is in %s mode, but the spec asks for %s", gw.ID, gw.Mode, vpn.Spec.Mode))
	}
	gw.Zone = zone
	return gw, nil
}

// checkZoneFree refuses when another route-mode VPN gateway already sits in the
// zone. IBM allows one per zone per VPC; the refusal names the owner.
func (r *Reconciler) checkZoneFree(ctx context.Context, all []vpc.VPNGateway, own, zone string) error {
	subnets, err := r.VPC.ListSubnets(ctx, r.VPCID)
	if err != nil {
		return err
	}
	zoneOf := make(map[string]string, len(subnets))
	for _, s := range subnets {
		zoneOf[s.ID] = s.Zone
	}
	for _, g := range all {
		if g.Mode == "route" && g.Name != own && zoneOf[g.SubnetID] == zone {
			return refusal(fmt.Sprintf("zone %s already holds the route-mode VPN gateway %q; a VPC allows one per zone", zone, g.Name))
		}
	}
	return nil
}

// gatewayName is rovs-<cluster>-vpngw-<ns>-<name>-<hash>.
func (r *Reconciler) gatewayName(vpn *v1alpha1.VPCSiteVPN) string {
	return r.generatedName("vpngw", vpn.Namespace+"/"+vpn.Name, vpn.Namespace, vpn.Name)
}

// generatedName is rovs-<cluster>-<kind>-<parts>-<hash of hashInput>. The hash
// keeps names apart when long parts are cut to fit VPC's limit.
func (r *Reconciler) generatedName(kind, hashInput string, parts ...string) string {
	sum := sha256.Sum256([]byte(hashInput))
	suffix := "-" + hex.EncodeToString(sum[:])[:nameHashLen]
	head := vpc.NamePrefix(r.ClusterID) + kind + "-"
	segs := make([]string, len(parts))
	for i, p := range parts {
		segs[i] = vpc.NameSegment(p)
	}
	mid := strings.Join(segs, "-")
	if room := vpcNameMax - len(head) - len(suffix); len(mid) > room {
		mid = strings.TrimRight(mid[:room], "-")
	}
	return head + mid + suffix
}

// fail records a refusal and waits for the admin or a neighbour to change.
func (r *Reconciler) fail(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, msg string) (ctrl.Result, error) {
	log.FromContext(ctx).Info("VPCSiteVPN refused", "name", vpn.Name, "reason", msg)
	return r.setPhase(ctx, vpn, "Failed", msg, refusedRetry)
}

// setPhase writes phase and message to status and returns the requeue.
func (r *Reconciler) setPhase(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, phase, msg string, requeue time.Duration) (ctrl.Result, error) {
	vpn.Status.Phase = phase
	vpn.Status.Message = msg
	if err := r.Status().Update(ctx, vpn); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// SetupWithManager registers the controller. A change to a VPCSubnet wakes the
// VPCSiteVPNs that name it; a change to a gateway or its router pod wakes the
// provider gateway VPNs that name the gateway.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("sitevpn-controller")
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VPCSiteVPN{}).
		Watches(&v1alpha1.VPCSubnet{}, handler.EnqueueRequestsFromMapFunc(r.vpnsOfSubnet)).
		Watches(&v1alpha1.VPCNetworkGateway{}, handler.EnqueueRequestsFromMapFunc(r.vpnsOfGateway)).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.vpnsOfRouterPod)).
		Watches(&v1alpha1.Tenant{}, handler.EnqueueRequestsFromMapFunc(r.vpnsOfTenant)).
		Complete(r)
}

func (r *Reconciler) vpnsOfSubnet(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &v1alpha1.VPCSiteVPNList{}
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, v := range list.Items {
		if v.Spec.SubnetRef == obj.GetName() {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: v.Namespace, Name: v.Name}})
		}
	}
	return out
}
