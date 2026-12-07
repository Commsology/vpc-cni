package tenant

import (
	"context"
	"fmt"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// HeadroomSource reports what is left of the shared account limits, with the
// platform reserve already held back.
type HeadroomSource interface {
	Headroom(ctx context.Context) (v1alpha1.AccountHeadroom, error)
}

// Request asks whether an object may hold what it wants.
type Request struct {
	Object client.Object
	// Current is the grant already in the object's status, if any.
	Current *v1alpha1.TenantGrant
	// Want is everything the object should hold, not only the growth.
	Want v1alpha1.TenantCounts
	Uses Uses
	// Held is what the object already holds in the VPC, read from its status, or
	// nil if it holds nothing (it is new, or it predates its tenant). An object
	// with no grant is granted what it holds whatever the quota; anything it
	// wants beyond that is checked like a new request.
	Held *v1alpha1.TenantCounts
}

// Admitter decides whether a tenant's object may be created or may grow. It
// keeps the grants it has made but not yet seen in a status, so two objects
// created at the same moment cannot both take the last unit of a quota.
type Admitter struct {
	Dir      *Directory
	Reader   client.Reader
	Headroom HeadroomSource
	// OwnUDN reports whether a UserDefinedNetwork of that name exists in the
	// namespace. A tenant's own namespace networks need no allow-list entry, but
	// an object can name a cluster-wide network and call it a UDN, so the
	// network must really exist there. nil means no lookup: the exception is off.
	OwnUDN func(ctx context.Context, namespace, name string) (bool, error)

	mu      sync.Mutex
	locks   map[string]*sync.Mutex
	overlay map[types.UID]v1alpha1.TenantGrant
	// since is what was granted of the account-limited kinds after the
	// headroom read stamped sinceAt.
	since   v1alpha1.TenantCounts
	sinceAt string
}

// ready makes the maps. The caller holds a.mu.
func (a *Admitter) ready() {
	if a.locks == nil {
		a.locks = map[string]*sync.Mutex{}
		a.overlay = map[types.UID]v1alpha1.TenantGrant{}
	}
}

func (a *Admitter) lockFor(tenant string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ready()
	l, ok := a.locks[tenant]
	if !ok {
		l = &sync.Mutex{}
		a.locks[tenant] = l
	}
	return l
}

// Admit checks the request under the tenant's lock and, if it passes, records
// the grant. It returns nil, nil for a platform namespace and for a tenant in
// dry run. A *Refusal means "no"; any other error means "try again".
func (a *Admitter) Admit(ctx context.Context, req Request) (*v1alpha1.TenantGrant, error) {
	t, err := a.Dir.TenantFor(ctx, req.Object.GetNamespace())
	if err != nil || t == nil {
		return nil, err
	}
	l := a.lockFor(t.Name)
	l.Lock()
	defer l.Unlock()
	return a.decide(ctx, t, req, true)
}

// Check runs the same checks as Admit for the governing tenant, dry run
// included, and records nothing. It returns nil for a platform namespace.
func (a *Admitter) Check(ctx context.Context, req Request) error {
	t, err := a.Dir.Governing(ctx, req.Object.GetNamespace())
	if err != nil || t == nil {
		return err
	}
	a.mu.Lock()
	a.ready()
	a.mu.Unlock()
	_, err = a.decide(ctx, t, req, false)
	return err
}

func refuse(reason, tenant, format string, args ...any) *Refusal {
	return &Refusal{Reason: reason, Tenant: tenant, Message: fmt.Sprintf(format, args...)}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (a *Admitter) checkAllowed(ctx context.Context, t *v1alpha1.Tenant, uses Uses) error {
	al := t.Spec.Allow
	for _, n := range uses.Networks {
		if contains(al.Networks, n.Name) || contains(al.SharedNetworks, n.Name) {
			continue
		}
		// Only a ref that says UserDefinedNetwork, in a namespace of the
		// tenant, and that names a UDN that exists there, is the tenant's own.
		// An uplink gives a bare name and a namespace, and the same name can be
		// a cluster-wide network.
		if n.Kind == kindUDN && contains(t.Spec.Namespaces, n.Namespace) && a.OwnUDN != nil {
			ok, err := a.OwnUDN(ctx, n.Namespace, n.Name)
			if err != nil {
				return fmt.Errorf("look up UserDefinedNetwork %s/%s: %w", n.Namespace, n.Name, err)
			}
			if ok {
				continue
			}
		}
		return refuse(ReasonNotAllowed, t.Name, "tenant %q may not use network %s", t.Name, n.Name)
	}
	for _, id := range uses.SecurityGroupIDs {
		if !contains(al.SecurityGroupIDs, id) {
			return refuse(ReasonNotAllowed, t.Name, "tenant %q may not use security group %s", t.Name, id)
		}
	}
	for _, id := range uses.FloatingIPIDs {
		if !contains(al.FloatingIPIDs, id) {
			return refuse(ReasonNotAllowed, t.Name, "tenant %q may not use floating IP %s", t.Name, id)
		}
	}
	for _, id := range uses.PublicAddressRangeIDs {
		if !contains(al.PublicAddressRangeIDs, id) {
			return refuse(ReasonNotAllowed, t.Name, "tenant %q may not use public address range %s", t.Name, id)
		}
	}
	for _, id := range uses.SubnetIDs {
		if !contains(al.SubnetIDs, id) {
			return refuse(ReasonNotAllowed, t.Name, "tenant %q may not use VPC subnet %s", t.Name, id)
		}
	}
	for _, id := range uses.VPNGatewayIDs {
		if !contains(al.VPNGatewayIDs, id) {
			return refuse(ReasonNotAllowed, t.Name, "tenant %q may not use VPN gateway %s", t.Name, id)
		}
	}
	return nil
}

func grow(want, cur int32) int32 {
	if want > cur {
		return want - cur
	}
	return 0
}

func (a *Admitter) checkQuota(t *v1alpha1.Tenant, used, want, cur v1alpha1.TenantCounts) error {
	q := t.Spec.Quota
	for _, k := range []struct {
		name            string
		limit           *int32
		used, want, cur int32
	}{
		{"vms", q.VMs, used.VMs, want.VMs, cur.VMs},
		{"gateways", q.Gateways, used.Gateways, want.Gateways, cur.Gateways},
		{"vnis", q.VNIs, used.VNIs, want.VNIs, cur.VNIs},
		{"floatingIPs", q.FloatingIPs, used.FloatingIPs, want.FloatingIPs, cur.FloatingIPs},
		{"publicAddressRanges", q.PublicAddressRanges, used.PublicAddressRanges, want.PublicAddressRanges, cur.PublicAddressRanges},
		{"loadBalancers", q.LoadBalancers, used.LoadBalancers, want.LoadBalancers, cur.LoadBalancers},
		{"siteVPNs", q.SiteVPNs, used.SiteVPNs, want.SiteVPNs, cur.SiteVPNs},
	} {
		if k.limit != nil && grow(k.want, k.cur) > 0 && k.used+k.want > *k.limit {
			return refuse(ReasonQuotaExceeded, t.Name, "QuotaExceeded: %s %d/%d", k.name, k.used, *k.limit)
		}
	}
	return nil
}

// checkHeadroom refuses growth the shared account cannot take. When commit is
// true it also records the growth, under the same lock as the check, so the
// next caller sees it before the headroom is read again.
func (a *Admitter) checkHeadroom(ctx context.Context, t *v1alpha1.Tenant, growth v1alpha1.TenantCounts, commit bool) error {
	if growth.FloatingIPs == 0 && growth.PublicAddressRanges == 0 && growth.LoadBalancers == 0 && growth.SiteVPNs == 0 {
		return nil
	}
	h, err := a.Headroom.Headroom(ctx)
	if err != nil {
		return fmt.Errorf("read account headroom: %w", err)
	}
	stamp := ""
	if h.CheckedAt != nil {
		stamp = h.CheckedAt.UTC().String()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if stamp != a.sinceAt {
		a.sinceAt, a.since = stamp, v1alpha1.TenantCounts{}
	}
	for _, k := range []struct {
		name, where string
		left        *int32
		grow, since int32
	}{
		{"floatingIPs", "zone", h.FloatingIPs, growth.FloatingIPs, a.since.FloatingIPs},
		{"publicAddressRanges", "region", h.PublicAddressRanges, growth.PublicAddressRanges, a.since.PublicAddressRanges},
		{"loadBalancers", "region", h.LoadBalancers, growth.LoadBalancers, a.since.LoadBalancers},
		{"siteVPNs", "zone", h.SiteVPNs, growth.SiteVPNs, a.since.SiteVPNs},
	} {
		if k.left != nil && k.grow > 0 && k.grow > *k.left-k.since {
			return refuse(ReasonAccountLimit, t.Name, "AccountLimit: %s %d left in the %s", k.name, max(*k.left-k.since, 0), k.where)
		}
	}
	if commit {
		a.since.FloatingIPs += growth.FloatingIPs
		a.since.PublicAddressRanges += growth.PublicAddressRanges
		a.since.LoadBalancers += growth.LoadBalancers
		a.since.SiteVPNs += growth.SiteVPNs
	}
	return nil
}

func (a *Admitter) decide(ctx context.Context, t *v1alpha1.Tenant, req Request, commit bool) (*v1alpha1.TenantGrant, error) {
	granted, err := a.decideGrant(ctx, t, req, commit)
	if err != nil && req.Held != nil && req.Current == nil {
		// Refused, but the object already holds resources: hand back a grant
		// for what it holds so the caller records it and usage counts it.
		held := &v1alpha1.TenantGrant{Tenant: t.Name, Counts: *req.Held}
		if commit {
			a.mu.Lock()
			a.overlay[req.Object.GetUID()] = *held
			a.mu.Unlock()
		}
		if _, ok := AsRefusal(err); ok {
			return held, err
		}
	}
	return granted, err
}

func (a *Admitter) decideGrant(ctx context.Context, t *v1alpha1.Tenant, req Request, commit bool) (*v1alpha1.TenantGrant, error) {
	if err := a.checkAllowed(ctx, t, req.Uses); err != nil {
		return nil, err
	}
	current := req.Current
	if current != nil && current.Tenant != t.Name {
		current = nil
	}
	if current == nil && req.Held != nil {
		current = &v1alpha1.TenantGrant{Tenant: t.Name, Counts: *req.Held}
	}
	var cur v1alpha1.TenantCounts
	if current != nil {
		cur = current.Counts
	}
	granted := &v1alpha1.TenantGrant{Tenant: t.Name, Counts: req.Want}
	used, err := a.usage(ctx, t.Name, req.Object.GetUID())
	if err != nil {
		return nil, err
	}
	if err := a.checkQuota(t, used, req.Want, cur); err != nil {
		return nil, err
	}
	growth := v1alpha1.TenantCounts{
		FloatingIPs:         grow(req.Want.FloatingIPs, cur.FloatingIPs),
		PublicAddressRanges: grow(req.Want.PublicAddressRanges, cur.PublicAddressRanges),
		LoadBalancers:       grow(req.Want.LoadBalancers, cur.LoadBalancers),
		SiteVPNs:            grow(req.Want.SiteVPNs, cur.SiteVPNs),
	}
	if err := a.checkHeadroom(ctx, t, growth, commit); err != nil {
		return nil, err
	}
	if commit {
		a.mu.Lock()
		a.overlay[req.Object.GetUID()] = *granted
		a.mu.Unlock()
	}
	return granted, nil
}

// AllowUses checks only the allow lists, for an object a VM already counts
// (its child interface or floating IP). It returns nil for a platform
// namespace and for a tenant in dry run.
func (a *Admitter) AllowUses(ctx context.Context, obj client.Object, uses Uses) error {
	t, err := a.Dir.TenantFor(ctx, obj.GetNamespace())
	if err != nil || t == nil {
		return err
	}
	return a.checkAllowed(ctx, t, uses)
}

// TagFor returns the tenant to put in the tags of a resource the object makes:
// the tenant of its grant, or, for a child a real VM controls, the tenant of
// its namespace. It returns "" for the platform.
func (a *Admitter) TagFor(ctx context.Context, obj client.Object, grant *v1alpha1.TenantGrant) (string, error) {
	if grant != nil {
		return grant.Tenant, nil
	}
	child, err := CountedByParent(ctx, a.Reader, obj)
	if err != nil || !child {
		return "", err
	}
	t, err := a.Dir.TenantFor(ctx, obj.GetNamespace())
	if err != nil || t == nil {
		return "", err
	}
	return t.Name, nil
}

// CoveredByParent reports whether the object is a VM's child that the VM's own
// grant already counts. Only then is it free of quota. A VM that was refused
// holds no grant, so a child someone made by hand for it is not covered and
// must be admitted like any other object.
func (a *Admitter) CoveredByParent(ctx context.Context, obj client.Object) (bool, error) {
	vm, err := ParentVM(ctx, a.Reader, obj)
	if err != nil || vm == nil {
		return false, err
	}
	t, err := a.Dir.TenantFor(ctx, obj.GetNamespace())
	if err != nil || t == nil {
		return false, err
	}
	g := a.effective(vm.UID, vm.Status.Tenant)
	if g == nil || g.Tenant != t.Name {
		return false, nil
	}
	// The grant covers as many children of a kind as it counts. Rank the
	// object among the VM's children of that kind, by name, so a hand-made
	// extra cannot ride on the count meant for a real one.
	rank, err := a.childRank(ctx, vm, obj)
	if err != nil {
		return false, err
	}
	switch obj.(type) {
	case *v1alpha1.VirtualNetworkInterface:
		return int32(rank) <= g.Counts.VNIs, nil
	case *v1alpha1.FloatingIP:
		return int32(rank) <= g.Counts.FloatingIPs, nil
	}
	return false, nil
}

// childRank is the place of obj, counting from 1 by name, among the objects of
// its kind that the VM controls and has made names for.
func (a *Admitter) childRank(ctx context.Context, vm *v1alpha1.VPCVirtualMachine, obj client.Object) (int, error) {
	rank := 1
	before := func(other client.Object) {
		if other.GetUID() != obj.GetUID() && other.GetName() < obj.GetName() && isChildName(vm, other) && isControlledBy(other, vm) {
			rank++
		}
	}
	in := client.InNamespace(obj.GetNamespace())
	switch obj.(type) {
	case *v1alpha1.VirtualNetworkInterface:
		var l v1alpha1.VirtualNetworkInterfaceList
		if err := a.Reader.List(ctx, &l, in); err != nil {
			return 0, fmt.Errorf("list VirtualNetworkInterfaces: %w", err)
		}
		for i := range l.Items {
			before(&l.Items[i])
		}
	case *v1alpha1.FloatingIP:
		var l v1alpha1.FloatingIPList
		if err := a.Reader.List(ctx, &l, in); err != nil {
			return 0, fmt.Errorf("list FloatingIPs: %w", err)
		}
		for i := range l.Items {
			before(&l.Items[i])
		}
	}
	return rank, nil
}

func isControlledBy(obj client.Object, vm *v1alpha1.VPCVirtualMachine) bool {
	ref := metav1.GetControllerOf(obj)
	return ref != nil && ref.Kind == "VPCVirtualMachine" && ref.UID == vm.UID
}
