package tenant

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

type stubHeadroom struct {
	mu  sync.Mutex
	h   v1alpha1.AccountHeadroom
	err error
}

func (s *stubHeadroom) Headroom(context.Context) (v1alpha1.AccountHeadroom, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.h, s.err
}

func i32(n int32) *int32 { return &n }

func headroom(fips int32) *stubHeadroom {
	at := metav1.NewTime(epoch)
	return &stubHeadroom{h: v1alpha1.AccountHeadroom{FloatingIPs: i32(fips), PublicAddressRanges: i32(5), CheckedAt: &at}}
}

func vmIn(ns, name string, grant *v1alpha1.TenantGrant) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + ns + "-" + name)},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", FloatingIP: true}}},
		Status:     v1alpha1.VPCVirtualMachineStatus{Tenant: grant},
	}
}

func grant(tenant string, c v1alpha1.TenantCounts) *v1alpha1.TenantGrant {
	return &v1alpha1.TenantGrant{Tenant: tenant, Counts: c}
}

func admitterWith(t *testing.T, hr HeadroomSource, tenants []v1alpha1.Tenant, objs ...client.Object) *Admitter {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	b := fake.NewClientBuilder().WithScheme(s)
	for i := range tenants {
		b = b.WithObjects(&tenants[i])
	}
	r := b.WithObjects(objs...).Build()
	return &Admitter{Dir: &Directory{Reader: r}, Reader: r, Headroom: hr}
}

func udnExists(yes bool) func(context.Context, string, string) (bool, error) {
	return func(context.Context, string, string) (bool, error) { return yes, nil }
}

func teamA(q v1alpha1.TenantQuota, allow v1alpha1.TenantAllow) []v1alpha1.Tenant {
	return []v1alpha1.Tenant{tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Quota: q, Allow: allow})}
}

var oneFIP = v1alpha1.TenantCounts{FloatingIPs: 1}

func TestAdmit_UnderQuota(t *testing.T) {
	old := vmIn("x", "old", grant("a", v1alpha1.TenantCounts{FloatingIPs: 4}))
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(5)}, v1alpha1.TenantAllow{}), old, me)
	got, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP})
	if err != nil || got == nil || got.Tenant != "a" || got.Counts != oneFIP {
		t.Fatalf("Admit = %+v, %v; want a grant of one floating IP for a", got, err)
	}
}

func TestAdmit_AtQuotaRefused(t *testing.T) {
	old := vmIn("x", "old", grant("a", v1alpha1.TenantCounts{FloatingIPs: 5}))
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(5)}, v1alpha1.TenantAllow{}), old, me)
	_, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP})
	r, ok := AsRefusal(err)
	if !ok || r.Reason != ReasonQuotaExceeded || r.Message != "QuotaExceeded: floatingIPs 5/5" || !r.Waits() {
		t.Fatalf("err = %v, want a waiting QuotaExceeded refusal 'QuotaExceeded: floatingIPs 5/5'", err)
	}
}

func TestAdmit_NilQuotaNoLimit(t *testing.T) {
	old := vmIn("x", "old", grant("a", v1alpha1.TenantCounts{FloatingIPs: 500}))
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(1000), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), old, me)
	if _, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP}); err != nil {
		t.Fatalf("no quota means no limit, got %v", err)
	}
}

func TestAdmit_ZeroQuotaRefusesFirst(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(0)}, v1alpha1.TenantAllow{}), me)
	_, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonQuotaExceeded {
		t.Fatalf("err = %v, want QuotaExceeded for a quota of zero", err)
	}
}

func TestAdmit_ReAdmitSameObjectNoDoubleCount(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(1)}, v1alpha1.TenantAllow{}), me)
	first, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP}); err != nil {
		t.Fatalf("same object before its status is written: %v", err)
	}
	if _, err := a.Admit(context.Background(), Request{Object: me, Current: first, Want: oneFIP}); err != nil {
		t.Fatalf("same object with its grant: %v", err)
	}
}

func TestAdmit_ParallelCreatesOneWins(t *testing.T) {
	var objs []client.Object
	for i := 0; i < 20; i++ {
		objs = append(objs, vmIn("x", fmt.Sprintf("vm-%d", i), nil))
	}
	a := admitterWith(t, headroom(100), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(1)}, v1alpha1.TenantAllow{}), objs...)
	var admitted int32
	var wg sync.WaitGroup
	for _, o := range objs {
		wg.Add(1)
		go func(o client.Object) {
			defer wg.Done()
			if g, err := a.Admit(context.Background(), Request{Object: o, Want: oneFIP}); err == nil && g != nil {
				atomic.AddInt32(&admitted, 1)
			} else if _, ok := AsRefusal(err); !ok {
				t.Errorf("unexpected error %v", err)
			}
		}(o)
	}
	wg.Wait()
	if admitted != 1 {
		t.Fatalf("%d objects admitted with one floating IP left, want exactly 1", admitted)
	}
}

func TestAdmit_NotAllowedSecurityGroup(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{SecurityGroupIDs: []string{"sg-a"}}), me)
	_, err := a.Admit(context.Background(), Request{Object: me, Uses: Uses{SecurityGroupIDs: []string{"sg-a", "sg-b"}}})
	r, ok := AsRefusal(err)
	if !ok || r.Reason != ReasonNotAllowed || r.Message != `tenant "a" may not use security group sg-b` || r.Waits() {
		t.Fatalf("err = %v, want a final NotAllowed refusal for sg-b", err)
	}
}

func TestAdmit_NotAllowedNetworkFloatingIPAndRange(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	for _, c := range []struct {
		uses Uses
		want string
	}{
		{Uses{Networks: []NetworkRef{{Name: "n1", Kind: "ClusterUserDefinedNetwork"}}}, `tenant "a" may not use network n1`},
		{Uses{FloatingIPIDs: []string{"fip-1"}}, `tenant "a" may not use floating IP fip-1`},
		{Uses{PublicAddressRangeIDs: []string{"par-1"}}, `tenant "a" may not use public address range par-1`},
	} {
		_, err := a.Admit(context.Background(), Request{Object: me, Uses: c.uses})
		if r, ok := AsRefusal(err); !ok || r.Message != c.want {
			t.Errorf("err = %v, want %q", err, c.want)
		}
	}
}

func TestAdmit_SharedNetworkAllowed(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{SharedNetworks: []string{"shared"}, Networks: []string{"own"}}), me)
	uses := Uses{Networks: []NetworkRef{{Name: "shared", Kind: "ClusterUserDefinedNetwork"}, {Name: "own", Kind: "ClusterUserDefinedNetwork"}}}
	if _, err := a.Admit(context.Background(), Request{Object: me, Uses: uses}); err != nil {
		t.Fatalf("listed networks must pass: %v", err)
	}
}

func TestAdmit_OwnUDNAllowed(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	a.OwnUDN = udnExists(true)
	own := Uses{Networks: []NetworkRef{{Name: "u", Kind: "UserDefinedNetwork", Namespace: "x"}}}
	if _, err := a.Admit(context.Background(), Request{Object: me, Uses: own}); err != nil {
		t.Fatalf("a UDN in the tenant's own namespace needs no listing: %v", err)
	}
	other := Uses{Networks: []NetworkRef{{Name: "u", Kind: "UserDefinedNetwork", Namespace: "elsewhere"}}}
	if _, err := a.Admit(context.Background(), Request{Object: me, Uses: other}); err == nil {
		t.Fatal("a UDN in another namespace must be refused")
	}
}

func TestAdmit_OwnUDNMustExist(t *testing.T) {
	me := vmIn("x", "me", nil)
	own := Uses{Networks: []NetworkRef{{Name: "someone-elses-cudn", Kind: "UserDefinedNetwork", Namespace: "x"}}}
	// A gateway can say "UserDefinedNetwork" about a name that is really a
	// cluster-wide network. Only a UDN that exists in the namespace counts.
	for name, hook := range map[string]func(context.Context, string, string) (bool, error){
		"no such UDN":     udnExists(false),
		"no lookup wired": nil,
	} {
		a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
		a.OwnUDN = hook
		_, err := a.Admit(context.Background(), Request{Object: me, Uses: own})
		if r, ok := AsRefusal(err); !ok || r.Reason != ReasonNotAllowed {
			t.Errorf("%s: err = %v, want NotAllowed", name, err)
		}
	}
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	a.OwnUDN = func(context.Context, string, string) (bool, error) { return false, errors.New("api down") }
	_, err := a.Admit(context.Background(), Request{Object: me, Uses: own})
	if _, ok := AsRefusal(err); ok || err == nil {
		t.Errorf("a failed lookup is a retry, not a refusal: %v", err)
	}
}

func TestAdmit_NamespaceWithoutKindIsNotAnOwnUDN(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	// An uplink names a network and the namespace of its attachment. The same
	// name can be a cluster-wide network, so the namespace proves nothing.
	uplink := Uses{Networks: []NetworkRef{{Name: "someone-elses-cudn", Namespace: "x"}}}
	_, err := a.Admit(context.Background(), Request{Object: me, Uses: uplink})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonNotAllowed {
		t.Fatalf("err = %v, want NotAllowed: only a ref that says UserDefinedNetwork gets the own-namespace exception", err)
	}
	cluster := Uses{Networks: []NetworkRef{{Name: "someone-elses-cudn", Kind: "ClusterUserDefinedNetwork", Namespace: "x"}}}
	if _, err := a.Admit(context.Background(), Request{Object: me, Uses: cluster}); err == nil {
		t.Fatal("a cluster-wide network with a namespace filled in must still be refused")
	}
}

func TestAdmit_AccountLimitZeroHeadroom(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(0), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	_, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP})
	r, ok := AsRefusal(err)
	if !ok || r.Reason != ReasonAccountLimit || r.Message != "AccountLimit: floatingIPs 0 left in the zone" || !r.Waits() {
		t.Fatalf("err = %v, want a waiting AccountLimit refusal", err)
	}
}

func TestAdmit_AccountLimitCountsGrantsSinceRead(t *testing.T) {
	m1, m2 := vmIn("x", "m1", nil), vmIn("x", "m2", nil)
	a := admitterWith(t, headroom(1), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), m1, m2)
	if _, err := a.Admit(context.Background(), Request{Object: m1, Want: oneFIP}); err != nil {
		t.Fatal(err)
	}
	_, err := a.Admit(context.Background(), Request{Object: m2, Want: oneFIP})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonAccountLimit {
		t.Fatalf("err = %v, want AccountLimit once the one left was granted", err)
	}
}

func TestAdmit_AccountLimitResetsOnFreshRead(t *testing.T) {
	m1, m2 := vmIn("x", "m1", nil), vmIn("x", "m2", nil)
	hr := headroom(1)
	a := admitterWith(t, hr, teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), m1, m2)
	if _, err := a.Admit(context.Background(), Request{Object: m1, Want: oneFIP}); err != nil {
		t.Fatal(err)
	}
	later := metav1.NewTime(epoch.Add(time.Minute))
	hr.mu.Lock()
	hr.h.CheckedAt = &later
	hr.mu.Unlock()
	if _, err := a.Admit(context.Background(), Request{Object: m2, Want: oneFIP}); err != nil {
		t.Fatalf("a fresh headroom read already counts earlier grants: %v", err)
	}
}

func TestAdmit_PlatformNamespaceSkipsHeadroom(t *testing.T) {
	me := vmIn("platform-ns", "me", nil)
	hr := &stubHeadroom{err: errors.New("vpc down")}
	a := admitterWith(t, hr, teamA(v1alpha1.TenantQuota{FloatingIPs: i32(0)}, v1alpha1.TenantAllow{}), me)
	got, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP})
	if got != nil || err != nil {
		t.Fatalf("Admit = %v, %v; a platform namespace is not checked and may use the reserve", got, err)
	}
}

func TestAdmit_HeadroomErrorIsTransient(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, &stubHeadroom{err: errors.New("vpc down")}, teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	_, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP})
	if err == nil {
		t.Fatal("a failed headroom read must fail closed")
	}
	if _, ok := AsRefusal(err); ok {
		t.Fatalf("a failed read is a retry, not a refusal: %v", err)
	}
}

func TestAdmit_NoFloatingIPGrowthIgnoresHeadroomError(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, &stubHeadroom{err: errors.New("vpc down")}, teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	if _, err := a.Admit(context.Background(), Request{Object: me, Want: v1alpha1.TenantCounts{VMs: 1}}); err != nil {
		t.Fatalf("an object that takes no account-limited resource must not wait on headroom: %v", err)
	}
}

func TestAdmit_GrandfathersExistingResources(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(0), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(0)}, v1alpha1.TenantAllow{}), me)
	got, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP, Held: &oneFIP})
	if err != nil || got == nil || got.Counts != oneFIP {
		t.Fatalf("Admit = %+v, %v; an object already holding resources is granted what it holds", got, err)
	}
}

func TestAdmit_GrandfatherDoesNotCoverGrowth(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(0)}, v1alpha1.TenantAllow{}), me)
	held := v1alpha1.TenantCounts{VMs: 1, VNIs: 1}
	want := v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1}
	got, err := a.Admit(context.Background(), Request{Object: me, Want: want, Held: &held})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonQuotaExceeded {
		t.Fatalf("err = %v; only what the object holds is waved through, the new floating IP must pass quota", err)
	}
	if got == nil || got.Counts != held {
		t.Fatalf("grant = %+v; a refused object that holds resources still gets a grant for what it holds, so its usage is counted", got)
	}
	if u, _ := a.Usage(context.Background(), "a"); u != held {
		t.Fatalf("usage = %+v, want %+v", u, held)
	}
}

func TestAdmit_GrandfatherStillChecksAllowLists(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), me)
	held := v1alpha1.TenantCounts{VMs: 1}
	got, err := a.Admit(context.Background(), Request{Object: me, Want: held, Held: &held, Uses: Uses{SecurityGroupIDs: []string{"sg-x"}}})
	if _, ok := AsRefusal(err); !ok {
		t.Fatalf("allow lists still apply to existing objects, got %v", err)
	}
	if got == nil || got.Counts != held {
		t.Fatalf("grant = %+v; the held resources are counted even when the object is refused", got)
	}
}

func TestAdmit_StaleGrantFromDeletedTenantIgnored(t *testing.T) {
	me := vmIn("x", "me", nil)
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(0)}, v1alpha1.TenantAllow{}), me)
	_, err := a.Admit(context.Background(), Request{Object: me, Current: grant("gone", oneFIP), Want: oneFIP})
	if r, ok := AsRefusal(err); !ok || r.Reason != ReasonQuotaExceeded {
		t.Fatalf("err = %v; a grant from another tenant is not this tenant's, so quota applies", err)
	}
}

func TestAdmit_ShrinkNeverRefused(t *testing.T) {
	other := vmIn("x", "other", grant("a", v1alpha1.TenantCounts{FloatingIPs: 4}))
	me := vmIn("x", "me", grant("a", v1alpha1.TenantCounts{FloatingIPs: 2}))
	a := admitterWith(t, headroom(0), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(3)}, v1alpha1.TenantAllow{}), other, me)
	got, err := a.Admit(context.Background(), Request{Object: me, Current: me.Status.Tenant, Want: oneFIP})
	if err != nil || got == nil || got.Counts != oneFIP {
		t.Fatalf("Admit = %+v, %v; an object that shrinks is admitted even over quota", got, err)
	}
}

func TestCheck_DryRunTenantReportsButAdmitSkips(t *testing.T) {
	me := vmIn("x", "me", nil)
	tn := []v1alpha1.Tenant{tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, DryRun: true, Quota: v1alpha1.TenantQuota{FloatingIPs: i32(0)}})}
	a := admitterWith(t, headroom(10), tn, me)
	if err := a.Check(context.Background(), Request{Object: me, Want: oneFIP}); err == nil {
		t.Fatal("Check must report what a dry-run tenant would refuse")
	}
	if g, err := a.Admit(context.Background(), Request{Object: me, Want: oneFIP}); g != nil || err != nil {
		t.Fatalf("Admit = %v, %v; a dry-run tenant enforces nothing", g, err)
	}
}

func TestUsage_EqualsSumOverNamespaces(t *testing.T) {
	tn := []v1alpha1.Tenant{tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x", "y"}})}
	objs := []client.Object{
		vmIn("x", "v1", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1})),
		vmIn("y", "v2", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 2})),
		vmIn("z", "v3", grant("a", v1alpha1.TenantCounts{VMs: 1})), // other namespace
		vmIn("x", "v4", grant("b", v1alpha1.TenantCounts{VMs: 1})), // other tenant
		vmIn("x", "v5", nil), // no grant
		&v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "g", UID: "g1"},
			Status: v1alpha1.VPCNetworkGatewayStatus{Tenant: grant("a", v1alpha1.TenantCounts{Gateways: 1, VNIs: 1, PublicAddressRanges: 1})}},
	}
	a := admitterWith(t, headroom(1), tn, objs...)
	got, err := a.Usage(context.Background(), "a")
	want := v1alpha1.TenantCounts{VMs: 2, Gateways: 1, VNIs: 4, FloatingIPs: 1, PublicAddressRanges: 1}
	if err != nil || got != want {
		t.Fatalf("Usage = %+v, %v; want %+v", got, err, want)
	}
}

func TestUsage_ChildObjectsNotCounted(t *testing.T) {
	parent := vmIn("x", "vm", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 1}))
	yes := true
	child := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-blue", UID: "c1",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: parent.UID, Controller: &yes}}},
		Status: v1alpha1.VNIStatus{Tenant: grant("a", v1alpha1.TenantCounts{VNIs: 1})}}
	alone := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "s", UID: "s1"},
		Status: v1alpha1.VNIStatus{Tenant: grant("a", v1alpha1.TenantCounts{VNIs: 1})}}
	fip := &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "f", UID: "f1"},
		Status: v1alpha1.FloatingIPStatus{Tenant: grant("a", oneFIP)}}
	tn := []v1alpha1.Tenant{tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}})}
	a := admitterWith(t, headroom(1), tn, parent, child, alone, fip)
	got, err := a.Usage(context.Background(), "a")
	want := v1alpha1.TenantCounts{VMs: 1, VNIs: 2, FloatingIPs: 1}
	if err != nil || got != want {
		t.Fatalf("Usage = %+v, %v; want %+v (the VM's child VNI is counted once, by the VM)", got, err, want)
	}
}

func TestUsage_ChildrenBeyondParentGrantAreCounted(t *testing.T) {
	parent := vmIn("x", "vm", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1}))
	parent.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "blue", FloatingIP: true}, {Name: "green", FloatingIP: true}}
	yes := true
	owner := []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: parent.UID, Controller: &yes}}
	objs := []client.Object{parent}
	for _, n := range []string{"blue", "green"} {
		objs = append(objs, &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-" + n, UID: types.UID("v" + n), OwnerReferences: owner}})
		objs = append(objs, &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-" + n + "-fip", UID: types.UID("f" + n), OwnerReferences: owner}})
	}
	tn := []v1alpha1.Tenant{tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}})}
	a := admitterWith(t, headroom(1), tn, objs...)
	got, err := a.Usage(context.Background(), "a")
	want := v1alpha1.TenantCounts{VMs: 1, VNIs: 2, FloatingIPs: 2}
	if err != nil || got != want {
		t.Fatalf("Usage = %+v, %v; want %+v: the VM's grant covers one VNI and one floating IP, the second of each counts in full", got, err, want)
	}
}

func TestUsage_ForgedChildCountedByItsOwnGrant(t *testing.T) {
	parent := vmIn("x", "vm", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 1}))
	yes := true
	forged := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "sneaky", UID: "s1",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: parent.UID, Controller: &yes}}},
		Status: v1alpha1.VNIStatus{Tenant: grant("a", v1alpha1.TenantCounts{VNIs: 1})}}
	tn := []v1alpha1.Tenant{tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}})}
	a := admitterWith(t, headroom(1), tn, parent, forged)
	got, _ := a.Usage(context.Background(), "a")
	if want := (v1alpha1.TenantCounts{VMs: 1, VNIs: 2}); got != want {
		t.Fatalf("Usage = %+v, want %+v: a VNI the VM would not make is its own object", got, want)
	}
}

func TestCoveredByParent(t *testing.T) {
	yes := true
	mk := func(parent *v1alpha1.VPCVirtualMachine) (*Admitter, *v1alpha1.VirtualNetworkInterface, *v1alpha1.FloatingIP) {
		owner := []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: parent.UID, Controller: &yes}}
		vni := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-blue", UID: "c1", OwnerReferences: owner}}
		fip := &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-blue-fip", UID: "c2", OwnerReferences: owner}}
		return admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), parent, vni, fip), vni, fip
	}
	ctx := context.Background()

	a, vni, fip := mk(vmIn("x", "vm", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1})))
	if ok, err := a.CoveredByParent(ctx, vni); err != nil || !ok {
		t.Errorf("a VNI the VM's grant counts is covered, got %v, %v", ok, err)
	}
	if ok, err := a.CoveredByParent(ctx, fip); err != nil || !ok {
		t.Errorf("a floating IP the VM's grant counts is covered, got %v, %v", ok, err)
	}

	// A VM that was refused has no grant. Its hand-made children are not free.
	a, vni, fip = mk(vmIn("x", "vm", nil))
	if ok, _ := a.CoveredByParent(ctx, vni); ok {
		t.Error("a VM with no grant covers nothing")
	}
	if ok, _ := a.CoveredByParent(ctx, fip); ok {
		t.Error("a VM with no grant covers nothing")
	}

	// A grant with no floating IP does not cover a floating IP.
	a, vni, fip = mk(vmIn("x", "vm", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 1})))
	if ok, _ := a.CoveredByParent(ctx, vni); !ok {
		t.Error("the VNI is covered")
	}
	if ok, _ := a.CoveredByParent(ctx, fip); ok {
		t.Error("the grant counts no floating IP, so the floating IP is not covered")
	}
}

func TestAdmit_UncoveredChildDoesNotCountItselfTwice(t *testing.T) {
	yes := true
	parent := vmIn("x", "vm", nil)
	fip := &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-blue-fip", UID: "c2",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: parent.UID, Controller: &yes}}}}
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{FloatingIPs: i32(1)}, v1alpha1.TenantAllow{}), parent, fip)
	if _, err := a.Admit(context.Background(), Request{Object: fip, Want: oneFIP}); err != nil {
		t.Fatalf("one floating IP of quota one: %v", err)
	}
	if _, err := a.Admit(context.Background(), Request{Object: fip, Want: oneFIP}); err != nil {
		t.Fatalf("admitting the same object again must not count it against itself: %v", err)
	}
}

func TestCoveredByParent_OnlyAsManyAsTheGrantCounts(t *testing.T) {
	yes := true
	parent := vmIn("x", "vm", grant("a", v1alpha1.TenantCounts{VMs: 1, VNIs: 1}))
	parent.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "blue"}, {Name: "green"}} // green is Layer2 in practice: no VNI
	owner := []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: parent.UID, Controller: &yes}}
	blue := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-blue", UID: "b", OwnerReferences: owner}}
	green := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "vm-green", UID: "g", OwnerReferences: owner}}
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}), parent, blue, green)
	ctx := context.Background()
	if ok, _ := a.CoveredByParent(ctx, blue); !ok {
		t.Error("the first VNI is covered by a grant that counts one")
	}
	if ok, _ := a.CoveredByParent(ctx, green); ok {
		t.Error("a second VNI is beyond a grant that counts one, so a hand-made vm-green is not free")
	}
}
