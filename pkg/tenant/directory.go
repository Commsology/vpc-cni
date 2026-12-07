// Package tenant decides which tenant a namespace belongs to, what an object
// needs from its tenant, and whether the tenant may have it.
package tenant

import (
	"context"
	"fmt"
	"net/netip"
	"sort"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Ownership maps each item a Tenant lists to the tenant that owns it. A shared
// network has no single owner and is not in Network.
type Ownership struct {
	Namespace          map[string]string
	Network            map[string]string
	SecurityGroup      map[string]string
	FloatingIP         map[string]string
	PublicAddressRange map[string]string

	space map[string][]netip.Prefix
	vlan  map[string]*v1alpha1.VLANRange
}

// AddressSpaceOf returns the address space of a tenant that no older tenant
// overlaps.
func (o Ownership) AddressSpaceOf(tenant string) []netip.Prefix { return o.space[tenant] }

// VLANRangeOf returns the VLAN range of a tenant, or nil if it has none or an
// older tenant overlaps it.
func (o Ownership) VLANRangeOf(tenant string) *v1alpha1.VLANRange { return o.vlan[tenant] }

// Owners works out who owns what. Two tenants may not list the same namespace,
// network, security group, floating IP or range. The older tenant (creation
// time, then name) keeps the item. The newer one gets a message in conflicts,
// keyed by its name. Shared networks never conflict.
func Owners(tenants []v1alpha1.Tenant) (Ownership, map[string][]string) {
	sorted := append([]v1alpha1.Tenant(nil), tenants...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})

	owner := Ownership{
		Namespace:          map[string]string{},
		Network:            map[string]string{},
		SecurityGroup:      map[string]string{},
		FloatingIP:         map[string]string{},
		PublicAddressRange: map[string]string{},
		space:              map[string][]netip.Prefix{},
		vlan:               map[string]*v1alpha1.VLANRange{},
	}
	conflicts := map[string][]string{}
	claim := func(tenant, what string, owned map[string]string, items []string) {
		for _, item := range items {
			if first, taken := owned[item]; taken {
				if first != tenant {
					conflicts[tenant] = append(conflicts[tenant], fmt.Sprintf("%s %q is already in tenant %q", what, item, first))
				}
				continue
			}
			owned[item] = tenant
		}
	}
	for _, t := range sorted {
		claim(t.Name, "namespace", owner.Namespace, t.Spec.Namespaces)
		claim(t.Name, "network", owner.Network, t.Spec.Allow.Networks)
		claim(t.Name, "security group", owner.SecurityGroup, t.Spec.Allow.SecurityGroupIDs)
		claim(t.Name, "floating IP", owner.FloatingIP, t.Spec.Allow.FloatingIPIDs)
		claim(t.Name, "public address range", owner.PublicAddressRange, t.Spec.Allow.PublicAddressRangeIDs)
		claimSpace(t, &owner, conflicts)
	}
	return owner, conflicts
}

// Directory finds the tenant of a namespace.
type Directory struct {
	Reader client.Reader
}

// TenantFor returns the tenant that enforces rules on the namespace. It
// returns nil, nil for a platform namespace, for a namespace the tenant lost to
// an older one in a conflict, and for a tenant in dry run, which enforces
// nothing.
func (d *Directory) TenantFor(ctx context.Context, namespace string) (*v1alpha1.Tenant, error) {
	t, err := d.Governing(ctx, namespace)
	if err != nil || t == nil || t.Spec.DryRun {
		return nil, err
	}
	return t, nil
}

// Governing is TenantFor without the dry-run exception: it also returns a
// tenant in dry run, so its would-be refusals can be reported.
func (d *Directory) Governing(ctx context.Context, namespace string) (*v1alpha1.Tenant, error) {
	var list v1alpha1.TenantList
	if err := d.Reader.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	owner, _ := Owners(list.Items)
	name, ok := owner.Namespace[namespace]
	if !ok {
		return nil, nil
	}
	for i := range list.Items {
		if list.Items[i].Name == name {
			return list.Items[i].DeepCopy(), nil
		}
	}
	return nil, nil
}

// claimSpace gives a tenant the parts of its address space and its VLAN range
// that no older tenant overlaps, and reports the rest as conflicts.
func claimSpace(t v1alpha1.Tenant, owner *Ownership, conflicts map[string][]string) {
	for _, c := range t.Spec.Allow.AddressSpace {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			conflicts[t.Name] = append(conflicts[t.Name], fmt.Sprintf("address space %q is not a CIDR", c))
			continue
		}
		p = p.Masked()
		taken := ""
		for other, ps := range owner.space {
			if other == t.Name {
				continue
			}
			for _, q := range ps {
				if p.Overlaps(q) {
					taken = other
				}
			}
		}
		if taken != "" {
			conflicts[t.Name] = append(conflicts[t.Name], fmt.Sprintf("address space %q overlaps tenant %q", c, taken))
			continue
		}
		owner.space[t.Name] = append(owner.space[t.Name], p)
	}
	if r := t.Spec.Allow.VLANRange; r != nil {
		for other, o := range owner.vlan {
			if other != t.Name && r.Min <= o.Max && o.Min <= r.Max {
				conflicts[t.Name] = append(conflicts[t.Name], fmt.Sprintf("VLAN range %d-%d overlaps tenant %q", r.Min, r.Max, other))
				return
			}
		}
		owner.vlan[t.Name] = r.DeepCopy()
	}
}
