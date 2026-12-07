package firewall

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	fw "github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	testCluster = "c1"
	testVPC     = "vpc-1"
	testRG      = "rg-1"
)

// fakeVPC is a small in-memory VPC that keeps security groups and records the order of writes.
type fakeVPC struct {
	m      *vpc.MockClient
	groups map[string]*vpc.SecurityGroup // by ID
	rules  map[string][]vpc.SecurityGroupRule
	ops    []string
	nextID int
	// deleteErr, when set, makes DeleteSecurityGroup fail (a group with targets).
	deleteErr error
	// listErr, when set, makes ListSecurityGroups fail.
	listErr error
	// quota, when set, is how many rules one group may hold, as the VPC counts them.
	quota int
}

func newFakeVPC() *fakeVPC {
	f := &fakeVPC{m: vpc.NewMockClient(), groups: map[string]*vpc.SecurityGroup{}, rules: map[string][]vpc.SecurityGroupRule{}}
	f.m.ListSecurityGroupsFn = func(_ context.Context, vpcID string) ([]vpc.SecurityGroup, error) {
		if f.listErr != nil {
			return nil, f.listErr
		}
		var out []vpc.SecurityGroup
		for _, g := range f.groups {
			if g.VPCID == vpcID {
				out = append(out, *g)
			}
		}
		return out, nil
	}
	f.m.ListSecurityGroupRulesFn = func(_ context.Context, id string) ([]vpc.SecurityGroupRule, error) {
		return append([]vpc.SecurityGroupRule(nil), f.rules[id]...), nil
	}
	f.m.CreateSecurityGroupFn = func(_ context.Context, o vpc.CreateSecurityGroupOptions) (*vpc.SecurityGroup, error) {
		f.nextID++
		id := fmt.Sprintf("sg-%d", f.nextID)
		f.groups[id] = &vpc.SecurityGroup{ID: id, Name: o.Name, VPCID: o.VPCID}
		for _, r := range o.Rules {
			f.nextID++
			r.ID = fmt.Sprintf("r-%d", f.nextID)
			f.rules[id] = append(f.rules[id], r)
		}
		f.ops = append(f.ops, fmt.Sprintf("create-group %s rules=%d rg=%s", o.Name, len(o.Rules), o.ResourceGroupID))
		return f.groups[id], nil
	}
	f.m.CreateSecurityGroupRuleFn = func(_ context.Context, id string, r vpc.SecurityGroupRule) (*vpc.SecurityGroupRule, error) {
		if f.quota > 0 && len(f.rules[id]) >= f.quota {
			return nil, fmt.Errorf("Creating a new security group rule will put the user over quota. Allocated: %d, Requested: 1, Quota: %d", len(f.rules[id]), f.quota)
		}
		f.nextID++
		r.ID = fmt.Sprintf("r-%d", f.nextID)
		f.rules[id] = append(f.rules[id], r)
		f.ops = append(f.ops, fmt.Sprintf("add-rule %s %s", f.groups[id].Name, vpc.SecurityGroupRuleKey(r)))
		return &r, nil
	}
	f.m.DeleteSecurityGroupRuleFn = func(_ context.Context, id, ruleID string) error {
		kept := f.rules[id][:0:0]
		for _, r := range f.rules[id] {
			if r.ID == ruleID {
				f.ops = append(f.ops, fmt.Sprintf("delete-rule %s %s", f.groups[id].Name, vpc.SecurityGroupRuleKey(r)))
				continue
			}
			kept = append(kept, r)
		}
		f.rules[id] = kept
		return nil
	}
	f.m.DeleteSecurityGroupFn = func(_ context.Context, id string) error {
		if f.deleteErr != nil {
			return f.deleteErr
		}
		f.ops = append(f.ops, "delete-group "+f.groups[id].Name)
		delete(f.groups, id)
		delete(f.rules, id)
		return nil
	}
	return f
}

// seed adds a group that already exists in the VPC.
func (f *fakeVPC) seed(name string, rules ...vpc.SecurityGroupRule) string {
	f.nextID++
	id := fmt.Sprintf("sg-%d", f.nextID)
	f.groups[id] = &vpc.SecurityGroup{ID: id, Name: name, VPCID: testVPC}
	for _, r := range rules {
		f.nextID++
		r.ID = fmt.Sprintf("r-%d", f.nextID)
		f.rules[id] = append(f.rules[id], r)
	}
	return id
}

func (f *fakeVPC) byName(name string) (*vpc.SecurityGroup, bool) {
	for _, g := range f.groups {
		if g.Name == name {
			return g, true
		}
	}
	return nil, false
}

func (f *fakeVPC) opIndex(prefix string) int {
	for i, op := range f.ops {
		if strings.HasPrefix(op, prefix) {
			return i
		}
	}
	return -1
}

func in(proto string, cidr string, port int64) vpc.SecurityGroupRule {
	r := vpc.SecurityGroupRule{Direction: "inbound", Protocol: proto, Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: cidr}}
	if proto == "tcp" || proto == "udp" {
		r.PortMin, r.PortMax = &port, &port
	}
	return r
}

func withVPC(g rig, f *fakeVPC) rig {
	g.r.VPC, g.r.VPCID, g.r.ResourceGroupID, g.r.ClusterID = f.m, testVPC, testRG, testCluster
	return g
}

// perimeterWorld: web1, web2 and db1 on vlan250. db1 takes TCP 5432 from the web group and the
// rule asks for the VPC layer; web1 and web2 take TCP 443 from anywhere. A default deny covers all three.
func perimeterWorld() []client.Object { return perimeterWorldOn("localnet") }

// cudn is a ClusterUserDefinedNetwork of the given topology, as OVN stores it.
func cudn(name, topology string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"spec": map[string]interface{}{"network": map[string]interface{}{"topology": topology}},
	}}
	u.SetAPIVersion("k8s.ovn.org/v1")
	u.SetKind("ClusterUserDefinedNetwork")
	u.SetName(name)
	return u
}

// perimeterWorldOn is perimeterWorld with vlan250 made a network of the given topology.
func perimeterWorldOn(topology string) []client.Object {
	toDB := pol("app", v1alpha1.FWCategoryApplication, 1, 0, []string{"db"}, v1alpha1.FWRule{
		Name: "web-to-db", Action: "allow", Direction: "in", Enforce: v1alpha1.FWEnforcePerimeter,
		Peers:    []v1alpha1.FWPeer{{Group: "web"}},
		Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 5432}},
	})
	front := pol("front", v1alpha1.FWCategoryApplication, 2, 0, []string{"web"}, v1alpha1.FWRule{
		Name: "https", Action: "allow", Direction: "in",
		Peers:    []v1alpha1.FWPeer{{Any: true}},
		Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 443}},
	})
	return append(baseObjects(), toDB, front, defaultDeny("default", "db", "web"), cudn("vlan250", topology))
}

// vnis gives every VM a network interface that carries the given security groups.
func vnis(sgs ...string) []client.Object {
	var out []client.Object
	for _, name := range []string{"web1", "web2", "db1"} {
		out = append(out, &v1alpha1.VirtualNetworkInterface{
			ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name + "-n0"},
			Spec:       v1alpha1.VNISpec{SubnetRef: "s", SecurityGroupIDs: sgs},
		})
	}
	return out
}

func groupName() string { return fw.PerimeterGroupName(testCluster, "vlan250") }

func vpcLayerOf(t *testing.T, p v1alpha1.FirewallPolicy, rule string) v1alpha1.FWLayerStatus {
	t.Helper()
	for _, r := range p.Status.Rules {
		if r.Name != rule {
			continue
		}
		for _, l := range r.Layers {
			if l.Layer == v1alpha1.FWLayerVPCSG {
				return l
			}
		}
		t.Fatalf("rule %s has no %s layer: %+v", rule, v1alpha1.FWLayerVPCSG, r.Layers)
	}
	t.Fatalf("no status for rule %s", rule)
	return v1alpha1.FWLayerStatus{}
}

func TestPerimeter_CreatesTheGroupWithItsRulesInOneCall(t *testing.T) {
	f := newFakeVPC()
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)

	sg, ok := f.byName(groupName())
	if !ok {
		t.Fatalf("security group %s was not created; ops = %v", groupName(), f.ops)
	}
	if f.opIndex("create-group "+groupName()+" rules=") != 0 || strings.Contains(f.ops[0], "rules=0") {
		t.Errorf("the group must be created with its rules, never empty; ops = %v", f.ops)
	}
	if !strings.HasSuffix(f.ops[0], "rg="+testRG) {
		t.Errorf("the group must go in the resource group: %s", f.ops[0])
	}
	keys := map[string]bool{}
	for _, r := range f.rules[sg.ID] {
		keys[vpc.SecurityGroupRuleKey(r)] = true
	}
	for _, want := range []vpc.SecurityGroupRule{in("tcp", "10.0.0.5/32", 5432), in("tcp", "10.0.0.6/32", 5432), in("tcp", "0.0.0.0/0", 443)} {
		if !keys[vpc.SecurityGroupRuleKey(want)] {
			t.Errorf("missing rule %s in %v", vpc.SecurityGroupRuleKey(want), keys)
		}
	}
}

func TestPerimeter_OVNStillAppliesWhenTheLayerIsOff(t *testing.T) {
	// No VPC access configured. The OVN layer must still be written.
	g := setup(t, interceptor.Funcs{}, perimeterWorld()...)
	g.reconcile(t)
	if len(g.mnps(t)) == 0 {
		t.Fatal("OVN objects must be written even when the VPC layer cannot run")
	}
	l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "not configured") {
		t.Errorf("VPC layer = %+v, want NotEnforceable: VPC access is not configured", l)
	}
}

func TestPerimeter_OVNStillAppliesWhenTheVPCFails(t *testing.T) {
	f := newFakeVPC()
	f.listErr = errors.New("vpc is down")
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	if _, err := g.r.Reconcile(context.Background(), ctrl.Request{}); err == nil {
		t.Error("a VPC failure must be returned so the pass is retried")
	}
	if len(g.mnps(t)) == 0 {
		t.Error("OVN objects must be written even when the VPC call fails")
	}
	l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "vpc is down") {
		t.Errorf("VPC layer = %+v, want Pending with the error", l)
	}
}

func TestPerimeter_ExistingGroupGainsRulesBeforeLosingRules(t *testing.T) {
	f := newFakeVPC()
	f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432), in("tcp", "198.51.100.7/32", 22))
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)

	add, del := f.opIndex("add-rule"), f.opIndex("delete-rule")
	if add < 0 || del < 0 {
		t.Fatalf("want rules added and the extra one removed; ops = %v", f.ops)
	}
	if add > del {
		t.Errorf("rules must be added before any is removed, so the group is never narrower than OVN; ops = %v", f.ops)
	}
	sg, _ := f.byName(groupName())
	for _, r := range f.rules[sg.ID] {
		if strings.Contains(r.Remote.CIDRBlock, "198.51.100.7") {
			t.Error("the rule that is no longer wanted must be removed")
		}
	}
}

func TestPerimeter_AGroupItDoesNotOwnIsNeverTouched(t *testing.T) {
	f := newFakeVPC()
	other := f.seed("rovs-other-cluster-fwsg-vlan250-abc123", in("tcp", "10.9.9.9/32", 22))
	foreign := f.seed("someones-sg", in("tcp", "10.8.8.8/32", 22))
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)

	for _, id := range []string{other, foreign} {
		if _, ok := f.groups[id]; !ok {
			t.Errorf("group %s was deleted", id)
		}
		if len(f.rules[id]) != 1 {
			t.Errorf("group %s rules were changed: %v", id, f.rules[id])
		}
	}
}

func TestPerimeter_OutboundRulesOfOurGroupAreLeftAlone(t *testing.T) {
	f := newFakeVPC()
	out := vpc.SecurityGroupRule{Direction: "outbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}
	id := f.seed(groupName(), out)
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)

	found := false
	for _, r := range f.rules[id] {
		if r.Direction == "outbound" {
			found = true
		}
	}
	if !found {
		t.Error("the VPC layer is inbound only; it must not remove outbound rules")
	}
}

func TestPerimeter_SecondPassChangesNothing(t *testing.T) {
	f := newFakeVPC()
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)
	before := len(f.ops)
	g.reconcile(t)
	if len(f.ops) != before {
		t.Errorf("an unchanged world must cause no VPC writes; extra ops = %v", f.ops[before:])
	}
}

func TestPerimeter_SwitchedOffOpensTheGroupThenDeletesIt(t *testing.T) {
	f := newFakeVPC()
	f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	// the same world, but no rule asks for the VPC layer any more
	objs := perimeterWorld()
	for _, o := range objs {
		if p, ok := o.(*v1alpha1.FirewallPolicy); ok && p.Name == "app" {
			p.Spec.Rules[0].Enforce = v1alpha1.FWEnforceAuto
		}
	}
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	open, del := f.opIndex("add-rule "+groupName()+" inbound|any"), f.opIndex("delete-group")
	if open < 0 || del < 0 || open > del {
		t.Errorf("a group that is no longer wanted must be opened before the delete is tried, because VMs may still use it; ops = %v", f.ops)
	}
}

func TestPerimeter_AGroupStillInUseStaysOpen(t *testing.T) {
	f := newFakeVPC()
	f.deleteErr = errors.New("security group has targets")
	id := f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	objs := perimeterWorld()
	for _, o := range objs {
		if p, ok := o.(*v1alpha1.FirewallPolicy); ok && p.Name == "app" {
			p.Spec.Rules[0].Enforce = v1alpha1.FWEnforceAuto
		}
	}
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t) // a group that cannot be deleted is not an error: the next pass tries again

	open := false
	for _, r := range f.rules[id] {
		if r.Direction == "inbound" && vpc.SecurityGroupRuleKey(r) == vpc.SecurityGroupRuleKey(in("all", "0.0.0.0/0", 0)) {
			open = true
		}
	}
	if !open {
		t.Errorf("a group that is kept must allow all inbound traffic: %v", f.rules[id])
	}
}

func TestPerimeter_StatusIsPendingAndNamesAVMThatLacksTheGroup(t *testing.T) {
	f := newFakeVPC()
	// db1 and web1 were created with the group; web2 was created before it existed.
	objs := append(perimeterWorld(), vnis()...) // no groups on any VNI yet
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t) // creates the group

	sg, _ := f.byName(groupName())
	for _, name := range []string{"web1-n0", "db1-n0"} {
		var vni v1alpha1.VirtualNetworkInterface
		if err := g.c.Get(context.Background(), client.ObjectKey{Namespace: "a", Name: name}, &vni); err != nil {
			t.Fatal(err)
		}
		vni.Spec.SecurityGroupIDs = []string{sg.ID}
		if err := g.c.Update(context.Background(), &vni); err != nil {
			t.Fatal(err)
		}
	}
	g.reconcile(t)

	l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStatePending {
		t.Fatalf("a VM without the group means the layer is not in force for it: %+v", l)
	}
	if !strings.Contains(l.Reason, "a/web2") || strings.Contains(l.Reason, "a/web1") || strings.Contains(l.Reason, "a/db1") {
		t.Errorf("reason must name only the VM that lacks the group, got %q", l.Reason)
	}
}

func TestPerimeter_StatusIsEnforcedWhenEveryVMHasTheGroup(t *testing.T) {
	f := newFakeVPC()
	sgID := f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	g := withVPC(setup(t, interceptor.Funcs{}, append(perimeterWorld(), vnis(sgID)...)...), f)
	g.reconcile(t)

	l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStateEnforced || len(l.Objects) != 1 || l.Objects[0] != groupName() {
		t.Errorf("VPC layer = %+v, want Enforced by %s", l, groupName())
	}
}

func TestPerimeter_OpenGroupIsNotEnforceableWithTheReason(t *testing.T) {
	f := newFakeVPC()
	// A VM with no policy shares the network, so the group has to allow everything.
	objs := append(perimeterWorld(), vm("a", "loose", map[string]string{"tier": "none"}, "vlan250", "10.0.0.20"))
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "a/loose") {
		t.Errorf("VPC layer = %+v, want NotEnforceable naming a/loose", l)
	}
	sg, _ := f.byName(groupName())
	var inbound []vpc.SecurityGroupRule
	for _, r := range f.rules[sg.ID] {
		if r.Direction == "inbound" {
			inbound = append(inbound, r)
		}
	}
	if len(inbound) != 1 || vpc.SecurityGroupRuleKey(inbound[0]) != vpc.SecurityGroupRuleKey(in("all", "0.0.0.0/0", 0)) {
		t.Errorf("an open group has one allow-all inbound rule, got %v", f.rules[sg.ID])
	}
}

func TestPerimeter_OutboundRuleIsNotEnforceableAtTheVPC(t *testing.T) {
	f := newFakeVPC()
	objs := perimeterWorld()
	for _, o := range objs {
		if p, ok := o.(*v1alpha1.FirewallPolicy); ok && p.Name == "app" {
			p.Spec.Rules = append(p.Spec.Rules, v1alpha1.FWRule{
				Name: "db-to-web", Action: "allow", Direction: "out", Enforce: v1alpha1.FWEnforcePerimeter,
				Peers: []v1alpha1.FWPeer{{Group: "web"}},
			})
		}
	}
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	l := vpcLayerOf(t, g.policy(t, "app"), "db-to-web")
	if l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "inbound") {
		t.Errorf("VPC layer = %+v, want NotEnforceable: inbound only", l)
	}
}

func TestPerimeter_RulesThatDoNotAskForTheLayerGetOnlyTheOVNLayer(t *testing.T) {
	f := newFakeVPC()
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)
	for _, r := range g.policy(t, "front").Status.Rules {
		if len(r.Layers) != 1 || r.Layers[0].Layer != v1alpha1.FWLayerOVN {
			t.Errorf("rule %s layers = %+v, want OVN only", r.Name, r.Layers)
		}
	}
}

// A typo in an edit must not open the VPC group. The invalid policy gives no rules to OVN,
// and the group would lose the same rules, but "no rules" here would mean "retire the group".
func TestPerimeter_AnInvalidPolicyKeepsTheGroupAsItWas(t *testing.T) {
	f := newFakeVPC()
	id := f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	objs := perimeterWorld()
	for _, o := range objs {
		if p, ok := o.(*v1alpha1.FirewallPolicy); ok && p.Name == "app" {
			p.Spec.AppliedTo = append(p.Spec.AppliedTo, "no-such-group")
		}
	}
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	if _, ok := f.groups[id]; !ok {
		t.Fatalf("the group was deleted; ops = %v", f.ops)
	}
	if i := f.opIndex("add-rule " + groupName() + " inbound|any"); i >= 0 {
		t.Errorf("the group was opened because a policy was invalid; ops = %v", f.ops)
	}
	if len(f.rules[id]) == 0 {
		t.Error("the group lost its rules")
	}
}

func TestPerimeter_AConflictingPolicyKeepsTheGroupAsItWas(t *testing.T) {
	f := newFakeVPC()
	id := f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	objs := perimeterWorld()
	for _, o := range objs {
		if p, ok := o.(*v1alpha1.FirewallPolicy); ok && p.Name == "app" {
			// the newer policy with the same category and sequence loses, and its rules are dropped
			p.CreationTimestamp = metav1.NewTime(epoch.Add(time.Hour))
		}
	}
	older := pol("older", v1alpha1.FWCategoryApplication, 1, 0, []string{"db"}, allow("x", "in", v1alpha1.FWPeer{Group: "web"}))
	g := withVPC(setup(t, interceptor.Funcs{}, append(objs, older)...), f)
	g.reconcile(t)

	if _, ok := f.groups[id]; !ok {
		t.Fatalf("the group was deleted; ops = %v", f.ops)
	}
	if i := f.opIndex("add-rule " + groupName() + " inbound|any"); i >= 0 {
		t.Errorf("the group was opened because a policy was in conflict; ops = %v", f.ops)
	}
}

func TestPerimeter_ASuspendedPolicyDoesRetireTheGroup(t *testing.T) {
	// Suspending is the admin saying "stop enforcing this", so the group is opened and deleted.
	f := newFakeVPC()
	f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	objs := perimeterWorld()
	for _, o := range objs {
		if p, ok := o.(*v1alpha1.FirewallPolicy); ok && p.Name == "app" {
			p.Spec.Suspended = true
		}
	}
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)
	if f.opIndex("delete-group") < 0 {
		t.Errorf("a suspended policy must retire its group; ops = %v", f.ops)
	}
}

// A deny rule is what keeps db1 and the web VMs restricted here. When its policy is faulty the rule
// vanishes from the pass, every VM looks unrestricted, and the compiled group is "open". That must
// not be written over a group that is restrictive.
func TestPerimeter_AFaultyPolicyNeverOpensAnExistingGroup(t *testing.T) {
	f := newFakeVPC()
	id := f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	both := []string{"db", "web"}
	asks := pol("asks", v1alpha1.FWCategoryApplication, 1, 0, both, v1alpha1.FWRule{
		Name: "office", Action: "allow", Direction: "in", Enforce: v1alpha1.FWEnforcePerimeter,
		Peers: []v1alpha1.FWPeer{{CIDR: "192.0.2.0/24"}},
	})
	faulty := pol("faulty", v1alpha1.FWCategoryEmergency, 1, 0, append([]string{"no-such-group"}, both...), v1alpha1.FWRule{
		Name: "block", Action: "deny", Direction: "in", Peers: []v1alpha1.FWPeer{{CIDR: "10.9.0.0/16"}},
	})
	g := withVPC(setup(t, interceptor.Funcs{}, append(baseObjects(), asks, faulty)...), f)
	g.reconcile(t)

	for _, r := range f.rules[id] {
		if vpc.SecurityGroupRuleKey(r) == vpc.SecurityGroupRuleKey(in("all", "0.0.0.0/0", 0)) {
			t.Errorf("the group was opened while a policy was faulty; ops = %v", f.ops)
		}
	}
}

func TestPerimeter_ANewGroupAllowsOutbound(t *testing.T) {
	// The API makes a group with no rules but the ones sent. A VM that carries only this group
	// would otherwise be unable to start any outbound traffic.
	f := newFakeVPC()
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)
	sg, _ := f.byName(groupName())
	found := false
	for _, r := range f.rules[sg.ID] {
		if r.Direction == "outbound" && vpc.SecurityGroupRuleKey(r) == vpc.SecurityGroupRuleKey(vpc.SecurityGroupRule{Direction: "outbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}) {
			found = true
		}
	}
	if !found {
		t.Errorf("the group needs an allow-all outbound rule; rules = %v", f.rules[sg.ID])
	}
}

func TestPerimeter_AnExistingGroupWithNoOutboundRuleGetsOne(t *testing.T) {
	f := newFakeVPC()
	id := f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)
	for _, r := range f.rules[id] {
		if r.Direction == "outbound" {
			return
		}
	}
	t.Errorf("no outbound rule was added; rules = %v", f.rules[id])
}

func TestPerimeter_NoVPCIDMeansTheLayerIsOffAndNothingIsListed(t *testing.T) {
	// An empty VPC id would list every security group in the account.
	f := newFakeVPC()
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.r.VPCID = ""
	g.reconcile(t)
	if f.m.CallCount("ListSecurityGroups") != 0 {
		t.Error("the groups were listed without a VPC id")
	}
	if l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db"); l.State != v1alpha1.FWStateNotEnforceable {
		t.Errorf("VPC layer = %+v", l)
	}
}

func TestPerimeter_Layer2RuleCreatesNoGroup(t *testing.T) {
	f := newFakeVPC()
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorldOn("Layer2")...), f)
	g.reconcile(t)

	if i := f.opIndex("create-group"); i >= 0 {
		t.Errorf("a Layer2 network has no VPC interface, so no group may be made; ops = %v", f.ops)
	}
	l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db")
	if l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "is Layer2") {
		t.Errorf("layer = %+v, want NotEnforceable naming the kind", l)
	}
	if len(l.Objects) != 0 {
		t.Errorf("no group exists, so the layer lists none: %v", l.Objects)
	}
}

func TestPerimeter_LeftoverLayer2GroupIsRetired(t *testing.T) {
	f := newFakeVPC()
	f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorldOn("Layer2")...), f)
	g.reconcile(t)

	open, del := f.opIndex("add-rule "+groupName()+" inbound|any"), f.opIndex("delete-group")
	if open < 0 || del < 0 || open > del {
		t.Errorf("the group the defect made must be opened, then deleted; ops = %v", f.ops)
	}
}

func TestPerimeter_UnknownKindMakesNoGroup(t *testing.T) {
	f := newFakeVPC()
	objs := perimeterWorld()
	objs = objs[:len(objs)-1] // drop the CUDN
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	if f.opIndex("create-group") >= 0 {
		t.Errorf("a network of unknown kind must get no new group; ops = %v", f.ops)
	}
	if l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db"); l.State != v1alpha1.FWStatePending || !strings.Contains(l.Reason, "cannot tell the kind of network vlan250") {
		t.Errorf("layer = %+v", l)
	}
}

func TestPerimeter_UnknownKindKeepsExistingGroup(t *testing.T) {
	f := newFakeVPC()
	f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	objs := perimeterWorld()
	objs = objs[:len(objs)-1] // drop the CUDN
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	if len(f.ops) != 0 {
		t.Errorf("an existing group of a network of unknown kind must be left exactly as it is; ops = %v", f.ops)
	}
	if l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db"); l.State != v1alpha1.FWStatePending {
		t.Errorf("layer = %+v, want Pending", l)
	}
}

func TestPerimeter_FailureToReadNetworkKindsRetriesTheWholePass(t *testing.T) {
	f := newFakeVPC()
	g := withVPC(setup(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
			if u, ok := l.(*unstructured.UnstructuredList); ok && u.GetKind() == "ClusterUserDefinedNetworkList" {
				return errors.New("boom")
			}
			return c.List(ctx, l, opts...)
		},
	}, perimeterWorld()...), f)
	if _, err := g.r.Reconcile(context.Background(), ctrl.Request{}); err == nil {
		t.Fatal("kinds that cannot be read must fail the pass, not be guessed")
	}
	if len(f.ops) != 0 {
		t.Errorf("no VPC write may follow a guess; ops = %v", f.ops)
	}
}

func TestPerimeter_LeftoverLayer2GroupRetiredWhileHeld(t *testing.T) {
	f := newFakeVPC()
	f.seed(groupName(), in("tcp", "10.0.0.5/32", 5432))
	other := fw.PerimeterGroupName(testCluster, "gone-net")
	f.seed(other, in("tcp", "10.0.0.7/32", 22))
	// A policy that names a missing group is invalid and not suspended, so groups are held.
	bad := pol("bad", v1alpha1.FWCategoryApplication, 9, 0, []string{"ghost"}, allow("r", "in", v1alpha1.FWPeer{Any: true}))
	g := withVPC(setup(t, interceptor.Funcs{}, append(perimeterWorldOn("Layer2"), bad)...), f)
	g.reconcile(t)

	open, del := f.opIndex("add-rule "+groupName()+" inbound|any"), f.opIndex("delete-group")
	if open < 0 || del < 0 || open > del {
		t.Errorf("a Layer2 leftover restricts nothing, so it is retired even while groups are held; ops = %v", f.ops)
	}
	for _, op := range f.ops {
		if strings.Contains(op, other) {
			t.Errorf("an unrelated unwanted group must be left alone while held: %s", op)
		}
	}
}

func TestPerimeter_PrimaryNetworkRuleIsNotEnforceable(t *testing.T) {
	f := newFakeVPC()
	perim := pol("pod-app", v1alpha1.FWCategoryApplication, 2, 0, []string{"papp"}, v1alpha1.FWRule{
		Name: "client-in", Action: "allow", Direction: "in", Enforce: v1alpha1.FWEnforcePerimeter,
		Peers: []v1alpha1.FWPeer{{Group: "pclient"}},
	})
	objs := podObjects()
	for i, o := range objs {
		if o.GetName() == "pod-app" {
			objs[i] = perim
		}
	}
	// A LocalNet CUDN named "default" must not make the pod network look like one.
	g := withVPC(setup(t, interceptor.Funcs{}, append(objs, cudn("default", "localnet"))...), f)
	g.reconcile(t)

	if f.opIndex("create-group") >= 0 {
		t.Errorf("a primary network has no VPC interface, so no group may be made; ops = %v", f.ops)
	}
	l := vpcLayerOf(t, g.policy(t, "pod-app"), "client-in")
	if l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "is the pod network: its VMs have no VPC interface") {
		t.Errorf("VPC layer = %+v, want NotEnforceable: the pod network has no VPC interface", l)
	}
	if len(l.Objects) != 0 {
		t.Errorf("no group exists, so the layer lists none: %v", l.Objects)
	}
}

func TestPerimeter_LocalNetNamedDefaultAndPodNetworkKeepTheirOwnOutcome(t *testing.T) {
	f := newFakeVPC()
	toDB := pol("app", v1alpha1.FWCategoryApplication, 1, 0, []string{"db"}, v1alpha1.FWRule{
		Name: "web-to-db", Action: "allow", Direction: "in", Enforce: v1alpha1.FWEnforcePerimeter,
		Peers: []v1alpha1.FWPeer{{Group: "web"}}, Services: []v1alpha1.FWService{{Protocol: "TCP", Port: 5432}},
	})
	podPerim := pol("pod-app", v1alpha1.FWCategoryApplication, 2, 0, []string{"papp"}, v1alpha1.FWRule{
		Name: "client-in", Action: "allow", Direction: "in", Enforce: v1alpha1.FWEnforcePerimeter,
		Peers: []v1alpha1.FWPeer{{Group: "pclient"}},
	})
	objs := []client.Object{
		vm("a", "web1", map[string]string{"tier": "web"}, "default", "10.0.0.5"),
		vm("a", "db1", map[string]string{"tier": "db"}, "default", "10.0.0.9"),
		grp("web", map[string]string{"tier": "web"}), grp("db", map[string]string{"tier": "db"}),
		toDB, defaultDeny("default", "db", "web"), cudn("default", "localnet"),
	}
	for _, o := range podObjects() {
		if o.GetName() == "pod-app" {
			o = podPerim
		}
		objs = append(objs, o)
	}
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	if f.opIndex("create-group "+fw.PerimeterGroupName(testCluster, "default")) < 0 {
		t.Errorf("the LocalNet named default must get its group; ops = %v", f.ops)
	}
	if l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db"); l.State == v1alpha1.FWStateNotEnforceable || strings.Contains(l.Reason, "pod network") {
		t.Errorf("LocalNet rule VPC layer = %+v, must not take the pod network's outcome", l)
	}
	if l := vpcLayerOf(t, g.policy(t, "pod-app"), "client-in"); l.State != v1alpha1.FWStateNotEnforceable || !strings.Contains(l.Reason, "pod network") {
		t.Errorf("pod-network rule VPC layer = %+v, want NotEnforceable for the pod network", l)
	}
}

// fullGroup seeds the firewall group with an outbound rule and inbound rules
// for unrelated addresses, until it holds the VPC limit less one.
func fullGroup(f *fakeVPC) string {
	rules := []vpc.SecurityGroupRule{{Direction: "outbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}}
	for i := 0; len(rules) < fw.MaxSecurityGroupRules; i++ {
		rules = append(rules, in("tcp", fmt.Sprintf("192.0.2.%d/32", i), 8000))
	}
	return f.seed(groupName(), rules...)
}

func TestPerimeter_AFullGroupOpensLosingAtMostOneRuleFirst(t *testing.T) {
	f := newFakeVPC()
	f.quota = fw.MaxSecurityGroupRules
	f.deleteErr = errors.New("security group has targets")
	id := fullGroup(f)
	objs := perimeterWorld()
	for _, o := range objs {
		if p, ok := o.(*v1alpha1.FirewallPolicy); ok && p.Name == "app" {
			p.Spec.Rules[0].Enforce = v1alpha1.FWEnforceAuto
		}
	}
	g := withVPC(setup(t, interceptor.Funcs{}, objs...), f)
	g.reconcile(t)

	open := f.opIndex("add-rule " + groupName() + " inbound|any")
	if open < 0 {
		t.Fatalf("a full group must still be opened; ops = %v", f.ops)
	}
	removedFirst := 0
	for _, op := range f.ops[:open] {
		if strings.HasPrefix(op, "delete-rule") {
			removedFirst++
		}
	}
	if removedFirst > 1 {
		t.Errorf("only one rule may go before the open rule is added, or VMs lose traffic; %d went first", removedFirst)
	}
	for _, r := range f.rules[id] {
		if strings.HasPrefix(r.Remote.CIDRBlock, "192.0.2.") {
			t.Fatalf("the old rules must be removed once the group is open: %v", r)
		}
	}
}

func TestPerimeter_AFullGroupStillTakesItsNewRules(t *testing.T) {
	f := newFakeVPC()
	f.quota = fw.MaxSecurityGroupRules
	id := fullGroup(f)
	g := withVPC(setup(t, interceptor.Funcs{}, perimeterWorld()...), f)
	g.reconcile(t)

	l := vpcLayerOf(t, g.policy(t, "app"), "web-to-db")
	if strings.Contains(l.Reason, "quota") {
		t.Fatalf("a full group must make room for its new rules, got %+v", l)
	}
	for _, r := range f.rules[id] {
		if strings.HasPrefix(r.Remote.CIDRBlock, "192.0.2.") {
			t.Fatalf("rules that are no longer wanted must be removed: %v", r)
		}
	}
	want := in("tcp", "0.0.0.0/0", 443)
	found := false
	for _, r := range f.rules[id] {
		if vpc.SecurityGroupRuleKey(r) == vpc.SecurityGroupRuleKey(want) {
			found = true
		}
	}
	if !found {
		t.Errorf("the group must hold the wanted rules: %v", f.rules[id])
	}
}
