package loadbalancer

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func (g rig) remove(t *testing.T, ns, name string) {
	t.Helper()
	if err := g.c.Delete(context.Background(), g.get(t, ns, name)); err != nil {
		t.Fatal(err)
	}
}

func (g rig) gone(t *testing.T, ns, name string) bool {
	t.Helper()
	err := g.c.Get(context.Background(), keyOf(ns, name), &v1alpha1.VPCLoadBalancer{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return apierrors.IsNotFound(err)
}

func TestDelete_RemovesItsLoadBalancerThenTheFinalizer(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	id := g.vpc.only(t).ID
	g.remove(t, "a", "web")
	res := g.reconcile(t, "a", "web")
	if len(g.vpc.lbs) != 0 || !strings.HasSuffix(strings.Join(g.vpc.ops, ","), "delete "+id) {
		t.Fatalf("ops = %v", g.vpc.ops)
	}
	if g.gone(t, "a", "web") || res.RequeueAfter != 15*time.Second {
		t.Fatal("the finalizer must stay until the VPC no longer lists the load balancer")
	}
	g.reconcile(t, "a", "web")
	if !g.gone(t, "a", "web") {
		t.Error("the finalizer must go once the load balancer is gone")
	}
}

func TestDelete_WhileProvisioningKeepsTheFinalizer(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	g.reconcile(t, "a", "web") // made, still create_pending
	g.remove(t, "a", "web")
	res := g.reconcile(t, "a", "web")
	if len(g.vpc.lbs) != 1 || g.gone(t, "a", "web") || res.RequeueAfter != 15*time.Second {
		t.Fatalf("a load balancer that is provisioning cannot be deleted yet: lbs %d, requeue %v", len(g.vpc.lbs), res.RequeueAfter)
	}
	g.vpc.activate()
	g.reconcile(t, "a", "web")
	g.reconcile(t, "a", "web")
	if len(g.vpc.lbs) != 0 || !g.gone(t, "a", "web") {
		t.Errorf("lbs %d, gone %v", len(g.vpc.lbs), g.gone(t, "a", "web"))
	}
}

func TestDelete_NeverTouchesALoadBalancerWithoutTheGeneratedName(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	g.reconcile(t, "a", "web")
	lb := g.get(t, "a", "web")
	// Status points at a load balancer someone else named.
	g.vpc.lbs = map[string]*vpc.LoadBalancer{"lb-x": {ID: "lb-x", Name: "team-b-prod", ProvisioningStatus: "active"}}
	lb.Status.VPCLoadBalancer = &v1alpha1.LBVPCStatus{ID: "lb-x"}
	if err := g.c.Status().Update(context.Background(), lb); err != nil {
		t.Fatal(err)
	}
	g.events()
	g.remove(t, "a", "web")
	n := len(g.vpc.ops)
	g.reconcile(t, "a", "web")
	if len(g.vpc.ops) != n || g.vpc.lbs["lb-x"] == nil {
		t.Errorf("a load balancer without the generated name was touched: %v", g.vpc.opsSince(n))
	}
	ev := strings.Join(g.events(), "\n")
	if !strings.Contains(ev, "LeftBehind") || !strings.Contains(ev, "lb-x") {
		t.Errorf("events = %q", ev)
	}
	if !g.gone(t, "a", "web") {
		t.Error("the finalizer must be removed")
	}
}

func TestDelete_OtherNamespacesLoadBalancerIsUntouched(t *testing.T) {
	objs := append(world()[:1], vlb("a", "web"), vlb("b", "web"), nad("a", "vlan322"), nad("b", "vlan322"),
		namespace("a", "vlan322"), namespace("b", "vlan322"),
		vvm("a", "web-1", map[string]string{"app": "web"}, "10.250.3.4"),
		vvm("b", "web-b", map[string]string{"app": "web"}, "10.250.3.20"))
	g := setup(t, objs...)
	ready(t, g, "a", "web")
	ready(t, g, "b", "web")
	if len(g.vpc.lbs) != 2 {
		t.Fatalf("want two load balancers, have %d", len(g.vpc.lbs))
	}
	g.remove(t, "b", "web")
	g.reconcile(t, "b", "web")
	g.reconcile(t, "b", "web")
	if !g.gone(t, "b", "web") || len(g.vpc.lbs) != 1 {
		t.Fatalf("gone %v, lbs %d", g.gone(t, "b", "web"), len(g.vpc.lbs))
	}
	if g.vpc.only(t).Name != g.get(t, "a", "web").Status.VPCLoadBalancer.Name {
		t.Error("a/web's load balancer must stay")
	}
}

func TestDelete_NeverCreatesForAnObjectBeingDeleted(t *testing.T) {
	lb := vlb("a", "web")
	lb.Finalizers = []string{"vpc.rovs.ibm.com/load-balancer"}
	g := setup(t, append(world(), lb)...)
	g.remove(t, "a", "web")
	g.reconcile(t, "a", "web")
	if len(g.vpc.ops) != 0 || !g.gone(t, "a", "web") {
		t.Errorf("ops %v, gone %v", g.vpc.ops, g.gone(t, "a", "web"))
	}
}
