package firewall

import (
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func vvm(ns, name string, labels map[string]string, nets ...[2]string) v1alpha1.VPCVirtualMachine {
	// nets are {cudn, ip}; the logical network name is "n<i>".
	v := v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels, UID: vvmUID(ns, name)}}
	v.Status.VirtualMachineName = name
	for i, n := range nets {
		logical := "n" + string(rune('0'+i))
		v.Spec.Networks = append(v.Spec.Networks, v1alpha1.VPCVMNetwork{Name: logical, CUDNRef: n[0]})
		v.Status.Networks = append(v.Status.Networks, v1alpha1.VPCVMNetworkStatus{Name: logical, IP: n[1]})
	}
	return v
}

func group(name string, sel map[string]string, mutate ...func(*v1alpha1.WorkloadGroup)) v1alpha1.WorkloadGroup {
	g := v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if sel != nil {
		g.Spec.Selector = &metav1.LabelSelector{MatchLabels: sel}
	}
	for _, m := range mutate {
		m(&g)
	}
	return g
}

func TestResolveGroups_LabelSelectorNamespacesNetworks(t *testing.T) {
	vms := []v1alpha1.VPCVirtualMachine{
		vvm("a", "web1", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"}),
		vvm("a", "web2", map[string]string{"tier": "web"}, [2]string{"vlan251", "10.0.1.5"}),
		vvm("b", "web3", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.6"}),
		vvm("a", "db1", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"}),
	}
	got := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web-all", map[string]string{"tier": "web"}),
		group("web-a-250", map[string]string{"tier": "web"}, func(g *v1alpha1.WorkloadGroup) {
			g.Spec.Namespaces = []string{"a"}
			g.Spec.Networks = []string{"vlan250"}
		}),
	}, WorkloadsFromVPCVMs(vms))

	if n := len(got["web-all"].Members); n != 3 {
		t.Errorf("web-all has %d members, want 3: %+v", n, got["web-all"].Members)
	}
	m := got["web-a-250"].Members
	if len(m) != 1 || m[0].VM != "web1" || m[0].Namespace != "a" || m[0].Network != "vlan250" || m[0].IP != "10.0.0.5" || m[0].Pending {
		t.Errorf("web-a-250 = %+v, want only web1 on vlan250", m)
	}
}

func TestResolveGroups_NilSelectorSelectsNothing(t *testing.T) {
	vms := []v1alpha1.VPCVirtualMachine{vvm("a", "web1", map[string]string{"tier": "web"}, [2]string{"vlan250", "10.0.0.5"})}
	got := ResolveGroups([]v1alpha1.WorkloadGroup{group("empty", nil)}, WorkloadsFromVPCVMs(vms))
	if len(got["empty"].Members) != 0 {
		t.Errorf("a group with no selector must have no VM members, got %+v", got["empty"].Members)
	}
}

func TestResolveGroups_NoIPIsPendingNotZero(t *testing.T) {
	vms := []v1alpha1.VPCVirtualMachine{vvm("a", "web1", map[string]string{"tier": "web"}, [2]string{"vlan250", ""})}
	got := ResolveGroups([]v1alpha1.WorkloadGroup{group("web", map[string]string{"tier": "web"})}, WorkloadsFromVPCVMs(vms))
	m := got["web"].Members
	if len(m) != 1 || !m[0].Pending || m[0].IP != "" {
		t.Errorf("a VM with no address must be a pending member with no IP, got %+v", m)
	}
}

func TestResolveGroups_KeepsCIDRs(t *testing.T) {
	got := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("ext", nil, func(g *v1alpha1.WorkloadGroup) { g.Spec.CIDRs = []string{"192.168.0.0/24"} }),
	}, nil)
	if c := got["ext"].CIDRs; len(c) != 1 || c[0] != "192.168.0.0/24" {
		t.Errorf("CIDRs = %v", c)
	}
}

func policy(name, category string, seq int32, created time.Time) v1alpha1.FirewallPolicy {
	return v1alpha1.FirewallPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(created)},
		Spec:       v1alpha1.FirewallPolicySpec{Category: category, Sequence: seq},
	}
}

func names(ps []v1alpha1.FirewallPolicy) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return strings.Join(out, ",")
}

func TestOrderPolicies_CategoryThenSequence(t *testing.T) {
	now := time.Now()
	ordered, conflicts := OrderPolicies([]v1alpha1.FirewallPolicy{
		policy("default", v1alpha1.FWCategoryDefault, 0, now),
		policy("app-2", v1alpha1.FWCategoryApplication, 2, now),
		policy("emergency", v1alpha1.FWCategoryEmergency, 9, now),
		policy("app-1", v1alpha1.FWCategoryApplication, 1, now),
		policy("env", v1alpha1.FWCategoryEnvironment, 5, now),
		policy("infra", v1alpha1.FWCategoryInfrastructure, 0, now),
	})
	if got, want := names(ordered), "emergency,infra,env,app-1,app-2,default"; got != want {
		t.Errorf("order = %s, want %s", got, want)
	}
	if len(conflicts) != 0 {
		t.Errorf("unexpected conflicts %v", conflicts)
	}
}

func TestOrderPolicies_SameSequenceOlderWins(t *testing.T) {
	old, young := time.Now().Add(-time.Hour), time.Now()
	ordered, conflicts := OrderPolicies([]v1alpha1.FirewallPolicy{
		policy("newer", v1alpha1.FWCategoryApplication, 1, young),
		policy("older", v1alpha1.FWCategoryApplication, 1, old),
	})
	if names(ordered) != "older" {
		t.Errorf("ordered = %s, want only the older policy", names(ordered))
	}
	if msg := conflicts["newer"]; !strings.Contains(msg, "older") {
		t.Errorf("conflict for newer = %q, want it to name the older policy", msg)
	}
}

func resolved() map[string]Resolved {
	return map[string]Resolved{"web": {}, "db": {}}
}

func validPolicy() v1alpha1.FirewallPolicy {
	p := policy("p", v1alpha1.FWCategoryApplication, 1, time.Now())
	p.Spec.AppliedTo = []string{"db"}
	p.Spec.Rules = []v1alpha1.FWRule{{
		Name: "web-to-db", Action: "allow", Direction: "in",
		Peers: []v1alpha1.FWPeer{{Group: "web"}},
	}}
	return p
}

func TestValidatePolicy_AcceptsAValidPolicy(t *testing.T) {
	if err := ValidatePolicy(validPolicy(), resolved()); err != nil {
		t.Errorf("a valid policy was refused: %v", err)
	}
}

func TestValidatePolicy_EmptyAppliedToIsInvalid(t *testing.T) {
	p := validPolicy()
	p.Spec.AppliedTo = nil
	if err := ValidatePolicy(p, resolved()); err == nil || !strings.Contains(err.Error(), "appliedTo") {
		t.Errorf("error = %v, want one that names appliedTo", err)
	}
}

func TestValidatePolicy_UnknownGroupIsInvalid(t *testing.T) {
	p := validPolicy()
	p.Spec.AppliedTo = []string{"nope"}
	if err := ValidatePolicy(p, resolved()); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("appliedTo unknown group: error = %v", err)
	}
	p = validPolicy()
	p.Spec.Rules[0].Peers = []v1alpha1.FWPeer{{Group: "ghost"}}
	if err := ValidatePolicy(p, resolved()); err == nil || !strings.Contains(err.Error(), `"ghost"`) {
		t.Errorf("peer unknown group: error = %v", err)
	}
}

func TestValidatePolicy_IPv6PeerIsInvalid(t *testing.T) {
	p := validPolicy()
	p.Spec.Rules[0].Peers = []v1alpha1.FWPeer{{CIDR: "fd00::/8"}}
	if err := ValidatePolicy(p, resolved()); err == nil || !strings.Contains(err.Error(), "is not an IPv4 CIDR") {
		t.Errorf("error = %v, want the IPv4 message", err)
	}
}

func TestValidatePolicy_PeerMustSetExactlyOne(t *testing.T) {
	for name, peer := range map[string]v1alpha1.FWPeer{
		"none": {},
		"two":  {Group: "web", Any: true},
	} {
		p := validPolicy()
		p.Spec.Rules[0].Peers = []v1alpha1.FWPeer{peer}
		if err := ValidatePolicy(p, resolved()); err == nil || !strings.Contains(err.Error(), "exactly one") {
			t.Errorf("%s: error = %v, want 'exactly one'", name, err)
		}
	}
}

func TestValidatePolicy_DuplicateRuleNameIsInvalid(t *testing.T) {
	p := validPolicy()
	p.Spec.Rules = append(p.Spec.Rules, p.Spec.Rules[0])
	if err := ValidatePolicy(p, resolved()); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("error = %v, want a duplicate-name message", err)
	}
}

func TestResolveGroups_BadCIDRMarksTheGroupInvalid(t *testing.T) {
	for _, bad := range []string{"10.0.0.0/33", "fd00::/8", "banana", "10.0.0.5"} {
		got := ResolveGroups([]v1alpha1.WorkloadGroup{
			group("ext", nil, func(g *v1alpha1.WorkloadGroup) { g.Spec.CIDRs = []string{"192.168.0.0/24", bad} }),
		}, nil)
		if got["ext"].Invalid == nil || !strings.Contains(got["ext"].Invalid.Error(), "is not an IPv4 CIDR") {
			t.Errorf("cidr %q: Invalid = %v, want the IPv4 message", bad, got["ext"].Invalid)
		}
	}
	good := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("ext", nil, func(g *v1alpha1.WorkloadGroup) { g.Spec.CIDRs = []string{"192.168.0.0/24"} }),
	}, nil)
	if good["ext"].Invalid != nil {
		t.Errorf("a valid group was marked invalid: %v", good["ext"].Invalid)
	}
}

// A deny that names a bad address must not quietly do nothing: the policy that
// uses the group is refused instead.
func TestValidatePolicy_PolicyUsingAnInvalidGroupIsInvalid(t *testing.T) {
	groups := resolved()
	groups["ext"] = Resolved{Invalid: errBadGroup}

	p := validPolicy()
	p.Spec.Rules[0].Peers = []v1alpha1.FWPeer{{Group: "ext"}}
	if err := ValidatePolicy(p, groups); err == nil || !strings.Contains(err.Error(), `"ext"`) {
		t.Errorf("peer group invalid: error = %v", err)
	}

	p = validPolicy()
	p.Spec.AppliedTo = []string{"ext"}
	if err := ValidatePolicy(p, groups); err == nil || !strings.Contains(err.Error(), `"ext"`) {
		t.Errorf("appliedTo group invalid: error = %v", err)
	}
}

var errBadGroup = errors.New(`"banana" is not an IPv4 CIDR`)

func TestValidatePolicy_ReversedPortRangeIsInvalid(t *testing.T) {
	// A range the wrong way round matches nothing, so a deny with one would do nothing.
	end := int32(80)
	p := validPolicy()
	p.Spec.Rules[0].Services = []v1alpha1.FWService{{Protocol: "TCP", Port: 443, EndPort: &end}}
	if err := ValidatePolicy(p, resolved()); err == nil || !strings.Contains(err.Error(), "endPort") {
		t.Errorf("error = %v, want one that names endPort", err)
	}
	end = 443
	if err := ValidatePolicy(p, resolved()); err != nil {
		t.Errorf("a single-port range must be fine: %v", err)
	}
}

// A selector the API server's schema lets through but that cannot be parsed
// (an In with no values) must not quietly become "no members": a deny peer or
// appliedTo built on it would do nothing and say nothing.
func TestResolveGroups_UnparsableSelectorMarksTheGroupInvalid(t *testing.T) {
	g := group("bad", nil)
	g.Spec.Selector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		{Key: "tier", Operator: metav1.LabelSelectorOpIn},
	}}
	got := ResolveGroups([]v1alpha1.WorkloadGroup{g}, nil)
	if got["bad"].Invalid == nil || !strings.Contains(got["bad"].Invalid.Error(), "selector") {
		t.Errorf("Invalid = %v, want an error that names the selector", got["bad"].Invalid)
	}
}
