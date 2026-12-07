package tenant

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

var epoch = time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)

func tnt(name string, age time.Duration, spec v1alpha1.TenantSpec) v1alpha1.Tenant {
	return v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(epoch.Add(age))},
		Spec:       spec,
	}
}

func TestOwners_NamespaceInTwoTenantsOlderWins(t *testing.T) {
	older := tnt("b-older", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}})
	newer := tnt("a-newer", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"x", "y"}})
	owner, conflicts := Owners([]v1alpha1.Tenant{newer, older})
	if owner.Namespace["x"] != "b-older" || owner.Namespace["y"] != "a-newer" {
		t.Errorf("owners = %v, want x to the older tenant and y to the newer", owner.Namespace)
	}
	if got := conflicts["a-newer"]; len(got) != 1 || got[0] != `namespace "x" is already in tenant "b-older"` {
		t.Errorf("conflicts = %v", conflicts)
	}
	if len(conflicts["b-older"]) != 0 {
		t.Errorf("the older tenant must have no conflict, got %v", conflicts["b-older"])
	}
}

func TestOwners_SameAgeSortsByName(t *testing.T) {
	a := tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}})
	b := tnt("b", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}})
	owner, _ := Owners([]v1alpha1.Tenant{b, a})
	if owner.Namespace["x"] != "a" {
		t.Errorf("a tie goes to the lower name, got %q", owner.Namespace["x"])
	}
}

func TestOwners_SecurityGroupInTwoTenantsConflict(t *testing.T) {
	a := tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Allow: v1alpha1.TenantAllow{SecurityGroupIDs: []string{"sg-1"}}})
	b := tnt("b", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"y"}, Allow: v1alpha1.TenantAllow{SecurityGroupIDs: []string{"sg-1"}}})
	owner, conflicts := Owners([]v1alpha1.Tenant{a, b})
	if owner.SecurityGroup["sg-1"] != "a" {
		t.Errorf("sg-1 owner = %q, want a", owner.SecurityGroup["sg-1"])
	}
	if got := conflicts["b"]; len(got) != 1 || got[0] != `security group "sg-1" is already in tenant "a"` {
		t.Errorf("conflicts = %v", conflicts)
	}
}

func TestOwners_FloatingIPAndRangeConflict(t *testing.T) {
	a := tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Allow: v1alpha1.TenantAllow{FloatingIPIDs: []string{"fip-1"}, PublicAddressRangeIDs: []string{"par-1"}, Networks: []string{"net-1"}}})
	b := tnt("b", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"y"}, Allow: v1alpha1.TenantAllow{FloatingIPIDs: []string{"fip-1"}, PublicAddressRangeIDs: []string{"par-1"}, Networks: []string{"net-1"}}})
	_, conflicts := Owners([]v1alpha1.Tenant{a, b})
	if len(conflicts["b"]) != 3 {
		t.Errorf("want a conflict each for the floating IP, the range and the network, got %v", conflicts["b"])
	}
}

func TestOwners_SharedNetworkMayOverlap(t *testing.T) {
	a := tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, Allow: v1alpha1.TenantAllow{SharedNetworks: []string{"shared"}}})
	b := tnt("b", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"y"}, Allow: v1alpha1.TenantAllow{SharedNetworks: []string{"shared"}}})
	owner, conflicts := Owners([]v1alpha1.Tenant{a, b})
	if len(conflicts) != 0 {
		t.Errorf("a shared network must not conflict, got %v", conflicts)
	}
	if _, ok := owner.Network["shared"]; ok {
		t.Errorf("a shared network has no single owner")
	}
}

func dirWith(t *testing.T, tenants ...v1alpha1.Tenant) *Directory {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	b := fake.NewClientBuilder().WithScheme(s)
	for i := range tenants {
		b = b.WithObjects(&tenants[i])
	}
	return &Directory{Reader: b.Build()}
}

func TestTenantFor_PlatformNamespaceNil(t *testing.T) {
	d := dirWith(t, tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}))
	got, err := d.TenantFor(context.Background(), "other")
	if err != nil || got != nil {
		t.Errorf("TenantFor = %v, %v; want nil, nil for a platform namespace", got, err)
	}
}

func TestTenantFor_FindsOwner(t *testing.T) {
	d := dirWith(t, tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}))
	got, err := d.TenantFor(context.Background(), "x")
	if err != nil || got == nil || got.Name != "a" {
		t.Errorf("TenantFor = %v, %v; want tenant a", got, err)
	}
}

func TestTenantFor_LostNamespaceIsNil(t *testing.T) {
	d := dirWith(t,
		tnt("old", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}}),
		tnt("new", time.Hour, v1alpha1.TenantSpec{Namespaces: []string{"x"}}))
	got, _ := d.TenantFor(context.Background(), "x")
	if got == nil || got.Name != "old" {
		t.Errorf("the older tenant keeps the namespace, got %v", got)
	}
}

func TestTenantFor_DryRunIsNil(t *testing.T) {
	d := dirWith(t, tnt("a", 0, v1alpha1.TenantSpec{Namespaces: []string{"x"}, DryRun: true}))
	got, err := d.TenantFor(context.Background(), "x")
	if err != nil || got != nil {
		t.Errorf("a dry-run tenant must not enforce, got %v, %v", got, err)
	}
}
