package traceflow

import (
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
)

// primaryWorld is the pod-network VM p with namespace labels, which admin
// policies need to know whether they select it.
func primaryWorld() (Inputs, End) {
	in, e := world()
	p := e["p"]
	p.NamespaceLabels = map[string]string{"team": "x"}
	return in, p
}

func adminEgress(kind, name string, prio int64, action string) AdminPolicy {
	return AdminPolicy{
		Kind: kind, Name: name, Priority: prio,
		Subject: AdminSubject{Namespaces: nsSel("team", "x")},
		Egress:  []AdminRule{{Name: "r1", Action: action, Peers: []AdminPeer{{Networks: []string{"0.0.0.0/0"}}}}},
	}
}

func denyAllEgress() Policy {
	return Policy{Kind: "NetworkPolicy", Namespace: "app", Name: "lockdown", Spec: networkingv1.NetworkPolicySpec{
		PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
	}}
}

func TestTrace_AdminDenyBlocksThePodNetworkVM(t *testing.T) {
	in, p := primaryWorld()
	in.Admin = []AdminPolicy{adminEgress(KindAdminNetworkPolicy, "no-out", 10, "Deny")}
	r := trace(t, in, p, addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Kind != "adminPolicy" || !strings.Contains(r.Hops[r.FirstBlock].Reason, "no-out") {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

// An admin Allow is decided before the network policies are consulted.
func TestTrace_AdminAllowOverridesANetworkPolicyDeny(t *testing.T) {
	in, p := primaryWorld()
	in.Admin = []AdminPolicy{adminEgress(KindAdminNetworkPolicy, "ok-out", 10, "Allow")}
	in.Policies = []Policy{denyAllEgress()}
	r := trace(t, in, p, addr("1.1.1.1"), "tcp", 443)
	want(t, r, CannotTell, "adminPolicy", "beyond", "guest")
	if r.Hops[0].Decision != Allow {
		t.Fatalf("hop %+v", r.Hops[0])
	}
}

func TestTrace_AdminPassLeavesTheDecisionToNetworkPolicies(t *testing.T) {
	in, p := primaryWorld()
	in.Admin = []AdminPolicy{adminEgress(KindAdminNetworkPolicy, "pass-out", 10, "Pass")}
	in.Policies = []Policy{denyAllEgress()}
	r := trace(t, in, p, addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Kind != "ovnPolicy" {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

// A baseline policy decides only when no network policy selects the VM.
func TestTrace_BaselineDeniesWhenNoNetworkPolicySelects(t *testing.T) {
	in, p := primaryWorld()
	in.Admin = []AdminPolicy{adminEgress(KindBaselineAdminNetworkPolicy, "default", 0, "Deny")}
	r := trace(t, in, p, addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != Blocked || r.Hops[r.FirstBlock].Kind != "adminPolicy" || !strings.Contains(r.Hops[r.FirstBlock].Reason, "baseline") {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

func TestTrace_BaselineIsSkippedWhenANetworkPolicySelects(t *testing.T) {
	in, p := primaryWorld()
	in.Admin = []AdminPolicy{adminEgress(KindBaselineAdminNetworkPolicy, "default", 0, "Deny")}
	allow := denyAllEgress()
	allow.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{{}}
	in.Policies = []Policy{allow}
	r := trace(t, in, p, addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != CannotTell {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
	for _, h := range r.Hops {
		if h.Kind == "adminPolicy" && h.Decision == Deny {
			t.Fatalf("baseline denied although a network policy selects the VM: %v", kinds(r))
		}
	}
}

func TestTrace_AdminPolicyThatDoesNotApplyAddsNoHop(t *testing.T) {
	in, p := primaryWorld()
	other := adminEgress(KindAdminNetworkPolicy, "other-team", 10, "Deny")
	other.Subject = AdminSubject{Namespaces: nsSel("team", "z")}
	in.Admin = []AdminPolicy{other}
	want(t, trace(t, in, p, addr("1.1.1.1"), "tcp", 443), CannotTell, "ovnPolicy", "beyond", "guest")
}

func TestTrace_AdminPoliciesNotReadableIsNotChecked(t *testing.T) {
	in, p := primaryWorld()
	in.AdminUnreadable = true
	r := trace(t, in, p, addr("1.1.1.1"), "tcp", 443)
	if r.Verdict != CannotTell || r.Hops[0].Kind != "adminPolicy" || r.Hops[0].Decision != NotChecked {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}

// Whether admin policies apply to a LocalNet port is not settled, so a
// LocalNet VM keeps the "not checked" hop and is never blocked by one.
func TestTrace_AdminPolicyNeverBlocksALocalNetVM(t *testing.T) {
	in, e := world()
	in.Admin = []AdminPolicy{adminEgress(KindAdminNetworkPolicy, "no-out", 10, "Deny")}
	r := trace(t, in, e["a"], e["b"], "tcp", 443)
	if r.Verdict != Allowed {
		t.Fatalf("verdict %s hops %v", r.Verdict, kinds(r))
	}
}
