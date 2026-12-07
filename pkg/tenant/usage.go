package tenant

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func add(a *v1alpha1.TenantCounts, b v1alpha1.TenantCounts) {
	a.VMs += b.VMs
	a.Gateways += b.Gateways
	a.VNIs += b.VNIs
	a.FloatingIPs += b.FloatingIPs
	a.PublicAddressRanges += b.PublicAddressRanges
	a.LoadBalancers += b.LoadBalancers
	a.SiteVPNs += b.SiteVPNs
	a.Networks += b.Networks
}

// namespacesOf lists the namespaces a tenant owns, after conflicts are settled.
func (a *Admitter) namespacesOf(ctx context.Context, tenant string) ([]string, error) {
	var list v1alpha1.TenantList
	if err := a.Reader.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	owner, _ := Owners(list.Items)
	var out []string
	for ns, name := range owner.Namespace {
		if name == tenant {
			out = append(out, ns)
		}
	}
	return out, nil
}

// Usage sums what the tenant's objects hold, from the grants in their status.
// A grant the Admitter has made but not yet written wins over the cached one.
// A floating IP or interface that a real VM controls is covered by the VM's
// grant, one for each the grant counts; any more count in full, because a
// namespace editor can add children to their own VM. An object missing from the
// cache is not counted.
func (a *Admitter) Usage(ctx context.Context, tenant string) (v1alpha1.TenantCounts, error) {
	return a.usage(ctx, tenant, "")
}

// effective is the grant to use for an object: a pending one the Admitter made
// wins over the cached one, and is dropped once the cache has caught up.
func (a *Admitter) effective(uid types.UID, cached *v1alpha1.TenantGrant) *v1alpha1.TenantGrant {
	a.mu.Lock()
	defer a.mu.Unlock()
	ov, ok := a.overlay[uid]
	if !ok {
		return cached
	}
	if cached != nil && *cached == ov {
		delete(a.overlay, uid)
	}
	return &ov
}

// budget is how many children of each kind a parent's grant still covers.
type budget struct{ vnis, fips int32 }

func (a *Admitter) usage(ctx context.Context, tenant string, exclude types.UID) (v1alpha1.TenantCounts, error) {
	var total v1alpha1.TenantCounts
	namespaces, err := a.namespacesOf(ctx, tenant)
	if err != nil {
		return total, err
	}
	networks, err := a.networksOf(ctx, tenant)
	if err != nil {
		return total, err
	}
	total.Networks = networks
	seen := map[types.UID]bool{}
	budgets := map[types.UID]*budget{}
	count := func(obj client.Object, cached *v1alpha1.TenantGrant) {
		uid := obj.GetUID()
		seen[uid] = true
		if g := a.effective(uid, cached); g != nil && g.Tenant == tenant && uid != exclude {
			add(&total, g.Counts)
		}
	}
	// child counts a VNI or floating IP. It is free while the parent's grant
	// covers it, and counts as one otherwise.
	child := func(obj client.Object, parent *v1alpha1.VPCVirtualMachine, isVNI bool) {
		seen[obj.GetUID()] = true
		if obj.GetUID() == exclude {
			return // the object being admitted is not counted against itself
		}
		b, ok := budgets[parent.UID]
		if !ok {
			b = &budget{}
			if g := a.effective(parent.UID, parent.Status.Tenant); g != nil && g.Tenant == tenant {
				b.vnis, b.fips = g.Counts.VNIs, g.Counts.FloatingIPs
			}
			budgets[parent.UID] = b
		}
		left := &b.fips
		if isVNI {
			left = &b.vnis
		}
		if *left > 0 {
			*left--
			return
		}
		if isVNI {
			total.VNIs++
		} else {
			total.FloatingIPs++
		}
	}
	for _, ns := range namespaces {
		in := client.InNamespace(ns)
		var vms v1alpha1.VPCVirtualMachineList
		if err := a.Reader.List(ctx, &vms, in); err != nil {
			return total, fmt.Errorf("list VPCVirtualMachines in %s: %w", ns, err)
		}
		for i := range vms.Items {
			count(&vms.Items[i], vms.Items[i].Status.Tenant)
		}
		var vngs v1alpha1.VPCNetworkGatewayList
		if err := a.Reader.List(ctx, &vngs, in); err != nil {
			return total, fmt.Errorf("list VPCNetworkGateways in %s: %w", ns, err)
		}
		for i := range vngs.Items {
			count(&vngs.Items[i], vngs.Items[i].Status.Tenant)
		}
		var fips v1alpha1.FloatingIPList
		if err := a.Reader.List(ctx, &fips, in); err != nil {
			return total, fmt.Errorf("list FloatingIPs in %s: %w", ns, err)
		}
		for i := range fips.Items {
			if p, err := ParentVM(ctx, a.Reader, &fips.Items[i]); err != nil {
				return total, err
			} else if p != nil {
				child(&fips.Items[i], p, false)
				continue
			}
			count(&fips.Items[i], fips.Items[i].Status.Tenant)
		}
		var lbs v1alpha1.VPCLoadBalancerList
		if err := a.Reader.List(ctx, &lbs, in); err != nil {
			return total, fmt.Errorf("list VPCLoadBalancers in %s: %w", ns, err)
		}
		for i := range lbs.Items {
			count(&lbs.Items[i], lbs.Items[i].Status.Tenant)
		}
		var vpns v1alpha1.VPCSiteVPNList
		if err := a.Reader.List(ctx, &vpns, in); err != nil {
			return total, fmt.Errorf("list VPCSiteVPNs in %s: %w", ns, err)
		}
		for i := range vpns.Items {
			count(&vpns.Items[i], vpns.Items[i].Status.Tenant)
		}
		var vnis v1alpha1.VirtualNetworkInterfaceList
		if err := a.Reader.List(ctx, &vnis, in); err != nil {
			return total, fmt.Errorf("list VirtualNetworkInterfaces in %s: %w", ns, err)
		}
		for i := range vnis.Items {
			if p, err := ParentVM(ctx, a.Reader, &vnis.Items[i]); err != nil {
				return total, err
			} else if p != nil {
				child(&vnis.Items[i], p, true)
				continue
			}
			count(&vnis.Items[i], vnis.Items[i].Status.Tenant)
		}
	}
	a.mu.Lock()
	for uid, g := range a.overlay {
		if g.Tenant == tenant && !seen[uid] {
			delete(a.overlay, uid)
		}
	}
	a.mu.Unlock()
	return total, nil
}

// networksOf counts the cluster-wide networks that carry the tenant's label. A
// cluster without the network kind has none.
func (a *Admitter) networksOf(ctx context.Context, tenant string) (int32, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetworkList"})
	if err := a.Reader.List(ctx, l, client.MatchingLabels{NetworkLabel: tenant}); err != nil {
		if meta.IsNoMatchError(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("list networks of tenant %s: %w", tenant, err)
	}
	var n int32
	for i := range l.Items {
		if l.Items[i].GetDeletionTimestamp().IsZero() {
			n++
		}
	}
	return n, nil
}
