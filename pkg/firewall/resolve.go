package firewall

import (
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Resolved is what a WorkloadGroup stands for right now: VMs on networks, and
// fixed addresses. Invalid is set when the group cannot be used, for example
// when one of its addresses is not an IPv4 CIDR. A policy that names an
// invalid group is refused, so a bad address can never make a deny rule do nothing.
type Resolved struct {
	Members []v1alpha1.GroupMember
	CIDRs   []string
	Invalid error
}

// ResolveGroups finds the members of every group. A workload is a
// member, once per network, when it passes the group's namespace and network
// limits and its labels match the selector. A group with no selector has no
// VM members. A member with no address yet is Pending and has no IP.
func ResolveGroups(groups []v1alpha1.WorkloadGroup, vms []Workload) map[string]Resolved {
	out := make(map[string]Resolved, len(groups))
	for _, g := range groups {
		r := Resolved{CIDRs: append([]string(nil), g.Spec.CIDRs...)}
		for _, c := range g.Spec.CIDRs {
			if _, err := ParseCIDR(c); err != nil {
				r.Invalid = err
				break
			}
		}
		if g.Spec.Selector != nil {
			sel, err := metav1.LabelSelectorAsSelector(g.Spec.Selector)
			if err != nil {
				r.Invalid = fmt.Errorf("the selector cannot be used: %w", err)
			} else {
				for _, vm := range vms {
					if len(g.Spec.Namespaces) > 0 && !contains1(g.Spec.Namespaces, vm.Namespace) {
						continue
					}
					if !sel.Matches(labels.Set(vm.Labels)) {
						continue
					}
					r.Members = append(r.Members, membersOf(vm, g.Spec.Networks)...)
				}
			}
		}
		sort.Slice(r.Members, func(i, j int) bool {
			a, b := r.Members[i], r.Members[j]
			if a.Namespace != b.Namespace {
				return a.Namespace < b.Namespace
			}
			if a.VM != b.VM {
				return a.VM < b.VM
			}
			return a.Network < b.Network
		})
		out[g.Name] = r
	}
	return out
}

func contains1(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// inNetworks is true when a group's network limit names the port's network.
// A primary UDN port, "<namespace>/<name>", also matches the bare name. That
// applies to the limit only; peers still match on the full name. A primary
// port whose network is not known matches every limit, so it stays in the
// group and gets the deny-all Compile writes for it (fail closed).
func inNetworks(networks []string, p Port) bool {
	if p.Primary && p.Network == "" {
		return true
	}
	if contains1(networks, p.Network) {
		return true
	}
	if p.Primary {
		if _, name, ok := strings.Cut(p.Network, "/"); ok {
			return contains1(networks, name)
		}
	}
	return false
}

// membersOf returns one member per network of the workload that passes the network limit.
func membersOf(vm Workload, networks []string) []v1alpha1.GroupMember {
	var out []v1alpha1.GroupMember
	for _, p := range vm.Ports {
		if len(networks) > 0 && !inNetworks(networks, p) {
			continue
		}
		out = append(out, v1alpha1.GroupMember{
			VM: vm.Name, Namespace: vm.Namespace, Network: p.Network, Primary: p.Primary, IP: p.IP, Pending: p.IP == "",
		})
	}
	return out
}

var categoryRank = map[string]int{
	v1alpha1.FWCategoryEmergency:      0,
	v1alpha1.FWCategoryInfrastructure: 1,
	v1alpha1.FWCategoryEnvironment:    2,
	v1alpha1.FWCategoryApplication:    3,
	v1alpha1.FWCategoryDefault:        4,
}

// OrderPolicies sorts policies into the order they run: category, then
// sequence, then age, then name. Two policies with the same category and
// sequence cannot both run in a defined order, so the older keeps its place
// and the newer is dropped and named in conflicts.
func OrderPolicies(ps []v1alpha1.FirewallPolicy) ([]v1alpha1.FirewallPolicy, map[string]string) {
	sorted := append([]v1alpha1.FirewallPolicy(nil), ps...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if ra, rb := categoryRank[a.Spec.Category], categoryRank[b.Spec.Category]; ra != rb {
			return ra < rb
		}
		if a.Spec.Sequence != b.Spec.Sequence {
			return a.Spec.Sequence < b.Spec.Sequence
		}
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})

	conflicts := map[string]string{}
	var out []v1alpha1.FirewallPolicy
	for _, p := range sorted {
		if n := len(out); n > 0 && out[n-1].Spec.Category == p.Spec.Category && out[n-1].Spec.Sequence == p.Spec.Sequence {
			conflicts[p.Name] = fmt.Sprintf("category %s sequence %d is already used by the older policy %q", p.Spec.Category, p.Spec.Sequence, out[n-1].Name)
			continue
		}
		out = append(out, p)
	}
	return out, conflicts
}

// orderPoliciesForTenants is OrderPolicies where policies of different tenants
// do not compete for a slot: a tenant's policies only ever run on that tenant's
// own groups, so they never overlap another tenant's. Two policies conflict when
// they share a category and sequence and belong to the same owner (the platform
// or one tenant). A platform policy sorts before a tenant policy at the same
// slot, so the platform wins a tie whatever the ages.
func orderPoliciesForTenants(ps []v1alpha1.FirewallPolicy) ([]v1alpha1.FirewallPolicy, map[string]string) {
	sorted := append([]v1alpha1.FirewallPolicy(nil), ps...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if ra, rb := categoryRank[a.Spec.Category], categoryRank[b.Spec.Category]; ra != rb {
			return ra < rb
		}
		if a.Spec.Sequence != b.Spec.Sequence {
			return a.Spec.Sequence < b.Spec.Sequence
		}
		if (a.Spec.Tenant == "") != (b.Spec.Tenant == "") {
			return a.Spec.Tenant == ""
		}
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})

	type slot struct {
		category string
		sequence int32
	}
	taken := map[slot][]v1alpha1.FirewallPolicy{}
	conflicts := map[string]string{}
	var out []v1alpha1.FirewallPolicy
	for _, p := range sorted {
		k := slot{p.Spec.Category, p.Spec.Sequence}
		var holder *v1alpha1.FirewallPolicy
		for i := range taken[k] {
			q := &taken[k][i]
			// The same owner, or a platform policy already holds the slot.
			if q.Spec.Tenant == p.Spec.Tenant || (q.Spec.Tenant == "" && p.Spec.Tenant != "") {
				holder = q
				break
			}
		}
		if holder != nil {
			who := "the older policy"
			if holder.Spec.Tenant == "" && p.Spec.Tenant != "" {
				who = "the platform policy"
			}
			conflicts[p.Name] = fmt.Sprintf("category %s sequence %d is already used by %s %q", p.Spec.Category, p.Spec.Sequence, who, holder.Name)
			continue
		}
		taken[k] = append(taken[k], p)
		out = append(out, p)
	}
	return out, conflicts
}

// ValidatePolicy checks what the CRD schema cannot: that every group a policy
// names exists, that each peer says one thing, that addresses are IPv4, and
// that rule names are unique.
func ValidatePolicy(p v1alpha1.FirewallPolicy, groups map[string]Resolved) error {
	if len(p.Spec.AppliedTo) == 0 {
		return fmt.Errorf("appliedTo is empty: a policy must name the groups it protects")
	}
	for _, g := range p.Spec.AppliedTo {
		r, ok := groups[g]
		if !ok {
			return fmt.Errorf("appliedTo names the group %q, which does not exist", g)
		}
		if r.Invalid != nil {
			return fmt.Errorf("appliedTo names the group %q, which is invalid: %w", g, r.Invalid)
		}
	}
	seen := map[string]bool{}
	for _, r := range p.Spec.Rules {
		if seen[r.Name] {
			return fmt.Errorf("rule name %q is used twice", r.Name)
		}
		seen[r.Name] = true
		for _, svc := range r.Services {
			if svc.EndPort != nil && *svc.EndPort < svc.Port {
				return fmt.Errorf("rule %q: endPort %d is below port %d, so the range matches nothing", r.Name, *svc.EndPort, svc.Port)
			}
		}
		for _, peer := range r.Peers {
			set := 0
			if peer.Group != "" {
				set++
			}
			if peer.CIDR != "" {
				set++
			}
			if peer.Any {
				set++
			}
			if set != 1 {
				return fmt.Errorf("rule %q: a peer must set exactly one of group, cidr and any", r.Name)
			}
			if peer.Group != "" {
				g, ok := groups[peer.Group]
				if !ok {
					return fmt.Errorf("rule %q names the group %q, which does not exist", r.Name, peer.Group)
				}
				if g.Invalid != nil {
					return fmt.Errorf("rule %q names the group %q, which is invalid: %w", r.Name, peer.Group, g.Invalid)
				}
			}
			if peer.CIDR != "" {
				if _, err := ParseCIDR(peer.CIDR); err != nil {
					return fmt.Errorf("rule %q: %w", r.Name, err)
				}
			}
		}
	}
	return nil
}
