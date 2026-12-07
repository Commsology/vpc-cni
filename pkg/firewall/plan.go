package firewall

import (
	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// Plan is what the policies say, before anything is written: the groups
// resolved against the VMs, and the policies that take part in this pass.
type Plan struct {
	Resolved map[string]Resolved
	// Valid are the policies in running order whose rules apply, plus the
	// default deny of each faulty Default policy.
	Valid []v1alpha1.FirewallPolicy
	// Conflicts and Invalid name the faulty policies and why.
	Conflicts map[string]string
	Invalid   map[string]error
	// Hold is set while a faulty policy that is not suspended exists. Its
	// rules are missing only because of the fault, so VPC groups are not
	// retired and not opened meanwhile.
	Hold bool
}

// NewPlan resolves the groups and orders and validates the policies.
func NewPlan(groups []v1alpha1.WorkloadGroup, policies []v1alpha1.FirewallPolicy, vms []Workload) Plan {
	return NewPlanFor(groups, policies, vms, TenantRules{})
}

// NewPlanFor is NewPlan with the tenant limits applied: a group or policy that
// breaks them is invalid, and so is every policy that names such a group.
func NewPlanFor(groups []v1alpha1.WorkloadGroup, policies []v1alpha1.FirewallPolicy, vms []Workload, tr TenantRules) Plan {
	p := Plan{Resolved: ResolveGroups(groups, vms), Invalid: map[string]error{}}
	for name, err := range tr.Groups {
		if r, ok := p.Resolved[name]; ok && r.Invalid == nil {
			r.Invalid = err
			p.Resolved[name] = r
		}
	}
	// A tenant policy that breaks its limits is dropped before the order is
	// worked out, so it can never take the slot of another policy.
	var candidates []v1alpha1.FirewallPolicy
	for _, pol := range policies {
		if err := tr.Policies[pol.Name]; err != nil {
			p.Invalid[pol.Name] = err
			continue
		}
		candidates = append(candidates, pol)
	}
	var ordered []v1alpha1.FirewallPolicy
	ordered, p.Conflicts = orderPoliciesForTenants(candidates)
	for _, pol := range ordered {
		if err := ValidatePolicy(pol, p.Resolved); err != nil {
			p.Invalid[pol.Name] = err
			continue
		}
		p.Valid = append(p.Valid, pol)
	}
	// A platform policy that is invalid or in conflict gives none of its rules,
	// but its default deny still applies to the groups it names that do exist.
	// Otherwise a typo in one rule would open every VM the policy was closing.
	// A tenant policy that broke its limits gets no such deny: it may not be
	// enforced in any form.
	// Hold is set by a faulty platform policy only. A tenant's mistake must not
	// freeze the VPC groups of everyone else.
	for _, pol := range policies {
		if _, brokeLimits := tr.Policies[pol.Name]; brokeLimits {
			continue
		}
		_, dropped := p.Conflicts[pol.Name]
		if p.Invalid[pol.Name] != nil || dropped {
			if closed, ok := denyOnly(pol, p.Resolved); ok {
				p.Valid = append(p.Valid, closed)
			}
			if !pol.Spec.Suspended && pol.Spec.Tenant == "" {
				p.Hold = true
			}
		}
	}
	return p
}

// denyOnly is the part of a Default policy that is always safe to keep: its
// default deny, for the groups it names that exist and are valid. It has no rules.
func denyOnly(p v1alpha1.FirewallPolicy, resolved map[string]Resolved) (v1alpha1.FirewallPolicy, bool) {
	if p.Spec.Category != v1alpha1.FWCategoryDefault || p.Spec.DefaultAction != "deny" || p.Spec.Suspended {
		return p, false
	}
	var applied []string
	for _, g := range p.Spec.AppliedTo {
		if r, ok := resolved[g]; ok && r.Invalid == nil {
			applied = append(applied, g)
		}
	}
	if len(applied) == 0 {
		return p, false
	}
	p = *p.DeepCopy()
	p.Spec.AppliedTo, p.Spec.Rules = applied, nil
	return p, true
}

// VPCRule is the security group rule for one perimeter rule.
func VPCRule(p PerimeterRule) vpc.SecurityGroupRule {
	rule := vpc.SecurityGroupRule{Direction: "inbound", Protocol: p.Protocol, Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: p.CIDR}}
	if p.Protocol == "tcp" || p.Protocol == "udp" {
		lo, hi := int64(p.PortMin), int64(p.PortMax)
		rule.PortMin, rule.PortMax = &lo, &hi
	}
	return rule
}

// Covers is true when the group's rules hold every wanted inbound rule.
func Covers(have []vpc.SecurityGroupRule, want []PerimeterRule) bool {
	keys := map[string]bool{}
	for _, h := range have {
		if h.Direction == "inbound" {
			keys[vpc.SecurityGroupRuleKey(h)] = true
		}
	}
	for _, w := range want {
		if !keys[vpc.SecurityGroupRuleKey(VPCRule(w))] {
			return false
		}
	}
	return true
}
