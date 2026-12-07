package firewall

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// world: web1, web2 (tier=web) and db1 (tier=db) on vlan250; web3 on vlan251.
func world() ([]v1alpha1.VPCVirtualMachine, map[string]Resolved) {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "web1", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"}),
		vvm("a", "web2", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.6"}),
		vvm("a", "web3", map[string]string{"tier": "web"}, [2]string{"vlan251", "10.0.1.5"}),
		vvm("a", "db1", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}),
	}
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"tier": "web"}),
		group("db", map[string]string{"tier": "db"}),
	}, WorkloadsFromVPCVMs(vms))
	return vms, groups
}

func specOf(t *testing.T, d Desired) networkingv1.NetworkPolicySpec {
	t.Helper()
	var spec networkingv1.NetworkPolicySpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(d.Object.Object["spec"].(map[string]interface{}), &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

func rulePolicy(name, category string, seq int32, appliedTo []string, rules ...v1alpha1.FWRule) v1alpha1.FirewallPolicy {
	p := policy(name, category, seq, time.Unix(1700000000, 0))
	p.Spec.AppliedTo = appliedTo
	p.Spec.Rules = rules
	return p
}

func allowRule(name, dir string, peers []v1alpha1.FWPeer, svcs ...v1alpha1.FWService) v1alpha1.FWRule {
	return v1alpha1.FWRule{Name: name, Action: "allow", Direction: dir, Peers: peers, Services: svcs}
}

func denyAll(name string, appliedTo ...string) v1alpha1.FirewallPolicy {
	p := rulePolicy(name, v1alpha1.FWCategoryDefault, 0, appliedTo)
	p.Spec.DefaultAction = "deny"
	p.Spec.Acknowledge = true
	return p
}

func cidrsOf(rule networkingv1.NetworkPolicyIngressRule) []string {
	var out []string
	for _, p := range rule.From {
		out = append(out, p.IPBlock.CIDR)
	}
	sort.Strings(out)
	return out
}

func TestCompile_AllowGroupToGroupOnLocalNet(t *testing.T) {
	vms, groups := world()
	web := []v1alpha1.FWPeer{{Group: "web"}}
	svc := v1alpha1.FWService{Protocol: "TCP", Port: 5432}
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"db"}, allowRule("web-to-db", "in", web, svc)),
		denyAll("default-deny", "db"),
	}, groups, WorkloadsFromVPCVMs(vms))

	if len(got) != 1 {
		t.Fatalf("want one MNP for db1, got %d", len(got))
	}
	d := got[0]
	if d.Object.GetKind() != "MultiNetworkPolicy" || d.Object.GetAPIVersion() != "k8s.cni.cncf.io/v1beta1" || d.Object.GetNamespace() != "a" {
		t.Errorf("wrong object identity: %s %s in %q", d.Object.GetAPIVersion(), d.Object.GetKind(), d.Object.GetNamespace())
	}
	if !strings.HasPrefix(d.Object.GetName(), "fw-") {
		t.Errorf("name %q must start with fw-", d.Object.GetName())
	}
	if d.Object.GetLabels()["vpc.rovs.ibm.com/managed-by"] != "firewall" {
		t.Errorf("missing the ownership label: %v", d.Object.GetLabels())
	}
	if d.Object.GetAnnotations()["k8s.v1.cni.cncf.io/policy-for"] != "a/vlan250" {
		t.Errorf("policy-for = %q, want a/vlan250", d.Object.GetAnnotations()["k8s.v1.cni.cncf.io/policy-for"])
	}

	spec := specOf(t, d)
	if len(spec.PolicyTypes) != 2 {
		// default deny blocks both directions for db1; out has no allow rule at all
		t.Errorf("policyTypes = %v, want Ingress and Egress (a Default deny covers both)", spec.PolicyTypes)
	}
	if len(spec.Ingress) != 1 || !reflect.DeepEqual(cidrsOf(spec.Ingress[0]), []string{"10.0.0.5/32", "10.0.0.6/32"}) {
		t.Fatalf("ingress = %+v, want web1 and web2 only (web3 is on another network)", spec.Ingress)
	}
	if p := spec.Ingress[0].Ports; len(p) != 1 || p[0].Port.IntVal != 5432 || *p[0].Protocol != "TCP" {
		t.Errorf("ports = %+v, want TCP 5432", p)
	}
	if len(spec.Egress) != 0 {
		t.Errorf("egress = %+v, want none: nothing is allowed out", spec.Egress)
	}
	req := spec.PodSelector.MatchExpressions
	if len(req) != 1 || req[0].Key != "kubevirt.io/domain" || string(req[0].Operator) != "In" || !reflect.DeepEqual(req[0].Values, []string{"db1"}) {
		t.Errorf("podSelector = %+v, want kubevirt.io/domain In [db1]", spec.PodSelector)
	}
	if !reflect.DeepEqual(d.Targets, []Target{{Namespace: "a", VMName: "db1", Network: "vlan250"}}) {
		t.Errorf("targets = %+v", d.Targets)
	}
	// The Default policy has no rules, so only the rule above is behind this object.
	if !reflect.DeepEqual(d.Rules, []string{"app/web-to-db"}) {
		t.Errorf("rules = %v, want [app/web-to-db]", d.Rules)
	}
}

func TestCompile_DenyInsideAllowUsesFlattenedCIDRs(t *testing.T) {
	vms, groups := world()
	deny := v1alpha1.FWRule{Name: "no-web1", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{CIDR: "10.0.0.5/32"}}}
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			deny, allowRule("net", "in", []v1alpha1.FWPeer{{CIDR: "10.0.0.0/28"}})),
		denyAll("d", "db"),
	}, groups, WorkloadsFromVPCVMs(vms))
	spec := specOf(t, got[0])
	want := mustSet(t, "10.0.0.0/28").Subtract(mustSet(t, "10.0.0.5/32")).CIDRs()
	if len(spec.Ingress) != 1 || !reflect.DeepEqual(cidrsOf(spec.Ingress[0]), sortedCopy(want)) {
		t.Errorf("ingress = %+v, want /28 without .5 (%v)", spec.Ingress, want)
	}
	if len(spec.Ingress[0].Ports) != 0 {
		t.Errorf("an all-protocols allow must carry no port list, got %+v", spec.Ingress[0].Ports)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestCompile_TargetsWithSameSpecShareOneMNP(t *testing.T) {
	vms, groups := world()
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("from-db", "in", []v1alpha1.FWPeer{{Group: "db"}})),
		denyAll("d", "web"),
	}, groups, WorkloadsFromVPCVMs(vms))
	// web1 and web2 are on vlan250 and see the same db peer, so they share one MNP.
	// web3 is on vlan251 where db1 is not, so it has a different (empty) allow set.
	if len(got) != 2 {
		t.Fatalf("want 2 MNPs (vlan250 pair, vlan251 single), got %d", len(got))
	}
	var pair Desired
	for _, d := range got {
		if len(d.Targets) == 2 {
			pair = d
		}
	}
	vals := specOf(t, pair).PodSelector.MatchExpressions[0].Values
	if !reflect.DeepEqual(vals, []string{"web1", "web2"}) {
		t.Errorf("shared MNP selects %v, want web1 and web2", vals)
	}
}

func TestCompile_NoApplicableRulesAndDefaultAllowMakesNoObject(t *testing.T) {
	vms, groups := world()
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			allowRule("x", "in", []v1alpha1.FWPeer{{Group: "web"}})),
	}, groups, WorkloadsFromVPCVMs(vms))
	if len(got) != 0 {
		t.Errorf("with no Default deny and only allow rules nothing is restricted, got %d objects", len(got))
	}
}

func TestCompile_DefaultDenyAloneIsolatesTheVM(t *testing.T) {
	vms, groups := world()
	got := Compile([]v1alpha1.FirewallPolicy{denyAll("d", "db")}, groups, WorkloadsFromVPCVMs(vms))
	if len(got) != 1 {
		t.Fatalf("got %d objects, want 1", len(got))
	}
	spec := specOf(t, got[0])
	if len(spec.PolicyTypes) != 2 || len(spec.Ingress) != 0 || len(spec.Egress) != 0 {
		t.Errorf("a default deny with no rules must be an empty policy for both directions, got %+v", spec)
	}
}

// On a LocalNet port, OVN tracks connections only for a direction that has an
// allow rule. A policy that only denies one direction drops the replies to the
// other direction's traffic (seen live on a managed cluster). So an
// open direction is written as "allow all", never left out.
func TestCompile_OpenOutboundIsWrittenWhenInboundIsDenied(t *testing.T) {
	vms, groups := world()
	out := v1alpha1.FWRule{Name: "out", Action: "allow", Direction: "out", Peers: []v1alpha1.FWPeer{{Any: true}}}
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"}, out),
		denyAll("d", "db"),
	}, groups, WorkloadsFromVPCVMs(vms))
	if len(got) != 1 {
		t.Fatalf("got %d objects, want 1", len(got))
	}
	spec := specOf(t, got[0])
	if len(spec.PolicyTypes) != 2 || len(spec.Ingress) != 0 {
		t.Errorf("want inbound denied: policyTypes %v, ingress %+v", spec.PolicyTypes, spec.Ingress)
	}
	if !reflect.DeepEqual(spec.Egress, []networkingv1.NetworkPolicyEgressRule{{}}) {
		t.Errorf("egress = %+v, want one allow-all rule", spec.Egress)
	}
}

func TestCompile_OpenInboundIsWrittenWhenOutboundIsDenied(t *testing.T) {
	vms, groups := world()
	deny := v1alpha1.FWRule{Name: "no-out", Action: "deny", Direction: "out", Peers: []v1alpha1.FWPeer{{Any: true}}}
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"}, deny),
	}, groups, WorkloadsFromVPCVMs(vms))
	if len(got) != 1 {
		t.Fatalf("got %d objects, want 1", len(got))
	}
	spec := specOf(t, got[0])
	if len(spec.PolicyTypes) != 2 || len(spec.Egress) != 0 {
		t.Errorf("want outbound denied: policyTypes %v, egress %+v", spec.PolicyTypes, spec.Egress)
	}
	if !reflect.DeepEqual(spec.Ingress, []networkingv1.NetworkPolicyIngressRule{{}}) {
		t.Errorf("ingress = %+v, want one allow-all rule", spec.Ingress)
	}
}

func TestCompile_NeverEmitsSelectorPeers(t *testing.T) {
	vms, groups := world()
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			allowRule("a", "both", []v1alpha1.FWPeer{{Group: "web"}, {CIDR: "192.168.0.0/24"}})),
		denyAll("d", "db"),
	}, groups, WorkloadsFromVPCVMs(vms))
	if len(got) != 1 {
		t.Fatalf("want one MNP, got %d", len(got))
	}
	spec := specOf(t, got[0])
	check := func(peers []networkingv1.NetworkPolicyPeer) {
		for _, p := range peers {
			if p.PodSelector != nil || p.NamespaceSelector != nil || p.IPBlock == nil {
				t.Errorf("LocalNet accepts ipBlock peers only, got %+v", p)
			}
		}
	}
	for _, r := range spec.Ingress {
		check(r.From)
	}
	for _, r := range spec.Egress {
		check(r.To)
	}
}

func TestCompile_AllowEverythingFromEverywhereNeedsNoObject(t *testing.T) {
	vms, groups := world()
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			allowRule("open", "both", []v1alpha1.FWPeer{{Any: true}})),
		denyAll("d", "db"),
	}, groups, WorkloadsFromVPCVMs(vms))
	if len(got) != 0 {
		t.Errorf("allow-all in both directions restricts nothing, got %d objects", len(got))
	}
}

func TestCompile_PendingPeerIsLeftOut(t *testing.T) {
	vms, _ := world()
	vms[1].Status.Networks[0].IP = "" // web2 has no address yet
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"tier": "web"}), group("db", map[string]string{"tier": "db"}),
	}, WorkloadsFromVPCVMs(vms))
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"},
			allowRule("a", "in", []v1alpha1.FWPeer{{Group: "web"}})),
		denyAll("d", "db"),
	}, groups, WorkloadsFromVPCVMs(vms))
	spec := specOf(t, got[0])
	if len(spec.Ingress) != 1 || !reflect.DeepEqual(cidrsOf(spec.Ingress[0]), []string{"10.0.0.5/32"}) {
		t.Errorf("ingress = %+v, want only web1: a pending member must never become 0.0.0.0/0 or an empty block", spec.Ingress)
	}
}

func TestCompile_DisabledRuleAndSuspendedPolicyAreIgnored(t *testing.T) {
	vms, groups := world()
	off := allowRule("off", "in", []v1alpha1.FWPeer{{Group: "web"}})
	off.Disabled = true
	suspended := rulePolicy("s", v1alpha1.FWCategoryApplication, 2, []string{"db"},
		allowRule("x", "in", []v1alpha1.FWPeer{{CIDR: "172.16.0.0/24"}}))
	suspended.Spec.Suspended = true
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db"}, off),
		suspended,
		denyAll("d", "db"),
	}, groups, WorkloadsFromVPCVMs(vms))
	spec := specOf(t, got[0])
	if len(spec.Ingress) != 0 {
		t.Errorf("ingress = %+v, want none: the only allow is disabled and the other policy is suspended", spec.Ingress)
	}
}

func TestCompile_OutputIsStable(t *testing.T) {
	vms, groups := world()
	policies := []v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryApplication, 1, []string{"db", "web"},
			allowRule("a", "both", []v1alpha1.FWPeer{{Group: "web"}, {Group: "db"}})),
		denyAll("d", "db", "web"),
	}
	render := func() string {
		var out []string
		for _, d := range Compile(policies, groups, WorkloadsFromVPCVMs(vms)) {
			raw, _ := json.Marshal(d.Object.Object)
			out = append(out, string(raw))
		}
		return strings.Join(out, "\n")
	}
	want := render()
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 20; i++ {
		rng.Shuffle(len(vms), func(a, b int) { vms[a], vms[b] = vms[b], vms[a] })
		groups = ResolveGroups([]v1alpha1.WorkloadGroup{
			group("web", map[string]string{"tier": "web"}), group("db", map[string]string{"tier": "db"}),
		}, WorkloadsFromVPCVMs(vms))
		if got := render(); got != want {
			t.Fatalf("output changed with input order:\n%s\n---\n%s", want, got)
		}
	}
}

// Two Default policies can apply to one VM. The safe reading is that any
// deny wins, whatever the order, so a later "allow" cannot reopen what an
// earlier "deny" closed.
func TestCompile_AnyApplicableDefaultDenyWins(t *testing.T) {
	vms, groups := world()
	deny := denyAll("deny", "db")
	allowAll := rulePolicy("allow", v1alpha1.FWCategoryDefault, 1, []string{"db"})
	allowAll.Spec.DefaultAction = "allow"

	for name, ps := range map[string][]v1alpha1.FirewallPolicy{
		"deny then allow": {deny, allowAll},
		"allow then deny": {func() v1alpha1.FirewallPolicy { a := allowAll; a.Spec.Sequence = 0; return a }(), func() v1alpha1.FirewallPolicy { d := deny; d.Spec.Sequence = 1; return d }()},
	} {
		got := Compile(ps, groups, WorkloadsFromVPCVMs(vms))
		if len(got) != 1 {
			t.Errorf("%s: want db1 isolated by one MNP, got %d objects", name, len(got))
		}
	}
}

func TestEmptyPeers_NamesWhereARuleHasNobodyToTalkTo(t *testing.T) {
	vms, groups := world()
	deny := v1alpha1.FWRule{Name: "block", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{Group: "ghosts"}}}
	groups["ghosts"] = Resolved{} // matches nothing
	crossNet := allowRule("cross", "in", []v1alpha1.FWPeer{{Group: "web"}})
	fine := allowRule("fine", "in", []v1alpha1.FWPeer{{Group: "db"}, {Any: true}})

	// web3 is on vlan251; db1 on vlan250. A rule for web3 whose peers are db1 has nobody on vlan251.
	got := EmptyPeers([]v1alpha1.FirewallPolicy{
		rulePolicy("p", v1alpha1.FWCategoryEmergency, 1, []string{"db"}, deny, crossNet),
		rulePolicy("q", v1alpha1.FWCategoryApplication, 1, []string{"web"}, fine,
			allowRule("db-only", "in", []v1alpha1.FWPeer{{Group: "db"}})),
	}, groups)

	if want := []string{"a/vlan250"}; !reflect.DeepEqual(got["p/block"], want) {
		t.Errorf("p/block = %v, want %v", got["p/block"], want)
	}
	if _, ok := got["p/cross"]; ok {
		t.Errorf("web1 and web2 are on vlan250 with db1, so p/cross has peers there: %v", got["p/cross"])
	}
	if _, ok := got["q/fine"]; ok {
		t.Errorf("a rule with an any peer is never empty: %v", got["q/fine"])
	}
	if want := []string{"a/vlan251"}; !reflect.DeepEqual(got["q/db-only"], want) {
		t.Errorf("q/db-only = %v, want %v (web3 is on vlan251, db1 is not)", got["q/db-only"], want)
	}
	_ = vms
}
