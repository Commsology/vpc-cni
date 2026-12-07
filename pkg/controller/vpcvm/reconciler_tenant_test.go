package vpcvm

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

type okHeadroom struct{}

func (okHeadroom) Headroom(context.Context) (v1alpha1.AccountHeadroom, error) {
	n := int32(100)
	return v1alpha1.AccountHeadroom{FloatingIPs: &n, PublicAddressRanges: &n}, nil
}

func i32(n int32) *int32 { return &n }

func team(spec v1alpha1.TenantSpec) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: spec}
}

func tenantVM(name string, sgs []string, fip bool) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a", UID: types.UID(name + "-uid")},
		Spec: v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{
			{Name: "blue", CUDNRef: "vlan250", SecurityGroups: sgs, FloatingIP: fip},
		}},
	}
}

func tenantReconciler(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(s)
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.VPCVirtualMachine{}, &v1alpha1.VirtualNetworkInterface{}).
		WithInterceptorFuncs(funcs).Build()
	return &Reconciler{
		Client: cl, Scheme: s, ClusterID: "c-1", Mode: rovs.ModeROVS,
		Tenants: &tenant.Admitter{Dir: &tenant.Directory{Reader: cl}, Reader: cl, Headroom: okHeadroom{}},
		NetworkResolver: func(context.Context, string, string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}, cl
}

func children(t *testing.T, cl client.Client) int {
	t.Helper()
	var l v1alpha1.VirtualNetworkInterfaceList
	if err := cl.List(context.Background(), &l); err != nil {
		t.Fatal(err)
	}
	return len(l.Items)
}

func allowAll() v1alpha1.TenantAllow {
	return v1alpha1.TenantAllow{Networks: []string{"vlan250"}, SecurityGroupIDs: []string{"sg-ok"}}
}

func TestReconcile_TenantNotAllowedSGNoChildCreated(t *testing.T) {
	vm := tenantVM("web", []string{"sg-other"}, false)
	r, cl := tenantReconciler(t, interceptor.Funcs{}, team(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: allowAll()}), vm)
	if _, err := r.Reconcile(ctx, reqFor(vm)); err != nil {
		t.Fatal(err)
	}
	var got v1alpha1.VPCVirtualMachine
	mustGet(t, cl, "web", "team-a", &got)
	if got.Status.Phase != "Failed" || !strings.Contains(condMsg(&got), `tenant "a" may not use security group sg-other`) {
		t.Fatalf("phase %q message %q, want Failed NotAllowed", got.Status.Phase, condMsg(&got))
	}
	if n := children(t, cl); n != 0 {
		t.Fatalf("%d child VNIs created for a refused VM", n)
	}
	if got.Status.Tenant != nil {
		t.Fatalf("a refused VM must hold no grant, got %+v", got.Status.Tenant)
	}
}

func TestReconcile_TenantQuotaPendingNoChild(t *testing.T) {
	vm := tenantVM("web", []string{"sg-ok"}, false)
	r, cl := tenantReconciler(t, interceptor.Funcs{},
		team(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: allowAll(), Quota: v1alpha1.TenantQuota{VMs: i32(0)}}), vm)
	res, err := r.Reconcile(ctx, reqFor(vm))
	if err != nil || res.RequeueAfter != 5*time.Minute {
		t.Fatalf("Reconcile = %+v, %v; want a 5 minute wait", res, err)
	}
	var got v1alpha1.VPCVirtualMachine
	mustGet(t, cl, "web", "team-a", &got)
	if got.Status.Phase != "Pending" || condMsg(&got) != "QuotaExceeded: vms 0/0" {
		t.Fatalf("phase %q message %q", got.Status.Phase, condMsg(&got))
	}
	if n := children(t, cl); n != 0 {
		t.Fatalf("%d child VNIs created while over quota", n)
	}
}

func TestReconcile_TenantGrantWrittenBeforeChild(t *testing.T) {
	vm := tenantVM("web", []string{"sg-ok"}, false)
	var mu sync.Mutex
	var grantAtCreate *v1alpha1.TenantGrant
	var cl client.Client
	funcs := interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(*v1alpha1.VirtualNetworkInterface); ok {
			var cur v1alpha1.VPCVirtualMachine
			if err := c.Get(ctx, types.NamespacedName{Name: "web", Namespace: "team-a"}, &cur); err == nil {
				mu.Lock()
				grantAtCreate = cur.Status.Tenant
				mu.Unlock()
			}
		}
		return c.Create(ctx, obj, opts...)
	}}
	r, c := tenantReconciler(t, funcs, team(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: allowAll()}), vm)
	cl = c
	if _, err := r.Reconcile(ctx, reqFor(vm)); err != nil {
		t.Fatal(err)
	}
	want := v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1, VNIs: 1}}
	if grantAtCreate == nil || *grantAtCreate != want {
		t.Fatalf("grant when the child VNI was created = %+v, want %+v written first", grantAtCreate, want)
	}
	if n := children(t, cl); n != 1 {
		t.Fatalf("%d child VNIs, want 1", n)
	}
}

func TestReconcile_TwoVMsLastFIP(t *testing.T) {
	one, two := tenantVM("one", []string{"sg-ok"}, true), tenantVM("two", []string{"sg-ok"}, true)
	r, cl := tenantReconciler(t, interceptor.Funcs{},
		team(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: allowAll(), Quota: v1alpha1.TenantQuota{FloatingIPs: i32(1)}}), one, two)
	for _, vm := range []*v1alpha1.VPCVirtualMachine{one, two} {
		if _, err := r.Reconcile(ctx, reqFor(vm)); err != nil {
			t.Fatal(err)
		}
	}
	var a, b v1alpha1.VPCVirtualMachine
	mustGet(t, cl, "one", "team-a", &a)
	mustGet(t, cl, "two", "team-a", &b)
	if a.Status.Tenant == nil || b.Status.Tenant != nil || b.Status.Phase != "Pending" || condMsg(&b) != "QuotaExceeded: floatingIPs 1/1" {
		t.Fatalf("one: grant %+v; two: grant %+v phase %q msg %q; want exactly one admitted", a.Status.Tenant, b.Status.Tenant, b.Status.Phase, condMsg(&b))
	}
}

func TestReconcile_PlatformNamespaceUnchanged(t *testing.T) {
	vm := tenantVM("web", []string{"sg-whatever"}, true)
	r, cl := tenantReconciler(t, interceptor.Funcs{}, team(v1alpha1.TenantSpec{Namespaces: []string{"other-ns"}}), vm)
	if _, err := r.Reconcile(ctx, reqFor(vm)); err != nil {
		t.Fatal(err)
	}
	var got v1alpha1.VPCVirtualMachine
	mustGet(t, cl, "web", "team-a", &got)
	if got.Status.Tenant != nil || got.Status.Phase == "Failed" || children(t, cl) != 1 {
		t.Fatalf("a platform namespace must take today's path: grant %+v phase %q children %d", got.Status.Tenant, got.Status.Phase, children(t, cl))
	}
}

func TestReconcile_RunningVMNoLongerAllowedKeepsVM(t *testing.T) {
	vm := tenantVM("web", []string{"sg-gone"}, false)
	vm.Status.VirtualMachineName = "web"
	vm.Status.Networks = []v1alpha1.VPCVMNetworkStatus{{Name: "blue", VNIName: "web-blue", Attached: true}}
	vm.Status.Tenant = &v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1, VNIs: 1}}
	child := &v1alpha1.VirtualNetworkInterface{ObjectMeta: metav1.ObjectMeta{Name: "web-blue", Namespace: "team-a"}}
	r, cl := tenantReconciler(t, interceptor.Funcs{}, team(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: allowAll()}), vm, child)
	if _, err := r.Reconcile(ctx, reqFor(vm)); err != nil {
		t.Fatal(err)
	}
	var got v1alpha1.VPCVirtualMachine
	mustGet(t, cl, "web", "team-a", &got)
	if got.Status.Phase != "Failed" || !strings.HasPrefix(condMsg(&got), "no longer allowed: ") {
		t.Fatalf("phase %q message %q, want Failed 'no longer allowed: …'", got.Status.Phase, condMsg(&got))
	}
	if got.Status.VirtualMachineName != "web" || children(t, cl) != 1 {
		t.Fatalf("a running VM and its VNI must be left alone")
	}
}

func TestReconcile_ExistingVMGrowthCheckedAndHeldRecorded(t *testing.T) {
	vm := tenantVM("web", []string{"sg-ok"}, true) // now wants a floating IP
	vm.Status.VirtualMachineName = "web"
	vm.Status.Networks = []v1alpha1.VPCVMNetworkStatus{{Name: "blue", VNIName: "web-blue", Attached: true}}
	r, cl := tenantReconciler(t, interceptor.Funcs{},
		team(v1alpha1.TenantSpec{Namespaces: []string{"team-a"}, Allow: allowAll(), Quota: v1alpha1.TenantQuota{FloatingIPs: i32(0)}}), vm)
	res, err := r.Reconcile(ctx, reqFor(vm))
	if err != nil || res.RequeueAfter != 5*time.Minute {
		t.Fatalf("Reconcile = %+v, %v", res, err)
	}
	var got v1alpha1.VPCVirtualMachine
	mustGet(t, cl, "web", "team-a", &got)
	held := v1alpha1.TenantGrant{Tenant: "a", Counts: v1alpha1.TenantCounts{VMs: 1, VNIs: 1}}
	if got.Status.Phase != "Pending" || got.Status.Tenant == nil || *got.Status.Tenant != held {
		t.Fatalf("phase %q grant %+v; the new floating IP must wait for quota, and what the VM holds must be recorded as %+v", got.Status.Phase, got.Status.Tenant, held)
	}
}
