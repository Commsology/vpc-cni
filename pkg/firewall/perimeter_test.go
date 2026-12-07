package firewall

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func perimeterAllow(name, dir string, peers []v1alpha1.FWPeer, svcs ...v1alpha1.FWService) v1alpha1.FWRule {
	r := allowRule(name, dir, peers, svcs...)
	r.Enforce = v1alpha1.FWEnforcePerimeter
	return r
}

func ruleSet(p Perimeter) map[PerimeterRule]bool {
	out := map[PerimeterRule]bool{}
	for _, r := range p.Rules {
		out[r] = true
	}
	return out
}

func find(t *testing.T, got []Perimeter, network string) Perimeter {
	t.Helper()
	for _, p := range got {
		if p.Network == network {
			return p
		}
	}
	t.Fatalf("no perimeter for network %q in %+v", network, got)
	return Perimeter{}
}

// every VM on vlan250 is governed: db1 by the app policy, web1 and web2 by their own.
func governedPolicies() []v1alpha1.FirewallPolicy {
	web := []v1alpha1.FWPeer{{Group: "web"}}
	any := []v1alpha1.FWPeer{{Any: true}}
	return []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			perimeterAllow("web-to-db", "in", web, v1alpha1.FWService{Protocol: "TCP", Port: 5432})),
		rulePolicy("front", v1alpha1.FWCategoryApplication, 2, []string{"web"},
			allowRule("anyone-to-web", "in", any, v1alpha1.FWService{Protocol: "TCP", Port: 443})),
		denyAll("default-deny", "db", "web"),
	}
}

func TestCompilePerimeter_UnionOfInboundAllowsAsCIDRRules(t *testing.T) {
	vms, groups := world()
	got := CompilePerimeter("cl1", governedPolicies(), groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)

	p := find(t, got, "vlan250")
	if p.Open {
		t.Fatalf("every VM is restricted, the group must not be open: %+v", p)
	}
	want := map[PerimeterRule]bool{
		{Protocol: "tcp", PortMin: 5432, PortMax: 5432, CIDR: "10.0.0.5/32"}: true,
		{Protocol: "tcp", PortMin: 5432, PortMax: 5432, CIDR: "10.0.0.6/32"}: true,
	}
	// anyone-to-web is OVN only, but it must still be in the group (Review Focus 1 of the plan):
	// otherwise the group would block traffic that OVN allows.
	for _, c := range Full().CIDRs() {
		want[PerimeterRule{Protocol: "tcp", PortMin: 443, PortMax: 443, CIDR: c}] = true
	}
	if got := ruleSet(p); !reflect.DeepEqual(got, want) {
		t.Errorf("rules = %v\nwant    %v", got, want)
	}
	if !reflect.DeepEqual(p.RuleIDs, []string{"app/web-to-db"}) {
		t.Errorf("rule ids = %v, want only the rule that asked for the layer", p.RuleIDs)
	}
}

func TestCompilePerimeter_NoPerimeterRuleMeansNoGroup(t *testing.T) {
	vms, groups := world()
	web := []v1alpha1.FWPeer{{Group: "web"}}
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			allowRule("web-to-db", "in", web, v1alpha1.FWService{Protocol: "TCP", Port: 5432})),
		denyAll("default-deny", "db"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	if len(got) != 0 {
		t.Errorf("want no perimeter, got %+v", got)
	}
}

func TestCompilePerimeter_OutboundRuleDoesNotTurnOnTheLayer(t *testing.T) {
	vms, groups := world()
	r := allowRule("db-to-web", "out", []v1alpha1.FWPeer{{Group: "web"}})
	r.Enforce = v1alpha1.FWEnforcePerimeter
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"}, r),
		denyAll("default-deny", "db"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	if len(got) != 0 {
		t.Errorf("the VPC layer is inbound only; an outbound rule must not create a group: %+v", got)
	}
}

func TestCompilePerimeter_UnrestrictedVMOpensGroup(t *testing.T) {
	vms, groups := world()
	web := []v1alpha1.FWPeer{{Group: "web"}}
	// db1 is restricted; web1 and web2 have no policy, so they accept all inbound.
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			perimeterAllow("web-to-db", "in", web, v1alpha1.FWService{Protocol: "TCP", Port: 5432})),
		denyAll("default-deny", "db"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)

	p := find(t, got, "vlan250")
	if !p.Open {
		t.Fatal("a VM with no inbound restriction shares the group, so the group must allow everything")
	}
	if len(p.Rules) != 1 || p.Rules[0] != (PerimeterRule{Protocol: "any", CIDR: "0.0.0.0/0"}) {
		t.Errorf("open group must be one allow-all rule, got %+v", p.Rules)
	}
	if !strings.Contains(p.Reason, "a/web1") {
		t.Errorf("reason must name the VM that stops the group from restricting, got %q", p.Reason)
	}
}

func TestCompilePerimeter_SCTPWidensToAllProtocolsForThePeer(t *testing.T) {
	vms, groups := world()
	web := []v1alpha1.FWPeer{{Group: "web"}}
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			perimeterAllow("web-to-db", "in", web, v1alpha1.FWService{Protocol: "SCTP", Port: 9000})),
		rulePolicy("front", v1alpha1.FWCategoryApplication, 2, []string{"web"},
			allowRule("ssh", "in", []v1alpha1.FWPeer{{CIDR: "10.9.0.0/16"}}, v1alpha1.FWService{Protocol: "TCP", Port: 22})),
		denyAll("default-deny", "db", "web"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)

	set := ruleSet(find(t, got, "vlan250"))
	// VPC cannot name SCTP. The peer gets every protocol, and OVN narrows it.
	if !set[PerimeterRule{Protocol: "any", CIDR: "10.0.0.5/32"}] || !set[PerimeterRule{Protocol: "any", CIDR: "10.0.0.6/32"}] {
		t.Errorf("SCTP allow must widen to all protocols for web1 and web2: %v", set)
	}
}

func TestCompilePerimeter_NoPortsMeansAllProtocols(t *testing.T) {
	vms, groups := world()
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db", "web"},
			perimeterAllow("office", "in", []v1alpha1.FWPeer{{CIDR: "192.0.2.0/24"}})),
		denyAll("default-deny", "db", "web"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	set := ruleSet(find(t, got, "vlan250"))
	if !set[PerimeterRule{Protocol: "any", CIDR: "192.0.2.0/24"}] {
		t.Errorf("an allow with no services must be an all-protocol rule: %v", set)
	}
}

func TestCompilePerimeter_PortRangeAndUDP(t *testing.T) {
	vms, groups := world()
	end := int32(8090)
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db", "web"},
			perimeterAllow("range", "in", []v1alpha1.FWPeer{{CIDR: "192.0.2.0/24"}},
				v1alpha1.FWService{Protocol: "TCP", Port: 8080, EndPort: &end},
				v1alpha1.FWService{Protocol: "UDP", Port: 53})),
		denyAll("default-deny", "db", "web"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	set := ruleSet(find(t, got, "vlan250"))
	if !set[PerimeterRule{Protocol: "tcp", PortMin: 8080, PortMax: 8090, CIDR: "192.0.2.0/24"}] ||
		!set[PerimeterRule{Protocol: "udp", PortMin: 53, PortMax: 53, CIDR: "192.0.2.0/24"}] {
		t.Errorf("rules = %v", set)
	}
}

func TestCompilePerimeter_DenyDoesNotNarrowTheGroupBelowOVN(t *testing.T) {
	// A deny punches a hole in an allow. The group is allow-only, so it
	// carries exactly what OVN allows after flattening.
	vms, groups := world()
	deny := v1alpha1.FWRule{Name: "no-web1", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{CIDR: "10.0.0.5/32"}}, Enforce: v1alpha1.FWEnforcePerimeter}
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("emergency", v1alpha1.FWCategoryEmergency, 1, []string{"db", "web"}, deny),
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db", "web"},
			allowRule("net", "in", []v1alpha1.FWPeer{{CIDR: "10.0.0.0/29"}})),
		denyAll("default-deny", "db", "web"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	set := ruleSet(find(t, got, "vlan250"))
	if set[PerimeterRule{Protocol: "any", CIDR: "10.0.0.5/32"}] {
		t.Errorf("10.0.0.5 is denied by the emergency rule and must not be allowed: %v", set)
	}
	if len(set) == 0 {
		t.Error("the rest of 10.0.0.0/29 must still be allowed")
	}
}

func TestCompilePerimeter_OverQuotaOpensTheGroupWithTheNumbers(t *testing.T) {
	// Odd last octets never touch, so each member stays its own /32 and its own rule.
	var vms []v1alpha1.VPCVirtualMachine
	for i := 0; i < MaxSecurityGroupRules+5; i++ {
		vms = append(vms, vvm("a", "w"+strconv.Itoa(i), map[string]string{"tier": "web"}, [2]string{"vlan250", "10.1." + strconv.Itoa(i/100) + "." + strconv.Itoa((i%100)*2+1)}))
	}
	vms = append(vms, vvm("a", "db1", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}))
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"tier": "web"}),
		group("db", map[string]string{"tier": "db"}),
	}, WorkloadsFromVPCVMs(vms))
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			perimeterAllow("web-to-db", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432})),
		rulePolicy("front", v1alpha1.FWCategoryApplication, 2, []string{"web"},
			allowRule("https", "in", []v1alpha1.FWPeer{{Any: true}}, v1alpha1.FWService{Protocol: "TCP", Port: 443})),
		denyAll("default-deny", "db", "web"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)

	p := find(t, got, "vlan250")
	if !p.Open || len(p.Rules) != 1 {
		t.Fatalf("over quota must leave one allow-all rule, never a partial list: open=%v rules=%d", p.Open, len(p.Rules))
	}
	if !strings.Contains(p.Reason, "250") {
		t.Errorf("reason must give the limit, got %q", p.Reason)
	}
}

// overQuotaWorld: n web VMs, each its own /32, that db1 takes on TCP 5432 with the
// VPC layer, and web takes TCP 443 from anywhere. The group needs n+1 inbound rules.
func overQuotaWorld(n int) Perimeter {
	var vms []v1alpha1.VPCVirtualMachine
	for i := 0; i < n; i++ {
		vms = append(vms, vvm("a", "w"+strconv.Itoa(i), map[string]string{"tier": "web"}, [2]string{"vlan250", "10.1." + strconv.Itoa(i/100) + "." + strconv.Itoa((i%100)*2+1)}))
	}
	vms = append(vms, vvm("a", "db1", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}))
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"tier": "web"}),
		group("db", map[string]string{"tier": "db"}),
	}, WorkloadsFromVPCVMs(vms))
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			perimeterAllow("web-to-db", "in", []v1alpha1.FWPeer{{Group: "web"}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432})),
		rulePolicy("front", v1alpha1.FWCategoryApplication, 2, []string{"web"},
			allowRule("https", "in", []v1alpha1.FWPeer{{Any: true}}, v1alpha1.FWService{Protocol: "TCP", Port: 443})),
		denyAll("default-deny", "db", "web"),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	for _, p := range got {
		if p.Network == "vlan250" {
			return p
		}
	}
	return Perimeter{}
}

// The group also holds its outbound rule, and needs one free place to gain the
// allow-all rule before it loses the others. So it takes 248 inbound rules.
func TestCompilePerimeter_QuotaLeavesRoomForTheOutboundAndTheOpenRule(t *testing.T) {
	if p := overQuotaWorld(247); p.Open || len(p.Rules) != 248 {
		t.Errorf("248 inbound rules fit: open=%v rules=%d", p.Open, len(p.Rules))
	}
	if p := overQuotaWorld(248); !p.Open {
		t.Errorf("249 inbound rules do not fit beside the outbound rule and a free place: rules=%d", len(p.Rules))
	}
}

func TestPerimeterGroupName_IsGeneratedStableAndShortEnough(t *testing.T) {
	a := PerimeterGroupName("Cluster_1", "vlan250")
	if !strings.HasPrefix(a, "rovs-cluster-1-fwsg-vlan250-") {
		t.Errorf("name = %q", a)
	}
	if a != PerimeterGroupName("Cluster_1", "vlan250") {
		t.Error("name must be stable")
	}
	long := PerimeterGroupName("c1", strings.Repeat("net", 40))
	if len(long) > 63 {
		t.Errorf("name is %d long, VPC allows 63: %q", len(long), long)
	}
	if PerimeterGroupName("c1", strings.Repeat("net", 40)+"x") == long {
		t.Error("two long networks that differ at the end must not share a name")
	}
	if PerimeterGroupName("c1", "A_b") == PerimeterGroupName("c1", "a-b") {
		t.Error("networks that differ only in characters VPC drops must not share a name")
	}
}

func TestCompilePerimeter_OutputIsStable(t *testing.T) {
	vms, groups := world()
	first := CompilePerimeter("cl1", governedPolicies(), groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	for i := 0; i < 20; i++ {
		if again := CompilePerimeter("cl1", governedPolicies(), groups, WorkloadsFromVPCVMs(vms), vlan250Kinds); !reflect.DeepEqual(first, again) {
			t.Fatalf("run %d differs:\n%+v\n%+v", i, first, again)
		}
	}
}

func TestCompilePerimeter_SuspendedPolicyContributesNothing(t *testing.T) {
	vms, groups := world()
	ps := governedPolicies()
	ps[0].Spec.Suspended = true
	if got := CompilePerimeter("cl1", ps, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds); len(got) != 0 {
		t.Errorf("a suspended policy must not turn the layer on: %+v", got)
	}
}

func TestAttachableGroup(t *testing.T) {
	tcp := vpc.SecurityGroupRule{Direction: "inbound", Protocol: "tcp", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "10.0.0.5/32"}}
	open := vpc.SecurityGroupRule{Direction: "inbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}
	outbound := vpc.SecurityGroupRule{Direction: "outbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}
	cases := []struct {
		name  string
		rules []vpc.SecurityGroupRule
		want  bool
	}{
		{"restrictive group", []vpc.SecurityGroupRule{tcp}, true},
		{"restrictive group with the default outbound rule", []vpc.SecurityGroupRule{tcp, outbound}, true},
		{"no rules at all would block every packet", nil, false},
		{"only an outbound rule would block every inbound packet", []vpc.SecurityGroupRule{outbound}, false},
		{"an open group would widen the VPC default group", []vpc.SecurityGroupRule{open}, false},
		{"open next to others is still open", []vpc.SecurityGroupRule{tcp, open}, false},
	}
	for _, c := range cases {
		if got := AttachableGroup(c.rules); got != c.want {
			t.Errorf("%s: AttachableGroup = %v, want %v", c.name, got, c.want)
		}
	}
}

// A deny over a default allow flattens to "everything except the denied port". The VPC cannot
// say SCTP, so the SCTP part widens to all protocols and the denied port is allowed again.
// That group restricts nothing, so it must be called open, not presented as a restriction.
func TestCompilePerimeter_ADenyOverDefaultAllowThatWidensToEverythingIsOpen(t *testing.T) {
	vms, groups := world()
	deny := v1alpha1.FWRule{Name: "no-ssh", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{Any: true}},
		Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 22}}, Enforce: v1alpha1.FWEnforcePerimeter}
	got := CompilePerimeter("cl1", []v1alpha1.FirewallPolicy{
		rulePolicy("emergency", v1alpha1.FWCategoryEmergency, 1, []string{"db", "web"}, deny),
	}, groups, WorkloadsFromVPCVMs(vms), vlan250Kinds)
	p := find(t, got, "vlan250")
	if !p.Open {
		t.Fatalf("the group allows TCP 22, the traffic the rule denies, so it must be open: %+v", p)
	}
	if p.Reason == "" {
		t.Error("an open group must say why")
	}
}

func layer2World() ([]v1alpha1.VPCVirtualMachine, map[string]Resolved, []v1alpha1.FirewallPolicy) {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "db1", map[string]string{"tier": "db"}, [2]string{"l2net", "10.0.0.9"}),
	}
	groups := map[string]Resolved{}
	ps := []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			perimeterAllow("any-to-db", "in", []v1alpha1.FWPeer{{Any: true}}, v1alpha1.FWService{Protocol: "TCP", Port: 5432})),
	}
	return vms, groups, ps
}

func TestCompilePerimeter_Layer2NetworkGetsNoGroup(t *testing.T) {
	vms, _, ps := layer2World()
	ps[0].Spec.AppliedTo = []string{"db"}
	plan := NewPlan([]v1alpha1.WorkloadGroup{group("db", map[string]string{"tier": "db"})}, ps, WorkloadsFromVPCVMs(vms))
	got := CompilePerimeter("cl1", plan.Valid, plan.Resolved, WorkloadsFromVPCVMs(vms), NetworkKinds{"l2net": "Layer2"})
	if len(got) != 1 {
		t.Fatalf("want exactly one perimeter, got %+v", got)
	}
	p := got[0]
	if !p.NoVPC || p.Name != "" || p.Rules != nil {
		t.Errorf("a Layer2 network must get no group: %+v", p)
	}
	if !strings.Contains(p.Reason, "l2net is Layer2") {
		t.Errorf("reason = %q", p.Reason)
	}
	if !reflect.DeepEqual(p.RuleIDs, []string{"app/any-to-db"}) {
		t.Errorf("rule ids = %v", p.RuleIDs)
	}
}

func TestCompilePerimeter_UnknownNetworkGetsNoGroup(t *testing.T) {
	vms, _, ps := layer2World()
	ps[0].Spec.AppliedTo = []string{"db"}
	plan := NewPlan([]v1alpha1.WorkloadGroup{group("db", map[string]string{"tier": "db"})}, ps, WorkloadsFromVPCVMs(vms))
	got := CompilePerimeter("cl1", plan.Valid, plan.Resolved, WorkloadsFromVPCVMs(vms), NetworkKinds{})
	if len(got) != 1 || !got[0].UnknownKind || got[0].NoVPC || got[0].Rules != nil || !strings.Contains(got[0].Reason, "cannot tell the kind of network l2net") {
		t.Fatalf("got %+v", got)
	}
	if got[0].Name != PerimeterGroupName("cl1", "l2net") {
		t.Errorf("an unknown network keeps its group name so an existing group can be found: %q", got[0].Name)
	}
}

func TestKindOfTopology(t *testing.T) {
	for in, want := range map[string]string{"localnet": "LocalNet", "layer2": "Layer2", "layer3": "Layer3", "Other": "Other", "": ""} {
		if got := KindOfTopology(in); got != want {
			t.Errorf("KindOfTopology(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNetworkKinds_LocalNet(t *testing.T) {
	k := NetworkKinds{"a": "LocalNet", "b": "Layer2"}
	if !k.LocalNet("a") || k.LocalNet("b") || k.LocalNet("c") {
		t.Errorf("LocalNet is true only for a LocalNet network: %v", k)
	}
}

// vlan250Kinds is the kind of the one network most perimeter tests use.
var vlan250Kinds = NetworkKinds{"vlan250": "LocalNet"}

// A primary port (the pod network or a primary UDN) is never in the VPC: a
// rule that asks for the VPC layer there gets a NoVPC perimeter that says so,
// with no group name, so no group is made or retired for it.
func TestCompilePerimeter_PrimaryPortIsNoVPC(t *testing.T) {
	_, groups := world()
	groups["db"] = Resolved{Members: []v1alpha1.GroupMember{
		{VM: "db1", Namespace: "ns1", Network: PodNetwork, Primary: true, IP: "10.128.2.15"},
		{VM: "db2", Namespace: "ns2", Network: "ns2/blue", Primary: true, IP: "10.100.0.5"},
	}}
	only := []Workload{
		{Namespace: "ns1", Name: "db1", VMName: "db1", Ports: []Port{{Network: PodNetwork, IP: "10.128.2.15", Primary: true}}},
		{Namespace: "ns2", Name: "db2", VMName: "db2", Ports: []Port{{Network: "ns2/blue", IP: "10.100.0.5", Primary: true}}},
	}
	// A secondary LocalNet named "default" must not make the pod network look like a LocalNet.
	got := CompilePerimeter("cl1", governedPolicies(), groups, only, NetworkKinds{PodNetwork: "LocalNet"})
	want := []Perimeter{
		{Network: PodNetwork, Primary: true, NoVPC: true, RuleIDs: []string{"app/web-to-db"},
			Reason: "network default is the pod network: its VMs have no VPC interface, so OVN alone enforces this rule"},
		{Network: "ns2/blue", Primary: true, NoVPC: true, RuleIDs: []string{"app/web-to-db"},
			Reason: "network ns2/blue is a primary user-defined network: its VMs have no VPC interface, so OVN alone enforces this rule"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestIsPerimeterGroup(t *testing.T) {
	if !IsPerimeterGroup("c-1", PerimeterGroupName("c-1", "vlan250")) {
		t.Error("a perimeter group name must be recognised")
	}
	for _, name := range []string{PerimeterGroupName("c-2", "vlan250"), "nrt-e2e-t9b-a", "rovs-c-1-lbsg-web"} {
		if IsPerimeterGroup("c-1", name) {
			t.Errorf("%q is not this cluster's perimeter group", name)
		}
	}
}
