package loadbalancer

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func vni(ns, name string, sgs ...string) *v1alpha1.VirtualNetworkInterface {
	return &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       v1alpha1.VNISpec{SecurityGroupIDs: sgs},
	}
}

func tcpIn(port int64, cidr string) vpc.SecurityGroupRule {
	return vpc.SecurityGroupRule{Direction: "inbound", Protocol: "tcp", PortMin: &port, PortMax: &port, Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: cidr}}
}

// reachRig is world with a/web, whose members web-1 and web-2 have their
// interfaces in sg-vm, which holds rules. It runs until Ready.
func reachRig(t *testing.T, extra []client.Object, rules ...vpc.SecurityGroupRule) rig {
	t.Helper()
	objs := append(world(), vlb("a", "web"), vni("a", "web-1-n0", "sg-vm"), vni("a", "web-2-n0", "sg-vm"))
	g := setup(t, append(objs, extra...)...)
	g.vpc.m.ListSecurityGroupRulesFn = func(_ context.Context, id string) ([]vpc.SecurityGroupRule, error) {
		if id == "sg-vm" {
			return rules, nil
		}
		return nil, nil
	}
	ready(t, g, "a", "web")
	return g
}

func reachable(t *testing.T, g rig) *metav1.Condition {
	t.Helper()
	c := meta.FindStatusCondition(g.get(t, "a", "web").Status.Conditions, v1alpha1.LBConditionMembersReachable)
	if c == nil {
		t.Fatal("no MembersReachable condition")
	}
	return c
}

func TestReach_SecurityGroupWithoutTheRuleIsReported(t *testing.T) {
	g := reachRig(t, nil, tcpIn(22, "0.0.0.0/0"))
	c := reachable(t, g)
	if c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "web-1: the security group sg-vm does not admit the load balancer on port 8080") {
		t.Errorf("condition = %s %q", c.Status, c.Message)
	}
}

func TestReach_FirewallDenyIsReported(t *testing.T) {
	g := reachRig(t, []client.Object{
		&v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: "web"},
			Spec: v1alpha1.WorkloadGroupSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}},
		&v1alpha1.FirewallPolicy{ObjectMeta: metav1.ObjectMeta{Name: "closed"},
			Spec: v1alpha1.FirewallPolicySpec{Category: v1alpha1.FWCategoryDefault, DefaultAction: "deny", Acknowledge: true, AppliedTo: []string{"web"}}},
	}, tcpIn(8080, "10.250.3.0/24"))
	c := reachable(t, g)
	if c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "web-1: the firewall does not admit the load balancer on port 8080") ||
		!strings.Contains(c.Message, "web-2:") {
		t.Errorf("condition = %s %q", c.Status, c.Message)
	}
}

func TestReach_AllGoodIsTrue(t *testing.T) {
	g := reachRig(t, nil, tcpIn(8080, "10.250.3.0/24"))
	if c := reachable(t, g); c.Status != metav1.ConditionTrue {
		t.Errorf("condition = %s %q", c.Status, c.Message)
	}
}

func TestReach_GroupRuleFromTheLoadBalancersGroupAdmits(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.SecurityGroupIDs = []string{"sg-lb"}
	objs := append(world(), lb, vni("a", "web-1-n0", "sg-vm"), vni("a", "web-2-n0", "sg-vm"))
	g := setup(t, objs...)
	g.vpc.m.ListSecurityGroupRulesFn = func(_ context.Context, id string) ([]vpc.SecurityGroupRule, error) {
		return []vpc.SecurityGroupRule{{Direction: "inbound", Protocol: "all", Remote: vpc.SecurityGroupRuleRemote{SecurityGroupID: "sg-lb"}}}, nil
	}
	ready(t, g, "a", "web")
	if c := reachable(t, g); c.Status != metav1.ConditionTrue {
		t.Errorf("condition = %s %q", c.Status, c.Message)
	}
}

func TestReach_NeverWritesSecurityGroupsOrPolicies(t *testing.T) {
	pol := &v1alpha1.FirewallPolicy{ObjectMeta: metav1.ObjectMeta{Name: "closed"},
		Spec: v1alpha1.FirewallPolicySpec{Category: v1alpha1.FWCategoryDefault, DefaultAction: "deny", Acknowledge: true, AppliedTo: []string{"web"}}}
	grp := &v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: v1alpha1.WorkloadGroupSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}}
	g := reachRig(t, []client.Object{pol, grp}, tcpIn(22, "0.0.0.0/0"))
	before := map[string]string{}
	for _, o := range []client.Object{&v1alpha1.FirewallPolicy{}, &v1alpha1.WorkloadGroup{}} {
		if err := g.c.Get(context.Background(), keyOf("", "closed"), o); err == nil {
			before["policy"] = o.GetResourceVersion()
		}
		if err := g.c.Get(context.Background(), keyOf("", "web"), o); err == nil {
			before["group"] = o.GetResourceVersion()
		}
	}
	g.reconcile(t, "a", "web")
	if c := reachable(t, g); c.Status != metav1.ConditionFalse {
		t.Fatalf("the report must still run: %s %q", c.Status, c.Message)
	}
	for _, call := range []string{"CreateSecurityGroupRule", "DeleteSecurityGroupRule", "CreateSecurityGroup", "DeleteSecurityGroup"} {
		if n := g.vpc.m.CallCount(call); n != 0 {
			t.Errorf("%s called %d times", call, n)
		}
	}
	p, w := &v1alpha1.FirewallPolicy{}, &v1alpha1.WorkloadGroup{}
	if err := g.c.Get(context.Background(), keyOf("", "closed"), p); err != nil {
		t.Fatal(err)
	}
	if err := g.c.Get(context.Background(), keyOf("", "web"), w); err != nil {
		t.Fatal(err)
	}
	if p.ResourceVersion != before["policy"] || w.ResourceVersion != before["group"] {
		t.Errorf("a firewall object was written: policy %s→%s, group %s→%s", before["policy"], p.ResourceVersion, before["group"], w.ResourceVersion)
	}
}
