package floatingip

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

type roomy struct{}

func (roomy) Headroom(context.Context) (v1alpha1.AccountHeadroom, error) {
	n := int32(100)
	return v1alpha1.AccountHeadroom{FloatingIPs: &n, PublicAddressRanges: &n}, nil
}

func i32(n int32) *int32 { return &n }

func teamA(spec v1alpha1.TenantSpec) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: spec}
}

func fipIn(name string, owner ...metav1.OwnerReference) *v1alpha1.FloatingIP {
	return &v1alpha1.FloatingIP{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a", UID: types.UID(name + "-uid"), OwnerReferences: owner},
		Spec:       v1alpha1.FloatingIPSpec{Zone: "eu-de-1", VNIID: "vni-1", Name: "my-fip"},
	}
}

func tenantFIPReconciler(t *testing.T, m *vpc.MockClient, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	s := newTestScheme()
	own := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Name: "my-vni", Namespace: "team-a"}, Status: v1alpha1.VNIStatus{VNIID: "vni-1"}}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(append(objs, own)...).WithStatusSubresource(&v1alpha1.FloatingIP{}, &v1alpha1.VirtualNetworkInterface{}).Build()
	return &Reconciler{
		Client: cl, Scheme: s, VPC: m, ClusterID: "c-1",
		Tenants: &tenant.Admitter{Dir: &tenant.Directory{Reader: cl}, Reader: cl, Headroom: roomy{}},
	}, cl
}

func createMock(tenants *[]string) *vpc.MockClient {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) { return nil, nil }
	m.CreateFloatingIPFn = func(_ context.Context, o vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		*tenants = append(*tenants, o.Tenant)
		return &vpc.FloatingIP{ID: "fip-1", Address: "52.0.0.1", Target: o.VNIID}, nil
	}
	return m
}

func reconcileFIP(t *testing.T, r *Reconciler, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: "team-a"}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func fipNow(t *testing.T, cl client.Client, name string) *v1alpha1.FloatingIP {
	t.Helper()
	var got v1alpha1.FloatingIP
	if err := cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "team-a"}, &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

func TestFIP_StandaloneOverQuotaPending(t *testing.T) {
	var seen []string
	f := fipIn("f")
	r, cl := tenantFIPReconciler(t, createMock(&seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Quota: v1alpha1.TenantQuota{FloatingIPs: i32(0)}}), f)
	res := reconcileFIP(t, r, "f")
	got := fipNow(t, cl, "f")
	if res.RequeueAfter != 5*time.Minute || got.Status.SyncStatus != "Pending" || got.Status.Message != "QuotaExceeded: floatingIPs 0/0" || len(seen) != 0 {
		t.Fatalf("requeue %v status %q message %q creates %d", res.RequeueAfter, got.Status.SyncStatus, got.Status.Message, len(seen))
	}
}

func TestFIP_StandaloneAdmittedGrantAndTag(t *testing.T) {
	var seen []string
	f := fipIn("f")
	r, cl := tenantFIPReconciler(t, createMock(&seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}}), f)
	reconcileFIP(t, r, "f")
	want := v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{FloatingIPs: 1}}
	if g := fipNow(t, cl, "f").Status.Tenant; g == nil || *g != want || len(seen) != 1 || seen[0] != "a" {
		t.Fatalf("grant %+v creates %v, want %+v and [a]", g, seen, want)
	}
}

func TestFIP_ChildOfVMNotAdmittedButTagged(t *testing.T) {
	var seen []string
	yes := true
	parent := &v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "team-a", UID: "vm-uid"}, Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", FloatingIP: true}}},
		Status: v1alpha1.VPCVirtualMachineStatus{Tenant: &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1, VNIs: 1, FloatingIPs: 1}}}}
	child := fipIn("vm-blue-fip", metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: "vm-uid", Controller: &yes})
	r, cl := tenantFIPReconciler(t, createMock(&seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Quota: v1alpha1.TenantQuota{FloatingIPs: i32(0)}}), parent, child)
	reconcileFIP(t, r, "vm-blue-fip")
	if len(seen) != 1 || seen[0] != "a" || fipNow(t, cl, "vm-blue-fip").Status.Tenant != nil {
		t.Fatalf("creates %v; a VM's floating IP is counted by the VM, tagged for the tenant, and holds no grant", seen)
	}
}

func adoptMock(updates *int) *vpc.MockClient {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{{ID: "fip-ext", Name: "my-fip", CRN: "crn:ext", Address: "52.0.0.9"}}, nil
	}
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return []string{vpc.ClusterTag("c-1")}, nil }
	m.UpdateFloatingIPFn = func(_ context.Context, id string, _ vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		*updates++
		return &vpc.FloatingIP{ID: id}, nil
	}
	return m
}

func TestFIP_AdoptedIDNotAllowedFailed(t *testing.T) {
	updates := 0
	r, cl := tenantFIPReconciler(t, adoptMock(&updates), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}}), fipIn("f"))
	reconcileFIP(t, r, "f")
	got := fipNow(t, cl, "f")
	if got.Status.SyncStatus != "Failed" || got.Status.Message != `tenant "a" may not use floating IP fip-ext` || got.Status.FIPID != "" || updates != 0 {
		t.Fatalf("status %q message %q fipID %q updates %d; adopting an unlisted floating IP must change nothing", got.Status.SyncStatus, got.Status.Message, got.Status.FIPID, updates)
	}
	if u, _ := r.Tenants.Usage(context.Background(), "a"); u.FloatingIPs != 0 {
		t.Fatalf("usage %+v; a refused adoption holds nothing", u)
	}
}

func TestFIP_AdoptedIDAllowedCountsZero(t *testing.T) {
	updates := 0
	r, cl := tenantFIPReconciler(t, adoptMock(&updates), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: v1alpha1.TenantAllow{FloatingIPIDs: []string{"fip-ext"}}}), fipIn("f"))
	reconcileFIP(t, r, "f")
	got := fipNow(t, cl, "f")
	if got.Status.FIPID != "fip-ext" || !got.Status.Adopted || got.Status.Tenant == nil || got.Status.Tenant.Counts.FloatingIPs != 0 {
		t.Fatalf("status %+v; an adopted floating IP is used, not made, so it counts zero", got.Status)
	}
}

func TestFIP_PlatformNamespaceUnchanged(t *testing.T) {
	var seen []string
	r, cl := tenantFIPReconciler(t, createMock(&seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"other"}}), fipIn("f"))
	reconcileFIP(t, r, "f")
	if len(seen) != 1 || seen[0] != "" || fipNow(t, cl, "f").Status.Tenant != nil {
		t.Fatalf("creates %v; a platform floating IP carries no tenant", seen)
	}
}

func TestFIP_HandMadeChildOfRefusedVMIsAdmitted(t *testing.T) {
	var seen []string
	yes := true
	// The VM was refused: it holds no grant, so it covers no child.
	parent := &v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "team-a", UID: "vm-uid"},
		Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", FloatingIP: true}}}}
	child := fipIn("vm-blue-fip", metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: "vm-uid", Controller: &yes})
	r, cl := tenantFIPReconciler(t, createMock(&seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Quota: v1alpha1.TenantQuota{FloatingIPs: i32(0)}}), parent, child)
	reconcileFIP(t, r, "vm-blue-fip")
	if got := fipNow(t, cl, "vm-blue-fip"); got.Status.SyncStatus != "Pending" || len(seen) != 0 {
		t.Fatalf("status %q creates %v; a floating IP for a VM that holds no grant is not free", got.Status.SyncStatus, seen)
	}
}

func tagMock(tags map[string][]string, seen *[]string) *vpc.MockClient {
	m := createMock(seen)
	m.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) { return &vpc.VNI{ID: id, CRN: "crn:" + id}, nil }
	m.ListAttachedTagsFn = func(_ context.Context, crn string) ([]string, error) { return tags[crn], nil }
	return m
}

func TestFIP_TargetVNIOfAnotherTenantRefused(t *testing.T) {
	var seen []string
	f := fipIn("f")
	f.Spec.VNIID = "vni-b" // no VNI object in this namespace has it
	r, cl := tenantFIPReconciler(t, tagMock(map[string][]string{"crn:vni-b": {"rovs-tenant:b"}}, &seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}}), f)
	reconcileFIP(t, r, "f")
	got := fipNow(t, cl, "f")
	if got.Status.SyncStatus != "Failed" || got.Status.Message != `tenant "a" may not use network interface vni-b` || len(seen) != 0 {
		t.Fatalf("status %q message %q creates %v", got.Status.SyncStatus, got.Status.Message, seen)
	}
}

func TestFIP_TargetVNIUntaggedRefused(t *testing.T) {
	var seen []string
	f := fipIn("f")
	f.Spec.VNIID = "vni-x"
	r, cl := tenantFIPReconciler(t, tagMock(nil, &seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}}), f)
	reconcileFIP(t, r, "f")
	if got := fipNow(t, cl, "f"); got.Status.SyncStatus != "Failed" || len(seen) != 0 {
		t.Fatalf("status %q creates %v; a VNI with no tenant tag and no object here is not this tenant's", got.Status.SyncStatus, seen)
	}
}

func TestFIP_TargetVNITaggedForThisTenantAllowed(t *testing.T) {
	var seen []string
	f := fipIn("f")
	f.Spec.VNIID = "vni-t"
	r, cl := tenantFIPReconciler(t, tagMock(map[string][]string{"crn:vni-t": {"rovs-tenant:a"}}, &seen), teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}}), f)
	reconcileFIP(t, r, "f")
	if got := fipNow(t, cl, "f"); got.Status.FIPID != "fip-1" || len(seen) != 1 {
		t.Fatalf("status %+v creates %v", got.Status, seen)
	}
}
