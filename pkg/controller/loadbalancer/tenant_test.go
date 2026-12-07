package loadbalancer

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

type openHeadroom struct{}

func (openHeadroom) Headroom(context.Context) (v1alpha1.AccountHeadroom, error) {
	return v1alpha1.AccountHeadroom{}, nil
}

func tenantA(q v1alpha1.TenantQuota, allow v1alpha1.TenantAllow) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "t", CreationTimestamp: metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))},
		Spec:       v1alpha1.TenantSpec{Namespaces: []string{"a"}, Quota: q, Allow: allow},
	}
}

func withTenants(g rig) rig {
	g.r.Tenants = &tenant.Admitter{Dir: &tenant.Directory{Reader: g.c}, Reader: g.c, Headroom: openHeadroom{}}
	return g
}

func lbWithUID(name string) *v1alpha1.VPCLoadBalancer {
	lb := vlb("a", name)
	lb.UID = types.UID("uid-" + name)
	return lb
}

func i32(n int32) *int32 { return &n }

func TestTenant_APlatformNamespaceIsNotLimited(t *testing.T) {
	g := withTenants(setup(t, append(world(), lbWithUID("web"))...))
	g.reconcile(t, "a", "web")
	if len(g.vpc.ops) != 1 {
		t.Fatalf("a platform load balancer must be made as before, ops %v", g.vpc.ops)
	}
	if g.get(t, "a", "web").Status.Tenant != nil {
		t.Error("a platform load balancer carries no grant")
	}
}

func TestTenant_UnderQuotaIsMadeAndRecordsItsGrant(t *testing.T) {
	g := withTenants(setup(t, append(world(), tenantA(v1alpha1.TenantQuota{LoadBalancers: i32(1)}, v1alpha1.TenantAllow{Networks: []string{"vlan322"}}), lbWithUID("web"))...))
	g.reconcile(t, "a", "web")
	if len(g.vpc.ops) != 1 {
		t.Fatalf("ops %v, want one create", g.vpc.ops)
	}
	got := g.get(t, "a", "web")
	if got.Status.Tenant == nil || got.Status.Tenant.Tenant != "t" || got.Status.Tenant.Counts.LoadBalancers != 1 {
		t.Fatalf("grant = %+v, want one load balancer for t", got.Status.Tenant)
	}
}

func TestTenant_OverQuotaMakesNothingAndWaits(t *testing.T) {
	g := withTenants(setup(t, append(world(), tenantA(v1alpha1.TenantQuota{LoadBalancers: i32(0)}, v1alpha1.TenantAllow{Networks: []string{"vlan322"}}), lbWithUID("web"))...))
	res := g.reconcile(t, "a", "web")
	if len(g.vpc.ops) != 0 {
		t.Fatalf("a load balancer over quota must make no VPC write, ops %v", g.vpc.ops)
	}
	got := g.get(t, "a", "web")
	if got.Status.Phase != v1alpha1.LBPhasePending || !strings.Contains(got.Status.Message, "QuotaExceeded: loadBalancers 0/0") {
		t.Errorf("status = %s %q", got.Status.Phase, got.Status.Message)
	}
	if res.RequeueAfter != 5*time.Minute {
		t.Errorf("requeue = %v, want 5m", res.RequeueAfter)
	}
	if ev := strings.Join(g.events(), "\n"); !strings.Contains(ev, "QuotaExceeded") {
		t.Errorf("events = %q, want a QuotaExceeded warning", ev)
	}
}

func TestTenant_ANetworkNotOnTheAllowListFailsWithoutWaiting(t *testing.T) {
	g := withTenants(setup(t, append(world(), tenantA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), lbWithUID("web"))...))
	res := g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if len(g.vpc.ops) != 0 || got.Status.Phase != v1alpha1.LBPhaseFailed || !strings.Contains(got.Status.Message, "may not use network vlan322") {
		t.Errorf("status = %s %q, ops %v", got.Status.Phase, got.Status.Message, g.vpc.ops)
	}
	if res.RequeueAfter == 5*time.Minute {
		t.Errorf("a name that is not allowed does not clear by waiting")
	}
}

func TestTenant_ASecurityGroupNotOnTheAllowListFails(t *testing.T) {
	lb := lbWithUID("web")
	lb.Spec.SecurityGroupIDs = []string{"sg-x"}
	g := withTenants(setup(t, append(world(), tenantA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{Networks: []string{"vlan322"}}), lb)...))
	g.reconcile(t, "a", "web")
	got := g.get(t, "a", "web")
	if len(g.vpc.ops) != 0 || !strings.Contains(got.Status.Message, "may not use security group sg-x") {
		t.Errorf("status = %s %q, ops %v", got.Status.Phase, got.Status.Message, g.vpc.ops)
	}
}
