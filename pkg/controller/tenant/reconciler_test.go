package tenant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

var epoch = time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)

type fakeHeadroom struct {
	h    v1alpha1.AccountHeadroom
	err  error
	last *v1alpha1.AccountHeadroom
}

func (f *fakeHeadroom) Headroom(context.Context) (v1alpha1.AccountHeadroom, error) { return f.h, f.err }
func (f *fakeHeadroom) Last() (v1alpha1.AccountHeadroom, bool) {
	if f.last == nil {
		return v1alpha1.AccountHeadroom{}, false
	}
	return *f.last, true
}

func i32(n int32) *int32 { return &n }

func tnt(name string, age time.Duration, spec v1alpha1.TenantSpec) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(epoch.Add(age))}, Spec: spec}
}

func vm(ns, name string, g *v1alpha1.TenantGrant) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(ns + "-" + name)},
		Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{
			{Name: "n", CUDNRef: "net", SecurityGroups: []string{"sg-1"}},
		}},
		Status: v1alpha1.VPCVirtualMachineStatus{Tenant: g},
	}
}

func setup(t *testing.T, hr *fakeHeadroom, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&v1alpha1.Tenant{}).Build()
	r := &Reconciler{
		Client:   c,
		Admit:    &tenant.Admitter{Dir: &tenant.Directory{Reader: c}, Reader: c, Headroom: hr},
		Headroom: hr,
		Limits:   tenant.AccountLimits{FloatingIPsPerZone: 40, PublicAddressRangesPerRegion: 5, PlatformReservePercent: 10},
		NetworkResolver: func(context.Context, string, string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet"}, nil
		},
	}
	return r, c
}

func run(t *testing.T, r *Reconciler, c client.Client, name string) *v1alpha1.Tenant {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.RequeueAfter != time.Minute {
		t.Errorf("RequeueAfter = %v, want 1m", res.RequeueAfter)
	}
	var got v1alpha1.Tenant
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

func cond(t *v1alpha1.Tenant, typ string) *metav1.Condition {
	return meta.FindStatusCondition(t.Status.Conditions, typ)
}

func okHeadroom() *fakeHeadroom {
	return &fakeHeadroom{h: v1alpha1.AccountHeadroom{FloatingIPs: i32(30), PublicAddressRanges: i32(3)}}
}

func TestTenant_UsedFromGrants(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}),
		vm("x", "v1", &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1}}),
		vm("x", "v2", &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1}}))
	got := run(t, r, c, "a")
	if want := (v1alpha1.TenantCounts{VMs: 2, VNIs: 1, FloatingIPs: 1}); got.Status.Used != want {
		t.Fatalf("used = %+v, want %+v", got.Status.Used, want)
	}
	if c := cond(got, "Ready"); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("Ready = %v, want True", c)
	}
}

func TestTenant_ConflictOnNewerTenant(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("older", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}),
		tnt("newer", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"x", "y"}}))
	if cd := cond(run(t, r, c, "older"), "Conflict"); cd == nil || cd.Status != metav1.ConditionFalse {
		t.Errorf("the older tenant keeps the namespace, Conflict = %v", cd)
	}
	got := run(t, r, c, "newer")
	cd := cond(got, "Conflict")
	if cd == nil || cd.Status != metav1.ConditionTrue || !strings.Contains(cd.Message, `namespace "x" is already in tenant "older"`) {
		t.Fatalf("Conflict = %v, want True naming the namespace and the older tenant", cd)
	}
	if rd := cond(got, "Ready"); rd == nil || rd.Status != metav1.ConditionFalse {
		t.Errorf("Ready = %v, want False while in conflict", rd)
	}
}

func TestTenant_NamespaceMovedWithResourcesConflict(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}),
		tnt("b", 0, v1alpha1.TenantSpec{Namespaces: []string{"z"}}),
		vm("x", "v1", &v1alpha1.TenantGrant{Tenant: "b", Counts: v1alpha1.TenantCounts{VMs: 1}}),
		vm("x", "v2", &v1alpha1.TenantGrant{Tenant: "b", Counts: v1alpha1.TenantCounts{VMs: 1}}))
	got := run(t, r, c, "a")
	cd := cond(got, "Conflict")
	if cd == nil || cd.Status != metav1.ConditionTrue || !strings.Contains(cd.Message, `namespace "x" has 2 resources owned by tenant "b"`) {
		t.Fatalf("Conflict = %v", cd)
	}
	if got.Status.Used.VMs != 0 {
		t.Errorf("used = %+v; another tenant's grants are not this tenant's usage", got.Status.Used)
	}
}

func TestTenant_OverQuotaAfterLowering(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Quota: v1alpha1.TenantQuota{VMs: i32(1)}}),
		vm("x", "v1", &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1}}),
		vm("x", "v2", &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1}}))
	cd := cond(run(t, r, c, "a"), "OverQuota")
	if cd == nil || cd.Status != metav1.ConditionTrue || cd.Message != "vms 2/1" {
		t.Fatalf("OverQuota = %v, want True 'vms 2/1'", cd)
	}
}

func TestTenant_AdoptExistingOverQuota(t *testing.T) {
	existing := vm("x", "v1", &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1}})
	existing.Status.Phase = "Running"
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Quota: v1alpha1.TenantQuota{VMs: i32(0)}}), existing)
	got := run(t, r, c, "a")
	if cd := cond(got, "OverQuota"); cd == nil || cd.Status != metav1.ConditionTrue {
		t.Fatalf("OverQuota = %v, want True", cd)
	}
	var vmNow v1alpha1.VPCVirtualMachine
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(existing), &vmNow); err != nil || vmNow.Status.Phase != "Running" {
		t.Fatalf("a running VM must keep running when its tenant is over quota: %v, phase %q", err, vmNow.Status.Phase)
	}
}

func TestTenant_Overcommitted(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Quota: v1alpha1.TenantQuota{FloatingIPs: i32(30)}}),
		tnt("b", 0, v1alpha1.TenantSpec{Namespaces: []string{"y"}, Quota: v1alpha1.TenantQuota{FloatingIPs: i32(30)}}))
	got := run(t, r, c, "a")
	cd := cond(got, "Overcommitted")
	if cd == nil || cd.Status != metav1.ConditionTrue || cd.Message != "floatingIPs quota sum 60, account limit 40" {
		t.Fatalf("Overcommitted = %v", cd)
	}
	if rd := cond(got, "Ready"); rd == nil || rd.Status != metav1.ConditionTrue {
		t.Errorf("Overcommitted is a warning only, Ready = %v", rd)
	}
}

func TestTenant_DryRunListsWouldRefuse(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, DryRun: true, Allow: v1alpha1.TenantAllow{Networks: []string{"net"}}}),
		vm("x", "v1", nil))
	got := run(t, r, c, "a")
	want := `VPCVirtualMachine/x/v1: tenant "a" may not use security group sg-1`
	if len(got.Status.WouldRefuse) != 1 || got.Status.WouldRefuse[0] != want {
		t.Fatalf("wouldRefuse = %v, want [%s]", got.Status.WouldRefuse, want)
	}
	var vmNow v1alpha1.VPCVirtualMachine
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "x", Name: "v1"}, &vmNow); err != nil || vmNow.Status.Tenant != nil {
		t.Fatalf("dry run must change nothing on the object, got %v %+v", err, vmNow.Status.Tenant)
	}
}

func TestTenant_NotDryRunClearsWouldRefuse(t *testing.T) {
	a := tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}})
	a.Status.WouldRefuse = []string{"old"}
	r, c := setup(t, okHeadroom(), a)
	if got := run(t, r, c, "a"); len(got.Status.WouldRefuse) != 0 {
		t.Fatalf("wouldRefuse = %v, want empty outside dry run", got.Status.WouldRefuse)
	}
}

func TestTenant_HeadroomCopiedToStatus(t *testing.T) {
	r, c := setup(t, okHeadroom(), tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}))
	got := run(t, r, c, "a")
	if h := got.Status.Headroom; h.FloatingIPs == nil || *h.FloatingIPs != 30 || h.PublicAddressRanges == nil || *h.PublicAddressRanges != 3 {
		t.Fatalf("headroom = %+v", h)
	}
}

func TestTenant_HeadroomErrorKeepsLast(t *testing.T) {
	last := v1alpha1.AccountHeadroom{FloatingIPs: i32(7)}
	hr := &fakeHeadroom{err: errors.New("vpc down"), last: &last}
	r, c := setup(t, hr, tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}))
	got := run(t, r, c, "a")
	if h := got.Status.Headroom; h.FloatingIPs == nil || *h.FloatingIPs != 7 {
		t.Fatalf("headroom = %+v, want the last good value", h)
	}
}

func TestTenantDelete_NothingDeleted(t *testing.T) {
	v := vm("x", "v1", &v1alpha1.TenantGrant{Tenant: "gone", Counts: v1alpha1.TenantCounts{VMs: 1}})
	r, c := setup(t, okHeadroom(), v)
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gone"}})
	if err != nil || res.RequeueAfter != 0 {
		t.Fatalf("Reconcile of a deleted tenant = %v, %v; want a quiet success", res, err)
	}
	var still v1alpha1.VPCVirtualMachine
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(v), &still); err != nil && apierrors.IsNotFound(err) {
		t.Fatal("deleting a Tenant must not delete the objects in its namespaces")
	}
}
