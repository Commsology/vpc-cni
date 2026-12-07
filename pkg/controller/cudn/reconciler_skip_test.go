package cudn

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// On shared clusters many LocalNet CUDNs belong to other tenants and carry none
// of our vpc.rovs.ibm.com annotations. The operator must skip them silently — no
// VPC calls, no finalizer, no error/requeue — rather than error-and-backoff on
// every reconcile (the "missing required annotation" log flood).
func TestReconcile_LocalNetCUDN_NoVPCAnnotations_Skipped(t *testing.T) {
	scheme := newTestScheme()

	// A foreign LocalNet CUDN with no vpc.rovs.ibm.com annotations.
	cudn := makeTestCUDN("foreign-localnet", "Localnet", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cudn).
		Build()

	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		VPCID:     "vpc-test",
		Zone:      "eu-de-3",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "foreign-localnet"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v, want nil (foreign CUDN should be skipped, not errored)", err)
	}
	if result.RequeueAfter != 0 || result.Requeue {
		t.Errorf("expected no requeue for a skipped foreign CUDN, got %+v", result)
	}
	if mockVPC.CallCount("CreateSubnet") != 0 {
		t.Error("CreateSubnet must not be called for a CUDN without our annotations")
	}

	// No finalizer should be added to a CUDN we don't manage.
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(cudnGVK)
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "foreign-localnet"}, updated); err != nil {
		t.Fatalf("failed to get CUDN: %v", err)
	}
	for _, f := range updated.GetFinalizers() {
		if f == "vpc.rovs.ibm.com/cudn-cleanup" {
			t.Error("cudn-cleanup finalizer must not be added to a CUDN without our annotations")
		}
	}
}
