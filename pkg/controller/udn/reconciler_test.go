package udn

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return s
}

// makeTestUDN creates an unstructured UserDefinedNetwork object for testing.
func makeTestUDN(namespace, name, topology string, annots map[string]string) *unstructured.Unstructured {
	udn := &unstructured.Unstructured{}
	udn.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "UserDefinedNetwork",
	})
	udn.SetNamespace(namespace)
	udn.SetName(name)
	if annots != nil {
		udn.SetAnnotations(annots)
	}
	_ = unstructured.SetNestedField(udn.Object, topology, "spec", "topology")
	return udn
}

// --- LocalNet reconciliation tests ---

// --- Layer2 reconciliation tests ---

func TestReconcile_Layer2_AddsNoFinalizer_NoVPCCalls(t *testing.T) {
	scheme := newTestScheme()

	udn := makeTestUDN("default", "layer2-udn", "Layer2", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(udn).
		Build()

	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: "default", Name: "layer2-udn"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.Requeue || result.RequeueAfter != 0 {
		t.Error("Layer2 UDN should not requeue")
	}

	// No VPC API calls for Layer2
	if mockVPC.CallCount("CreateSubnet") != 0 {
		t.Error("CreateSubnet should not be called for Layer2 UDN")
	}
	if mockVPC.CallCount("CreateVLANAttachment") != 0 {
		t.Error("CreateVLANAttachment should not be called for Layer2 UDN")
	}

	// A Layer2 UDN has no VPC resources, so no finalizer: one would only
	// block deletion while this operator is not running.
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(udnGVK)
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "layer2-udn"}, updated); err != nil {
		t.Fatalf("Failed to get updated UDN: %v", err)
	}
	if hasFinalizer(updated, finalizers.UDNCleanup) {
		t.Error("udn-cleanup finalizer must not be added to a Layer2 UDN")
	}
}

// --- Deletion tests ---

func TestReconcile_Layer2_Deletion(t *testing.T) {
	scheme := newTestScheme()

	udn := makeTestUDN("default", "layer2-deleting", "Layer2", nil)
	now := metav1.Now()
	udn.SetDeletionTimestamp(&now)
	udn.SetFinalizers([]string{finalizers.UDNCleanup})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(udn).
		Build()

	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: "default", Name: "layer2-deleting"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	// No VPC API calls for Layer2 deletion
	if mockVPC.CallCount("DeleteVLANAttachment") != 0 {
		t.Error("DeleteVLANAttachment should not be called for Layer2 deletion")
	}
	if mockVPC.CallCount("DeleteSubnet") != 0 {
		t.Error("DeleteSubnet should not be called for Layer2 deletion")
	}

	// After finalizer removal with a deletion timestamp, the fake client
	// garbage-collects the object. Verify it is gone (which proves the
	// finalizer was removed).
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(udnGVK)
	getErr := fakeClient.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "layer2-deleting"}, updated)
	if getErr == nil {
		// Object still exists — check finalizer was removed
		if hasFinalizer(updated, finalizers.UDNCleanup) {
			t.Error("Expected udn-cleanup finalizer to be removed after Layer2 deletion")
		}
	}
	// If getErr is not-found, the object was fully deleted — which is the expected outcome.
}

// --- Not found test ---

func TestReconcile_NotFound(t *testing.T) {
	scheme := newTestScheme()

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		Build()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       vpc.NewMockClient(),
		ClusterID: "cluster-abc",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: "default", Name: "nonexistent-udn"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v for not-found resource", err)
	}
	if result.Requeue {
		t.Error("should not requeue for not-found resource")
	}
}

// --- Unknown topology test ---

func TestReconcile_UnknownTopology_Skipped(t *testing.T) {
	scheme := newTestScheme()

	udn := makeTestUDN("default", "routed-udn", "Routed", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(udn).
		Build()

	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: "default", Name: "routed-udn"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.Requeue {
		t.Error("Should not requeue for unknown topology")
	}
	if mockVPC.CallCount("CreateSubnet") != 0 {
		t.Error("No VPC calls should be made for unknown topology")
	}
}

// --- LocalNet deletion with no VLAN attachments annotation ---

// --- Finalizer from earlier versions ---

func TestReconcile_Layer2_RemovesFinalizerAddedByEarlierVersions(t *testing.T) {
	scheme := newTestScheme()

	udn := makeTestUDN("default", "layer2-idempotent", "Layer2", nil)
	udn.SetFinalizers([]string{finalizers.UDNCleanup})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(udn).
		Build()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       vpc.NewMockClient(),
		ClusterID: "cluster-abc",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: "default", Name: "layer2-idempotent"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	// Earlier versions added the finalizer; reconcile strips it.
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(udnGVK)
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "layer2-idempotent"}, updated); err != nil {
		t.Fatalf("Failed to get updated UDN: %v", err)
	}
	if hasFinalizer(updated, finalizers.UDNCleanup) {
		t.Errorf("finalizers = %v, want no udn-cleanup", updated.GetFinalizers())
	}
}

// --- Helper ---

func hasFinalizer(obj metav1.Object, fin string) bool {
	for _, f := range obj.GetFinalizers() {
		if f == fin {
			return true
		}
	}
	return false
}
