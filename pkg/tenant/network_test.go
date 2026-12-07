package tenant

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func netTenant(name string, age time.Duration, namespaces []string, space []string, vmin, vmax int32, quota *int32) v1alpha1.Tenant {
	t := v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(epoch.Add(age))},
		Spec: v1alpha1.TenantSpec{
			Namespaces: namespaces,
			Allow:      v1alpha1.TenantAllow{AddressSpace: space},
			Quota:      v1alpha1.TenantQuota{Networks: quota},
		},
	}
	if vmax > 0 {
		t.Spec.Allow.VLANRange = &v1alpha1.VLANRange{Min: vmin, Max: vmax}
	}
	return t
}

func TestOwners_OverlappingAddressSpaceAndVLANRangesConflict(t *testing.T) {
	older := netTenant("a", 0, []string{"a-ns"}, []string{"10.1.0.0/16"}, 100, 199, nil)
	newer := netTenant("b", time.Hour, []string{"b-ns"}, []string{"10.1.4.0/24", "10.2.0.0/16"}, 150, 250, nil)
	owner, conflicts := Owners([]v1alpha1.Tenant{newer, older})
	got := strings.Join(conflicts["b"], "; ")
	if !strings.Contains(got, `address space "10.1.4.0/24" overlaps tenant "a"`) || !strings.Contains(got, `VLAN range 150-250 overlaps tenant "a"`) {
		t.Fatalf("conflicts = %q", got)
	}
	if len(conflicts["a"]) != 0 {
		t.Errorf("the older tenant keeps its space: %v", conflicts["a"])
	}
	if sp := owner.AddressSpaceOf("b"); len(sp) != 1 || sp[0].String() != "10.2.0.0/16" {
		t.Errorf("b keeps only the part that does not overlap, got %v", sp)
	}
	if r := owner.VLANRangeOf("b"); r != nil {
		t.Errorf("b's VLAN range is in conflict and is not honored, got %+v", r)
	}
	if r := owner.VLANRangeOf("a"); r == nil || r.Min != 100 || r.Max != 199 {
		t.Errorf("a's VLAN range = %+v", r)
	}
}

func TestOwners_DisjointSpaceAndRangesDoNotConflict(t *testing.T) {
	_, conflicts := Owners([]v1alpha1.Tenant{
		netTenant("a", 0, []string{"a-ns"}, []string{"10.1.0.0/16"}, 100, 199, nil),
		netTenant("b", time.Hour, []string{"b-ns"}, []string{"10.2.0.0/16"}, 200, 299, nil),
	})
	if len(conflicts) != 0 {
		t.Fatalf("conflicts = %v", conflicts)
	}
}

func TestCheckNetwork(t *testing.T) {
	a := netTenant("a", 0, []string{"a1", "a2"}, []string{"10.1.0.0/16"}, 100, 199, i32(2))
	b := netTenant("b", time.Hour, []string{"b1"}, []string{"10.2.0.0/16"}, 200, 299, nil)
	tenants := []v1alpha1.Tenant{a, b}
	owner, _ := Owners(tenants)
	ok := NetworkRequest{Tenant: "a", Name: "n3", CIDR: "10.1.2.0/24", VLAN: 120, Namespaces: []string{"a1"}, Older: 1}
	cases := map[string]struct {
		mutate func(*NetworkRequest)
		want   string
	}{
		"fits":                {func(*NetworkRequest) {}, ""},
		"cidr outside":        {func(r *NetworkRequest) { r.CIDR = "10.9.0.0/24" }, "outside the address space"},
		"cidr partly outside": {func(r *NetworkRequest) { r.CIDR = "10.0.0.0/8" }, "outside the address space"},
		"cidr of another":     {func(r *NetworkRequest) { r.CIDR = "10.2.1.0/24" }, "outside the address space"},
		"cidr garbage":        {func(r *NetworkRequest) { r.CIDR = "nope" }, "not a CIDR"},
		"vlan outside":        {func(r *NetworkRequest) { r.VLAN = 250 }, "outside the VLAN range"},
		"no namespaces":       {func(r *NetworkRequest) { r.Namespaces = nil }, "must name the namespaces"},
		"namespace of other":  {func(r *NetworkRequest) { r.Namespaces = []string{"a1", "b1"} }, `namespace "b1" is not in tenant "a"`},
		"over quota":          {func(r *NetworkRequest) { r.Older = 2 }, "QuotaExceeded: networks 2/2"},
		"unknown tenant":      {func(r *NetworkRequest) { r.Tenant = "ghost" }, `tenant "ghost" does not exist`},
	}
	for name, c := range cases {
		req := ok
		c.mutate(&req)
		err := CheckNetwork(tenants, owner, req)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: err = %v, want one mentioning %q", name, err, c.want)
		}
	}
}

func TestCheckNetwork_ANetworkWithNoVLANRangeOrSpaceIsRefused(t *testing.T) {
	a := netTenant("a", 0, []string{"a1"}, nil, 0, 0, nil)
	owner, _ := Owners([]v1alpha1.Tenant{a})
	err := CheckNetwork([]v1alpha1.Tenant{a}, owner, NetworkRequest{Tenant: "a", Name: "n", CIDR: "10.1.0.0/24", VLAN: 100, Namespaces: []string{"a1"}})
	if err == nil || !strings.Contains(err.Error(), "outside the address space") {
		t.Fatalf("a tenant with no address space may make no network, got %v", err)
	}
}

func labelledNet(name, tenant string) client.Object {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"})
	u.SetName(name)
	if tenant != "" {
		u.SetLabels(map[string]string{NetworkLabel: tenant})
	}
	return u
}

func TestUsage_CountsTheNetworksATenantMade(t *testing.T) {
	a := admitterWith(t, headroom(10), teamA(v1alpha1.TenantQuota{}, v1alpha1.TenantAllow{}),
		labelledNet("n1", "a"), labelledNet("n2", "a"), labelledNet("other", "b"), labelledNet("platform", ""))
	got, err := a.Usage(context.Background(), "a")
	if err != nil || got.Networks != 2 {
		t.Fatalf("usage = %+v, %v; want 2 networks", got, err)
	}
}
