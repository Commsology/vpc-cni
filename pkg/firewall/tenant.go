package firewall

import (
	"fmt"
	"slices"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

// TenantRules holds the groups and policies that break a tenant's limits, and
// why. A name that is not in the maps is fine.
type TenantRules struct {
	Groups   map[string]error
	Policies map[string]error
}

// CheckTenants applies the tenant limits on firewall objects. A group or
// policy with no spec.tenant is the platform's and is never checked.
//
// A tenant group must name its namespaces, and each must belong to the tenant
// (a namespace the tenant lost in a conflict does not). A tenant policy uses
// the Application category only, so platform rules always run first; it
// protects and names only groups of the same tenant; and it asks for the VPC
// layer (PerimeterToo) only for groups that name their networks, each one a
// network exclusive to the tenant (see exclusiveTo), because the security group
// of any other network can also cover other tenants.
func CheckTenants(groups []v1alpha1.WorkloadGroup, policies []v1alpha1.FirewallPolicy, tenants []v1alpha1.Tenant) TenantRules {
	out := TenantRules{Groups: map[string]error{}, Policies: map[string]error{}}
	owner, _ := tenant.Owners(tenants)
	byName := map[string]*v1alpha1.Tenant{}
	for i := range tenants {
		byName[tenants[i].Name] = &tenants[i]
	}
	groupTenant := map[string]string{}
	groupSpec := map[string]v1alpha1.WorkloadGroupSpec{}
	for _, g := range groups {
		groupTenant[g.Name] = g.Spec.Tenant
		groupSpec[g.Name] = g.Spec
	}

	for _, g := range groups {
		if g.Spec.Tenant == "" {
			continue
		}
		if byName[g.Spec.Tenant] == nil {
			out.Groups[g.Name] = fmt.Errorf("tenant %q does not exist", g.Spec.Tenant)
			continue
		}
		if len(g.Spec.Namespaces) == 0 {
			out.Groups[g.Name] = fmt.Errorf("a tenant group must list its namespaces: an empty list would select every namespace")
			continue
		}
		for _, ns := range g.Spec.Namespaces {
			if owner.Namespace[ns] != g.Spec.Tenant {
				out.Groups[g.Name] = fmt.Errorf("namespace %q is not in tenant %q", ns, g.Spec.Tenant)
				break
			}
		}
	}

	for _, p := range policies {
		if p.Spec.Tenant == "" {
			continue
		}
		t := byName[p.Spec.Tenant]
		if t == nil {
			out.Policies[p.Name] = fmt.Errorf("tenant %q does not exist", p.Spec.Tenant)
			continue
		}
		if p.Spec.Category != v1alpha1.FWCategoryApplication {
			out.Policies[p.Name] = fmt.Errorf("a tenant policy may use the Application category only, not %s", p.Spec.Category)
			continue
		}
		if err := checkTenantPolicy(p, t, owner, tenants, groupTenant, groupSpec); err != nil {
			out.Policies[p.Name] = err
		}
	}
	return out
}

func checkTenantPolicy(p v1alpha1.FirewallPolicy, t *v1alpha1.Tenant, owner tenant.Ownership, tenants []v1alpha1.Tenant, groupTenant map[string]string, groupSpec map[string]v1alpha1.WorkloadGroupSpec) error {
	own := func(g string) bool { return groupTenant[g] == t.Name }
	for _, g := range p.Spec.AppliedTo {
		if _, exists := groupTenant[g]; exists && !own(g) {
			return fmt.Errorf("appliedTo names the group %q, which is not tenant %q's", g, t.Name)
		}
	}
	for _, r := range p.Spec.Rules {
		for _, peer := range r.Peers {
			if _, exists := groupTenant[peer.Group]; peer.Group != "" && exists && !own(peer.Group) {
				return fmt.Errorf("rule %q names the group %q, which is not tenant %q's", r.Name, peer.Group, t.Name)
			}
		}
		if r.Enforce != v1alpha1.FWEnforcePerimeter {
			continue
		}
		for _, g := range p.Spec.AppliedTo {
			spec, exists := groupSpec[g]
			if !exists {
				continue
			}
			if len(spec.Networks) == 0 {
				return fmt.Errorf("rule %q asks for PerimeterToo, which a tenant policy may use only for groups that name their networks (group %q names none)", r.Name, g)
			}
			for _, n := range spec.Networks {
				if !exclusiveTo(t.Name, n, owner, tenants) {
					return fmt.Errorf("rule %q asks for PerimeterToo on the network %q, which is not exclusively tenant %q's: its security group could also cover other tenants", r.Name, n, t.Name)
				}
			}
		}
	}
	return nil
}

// exclusiveTo reports whether a network named in a group is the tenant's alone:
// a network only this tenant lists in allow.networks (and no tenant also
// shares), or a primary user-defined network "<namespace>/<name>" in a
// namespace the tenant owns. The pod network ("default"), every shared network
// and every name no tenant claims are refused: it is an allow-list, so a case
// nobody thought of is refused.
func exclusiveTo(tenantName, network string, owner tenant.Ownership, tenants []v1alpha1.Tenant) bool {
	for _, t := range tenants {
		if slices.Contains(t.Spec.Allow.SharedNetworks, network) {
			return false
		}
	}
	if owner.Network[network] == tenantName {
		return true
	}
	if ns, _, ok := strings.Cut(network, "/"); ok && ns != "" {
		return owner.Namespace[ns] == tenantName
	}
	return false
}
