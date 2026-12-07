package vni

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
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

func vniIn(name string, sgs []string, owner ...metav1.OwnerReference) *v1alpha1.VirtualNetworkInterface {
	return &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a", UID: types.UID(name + "-uid"), OwnerReferences: owner},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250, SecurityGroupIDs: sgs},
	}
}

func tenantVNIReconciler(t *testing.T, mode rovs.ClusterMode, objs ...client.Object) (*Reconciler, client.Client, *[]string) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.VirtualNetworkInterface{}).Build()
	var tenants []string
	m := &vpc.MockClient{
		Calls: make(map[string]int),
		CreateVNIFn: func(_ context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
			tenants = append(tenants, o.Tenant)
			return &vpc.VNI{ID: "vni-1", MACAddress: "02:00:00:00:00:01", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.0.0.5"}}, nil
		},
		GetVNIByNameFn: func(context.Context, string) (*vpc.VNI, error) { return nil, nil },
	}
	r := &Reconciler{
		Client: cl, Scheme: scheme, VPC: m, ROVS: &rovs.MockROVSClient{}, ClusterID: "c-1", Mode: mode,
		Tenants: &tenant.Admitter{Dir: &tenant.Directory{Reader: cl}, Reader: cl, Headroom: roomy{}},
	}
	return r, cl, &tenants
}

func reconcileVNI(t *testing.T, r *Reconciler, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: "team-a"}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func vniNow(t *testing.T, cl client.Client, name string) *v1alpha1.VirtualNetworkInterface {
	t.Helper()
	var got v1alpha1.VirtualNetworkInterface
	if err := cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "team-a"}, &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

func TestVNI_StandaloneNotAllowedSGFailed(t *testing.T) {
	for _, mode := range []rovs.ClusterMode{rovs.ModeROVS, rovs.ModeUnmanaged} {
		v := vniIn("v", []string{"sg-other"})
		r, cl, seen := tenantVNIReconciler(t, mode, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: v1alpha1.TenantAllow{SecurityGroupIDs: []string{"sg-ok"}}}), v)
		reconcileVNI(t, r, "v")
		got := vniNow(t, cl, "v")
		if got.Status.SyncStatus != "Failed" || !strings.Contains(got.Status.Message, `tenant "a" may not use security group sg-other`) {
			t.Errorf("%s: status %q message %q", mode, got.Status.SyncStatus, got.Status.Message)
		}
		if len(*seen) != 0 {
			t.Errorf("%s: CreateVNI called for a refused VNI", mode)
		}
	}
}

func TestVNI_StandaloneOverQuotaPendingThenTagged(t *testing.T) {
	v := vniIn("v", nil)
	r, cl, seen := tenantVNIReconciler(t, rovs.ModeROVS, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Quota: v1alpha1.TenantQuota{VNIs: i32(0)}}), v)
	res := reconcileVNI(t, r, "v")
	got := vniNow(t, cl, "v")
	if res.RequeueAfter != 5*time.Minute || got.Status.SyncStatus != "Pending" || got.Status.Message != "QuotaExceeded: vnis 0/0" || len(*seen) != 0 {
		t.Fatalf("requeue %v status %q message %q creates %d; want a 5 minute wait and no VNI", res.RequeueAfter, got.Status.SyncStatus, got.Status.Message, len(*seen))
	}
}

func TestVNI_StandaloneAdmittedGrantAndTag(t *testing.T) {
	v := vniIn("v", nil)
	r, cl, seen := tenantVNIReconciler(t, rovs.ModeROVS, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}}), v)
	reconcileVNI(t, r, "v")
	if len(*seen) != 1 || (*seen)[0] != "a" {
		t.Fatalf("CreateVNI tenants %v, want [a]", *seen)
	}
	want := v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VNIs: 1}}
	if g := vniNow(t, cl, "v").Status.Tenant; g == nil || *g != want {
		t.Fatalf("grant %+v, want %+v", g, want)
	}
}

func TestVNI_ChildOfVMTagged(t *testing.T) {
	for _, mode := range []rovs.ClusterMode{rovs.ModeROVS, rovs.ModeUnmanaged} {
		yes := true
		parent := &v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "team-a", UID: "vm-uid"}, Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue"}}},
			Status: v1alpha1.VPCVirtualMachineStatus{Tenant: &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1, VNIs: 1}}}}
		child := vniIn("vm-blue", nil, metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: "vm-uid", Controller: &yes})
		r, cl, seen := tenantVNIReconciler(t, mode, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Quota: v1alpha1.TenantQuota{VNIs: i32(0)}}), parent, child)
		reconcileVNI(t, r, "vm-blue")
		if len(*seen) != 1 || (*seen)[0] != "a" {
			t.Errorf("%s: child VNI tenants %v, want [a] (the VM already counts it, so quota does not block it)", mode, *seen)
		}
		if vniNow(t, cl, "vm-blue").Status.Tenant != nil {
			t.Errorf("%s: a child holds no grant of its own", mode)
		}
	}
}

func TestVNI_ChildWithUnlistedSGFailed(t *testing.T) {
	yes := true
	parent := &v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "team-a", UID: "vm-uid"}, Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue"}}},
		Status: v1alpha1.VPCVirtualMachineStatus{Tenant: &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1, VNIs: 1}}}}
	child := vniIn("vm-blue", []string{"sg-forged"}, metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: "vm-uid", Controller: &yes})
	r, cl, seen := tenantVNIReconciler(t, rovs.ModeROVS, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}}), parent, child)
	reconcileVNI(t, r, "vm-blue")
	if got := vniNow(t, cl, "vm-blue"); got.Status.SyncStatus != "Failed" || len(*seen) != 0 {
		t.Fatalf("status %q creates %d; a child's security groups must pass the allow list too", got.Status.SyncStatus, len(*seen))
	}
}

func TestVNI_PlatformNamespaceUnchanged(t *testing.T) {
	v := vniIn("v", []string{"sg-any"})
	r, cl, seen := tenantVNIReconciler(t, rovs.ModeROVS, teamA(v1alpha1.TenantSpec{Namespaces: []string{"other"}}), v)
	reconcileVNI(t, r, "v")
	if len(*seen) != 1 || (*seen)[0] != "" || vniNow(t, cl, "v").Status.Tenant != nil {
		t.Fatalf("a platform VNI carries no tenant: creates %v", *seen)
	}
}

func TestVNI_ForgedChildGoesThroughFullCheck(t *testing.T) {
	yes := true
	parent := &v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "team-a", UID: "vm-uid"}, Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue"}}}}
	forged := vniIn("sneaky", nil, metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: "vm-uid", Controller: &yes})
	r, cl, seen := tenantVNIReconciler(t, rovs.ModeROVS, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Quota: v1alpha1.TenantQuota{VNIs: i32(0)}}), parent, forged)
	reconcileVNI(t, r, "sneaky")
	if got := vniNow(t, cl, "sneaky"); got.Status.SyncStatus != "Pending" || len(*seen) != 0 {
		t.Fatalf("status %q creates %d; a VNI the VM would not make is checked against quota like any other", got.Status.SyncStatus, len(*seen))
	}
}

func TestVNI_HandMadeChildOfRefusedVMIsAdmitted(t *testing.T) {
	yes := true
	// The VM was refused: it holds no grant, so it covers no child.
	parent := &v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "team-a", UID: "vm-uid"}, Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue"}}}}
	child := vniIn("vm-blue", nil, metav1.OwnerReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "VPCVirtualMachine", Name: "vm", UID: "vm-uid", Controller: &yes})
	r, cl, seen := tenantVNIReconciler(t, rovs.ModeROVS, teamA(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Quota: v1alpha1.TenantQuota{VNIs: i32(0)}}), parent, child)
	reconcileVNI(t, r, "vm-blue")
	if got := vniNow(t, cl, "vm-blue"); got.Status.SyncStatus != "Pending" || len(*seen) != 0 {
		t.Fatalf("status %q creates %d; an interface for a VM that holds no grant is not free", got.Status.SyncStatus, len(*seen))
	}
}
