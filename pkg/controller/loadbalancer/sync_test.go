package loadbalancer

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// ready makes the load balancer and runs passes until it is Ready. Rules
// become policies one per pass after the load balancer is made.
func ready(t *testing.T, g rig, ns, name string) {
	t.Helper()
	for i := 0; i < 20 && g.get(t, ns, name).Status.Phase != v1alpha1.LBPhaseReady; i++ {
		g.reconcile(t, ns, name)
		g.vpc.activate()
	}
	if got := g.get(t, ns, name); got.Status.Phase != v1alpha1.LBPhaseReady {
		t.Fatalf("not ready: %s %q", got.Status.Phase, got.Status.Message)
	}
}

// edit changes the spec of a/web.
func edit(t *testing.T, g rig, f func(*v1alpha1.VPCLoadBalancer)) {
	t.Helper()
	lb := g.get(t, "a", "web")
	f(lb)
	if err := g.c.Update(context.Background(), lb); err != nil {
		t.Fatal(err)
	}
}

// settle runs passes, activating the VPC load balancer after each, until a
// pass makes no write. It returns the writes made.
func settle(t *testing.T, g rig) []string {
	t.Helper()
	start := len(g.vpc.ops)
	for i := 0; i < 20; i++ {
		n := len(g.vpc.ops)
		g.reconcile(t, "a", "web")
		g.vpc.activate()
		if len(g.vpc.ops) == n {
			return g.vpc.opsSince(start)
		}
	}
	t.Fatalf("no steady state after 20 passes: %v", g.vpc.opsSince(start))
	return nil
}

func TestSync_NewMemberReplacesThePoolMembers(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	if err := g.c.Create(context.Background(), vvm("a", "web-3", map[string]string{"app": "web"}, "10.250.3.6")); err != nil {
		t.Fatal(err)
	}
	ops := settle(t, g)
	want := "replace members web [{10.250.3.4 8080 0} {10.250.3.5 8080 0} {10.250.3.6 8080 0}]"
	if len(ops) != 1 || ops[0] != want {
		t.Errorf("ops = %v; want [%s]", ops, want)
	}
}

func TestSync_DeletingVMDrainsAtWeightZero(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Algorithm = "weighted_round_robin" // only a weighted pool has weights
	g := setup(t, append(world(), lb)...)
	vm := &v1alpha1.VPCVirtualMachine{}
	if err := g.c.Get(context.Background(), keyOf("a", "web-2"), vm); err != nil {
		t.Fatal(err)
	}
	vm.Finalizers = []string{"test/hold"}
	if err := g.c.Update(context.Background(), vm); err != nil {
		t.Fatal(err)
	}
	ready(t, g, "a", "web")
	if err := g.c.Delete(context.Background(), vm); err != nil {
		t.Fatal(err)
	}
	ops := settle(t, g)
	want := "replace members web [{10.250.3.4 8080 50} {10.250.3.5 8080 0}]"
	if len(ops) != 1 || ops[0] != want {
		t.Errorf("ops = %v; want [%s]", ops, want)
	}
}

func TestSync_OneWritePerPass(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		api := lb.Spec.Pools[0]
		api.Name = "api"
		lb.Spec.Pools = append(lb.Spec.Pools, api)
		lb.Spec.Listeners = append(lb.Spec.Listeners, v1alpha1.LBListener{Name: "admin", Protocol: "http", Port: 8081, Pool: "api"})
	})
	n := len(g.vpc.ops)
	res := g.reconcile(t, "a", "web")
	if got := g.vpc.opsSince(n); len(got) != 1 || got[0] != "create pool api" || res.RequeueAfter != 15*time.Second {
		t.Fatalf("first pass: %v, requeue %v", got, res.RequeueAfter)
	}
	g.reconcile(t, "a", "web") // still updating: the VPC would refuse, so nothing is sent
	if got := g.vpc.opsSince(n); len(got) != 1 {
		t.Fatalf("a pass while updating wrote %v", got)
	}
	g.vpc.activate()
	g.reconcile(t, "a", "web")
	if got := g.vpc.opsSince(n); len(got) != 2 || got[1] != "create listener 8081" {
		t.Errorf("second write: %v", got)
	}
}

func TestSync_ConflictRequeuesQuietly(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	g.events()
	if err := g.c.Create(context.Background(), vvm("a", "web-3", map[string]string{"app": "web"}, "10.250.3.6")); err != nil {
		t.Fatal(err)
	}
	g.vpc.failNext = conflict()
	res, err := g.r.Reconcile(context.Background(), reqOf("a", "web"))
	if err != nil || res.RequeueAfter != 15*time.Second {
		t.Fatalf("result %v, err %v", res, err)
	}
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseReady {
		t.Errorf("phase = %s %q", got.Status.Phase, got.Status.Message)
	}
	if ev := g.events(); len(ev) != 0 {
		t.Errorf("events = %v", ev)
	}
}

func TestSync_OtherErrorIsDegraded(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	if err := g.c.Create(context.Background(), vvm("a", "web-3", map[string]string{"app": "web"}, "10.250.3.6")); err != nil {
		t.Fatal(err)
	}
	g.vpc.failNext = fmt.Errorf("VPC API ReplaceLoadBalancerPoolMembers: quota exceeded")
	if _, err := g.r.Reconcile(context.Background(), reqOf("a", "web")); err == nil {
		t.Error("want the error back, for backoff")
	}
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseDegraded || !strings.Contains(got.Status.Message, "quota exceeded") {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestSync_ExposureChangeRecreates(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	old := g.vpc.only(t).ID
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) { lb.Spec.Exposure = "public" })
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if _, still := g.vpc.lbs[old]; still {
		t.Fatal("the private load balancer must be deleted")
	}
	if got.Status.Phase != v1alpha1.LBPhaseProvisioning || got.Status.Message != "exposure changed: the load balancer is made again and its address changes" {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
	g.reconcile(t, "a", "web")
	if lb := g.vpc.only(t); !lb.IsPublic || lb.ID == old {
		t.Errorf("want a new public load balancer, have %+v", lb)
	}
}

func TestSync_OtherChangeKeepsTheLoadBalancer(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	id := g.vpc.only(t).ID
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		lb.Spec.Listeners[0].MaxConnections = 500
		lb.Spec.Pools[0].Algorithm = "least_connections"
	})
	ops := settle(t, g)
	if strings.Join(ops, ",") != "update pool web,update listener 80" {
		t.Errorf("ops = %v", ops)
	}
	if g.vpc.only(t).ID != id {
		t.Error("the load balancer must be kept")
	}
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) { lb.Spec.Listeners[0].Port = 8080 })
	ops = settle(t, g)
	if strings.Join(ops, ",") != "create listener 8080,delete listener 80" || g.vpc.only(t).ID != id {
		t.Errorf("port change ops = %v", ops)
	}
}

func TestSync_RemovedPoolAndListenerAreDeletedListenerFirst(t *testing.T) {
	lb := vlb("a", "web")
	api := lb.Spec.Pools[0]
	api.Name = "api"
	lb.Spec.Pools = append(lb.Spec.Pools, api)
	lb.Spec.Listeners = append(lb.Spec.Listeners, v1alpha1.LBListener{Name: "admin", Protocol: "http", Port: 8081, Pool: "api"})
	g := setup(t, append(world(), lb)...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		lb.Spec.Pools = lb.Spec.Pools[:1]
		lb.Spec.Listeners = lb.Spec.Listeners[:1]
	})
	if ops := settle(t, g); strings.Join(ops, ",") != "delete listener 8081,delete pool api" {
		t.Errorf("ops = %v", ops)
	}
}

func TestSync_FaultedMemberIsDegraded(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	g.vpc.health["10.250.3.4"] = "faulted"
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhaseDegraded || !strings.Contains(got.Status.Message, "web-1") {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
	if len(got.Status.Pools) != 1 || len(got.Status.Pools[0].Members) != 2 {
		t.Fatalf("pools = %+v", got.Status.Pools)
	}
	m := got.Status.Pools[0].Members[0]
	if m != (v1alpha1.LBMemberStatus{VM: "web-1", Address: "10.250.3.4", Port: 8080, Weight: 50, Health: "faulted"}) {
		t.Errorf("member = %+v", m)
	}
}

func TestSync_PoliciesFollowRules(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		lb.Spec.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "old", Match: v1alpha1.LBMatch{Path: "/old"}, Action: "reject"}}
	})
	if ops := settle(t, g); strings.Join(ops, ",") != "create policy old" {
		t.Errorf("ops = %v", ops)
	}
	if ops := settle(t, g); len(ops) != 0 {
		t.Errorf("a second pass changed %v", ops)
	}
}

func TestSync_RejectPolicyIsRemovedLast(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Listeners[0].Rules = []v1alpha1.LBRule{
		{Name: "api", Match: v1alpha1.LBMatch{Host: "api"}, Action: "forward", Pool: "web"},
		{Name: "block", Match: v1alpha1.LBMatch{Path: "/admin"}, Action: "reject"},
	}
	g := setup(t, append(world(), lb)...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		lb.Spec.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "new", Match: v1alpha1.LBMatch{Host: "new"}, Action: "forward", Pool: "web"}}
	})
	if ops := settle(t, g); strings.Join(ops, ",") != "delete policy api,create policy new,delete policy block" {
		t.Errorf("ops = %v", ops)
	}
}

func TestSync_NewRejectIsAddedBeforeAStaleForwardIsRemoved(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "api", Match: v1alpha1.LBMatch{Host: "api"}, Action: "forward", Pool: "web"}}
	g := setup(t, append(world(), lb)...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		lb.Spec.Listeners[0].Rules = []v1alpha1.LBRule{
			{Name: "api", Match: v1alpha1.LBMatch{Host: "api"}, Action: "forward", Pool: "web"},
			{Name: "block", Match: v1alpha1.LBMatch{Path: "/admin"}, Action: "reject"},
		}
	})
	if ops := settle(t, g); strings.Join(ops, ",") != "create policy block" {
		t.Errorf("ops = %v", ops)
	}
	got := g.vpc.only(t).Listeners[0].Policies
	if len(got) != 2 {
		t.Errorf("policies = %+v", got)
	}
}

func TestSync_PolicyRulesInAnotherOrderAreNotAChange(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "block", Match: v1alpha1.LBMatch{Host: "x", Path: "/admin"}, Action: "reject"}}
	g := setup(t, append(world(), lb)...)
	ready(t, g, "a", "web")
	// The VPC may list a policy's rules in any order.
	pols := g.vpc.only(t).Listeners[0].Policies
	if len(pols) != 1 || len(pols[0].Spec.Rules) != 2 {
		t.Fatalf("policies = %+v", pols)
	}
	r := pols[0].Spec.Rules
	r[0], r[1] = r[1], r[0]
	if ops := settle(t, g); len(ops) != 0 {
		t.Errorf("rules in another order caused %v", ops)
	}
}

func TestSync_SecurityGroupsFollowTheSpec(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.SecurityGroupIDs = []string{"sg-a", "sg-c"}
	g := setup(t, append(world(), lb)...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) { lb.Spec.SecurityGroupIDs = []string{"sg-b"} })
	// Detach first, which only closes traffic; the last group must wait for
	// its replacement, as a load balancer keeps at least one.
	if ops := settle(t, g); strings.Join(ops, ",") != "detach sg-a,attach sg-b,detach sg-c" {
		t.Errorf("ops = %v", ops)
	}
}

func TestSync_NoGroupsInTheSpecLeavesTheVPCDefault(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	if ops := settle(t, g); len(ops) != 0 {
		t.Errorf("ops = %v", ops)
	}
}

func TestSync_DeletingVMLeavesAnUnweightedPool(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	vm := &v1alpha1.VPCVirtualMachine{}
	if err := g.c.Get(context.Background(), keyOf("a", "web-2"), vm); err != nil {
		t.Fatal(err)
	}
	vm.Finalizers = []string{"test/hold"}
	if err := g.c.Update(context.Background(), vm); err != nil {
		t.Fatal(err)
	}
	ready(t, g, "a", "web")
	if err := g.c.Delete(context.Background(), vm); err != nil {
		t.Fatal(err)
	}
	if ops := settle(t, g); len(ops) != 1 || ops[0] != "replace members web [{10.250.3.4 8080 0}]" {
		t.Errorf("ops = %v", ops)
	}
}

func TestSync_VPCDefaultsAreNotAChange(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Monitor.Path = "" // the VPC stores "/"
	g := setup(t, append(world(), lb)...)
	ready(t, g, "a", "web")
	if ops := settle(t, g); len(ops) != 0 {
		t.Errorf("read-back defaults caused %v", ops)
	}
}

func TestSync_ListenerWithRulesIsMadeWithItsPolicies(t *testing.T) {
	// A reject rule must be in force from the listener's first packet.
	lb := vlb("a", "web")
	lb.Spec.Listeners[0].Rules = []v1alpha1.LBRule{{Name: "block", Match: v1alpha1.LBMatch{Path: "/admin"}, Action: "reject"}}
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	if ls := g.vpc.only(t).Listeners; len(ls) != 0 {
		t.Fatalf("the listener must not be made without its policy: %+v", ls)
	}
	ready(t, g, "a", "web")
	if !slices.Contains(g.vpc.ops, "create listener 80 with 1 policies") || slices.Contains(g.vpc.ops, "create policy block") {
		t.Errorf("ops = %v", g.vpc.ops)
	}
}

func TestSync_PlacementChangeRecreates(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	old := g.vpc.only(t).ID
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) { lb.Spec.Placement = v1alpha1.LBPlacement{SubnetID: "sub-b"} })
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if _, still := g.vpc.lbs[old]; still || got.Status.Message != "placement changed: the load balancer is made again and its address changes" {
		t.Fatalf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
	g.reconcile(t, "a", "web")
	if lb := g.vpc.only(t); lb.SubnetIDs[0] != "sub-b" {
		t.Errorf("subnets = %v", lb.SubnetIDs)
	}
}
