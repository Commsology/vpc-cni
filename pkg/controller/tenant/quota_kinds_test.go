package tenant

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func lb(ns, name string, spec v1alpha1.VPCLoadBalancerSpec, g *v1alpha1.TenantGrant) *v1alpha1.VPCLoadBalancer {
	return &v1alpha1.VPCLoadBalancer{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("lb-" + ns + "-" + name)},
		Spec:       spec,
		Status:     v1alpha1.VPCLoadBalancerStatus{Tenant: g},
	}
}

func siteVPN(ns, name string, g *v1alpha1.TenantGrant) *v1alpha1.VPCSiteVPN {
	return &v1alpha1.VPCSiteVPN{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("vpn-" + ns + "-" + name)},
		Status:     v1alpha1.VPCSiteVPNStatus{Tenant: g},
	}
}

func TestTenant_CountsLoadBalancersAndSiteVPNsAndFlagsOverQuota(t *testing.T) {
	one := func(c v1alpha1.TenantCounts) *v1alpha1.TenantGrant {
		return &v1alpha1.TenantGrant{Tenant: "a", Counts: c}
	}
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Quota: v1alpha1.TenantQuota{LoadBalancers: i32(1), SiteVPNs: i32(0)}}),
		lb("x", "l1", v1alpha1.VPCLoadBalancerSpec{}, one(v1alpha1.TenantCounts{LoadBalancers: 1})),
		lb("x", "l2", v1alpha1.VPCLoadBalancerSpec{}, one(v1alpha1.TenantCounts{LoadBalancers: 1})),
		siteVPN("x", "v1", one(v1alpha1.TenantCounts{SiteVPNs: 1})))
	got := run(t, r, c, "a")
	if got.Status.Used.LoadBalancers != 2 || got.Status.Used.SiteVPNs != 1 {
		t.Fatalf("used = %+v, want 2 load balancers and 1 site VPN", got.Status.Used)
	}
	cd := cond(got, "OverQuota")
	if cd == nil || cd.Status != metav1.ConditionTrue || !strings.Contains(cd.Message, "loadBalancers 2/1") || !strings.Contains(cd.Message, "siteVPNs 1/0") {
		t.Fatalf("OverQuota = %v, want True naming both kinds", cd)
	}
}

func TestTenant_ALoadBalancerOfAnotherTenantIsAConflict(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}),
		tnt("b", 0, v1alpha1.TenantSpec{Namespaces: []string{"z"}}),
		lb("x", "l1", v1alpha1.VPCLoadBalancerSpec{}, &v1alpha1.TenantGrant{Tenant: "b", Counts: v1alpha1.TenantCounts{LoadBalancers: 1}}))
	cd := cond(run(t, r, c, "a"), "Conflict")
	if cd == nil || cd.Status != metav1.ConditionTrue || !strings.Contains(cd.Message, `owned by tenant "b"`) {
		t.Fatalf("Conflict = %v", cd)
	}
}

func TestTenant_DryRunNamesALoadBalancerOverQuota(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{DryRun: true, Namespaces: []string{"x"}, Quota: v1alpha1.TenantQuota{LoadBalancers: i32(0)}}),
		lb("x", "l1", v1alpha1.VPCLoadBalancerSpec{Listeners: []v1alpha1.LBListener{{Protocol: "tcp"}}}, nil))
	got := run(t, r, c, "a")
	if len(got.Status.WouldRefuse) != 1 || !strings.Contains(got.Status.WouldRefuse[0], "VPCLoadBalancer/x/l1") {
		t.Fatalf("wouldRefuse = %v, want the load balancer", got.Status.WouldRefuse)
	}
}

func TestTenant_OvercommitCoversLoadBalancersAndSiteVPNs(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Quota: v1alpha1.TenantQuota{LoadBalancers: i32(30), SiteVPNs: i32(5)}}),
		tnt("b", 0, v1alpha1.TenantSpec{Namespaces: []string{"y"}, Quota: v1alpha1.TenantQuota{LoadBalancers: i32(30), SiteVPNs: i32(5)}}))
	r.Limits.LoadBalancersPerRegion, r.Limits.SiteVPNsPerZone = 50, 3
	cd := cond(run(t, r, c, "a"), "Overcommitted")
	if cd == nil || cd.Status != metav1.ConditionTrue || !strings.Contains(cd.Message, "loadBalancers quota sum 60") || !strings.Contains(cd.Message, "siteVPNs quota sum 10") {
		t.Fatalf("Overcommitted = %v", cd)
	}
}
