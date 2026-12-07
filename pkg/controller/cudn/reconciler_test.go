package cudn

import (
	"context"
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

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestExtractBMServerID(t *testing.T) {
	tests := []struct {
		name       string
		providerID string
		want       string
	}{
		{
			name:       "valid IBM provider ID",
			providerID: "ibm://acct123/us-south/us-south-1/bm-server-abc",
			want:       "bm-server-abc",
		},
		{
			name:       "valid without prefix",
			providerID: "acct123/us-south/us-south-1/bm-server-xyz",
			want:       "bm-server-xyz",
		},
		{
			name:       "empty",
			providerID: "",
			want:       "",
		},
		{
			name:       "too few parts",
			providerID: "ibm://acct/region",
			want:       "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractBMServerID(tt.providerID)
			if got != tt.want {
				t.Errorf("extractBMServerID(%q) = %q, want %q", tt.providerID, got, tt.want)
			}
		})
	}
}

func TestParseAttachments(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  map[string]string
	}{
		{
			name:  "empty",
			input: "",
			want:  map[string]string{},
		},
		{
			name:  "single entry",
			input: "node1:att-123",
			want:  map[string]string{"node1": "att-123"},
		},
		{
			name:  "multiple entries",
			input: "node1:att-123,node2:att-456",
			want:  map[string]string{"node1": "att-123", "node2": "att-456"},
		},
		{
			name:  "malformed entry skipped",
			input: "node1:att-123,badentry,node2:att-456",
			want:  map[string]string{"node1": "att-123", "node2": "att-456"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseAttachments(tt.input)
			if len(got) != len(tt.want) {
				t.Errorf("parseAttachments(%q) returned %d entries, want %d", tt.input, len(got), len(tt.want))
				return
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("parseAttachments(%q)[%q] = %q, want %q", tt.input, k, got[k], v)
				}
			}
		})
	}
}

func TestSerializeAttachments(t *testing.T) {
	// Single entry for deterministic output
	m := map[string]string{"node1": "att-123"}
	got := serializeAttachments(m)
	if got != "node1:att-123" {
		t.Errorf("serializeAttachments() = %q, want %q", got, "node1:att-123")
	}

	// Empty map
	empty := serializeAttachments(map[string]string{})
	if empty != "" {
		t.Errorf("serializeAttachments(empty) = %q, want empty string", empty)
	}
}

func TestIsBareMetalNode(t *testing.T) {
	tests := []struct {
		name         string
		instanceType string
		want         bool
	}{
		{"bare metal", "bx2-metal-96x384", true},
		{"virtual", "bx2-4x16", false},
		{"empty", "", false},
		{"metal in name", "cx2d-metal-96x384", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := makeTestNode(tt.instanceType)
			got := isBareMetalNode(node)
			if got != tt.want {
				t.Errorf("isBareMetalNode(%q) = %v, want %v", tt.instanceType, got, tt.want)
			}
		})
	}
}

func makeTestNode(instanceType string) *corev1.Node {
	node := &corev1.Node{}
	node.Labels = map[string]string{}
	if instanceType != "" {
		node.Labels["node.kubernetes.io/instance-type"] = instanceType
	}
	return node
}

func TestReconcileLocalNet_ExistingSubnetID_SkipsCIDRRequirement(t *testing.T) {
	// A LocalNet CUDN with only existing-subnet-id + vlan-id (no cidr/sg/acl)
	// must NOT fail the required-annotation check and must adopt the subnet.
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	cudn := &unstructured.Unstructured{}
	cudn.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "ClusterUserDefinedNetwork",
	})
	cudn.SetName("adopt-cudn")
	_ = unstructured.SetNestedField(cudn.Object, "Localnet", "spec", "network", "topology")
	cudn.SetAnnotations(map[string]string{
		annotations.ExistingSubnetID: "sub-x",
		annotations.VLANID:           "100",
	})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cudn).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(_ context.Context, subnetID string) (*vpc.Subnet, error) {
		return &vpc.Subnet{
			ID:     subnetID,
			Name:   "existing-subnet",
			CIDR:   "10.240.64.0/24",
			Status: "available",
			VPCID:  "vpc-test",
			Zone:   "us-south-1",
		}, nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-test",
		VPCID:     "vpc-test",
		Zone:      "us-south-1",
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "adopt-cudn"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v, want nil (no 'missing required annotation')", err)
	}
	if result.RequeueAfter != 0 {
		t.Errorf("expected no requeue, got RequeueAfter=%v", result.RequeueAfter)
	}

	// Verify the CUDN has subnet-adopted="true"
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "ClusterUserDefinedNetwork",
	})
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "adopt-cudn"}, updated); err != nil {
		t.Fatalf("failed to get updated CUDN: %v", err)
	}
	if got := updated.GetAnnotations()[annotations.SubnetAdopted]; got != "true" {
		t.Errorf("expected subnet-adopted='true', got %q", got)
	}
}

// localNetCUDNWithProvisionedSubnet builds a fully annotated LocalNet CUDN whose
// VPC subnet already exists, so reconcile passes the required-annotation gate,
// short-circuits subnet provisioning, and reaches the VLAN-attachment step.
func localNetCUDNWithProvisionedSubnet(name string) *unstructured.Unstructured {
	cudn := &unstructured.Unstructured{}
	cudn.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "ClusterUserDefinedNetwork",
	})
	cudn.SetName(name)
	_ = unstructured.SetNestedField(cudn.Object, "Localnet", "spec", "network", "topology")
	cudn.SetAnnotations(map[string]string{
		annotations.CIDR:             "172.22.194.0/26",
		annotations.VLANID:           "310",
		annotations.SecurityGroupIDs: "sg-1",
		annotations.ACLID:            "acl-1",
		annotations.SubnetID:         "sub-x",
		annotations.SubnetName:       "rovs-cluster-test-" + name,
	})
	return cudn
}

// provisionedSubnetMock returns a mock whose GetSubnet resolves the already
// provisioned subnet, so EnsureVPCSubnet short-circuits instead of creating one.
func provisionedSubnetMock() *vpc.MockClient {
	m := vpc.NewMockClient()
	m.GetSubnetFn = func(_ context.Context, subnetID string) (*vpc.Subnet, error) {
		return &vpc.Subnet{
			ID:     subnetID,
			Name:   "existing-subnet",
			CIDR:   "172.22.194.0/26",
			Status: "available",
			VPCID:  "vpc-test",
			Zone:   "eu-de-3",
		}, nil
	}
	return m
}

// bareMetalNode builds a bare metal worker carrying a ROVS-style providerID
// ("ibm://<account>///<clusterID>/<workerID>"), whose 4th path segment is the
// cluster ID rather than a VPC bare metal server ID.
func bareMetalNode(name string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{"node.kubernetes.io/instance-type": "mx3d.metal.64x512"},
		},
		Spec: corev1.NodeSpec{
			ProviderID: "ibm://acct123///cluster-test/" + name,
		},
	}
}

// In ROVS mode the VLAN is a field on the ROVS network attachment, not a
// standalone VPC resource, and worker nodes live in IBM's account — so their
// providerID yields the cluster ID, not a bare metal server ID. Driving the VPC
// VLAN-attachment API with it makes every call fail with "bare metal server with
// the specified ID cannot be found".
func TestReconcileLocalNet_ModeROVS_SkipsVPCVLANAttachments(t *testing.T) {
	scheme := newTestScheme()
	cudn := localNetCUDNWithProvisionedSubnet("rovs-localnet")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cudn, bareMetalNode("worker-1")).
		Build()

	mockVPC := provisionedSubnetMock()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-test",
		VPCID:     "vpc-test",
		Zone:      "eu-de-3",
		Mode:      rovs.ModeROVS,
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "rovs-localnet"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if got := mockVPC.CallCount("EnsurePCIAllowedVLAN"); got != 0 {
		t.Errorf("EnsurePCIAllowedVLAN called %d times in ROVS mode, want 0", got)
	}
	if got := mockVPC.CallCount("CreateVLANAttachment"); got != 0 {
		t.Errorf("CreateVLANAttachment called %d times in ROVS mode, want 0", got)
	}
}

// The RYO path owns the bare metal servers, so it must still drive the VPC
// VLAN-attachment API — the ROVS skip must not swallow both modes.
func TestReconcileLocalNet_ModeUnmanaged_CreatesVPCVLANAttachments(t *testing.T) {
	scheme := newTestScheme()
	cudn := localNetCUDNWithProvisionedSubnet("ryo-localnet")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cudn, bareMetalNode("worker-1")).
		Build()

	mockVPC := provisionedSubnetMock()
	mockVPC.EnsurePCIAllowedVLANFn = func(_ context.Context, _ string, _ int64) error { return nil }
	mockVPC.CreateVLANAttachmentFn = func(_ context.Context, _ vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		return &vpc.VLANAttachment{ID: "att-1"}, nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-test",
		VPCID:     "vpc-test",
		Zone:      "eu-de-3",
		Mode:      rovs.ModeUnmanaged,
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "ryo-localnet"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if got := mockVPC.CallCount("CreateVLANAttachment"); got != 1 {
		t.Errorf("CreateVLANAttachment called %d times in unmanaged mode, want 1", got)
	}
}

// --- Deletion tests ---

// hasFinalizer returns true if the object has the given finalizer.
func hasFinalizer(obj metav1.Object, fin string) bool {
	for _, f := range obj.GetFinalizers() {
		if f == fin {
			return true
		}
	}
	return false
}

// TestReconcileDelete_AdoptedSubnet_NotDeleted verifies that teardown never
// calls DeleteSubnet when the CUDN carries subnet-adopted="true".
func TestReconcileDelete_AdoptedSubnet_NotDeleted(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.SubnetID:      "sub-x",
		annotations.SubnetAdopted: "true",
	}
	cudn := makeTestCUDN("adopted-cudn", "Localnet", annots)
	now := metav1.Now()
	cudn.SetDeletionTimestamp(&now)
	cudn.SetFinalizers([]string{finalizers.CUDNCleanup})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cudn).
		Build()

	deleteCalled := false
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetReservedIPsFn = func(_ context.Context, _ string) ([]vpc.ReservedIP, error) {
		return nil, nil
	}
	mockVPC.DeleteSubnetFn = func(_ context.Context, _ string) error {
		deleteCalled = true
		return nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-test",
		VPCID:     "vpc-test",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "adopted-cudn"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if deleteCalled {
		t.Error("DeleteSubnet must not be called for an adopted subnet (subnet-adopted=true)")
	}

	// Finalizer must be removed (object gone or finalizer absent).
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(cudnGVK)
	getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "adopted-cudn"}, updated)
	if getErr == nil {
		if hasFinalizer(updated, finalizers.CUDNCleanup) {
			t.Error("expected cudn-cleanup finalizer to be removed after deletion")
		}
	}
	// NotFound means the object was garbage-collected after finalizer removal — also acceptable.
}

// TestReconcileDelete_NonAdoptedSubnet_IsDeleted verifies that teardown DOES
// call DeleteSubnet when the CUDN was created by the operator (no subnet-adopted annotation).
func TestReconcileDelete_NonAdoptedSubnet_IsDeleted(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.SubnetID: "sub-y",
	}
	cudn := makeTestCUDN("created-cudn", "Localnet", annots)
	now := metav1.Now()
	cudn.SetDeletionTimestamp(&now)
	cudn.SetFinalizers([]string{finalizers.CUDNCleanup})

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(cudn).
		Build()

	deleteCalled := false
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetReservedIPsFn = func(_ context.Context, _ string) ([]vpc.ReservedIP, error) {
		return nil, nil // No active VNIs — allow deletion
	}
	mockVPC.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: id, Name: network.NetworkSubnetName("cluster-test", "", "created-cudn")}, nil
	}
	mockVPC.DeleteSubnetFn = func(_ context.Context, subnetID string) error {
		if subnetID != "sub-y" {
			t.Errorf("expected to delete 'sub-y', got %q", subnetID)
		}
		deleteCalled = true
		return nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-test",
		VPCID:     "vpc-test",
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "created-cudn"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if !deleteCalled {
		t.Error("DeleteSubnet must be called for a non-adopted (operator-created) subnet")
	}
}
