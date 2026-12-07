package handler

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

func vmObj(ns, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "VPCVirtualMachine",
		"metadata": map[string]interface{}{"name": name, "namespace": ns},
	}}
}

func scopeFixture() *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{vpcvmGVR: "VPCVirtualMachineList"},
		vmObj("blue-a", "b1"), vmObj("blue-b", "b2"), vmObj("red-a", "r1"), vmObj("kube-system", "k1"))
}

func tenantCtx(ts ...auth.TenantAccess) context.Context {
	return auth.WithTenants(context.Background(), ts)
}

var blueAdmin = auth.TenantAccess{Name: "blue", Role: "admin", Namespaces: []string{"blue-a", "blue-b"}}
var blueViewer = auth.TenantAccess{Name: "blue", Role: "viewer", Namespaces: []string{"blue-a", "blue-b"}}

func names(l *unstructured.UnstructuredList) []string {
	var out []string
	for _, it := range l.Items {
		out = append(out, it.GetNamespace()+"/"+it.GetName())
	}
	return out
}

func TestDynFor_PlatformCallerGetsTheBaseClientUnchanged(t *testing.T) {
	base := scopeFixture()
	ctx := auth.WithPlatformAdmin(context.Background())
	if DynFor(ctx, base) != base {
		t.Fatal("a platform admin must get the client as it was")
	}
	if DynFor(context.Background(), base) != base {
		t.Fatal("a request with no tenant list is a platform request (the gate always sets one or the other)")
	}
}

func TestScopedDyn_ClusterWideListReturnsOnlyTheTenantsNamespaces(t *testing.T) {
	c := DynFor(tenantCtx(blueAdmin), scopeFixture())
	l, err := c.Resource(vpcvmGVR).Namespace("").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(l); len(got) != 2 || got[0] != "blue-a/b1" || got[1] != "blue-b/b2" {
		t.Fatalf("got %v, want only blue's two VMs", got)
	}
	l2, err := c.Resource(vpcvmGVR).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(l2.Items) != 2 {
		t.Fatalf("a list with no namespace call must be scoped the same way: %v %v", l2, err)
	}
}

func TestScopedDyn_AnotherTenantsNamespaceAnswersNotFound(t *testing.T) {
	c := DynFor(tenantCtx(blueAdmin), scopeFixture())
	ns := c.Resource(vpcvmGVR).Namespace("red-a")
	if _, err := ns.List(context.Background(), metav1.ListOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("list in red-a: %v, want NotFound", err)
	}
	if _, err := ns.Get(context.Background(), "r1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("get red-a/r1: %v, want NotFound", err)
	}
	// An ID that does not exist looks the same.
	if _, err := ns.Get(context.Background(), "nope", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("get red-a/nope: %v, want NotFound", err)
	}
	if _, err := c.Resource(vpcvmGVR).Namespace("kube-system").Get(context.Background(), "k1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("a platform namespace must answer NotFound: %v", err)
	}
}

func TestScopedDyn_OwnNamespaceReadsWork(t *testing.T) {
	c := DynFor(tenantCtx(blueViewer), scopeFixture())
	got, err := c.Resource(vpcvmGVR).Namespace("blue-a").Get(context.Background(), "b1", metav1.GetOptions{})
	if err != nil || got.GetName() != "b1" {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestScopedDyn_WritesNeedAnAdminOfTheOwningTenant(t *testing.T) {
	ctx := context.Background()
	viewer := DynFor(tenantCtx(blueViewer), scopeFixture())
	vns := viewer.Resource(vpcvmGVR).Namespace("blue-a")
	if _, err := vns.Create(ctx, vmObj("blue-a", "new"), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("viewer create: %v, want Forbidden", err)
	}
	if _, err := vns.Update(ctx, vmObj("blue-a", "b1"), metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("viewer update: %v, want Forbidden", err)
	}
	if _, err := vns.Patch(ctx, "b1", types.MergePatchType, []byte(`{}`), metav1.PatchOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("viewer patch: %v, want Forbidden", err)
	}
	if err := vns.Delete(ctx, "b1", metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("viewer delete: %v, want Forbidden", err)
	}

	admin := DynFor(tenantCtx(blueAdmin), scopeFixture())
	ans := admin.Resource(vpcvmGVR).Namespace("blue-a")
	if _, err := ans.Create(ctx, vmObj("blue-a", "new"), metav1.CreateOptions{}); err != nil {
		t.Errorf("admin create: %v", err)
	}
	if err := ans.Delete(ctx, "b1", metav1.DeleteOptions{}); err != nil {
		t.Errorf("admin delete: %v", err)
	}
	// A write into another tenant's namespace looks like a missing namespace.
	if _, err := admin.Resource(vpcvmGVR).Namespace("red-a").Create(ctx, vmObj("red-a", "x"), metav1.CreateOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("create in red-a: %v, want NotFound", err)
	}
	if err := admin.Resource(vpcvmGVR).Namespace("red-a").Delete(ctx, "r1", metav1.DeleteOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("delete in red-a: %v, want NotFound", err)
	}
}

func TestScopedDyn_AdminOfOneTenantAndViewerOfAnother(t *testing.T) {
	green := auth.TenantAccess{Name: "green", Role: "viewer", Namespaces: []string{"green-a"}}
	base := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{vpcvmGVR: "VPCVirtualMachineList"}, vmObj("green-a", "g1"), vmObj("blue-a", "b1"))
	c := DynFor(tenantCtx(blueAdmin, green), base)
	if _, err := c.Resource(vpcvmGVR).Namespace("green-a").Create(context.Background(), vmObj("green-a", "x"), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("write in the viewer tenant: %v, want Forbidden", err)
	}
	l, _ := c.Resource(vpcvmGVR).List(context.Background(), metav1.ListOptions{})
	if len(l.Items) != 2 {
		t.Errorf("both tenants' VMs should list, got %v", names(l))
	}
}

func TestScopedDyn_ClusterScopedAndBulkCallsAreRefused(t *testing.T) {
	ctx := context.Background()
	c := DynFor(tenantCtx(blueAdmin), scopeFixture())
	res := c.Resource(vpcvmGVR)
	if _, err := res.Get(ctx, "x", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("cluster-scoped get: %v, want Forbidden", err)
	}
	if _, err := res.Create(ctx, vmObj("", "x"), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("cluster-scoped create: %v, want Forbidden", err)
	}
	if err := res.Delete(ctx, "x", metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("cluster-scoped delete: %v, want Forbidden", err)
	}
	if _, err := res.Watch(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("watch: %v, want Forbidden", err)
	}
	if err := res.Namespace("blue-a").DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("delete collection: %v, want Forbidden", err)
	}
	if _, err := res.Namespace("blue-a").Apply(ctx, "b1", vmObj("blue-a", "b1"), metav1.ApplyOptions{FieldManager: "x"}); !apierrors.IsForbidden(err) {
		t.Errorf("apply: %v, want Forbidden", err)
	}
}

func TestScopedDyn_SubresourceWritesFollowTheSameRule(t *testing.T) {
	ctx := context.Background()
	viewer := DynFor(tenantCtx(blueViewer), scopeFixture())
	if _, err := viewer.Resource(vpcvmGVR).Namespace("blue-a").UpdateStatus(ctx, vmObj("blue-a", "b1"), metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("viewer status write: %v, want Forbidden", err)
	}
	admin := DynFor(tenantCtx(blueAdmin), scopeFixture())
	// Status is never written by a tenant, even an admin: the quota count is read from it.
	if _, err := admin.Resource(vpcvmGVR).Namespace("blue-a").UpdateStatus(ctx, vmObj("blue-a", "b1"), metav1.UpdateOptions{}); !apierrors.IsForbidden(err) {
		t.Errorf("admin status write: %v, want Forbidden", err)
	}
	if _, err := admin.Resource(vpcvmGVR).Namespace("blue-a").Update(ctx, vmObj("blue-a", "b1"), metav1.UpdateOptions{}, "status"); !apierrors.IsForbidden(err) {
		t.Errorf("admin update of the status subresource: %v, want Forbidden", err)
	}
}
