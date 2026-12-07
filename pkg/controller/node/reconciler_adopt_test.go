package node

import (
	"context"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// reconcileJoinedNode reconciles a ready bare metal node against one LocalNet
// CUDN that has a subnet and VLAN but no attachment recorded for the node.
func reconcileJoinedNode(t *testing.T, mockVPC *vpc.MockClient) map[string]string {
	t.Helper()
	return reconcileJoinedNetwork(t, mockVPC, cudnGVK, "")
}

// reconcileJoinedNetwork is reconcileJoinedNode for a CUDN (namespace "") or a
// UDN in the given namespace.
func reconcileJoinedNetwork(t *testing.T, mockVPC *vpc.MockClient, gvk schema.GroupVersionKind, namespace string) map[string]string {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)

	cudn := &unstructured.Unstructured{}
	cudn.SetGroupVersionKind(gvk)
	cudn.SetName("test-cudn")
	cudn.SetNamespace(namespace)
	cudn.SetAnnotations(map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	})
	_ = unstructured.SetNestedField(cudn.Object, "LocalNet", "spec", "topology")

	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "bm-node-1",
			Labels: map[string]string{"node.kubernetes.io/instance-type": "bx2d-metal-96x384"},
		},
		Spec: corev1.NodeSpec{ProviderID: "ibm://acct/us-south/us-south-1/server-1"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cudn, node).Build()
	r := &Reconciler{Client: fakeClient, Scheme: scheme, VPC: mockVPC, ClusterID: "cluster-abc"}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "bm-node-1"}}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(gvk)
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-cudn", Namespace: namespace}, updated); err != nil {
		t.Fatalf("get CUDN: %v", err)
	}
	return parseAttachments(updated.GetAnnotations()[annotations.VLANAttachments])
}

func TestReconcileNormal_AdoptsExistingAttachmentByName(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "vla-other", Name: network.NetworkAttachmentName("cluster-abc", "", "other", 100)},
			{ID: "vla-existing", Name: network.NetworkAttachmentName("cluster-abc", "", "test-cudn", 100), VLANID: 100},
		}, nil
	}

	got := reconcileJoinedNode(t, mockVPC)

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called when the named attachment exists, got %d calls", n)
	}
	if got["bm-node-1"] != "vla-existing" {
		t.Errorf("expected bm-node-1 mapped to 'vla-existing', got %q", got["bm-node-1"])
	}
}

func TestReconcileNormal_AttachmentLookupErrorDoesNotCreate(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return nil, fmt.Errorf("vpc api unavailable")
	}

	got := reconcileJoinedNode(t, mockVPC)

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called when the lookup failed, got %d calls", n)
	}
	if len(got) != 0 {
		t.Errorf("expected no attachment recorded, got %v", got)
	}
}

func TestReconcileNormal_UDNAttachmentNameIncludesNamespace(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	var createdName string
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		createdName = opts.Name
		return &vpc.VLANAttachment{ID: "vla-1", Name: opts.Name}, nil
	}

	reconcileJoinedNetwork(t, mockVPC, udnGVK, "tenant-a")

	if createdName != network.NetworkAttachmentName("cluster-abc", "tenant-a", "test-cudn", 100) {
		t.Errorf("expected namespace in the attachment name, got %q", createdName)
	}
}

func TestReconcileNormal_AttachmentWithOtherVLANIsNotAdopted(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(ctx context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{{ID: "vla-foreign", Name: network.NetworkAttachmentName("cluster-abc", "", "test-cudn", 100), VLANID: 200}}, nil
	}

	got := reconcileJoinedNode(t, mockVPC)

	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("CreateVLANAttachment must not be called on a name conflict, got %d calls", n)
	}
	if len(got) != 0 {
		t.Errorf("expected no attachment recorded, got %v", got)
	}
}
