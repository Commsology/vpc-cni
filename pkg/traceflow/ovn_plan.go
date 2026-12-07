package traceflow

import (
	"fmt"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// EvalFirewallPolicy judges a packet at a VM port by the distributed firewall
// policies, and names the policy rule that decided. dir is "in" (the packet
// arrives at the VM) or "out" (it leaves the VM).
func EvalFirewallPolicy(plan firewall.Plan, ns, vm, network, dir string, p Packet) Hop {
	peer := p.SrcIP
	if dir == "out" {
		peer = p.DstIP
	}
	h := hop("ovn", "firewallPolicy", ns+"/"+vm, dir)
	allow, governed, rule := firewall.Decide(plan, ns, vm, network, peer, p.Proto, p.DstPort, dir)
	h.Rule = rule
	switch {
	case !governed:
		h.Decision, h.Reason = Allow, "no firewall policy applies"
	case allow && rule == "":
		h.Decision, h.Reason = Allow, "no firewall rule matched; the default allows"
	case allow:
		h.Decision, h.Reason = Allow, fmt.Sprintf("firewall rule %s allows %s", rule, describe(p))
	case rule == "default deny":
		h.Decision, h.Reason = Deny, fmt.Sprintf("no firewall rule allows %s; a default policy denies", describe(p))
	default:
		h.Decision, h.Reason = Deny, fmt.Sprintf("firewall rule %s denies %s", rule, describe(p))
	}
	return h
}
