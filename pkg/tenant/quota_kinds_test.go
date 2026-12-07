package tenant

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func lbIn(ns, name string, g *v1alpha1.TenantGrant) *v1alpha1.VPCLoadBalancer {
	return &v1alpha1.VPCLoadBalancer{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-lb-" + ns + "-" + name)},
		Spec: v1alpha1.VPCLoadBalancerSpec{
			Placement:        v1alpha1.LBPlacement{Network: "blue"},
			SecurityGroupIDs: []string{"sg-1"},
		},
		Status: v1alpha1.VPCLoadBalancerStatus{Tenant: g},
	}
}

func vpnIn(ns, name, provider string, g *v1alpha1.TenantGrant) *v1alpha1.VPCSiteVPN {
	return &v1alpha1.VPCSiteVPN{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-vpn-" + ns + "-" + name)},
		Spec:       v1alpha1.VPCSiteVPNSpec{Provider: provider},
		Status:     v1alpha1.VPCSiteVPNStatus{Tenant: g},
	}
}

func TestWantLoadBalancer_OnlyAVPCLoadBalancerCounts(t *testing.T) {
	lb := lbIn("x", "lb", nil)
	counts, uses := WantLoadBalancer(lb, true)
	if counts != (v1alpha1.TenantCounts{LoadBalancers: 1}) {
		t.Errorf("VPC engine counts = %+v, want one load balancer", counts)
	}
	if len(uses.Networks) != 1 || uses.Networks[0].Name != "blue" || len(uses.SecurityGroupIDs) != 1 || uses.SecurityGroupIDs[0] != "sg-1" {
		t.Errorf("uses = %+v, want network blue and group sg-1", uses)
	}
	if counts, _ := WantLoadBalancer(lb, false); counts != (v1alpha1.TenantCounts{}) {
		t.Errorf("a gateway-engine load balancer makes no VPC resource and counts zero, got %+v", counts)
	}
}

func TestWantSiteVPN_OnlyTheVPCProviderMakesAVPNGateway(t *testing.T) {
	adopted := vpnIn("x", "a", "vpc", nil)
	adopted.Spec.GatewayID = "gw-1"
	got, uses := WantSiteVPN(adopted)
	if got != (v1alpha1.TenantCounts{SiteVPNs: 1}) {
		t.Errorf("an adopted VPN gateway counts against the quota too, got %+v", got)
	}
	if len(uses.VPNGatewayIDs) != 1 || uses.VPNGatewayIDs[0] != "gw-1" {
		t.Errorf("an adopted VPN gateway is a use that must be on an allow list, got %+v", uses)
	}
	for provider, want := range map[string]int32{"": 1, "vpc": 1, "gateway": 0} {
		if got, _ := WantSiteVPN(vpnIn("x", "v", provider, nil)); got != (v1alpha1.TenantCounts{SiteVPNs: want}) {
			t.Errorf("provider %q counts %+v, want %d", provider, got, want)
		}
	}
}

func TestUsage_CountsLoadBalancersAndSiteVPNs(t *testing.T) {
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}),
		lbIn("x", "lb1", grant("a", v1alpha1.TenantCounts{LoadBalancers: 1})),
		lbIn("x", "lb2", grant("a", v1alpha1.TenantCounts{LoadBalancers: 1})),
		vpnIn("x", "v1", "vpc", grant("a", v1alpha1.TenantCounts{SiteVPNs: 1})))
	got, err := a.Usage(context.Background(), "a")
	if err != nil || got.LoadBalancers != 2 || got.SiteVPNs != 1 {
		t.Fatalf("usage = %+v, %v; want 2 load balancers and 1 site VPN", got, err)
	}
}

func TestAdmit_LoadBalancerQuota(t *testing.T) {
	old := lbIn("x", "old", grant("a", v1alpha1.TenantCounts{LoadBalancers: 1}))
	me := lbIn("x", "me", nil)
	want := v1alpha1.TenantCounts{LoadBalancers: 1}
	under := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{LoadBalancers: i32(2)}, v1alpha1.TenantAllow{}), old, me)
	if _, err := under.Admit(context.Background(), Request{Object: me, Want: want}); err != nil {
		t.Fatalf("under quota: %v", err)
	}
	at := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{LoadBalancers: i32(1)}, v1alpha1.TenantAllow{}), old, me)
	_, err := at.Admit(context.Background(), Request{Object: me, Want: want})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonQuotaExceeded || r.Message != "QuotaExceeded: loadBalancers 1/1" {
		t.Fatalf("at quota: %v", err)
	}
	zero := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{LoadBalancers: i32(0)}, v1alpha1.TenantAllow{}), me)
	if _, err := zero.Admit(context.Background(), Request{Object: me, Want: want}); err == nil {
		t.Fatal("a zero quota refuses the first one")
	}
	// A gateway-engine load balancer counts zero, so a full quota does not refuse it.
	gw := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{LoadBalancers: i32(1)}, v1alpha1.TenantAllow{}), old, me)
	if _, err := gw.Admit(context.Background(), Request{Object: me, Want: v1alpha1.TenantCounts{}}); err != nil {
		t.Fatalf("a gateway-engine load balancer needs no VPC quota: %v", err)
	}
}

func TestAdmit_SiteVPNQuota(t *testing.T) {
	old := vpnIn("x", "old", "vpc", grant("a", v1alpha1.TenantCounts{SiteVPNs: 2}))
	me := vpnIn("x", "me", "vpc", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{SiteVPNs: i32(2)}, v1alpha1.TenantAllow{}), old, me)
	_, err := a.Admit(context.Background(), Request{Object: me, Want: v1alpha1.TenantCounts{SiteVPNs: 1}})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonQuotaExceeded || r.Message != "QuotaExceeded: siteVPNs 2/2" {
		t.Fatalf("at quota: %v", err)
	}
}

func TestAdmit_AccountLimitForLoadBalancersAndSiteVPNs(t *testing.T) {
	at := metav1.NewTime(epoch)
	me := lbIn("x", "me", nil)
	h := &stubHeadroom{h: v1alpha1.AccountHeadroom{LoadBalancers: i32(0), SiteVPNs: i32(0), CheckedAt: &at}}
	a := admitterWith(t, h, teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	_, err := a.Admit(context.Background(), Request{Object: me, Want: v1alpha1.TenantCounts{LoadBalancers: 1}})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonAccountLimit || r.Message != "AccountLimit: loadBalancers 0 left in the region" {
		t.Fatalf("load balancer: %v", err)
	}
	vpn := vpnIn("x", "v", "vpc", nil)
	b := admitterWith(t, h, teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), vpn)
	_, err = b.Admit(context.Background(), Request{Object: vpn, Want: v1alpha1.TenantCounts{SiteVPNs: 1}})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonAccountLimit || r.Message != "AccountLimit: siteVPNs 0 left in the zone" {
		t.Fatalf("site VPN: %v", err)
	}
}

func TestAdmit_TwoLoadBalancersCannotTakeTheLastUnit(t *testing.T) {
	at := metav1.NewTime(epoch)
	h := &stubHeadroom{h: v1alpha1.AccountHeadroom{LoadBalancers: i32(1), CheckedAt: &at}}
	one, two := lbIn("x", "one", nil), lbIn("x", "two", nil)
	a := admitterWith(t, h, teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), one, two)
	want := v1alpha1.TenantCounts{LoadBalancers: 1}
	if _, err := a.Admit(context.Background(), Request{Object: one, Want: want}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := a.Admit(context.Background(), Request{Object: two, Want: want}); err == nil {
		t.Fatal("the second must see the first's growth and be refused")
	}
}

func TestParseAccountLimits_LoadBalancersAndSiteVPNs(t *testing.T) {
	got, err := ParseAccountLimits("")
	if err != nil || got.LoadBalancersPerRegion != 50 || got.SiteVPNsPerZone != 3 || got.SiteVPNsPerRegion != 9 {
		t.Fatalf("defaults = %+v, %v; want 50, 3 and 9", got, err)
	}
	got, err = ParseAccountLimits("loadBalancersPerRegion=20,siteVPNsPerZone=2,siteVPNsPerRegion=6")
	if err != nil || got.LoadBalancersPerRegion != 20 || got.SiteVPNsPerZone != 2 || got.SiteVPNsPerRegion != 6 {
		t.Fatalf("overrides = %+v, %v", got, err)
	}
}

func TestHeadroom_LoadBalancersAndSiteVPNs(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListLoadBalancersFn = func(context.Context) ([]vpc.LoadBalancer, error) {
		return make([]vpc.LoadBalancer, 3), nil
	}
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) {
		return []vpc.VPNGateway{{Zone: "eu-de-3"}, {Zone: "eu-de-1"}, {Zone: "eu-de-1"}}, nil
	}
	m.ListAllPublicAddressRangesFn = func(context.Context) ([]vpc.PublicAddressRange, error) { return nil, nil }
	c := &clock{t: epoch}
	h, err := readerWithVPC(m, c).Headroom(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 50 - reserve 5 - used 3 = 42 load balancers.
	if h.LoadBalancers == nil || *h.LoadBalancers != 42 {
		t.Errorf("load balancers = %v, want 42", h.LoadBalancers)
	}
	// Zone: 3 - reserve 1 - 1 in eu-de-3 = 1. Region: 9 - reserve 1 - 3 = 5. The lower, 1.
	if h.SiteVPNs == nil || *h.SiteVPNs != 1 {
		t.Errorf("site VPNs = %v, want 1 (the zone is the tighter limit)", h.SiteVPNs)
	}
}

func TestHeldLoadBalancerAndSiteVPN(t *testing.T) {
	lb := lbIn("x", "lb", nil)
	if HeldLoadBalancer(lb) != nil {
		t.Error("a load balancer with no VPC load balancer holds nothing")
	}
	lb.Status.VPCLoadBalancer = &v1alpha1.LBVPCStatus{ID: "lb-1"}
	if h := HeldLoadBalancer(lb); h == nil || h.LoadBalancers != 1 {
		t.Errorf("held = %+v, want one load balancer", h)
	}
	vpn := vpnIn("x", "v", "vpc", nil)
	if HeldSiteVPN(vpn) != nil {
		t.Error("a site VPN with no VPN gateway holds nothing")
	}
	vpn.Status.VPNGatewayID = "g-1"
	if h := HeldSiteVPN(vpn); h == nil || h.SiteVPNs != 1 {
		t.Errorf("held = %+v, want one VPN gateway", h)
	}
}

func TestWantLoadBalancer_ASubnetAndEveryPoolNetworkAreUses(t *testing.T) {
	lb := lbIn("x", "lb", nil)
	lb.Spec.Placement = v1alpha1.LBPlacement{SubnetID: "sub-9"}
	lb.Spec.Pools = []v1alpha1.LBPool{
		{Name: "a", Members: v1alpha1.LBMembers{Network: "net-a"}},
		{Name: "b", Members: v1alpha1.LBMembers{Network: "net-b"}},
		{Name: "c", Members: v1alpha1.LBMembers{Network: "net-a"}},
	}
	_, uses := WantLoadBalancer(lb, true)
	if len(uses.SubnetIDs) != 1 || uses.SubnetIDs[0] != "sub-9" {
		t.Errorf("a placement by subnet ID is a use, got %+v", uses.SubnetIDs)
	}
	var nets []string
	for _, n := range uses.Networks {
		nets = append(nets, n.Name)
	}
	if strings.Join(nets, ",") != "net-a,net-b" {
		t.Errorf("networks = %v, want each pool network once", nets)
	}
}

func TestAdmit_RefusesSubnetsAndVPNGatewaysNotOnTheAllowList(t *testing.T) {
	me := lbIn("x", "me", nil)
	for name, tc := range map[string]struct {
		uses Uses
		want string
	}{
		"subnet":      {Uses{SubnetIDs: []string{"sub-9"}}, "tenant \"a\" may not use VPC subnet sub-9"},
		"vpn gateway": {Uses{VPNGatewayIDs: []string{"gw-1"}}, "tenant \"a\" may not use VPN gateway gw-1"},
	} {
		a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
		_, err := a.Admit(context.Background(), Request{Object: me, Uses: tc.uses})
		if r, ok := AsRefusal(err); !ok || r.Reason != ReasonNotAllowed || r.Message != tc.want {
			t.Errorf("%s: err = %v, want NotAllowed %q", name, err, tc.want)
		}
	}
	allow := v1alpha1.TenantAllow{SubnetIDs: []string{"sub-9"}, VPNGatewayIDs: []string{"gw-1"}}
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, allow), me)
	if _, err := a.Admit(context.Background(), Request{Object: me, Uses: Uses{SubnetIDs: []string{"sub-9"}, VPNGatewayIDs: []string{"gw-1"}}}); err != nil {
		t.Errorf("listed IDs are allowed: %v", err)
	}
}
