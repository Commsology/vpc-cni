package network

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return s
}

// makeTestObj creates an unstructured object suitable for testing network helpers.
// It uses the CUDN GVK as a stand-in (cluster-scoped).
func makeTestObj(name string, annots map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "ClusterUserDefinedNetwork",
	})
	obj.SetName(name)
	if annots != nil {
		obj.SetAnnotations(annots)
	}
	return obj
}

// makeNamespacedTestObj creates an unstructured namespace-scoped object (UDN).
func makeNamespacedTestObj(namespace, name string, annots map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.ovn.org",
		Version: "v1",
		Kind:    "UserDefinedNetwork",
	})
	obj.SetNamespace(namespace)
	obj.SetName(name)
	if annots != nil {
		obj.SetAnnotations(annots)
	}
	return obj
}

func makeBareMetalNode(name, providerID string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				"node.kubernetes.io/instance-type": "bx2-metal-96x384",
			},
		},
		Spec: corev1.NodeSpec{
			ProviderID: providerID,
		},
	}
}

func makeVirtualNode(name string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				"node.kubernetes.io/instance-type": "bx2-4x16",
			},
		},
	}
}

// ─── EnsureVPCSubnet tests ───

func TestEnsureVPCSubnet_CreatesSubnet(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
		annotations.ACLID: "acl-1",
	}
	obj := makeTestObj("test-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	var capturedOpts vpc.CreateSubnetOptions
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		capturedOpts = opts
		return &vpc.Subnet{
			ID:     "subnet-new-1",
			Name:   opts.Name,
			CIDR:   opts.CIDR,
			Status: "available",
		}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if !created {
		t.Error("expected created=true for new subnet")
	}

	// Verify the options passed to CreateSubnet
	if capturedOpts.VPCID != "vpc-123" {
		t.Errorf("expected VPCID='vpc-123', got %q", capturedOpts.VPCID)
	}
	if capturedOpts.Zone != "us-south-1" {
		t.Errorf("expected Zone='us-south-1', got %q", capturedOpts.Zone)
	}
	if capturedOpts.CIDR != "10.240.64.0/24" {
		t.Errorf("expected CIDR='10.240.64.0/24', got %q", capturedOpts.CIDR)
	}
	if capturedOpts.ACLID != "acl-1" {
		t.Errorf("expected ACLID='acl-1', got %q", capturedOpts.ACLID)
	}
	if capturedOpts.ClusterID != "cluster-abc" {
		t.Errorf("expected ClusterID='cluster-abc', got %q", capturedOpts.ClusterID)
	}

	// Verify the subnet name for cluster-scoped object (no namespace)
	expectedName := NetworkSubnetName("cluster-abc", "", "test-cudn")
	if capturedOpts.Name != expectedName {
		t.Errorf("expected subnet name=%q, got %q", expectedName, capturedOpts.Name)
	}

	// Verify annotations were updated on the object
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-cudn"}, updated); err != nil {
		t.Fatalf("Failed to get updated object: %v", err)
	}
	updatedAnnots := updated.GetAnnotations()
	if updatedAnnots[annotations.SubnetID] != "subnet-new-1" {
		t.Errorf("expected subnet-id='subnet-new-1', got %q", updatedAnnots[annotations.SubnetID])
	}
	if updatedAnnots[annotations.SubnetStatus] != "available" {
		t.Errorf("expected subnet-status='available', got %q", updatedAnnots[annotations.SubnetStatus])
	}
}

func TestEnsureVPCSubnet_CreateFailureSetsErrorAnnotation(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
		annotations.ACLID: "acl-1",
	}
	obj := makeTestObj("test-cudn", annots)

	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		return nil, fmt.Errorf("Subnet CIDR 10.240.64.0/24 conflicts with existing subnet: subnet-xyz")
	}

	_, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err == nil {
		t.Fatal("expected error from CreateSubnet failure")
	}

	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-cudn"}, updated); getErr != nil {
		t.Fatalf("Failed to get updated object: %v", getErr)
	}
	a := updated.GetAnnotations()
	if a[annotations.SubnetStatus] != "error" {
		t.Errorf("expected subnet-status='error', got %q", a[annotations.SubnetStatus])
	}
	if !strings.Contains(a[annotations.SubnetError], "conflicts with existing subnet") {
		t.Errorf("expected subnet-error to contain the VPC message, got %q", a[annotations.SubnetError])
	}
}

func TestEnsureVPCSubnet_UsesOperatorDefaultPublicGateway(t *testing.T) {
	scheme := newTestScheme()
	// CUDN has NO public-gateway-id annotation.
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
	}
	obj := makeTestObj("test-cudn", annots)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()

	mockVPC := vpc.NewMockClient()
	var capturedOpts vpc.CreateSubnetOptions
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		capturedOpts = opts
		return &vpc.Subnet{ID: "subnet-new-1", Name: opts.Name, CIDR: opts.CIDR, Status: "available"}, nil
	}

	// Operator-level default PGW is supplied; annotation absent → default is used.
	_, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "pgw-operator-default")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if capturedOpts.PublicGatewayID != "pgw-operator-default" {
		t.Errorf("expected PublicGatewayID='pgw-operator-default' (operator default), got %q", capturedOpts.PublicGatewayID)
	}
}

func TestEnsureVPCSubnet_AnnotationOverridesDefaultPublicGateway(t *testing.T) {
	scheme := newTestScheme()
	// CUDN specifies its own public-gateway-id — must win over the operator default.
	annots := map[string]string{
		annotations.VPCID:           "vpc-123",
		annotations.Zone:            "us-south-1",
		annotations.CIDR:            "10.240.64.0/24",
		annotations.PublicGatewayID: "pgw-cudn-specific",
	}
	obj := makeTestObj("test-cudn", annots)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()

	mockVPC := vpc.NewMockClient()
	var capturedOpts vpc.CreateSubnetOptions
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		capturedOpts = opts
		return &vpc.Subnet{ID: "subnet-new-1", Name: opts.Name, CIDR: opts.CIDR, Status: "available"}, nil
	}

	_, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "pgw-operator-default")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if capturedOpts.PublicGatewayID != "pgw-cudn-specific" {
		t.Errorf("expected PublicGatewayID='pgw-cudn-specific' (annotation overrides default), got %q", capturedOpts.PublicGatewayID)
	}
}

func TestEnsureVPCSubnet_NamespacedObject_IncludesNamespace(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
		annotations.ACLID: "acl-1",
	}
	obj := makeNamespacedTestObj("my-ns", "test-udn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	var capturedName string
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		capturedName = opts.Name
		return &vpc.Subnet{ID: "subnet-1", Name: opts.Name, CIDR: opts.CIDR, Status: "available"}, nil
	}

	_, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}

	expectedName := NetworkSubnetName("cluster-abc", "my-ns", "test-udn")
	if capturedName != expectedName {
		t.Errorf("expected subnet name=%q, got %q", expectedName, capturedName)
	}
}

func TestEnsureVPCSubnet_SkipsIfSubnetIDAlreadySet(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.SubnetID: "subnet-existing",
		annotations.VPCID:    "vpc-123",
		annotations.Zone:     "us-south-1",
		annotations.CIDR:     "10.240.64.0/24",
		annotations.ACLID:    "acl-1",
	}
	obj := makeTestObj("existing-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	// subnet-id references a live subnet — GetSubnet confirms it exists.
	mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: subnetID, Name: "rovs-cluster-abc-existing-cudn", CIDR: "10.240.64.0/24", Status: "available"}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if created {
		t.Error("expected created=false when subnet-id already exists")
	}
	if mockVPC.CallCount("CreateSubnet") != 0 {
		t.Error("CreateSubnet should not be called when subnet-id is already set")
	}
}

func TestEnsureVPCSubnet_RefreshesStaleSubnetStatus(t *testing.T) {
	scheme := newTestScheme()
	// subnet-status was written once at creation while the subnet was still
	// "pending"; the short-circuit path must refresh it from the live subnet
	// (which it already fetches for the self-heal check) so consumers like the
	// BFF topology don't show a permanent "Pending".
	annots := map[string]string{
		annotations.SubnetID:     "subnet-existing",
		annotations.SubnetName:   "rovs-cluster-abc-stale-cudn",
		annotations.SubnetStatus: "pending",
		annotations.VPCID:        "vpc-123",
		annotations.Zone:         "us-south-1",
		annotations.CIDR:         "10.240.64.0/24",
	}
	obj := makeTestObj("stale-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: subnetID, Name: "rovs-cluster-abc-stale-cudn", CIDR: "10.240.64.0/24", Status: "available"}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if created {
		t.Error("expected created=false when subnet-id already exists")
	}

	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "stale-cudn"}, updated); err != nil {
		t.Fatalf("Failed to get updated object: %v", err)
	}
	if got := updated.GetAnnotations()[annotations.SubnetStatus]; got != "available" {
		t.Errorf("expected subnet-status refreshed to 'available', got %q", got)
	}
}

func TestEnsureVPCSubnet_VPCError(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
		annotations.ACLID: "acl-1",
	}
	obj := makeTestObj("failing-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		return nil, fmt.Errorf("VPC API error: quota exceeded")
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err == nil {
		t.Fatal("expected error from VPC API failure")
	}
	if created {
		t.Error("expected created=false on error")
	}
}

func TestEnsureVPCSubnet_NilAnnotations(t *testing.T) {
	scheme := newTestScheme()
	obj := makeTestObj("nil-annot-cudn", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "subnet-1", Name: opts.Name, Status: "available"}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	// With nil annotations, SubnetID is empty, so it should attempt creation
	if !created {
		t.Error("expected created=true since SubnetID annotation is empty")
	}
}

// ─── EnsureVLANAttachments tests ───

func TestEnsureVLANAttachments_CreateForBareMetalNodes(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	}
	obj := makeTestObj("test-cudn", annots)

	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	node2 := makeBareMetalNode("bm-node-2", "ibm://acct/us-south/us-south-1/server-2")
	vNode := makeVirtualNode("virtual-node-1")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, node1, node2, vNode).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		return &vpc.VLANAttachment{
			ID:   "vla-" + opts.BMServerID,
			Name: opts.Name,
		}, nil
	}

	err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123")
	if err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	// Should create attachments for 2 bare metal nodes only
	if mockVPC.CallCount("CreateVLANAttachment") != 2 {
		t.Errorf("expected 2 CreateVLANAttachment calls, got %d", mockVPC.CallCount("CreateVLANAttachment"))
	}

	// Verify annotations were updated with attachment map
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-cudn"}, updated); err != nil {
		t.Fatalf("Failed to get updated object: %v", err)
	}
	updatedAnnots := updated.GetAnnotations()
	attachStr := updatedAnnots[annotations.VLANAttachments]
	attachments := ParseAttachments(attachStr)
	if len(attachments) != 2 {
		t.Errorf("expected 2 VLAN attachments in annotation, got %d", len(attachments))
	}
	if attachments["bm-node-1"] != "vla-server-1" {
		t.Errorf("expected bm-node-1 attachment = 'vla-server-1', got %q", attachments["bm-node-1"])
	}
	if attachments["bm-node-2"] != "vla-server-2" {
		t.Errorf("expected bm-node-2 attachment = 'vla-server-2', got %q", attachments["bm-node-2"])
	}
}

func TestEnsureVLANAttachments_SkipsExistingAttachments(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.SubnetID:        "subnet-123",
		annotations.VLANID:          "100",
		annotations.VLANAttachments: "bm-node-1:vla-existing",
	}
	obj := makeTestObj("test-cudn", annots)

	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	node2 := makeBareMetalNode("bm-node-2", "ibm://acct/us-south/us-south-1/server-2")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, node1, node2).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		return &vpc.VLANAttachment{
			ID:   "vla-new-" + opts.BMServerID,
			Name: opts.Name,
		}, nil
	}

	err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123")
	if err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	// Should only create for bm-node-2 (bm-node-1 already has one)
	if mockVPC.CallCount("CreateVLANAttachment") != 1 {
		t.Errorf("expected 1 CreateVLANAttachment call (skip existing), got %d", mockVPC.CallCount("CreateVLANAttachment"))
	}
}

func TestEnsureVLANAttachments_NoSubnetID_Noop(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.VLANID: "100",
		// No SubnetID
	}
	obj := makeTestObj("test-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()

	err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123")
	if err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	if mockVPC.CallCount("CreateVLANAttachment") != 0 {
		t.Error("CreateVLANAttachment should not be called without subnet-id")
	}
}

func TestEnsureVLANAttachments_SkipsNodeWithoutProviderID(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	}
	obj := makeTestObj("test-cudn", annots)

	// A bare metal node without a provider ID
	nodeMissing := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bm-no-provider",
			Labels: map[string]string{
				"node.kubernetes.io/instance-type": "bx2-metal-96x384",
			},
		},
		// No ProviderID
	}
	nodeOK := makeBareMetalNode("bm-ok", "ibm://acct/us-south/us-south-1/server-ok")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, nodeMissing, nodeOK).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		return &vpc.VLANAttachment{ID: "vla-1", Name: opts.Name}, nil
	}

	err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123")
	if err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	// Only the node with a valid provider ID should trigger a VLAN attachment creation
	if mockVPC.CallCount("CreateVLANAttachment") != 1 {
		t.Errorf("expected 1 CreateVLANAttachment call, got %d", mockVPC.CallCount("CreateVLANAttachment"))
	}
}

func TestEnsureVLANAttachments_VPCError_ContinuesOtherNodes(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.SubnetID: "subnet-123",
		annotations.VLANID:   "100",
	}
	obj := makeTestObj("test-cudn", annots)

	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	node2 := makeBareMetalNode("bm-node-2", "ibm://acct/us-south/us-south-1/server-2")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, node1, node2).
		Build()

	mockVPC := vpc.NewMockClient()
	callCount := 0
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		callCount++
		if callCount == 1 {
			return nil, fmt.Errorf("VPC API error")
		}
		return &vpc.VLANAttachment{ID: "vla-success", Name: opts.Name}, nil
	}

	err := EnsureVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123")
	if err != nil {
		t.Fatalf("EnsureVLANAttachments() error = %v", err)
	}

	// Both should be attempted (errors continue to next node)
	if mockVPC.CallCount("CreateVLANAttachment") != 2 {
		t.Errorf("expected 2 CreateVLANAttachment calls, got %d", mockVPC.CallCount("CreateVLANAttachment"))
	}
}

// ─── DeleteVLANAttachments tests ───

// ownAttachmentsFn lists the given attachment IDs on every bare metal server,
// each named as this operator names netName's attachment on VLAN 100.
func ownAttachmentsFn(netName string, ids ...string) func(context.Context, string) ([]vpc.VLANAttachment, error) {
	return func(_ context.Context, _ string) ([]vpc.VLANAttachment, error) {
		atts := make([]vpc.VLANAttachment, 0, len(ids))
		for _, id := range ids {
			atts = append(atts, vpc.VLANAttachment{ID: id, Name: NetworkAttachmentName("cluster-abc", "", netName, 100), VLANID: 100})
		}
		return atts, nil
	}
}

func TestDeleteVLANAttachments_DeletesAll(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.VLANAttachments: "bm-node-1:vla-1,bm-node-2:vla-2",
		annotations.VLANID:          "100",
	}
	obj := makeTestObj("test-cudn", annots)

	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")
	node2 := makeBareMetalNode("bm-node-2", "ibm://acct/us-south/us-south-1/server-2")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, node1, node2).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = ownAttachmentsFn("test-cudn", "vla-1", "vla-2")
	deletedAttachments := map[string]string{}
	mockVPC.DeleteVLANAttachmentFn = func(ctx context.Context, bmServerID, attachmentID string) error {
		deletedAttachments[bmServerID] = attachmentID
		return nil
	}

	_, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}

	if mockVPC.CallCount("DeleteVLANAttachment") != 2 {
		t.Errorf("expected 2 DeleteVLANAttachment calls, got %d", mockVPC.CallCount("DeleteVLANAttachment"))
	}

	if deletedAttachments["server-1"] != "vla-1" {
		t.Errorf("expected server-1 -> vla-1, got %q", deletedAttachments["server-1"])
	}
	if deletedAttachments["server-2"] != "vla-2" {
		t.Errorf("expected server-2 -> vla-2, got %q", deletedAttachments["server-2"])
	}
}

func TestDeleteVLANAttachments_NilAnnotations_Noop(t *testing.T) {
	scheme := newTestScheme()
	obj := makeTestObj("test-cudn", nil)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()

	_, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}

	if mockVPC.CallCount("DeleteVLANAttachment") != 0 {
		t.Error("DeleteVLANAttachment should not be called with nil annotations")
	}
}

func TestDeleteVLANAttachments_EmptyAttachmentString_Noop(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.VLANAttachments: "",
	}
	obj := makeTestObj("test-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()

	_, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	if err != nil {
		t.Fatalf("DeleteVLANAttachments() error = %v", err)
	}

	if mockVPC.CallCount("DeleteVLANAttachment") != 0 {
		t.Error("DeleteVLANAttachment should not be called with empty attachment string")
	}
}

func TestDeleteVLANAttachments_VPCError_ReturnsError(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.VLANAttachments: "bm-node-1:vla-1",
		annotations.VLANID:          "100",
	}
	obj := makeTestObj("test-cudn", annots)

	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, node1).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = ownAttachmentsFn("test-cudn", "vla-1", "vla-2")
	mockVPC.DeleteVLANAttachmentFn = func(ctx context.Context, bmServerID, attachmentID string) error {
		return fmt.Errorf("VPC API error: internal server error")
	}

	_, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	if err == nil {
		t.Fatal("expected error from VPC API failure")
	}
}

func TestDeleteVLANAttachments_NotFound_Tolerates(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.VLANAttachments: "bm-node-1:vla-1",
		annotations.VLANID:          "100",
	}
	obj := makeTestObj("test-cudn", annots)

	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, node1).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = ownAttachmentsFn("test-cudn", "vla-1", "vla-2")
	mockVPC.DeleteVLANAttachmentFn = func(ctx context.Context, bmServerID, attachmentID string) error {
		return fmt.Errorf("VPC API error: not found")
	}

	_, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	if err != nil {
		t.Fatalf("expected 404 to be tolerated, got error: %v", err)
	}
}

func TestDeleteVLANAttachments_NodeNotFound_DeletesOthersThenFails(t *testing.T) {
	scheme := newTestScheme()

	annots := map[string]string{
		annotations.VLANAttachments: "missing-node:vla-1,bm-node-1:vla-2",
		annotations.VLANID:          "100",
	}
	obj := makeTestObj("test-cudn", annots)

	// Only create bm-node-1 — missing-node does not exist
	node1 := makeBareMetalNode("bm-node-1", "ibm://acct/us-south/us-south-1/server-1")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj, node1).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = ownAttachmentsFn("test-cudn", "vla-1", "vla-2")
	mockVPC.DeleteVLANAttachmentFn = func(ctx context.Context, bmServerID, attachmentID string) error {
		return nil
	}

	_, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	if err == nil {
		t.Fatal("DeleteVLANAttachments() = nil, want an error for the node that cannot be mapped")
	}

	// missing-node cannot be mapped, so it is reported; bm-node-1 is still deleted.
	if mockVPC.CallCount("DeleteVLANAttachment") != 1 {
		t.Errorf("expected 1 DeleteVLANAttachment call (the mapped node), got %d", mockVPC.CallCount("DeleteVLANAttachment"))
	}
}

// ─── DeleteVPCSubnet tests ───

func TestDeleteVPCSubnet_DeletesSubnet(t *testing.T) {
	annots := map[string]string{
		annotations.SubnetID: "subnet-to-delete",
	}
	obj := makeTestObj("test-cudn", annots)

	mockVPC := vpc.NewMockClient()
	var deletedID string
	mockVPC.DeleteSubnetFn = func(ctx context.Context, subnetID string) error {
		deletedID = subnetID
		return nil
	}

	err := DeleteVPCSubnet(context.Background(), mockVPC, obj)
	if err != nil {
		t.Fatalf("DeleteVPCSubnet() error = %v", err)
	}

	if deletedID != "subnet-to-delete" {
		t.Errorf("expected to delete 'subnet-to-delete', got %q", deletedID)
	}
	if mockVPC.CallCount("DeleteSubnet") != 1 {
		t.Errorf("expected 1 DeleteSubnet call, got %d", mockVPC.CallCount("DeleteSubnet"))
	}
}

func TestDeleteVPCSubnet_NilAnnotations_Noop(t *testing.T) {
	obj := makeTestObj("test-cudn", nil)

	mockVPC := vpc.NewMockClient()

	err := DeleteVPCSubnet(context.Background(), mockVPC, obj)
	if err != nil {
		t.Fatalf("DeleteVPCSubnet() error = %v", err)
	}

	if mockVPC.CallCount("DeleteSubnet") != 0 {
		t.Error("DeleteSubnet should not be called with nil annotations")
	}
}

func TestDeleteVPCSubnet_EmptySubnetID_Noop(t *testing.T) {
	annots := map[string]string{
		annotations.SubnetID: "",
	}
	obj := makeTestObj("test-cudn", annots)

	mockVPC := vpc.NewMockClient()

	err := DeleteVPCSubnet(context.Background(), mockVPC, obj)
	if err != nil {
		t.Fatalf("DeleteVPCSubnet() error = %v", err)
	}

	if mockVPC.CallCount("DeleteSubnet") != 0 {
		t.Error("DeleteSubnet should not be called with empty subnet-id")
	}
}

func TestDeleteVPCSubnet_VPCError(t *testing.T) {
	annots := map[string]string{
		annotations.SubnetID: "subnet-failing",
	}
	obj := makeTestObj("test-cudn", annots)

	mockVPC := vpc.NewMockClient()
	mockVPC.DeleteSubnetFn = func(ctx context.Context, subnetID string) error {
		return fmt.Errorf("VPC API error: conflict")
	}

	err := DeleteVPCSubnet(context.Background(), mockVPC, obj)
	if err == nil {
		t.Fatal("expected error from VPC API failure")
	}
}

func TestDeleteVPCSubnet_NotFound_Tolerates(t *testing.T) {
	annots := map[string]string{
		annotations.SubnetID: "subnet-gone",
	}
	obj := makeTestObj("test-cudn", annots)

	mockVPC := vpc.NewMockClient()
	mockVPC.DeleteSubnetFn = func(ctx context.Context, subnetID string) error {
		return fmt.Errorf("VPC API error: subnet not found")
	}

	err := DeleteVPCSubnet(context.Background(), mockVPC, obj)
	if err != nil {
		t.Fatalf("expected 404 to be tolerated, got error: %v", err)
	}
}

// ─── SubnetHasActiveVNIs tests ───

func TestSubnetHasActiveVNIs_NoReservedIPs_ReturnsFalse(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetReservedIPsFn = func(_ context.Context, _ string) ([]vpc.ReservedIP, error) {
		return nil, nil
	}
	has, count, err := SubnetHasActiveVNIs(context.Background(), mockVPC, "subnet-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if has || count != 0 {
		t.Fatalf("expected no active VNIs, got has=%v count=%d", has, count)
	}
}

func TestSubnetHasActiveVNIs_ProviderOwnedOnly_ReturnsFalse(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetReservedIPsFn = func(_ context.Context, _ string) ([]vpc.ReservedIP, error) {
		return []vpc.ReservedIP{{ID: "rip-1", Address: "10.0.0.1", Owner: "provider"}}, nil
	}
	has, count, err := SubnetHasActiveVNIs(context.Background(), mockVPC, "subnet-1")
	if err != nil || has || count != 0 {
		t.Fatalf("expected provider-owned IPs to be ignored, got err=%v has=%v count=%d", err, has, count)
	}
}

func TestSubnetHasActiveVNIs_UserOwnedIP_ReturnsTrue(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetReservedIPsFn = func(_ context.Context, _ string) ([]vpc.ReservedIP, error) {
		return []vpc.ReservedIP{
			{ID: "rip-1", Address: "10.0.0.1", Owner: "provider"},
			{ID: "rip-2", Address: "10.0.0.5", Owner: "user"},
		}, nil
	}
	has, count, err := SubnetHasActiveVNIs(context.Background(), mockVPC, "subnet-1")
	if err != nil || !has || count != 1 {
		t.Fatalf("expected 1 active VNI, got err=%v has=%v count=%d", err, has, count)
	}
}

func TestSubnetHasActiveVNIs_SubnetNotFound_ReturnsFalse(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetReservedIPsFn = func(_ context.Context, subnetID string) ([]vpc.ReservedIP, error) {
		return nil, fmt.Errorf("VPC API ListSubnetReservedIps(%s): Subnet not found", subnetID)
	}
	has, count, err := SubnetHasActiveVNIs(context.Background(), mockVPC, "subnet-gone")
	if err != nil {
		t.Fatalf("expected not-found to be tolerated, got error: %v", err)
	}
	if has || count != 0 {
		t.Fatalf("expected has=false count=0, got has=%v count=%d", has, count)
	}
}

func TestSubnetHasActiveVNIs_VPCError_ReturnsError(t *testing.T) {
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetReservedIPsFn = func(_ context.Context, _ string) ([]vpc.ReservedIP, error) {
		return nil, fmt.Errorf("VPC API: internal server error")
	}
	_, _, err := SubnetHasActiveVNIs(context.Background(), mockVPC, "subnet-1")
	if err == nil {
		t.Fatal("expected error for non-404 VPC failure")
	}
}

// ─── ParseAttachments tests ───

func TestParseAttachments(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  map[string]string
	}{
		{
			name:  "empty string",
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
			input: "node1:att-123,node2:att-456,node3:att-789",
			want:  map[string]string{"node1": "att-123", "node2": "att-456", "node3": "att-789"},
		},
		{
			name:  "malformed entry skipped",
			input: "node1:att-123,badentry,node2:att-456",
			want:  map[string]string{"node1": "att-123", "node2": "att-456"},
		},
		{
			name:  "entry with spaces",
			input: " node1 : att-123 , node2 : att-456 ",
			want:  map[string]string{"node1": "att-123", "node2": "att-456"},
		},
		{
			name:  "colon in value",
			input: "node1:att:123",
			want:  map[string]string{"node1": "att:123"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseAttachments(tt.input)
			if len(got) != len(tt.want) {
				t.Errorf("ParseAttachments(%q) returned %d entries, want %d", tt.input, len(got), len(tt.want))
				return
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("ParseAttachments(%q)[%q] = %q, want %q", tt.input, k, got[k], v)
				}
			}
		})
	}
}

// ─── SerializeAttachments tests ───

func TestSerializeAttachments(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]string
	}{
		{
			name:  "empty map",
			input: map[string]string{},
		},
		{
			name:  "single entry",
			input: map[string]string{"node1": "att-123"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := SerializeAttachments(tt.input)
			if len(tt.input) == 0 {
				if result != "" {
					t.Errorf("SerializeAttachments(empty) = %q, want empty", result)
				}
				return
			}
			// Parse it back and verify roundtrip
			parsed := ParseAttachments(result)
			if len(parsed) != len(tt.input) {
				t.Errorf("roundtrip: got %d entries, want %d", len(parsed), len(tt.input))
			}
			for k, v := range tt.input {
				if parsed[k] != v {
					t.Errorf("roundtrip: [%q] = %q, want %q", k, parsed[k], v)
				}
			}
		})
	}
}

func TestSerializeAttachments_Roundtrip(t *testing.T) {
	input := map[string]string{
		"bm-node-1": "vla-abc",
		"bm-node-2": "vla-def",
		"bm-node-3": "vla-ghi",
	}
	serialized := SerializeAttachments(input)
	parsed := ParseAttachments(serialized)

	if len(parsed) != len(input) {
		t.Fatalf("roundtrip: got %d entries, want %d", len(parsed), len(input))
	}
	for k, v := range input {
		if parsed[k] != v {
			t.Errorf("roundtrip: [%q] = %q, want %q", k, parsed[k], v)
		}
	}

	// Verify the serialized format contains all entries
	for k, v := range input {
		expected := k + ":" + v
		if !strings.Contains(serialized, expected) {
			t.Errorf("serialized %q does not contain %q", serialized, expected)
		}
	}
}

// ─── IsBareMetalNode tests ───

func TestIsBareMetalNode(t *testing.T) {
	tests := []struct {
		name         string
		instanceType string
		want         bool
	}{
		{"bare metal bx2", "bx2-metal-96x384", true},
		{"bare metal cx2d", "cx2d-metal-96x384", true},
		{"virtual bx2", "bx2-4x16", false},
		{"virtual cx2", "cx2-8x16", false},
		{"empty instance type", "", false},
		{"metal keyword only", "metal", true},
		{"contains metal mid-word", "not-a-metallic-node", true}, // "metal" is a substring
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{},
				},
			}
			if tt.instanceType != "" {
				node.Labels["node.kubernetes.io/instance-type"] = tt.instanceType
			}
			got := IsBareMetalNode(node)
			if got != tt.want {
				t.Errorf("IsBareMetalNode(instanceType=%q) = %v, want %v", tt.instanceType, got, tt.want)
			}
		})
	}
}

func TestIsBareMetalNode_NilLabels(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			// No labels
		},
	}
	got := IsBareMetalNode(node)
	if got {
		t.Error("IsBareMetalNode should return false for node without labels")
	}
}

// ─── ExtractBMServerID tests ───

func TestExtractBMServerID(t *testing.T) {
	tests := []struct {
		name       string
		providerID string
		want       string
	}{
		{
			name:       "standard IBM provider ID",
			providerID: "ibm://acct123/us-south/us-south-1/bm-server-abc",
			want:       "bm-server-abc",
		},
		{
			name:       "without ibm:// prefix",
			providerID: "acct123/us-south/us-south-1/bm-server-xyz",
			want:       "bm-server-xyz",
		},
		{
			name:       "empty string",
			providerID: "",
			want:       "",
		},
		{
			name:       "too few parts",
			providerID: "ibm://acct/region",
			want:       "",
		},
		{
			name:       "exactly 3 parts (no server ID)",
			providerID: "ibm://acct/region/zone",
			want:       "",
		},
		{
			name:       "extra parts",
			providerID: "ibm://acct/region/zone/server-id/extra",
			want:       "server-id",
		},
		{
			name:       "server ID with dashes",
			providerID: "ibm://acct-123/us-south/us-south-1/bms-abcd-1234-efgh-5678",
			want:       "bms-abcd-1234-efgh-5678",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractBMServerID(tt.providerID)
			if got != tt.want {
				t.Errorf("ExtractBMServerID(%q) = %q, want %q", tt.providerID, got, tt.want)
			}
		})
	}
}

// ─── resolveNodeBMServerID tests (indirect via DeleteVLANAttachments) ───

func TestResolveNodeBMServerID_ExistingNode(t *testing.T) {
	scheme := newTestScheme()

	node := makeBareMetalNode("test-node", "ibm://acct/us-south/us-south-1/server-xyz")

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(node).
		Build()

	got := resolveNodeBMServerID(context.Background(), fakeClient, "test-node")
	if got != "server-xyz" {
		t.Errorf("resolveNodeBMServerID() = %q, want %q", got, "server-xyz")
	}
}

func TestResolveNodeBMServerID_NodeNotFound(t *testing.T) {
	scheme := newTestScheme()

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		Build()

	got := resolveNodeBMServerID(context.Background(), fakeClient, "nonexistent")
	if got != "" {
		t.Errorf("resolveNodeBMServerID() = %q, want empty for missing node", got)
	}
}

// ─── EnsureVPCSubnet Public Gateway passthrough tests ───

func TestEnsureVPCSubnet_PassesThroughPublicGatewayID(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID:           "vpc-123",
		annotations.Zone:            "us-south-1",
		annotations.CIDR:            "10.240.64.0/24",
		annotations.ACLID:           "acl-1",
		annotations.PublicGatewayID: "pgw-abc123",
	}
	obj := makeTestObj("pgw-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	var capturedOpts vpc.CreateSubnetOptions
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		capturedOpts = opts
		return &vpc.Subnet{
			ID:     "subnet-pgw-1",
			Name:   opts.Name,
			CIDR:   opts.CIDR,
			Status: "available",
		}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if !created {
		t.Error("expected created=true for new subnet")
	}

	if capturedOpts.PublicGatewayID != "pgw-abc123" {
		t.Errorf("expected PublicGatewayID='pgw-abc123', got %q", capturedOpts.PublicGatewayID)
	}
}

func TestEnsureVPCSubnet_AdoptRejectsCIDRMismatch(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
	}
	obj := makeTestObj("mismatch-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	// ListSubnets returns a subnet with the expected name but a different CIDR
	mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{
			{
				ID:     "subnet-wrong-cidr",
				Name:   NetworkSubnetName("cluster-abc", "", "mismatch-cudn"),
				CIDR:   "10.240.99.0/24",
				Status: "available",
			},
		}, nil
	}
	// The listed subnet genuinely exists (not a ghost) — GetSubnet confirms it.
	mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: subnetID, Name: NetworkSubnetName("cluster-abc", "", "mismatch-cudn"), CIDR: "10.240.99.0/24", Status: "available"}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err == nil {
		t.Fatal("expected error for CIDR mismatch on adoption")
	}
	if created {
		t.Error("expected created=false on CIDR mismatch")
	}
	if !strings.Contains(err.Error(), "has CIDR") {
		t.Errorf("expected CIDR mismatch error, got: %v", err)
	}

	// Verify error was written to annotation
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "mismatch-cudn"}, updated); getErr != nil {
		t.Fatalf("Failed to get updated object: %v", getErr)
	}
	updatedAnnots := updated.GetAnnotations()
	if updatedAnnots[annotations.SubnetStatus] != "error" {
		t.Errorf("expected subnet-status='error', got %q", updatedAnnots[annotations.SubnetStatus])
	}
	if !strings.Contains(updatedAnnots[annotations.SubnetError], "10.240.99.0/24") {
		t.Errorf("expected subnet-error to mention existing CIDR, got %q", updatedAnnots[annotations.SubnetError])
	}

	// CreateSubnet should NOT have been called
	if mockVPC.CallCount("CreateSubnet") != 0 {
		t.Error("CreateSubnet should not be called on CIDR mismatch")
	}
}

func TestEnsureVPCSubnet_AdoptMatchingCIDR(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
	}
	obj := makeTestObj("adopt-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{
			{
				ID:     "subnet-existing",
				Name:   NetworkSubnetName("cluster-abc", "", "adopt-cudn"),
				CIDR:   "10.240.64.0/24",
				Status: "available",
			},
		}, nil
	}
	// The listed subnet genuinely exists (not a ghost) — GetSubnet confirms it.
	mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: subnetID, Name: NetworkSubnetName("cluster-abc", "", "adopt-cudn"), CIDR: "10.240.64.0/24", Status: "available"}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if !created {
		t.Error("expected created=true for adopted subnet")
	}

	// Verify adoption wrote the correct subnet ID
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "adopt-cudn"}, updated); getErr != nil {
		t.Fatalf("Failed to get updated object: %v", getErr)
	}
	updatedAnnots := updated.GetAnnotations()
	if updatedAnnots[annotations.SubnetID] != "subnet-existing" {
		t.Errorf("expected subnet-id='subnet-existing', got %q", updatedAnnots[annotations.SubnetID])
	}

	// CreateSubnet should NOT have been called (adopted instead)
	if mockVPC.CallCount("CreateSubnet") != 0 {
		t.Error("CreateSubnet should not be called when adopting existing subnet")
	}
}

func TestEnsureVPCSubnet_SelfHealsStaleSubnetID(t *testing.T) {
	scheme := newTestScheme()
	// subnet-id points to a subnet deleted out-of-band; GetSubnet confirms it's gone.
	annots := map[string]string{
		annotations.SubnetID:     "dead-subnet",
		annotations.SubnetStatus: "available",
		annotations.VPCID:        "vpc-123",
		annotations.Zone:         "us-south-1",
		annotations.CIDR:         "10.240.64.0/24",
	}
	obj := makeTestObj("heal-cudn", annots)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
		return nil, fmt.Errorf("Subnet not found")
	}
	mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
		return nil, nil // nothing to adopt → must create fresh
	}
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "subnet-fresh", Name: opts.Name, CIDR: opts.CIDR, Status: "available"}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if !created {
		t.Error("expected created=true after healing a stale subnet-id")
	}
	if mockVPC.CallCount("CreateSubnet") != 1 {
		t.Errorf("expected CreateSubnet called once after healing, got %d", mockVPC.CallCount("CreateSubnet"))
	}
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "heal-cudn"}, updated); getErr != nil {
		t.Fatalf("Failed to get updated object: %v", getErr)
	}
	if got := updated.GetAnnotations()[annotations.SubnetID]; got != "subnet-fresh" {
		t.Errorf("expected subnet-id healed to 'subnet-fresh', got %q", got)
	}
}

func TestEnsureVPCSubnet_SkipsGhostSubnetOnAdopt(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
	}
	obj := makeTestObj("ghost-cudn", annots)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()

	mockVPC := vpc.NewMockClient()
	// ListSubnets returns a stale ghost entry matching the name...
	mockVPC.ListSubnetsFn = func(ctx context.Context, vpcID string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{{ID: "ghost-subnet", Name: NetworkSubnetName("cluster-abc", "", "ghost-cudn"), CIDR: "10.240.64.0/24", Status: "available"}}, nil
	}
	// ...but GetSubnet proves it doesn't actually exist → must not adopt it.
	mockVPC.GetSubnetFn = func(ctx context.Context, subnetID string) (*vpc.Subnet, error) {
		return nil, fmt.Errorf("Subnet not found")
	}
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "subnet-fresh", Name: opts.Name, CIDR: opts.CIDR, Status: "available"}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if !created {
		t.Error("expected created=true (ghost skipped, fresh subnet created)")
	}
	if mockVPC.CallCount("CreateSubnet") != 1 {
		t.Errorf("expected CreateSubnet called once (ghost not adopted), got %d", mockVPC.CallCount("CreateSubnet"))
	}
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "ghost-cudn"}, updated); getErr != nil {
		t.Fatalf("Failed to get updated object: %v", getErr)
	}
	if got := updated.GetAnnotations()[annotations.SubnetID]; got != "subnet-fresh" {
		t.Errorf("expected subnet-id='subnet-fresh' (ghost not adopted), got %q", got)
	}
}

func TestDecideSubnetTeardown(t *testing.T) {
	const max = 5
	cases := []struct {
		name          string
		hasActiveVNIs bool
		attempts      int
		want          SubnetTeardownAction
	}{
		{"empty subnet deletes now", false, 0, SubnetDelete},
		{"active VNIs, first attempt requeues (keeps finalizer)", true, 0, SubnetRequeue},
		{"active VNIs, just under cap requeues", true, max - 1, SubnetRequeue},
		{"active VNIs, at cap gives up", true, max, SubnetGiveUp},
		{"active VNIs, over cap gives up", true, max + 3, SubnetGiveUp},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideSubnetTeardown(tc.hasActiveVNIs, tc.attempts, max); got != tc.want {
				t.Errorf("DecideSubnetTeardown(%v, %d, %d) = %v, want %v", tc.hasActiveVNIs, tc.attempts, max, got, tc.want)
			}
		})
	}
}

// ─── NewCUDNAnnotationResolver tests ───

// localNetCUDN builds a ClusterUserDefinedNetwork with spec.network.topology=LocalNet
// and the given VPC annotations.
func localNetCUDN(name string, annots map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"})
	obj.SetName(name)
	_ = unstructured.SetNestedField(obj.Object, "LocalNet", "spec", "network", "topology")
	if annots != nil {
		obj.SetAnnotations(annots)
	}
	return obj
}

// layer2CUDN builds a ClusterUserDefinedNetwork with spec.network.topology=Layer2.
func layer2CUDN(name, ipamMode string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"})
	obj.SetName(name)
	_ = unstructured.SetNestedField(obj.Object, "Layer2", "spec", "network", "topology")
	_ = unstructured.SetNestedField(obj.Object, ipamMode, "spec", "network", "layer2", "ipam", "mode")
	return obj
}

// layer2UDN builds a namespaced UserDefinedNetwork with spec.topology=Layer2.
func layer2UDN(name, namespace, ipamMode string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "UserDefinedNetwork"})
	obj.SetName(name)
	obj.SetNamespace(namespace)
	_ = unstructured.SetNestedField(obj.Object, "Layer2", "spec", "topology")
	_ = unstructured.SetNestedField(obj.Object, ipamMode, "spec", "layer2", "ipam", "mode")
	return obj
}

// fakeClientWith returns a fake controller-runtime client pre-loaded with the given objects.
func fakeClientWith(objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(objs...).Build()
}

func TestNewCUDNAnnotationResolver_HappyPath(t *testing.T) {
	cudn := localNetCUDN("my-net", map[string]string{
		annotations.SubnetID: "subnet-abc",
		annotations.VLANID:   "42",
		annotations.VPCID:    "vpc-xyz",
	})

	resolver := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	got, err := resolver(context.Background(), "my-net", "some-ns")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.SubnetID != "subnet-abc" {
		t.Errorf("SubnetID = %q, want %q", got.SubnetID, "subnet-abc")
	}
	if got.VLANID != 42 {
		t.Errorf("VLANID = %d, want 42", got.VLANID)
	}
	if got.VPCID != "vpc-xyz" {
		t.Errorf("VPCID = %q, want %q", got.VPCID, "vpc-xyz")
	}
}

func TestNewCUDNAnnotationResolver_NotFound(t *testing.T) {
	resolver := NewCUDNAnnotationResolver(fakeClientWith())
	_, err := resolver(context.Background(), "missing-net", "some-ns")
	if err == nil {
		t.Fatal("expected error for missing CUDN, got nil")
	}
}

func TestNewCUDNAnnotationResolver_MissingSubnetID(t *testing.T) {
	cudn := localNetCUDN("no-subnet", map[string]string{
		annotations.VLANID: "10",
		annotations.VPCID:  "vpc-xyz",
		// SubnetID missing
	})

	resolver := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	_, err := resolver(context.Background(), "no-subnet", "some-ns")
	if err == nil {
		t.Fatal("expected error for missing subnet-id annotation, got nil")
	}
}

func TestNewCUDNAnnotationResolver_MissingVLANID(t *testing.T) {
	cudn := localNetCUDN("no-vlan", map[string]string{
		annotations.SubnetID: "subnet-abc",
		annotations.VPCID:    "vpc-xyz",
		// VLANID missing
	})

	resolver := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	_, err := resolver(context.Background(), "no-vlan", "some-ns")
	if err == nil {
		t.Fatal("expected error for missing vlan-id annotation, got nil")
	}
}

func TestNewCUDNAnnotationResolver_InvalidVLANID(t *testing.T) {
	cudn := localNetCUDN("bad-vlan", map[string]string{
		annotations.SubnetID: "subnet-abc",
		annotations.VLANID:   "not-a-number",
		annotations.VPCID:    "vpc-xyz",
	})

	resolver := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	_, err := resolver(context.Background(), "bad-vlan", "some-ns")
	if err == nil {
		t.Fatal("expected error for unparseable vlan-id, got nil")
	}
}

func TestNewCUDNAnnotationResolver_MissingVPCID_NoError(t *testing.T) {
	// VPCID is optional in the new resolver — missing it must NOT cause an error.
	cudn := localNetCUDN("no-vpc", map[string]string{
		annotations.SubnetID: "subnet-abc",
		annotations.VLANID:   "10",
		// VPCID deliberately absent
	})

	resolver := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	got, err := resolver(context.Background(), "no-vpc", "some-ns")
	if err != nil {
		t.Fatalf("expected no error when VPCID is absent (not required), got: %v", err)
	}
	if got.VPCID != "" {
		t.Errorf("expected empty VPCID, got %q", got.VPCID)
	}
}

// ─── TestResolveNetwork tests (new topology-aware resolver) ───

func TestResolveNetwork_LocalNet(t *testing.T) {
	cudn := localNetCUDN("nrt-ln", map[string]string{
		annotations.SubnetID: "0711-sub", annotations.VLANID: "100",
		annotations.VPCID: "r006-vpc", annotations.CIDR: "10.240.64.0/24",
	})
	r := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	got, err := r(context.Background(), "nrt-ln", "vm-demo")
	if err != nil {
		t.Fatal(err)
	}
	if got.Topology != "LocalNet" || got.SubnetID != "0711-sub" || got.VLANID != 100 || got.CIDR != "10.240.64.0/24" {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestResolveNetwork_Layer2CUDN_NoSubnetRequired(t *testing.T) {
	cudn := layer2CUDN("nrt-l2", "Disabled")
	r := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	got, err := r(context.Background(), "nrt-l2", "vm-demo")
	if err != nil {
		t.Fatalf("Layer2 must not require subnet-id: %v", err)
	}
	if got.Topology != "Layer2" || got.IPAMMode != "Disabled" {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestResolveNetwork_Layer2UDN_Namespaced(t *testing.T) {
	udn := layer2UDN("nrt-udn", "vm-demo", "Enabled")
	r := NewCUDNAnnotationResolver(fakeClientWith(udn))
	got, err := r(context.Background(), "nrt-udn", "vm-demo")
	if err != nil {
		t.Fatal(err)
	}
	if got.Topology != "Layer2" || got.IPAMMode != "Enabled" {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestResolveNetwork_LocalNetMissingSubnet_Errors(t *testing.T) {
	cudn := localNetCUDN("bad", map[string]string{annotations.VLANID: "100"})
	r := NewCUDNAnnotationResolver(fakeClientWith(cudn))
	if _, err := r(context.Background(), "bad", "vm-demo"); err == nil {
		t.Fatal("expected error for LocalNet missing subnet-id")
	}
}

// ─── EnsureVPCSubnet ExplicitAdopt tests ───

func TestEnsureVPCSubnet_ExplicitAdopt_Adopts(t *testing.T) {
	obj := makeTestObj("net1", map[string]string{
		annotations.ExistingSubnetID: "sub-existing",
		annotations.VLANID:           "100",
	})
	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "sub-existing", Name: "byo-subnet", CIDR: "172.16.100.0/24", Status: "available", VPCID: "vpc-123", Zone: "us-south-1"}, nil
	}
	createCalled := false
	mockVPC.CreateSubnetFn = func(_ context.Context, _ vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		createCalled = true
		return nil, fmt.Errorf("should not create")
	}
	ok, err := EnsureVPCSubnet(context.Background(), fakeClientWith(obj), mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil || !ok {
		t.Fatalf("adopt: ok=%v err=%v", ok, err)
	}
	if createCalled {
		t.Fatal("CreateSubnet must not be called in adopt mode")
	}
	a := obj.GetAnnotations()
	if a[annotations.SubnetID] != "sub-existing" || a[annotations.SubnetAdopted] != "true" || a[annotations.SubnetName] != "byo-subnet" {
		t.Fatalf("unexpected annotations: %v", a)
	}
}

// TestEnsureVPCSubnet_ExplicitAdopt_WritesCIDRAnnotation verifies adoption
// persists the subnet's CIDR so downstream consumers (gateway uplink prefix +
// default route) can derive routing without the admin supplying it by hand.
func TestEnsureVPCSubnet_ExplicitAdopt_WritesCIDRAnnotation(t *testing.T) {
	obj := makeTestObj("net1", map[string]string{
		annotations.ExistingSubnetID: "sub-existing",
		annotations.VLANID:           "100",
	})
	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "sub-existing", Name: "byo-subnet", CIDR: "172.16.100.0/24", Status: "available", VPCID: "vpc-123", Zone: "us-south-1"}, nil
	}
	ok, err := EnsureVPCSubnet(context.Background(), fakeClientWith(obj), mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil || !ok {
		t.Fatalf("adopt: ok=%v err=%v", ok, err)
	}
	if got := obj.GetAnnotations()[annotations.CIDR]; got != "172.16.100.0/24" {
		t.Fatalf("expected CIDR annotation '172.16.100.0/24' after adoption, got %q", got)
	}
}

func TestEnsureVPCSubnet_ExplicitAdopt_WrongZone_Errors(t *testing.T) {
	obj := makeTestObj("net1", map[string]string{annotations.ExistingSubnetID: "sub-x", annotations.VLANID: "100"})
	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(_ context.Context, _ string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "sub-x", CIDR: "10.0.0.0/24", VPCID: "vpc-123", Zone: "us-south-2"}, nil
	}
	ok, err := EnsureVPCSubnet(context.Background(), fakeClientWith(obj), mockVPC, obj, "c", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("config-error path must return nil error (no requeue), got %v", err)
	}
	if ok || obj.GetAnnotations()[annotations.SubnetError] == "" {
		t.Fatalf("expected zone-mismatch error, ok=%v ann=%v", ok, obj.GetAnnotations())
	}
}

func TestEnsureVPCSubnet_ExplicitAdopt_CIDRContradiction_Errors(t *testing.T) {
	obj := makeTestObj("net1", map[string]string{annotations.ExistingSubnetID: "sub-x", annotations.CIDR: "10.9.9.0/24", annotations.VLANID: "100"})
	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(_ context.Context, _ string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "sub-x", CIDR: "172.16.100.0/24", VPCID: "vpc-123", Zone: "us-south-1"}, nil
	}
	ok, err := EnsureVPCSubnet(context.Background(), fakeClientWith(obj), mockVPC, obj, "c", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("config-error path must return nil error (no requeue), got %v", err)
	}
	if ok || obj.GetAnnotations()[annotations.SubnetError] == "" {
		t.Fatal("expected CIDR-contradiction error")
	}
}

func TestEnsureVPCSubnet_ExplicitAdopt_GetError_Requeues(t *testing.T) {
	obj := makeTestObj("net1", map[string]string{annotations.ExistingSubnetID: "existing-subnet-id", annotations.VLANID: "100"})
	mockVPC := vpc.NewMockClient()
	mockVPC.GetSubnetFn = func(_ context.Context, _ string) (*vpc.Subnet, error) {
		return nil, fmt.Errorf("boom")
	}
	ok, err := EnsureVPCSubnet(context.Background(), fakeClientWith(obj), mockVPC, obj, "c", "test", "vpc-123", "us-south-1", "")
	if ok {
		t.Fatal("expected ok=false on GetSubnet error")
	}
	if err == nil {
		t.Fatal("expected non-nil error (transient failure must requeue)")
	}
	if obj.GetAnnotations()[annotations.SubnetError] == "" {
		t.Fatal("expected SubnetError annotation to be set")
	}
}

func TestEnsureVPCSubnet_OmitsPublicGatewayWhenNotSet(t *testing.T) {
	scheme := newTestScheme()
	annots := map[string]string{
		annotations.VPCID: "vpc-123",
		annotations.Zone:  "us-south-1",
		annotations.CIDR:  "10.240.64.0/24",
		annotations.ACLID: "acl-1",
	}
	obj := makeTestObj("no-pgw-cudn", annots)

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(obj).
		Build()

	mockVPC := vpc.NewMockClient()
	var capturedOpts vpc.CreateSubnetOptions
	mockVPC.CreateSubnetFn = func(ctx context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		capturedOpts = opts
		return &vpc.Subnet{
			ID:     "subnet-no-pgw-1",
			Name:   opts.Name,
			CIDR:   opts.CIDR,
			Status: "available",
		}, nil
	}

	created, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() error = %v", err)
	}
	if !created {
		t.Error("expected created=true for new subnet")
	}

	if capturedOpts.PublicGatewayID != "" {
		t.Errorf("expected PublicGatewayID='', got %q", capturedOpts.PublicGatewayID)
	}
}

// ─── EnsureVPCSubnet AutoAdoptByCIDR tests ───

func TestEnsureVPCSubnet_AutoAdoptByCIDR_SingleMatch(t *testing.T) {
	// Object name "localnet-1" + clusterID "cluster-abc" → computed subnetName "rovs-cluster-abc-localnet-1".
	// The mock returns a subnet named "rovs-sno1-localnet-1" (different cluster prefix) so the by-name
	// loop skips it, and the CIDR scan should match it instead.
	obj := makeTestObj("localnet-1", map[string]string{
		annotations.CIDR:   "172.16.100.0/24",
		annotations.VLANID: "100",
		annotations.ACLID:  "acl-1",
	})
	createCalled := false
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetsFn = func(_ context.Context, _ string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{{ID: "sub-foreign", Name: "rovs-sno1-localnet-1", CIDR: "172.16.100.0/24", Status: "available", VPCID: "vpc-123", Zone: "us-south-1"}}, nil
	}
	mockVPC.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: id, Name: "rovs-sno1-localnet-1", CIDR: "172.16.100.0/24", Status: "available", VPCID: "vpc-123", Zone: "us-south-1"}, nil
	}
	mockVPC.CreateSubnetFn = func(_ context.Context, _ vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		createCalled = true
		return nil, fmt.Errorf("no")
	}

	ok, err := EnsureVPCSubnet(context.Background(), fakeClientWith(obj), mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil || !ok || createCalled {
		t.Fatalf("auto-adopt: ok=%v err=%v createCalled=%v", ok, err, createCalled)
	}
	a := obj.GetAnnotations()
	if a[annotations.SubnetID] != "sub-foreign" || a[annotations.SubnetAdopted] != "true" {
		t.Fatalf("unexpected annotations: %v", a)
	}
}

func TestEnsureVPCSubnet_AutoAdoptByCIDR_Ambiguous_Errors(t *testing.T) {
	// Two subnets share the requested CIDR — ambiguous → must error and set subnet-error annotation.
	obj := makeTestObj("localnet-1", map[string]string{
		annotations.CIDR:   "172.16.100.0/24",
		annotations.VLANID: "100",
		annotations.ACLID:  "acl-1",
	})
	mockVPC := vpc.NewMockClient()
	mockVPC.ListSubnetsFn = func(_ context.Context, _ string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{
			{ID: "s1", Name: "a", CIDR: "172.16.100.0/24", VPCID: "vpc-123", Zone: "us-south-1"},
			{ID: "s2", Name: "b", CIDR: "172.16.100.0/24", VPCID: "vpc-123", Zone: "us-south-1"},
		}, nil
	}

	ok, err := EnsureVPCSubnet(context.Background(), fakeClientWith(obj), mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if ok || err == nil || obj.GetAnnotations()[annotations.SubnetError] == "" {
		t.Fatalf("expected ambiguous error, ok=%v err=%v", ok, err)
	}
}

// TestEnsureVPCSubnet_CreateAfterAdoptedCleared_NotMarkedAdopted verifies Fix 1:
// when a previously auto-adopted subnet was deleted out-of-band (self-heal clears annotations)
// and a brand-new subnet is created, the subnet-adopted marker must NOT survive on the fresh subnet.
func TestEnsureVPCSubnet_CreateAfterAdoptedCleared_NotMarkedAdopted(t *testing.T) {
	// Object starts with subnet-adopted="true" and an empty subnet-id (simulating
	// the state after self-heal OR an object whose prior adoption annotation was
	// left behind by a previous cycle).
	scheme := newTestScheme()
	obj := makeTestObj("regen-cudn", map[string]string{
		annotations.SubnetAdopted: "true",
		annotations.CIDR:          "10.240.64.0/24",
		annotations.VLANID:        "100",
	})
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()

	mockVPC := vpc.NewMockClient()
	// No existing subnets — operator must create a fresh one.
	mockVPC.ListSubnetsFn = func(_ context.Context, _ string) ([]vpc.Subnet, error) {
		return nil, nil
	}
	mockVPC.CreateSubnetFn = func(_ context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: "subnet-brand-new", Name: opts.Name, CIDR: opts.CIDR, Status: "available"}, nil
	}

	ok, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true (subnet was created)")
	}

	// Fetch updated object from fake store to get the annotations written during Update.
	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "regen-cudn"}, updated); getErr != nil {
		t.Fatalf("Failed to get updated object: %v", getErr)
	}
	a := updated.GetAnnotations()

	if a[annotations.SubnetID] != "subnet-brand-new" {
		t.Errorf("expected subnet-id='subnet-brand-new', got %q", a[annotations.SubnetID])
	}
	if v := a[annotations.SubnetAdopted]; v == "true" {
		t.Errorf("subnet-adopted must NOT be 'true' after a fresh create, got %q", v)
	}
}

// TestEnsureVPCSubnet_AutoAdoptByCIDR_WrongZone_NotAdopted verifies Fix 3:
// a listed subnet that matches the requested CIDR but is in the wrong zone must NOT
// be adopted — the operator should fall through to create a fresh subnet instead.
func TestEnsureVPCSubnet_AutoAdoptByCIDR_WrongZone_NotAdopted(t *testing.T) {
	scheme := newTestScheme()
	obj := makeTestObj("zone-cudn", map[string]string{
		annotations.CIDR:   "10.240.64.0/24",
		annotations.VLANID: "100",
	})
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()

	createCalled := false
	mockVPC := vpc.NewMockClient()
	// ListSubnets returns a subnet with the right CIDR but wrong zone ("us-south-2" vs expected "us-south-1").
	mockVPC.ListSubnetsFn = func(_ context.Context, _ string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{
			{ID: "sub-wrong-zone", Name: "some-other-subnet", CIDR: "10.240.64.0/24", VPCID: "vpc-123", Zone: "us-south-2"},
		}, nil
	}
	// GetSubnet should not be needed for the wrong-zone subnet, but provide it for safety.
	mockVPC.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: id, CIDR: "10.240.64.0/24", VPCID: "vpc-123", Zone: "us-south-2"}, nil
	}
	mockVPC.CreateSubnetFn = func(_ context.Context, opts vpc.CreateSubnetOptions) (*vpc.Subnet, error) {
		createCalled = true
		return &vpc.Subnet{ID: "subnet-fresh", Name: opts.Name, CIDR: opts.CIDR, Status: "available"}, nil
	}

	ok, err := EnsureVPCSubnet(context.Background(), fakeClient, mockVPC, obj, "cluster-abc", "test", "vpc-123", "us-south-1", "")
	if err != nil {
		t.Fatalf("EnsureVPCSubnet() unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected ok=true (new subnet created, not adopted)")
	}
	if !createCalled {
		t.Fatal("CreateSubnet must be called when CIDR matches but zone does not")
	}

	updated := &unstructured.Unstructured{}
	updated.SetGroupVersionKind(obj.GroupVersionKind())
	if getErr := fakeClient.Get(context.Background(), types.NamespacedName{Name: "zone-cudn"}, updated); getErr != nil {
		t.Fatalf("Failed to get updated object: %v", getErr)
	}
	a := updated.GetAnnotations()

	if a[annotations.SubnetID] != "subnet-fresh" {
		t.Errorf("expected subnet-id='subnet-fresh', got %q", a[annotations.SubnetID])
	}
	if v := a[annotations.SubnetAdopted]; v == "true" {
		t.Errorf("subnet-adopted must NOT be 'true' for a freshly created subnet, got %q", v)
	}
}

func TestTopologyOf(t *testing.T) {
	cases := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"CUDN Localnet", map[string]any{"network": map[string]any{"topology": "Localnet"}}, "localnet"},
		{"CUDN LocalNet spelling", map[string]any{"network": map[string]any{"topology": "LocalNet"}}, "localnet"},
		{"CUDN Layer2", map[string]any{"network": map[string]any{"topology": "Layer2"}}, "layer2"},
		{"UDN Layer2", map[string]any{"topology": "Layer2"}, "layer2"},
		{"no topology", map[string]any{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{Object: map[string]any{"spec": tc.spec}}
			if got := TopologyOf(obj); got != tc.want {
				t.Errorf("TopologyOf = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDeleteVLANAttachments_UnmappedNodeIsError(t *testing.T) {
	scheme := newTestScheme()
	obj := makeTestObj("test-cudn", map[string]string{
		annotations.VLANAttachments: "ghost-node:vla-9",
	})
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(obj).Build()
	mockVPC := vpc.NewMockClient()

	_, err := DeleteVLANAttachments(context.Background(), fakeClient, mockVPC, obj, "vpc-123", "cluster-abc")
	if err == nil {
		t.Fatal("DeleteVLANAttachments() = nil, want an error: an attachment whose bare metal server cannot be found must not be reported as deleted")
	}
	if !strings.Contains(err.Error(), "ghost-node") {
		t.Errorf("error %q does not name the unmapped node", err)
	}
	if mockVPC.CallCount("DeleteVLANAttachment") != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", mockVPC.CallCount("DeleteVLANAttachment"))
	}
}
