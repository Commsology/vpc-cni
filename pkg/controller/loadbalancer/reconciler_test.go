package loadbalancer

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	lbpkg "github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
)

func TestReconcile_SubnetOutsideTheVPCIsFailedWithoutVPCWrites(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Placement = v1alpha1.LBPlacement{SubnetID: "sub-other"}
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.HasPrefix(got.Status.Message, "placement.subnetID") {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
	if len(g.vpc.ops) != 0 {
		t.Errorf("no VPC write may happen, got %v", g.vpc.ops)
	}
}

func TestReconcile_SecurityGroupOutsideTheVPCIsFailed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.SecurityGroupIDs = []string{"sg-other"}
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.HasPrefix(got.Status.Message, "securityGroupIDs[0]") || len(g.vpc.ops) != 0 {
		t.Errorf("status = %s %q, ops %v", got.Status.Phase, got.Status.Message, g.vpc.ops)
	}
}

func TestReconcile_NetworkNotSelectingTheNamespaceIsFailed(t *testing.T) {
	lb := vlb("b", "web")
	g := setup(t, append(world(), lb)...) // vlan322 has a network attachment in a only
	g.reconcile(t, "b", "web")
	got := g.get(t, "b", "web")
	want := "placement.network: network vlan322 is not available in namespace b"
	if got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != want {
		t.Errorf("status = %s %q; want Failed %q", got.Status.Phase, got.Status.Message, want)
	}
	if len(g.vpc.ops) != 0 {
		t.Errorf("ops = %v", g.vpc.ops)
	}
}

func TestReconcile_NetworkWithoutASubnetYetIsPending(t *testing.T) {
	objs := world()
	objs[0] = cudn("vlan322", "")
	g := setup(t, append(objs, vlb("a", "web"))...)
	res := g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhasePending || res.RequeueAfter != 30*time.Second || len(g.vpc.ops) != 0 {
		t.Errorf("status = %s %q, requeue %v, ops %v", got.Status.Phase, got.Status.Message, res.RequeueAfter, g.vpc.ops)
	}
}

func TestReconcile_StaticMemberOutsideTheVPCIsFailed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "192.168.1.1"}}
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.HasPrefix(got.Status.Message, "pools[0].members.static[0].address") || len(g.vpc.ops) != 0 {
		t.Errorf("status = %s %q, ops %v", got.Status.Phase, got.Status.Message, g.vpc.ops)
	}
}

func TestReconcile_CreatesOneALBWithPoolsMembersAndListeners(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	g.reconcile(t, "a", "web")
	if len(g.vpc.ops) != 1 {
		t.Fatalf("want one create, got %v", g.vpc.ops)
	}
	lb := g.vpc.only(t)
	if lb.Name != lbpkg.GeneratedName(testCluster, "a", "web") || lb.IsPublic || lb.SubnetIDs[0] != lbSubnet {
		t.Errorf("load balancer = %+v", lb)
	}
	ms := lb.Pools[0].Spec.Members
	if len(ms) != 2 || ms[0].Address != "10.250.3.4" || ms[1].Address != "10.250.3.5" || ms[0].Port != 8080 {
		t.Errorf("members = %+v", ms)
	}
	if len(lb.Listeners) != 1 || lb.Listeners[0].Spec.Port != 80 || lb.Listeners[0].Spec.DefaultPool != "web" {
		t.Errorf("listeners = %+v", lb.Listeners)
	}
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhaseProvisioning || got.Status.Engine != "vpc-alb" ||
		got.Status.VPCLoadBalancer == nil || got.Status.VPCLoadBalancer.ID != lb.ID {
		t.Errorf("status = %+v", got.Status)
	}
	if len(got.Finalizers) != 1 || got.Finalizers[0] != "vpc.rovs.ibm.com/load-balancer" {
		t.Errorf("finalizers = %v", got.Finalizers)
	}
}

func TestReconcile_PublicExposureCreatesAPublicLoadBalancer(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Exposure = "public"
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	if !g.vpc.only(t).IsPublic {
		t.Error("want a public load balancer")
	}
}

func TestReconcile_UDPListenerWithoutAGatewayIsFailed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Listeners = append(lb.Spec.Listeners, v1alpha1.LBListener{Name: "dns", Protocol: "udp", Port: 53, Pool: "web"})
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	want := "placement.gateway: the gateway engine needs a gateway in this namespace"
	if got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != want {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
	if n := len(g.vpc.m.Calls); n != 0 {
		t.Errorf("no VPC call may happen, got %v", g.vpc.m.Calls)
	}
}

func TestReconcile_WaitsWhileProvisioningThenReady(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	g.reconcile(t, "a", "web")
	res := g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseProvisioning || res.RequeueAfter != 15*time.Second {
		t.Errorf("while pending: %s, requeue %v", got.Status.Phase, res.RequeueAfter)
	}
	g.vpc.activate()
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	lb := g.vpc.only(t)
	st := got.Status.VPCLoadBalancer
	if got.Status.Phase != v1alpha1.LBPhaseReady || st.Hostname != lb.Hostname || len(st.PrivateIPs) != 1 ||
		st.ProvisioningStatus != "active" || st.Name != lb.Name || len(st.Listeners) != 1 || st.Listeners[0] != "http/80" {
		t.Errorf("status = %s %q %+v", got.Status.Phase, got.Status.Message, st)
	}
	c := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.LBConditionEngineReady)
	if c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("EngineReady = %+v", c)
	}
	if got.Status.ObservedGeneration != 1 {
		t.Errorf("observedGeneration = %d", got.Status.ObservedGeneration)
	}
}

func TestReconcile_FailedProvisioningIsFailed(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	g.reconcile(t, "a", "web")
	g.vpc.only(t).ProvisioningStatus = "failed"
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.Contains(got.Status.Message, "failed") {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_SecondPassCreatesNothing(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	g.reconcile(t, "a", "web")
	g.vpc.activate()
	g.reconcile(t, "a", "web")
	g.reconcile(t, "a", "web")
	if len(g.vpc.ops) != 1 || len(g.vpc.lbs) != 1 {
		t.Errorf("ops = %v", g.vpc.ops)
	}
}

func TestReconcile_GatewayEngineWithoutAGatewayIsFailed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Engine = "gateway"
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != "placement.gateway: the gateway engine needs a gateway in this namespace" {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_StaticMemberThatIsAnotherNamespacesVMIsFailed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.3.9"}}
	other := vvm("b", "secret-db", map[string]string{"app": "db"}, "10.250.3.9")
	g := setup(t, append(world(), lb, other)...)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	want := "pools[0].members.static[0].address: 10.250.3.9 belongs to a VM in another namespace"
	if got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != want || len(g.vpc.ops) != 0 {
		t.Errorf("status = %s %q, ops %v", got.Status.Phase, got.Status.Message, g.vpc.ops)
	}
}

func TestReconcile_StaticMemberThatIsOwnVMIsAllowed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.3.8"}} // db-1 in a
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseProvisioning {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func httpsLB(crn string) *v1alpha1.VPCLoadBalancer {
	lb := vlb("a", "web")
	lb.Spec.Listeners[0].Protocol = "https"
	lb.Spec.Listeners[0].Port = 443
	lb.Spec.Listeners[0].TLS = &v1alpha1.LBTLS{SecretsManagerCRN: crn}
	return lb
}

const allowedSM = "crn:v1:bluemix:public:secrets-manager:eu-de:a/acct1:inst-1::"

func TestReconcile_CertificateOutsideTheAllowListIsFailed(t *testing.T) {
	crn := "crn:v1:bluemix:public:secrets-manager:eu-de:a/acct1:inst-2:secret:s1"
	g := setup(t, append(world(), httpsLB(crn))...)
	g.r.AllowedSecretsManagerInstances = []string{allowedSM}
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	want := "listeners[0].tls.secretsManagerCRN: the Secrets Manager instance of this certificate is not on the admin's allow-list (loadBalancer.allowedSecretsManagerInstances)"
	if got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != want || len(g.vpc.ops) != 0 {
		t.Errorf("status = %s %q, ops %v", got.Status.Phase, got.Status.Message, g.vpc.ops)
	}
}

func TestReconcile_CertificateFromAnAllowedInstanceIsUsed(t *testing.T) {
	crn := "crn:v1:bluemix:public:secrets-manager:eu-de:a/acct1:inst-1:secret:s1"
	g := setup(t, append(world(), httpsLB(crn))...)
	g.r.AllowedSecretsManagerInstances = []string{allowedSM}
	g.reconcile(t, "a", "web")
	if got := g.vpc.only(t).Listeners[0].Spec.CertificateCRN; got != crn {
		t.Errorf("certificate = %q", got)
	}
}

func TestReconcile_StaticMemberInAVPCSubnetTheNamespaceCannotUseIsFailed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.0.10"}} // a worker node
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	want := "pools[0].members.static[0].address: 10.250.0.10 is not in a network this namespace may use, nor in a range the admin allows (loadBalancer.staticMemberCIDRs)"
	if got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != want || len(g.vpc.ops) != 0 {
		t.Errorf("status = %s %q, ops %v", got.Status.Phase, got.Status.Message, g.vpc.ops)
	}
}

func TestReconcile_StaticMemberInAnAdminRangeIsAllowed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.0.10"}}
	g := setup(t, append(world(), lb)...)
	g.r.StaticMemberCIDRs = []string{"10.250.0.0/28"}
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseProvisioning {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_StaticMemberInAnotherNamespacesNetworkIsFailed(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.5.7"}}
	other := cudn("vlan500", "sub-b") // available in b only
	g := setup(t, append(world(), lb, other, nad("b", "vlan500"))...)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_ANetworkAttachmentTheTeamMadeDoesNotGrantTheNetwork(t *testing.T) {
	// b makes its own attachment named vlan322, but vlan322 does not select b.
	lb := vlb("b", "web")
	g := setup(t, append(world(), lb, nad("b", "vlan322"))...)
	g.reconcile(t, "b", "web")
	got := g.get(t, "b", "web")
	if got.Status.Phase != v1alpha1.LBPhaseFailed || got.Status.Message != "placement.network: network vlan322 is not available in namespace b" {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_ANetworkAttachmentTheTeamMadeDoesNotGrantStaticMembers(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.5.7"}}
	g := setup(t, append(world(), lb, cudn("vlan500", "sub-b"), nad("a", "vlan500"))...)
	g.reconcile(t, "a", "web")
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_RefusedSpecStillMakesAPublicLoadBalancerPrivate(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Exposure = "public"
	g := setup(t, append(world(), lb)...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		lb.Spec.Exposure = "vpc"
		lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.0.10"}} // refused
	})
	g.reconcile(t, "a", "web")
	if len(g.vpc.lbs) != 0 {
		t.Error("the public load balancer must go even though the spec is refused")
	}
	if got := g.get(t, "a", "web"); got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.HasPrefix(got.Status.Message, "pools[0].members.static[0].address") {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_RefusalSaysTheLoadBalancerKeepsTheLastSpec(t *testing.T) {
	g := setup(t, append(world(), vlb("a", "web"))...)
	ready(t, g, "a", "web")
	edit(t, g, func(lb *v1alpha1.VPCLoadBalancer) {
		lb.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.0.10"}}
	})
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if !strings.HasSuffix(got.Status.Message, "; the VPC load balancer keeps serving the last accepted spec") || len(g.vpc.lbs) != 1 {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
}

func TestReconcile_GatewayEngineMakesNoVPCLoadBalancer(t *testing.T) {
	lb := vlb("a", "web")
	lb.Spec.Placement.Gateway = "gw1"
	g := setup(t, append(world(), lb)...)
	g.reconcile(t, "a", "web")
	if len(g.vpc.lbs) != 0 || g.vpc.m.Calls["CreateLoadBalancer"] != 0 {
		t.Errorf("the gateway engine must make no VPC load balancer, calls %v", g.vpc.m.Calls)
	}
}
