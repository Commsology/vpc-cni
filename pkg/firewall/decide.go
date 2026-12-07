package firewall

import (
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Decide says what the firewall policies do with one packet on a VM port, and
// which rule decided it. dir is "in" (peer is the source) or "out" (peer is
// the destination). It walks the rules in running order, as written; OVN
// enforces their flattened form, which gives the same answer. ruleID is the
// "policy/rule" that matched, "default deny" when none did and the default
// denies, or "" when the port is open by default. governed is false when no
// policy applies to the port.
func Decide(plan Plan, namespace, vm, network, peer, proto string, port int32, dir string) (allow, governed bool, ruleID string) {
	view := gather(plan.Valid, plan.Resolved, portKey{ns: namespace, vm: vm, net: network})
	if len(view.ids) == 0 && view.defaultAllow {
		return true, false, ""
	}
	addr, err := ParseCIDR(peer + "/32")
	if err != nil {
		return false, true, ""
	}
	rules := view.in
	if dir == "out" {
		rules = view.out
	}
	for _, r := range rules {
		if !r.Peers.Intersect(addr).Empty() && serves(r, proto, port) {
			return r.Allow, true, r.ID
		}
	}
	if view.defaultAllow {
		return true, true, ""
	}
	return false, true, defaultDenyID
}

// defaultDenyID is the rule name Decide gives to a default deny.
const defaultDenyID = "default deny"

// serves: a rule with no services covers every protocol, ICMP included; a
// service covers its protocol and port range.
func serves(r Rule, proto string, port int32) bool {
	if len(r.Services) == 0 {
		return true
	}
	for _, s := range r.Services {
		if strings.EqualFold(s.Proto, proto) && port >= s.Port && port <= s.end() {
			return true
		}
	}
	return false
}

// NotEnforced reports whether the rule "policy/rule" is in force on no OVN port,
// and why. Decide follows the policy as written, so a caller that shows its
// answer to a person must check this too: a rule that OVN does not enforce
// (for example because multi-network policy is off) denies nothing. It is false
// for a rule that is Enforced or Pending, for one it cannot find, and for
// "default deny".
func NotEnforced(plan Plan, ruleID string) (bool, string) {
	policy, rule, ok := strings.Cut(ruleID, "/")
	if !ok {
		return false, ""
	}
	for _, p := range plan.Valid {
		if p.Name != policy {
			continue
		}
		for _, rs := range p.Status.Rules {
			if rs.Name != rule {
				continue
			}
			for _, l := range rs.Layers {
				if l.Layer == v1alpha1.FWLayerOVN && l.State == v1alpha1.FWStateNotEnforceable {
					return true, l.Reason
				}
			}
		}
	}
	return false, ""
}

// NotEnforcedAt is NotEnforced for a rule that decided traffic on one VM port.
// It also covers "default deny", which has no rule of its own: it is not
// enforced when every default deny that applies to the port reports the OVN
// layer as NotEnforceable (for example because multi-network policy is off).
// Any default deny that is enforced, or reports nothing, keeps the denial.
func NotEnforcedAt(plan Plan, namespace, vm, network, ruleID string) (bool, string) {
	if ruleID != defaultDenyID {
		return NotEnforced(plan, ruleID)
	}
	key := portKey{ns: namespace, vm: vm, net: network}
	reason, found := "", false
	for _, p := range plan.Valid {
		if p.Spec.Suspended || p.Spec.Category != v1alpha1.FWCategoryDefault || p.Spec.DefaultAction != "deny" ||
			!appliesTo(p, plan.Resolved, key) {
			continue
		}
		d := p.Status.DefaultAction
		if d == nil || d.Layer != v1alpha1.FWLayerOVN || d.State != v1alpha1.FWStateNotEnforceable {
			return false, ""
		}
		if !found {
			reason, found = d.Reason, true
		}
	}
	return found, reason
}
