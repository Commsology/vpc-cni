package loadbalancer

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/networkgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwlb"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// reconcileGateway serves a load balancer whose engine is the gateway: the
// gateway controller renders it into its router, and this pass reports what
// the router says it serves. No VPC load balancer is made; one left from the
// VPC engine is deleted first, so a public one does not stay on the internet.
// settled says status already records the gateway engine for this spec. A
// settled load balancer lists the VPC only once an hour, so a steady one costs
// almost no VPC calls; the hourly look finds one a lost status write left.
func (r *Reconciler) reconcileGateway(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, settled bool) (ctrl.Result, error) {
	var old *vpc.LoadBalancer
	if !settled || lb.Status.VPCLoadBalancer != nil || r.recheckDue(lb) {
		var err error
		if old, err = r.find(ctx, lb); err != nil {
			return ctrl.Result{}, err
		}
		if old == nil {
			r.cleared.Store(lb.UID, r.clock())
		}
	}
	if old != nil {
		if err := r.VPC.DeleteLoadBalancer(ctx, old.ID); err != nil {
			return r.writeFailed(ctx, lb, err)
		}
		lb.Status.VPCLoadBalancer = nil
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseProvisioning, "the engine changed to gateway: the VPC load balancer is deleted", busyInterval)
	}
	lb.Status.VPCLoadBalancer = nil

	gw := &v1alpha1.VPCNetworkGateway{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: lb.Namespace, Name: lb.Spec.Placement.Gateway}, gw); err != nil {
		if apierrors.IsNotFound(err) {
			return r.setPhase(ctx, lb, v1alpha1.LBPhasePending, "waiting for gateway "+lb.Spec.Placement.Gateway, pendingInterval)
		}
		return ctrl.Result{}, err
	}
	secrets := r.Secrets
	if secrets == nil {
		secrets = r.Client
	}
	if msg, err := networkgateway.CheckTLSSecrets(ctx, secrets, lb); err != nil {
		return ctrl.Result{}, err
	} else if msg != "" {
		return r.refuse(ctx, lb, msg)
	}

	raw, readable := networkgateway.ActiveRouterStatus(ctx, r.Client, gw, r.RouterStatus)
	if !readable {
		raw = nil
	}
	admitted, refused, err := networkgateway.AdmitLoadBalancers(ctx, r.Client, secrets, gw, raw, r.StaticMemberCIDRs)
	if err != nil {
		return ctrl.Result{}, err
	}
	if why, ok := refused[lb.Name]; ok {
		return r.refuse(ctx, lb, why)
	}
	var mine *gwlb.Admitted
	for i := range admitted {
		if admitted[i].LB.Name == lb.Name {
			mine = &admitted[i]
		}
	}
	if mine == nil {
		return r.setPhase(ctx, lb, v1alpha1.LBPhasePending, "gateway "+gw.Name+" does not serve this load balancer", pendingInterval)
	}
	lb.Status.Gateway = &v1alpha1.LBGatewayStatus{Name: gw.Name, Address: mine.Bind.Address, Reachable: mine.Reachable}
	r.reportTransparentRoute(lb, gw)

	if !readable {
		r.engineReady(lb, metav1.ConditionUnknown, "RouterUnreadable", "the router of gateway "+gw.Name+" cannot be read")
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseProvisioning, "the router of gateway "+gw.Name+" cannot be read", busyInterval)
	}
	report, err := gwlb.ParseRouterLB(raw)
	if err != nil {
		return ctrl.Result{}, err
	}
	if report.Rejected != "" {
		r.engineReady(lb, metav1.ConditionFalse, "Rejected", "the router refused its load balancer config: "+report.Rejected)
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseDegraded, "the router refused its load balancer config: "+report.Rejected, quietInterval)
	}
	pools, loaded := report.LBs[lb.Name]
	if !loaded {
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseProvisioning, "the router of gateway "+gw.Name+" has not loaded this load balancer yet", busyInterval)
	}
	r.engineReady(lb, metav1.ConditionTrue, "Serving", "the router of gateway "+gw.Name+" serves this load balancer")
	faulted := recordPools(lb, pools)

	vms := &v1alpha1.VPCVirtualMachineList{}
	if err := r.List(ctx, vms); err != nil {
		return ctrl.Result{}, err
	}
	sources := func(p v1alpha1.LBPool) []string {
		if lb.Spec.SourceNAT == "transparent" {
			return nil // the clients' own addresses: not known in advance
		}
		return []string{gatewayAddress(gw, p.Members.Network)}
	}
	if err := r.reportReach(ctx, lb, sources, nil, vms.Items); err != nil {
		return ctrl.Result{}, err
	}
	if len(faulted) > 0 {
		return r.setPhase(ctx, lb, v1alpha1.LBPhaseDegraded, faultedMessage(faulted), quietInterval)
	}
	return r.setPhase(ctx, lb, v1alpha1.LBPhaseReady, "", quietInterval)
}

// recheckDue says the last look for a VPC load balancer is an hour old, or
// this operator has not looked since it started.
func (r *Reconciler) recheckDue(lb *v1alpha1.VPCLoadBalancer) bool {
	at, ok := r.cleared.Load(lb.UID)
	return !ok || r.clock().Sub(at.(time.Time)) >= clearedRecheck
}

func (r *Reconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Reconciler) engineReady(lb *v1alpha1.VPCLoadBalancer, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&lb.Status.Conditions, metav1.Condition{Type: v1alpha1.LBConditionEngineReady,
		Status: status, Reason: reason, Message: msg, ObservedGeneration: lb.Generation})
}

// recordPools copies the router's members into the status, in spec order, and
// returns the members failing their health check. A static member has no VM.
func recordPools(lb *v1alpha1.VPCLoadBalancer, pools map[string][]gwlb.MemberHealth) []string {
	var faulted []string
	lb.Status.Pools = nil
	for _, p := range lb.Spec.Pools {
		ps := v1alpha1.LBPoolStatus{Name: p.Name}
		for _, m := range pools[p.Name] {
			vm := m.Name
			if strings.HasPrefix(vm, "static") {
				vm = ""
			}
			ps.Members = append(ps.Members, v1alpha1.LBMemberStatus{VM: vm, Address: m.Address, Port: m.Port, Health: m.Health})
			if m.Health == "faulted" {
				faulted = append(faulted, m.Name)
			}
		}
		lb.Status.Pools = append(lb.Status.Pools, ps)
	}
	sort.Strings(faulted)
	return faulted
}

// reportTransparentRoute warns when a transparent load balancer's members
// may not reply through the gateway: the operator knows their route only when
// the gateway hands it out by DHCP on the members' network.
func (r *Reconciler) reportTransparentRoute(lb *v1alpha1.VPCLoadBalancer, gw *v1alpha1.VPCNetworkGateway) {
	if lb.Spec.SourceNAT != "transparent" {
		meta.RemoveStatusCondition(&lb.Status.Conditions, v1alpha1.LBConditionMembersRouteViaGateway)
		return
	}
	dhcp := map[string]bool{}
	for _, n := range gw.Status.Networks {
		dhcp[n.Name] = n.DHCP != nil && n.DHCP.Enabled
	}
	var unknown []string
	for _, p := range lb.Spec.Pools {
		if !dhcp[p.Members.Network] {
			unknown = append(unknown, p.Members.Network)
		}
	}
	c := metav1.Condition{Type: v1alpha1.LBConditionMembersRouteViaGateway, Status: metav1.ConditionTrue, Reason: "GatewayDHCP",
		Message: "the gateway hands out its own address as the members' router", ObservedGeneration: lb.Generation}
	if len(unknown) > 0 {
		c.Status, c.Reason = metav1.ConditionFalse, "RouteUnknown"
		c.Message = fmt.Sprintf("the operator cannot see the members' route on %s; they must send replies through gateway %s", strings.Join(unknown, ", "), gw.Name)
	}
	meta.SetStatusCondition(&lb.Status.Conditions, c)
}

// gatewayAddress is the gateway's own address on a network, without prefix.
func gatewayAddress(gw *v1alpha1.VPCNetworkGateway, network string) string {
	for _, n := range gw.Spec.Networks {
		if n.Name == network {
			if p, err := netip.ParsePrefix(n.Address); err == nil {
				return p.Addr().String()
			}
			return n.Address
		}
	}
	return ""
}

// lbsOfGateway wakes the load balancers that name a gateway when it changes:
// its router, floating IP or networks decide what they serve.
func (r *Reconciler) lbsOfGateway(ctx context.Context, obj client.Object) []reconcile.Request {
	list := &v1alpha1.VPCLoadBalancerList{}
	if err := r.List(ctx, list, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var out []reconcile.Request
	for _, l := range list.Items {
		if l.Spec.Placement.Gateway == obj.GetName() {
			out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: l.Namespace, Name: l.Name}})
		}
	}
	return out
}
