package cudn

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var tenantEpoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func blue(quota *int32) *v1alpha1.Tenant {
	return &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "blue", CreationTimestamp: metav1.NewTime(tenantEpoch)},
		Spec: v1alpha1.TenantSpec{
			Namespaces: []string{"blue-a", "blue-b"},
			Allow:      v1alpha1.TenantAllow{AddressSpace: []string{"10.1.0.0/16"}, VLANRange: &v1alpha1.VLANRange{Min: 100, Max: 199}},
			Quota:      v1alpha1.TenantQuota{Networks: quota},
		},
	}
}

func tenantCUDN(name, cidr, vlan string, age time.Duration, namespaces ...string) *unstructured.Unstructured {
	c := makeTestCUDN(name, "Localnet", map[string]string{
		annotations.CIDR: cidr, annotations.VLANID: vlan, annotations.SecurityGroupIDs: "sg-1", annotations.ACLID: "acl-1",
	})
	c.SetLabels(map[string]string{tenant.NetworkLabel: "blue"})
	c.SetCreationTimestamp(metav1.NewTime(tenantEpoch.Add(age)))
	values := make([]interface{}, len(namespaces))
	for i, ns := range namespaces {
		values[i] = ns
	}
	_ = unstructured.SetNestedField(c.Object, map[string]interface{}{
		"matchExpressions": []interface{}{map[string]interface{}{"key": "kubernetes.io/metadata.name", "operator": "In", "values": values}},
	}, "spec", "namespaceSelector")
	return c
}

func tenantRig(t *testing.T, objs ...client.Object) (*Reconciler, *vpc.MockClient, *record.FakeRecorder) {
	t.Helper()
	m := vpc.NewMockClient()
	rec := record.NewFakeRecorder(10)
	r := &Reconciler{
		Client: fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(objs...).Build(),
		Scheme: newTestScheme(), VPC: m, ClusterID: "c", VPCID: "vpc-1", Zone: "z", Recorder: rec,
	}
	return r, m, rec
}

func reconcileNamed(t *testing.T, r *Reconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
		t.Fatalf("reconcile %s: %v", name, err)
	}
}

func finalizerOn(t *testing.T, r *Reconciler, name string) bool {
	t.Helper()
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(cudnGVK)
	if err := r.Get(context.Background(), types.NamespacedName{Name: name}, got); err != nil {
		t.Fatal(err)
	}
	return len(got.GetFinalizers()) > 0
}

func TestTenantNetwork_WithinItsLimitsIsProvisioned(t *testing.T) {
	r, _, _ := tenantRig(t, blue(nil), tenantCUDN("n1", "10.1.2.0/24", "120", 0, "blue-a"))
	reconcileNamed(t, r, "n1")
	if !finalizerOn(t, r, "n1") {
		t.Fatal("a network inside its tenant's limits is provisioned like any other")
	}
}

func TestTenantNetwork_OutsideItsLimitsMakesNoVPCResources(t *testing.T) {
	cases := map[string]*unstructured.Unstructured{
		"cidr outside":      tenantCUDN("n", "10.9.0.0/24", "120", 0, "blue-a"),
		"vlan outside":      tenantCUDN("n", "10.1.2.0/24", "250", 0, "blue-a"),
		"foreign namespace": tenantCUDN("n", "10.1.2.0/24", "120", 0, "blue-a", "kube-system"),
		"no namespaces":     tenantCUDN("n", "10.1.2.0/24", "120", 0),
	}
	for name, c := range cases {
		r, m, rec := tenantRig(t, blue(nil), c)
		reconcileNamed(t, r, "n")
		if finalizerOn(t, r, "n") || m.CallCount("CreateSubnet") != 0 || m.CallCount("ListSubnets") != 0 {
			t.Errorf("%s: a network outside its limits must make no VPC resource and take no finalizer", name)
		}
		select {
		case ev := <-rec.Events:
			if !strings.Contains(ev, "TenantRefused") {
				t.Errorf("%s: event = %q", name, ev)
			}
		default:
			t.Errorf("%s: want a TenantRefused warning event", name)
		}
	}
}

func TestTenantNetwork_AnySelectorButNamesIsRefused(t *testing.T) {
	c := tenantCUDN("n", "10.1.2.0/24", "120", 0, "blue-a")
	_ = unstructured.SetNestedField(c.Object, map[string]interface{}{"matchLabels": map[string]interface{}{"team": "blue"}}, "spec", "namespaceSelector")
	r, _, _ := tenantRig(t, blue(nil), c)
	reconcileNamed(t, r, "n")
	if finalizerOn(t, r, "n") {
		t.Fatal("a tenant network must select namespaces by name; a label selector can reach other teams' namespaces")
	}
}

func TestTenantNetwork_TheNewestOverTheQuotaIsRefused_TheOlderOnesKeepTheirPlace(t *testing.T) {
	two := int32(2)
	r, _, _ := tenantRig(t, blue(&two),
		tenantCUDN("n1", "10.1.1.0/24", "101", 0, "blue-a"),
		tenantCUDN("n2", "10.1.2.0/24", "102", time.Minute, "blue-a"),
		tenantCUDN("n3", "10.1.3.0/24", "103", 2*time.Minute, "blue-a"))
	for _, n := range []string{"n1", "n2", "n3"} {
		reconcileNamed(t, r, n)
	}
	if !finalizerOn(t, r, "n1") || !finalizerOn(t, r, "n2") || finalizerOn(t, r, "n3") {
		t.Fatalf("n1 and n2 fit the quota of 2; n3 is over it")
	}
}

func TestTenantNetwork_ANetworkOfAnUnknownTenantIsRefused(t *testing.T) {
	r, _, _ := tenantRig(t, tenantCUDN("n", "10.1.2.0/24", "120", 0, "blue-a")) // no Tenant object
	reconcileNamed(t, r, "n")
	if finalizerOn(t, r, "n") {
		t.Fatal("a network labelled for a tenant that does not exist is refused")
	}
}

func TestNetwork_WithoutATenantLabelIsAsBefore(t *testing.T) {
	c := tenantCUDN("n", "10.9.9.0/24", "400", 0, "any")
	c.SetLabels(nil)
	r, _, _ := tenantRig(t, blue(nil), c)
	reconcileNamed(t, r, "n")
	if !finalizerOn(t, r, "n") {
		t.Fatal("a platform network is provisioned whatever the tenants say")
	}
}
