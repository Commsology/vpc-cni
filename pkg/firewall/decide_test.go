package firewall

import (
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func decideWorld(policies ...v1alpha1.FirewallPolicy) Plan {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "web", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"}),
		vvm("a", "db", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}),
	}
	groups := []v1alpha1.WorkloadGroup{group("web", map[string]string{"tier": "web"}), group("db", map[string]string{"tier": "db"})}
	return NewPlan(groups, policies, WorkloadsFromVPCVMs(vms))
}

func denyRule(name, dir string, peers []v1alpha1.FWPeer, svcs ...v1alpha1.FWService) v1alpha1.FWRule {
	r := allowRule(name, dir, peers, svcs...)
	r.Action = "deny"
	return r
}

var any = []v1alpha1.FWPeer{{Any: true}}

func TestDecide_NamesDenyRule(t *testing.T) {
	plan := decideWorld(rulePolicy("p1", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		denyRule("block-ssh", "in", any, v1alpha1.FWService{Protocol: "TCP", Port: 22}),
		allowRule("rest", "in", any)))
	allow, governed, id := Decide(plan, "a", "web", "vlan250", "10.9.9.9", "tcp", 22, "in")
	if allow || !governed || id != "p1/block-ssh" {
		t.Fatalf("got %v %v %q", allow, governed, id)
	}
	allow, _, id = Decide(plan, "a", "web", "vlan250", "10.9.9.9", "tcp", 443, "in")
	if !allow || id != "p1/rest" {
		t.Fatalf("443: got %v %q", allow, id)
	}
}

func TestDecide_Egress(t *testing.T) {
	plan := decideWorld(rulePolicy("p1", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		denyRule("no-out", "out", []v1alpha1.FWPeer{{CIDR: "1.2.3.0/24"}})))
	if allow, _, id := Decide(plan, "a", "web", "vlan250", "1.2.3.4", "tcp", 443, "out"); allow || id != "p1/no-out" {
		t.Fatalf("got %v %q", allow, id)
	}
	if allow, _, _ := Decide(plan, "a", "web", "vlan250", "1.2.3.4", "tcp", 443, "in"); !allow {
		t.Fatal("an egress rule judged an inbound packet")
	}
}

func TestDecide_ICMP(t *testing.T) {
	plan := decideWorld(denyAll("dflt", "web"), rulePolicy("p1", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		allowRule("web-only", "in", any, v1alpha1.FWService{Protocol: "TCP", Port: 443}),
		allowRule("anything", "in", []v1alpha1.FWPeer{{CIDR: "10.1.0.0/16"}})))
	if allow, _, _ := Decide(plan, "a", "web", "vlan250", "10.9.9.9", "icmp", 0, "in"); allow {
		t.Fatal("a TCP-only rule admitted ICMP")
	}
	if allow, _, id := Decide(plan, "a", "web", "vlan250", "10.1.2.3", "icmp", 0, "in"); !allow || id != "p1/anything" {
		t.Fatalf("a rule with no services must admit ICMP: %v %q", allow, id)
	}
}

func TestDecide_DefaultDeny(t *testing.T) {
	plan := decideWorld(denyAll("dflt", "web"))
	if allow, governed, id := Decide(plan, "a", "web", "vlan250", "10.9.9.9", "tcp", 443, "in"); allow || !governed || id != "default deny" {
		t.Fatalf("got %v %v %q", allow, governed, id)
	}
	if allow, governed, id := Decide(plan, "a", "db", "vlan250", "10.9.9.9", "tcp", 443, "in"); !allow || governed || id != "" {
		t.Fatalf("ungoverned VM: %v %v %q", allow, governed, id)
	}
}

// Decide walks the rules; OVN enforces their flattened form. The two must agree.
func TestDecide_AgreesWithFlatten(t *testing.T) {
	plans := []Plan{
		decideWorld(rulePolicy("p1", v1alpha1.FWCategoryApplication, 10, []string{"web"},
			denyRule("block-ssh", "both", any, v1alpha1.FWService{Protocol: "TCP", Port: 22}),
			allowRule("from-10", "both", []v1alpha1.FWPeer{{CIDR: "10.0.0.0/8"}}),
			denyRule("no-udp", "both", any, v1alpha1.FWService{Protocol: "UDP", Port: 53}))),
		decideWorld(denyAll("dflt", "web"), rulePolicy("p2", v1alpha1.FWCategoryApplication, 10, []string{"web"},
			allowRule("https", "both", any, v1alpha1.FWService{Protocol: "TCP", Port: 443}),
			allowRule("db", "both", []v1alpha1.FWPeer{{Group: "db"}}))),
	}
	peers := []string{"10.0.0.9", "10.9.9.9", "1.2.3.4"}
	packets := []struct {
		proto string
		port  int32
	}{{"tcp", 22}, {"tcp", 443}, {"tcp", 8080}, {"udp", 53}, {"udp", 123}}
	for pi, plan := range plans {
		for _, peer := range peers {
			for _, pk := range packets {
				got, _, _ := Decide(plan, "a", "web", "vlan250", peer, pk.proto, pk.port, "in")
				want, _ := Admits(plan, "a", "web", "vlan250", peer, pk.proto, pk.port)
				if got != want {
					t.Errorf("plan %d in %s %s %d: Decide %v, Admits %v", pi, peer, pk.proto, pk.port, got, want)
				}
				got, _, _ = Decide(plan, "a", "web", "vlan250", peer, pk.proto, pk.port, "out")
				if want := egressAdmits(plan, "a", "web", "vlan250", peer, pk.proto, pk.port); got != want {
					t.Errorf("plan %d out %s %s %d: Decide %v, flattened %v", pi, peer, pk.proto, pk.port, got, want)
				}
			}
		}
	}
}

// egressAdmits is Admits for the egress side, from the flattened allow list.
func egressAdmits(plan Plan, ns, vm, network, dst, proto string, port int32) bool {
	view := gather(plan.Valid, plan.Resolved, portKey{ns: ns, vm: vm, net: network})
	allows, restricted := Flatten(view.out, view.defaultAllow)
	if !restricted {
		return true
	}
	return allowListHas(allows, dst, proto, port)
}

func withOVNState(p v1alpha1.FirewallPolicy, rule, state, reason string) v1alpha1.FirewallPolicy {
	p.Status.Rules = []v1alpha1.FWRuleStatus{{Name: rule, Layers: []v1alpha1.FWLayerStatus{
		{Layer: v1alpha1.FWLayerOVN, State: state, Reason: reason}}}}
	return p
}

func TestNotEnforced_ReportsARuleTheOVNLayerDoesNotEnforce(t *testing.T) {
	pol := withOVNState(rulePolicy("p1", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		denyRule("block-ssh", "in", any, v1alpha1.FWService{Protocol: "TCP", Port: 22})),
		"block-ssh", v1alpha1.FWStateNotEnforceable, "multi-network policy is off")
	plan := decideWorld(pol)
	off, reason := NotEnforced(plan, "p1/block-ssh")
	if !off || reason != "multi-network policy is off" {
		t.Fatalf("got %v %q", off, reason)
	}
}

func TestNotEnforced_IsFalseForEnforcedPendingUnknownAndDefaultDeny(t *testing.T) {
	pol := withOVNState(rulePolicy("p1", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		denyRule("block-ssh", "in", any)), "block-ssh", v1alpha1.FWStateEnforced, "")
	plan := decideWorld(pol)
	for _, id := range []string{"p1/block-ssh", "p1/missing", "nope/x", "default deny", ""} {
		if off, _ := NotEnforced(plan, id); off {
			t.Fatalf("%q reported as not enforced", id)
		}
	}
}

func withDefaultOff(p v1alpha1.FirewallPolicy, state, reason string) v1alpha1.FirewallPolicy {
	p.Status.DefaultAction = &v1alpha1.FWLayerStatus{Layer: v1alpha1.FWLayerOVN, State: state, Reason: reason}
	return p
}

func TestNotEnforcedAt_DefaultDenyTheOVNLayerDoesNotEnforce(t *testing.T) {
	plan := decideWorld(withDefaultOff(denyAll("d", "db"), v1alpha1.FWStateNotEnforceable, "multi-network policy is off"))
	off, reason := NotEnforcedAt(plan, "a", "db", "vlan250", "default deny")
	if !off || reason != "multi-network policy is off" {
		t.Fatalf("got %v %q", off, reason)
	}
}

func TestNotEnforcedAt_DefaultDenyIsEnforcedWhenAnyApplicableDenyIs(t *testing.T) {
	off1 := withDefaultOff(denyAll("d1", "db"), v1alpha1.FWStateNotEnforceable, "off")
	on := denyAll("d2", "db")
	on.Spec.Sequence = 1
	plan := decideWorld(off1, on)
	if off, _ := NotEnforcedAt(plan, "a", "db", "vlan250", "default deny"); off {
		t.Fatal("a second default deny with no status is enforced, so the row is a denial")
	}
	// A deny that applies to another VM does not count.
	plan = decideWorld(withDefaultOff(denyAll("d", "web"), v1alpha1.FWStateNotEnforceable, "off"))
	if off, _ := NotEnforcedAt(plan, "a", "db", "vlan250", "default deny"); off {
		t.Fatal("a deny that does not apply to db was used")
	}
}

func TestNotEnforcedAt_NamedRulesStillUseTheirOwnStatus(t *testing.T) {
	pol := withOVNState(rulePolicy("p1", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		denyRule("block-ssh", "in", any)), "block-ssh", v1alpha1.FWStateNotEnforceable, "off")
	plan := decideWorld(pol)
	if off, _ := NotEnforcedAt(plan, "a", "web", "vlan250", "p1/block-ssh"); !off {
		t.Fatal("named rule not reported")
	}
	if off, _ := NotEnforcedAt(plan, "a", "web", "vlan250", ""); off {
		t.Fatal("empty rule reported")
	}
}

func TestNotEnforcedAt_OnlyTheSecondaryPortOfAMixedGroupIsNotEnforced(t *testing.T) {
	pol := withDefaultOff(denyAll("d", "mixed"), v1alpha1.FWStateNotEnforceable, "multi-network policy is off")
	plan := Plan{
		Valid: []v1alpha1.FirewallPolicy{pol},
		Resolved: map[string]Resolved{"mixed": {Members: []v1alpha1.GroupMember{
			{Namespace: "a", VM: "sec", Network: "vlan250", IP: "10.0.0.5"},
			{Namespace: "a", VM: "prim", Network: "default", Primary: true, IP: "10.128.0.5"},
		}}},
	}
	if off, _ := NotEnforcedAt(plan, "a", "sec", "vlan250", "default deny"); !off {
		t.Fatal("the secondary port's default deny is a MultiNetworkPolicy and is not enforced")
	}
	if off, _ := NotEnforcedAt(plan, "a", "prim", "default", "default deny"); off {
		t.Fatal("the primary port's default deny is a NetworkPolicy and is enforced")
	}
}
