package traceflow

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// planWith is one VM, a/web on vlan250 at 10.0.0.5, in group "web", under the
// given rules in one policy.
func planWith(rules ...v1alpha1.FWRule) firewall.Plan {
	vm := v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "web", Labels: map[string]string{"tier": "web"}, UID: "uid-web"}}
	vm.Status.VirtualMachineName = "web"
	vm.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "vlan250"}}
	vm.Status.Networks = []v1alpha1.VPCVMNetworkStatus{{Name: "n0", IP: "10.0.0.5"}}
	g := v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: "web"}, Spec: v1alpha1.WorkloadGroupSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "web"}}}}
	var policies []v1alpha1.FirewallPolicy
	if len(rules) > 0 {
		policies = append(policies, v1alpha1.FirewallPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "p1", CreationTimestamp: metav1.NewTime(time.Unix(1700000000, 0))},
			Spec:       v1alpha1.FirewallPolicySpec{Category: v1alpha1.FWCategoryApplication, Sequence: 10, AppliedTo: []string{"web"}, Rules: rules},
		})
	}
	return firewall.NewPlan([]v1alpha1.WorkloadGroup{g}, policies, firewall.WorkloadsFromVPCVMs([]v1alpha1.VPCVirtualMachine{vm}))
}

func TestFirewallPolicy_DenyNamesTheRule(t *testing.T) {
	plan := planWith(v1alpha1.FWRule{Name: "no-web", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{Any: true}},
		Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 443}}})
	p := Packet{Proto: "tcp", SrcIP: "10.9.9.9", DstIP: "10.0.0.5", DstPort: 443}
	h := EvalFirewallPolicy(plan, "a", "web", "vlan250", "in", p)
	if h.Decision != Deny || h.Rule != "p1/no-web" || h.Layer != "ovn" || h.Kind != "firewallPolicy" {
		t.Fatalf("hop %+v", h)
	}
}

func TestFirewallPolicy_EgressUsesTheDestination(t *testing.T) {
	plan := planWith(v1alpha1.FWRule{Name: "no-out", Action: "deny", Direction: "out", Peers: []v1alpha1.FWPeer{{CIDR: "1.2.3.0/24"}}})
	p := Packet{Proto: "tcp", SrcIP: "10.0.0.5", DstIP: "1.2.3.4", DstPort: 443}
	if h := EvalFirewallPolicy(plan, "a", "web", "vlan250", "out", p); h.Decision != Deny || h.Rule != "p1/no-out" {
		t.Fatalf("hop %+v", h)
	}
}

func TestFirewallPolicy_UngovernedAllows(t *testing.T) {
	h := EvalFirewallPolicy(planWith(), "a", "web", "vlan250", "in", Packet{Proto: "tcp", SrcIP: "1.1.1.1", DstIP: "10.0.0.5", DstPort: 22})
	if h.Decision != Allow || h.Reason != "no firewall policy applies" {
		t.Fatalf("hop %+v", h)
	}
}
