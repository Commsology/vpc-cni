package flow

import (
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

var ruleProtos = map[uint8]string{1: "icmp", 6: "TCP", 17: "UDP"}

// PlanResolver names the firewall rule that decides a row under the plan that
// get returns, as the console does for the VM Traffic table: the VM's outbound
// rules decide a conversation it opened, its inbound rules one the peer opened.
// It answers with no rule when there is no plan yet, when no policy governs
// the VM port, or when the protocol is not ICMP, TCP or UDP. History is not
// replayed: a policy edited since the flow ran can give a different answer.
func PlanResolver(get func() (firewall.Plan, bool)) RuleResolver {
	return func(r Row) (string, *bool) {
		plan, ok := get()
		if !ok || !r.Peer.IsValid() {
			return "", nil
		}
		proto, ok := ruleProtos[r.Proto]
		if !ok {
			return "", nil
		}
		dir := "in"
		if r.Initiator == InitiatorVM {
			dir = "out"
		}
		network := r.VM.Network
		if i := strings.LastIndex(network, "/"); i >= 0 {
			network = network[i+1:]
		}
		allow, governed, rule := firewall.Decide(plan, r.VM.Namespace, r.VM.Name, network, r.Peer.String(), proto, int32(r.ServicePort), dir)
		if !governed {
			return "", nil
		}
		if off, _ := firewall.NotEnforcedAt(plan, r.VM.Namespace, r.VM.Name, network, rule); off {
			// The rule is in force nowhere: it names no verdict.
			return rule + " (not enforced)", nil
		}
		return rule, &allow
	}
}
