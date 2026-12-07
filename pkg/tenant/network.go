package tenant

import (
	"fmt"
	"net/netip"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// NetworkLabel marks a cluster-wide network (CUDN) made for a tenant. Its value
// is the tenant name. Only a platform admin and the BFF write it.
const NetworkLabel = "vpc.rovs.ibm.com/tenant"

// NetworkRequest is a network a tenant makes: a cluster-wide network (CUDN)
// that targets only the tenant's namespaces.
type NetworkRequest struct {
	Tenant string
	// Name is the network's name, for messages.
	Name string
	// CIDR is the subnet of the network, "" for none.
	CIDR string
	// VLAN is the VLAN ID, 0 for none.
	VLAN int32
	// Namespaces are the namespaces the network targets.
	Namespaces []string
	// Older is how many networks of this tenant are older than this one. They
	// keep their place when the quota is short.
	Older int32
}

// CheckNetwork says whether a tenant may have the network: its subnet sits
// inside the tenant's address space and its VLAN inside the tenant's VLAN range
// (only the parts no older tenant overlaps count), it targets only namespaces
// the tenant owns, and the tenant's network quota has room.
func CheckNetwork(tenants []v1alpha1.Tenant, owner Ownership, req NetworkRequest) error {
	var t *v1alpha1.Tenant
	for i := range tenants {
		if tenants[i].Name == req.Tenant {
			t = &tenants[i]
		}
	}
	if t == nil {
		return fmt.Errorf("tenant %q does not exist", req.Tenant)
	}
	if req.CIDR != "" || len(owner.AddressSpaceOf(t.Name)) > 0 || req.VLAN != 0 {
		p, err := netip.ParsePrefix(req.CIDR)
		if err != nil {
			return fmt.Errorf("network %s: %q is not a CIDR", req.Name, req.CIDR)
		}
		inside := false
		for _, s := range owner.AddressSpaceOf(t.Name) {
			if s.Bits() <= p.Bits() && s.Contains(p.Addr()) {
				inside = true
			}
		}
		if !inside {
			return fmt.Errorf("network %s: %s is outside the address space of tenant %q", req.Name, req.CIDR, t.Name)
		}
	}
	if req.VLAN != 0 {
		r := owner.VLANRangeOf(t.Name)
		if r == nil || req.VLAN < r.Min || req.VLAN > r.Max {
			return fmt.Errorf("network %s: VLAN %d is outside the VLAN range of tenant %q", req.Name, req.VLAN, t.Name)
		}
	}
	if len(req.Namespaces) == 0 {
		return fmt.Errorf("network %s: a tenant network must name the namespaces it targets", req.Name)
	}
	for _, ns := range req.Namespaces {
		if owner.Namespace[ns] != t.Name {
			return fmt.Errorf("network %s: namespace %q is not in tenant %q", req.Name, ns, t.Name)
		}
	}
	if q := t.Spec.Quota.Networks; q != nil && req.Older >= *q {
		return fmt.Errorf("QuotaExceeded: networks %d/%d", req.Older, *q)
	}
	return nil
}
