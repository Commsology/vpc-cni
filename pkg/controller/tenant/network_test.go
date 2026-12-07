package tenant

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

func tenantNet(name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"})
	u.SetName(name)
	u.SetLabels(map[string]string{tenant.NetworkLabel: "a"})
	return u
}

func TestTenant_CountsItsNetworksAndFlagsOverQuota(t *testing.T) {
	r, c := setup(t, okHeadroom(),
		tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Quota: v1alpha1.TenantQuota{Networks: i32(1)}}),
		tenantNet("n1"), tenantNet("n2"))
	got := run(t, r, c, "a")
	if got.Status.Used.Networks != 2 {
		t.Fatalf("used = %+v, want 2 networks", got.Status.Used)
	}
	cd := cond(got, "OverQuota")
	if cd == nil || cd.Status != metav1.ConditionTrue || !strings.Contains(cd.Message, "networks 2/1") {
		t.Fatalf("OverQuota = %v", cd)
	}
}

func TestTenant_AnOverlappingAddressSpaceIsAConflict(t *testing.T) {
	a := tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Allow: v1alpha1.TenantAllow{AddressSpace: []string{"10.1.0.0/16"}}})
	b := tnt("b", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"y"}, Allow: v1alpha1.TenantAllow{AddressSpace: []string{"10.1.4.0/24"}}})
	r, c := setup(t, okHeadroom(), a, b)
	cd := cond(run(t, r, c, "b"), "Conflict")
	if cd == nil || cd.Status != metav1.ConditionTrue || !strings.Contains(cd.Message, `address space "10.1.4.0/24" overlaps tenant "a"`) {
		t.Fatalf("Conflict = %v", cd)
	}
}
