package firewall

import (
	"fmt"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// PreviewLayer is one place a rule will be enforced.
type PreviewLayer struct {
	// Layer is FWLayerOVN or FWLayerVPCSG.
	Layer   string `json:"layer"`
	Network string `json:"network"`
	// Why says what happens on that network, for example
	// "Group web is expanded to 4 addresses". The network is in Network.
	Why string `json:"why"`
}

// PreviewRule is where one rule of the candidate policy will be enforced.
type PreviewRule struct {
	Rule   string         `json:"rule"`
	Layers []PreviewLayer `json:"layers"`
	// Waiting are the "namespace/vm" members the rule involves that have no
	// address yet. They are left out of the rule until they get one.
	Waiting []string `json:"waiting"`
}

// Preview is what saving a policy would do, worked out without writing anything.
type Preview struct {
	// Error is the error the operator would give; empty when the policy is valid.
	Error string        `json:"error,omitempty"`
	Rules []PreviewRule `json:"rules"`
	// Displaced names the policies that are enforced today and would be in
	// conflict after saving, because the candidate takes their category and
	// sequence. Saving is still allowed.
	Displaced []string `json:"displaced"`
	// Objects count the MultiNetworkPolicies and NetworkPolicies that saving would add, change and
	// remove, compared with the current set. The counts mean objects that
	// replace or add: a split or merge is counted against the new objects, so
	// a UI must not present them as an exact MultiNetworkPolicy tally.
	Objects struct {
		Added   int `json:"added"`
		Changed int `json:"changed"`
		Removed int `json:"removed"`
	} `json:"objects"`
}

func hasPolicy(policies []v1alpha1.FirewallPolicy, name string) bool {
	for _, p := range policies {
		if p.Name == name {
			return true
		}
	}
	return false
}

// PreviewPolicy shows what the candidate would do if saved. The candidate
// replaces the policy of the same name, or is added to the set.
func PreviewPolicy(clusterID string, groups []v1alpha1.WorkloadGroup, policies []v1alpha1.FirewallPolicy, vms []Workload, candidate v1alpha1.FirewallPolicy, kinds NetworkKinds) Preview {
	after := []v1alpha1.FirewallPolicy{candidate}
	for _, p := range policies {
		if p.Name != candidate.Name {
			after = append(after, p)
		}
	}
	// A policy being edited keeps its age, so its place in a tie does not move.
	// A new one is younger than every existing policy, as it will be once
	// saved, so in a tie the existing policy keeps its place.
	if after[0].CreationTimestamp.IsZero() {
		var newest metav1.Time
		for _, p := range policies {
			if p.Name == candidate.Name {
				newest = p.CreationTimestamp
				break
			}
			if newest.Before(&p.CreationTimestamp) {
				newest = p.CreationTimestamp
			}
		}
		if !hasPolicy(policies, candidate.Name) {
			newest = metav1.NewTime(newest.Add(time.Second))
		}
		after[0].CreationTimestamp = newest
	}

	plan := NewPlan(groups, after, vms)
	out := Preview{Rules: []PreviewRule{}, Displaced: []string{}}
	if reason := plan.Conflicts[candidate.Name]; reason != "" {
		out.Error = reason
	} else if err := plan.Invalid[candidate.Name]; err != nil {
		out.Error = err.Error()
	}

	if out.Error == "" {
		perimeters := CompilePerimeter(clusterID, plan.Valid, plan.Resolved, vms, kinds)
		for _, r := range candidate.Spec.Rules {
			out.Rules = append(out.Rules, previewRule(candidate, r, plan.Resolved, perimeters))
		}
	}

	beforePlan := NewPlan(groups, policies, vms)
	for name := range plan.Conflicts {
		if name != candidate.Name && beforePlan.Conflicts[name] == "" && hasPolicy(policies, name) {
			out.Displaced = append(out.Displaced, name)
		}
	}
	sort.Strings(out.Displaced)
	out.Objects.Added, out.Objects.Changed, out.Objects.Removed = countObjects(
		Compile(beforePlan.Valid, beforePlan.Resolved, vms),
		Compile(plan.Valid, plan.Resolved, vms),
	)
	return out
}

func previewRule(p v1alpha1.FirewallPolicy, r v1alpha1.FWRule, resolved map[string]Resolved, perimeters []Perimeter) PreviewRule {
	row := PreviewRule{Rule: r.Name, Layers: []PreviewLayer{}, Waiting: []string{}}

	waiting := map[string]bool{}
	// networks are the ports the rule lands on, by network name and
	// primary-ness. A primary port whose network is not known yet is left out.
	type netKey struct {
		net     string
		primary bool
	}
	networks := map[netKey]bool{}
	for _, g := range p.Spec.AppliedTo {
		for _, m := range resolved[g].Members {
			if m.Network != "" {
				networks[netKey{m.Network, m.Primary}] = true
			}
			if m.Pending {
				waiting[m.Namespace+"/"+m.VM] = true
			}
		}
	}
	for _, peer := range r.Peers {
		for _, m := range resolved[peer.Group].Members {
			if m.Pending {
				waiting[m.Namespace+"/"+m.VM] = true
			}
		}
	}
	for w := range waiting {
		row.Waiting = append(row.Waiting, w)
	}
	sort.Strings(row.Waiting)

	if p.Spec.Suspended || r.Disabled {
		return row
	}

	nets := make([]netKey, 0, len(networks))
	for n := range networks {
		nets = append(nets, n)
	}
	sort.Slice(nets, func(i, j int) bool {
		if nets[i].net != nets[j].net {
			return nets[i].net < nets[j].net
		}
		return !nets[i].primary && nets[j].primary
	})
	for _, n := range nets {
		row.Layers = append(row.Layers, PreviewLayer{
			Layer: v1alpha1.FWLayerOVN, Network: n.net, Why: ovnWhy(n.net, n.primary, r, resolved),
		})
	}
	id := p.Name + "/" + r.Name
	for _, per := range perimeters {
		for _, asked := range per.RuleIDs {
			if asked != id {
				continue
			}
			why := fmt.Sprintf("Security group %s allows %d inbound rules on network %s", per.Name, len(per.Rules), per.Network)
			if per.NoVPC || per.UnknownKind {
				why = per.Reason
			}
			if per.Open {
				why = fmt.Sprintf("Security group %s on network %s allows all inbound traffic: %s", per.Name, per.Network, per.Reason)
			}
			row.Layers = append(row.Layers, PreviewLayer{Layer: v1alpha1.FWLayerVPCSG, Network: per.Network, Why: why})
		}
	}
	return row
}

// ovnWhy explains the OVN layer of a rule on one network. The addresses of a
// group are what its members have on that network, plus its fixed CIDRs. On a
// primary network the rule is a NetworkPolicy, and the text says so first.
func ovnWhy(network string, primary bool, r v1alpha1.FWRule, resolved map[string]Resolved) string {
	var parts []string
	for _, peer := range r.Peers {
		if peer.Group == "" {
			continue
		}
		n := len(resolved[peer.Group].CIDRs)
		for _, m := range resolved[peer.Group].Members {
			if m.Network == network && m.Primary == primary && m.IP != "" {
				n++
			}
		}
		noun := "addresses"
		if n == 1 {
			noun = "address"
		}
		parts = append(parts, fmt.Sprintf("group %s is expanded to %d %s", peer.Group, n, noun))
	}
	if primary {
		lead := "NetworkPolicy on primary network " + network
		if network == PodNetwork {
			lead = "NetworkPolicy on the pod network"
		}
		parts = append([]string{lead}, parts...)
	} else if len(parts) == 0 {
		return "The rule is enforced on the port of each VM it applies to"
	}
	why := strings.Join(parts, "; ")
	return strings.ToUpper(why[:1]) + why[1:]
}

// countObjects compares two sets of objects. An object with the same name is
// unchanged. A new name that covers a VM port an old object covered is the
// same object rewritten, so it counts as changed; the name is a hash of the
// content and moves whenever the rules do.
func countObjects(before, after []Desired) (added, changed, removed int) {
	id := func(d Desired) string { return d.Object.GetNamespace() + "/" + d.Object.GetName() }
	port := func(d Desired, t Target) string {
		return d.Object.GetNamespace() + "/" + t.VMName + "/" + t.Network
	}
	beforeByName := map[string]bool{}
	for _, d := range before {
		beforeByName[id(d)] = true
	}
	afterByName := map[string]bool{}
	for _, d := range after {
		afterByName[id(d)] = true
	}

	oldPorts := map[string]bool{}
	for _, d := range before {
		if afterByName[id(d)] {
			continue
		}
		for _, t := range d.Targets {
			oldPorts[port(d, t)] = true
		}
	}
	newPorts := map[string]bool{}
	for _, d := range after {
		if !beforeByName[id(d)] {
			for _, t := range d.Targets {
				newPorts[port(d, t)] = true
			}
		}
	}

	for _, d := range after {
		if beforeByName[id(d)] {
			continue
		}
		replaces := false
		for _, t := range d.Targets {
			if oldPorts[port(d, t)] {
				replaces = true
			}
		}
		if replaces {
			changed++
		} else {
			added++
		}
	}
	for _, d := range before {
		if afterByName[id(d)] {
			continue
		}
		taken := false
		for _, t := range d.Targets {
			if newPorts[port(d, t)] {
				taken = true
			}
		}
		if !taken {
			removed++
		}
	}
	return added, changed, removed
}

// PreviewGroup lists the members a group would have right now.
func PreviewGroup(group v1alpha1.WorkloadGroup, vms []Workload) []v1alpha1.GroupMember {
	members := ResolveGroups([]v1alpha1.WorkloadGroup{group}, vms)[group.Name].Members
	if members == nil {
		return []v1alpha1.GroupMember{}
	}
	return members
}
