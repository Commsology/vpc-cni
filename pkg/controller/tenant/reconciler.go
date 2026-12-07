// Package tenant reconciles Tenant objects: it reports what each tenant holds,
// whether it is in conflict or over quota, and, in dry run, what it would
// refuse. It changes nothing else and runs no deletes.
package tenant

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const resync = time.Minute

// Headroom is the account headroom reader.
type Headroom interface {
	tenant.HeadroomSource
	Last() (v1alpha1.AccountHeadroom, bool)
}

// Reconciler reconciles Tenant objects.
type Reconciler struct {
	client.Client
	Admit    *tenant.Admitter
	Headroom Headroom
	Limits   tenant.AccountLimits
	// NetworkResolver tells a network's topology. Dry run needs it to count a
	// VM the way the VM reconciler will.
	NetworkResolver func(ctx context.Context, ref, namespace string) (network.ResolvedNetwork, error)
	// VPC and ClusterID are used to tag the cluster's existing resources for
	// the tenant. A nil VPC skips tagging.
	VPC       vpc.Client
	ClusterID string

	// ManageAccess makes the Roles and bindings that link a Tenant's members to
	// the console. It is off unless the chart turns it on, because it needs the
	// right to write access objects.
	ManageAccess bool

	tags backfiller
}

// Reconcile writes the Tenant's status. A Tenant that is gone needs nothing:
// deleting a Tenant never deletes anything.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var t v1alpha1.Tenant
	if err := r.Get(ctx, req.NamespacedName, &t); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	var all v1alpha1.TenantList
	if err := r.List(ctx, &all); err != nil {
		return ctrl.Result{}, fmt.Errorf("list tenants: %w", err)
	}
	owner, conflicts := tenant.Owners(all.Items)

	used, err := r.Admit.Usage(ctx, t.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	foreign, err := r.foreignResources(ctx, &t, owner, all.Items)
	if err != nil {
		return ctrl.Result{}, err
	}

	old := t.Status.DeepCopy()
	st := &t.Status
	st.Used = used
	r.copyHeadroom(ctx, st)
	st.WouldRefuse, st.Untagged = nil, nil
	if t.Spec.DryRun {
		if st.WouldRefuse, err = r.wouldRefuse(ctx, &t, owner); err != nil {
			return ctrl.Result{}, err
		}
	} else if st.Untagged, err = r.backfill(ctx, &t, ownedNamespaces(&t, owner)); err != nil {
		return ctrl.Result{}, err
	}

	if r.ManageAccess {
		accessProblems, err := r.syncAccess(ctx, &t, ownedNamespaces(&t, owner))
		if err != nil {
			return ctrl.Result{}, err
		}
		c := metav1.Condition{Type: "AccessReady", Status: metav1.ConditionTrue, Reason: "AccessReady"}
		if len(accessProblems) > 0 {
			c.Status, c.Reason, c.Message = metav1.ConditionFalse, "AccessProblem", strings.Join(accessProblems, "; ")
		}
		meta.SetStatusCondition(&st.Conditions, c)
	}

	problems := append(append([]string(nil), conflicts[t.Name]...), foreign...)
	flag(st, "Conflict", len(problems) > 0, "Conflict", "NoConflict", strings.Join(problems, "; "))
	flag(st, "Ready", len(problems) == 0, "Ready", "Conflict", "")
	over := overQuota(used, t.Spec.Quota)
	flag(st, "UntaggedResources", len(st.Untagged) > 0, "UntaggedResources", "AllTagged", strings.Join(st.Untagged, "; "))
	flag(st, "OverQuota", len(over) > 0, "OverQuota", "WithinQuota", strings.Join(over, "; "))
	oc := r.overcommitted(all.Items)
	flag(st, "Overcommitted", len(oc) > 0, "Overcommitted", "WithinAccountLimits", strings.Join(oc, "; "))

	if !equality.Semantic.DeepEqual(old, st) {
		if err := r.Status().Update(ctx, &t); err != nil {
			if apierrors.IsConflict(err) {
				return ctrl.Result{Requeue: true}, nil
			}
			return ctrl.Result{}, fmt.Errorf("update tenant status: %w", err)
		}
	}
	return ctrl.Result{RequeueAfter: resync}, nil
}

// flag records a condition. The message is kept only while the condition is
// True.
func flag(st *v1alpha1.TenantStatus, typ string, on bool, onReason, offReason, msg string) {
	c := metav1.Condition{Type: typ, Status: metav1.ConditionFalse, Reason: offReason}
	if on {
		c.Status, c.Reason, c.Message = metav1.ConditionTrue, onReason, msg
	}
	meta.SetStatusCondition(&st.Conditions, c)
}

func (r *Reconciler) copyHeadroom(ctx context.Context, st *v1alpha1.TenantStatus) {
	if h, err := r.Headroom.Headroom(ctx); err == nil {
		st.Headroom = h
	} else if last, ok := r.Headroom.Last(); ok {
		st.Headroom = last
	}
}

func overQuota(used v1alpha1.TenantCounts, q v1alpha1.TenantQuota) []string {
	var out []string
	for _, k := range []struct {
		name  string
		limit *int32
		used  int32
	}{
		{"vms", q.VMs, used.VMs},
		{"gateways", q.Gateways, used.Gateways},
		{"vnis", q.VNIs, used.VNIs},
		{"floatingIPs", q.FloatingIPs, used.FloatingIPs},
		{"publicAddressRanges", q.PublicAddressRanges, used.PublicAddressRanges},
		{"loadBalancers", q.LoadBalancers, used.LoadBalancers},
		{"siteVPNs", q.SiteVPNs, used.SiteVPNs},
		{"networks", q.Networks, used.Networks},
	} {
		if k.limit != nil && k.used > *k.limit {
			out = append(out, fmt.Sprintf("%s %d/%d", k.name, k.used, *k.limit))
		}
	}
	return out
}

// overcommitted warns when the tenants' quotas for an account-limited kind add
// up to more than the account has.
func (r *Reconciler) overcommitted(tenants []v1alpha1.Tenant) []string {
	var fips, pars, lbs, vpns int32
	for _, t := range tenants {
		if q := t.Spec.Quota.LoadBalancers; q != nil {
			lbs += *q
		}
		if q := t.Spec.Quota.SiteVPNs; q != nil {
			vpns += *q
		}
		if q := t.Spec.Quota.FloatingIPs; q != nil {
			fips += *q
		}
		if q := t.Spec.Quota.PublicAddressRanges; q != nil {
			pars += *q
		}
	}
	var out []string
	if fips > r.Limits.FloatingIPsPerZone {
		out = append(out, fmt.Sprintf("floatingIPs quota sum %d, account limit %d", fips, r.Limits.FloatingIPsPerZone))
	}
	if pars > r.Limits.PublicAddressRangesPerRegion {
		out = append(out, fmt.Sprintf("publicAddressRanges quota sum %d, account limit %d", pars, r.Limits.PublicAddressRangesPerRegion))
	}
	if lbs > r.Limits.LoadBalancersPerRegion && r.Limits.LoadBalancersPerRegion > 0 {
		out = append(out, fmt.Sprintf("loadBalancers quota sum %d, account limit %d", lbs, r.Limits.LoadBalancersPerRegion))
	}
	if vpns > r.Limits.SiteVPNsPerZone && r.Limits.SiteVPNsPerZone > 0 {
		out = append(out, fmt.Sprintf("siteVPNs quota sum %d, account limit %d", vpns, r.Limits.SiteVPNsPerZone))
	}
	return out
}

// ownedNamespaces lists the tenant's namespaces that it won in any conflict.
func ownedNamespaces(t *v1alpha1.Tenant, owner tenant.Ownership) []string {
	var out []string
	for _, ns := range t.Spec.Namespaces {
		if owner.Namespace[ns] == t.Name {
			out = append(out, ns)
		}
	}
	return out
}

// grantOf returns the tenant named in an object's grant, or "".
func grantOf(obj client.Object) string {
	var g *v1alpha1.TenantGrant
	switch o := obj.(type) {
	case *v1alpha1.VPCVirtualMachine:
		g = o.Status.Tenant
	case *v1alpha1.VPCNetworkGateway:
		g = o.Status.Tenant
	case *v1alpha1.FloatingIP:
		g = o.Status.Tenant
	case *v1alpha1.VirtualNetworkInterface:
		g = o.Status.Tenant
	case *v1alpha1.VPCLoadBalancer:
		g = o.Status.Tenant
	case *v1alpha1.VPCSiteVPN:
		g = o.Status.Tenant
	}
	if g == nil {
		return ""
	}
	return g.Tenant
}

// objectsIn lists every object a tenant governs in a namespace.
func (r *Reconciler) objectsIn(ctx context.Context, ns string) ([]client.Object, error) {
	var out []client.Object
	in := client.InNamespace(ns)
	var vms v1alpha1.VPCVirtualMachineList
	if err := r.List(ctx, &vms, in); err != nil {
		return nil, fmt.Errorf("list VPCVirtualMachines in %s: %w", ns, err)
	}
	for i := range vms.Items {
		out = append(out, &vms.Items[i])
	}
	var vngs v1alpha1.VPCNetworkGatewayList
	if err := r.List(ctx, &vngs, in); err != nil {
		return nil, fmt.Errorf("list VPCNetworkGateways in %s: %w", ns, err)
	}
	for i := range vngs.Items {
		out = append(out, &vngs.Items[i])
	}
	var fips v1alpha1.FloatingIPList
	if err := r.List(ctx, &fips, in); err != nil {
		return nil, fmt.Errorf("list FloatingIPs in %s: %w", ns, err)
	}
	for i := range fips.Items {
		out = append(out, &fips.Items[i])
	}
	var vnis v1alpha1.VirtualNetworkInterfaceList
	if err := r.List(ctx, &vnis, in); err != nil {
		return nil, fmt.Errorf("list VirtualNetworkInterfaces in %s: %w", ns, err)
	}
	for i := range vnis.Items {
		out = append(out, &vnis.Items[i])
	}
	var lbs v1alpha1.VPCLoadBalancerList
	if err := r.List(ctx, &lbs, in); err != nil {
		return nil, fmt.Errorf("list VPCLoadBalancers in %s: %w", ns, err)
	}
	for i := range lbs.Items {
		out = append(out, &lbs.Items[i])
	}
	var vpns v1alpha1.VPCSiteVPNList
	if err := r.List(ctx, &vpns, in); err != nil {
		return nil, fmt.Errorf("list VPCSiteVPNs in %s: %w", ns, err)
	}
	for i := range vpns.Items {
		out = append(out, &vpns.Items[i])
	}
	return out, nil
}

// foreignResources reports objects in this tenant's namespaces that hold a
// grant from another tenant that still exists. That happens when a namespace
// moves from one tenant to another.
func (r *Reconciler) foreignResources(ctx context.Context, t *v1alpha1.Tenant, owner tenant.Ownership, all []v1alpha1.Tenant) ([]string, error) {
	exists := map[string]bool{}
	for _, o := range all {
		exists[o.Name] = true
	}
	var out []string
	for _, ns := range t.Spec.Namespaces {
		if owner.Namespace[ns] != t.Name {
			continue
		}
		objs, err := r.objectsIn(ctx, ns)
		if err != nil {
			return nil, err
		}
		n := map[string]int{}
		for _, o := range objs {
			if g := grantOf(o); g != "" && g != t.Name && exists[g] {
				n[g]++
			}
		}
		names := make([]string, 0, len(n))
		for g := range n {
			names = append(names, g)
		}
		sort.Strings(names)
		for _, g := range names {
			out = append(out, fmt.Sprintf("namespace %q has %d resources owned by tenant %q", ns, n[g], g))
		}
	}
	return out, nil
}

// wouldRefuse lists, for a tenant in dry run, each object the checks would
// refuse. It changes nothing.
func (r *Reconciler) wouldRefuse(ctx context.Context, t *v1alpha1.Tenant, owner tenant.Ownership) ([]string, error) {
	var out []string
	for _, ns := range t.Spec.Namespaces {
		if owner.Namespace[ns] != t.Name {
			continue
		}
		objs, err := r.objectsIn(ctx, ns)
		if err != nil {
			return nil, err
		}
		for _, obj := range objs {
			req, kind, ok, err := r.requestFor(ctx, obj)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			err = r.Admit.Check(ctx, req)
			if ref, isRef := tenant.AsRefusal(err); isRef {
				out = append(out, fmt.Sprintf("%s/%s/%s: %s", kind, ns, obj.GetName(), ref.Message))
			} else if err != nil {
				return nil, err
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// requestFor builds the admission request an object would make. ok is false for
// an object a real VM controls: the VM stands for it.
func (r *Reconciler) requestFor(ctx context.Context, obj client.Object) (req tenant.Request, kind string, ok bool, err error) {
	req = tenant.Request{Object: obj}
	switch o := obj.(type) {
	case *v1alpha1.VPCVirtualMachine:
		kind = "VPCVirtualMachine"
		topo := map[string]string{}
		for _, n := range o.Spec.Networks {
			if rn, rerr := r.NetworkResolver(ctx, n.CUDNRef, o.Namespace); rerr == nil {
				topo[n.CUDNRef] = rn.Topology
			}
		}
		req.Want, req.Uses = tenant.WantVM(o, topo)
		req.Current = o.Status.Tenant
		req.Held = tenant.HeldVM(o)
	case *v1alpha1.VPCNetworkGateway:
		kind = "VPCNetworkGateway"
		req.Want, req.Uses = tenant.WantGateway(o)
		req.Current = o.Status.Tenant
		req.Held = tenant.HeldGateway(o)
	case *v1alpha1.FloatingIP:
		kind = "FloatingIP"
		req.Want = tenant.WantFloatingIP(o)
		req.Current = o.Status.Tenant
		req.Held = tenant.HeldFloatingIP(o)
	case *v1alpha1.VirtualNetworkInterface:
		kind = "VirtualNetworkInterface"
		req.Want, req.Uses = tenant.WantVNI(o)
		req.Current = o.Status.Tenant
		req.Held = tenant.HeldVNI(o)
	case *v1alpha1.VPCLoadBalancer:
		kind = "VPCLoadBalancer"
		engine, eerr := lbpkg.ChooseEngine(o.Spec)
		// A spec the engine choice refuses is counted as a VPC load balancer: a
		// missing answer must not lower the count.
		req.Want, req.Uses = tenant.WantLoadBalancer(o, eerr != nil || engine != lbpkg.EngineGateway)
		req.Current = o.Status.Tenant
		req.Held = tenant.HeldLoadBalancer(o)
	case *v1alpha1.VPCSiteVPN:
		kind = "VPCSiteVPN"
		req.Want, req.Uses = tenant.WantSiteVPN(o)
		req.Current = o.Status.Tenant
		req.Held = tenant.HeldSiteVPN(o)
	default:
		return req, "", false, nil
	}
	if kind == "FloatingIP" || kind == "VirtualNetworkInterface" {
		parent, perr := tenant.ParentVM(ctx, r.Client, obj)
		if perr != nil {
			return req, kind, false, perr
		}
		if parent != nil {
			return req, kind, false, nil
		}
	}
	return req, kind, true, nil
}

// tenantOfNamespace maps an object to the Tenant that owns its namespace.
func (r *Reconciler) tenantOfNamespace(ctx context.Context, obj client.Object) []reconcile.Request {
	var all v1alpha1.TenantList
	if err := r.List(ctx, &all); err != nil {
		return nil
	}
	owner, _ := tenant.Owners(all.Items)
	if name, ok := owner.Namespace[obj.GetNamespace()]; ok {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: name}}}
	}
	return nil
}

// SetupWithManager registers the Tenant reconciler. It also wakes on any object
// a tenant governs, so usage and dry-run results stay current.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	toTenant := handler.EnqueueRequestsFromMapFunc(r.tenantOfNamespace)
	return ctrl.NewControllerManagedBy(mgr).
		Named("tenant").
		For(&v1alpha1.Tenant{}).
		Watches(&v1alpha1.VPCVirtualMachine{}, toTenant).
		Watches(&v1alpha1.VPCNetworkGateway{}, toTenant).
		Watches(&v1alpha1.FloatingIP{}, toTenant).
		Watches(&v1alpha1.VirtualNetworkInterface{}, toTenant).
		Complete(r)
}
