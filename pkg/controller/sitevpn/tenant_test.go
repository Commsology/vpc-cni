package sitevpn

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

type openHeadroom struct{}

func (openHeadroom) Headroom(context.Context) (v1alpha1.AccountHeadroom, error) {
	return v1alpha1.AccountHeadroom{}, nil
}

func tenantFor(quota *int32) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "t", CreationTimestamp: metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))},
		Spec:       v1alpha1.TenantSpec{Namespaces: []string{"ns"}, Quota: v1alpha1.TenantQuota{SiteVPNs: quota}},
	}
}

func tenantRig(t *testing.T, quota *int32) (*Reconciler, *vpc.MockClient) {
	t.Helper()
	m := vpcWithSubnet()
	m.CreateVPNGatewayFn = func(_ context.Context, o vpc.CreateVPNGatewayOptions) (*vpc.VPNGateway, error) {
		return &vpc.VPNGateway{ID: "gw-1", Name: o.Name, Mode: o.Mode, Status: "pending"}, nil
	}
	vpn := siteVPN()
	vpn.UID = types.UID("uid-hq")
	r := newReconciler(m, vpn)
	if err := r.Create(context.Background(), syncedSubnet()); err != nil {
		t.Fatal(err)
	}
	if err := r.Create(context.Background(), tenantFor(quota)); err != nil {
		t.Fatal(err)
	}
	r.Tenants = &tenant.Admitter{Dir: &tenant.Directory{Reader: r.Client}, Reader: r.Client, Headroom: openHeadroom{}}
	return r, m
}

func getVPN(t *testing.T, r *Reconciler) *v1alpha1.VPCSiteVPN {
	t.Helper()
	got := &v1alpha1.VPCSiteVPN{}
	if err := r.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "hq"}, got); err != nil {
		t.Fatal(err)
	}
	return got
}

func one() *int32  { n := int32(1); return &n }
func zero() *int32 { n := int32(0); return &n }

func TestTenant_UnderQuotaMakesTheGatewayAndRecordsTheGrant(t *testing.T) {
	r, m := tenantRig(t, one())
	reconcileOnce(t, r)
	if m.CallCount("CreateVPNGateway") != 1 {
		t.Fatalf("want one VPN gateway made, got %d", m.CallCount("CreateVPNGateway"))
	}
	if g := getVPN(t, r).Status.Tenant; g == nil || g.Tenant != "t" || g.Counts.SiteVPNs != 1 {
		t.Fatalf("grant = %+v, want one site VPN for t", g)
	}
}

func TestTenant_OverQuotaMakesNothingAndWaits(t *testing.T) {
	r, m := tenantRig(t, zero())
	res := reconcileOnce(t, r)
	if m.CallCount("CreateVPNGateway") != 0 {
		t.Fatal("a VPN over quota must not reach the VPC")
	}
	got := getVPN(t, r)
	if got.Status.Phase != "Pending" || !strings.Contains(got.Status.Message, "QuotaExceeded: siteVPNs 0/0") {
		t.Errorf("status = %q %q", got.Status.Phase, got.Status.Message)
	}
	if res.RequeueAfter != 5*time.Minute {
		t.Errorf("requeue = %v, want 5m", res.RequeueAfter)
	}
}

func TestTenant_APlatformNamespaceIsNotLimited(t *testing.T) {
	m := vpcWithSubnet()
	m.CreateVPNGatewayFn = func(_ context.Context, o vpc.CreateVPNGatewayOptions) (*vpc.VPNGateway, error) {
		return &vpc.VPNGateway{ID: "gw-1", Name: o.Name, Mode: o.Mode, Status: "pending"}, nil
	}
	r := newReconciler(m, siteVPN())
	_ = r.Create(context.Background(), syncedSubnet())
	r.Tenants = &tenant.Admitter{Dir: &tenant.Directory{Reader: r.Client}, Reader: r.Client, Headroom: openHeadroom{}}
	reconcileOnce(t, r)
	if m.CallCount("CreateVPNGateway") != 1 || getVPN(t, r).Status.Tenant != nil {
		t.Fatal("a VPN in a platform namespace is made as before, with no grant")
	}
}

func TestTenant_AnAdoptedGatewayCountsAndMustBeOnTheAllowList(t *testing.T) {
	r, _ := tenantRig(t, one())
	vpn := getVPN(t, r)
	vpn.Spec.GatewayID = "gw-existing"
	res, stop, err := r.admitTenant(context.Background(), vpn)
	if err != nil || !stop {
		t.Fatalf("adopting a VPN gateway that is not on the allow list must stop: stop %v err %v", stop, err)
	}
	got := getVPN(t, r)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, "may not use VPN gateway gw-existing") {
		t.Errorf("status = %q %q (requeue %v)", got.Status.Phase, got.Status.Message, res.RequeueAfter)
	}
}
