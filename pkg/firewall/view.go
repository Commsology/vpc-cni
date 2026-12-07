package firewall

import (
	"fmt"
	"sort"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// RuleRow is one line of the global rule list: one rule of one policy, or the
// default action of a Default policy (Rule is then empty).
type RuleRow struct {
	// Position is the 1-based place in the global running order.
	Position  int      `json:"position"`
	Category  string   `json:"category"`
	Policy    string   `json:"policy"`
	Sequence  int32    `json:"sequence"`
	Rule      string   `json:"rule"`
	AppliedTo []string `json:"appliedTo"`
	// Direction is in, out or both.
	Direction string `json:"direction"`
	// Action is allow or deny.
	Action string `json:"action"`
	// Peers read "group:web", "10.0.0.0/8" or "any".
	Peers []string `json:"peers"`
	// Services read "TCP 443" or "UDP 5000-5010". Empty means all.
	Services  []string `json:"services"`
	Disabled  bool     `json:"disabled"`
	Suspended bool     `json:"suspended"`
	// Layers are the rule's state per layer, from the policy status. They are
	// empty while the status is older than the spec.
	Layers []v1alpha1.FWLayerStatus `json:"layers,omitempty"`
	// Running is true when the rule takes part in this pass: its policy runs
	// and nothing switches the rule off. A faulty Default policy's default
	// action still runs; its rules do not.
	Running bool `json:"running"`
	// Problem is the reason the policy is invalid or in conflict; empty when fine.
	Problem string `json:"problem,omitempty"`
}

// Effective is the rules that apply to one VM, per direction, in running order.
type Effective struct {
	// Groups are the names of the groups the VM is a member of, sorted.
	Groups []string  `json:"groups"`
	In     []RuleRow `json:"in"`
	Out    []RuleRow `json:"out"`
}

// Rows lists every rule of every policy in the order they run. Faulty
// policies keep their rows, marked with a Problem: a conflicting policy
// follows the ordered ones, sorted by name.
func Rows(plan Plan, policies []v1alpha1.FirewallPolicy) []RuleRow {
	// A tenant policy that broke its limits took no slot (see NewPlanFor), so it
	// is not ordered here either: it is listed with the dropped ones.
	var orderable []v1alpha1.FirewallPolicy
	for _, p := range policies {
		if p.Spec.Tenant == "" || plan.Invalid[p.Name] == nil {
			orderable = append(orderable, p)
		}
	}
	ordered, _ := orderPoliciesForTenants(orderable)
	inOrder := map[string]bool{}
	for _, p := range ordered {
		inOrder[p.Name] = true
	}
	var dropped []v1alpha1.FirewallPolicy
	for _, p := range policies {
		if !inOrder[p.Name] {
			dropped = append(dropped, p)
		}
	}
	sort.SliceStable(dropped, func(i, j int) bool { return dropped[i].Name < dropped[j].Name })

	// The older policy of a conflict keeps running, but the list must show
	// that its slot is contested.
	contested := map[string]string{}
	for _, d := range dropped {
		for _, p := range ordered {
			// Only policies of one owner compete for a slot (the platform, or one
			// tenant), and a row must not name a policy of another owner.
			if p.Spec.Tenant == d.Spec.Tenant && p.Spec.Category == d.Spec.Category && p.Spec.Sequence == d.Spec.Sequence {
				contested[p.Name] = fmt.Sprintf("category %s sequence %d is also used by the newer policy %q, which is not enforced", p.Spec.Category, p.Spec.Sequence, d.Name)
			}
		}
	}

	// plan.Valid holds what runs: for a faulty policy only its default deny.
	inPlan := map[string]bool{}
	for _, p := range plan.Valid {
		inPlan[p.Name] = true
	}

	out := []RuleRow{}
	for _, p := range append(ordered, dropped...) {
		problem := contested[p.Name]
		if c := plan.Conflicts[p.Name]; c != "" {
			problem = c
		}
		if err := plan.Invalid[p.Name]; err != nil {
			problem = err.Error()
		}
		faulty := plan.Conflicts[p.Name] != "" || plan.Invalid[p.Name] != nil
		base := RuleRow{
			Category: p.Spec.Category, Policy: p.Name, Sequence: p.Spec.Sequence,
			AppliedTo: p.Spec.AppliedTo, Suspended: p.Spec.Suspended, Problem: problem,
		}
		for _, r := range p.Spec.Rules {
			row := base
			row.Rule, row.Direction, row.Action, row.Disabled = r.Name, r.Direction, r.Action, r.Disabled
			row.Peers, row.Services = peerLabels(r.Peers), serviceLabels(r.Services)
			row.Layers = layersOf(p, r.Name)
			row.Running = inPlan[p.Name] && !faulty && !p.Spec.Suspended && !r.Disabled
			out = append(out, row)
		}
		if p.Spec.Category == v1alpha1.FWCategoryDefault && p.Spec.DefaultAction != "" {
			row := base
			row.Direction, row.Action, row.Peers = "both", p.Spec.DefaultAction, []string{"any"}
			row.Services = []string{}
			// A faulty policy's default deny still runs while plan.Valid keeps it.
			row.Running = inPlan[p.Name] && !p.Spec.Suspended
			out = append(out, row)
		}
	}
	for i := range out {
		out[i].Position = i + 1
	}
	return out
}

// layersOf reads a rule's layers from the status, unless the status was
// written for an older spec: then it would describe rules that may have changed.
func layersOf(p v1alpha1.FirewallPolicy, rule string) []v1alpha1.FWLayerStatus {
	if p.Status.ObservedGeneration < p.Generation {
		return nil
	}
	for _, s := range p.Status.Rules {
		if s.Name == rule {
			return s.Layers
		}
	}
	return nil
}

func peerLabels(peers []v1alpha1.FWPeer) []string {
	out := make([]string, 0, len(peers))
	for _, p := range peers {
		switch {
		case p.Any:
			out = append(out, "any")
		case p.CIDR != "":
			out = append(out, p.CIDR)
		case p.Group != "":
			out = append(out, "group:"+p.Group)
		}
	}
	return out
}

func serviceLabels(svcs []v1alpha1.FWService) []string {
	out := make([]string, 0, len(svcs))
	for _, s := range svcs {
		if s.EndPort != nil && *s.EndPort != s.Port {
			out = append(out, fmt.Sprintf("%s %d-%d", s.Protocol, s.Port, *s.EndPort))
		} else {
			out = append(out, fmt.Sprintf("%s %d", s.Protocol, s.Port))
		}
	}
	return out
}

// EffectiveFor lists the rows that act on one VM, per direction, keeping
// their global positions. A rule counts when its policy is applied to a group
// the VM is in and nothing switches it off.
func EffectiveFor(plan Plan, policies []v1alpha1.FirewallPolicy, namespace, vm string) Effective {
	isVM := func(m v1alpha1.GroupMember) bool { return m.Namespace == namespace && m.VM == vm }
	e := Effective{Groups: []string{}, In: []RuleRow{}, Out: []RuleRow{}}
	for name, r := range plan.Resolved {
		for _, m := range r.Members {
			if isVM(m) {
				e.Groups = append(e.Groups, name)
				break
			}
		}
	}
	sort.Strings(e.Groups)

	// plan.Valid holds what runs: for a faulty policy only its default deny,
	// narrowed to the groups that exist.
	running := map[string]v1alpha1.FirewallPolicy{}
	for _, p := range plan.Valid {
		running[p.Name] = p
	}
	for _, r := range Rows(plan, policies) {
		p, ok := running[r.Policy]
		if !r.Running || !ok || !appliesToMember(p, plan.Resolved, isVM) {
			continue
		}
		if r.Direction == "in" || r.Direction == "both" {
			e.In = append(e.In, r)
		}
		if r.Direction == "out" || r.Direction == "both" {
			e.Out = append(e.Out, r)
		}
	}
	return e
}

// Admits says whether the firewall lets src reach a VM's port on network with
// proto (TCP or UDP) and port, as OVN enforces it: the VM port's inbound rules
// in running order, flattened as Compile does. governed is false when no
// policy applies to the port; the port is then open.
func Admits(plan Plan, namespace, vm, network, src, proto string, port int32) (ok, governed bool) {
	view := gather(plan.Valid, plan.Resolved, portKey{ns: namespace, vm: vm, net: network})
	if len(view.ids) == 0 && view.defaultAllow {
		return true, false
	}
	allows, restricted := Flatten(view.in, view.defaultAllow)
	if !restricted {
		return true, true
	}
	return allowListHas(allows, src, proto, port), true
}

// allowListHas reports whether a flattened allow list admits a packet with
// this peer address, protocol and port.
func allowListHas(allows []Allow, peer, proto string, port int32) bool {
	addr, err := ParseCIDR(peer + "/32")
	if err != nil {
		return false
	}
	for _, a := range allows {
		inPeers := false
		for _, c := range a.Peers {
			if set, err := ParseCIDR(c); err == nil && !set.Intersect(addr).Empty() {
				inPeers = true
				break
			}
		}
		if !inPeers {
			continue
		}
		if len(a.Ports) == 0 {
			return true
		}
		for _, p := range a.Ports {
			end := p.EndPort
			if end == 0 {
				end = p.Port
			}
			if strings.EqualFold(p.Proto, proto) && port >= p.Port && port <= end {
				return true
			}
		}
	}
	return false
}
