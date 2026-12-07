package loadbalancer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// A load balancer that moves from the VPC engine to the gateway must not
// leave its VPC load balancer behind: a public one would stay on the internet.
func TestReconcileGateway_DeletesALBOnSwitch(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Exposure = "public"
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	if len(g.vpc.lbs) != 1 {
		t.Fatalf("setup: want one VPC load balancer, got %d", len(g.vpc.lbs))
	}
	g.vpc.activate()

	got := g.get(t, "a", "web")
	got.Spec.Placement = v1alpha1.LBPlacement{Gateway: "gw1", Network: "vlan322"}
	got.Spec.Exposure = "segment"
	if err := g.c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	g.reconcile(t, "a", "web")

	if len(g.vpc.lbs) != 0 {
		t.Fatalf("the VPC load balancer must be deleted, %d left", len(g.vpc.lbs))
	}
	after := g.get(t, "a", "web")
	if after.Status.VPCLoadBalancer != nil || after.Status.Phase != v1alpha1.LBPhaseProvisioning {
		t.Errorf("status = %s %q, vpcLoadBalancer %v", after.Status.Phase, after.Status.Message, after.Status.VPCLoadBalancer)
	}
}

// gwWorld is world() plus gateway gw1 in namespace a on vlan322, with its
// router pod running at 10.244.0.9.
func gwWorld(extra ...client.Object) []client.Object {
	yes := true
	gw := &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{Name: "gw1", Namespace: "a", UID: "gw1-uid"},
		Spec: v1alpha1.VPCNetworkGatewaySpec{Networks: []v1alpha1.NetworkAttachment{
			{Name: "vlan322", Kind: "ClusterUserDefinedNetwork", Address: "10.250.3.1/26"},
		}},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-gw1", Namespace: "a", OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "gw1", UID: "gw1-uid", Controller: &yes}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.0.9"},
	}
	return append(append(world(), gw, pod), extra...)
}

func gwLB() *v1alpha1.VPCLoadBalancer {
	lb := vlb("a", "web")
	lb.Spec.Exposure = "segment"
	lb.Spec.Placement = v1alpha1.LBPlacement{Gateway: "gw1", Network: "vlan322"}
	return lb
}

const routerOK = `{"segments":{},"lb":{"rejected":"","lbs":{"web":{"pools":{"web":[
 {"name":"web-1","address":"10.250.3.4","port":8080,"health":"ok"},
 {"name":"web-2","address":"10.250.3.5","port":8080,"health":"ok"}]}}}}}`

func routerSays(g rig, body string) {
	g.r.RouterStatus = func(_ context.Context, ip string) ([]byte, error) {
		if ip != "10.244.0.9" {
			return nil, fmt.Errorf("asked %s, not the router pod", ip)
		}
		return []byte(body), nil
	}
}

func cond(lb *v1alpha1.VPCLoadBalancer, t string) *metav1.Condition {
	return meta.FindStatusCondition(lb.Status.Conditions, t)
}

func TestReconcileGateway_Ready(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhaseReady || got.Status.Engine != "gateway" {
		t.Fatalf("status = %s %q engine %q", got.Status.Phase, got.Status.Message, got.Status.Engine)
	}
	if gs := got.Status.Gateway; gs == nil || gs.Name != "gw1" || gs.Address != "10.250.3.1" || gs.Reachable != "segment" {
		t.Fatalf("gateway status %+v", got.Status.Gateway)
	}
	if len(got.Status.Pools) != 1 || len(got.Status.Pools[0].Members) != 2 || got.Status.Pools[0].Members[0].VM != "web-1" || got.Status.Pools[0].Members[0].Health != "ok" {
		t.Fatalf("pools %+v", got.Status.Pools)
	}
	if c := cond(got, v1alpha1.LBConditionEngineReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("EngineReady %+v", c)
	}
	if len(g.vpc.lbs) != 0 {
		t.Fatal("no VPC load balancer")
	}
}

// A gateway load balancer that has passed once as gateway has no VPC load
// balancer to look for: later passes must not list the VPC, which spends
// API quota on every reconcile.
func TestReconcileGateway_ListsVPCOnlyOnFirstPass(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	routerSays(g, routerOK)
	lists := 0
	list := g.vpc.m.ListLoadBalancersFn
	g.vpc.m.ListLoadBalancersFn = func(ctx context.Context) ([]vpc.LoadBalancer, error) {
		lists++
		return list(ctx)
	}
	g.reconcile(t, "a", "web")
	g.reconcile(t, "a", "web")
	g.reconcile(t, "a", "web")
	if lists != 1 {
		t.Fatalf("the VPC was listed %d times, want 1 (the first gateway pass only)", lists)
	}
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseReady {
		t.Fatalf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

// countLists counts the VPC load balancer lists from now on.
func countLists(g rig) *int {
	n := 0
	list := g.vpc.m.ListLoadBalancersFn
	g.vpc.m.ListLoadBalancersFn = func(ctx context.Context) ([]vpc.LoadBalancer, error) {
		n++
		return list(ctx)
	}
	return &n
}

// A spec change can follow a VPC pass whose status write was lost, so the
// first pass of each new spec looks again.
func TestReconcileGateway_ListsVPCAgainAfterASpecChange(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	lists := countLists(g)

	got := g.get(t, "a", "web")
	got.Generation++ // the API server counts spec changes; the fake client does not
	got.Spec.Listeners[0].Port = 81
	if err := g.c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	g.reconcile(t, "a", "web")
	g.reconcile(t, "a", "web")
	if *lists != 1 {
		t.Fatalf("the VPC was listed %d times after the spec change, want 1", *lists)
	}
}

// A VPC load balancer that status does not record (a lost status write)
// is found within an hour, even with no spec change.
func TestReconcileGateway_ListsVPCAgainHourly(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	routerSays(g, routerOK)
	now := time.Now()
	g.r.now = func() time.Time { return now }
	g.reconcile(t, "a", "web")
	lists := countLists(g)

	now = now.Add(59 * time.Minute)
	g.reconcile(t, "a", "web")
	if *lists != 0 {
		t.Fatalf("listed %d times before the hour", *lists)
	}
	now = now.Add(2 * time.Minute)
	g.reconcile(t, "a", "web")
	if *lists != 1 {
		t.Fatalf("listed %d times after the hour, want 1", *lists)
	}
}

func TestReconcileGateway_GatewayMissing(t *testing.T) {
	g := setup(t, append(world(), gwLB())...)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhasePending || got.Status.Message != "waiting for gateway gw1" {
		t.Fatalf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcileGateway_TLSSecret(t *testing.T) {
	https := func() *v1alpha1.VPCLoadBalancer {
		lb := gwLB()
		lb.Spec.Listeners[0] = v1alpha1.LBListener{Name: "https", Protocol: "https", Port: 443, Pool: "web", TLS: &v1alpha1.LBTLS{SecretRef: "web-tls"}}
		return lb
	}
	g := setup(t, gwWorld(https())...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != "listeners[0].tls.secretRef: Secret web-tls is not in namespace a" {
		t.Fatalf("missing: status = %s %q", got.Status.Phase, got.Status.Message)
	}
	opaque := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-tls", Namespace: "a"}, Type: corev1.SecretTypeOpaque}
	g = setup(t, gwWorld(https(), opaque)...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != "listeners[0].tls.secretRef: Secret web-tls is not of type kubernetes.io/tls" {
		t.Fatalf("wrong type: status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcileGateway_Refused(t *testing.T) {
	older := gwLB()
	older.Name = "first"
	older.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	lb := gwLB()
	lb.CreationTimestamp = metav1.Now()
	g := setup(t, gwWorld(older, lb)...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.Contains(got.Status.Message, "used by load balancer first") {
		t.Fatalf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcileGateway_RouterRejected(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	routerSays(g, strings.Replace(routerOK, `"rejected":""`, `"rejected":"line 3: bad"`, 1))
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	c := cond(got, v1alpha1.LBConditionEngineReady)
	if got.Status.Phase != v1alpha1.LBPhaseDegraded || c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "line 3: bad") {
		t.Fatalf("status = %s %q, EngineReady %+v", got.Status.Phase, got.Status.Message, c)
	}
}

func TestReconcileGateway_RouterUnreadable(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	g.r.RouterStatus = func(context.Context, string) ([]byte, error) { return nil, fmt.Errorf("refused") }
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if c := cond(got, v1alpha1.LBConditionEngineReady); got.Status.Phase != v1alpha1.LBPhaseProvisioning || c == nil || c.Status != metav1.ConditionUnknown {
		t.Fatalf("status = %s %q, EngineReady %+v", got.Status.Phase, got.Status.Message, c)
	}
}

func TestReconcileGateway_NotLoadedYet(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	routerSays(g, `{"segments":{},"lb":{"rejected":"","lbs":{}}}`)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseProvisioning || got.Status.Message != "the router of gateway gw1 has not loaded this load balancer yet" {
		t.Fatalf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcileGateway_Faulted(t *testing.T) {
	g := setup(t, gwWorld(gwLB())...)
	routerSays(g, strings.Replace(routerOK, `"10.250.3.5","port":8080,"health":"ok"`, `"10.250.3.5","port":8080,"health":"faulted"`, 1))
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseDegraded || got.Status.Message != "members failing their health check: web-2" {
		t.Fatalf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcileGateway_TransparentWarns(t *testing.T) {
	lb := gwLB()
	lb.Spec.SourceNAT = "transparent"
	lb.Spec.Exposure = "vpc" // VPC clients come through the gateway; segment ones would not
	objs := gwWorld(lb)
	for _, o := range objs {
		if u, ok := o.(*unstructured.Unstructured); ok && u.GetKind() == "ClusterUserDefinedNetwork" {
			_ = unstructured.SetNestedField(u.Object, "Localnet", "spec", "network", "topology")
		}
	}
	g := setup(t, objs...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	c := cond(g.get(t, "a", "web"), v1alpha1.LBConditionMembersRouteViaGateway)
	if c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "must send replies through gateway gw1") {
		t.Fatalf("condition %+v", c)
	}
}

func TestDelete_GatewayEngine(t *testing.T) {
	lb := gwLB()
	g := setup(t, gwWorld(lb)...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if err := g.c.Delete(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	g.reconcile(t, "a", "web")
	left := &v1alpha1.VPCLoadBalancer{}
	if err := g.c.Get(context.Background(), client.ObjectKey{Namespace: "a", Name: "web"}, left); !apierrors.IsNotFound(err) {
		t.Fatalf("the finalizer must go and the object with it: %v %v", err, left.Finalizers)
	}
	if g.vpc.m.Calls["DeleteLoadBalancer"] != 0 {
		t.Fatal("no VPC delete for the gateway engine")
	}
}

func TestReconcileGateway_ReadsSecretsUncached(t *testing.T) {
	lb := gwLB()
	lb.Spec.Listeners[0] = v1alpha1.LBListener{Name: "https", Protocol: "https", Port: 443, Pool: "web", TLS: &v1alpha1.LBTLS{SecretRef: "web-tls"}}
	g := setup(t, gwWorld(lb)...)
	routerSays(g, routerOK)
	tls := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-tls", Namespace: "a"}, Type: corev1.SecretTypeTLS}
	g.r.Secrets = fake.NewClientBuilder().WithObjects(tls).Build()
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase == v1alpha1.LBPhaseFailed {
		t.Fatalf("the Secret must be read through Secrets: %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcileGateway_StaticMemberOnAWorkerIsFailed(t *testing.T) {
	lb := gwLB()
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.243.0.4"}}
	g := setup(t, gwWorld(lb)...)
	routerSays(g, routerOK)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.Contains(got.Status.Message, "10.243.0.4 is not in the subnet of a LocalNet network of gateway gw1") {
		t.Fatalf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}
