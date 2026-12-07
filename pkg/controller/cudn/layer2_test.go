package cudn

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// A Layer2 CUDN has no VPC resources, so there is nothing for a finalizer to
// protect. On a shared cluster most Layer2 CUDNs belong to other teams, and a
// finalizer of ours would block their deletion whenever this operator is not
// running. Seen live on a managed cluster.

func reconcileLayer2CUDN(t *testing.T, existingFinalizers []string) []string {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)

	cudn := &unstructured.Unstructured{}
	cudn.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"})
	cudn.SetName("other-team-l2")
	cudn.SetFinalizers(existingFinalizers)
	_ = unstructured.SetNestedField(cudn.Object, "Layer2", "spec", "network", "topology")

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cudn).Build()
	r := &Reconciler{Client: c, Scheme: scheme, VPC: vpc.NewMockClient(), ClusterID: "cluster-test"}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "other-team-l2"}}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(cudn.GroupVersionKind())
	if err := c.Get(context.Background(), types.NamespacedName{Name: "other-team-l2"}, got); err != nil {
		t.Fatalf("get CUDN: %v", err)
	}
	return got.GetFinalizers()
}

func TestReconcileLayer2_AddsNoFinalizer(t *testing.T) {
	for _, f := range reconcileLayer2CUDN(t, []string{"k8s.ovn.org/user-defined-network-protection"}) {
		if f == finalizers.CUDNCleanup {
			t.Errorf("finalizers = %v, want no %s", f, finalizers.CUDNCleanup)
		}
	}
}

func TestReconcileLayer2_RemovesFinalizerAddedByEarlierVersions(t *testing.T) {
	got := reconcileLayer2CUDN(t, []string{"k8s.ovn.org/user-defined-network-protection", finalizers.CUDNCleanup})
	if len(got) != 1 || got[0] != "k8s.ovn.org/user-defined-network-protection" {
		t.Errorf("finalizers = %v, want only OVN's own", got)
	}
}
