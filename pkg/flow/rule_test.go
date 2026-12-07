package flow

import (
	"net/netip"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// rulePlan: db1 on vlan250 accepts TCP 5432 from the web group and denies the rest.
func rulePlan() firewall.Plan {
	vm := func(name, tier, ip string) v1alpha1.VPCVirtualMachine {
		v := v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name, Labels: map[string]string{"tier": tier}}}
		v.Status.VirtualMachineName = name
		v.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "vlan250"}}
		v.Status.Networks = []v1alpha1.VPCVMNetworkStatus{{Name: "n0", IP: ip}}
		return v
	}
	vms := []v1alpha1.VPCVirtualMachine{vm("web1", "web", "10.0.0.5"), vm("db1", "db", "10.0.0.9")}
	grp := func(name, tier string) v1alpha1.WorkloadGroup {
		g := v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: name}}
		g.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"tier": tier}}
		return g
	}
	pol := func(name, category string, seq int32) v1alpha1.FirewallPolicy {
		return v1alpha1.FirewallPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(time.Unix(1700000000, 0))},
			Spec:       v1alpha1.FirewallPolicySpec{Category: category, Sequence: seq, AppliedTo: []string{"db"}},
		}
	}
	app := pol("app", v1alpha1.FWCategoryApplication, 1)
	app.Spec.Rules = []v1alpha1.FWRule{{Name: "web-to-db", Action: "allow", Direction: "in",
		Peers: []v1alpha1.FWPeer{{Group: "web"}}, Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 5432}}}}
	def := pol("default-deny", v1alpha1.FWCategoryDefault, 0)
	def.Spec.DefaultAction, def.Spec.Acknowledge = "deny", true
	return firewall.NewPlan([]v1alpha1.WorkloadGroup{grp("web", "web"), grp("db", "db")},
		[]v1alpha1.FirewallPolicy{app, def}, firewall.WorkloadsFromVPCVMs(vms))
}

func ruleRow(vm string, port uint16, init Initiator) Row {
	return Row{
		Minute: t0, VM: VMRef{Namespace: "a", Name: vm, Network: "a/vlan250"},
		Peer: netip.MustParseAddr("10.0.0.5"), ServicePort: port, Proto: 6, Initiator: init,
	}
}

func TestPlanResolver_NamesTheRuleThatDecidesARow(t *testing.T) {
	p := rulePlan()
	res := PlanResolver(func() (firewall.Plan, bool) { return p, true })
	rule, allowed := res(ruleRow("db1", 5432, InitiatorPeer))
	if rule != "app/web-to-db" || allowed == nil || !*allowed {
		t.Errorf("allowed row: rule=%q allowed=%v", rule, allowed)
	}
	rule, allowed = res(ruleRow("db1", 22, InitiatorPeer))
	if rule != "default deny" || allowed == nil || *allowed {
		t.Errorf("denied row: rule=%q allowed=%v", rule, allowed)
	}
}

func TestPlanResolver_LeavesOutAVMNoPolicyGoverns(t *testing.T) {
	p := rulePlan()
	res := PlanResolver(func() (firewall.Plan, bool) { return p, true })
	if rule, allowed := res(ruleRow("nope", 22, InitiatorPeer)); rule != "" || allowed != nil {
		t.Errorf("rule=%q allowed=%v, want none", rule, allowed)
	}
}

func TestPlanResolver_LeavesOutEverythingWhenThereIsNoPlanYet(t *testing.T) {
	res := PlanResolver(func() (firewall.Plan, bool) { return firewall.Plan{}, false })
	if rule, allowed := res(ruleRow("db1", 5432, InitiatorPeer)); rule != "" || allowed != nil {
		t.Errorf("rule=%q allowed=%v, want none", rule, allowed)
	}
}

func TestPlanResolver_UsesTheVMsOutboundRulesWhenTheVMStartedIt(t *testing.T) {
	p := rulePlan()
	res := PlanResolver(func() (firewall.Plan, bool) { return p, true })
	// db1 opened the conversation: outbound rules decide, and the default
	// deny closes outbound too.
	rule, allowed := res(ruleRow("db1", 443, InitiatorVM))
	if rule != "default deny" || allowed == nil || *allowed {
		t.Errorf("rule=%q allowed=%v", rule, allowed)
	}
}

func TestPlanResolver_IgnoresProtocolsItCannotName(t *testing.T) {
	p := rulePlan()
	res := PlanResolver(func() (firewall.Plan, bool) { return p, true })
	r := ruleRow("db1", 5432, InitiatorPeer)
	r.Proto = 47
	if rule, allowed := res(r); rule != "" || allowed != nil {
		t.Errorf("rule=%q allowed=%v, want none", rule, allowed)
	}
}

func TestPlanResolver_ARuleThatIsNotEnforcedGivesNoVerdict(t *testing.T) {
	p := rulePlan()
	for i := range p.Valid {
		if p.Valid[i].Name == "app" {
			p.Valid[i].Status.Rules = []v1alpha1.FWRuleStatus{{Name: "web-to-db", Layers: []v1alpha1.FWLayerStatus{
				{Layer: v1alpha1.FWLayerOVN, State: v1alpha1.FWStateNotEnforceable, Reason: "off"}}}}
		}
	}
	res := PlanResolver(func() (firewall.Plan, bool) { return p, true })
	rule, allowed := res(ruleRow("db1", 5432, InitiatorPeer))
	if rule != "app/web-to-db (not enforced)" || allowed != nil {
		t.Errorf("rule=%q allowed=%v", rule, allowed)
	}
}

func TestPlanResolver_ADefaultDenyThatIsNotEnforcedGivesNoVerdict(t *testing.T) {
	p := rulePlan()
	for i := range p.Valid {
		if p.Valid[i].Name == "default-deny" {
			p.Valid[i].Status.DefaultAction = &v1alpha1.FWLayerStatus{Layer: v1alpha1.FWLayerOVN,
				State: v1alpha1.FWStateNotEnforceable, Reason: "off"}
		}
	}
	res := PlanResolver(func() (firewall.Plan, bool) { return p, true })
	rule, allowed := res(ruleRow("db1", 22, InitiatorPeer))
	if rule != "default deny (not enforced)" || allowed != nil {
		t.Errorf("rule=%q allowed=%v", rule, allowed)
	}
}
