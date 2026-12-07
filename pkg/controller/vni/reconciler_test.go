package vni

import (
	"context"
	"fmt"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return s
}

func TestReconcileNormal_CreateVNI(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-vni",
			Namespace: "default",
		},
		Spec: v1alpha1.VNISpec{
			SubnetRef:        "my-subnet",
			SubnetID:         "subnet-123",
			SecurityGroupIDs: []string{"sg-1"},
			ClusterID:        "cluster-abc",
			VMRef: &v1alpha1.VMReference{
				Namespace: "default",
				Name:      "my-vm",
			},
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{
			ID:         "vni-vpc-id-1",
			Name:       opts.Name,
			MACAddress: "fa:16:3e:aa:bb:cc",
			PrimaryIP: vpc.ReservedIP{
				ID:      "rip-123",
				Address: "10.240.0.5",
			},
		}, nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{
			Name:      "test-vni",
			Namespace: "default",
		},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter != 0 {
		t.Errorf("expected no requeue, got %v", result.RequeueAfter)
	}

	if mockVPC.CallCount("CreateVNI") != 1 {
		t.Errorf("expected CreateVNI to be called once, got %d", mockVPC.CallCount("CreateVNI"))
	}

	// Verify status was updated
	updated := &v1alpha1.VirtualNetworkInterface{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-vni", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VNI: %v", err)
	}

	if updated.Status.VNIID != "vni-vpc-id-1" {
		t.Errorf("expected VNIID = 'vni-vpc-id-1', got %q", updated.Status.VNIID)
	}
	if updated.Status.MACAddress != "fa:16:3e:aa:bb:cc" {
		t.Errorf("expected MACAddress = 'fa:16:3e:aa:bb:cc', got %q", updated.Status.MACAddress)
	}
	if updated.Status.PrimaryIPv4 != "10.240.0.5" {
		t.Errorf("expected PrimaryIPv4 = '10.240.0.5', got %q", updated.Status.PrimaryIPv4)
	}
	if updated.Status.SyncStatus != "Synced" {
		t.Errorf("expected SyncStatus = 'Synced', got %q", updated.Status.SyncStatus)
	}
}

func TestReconcileNormal_ExistingVNI(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "existing-vni",
			Namespace:  "default",
			Finalizers: []string{"vpc.rovs.ibm.com/vni-protection"},
		},
		Spec: v1alpha1.VNISpec{
			SubnetRef: "my-subnet",
			SubnetID:  "subnet-123",
		},
		Status: v1alpha1.VNIStatus{
			VNIID:      "vni-existing-id",
			MACAddress: "fa:16:3e:11:22:33",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "existing-vni", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	// Should NOT create a new VNI since status.VNIID is already set
	if mockVPC.CallCount("CreateVNI") != 0 {
		t.Errorf("CreateVNI should not be called for existing VNI, got %d calls", mockVPC.CallCount("CreateVNI"))
	}
}

func TestReconcileNormal_VPCError(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "failing-vni",
			Namespace: "default",
		},
		Spec: v1alpha1.VNISpec{
			SubnetRef: "my-subnet",
			SubnetID:  "subnet-123",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return nil, fmt.Errorf("VPC API error: quota exceeded")
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "failing-vni", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() should not return error for VPC failures, got %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected requeue after VPC error")
	}

	updated := &v1alpha1.VirtualNetworkInterface{}
	_ = fakeClient.Get(context.Background(), types.NamespacedName{Name: "failing-vni", Namespace: "default"}, updated)
	if updated.Status.SyncStatus != "Failed" {
		t.Errorf("expected SyncStatus = 'Failed', got %q", updated.Status.SyncStatus)
	}
}

func TestReconcileDelete(t *testing.T) {
	scheme := newTestScheme()

	now := metav1.Now()
	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "deleting-vni",
			Namespace:         "default",
			DeletionTimestamp: &now,
			Finalizers:        []string{"vpc.rovs.ibm.com/vni-protection"},
		},
		Spec: v1alpha1.VNISpec{
			SubnetRef: "my-subnet",
		},
		Status: v1alpha1.VNIStatus{
			VNIID: "vni-to-delete",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.DeleteVNIFn = func(ctx context.Context, vniID string) error {
		if vniID != "vni-to-delete" {
			t.Errorf("expected to delete 'vni-to-delete', got %q", vniID)
		}
		return nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "deleting-vni", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("DeleteVNI") != 1 {
		t.Errorf("expected DeleteVNI to be called once, got %d", mockVPC.CallCount("DeleteVNI"))
	}
}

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
		Mode:      rovs.ModeUnmanaged,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "nonexistent", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v for not-found resource", err)
	}
	if result.Requeue {
		t.Error("should not requeue for not-found resource")
	}
}

func TestReconcileROVS_Pending(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rovs-vni",
			Namespace: "default",
		},
		Spec: v1alpha1.VNISpec{
			SubnetRef: "my-subnet",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       vpc.NewMockClient(),
		ROVS:      rovs.NewStubClient("cluster-abc"),
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeROVS,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "rovs-vni", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected requeue for ROVS mode (periodic check)")
	}

	updated := &v1alpha1.VirtualNetworkInterface{}
	_ = fakeClient.Get(context.Background(), types.NamespacedName{Name: "rovs-vni", Namespace: "default"}, updated)
	if updated.Status.SyncStatus != "Pending" {
		t.Errorf("expected SyncStatus = 'Pending', got %q", updated.Status.SyncStatus)
	}
}

func TestReconcile_ModeUnmanaged_UsesVPCClient(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "unmanaged-vni",
			Namespace: "default",
		},
		Spec: v1alpha1.VNISpec{
			SubnetRef:        "my-subnet",
			SubnetID:         "subnet-123",
			SecurityGroupIDs: []string{"sg-1"},
			ClusterID:        "cluster-abc",
			VMRef: &v1alpha1.VMReference{
				Namespace: "default",
				Name:      "my-vm",
			},
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVNIFn = func(ctx context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{
			ID:         "vni-unmanaged-1",
			Name:       opts.Name,
			MACAddress: "fa:16:3e:dd:ee:ff",
			PrimaryIP: vpc.ReservedIP{
				ID:      "rip-456",
				Address: "10.240.0.10",
			},
		}, nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
		// ROVS is intentionally nil — unmanaged mode should not use it
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "unmanaged-vni", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateVNI") != 1 {
		t.Errorf("expected VPC CreateVNI to be called once, got %d", mockVPC.CallCount("CreateVNI"))
	}
}

// mockROVSClient is a minimal ROVSClient for testing scenarios that need
// fine-grained control over availability (e.g. API-unavailable pending path).
type mockROVSClient struct {
	available bool
}

func (m *mockROVSClient) IsAvailable(ctx context.Context) bool { return m.available }
func (m *mockROVSClient) ListAttachments(ctx context.Context, clusterID string) ([]rovs.NetworkAttachment, error) {
	return nil, nil
}
func (m *mockROVSClient) ListAttachmentsByWorker(ctx context.Context, workerID string) ([]rovs.NetworkAttachment, error) {
	return nil, nil
}
func (m *mockROVSClient) AttachVNI(ctx context.Context, opts rovs.AttachOptions) (*rovs.NetworkAttachment, error) {
	return &rovs.NetworkAttachment{VNIID: opts.VNIID, VLANID: opts.VLANID}, nil
}
func (m *mockROVSClient) DetachVNI(ctx context.Context, opts rovs.DetachOptions) error {
	return nil
}

func TestReconcileROVS_CreatesVPCVNIThenAttaches(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vm-a-vni", Namespace: "default"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		CreateVNIFn: func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
			return &vpc.VNI{ID: "vni-1", MACAddress: "02:00:00:00:00:01", PrimaryIP: vpc.ReservedIP{ID: "rip-1", Address: "10.0.0.5"}}, nil
		},
		GetVNIByNameFn: func(_ context.Context, _ string) (*vpc.VNI, error) { return nil, nil },
	}
	mockROVS := &rovs.MockROVSClient{}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-a-vni", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mockVPC.CallCount("CreateVNI") != 1 {
		t.Errorf("expected VPC CreateVNI once, got %d", mockVPC.CallCount("CreateVNI"))
	}
	if mockROVS.CallCount("AttachVNI") != 1 {
		t.Errorf("expected ROVS AttachVNI once, got %d", mockROVS.CallCount("AttachVNI"))
	}

	got := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "vm-a-vni", Namespace: "default"}, got)
	if got.Status.VNIID != "vni-1" || got.Status.PrimaryIPv4 != "10.0.0.5" || !got.Status.Attached {
		t.Errorf("unexpected status: %+v", got.Status)
	}
}

func TestReconcileROVS_FloatingAttachPassesClusterID(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vni-x", Namespace: "default"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 30},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	var gotOpts rovs.AttachOptions
	mockROVS := &rovs.MockROVSClient{AttachVNIFn: func(_ context.Context, o rovs.AttachOptions) (*rovs.NetworkAttachment, error) {
		gotOpts = o
		return &rovs.NetworkAttachment{VNIID: o.VNIID, VLANID: o.VLANID, CanFloat: true}, nil
	}}
	mockVPC := &vpc.MockClient{
		Calls:          make(map[string]int),
		CreateVNIFn:    func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) { return &vpc.VNI{ID: "vni-x", MACAddress: "m", PrimaryIP: vpc.ReservedIP{Address: "10.0.0.9"}}, nil },
		GetVNIByNameFn: func(_ context.Context, _ string) (*vpc.VNI, error) { return nil, nil },
	}
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-x", Namespace: "default"}})

	if gotOpts.ClusterID != "c-1" || gotOpts.WorkerID != "" || gotOpts.VLANID != 30 {
		t.Errorf("expected floating attach with cluster c-1, got %+v", gotOpts)
	}
}

func TestReconcileROVS_PreReservedVNI_APIUnavailable_StaysPending(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-1-vni",
			Namespace: "production",
		},
		Spec: v1alpha1.VNISpec{
			SubnetID: "subnet-abc",
			VMRef: &v1alpha1.VMReference{
				Namespace: "production",
				Name:      "web-1",
			},
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	mockROVS := &mockROVSClient{available: false}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       vpc.NewMockClient(),
		ROVS:      mockROVS,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeROVS,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "web-1-vni", Namespace: "production"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected requeue when ROVS API unavailable")
	}
}

func TestReconcileROVS_LookupErrorRequeuesWithoutCreate(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "flaky-vni", Namespace: "default"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 100},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		GetVNIByNameFn: func(_ context.Context, _ string) (*vpc.VNI, error) {
			return nil, fmt.Errorf("api flake")
		},
		CreateVNIFn: func(_ context.Context, _ vpc.CreateVNIOptions) (*vpc.VNI, error) {
			t.Error("CreateVNI must not be called when lookup fails")
			return nil, fmt.Errorf("should not be called")
		},
	}
	mockROVS := &rovs.MockROVSClient{}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "flaky-vni", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile() returned unexpected error: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected RequeueAfter > 0 on lookup error")
	}
	if mockVPC.CallCount("CreateVNI") != 0 {
		t.Errorf("expected CreateVNI not called, got %d calls", mockVPC.CallCount("CreateVNI"))
	}
	if mockROVS.CallCount("AttachVNI") != 0 {
		t.Errorf("expected AttachVNI not called, got %d calls", mockROVS.CallCount("AttachVNI"))
	}

	got := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "flaky-vni", Namespace: "default"}, got)
	if got.Status.SyncStatus != "Pending" {
		t.Errorf("expected SyncStatus = 'Pending', got %q", got.Status.SyncStatus)
	}
}

func TestReconcileDeleteROVS_DetachesThenDeletes(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name: "vni-del", Namespace: "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/vni-protection"},
			DeletionTimestamp: &now,
		},
		Spec:   v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
		Status: v1alpha1.VNIStatus{VNIID: "vni-1", Attached: true},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockROVS := &rovs.MockROVSClient{}
	mockVPC := &vpc.MockClient{Calls: make(map[string]int), DeleteVNIFn: func(_ context.Context, _ string) error { return nil }}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-del", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mockROVS.CallCount("DetachVNI") != 1 {
		t.Errorf("expected DetachVNI once, got %d", mockROVS.CallCount("DetachVNI"))
	}
	if mockVPC.CallCount("DeleteVNI") != 1 {
		t.Errorf("expected DeleteVNI once, got %d", mockVPC.CallCount("DeleteVNI"))
	}
}

func TestReconcileROVS_NilClient_PendingStatus(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rovs-nil-vni",
			Namespace: "default",
		},
		Spec: v1alpha1.VNISpec{
			SubnetRef: "my-subnet",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       vpc.NewMockClient(),
		ROVS:      nil, // nil ROVS client
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeROVS,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "rovs-nil-vni", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected requeue when ROVS client is nil")
	}

	updated := &v1alpha1.VirtualNetworkInterface{}
	_ = fakeClient.Get(context.Background(), types.NamespacedName{Name: "rovs-nil-vni", Namespace: "default"}, updated)
	if updated.Status.SyncStatus != "Pending" {
		t.Errorf("expected SyncStatus = 'Pending', got %q", updated.Status.SyncStatus)
	}
}

// TestReconcileNormal_PassesSpecSpoofNATThrough verifies that the RYO path
// passes the spec's AllowIPSpoofing/EnableInfrastructureNat values to CreateVNI
// UNCHANGED. Normalizing the spoofing/NAT relationship is vpc.CreateVNI's job
// (the single authority), so the reconciler must not massage the values itself.
func TestReconcileNormal_PassesSpecSpoofNATThrough(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "spoof-nat-vni",
			Namespace: "default",
		},
		Spec: v1alpha1.VNISpec{
			SubnetID:                "subnet-xyz",
			SecurityGroupIDs:        []string{"sg-1"},
			ClusterID:               "cluster-abc",
			AllowIPSpoofing:         true,  // CRD default — passed through raw
			EnableInfrastructureNat: false, // CRD default
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	var capturedOpts vpc.CreateVNIOptions
	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		GetVNIByNameFn: func(_ context.Context, _ string) (*vpc.VNI, error) {
			return nil, nil // no pre-existing VNI — proceed to create
		},
		CreateVNIFn: func(_ context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
			capturedOpts = opts
			return &vpc.VNI{
				ID:         "vni-spoof-test",
				Name:       opts.Name,
				MACAddress: "fa:16:3e:ab:cd:ef",
				PrimaryIP:  vpc.ReservedIP{ID: "rip-789", Address: "10.240.0.20"},
			}, nil
		},
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "spoof-nat-vni", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if mockVPC.CallCount("CreateVNI") != 1 {
		t.Fatalf("expected CreateVNI called once, got %d", mockVPC.CallCount("CreateVNI"))
	}

	if capturedOpts.EnableInfrastructureNat == nil {
		t.Fatal("EnableInfrastructureNat must not be nil in CreateVNIOptions")
	}
	if *capturedOpts.EnableInfrastructureNat != false {
		t.Errorf("expected EnableInfrastructureNat=false, got %v", *capturedOpts.EnableInfrastructureNat)
	}

	if capturedOpts.AllowIPSpoofing == nil {
		t.Fatal("AllowIPSpoofing must not be nil in CreateVNIOptions")
	}
	if *capturedOpts.AllowIPSpoofing != true {
		t.Errorf("expected AllowIPSpoofing=true passed through raw (normalization is CreateVNI's job), got %v", *capturedOpts.AllowIPSpoofing)
	}
}

// TestReconcileROVS_IdempotentAttach_SkipsWhenAlreadyAttached verifies that when
// the platform already shows the VNI as attached (ListAttachments returns it), the
// reconciler adopts the attached state without calling AttachVNI again.
func TestReconcileROVS_IdempotentAttach_SkipsWhenAlreadyAttached(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vm-b-vni", Namespace: "default"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
		Status:     v1alpha1.VNIStatus{VNIID: "vni-already", MACAddress: "02:00:00:00:00:02", PrimaryIPv4: "10.0.0.6", Attached: false},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		// GetVNI not needed — MAC/IP already set
	}
	mockROVS := &rovs.MockROVSClient{
		ListAttachmentsFn: func(_ context.Context, _ string) ([]rovs.NetworkAttachment, error) {
			return []rovs.NetworkAttachment{{VNIID: "vni-already", WorkerID: "worker-7"}}, nil
		},
	}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-b-vni", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	if mockROVS.CallCount("AttachVNI") != 0 {
		t.Errorf("expected AttachVNI not called (already attached), got %d", mockROVS.CallCount("AttachVNI"))
	}

	got := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "vm-b-vni", Namespace: "default"}, got)
	if !got.Status.Attached {
		t.Error("expected Status.Attached = true after idempotent adoption")
	}
}

// TestReconcileDeleteROVS_DetachesWhenStatusNotPersisted verifies that if
// Status.Attached=false but the platform shows the VNI as attached, the reconciler
// detaches it anyway (guards against crashes between attach and status-persist).
func TestReconcileDeleteROVS_DetachesWhenStatusNotPersisted(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name: "vni-stale", Namespace: "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/vni-protection"},
			DeletionTimestamp: &now,
		},
		Spec:   v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
		Status: v1alpha1.VNIStatus{VNIID: "vni-stale-id", Attached: false},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockROVS := &rovs.MockROVSClient{
		ListAttachmentsFn: func(_ context.Context, _ string) ([]rovs.NetworkAttachment, error) {
			return []rovs.NetworkAttachment{{VNIID: "vni-stale-id", WorkerID: "worker-3"}}, nil
		},
	}
	mockVPC := &vpc.MockClient{Calls: make(map[string]int), DeleteVNIFn: func(_ context.Context, _ string) error { return nil }}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-stale", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mockROVS.CallCount("DetachVNI") != 1 {
		t.Errorf("expected DetachVNI once (platform shows attached), got %d", mockROVS.CallCount("DetachVNI"))
	}
	if mockVPC.CallCount("DeleteVNI") != 1 {
		t.Errorf("expected DeleteVNI once, got %d", mockVPC.CallCount("DeleteVNI"))
	}
}

// TestReconcileDeleteROVS_NoStatusID_FindsOrphanByName covers a VNI object that
// is deleted after the VPC VNI was created but before status.vniID was saved.
// The VPC VNI is still attached; delete must find it by name, detach it and
// delete it.
func TestReconcileDeleteROVS_NoStatusID_FindsOrphanByName(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name: "vni-noid", Namespace: "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/vni-protection"},
			DeletionTimestamp: &now,
		},
		Spec: v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockROVS := &rovs.MockROVSClient{
		ListAttachmentsFn: func(_ context.Context, _ string) ([]rovs.NetworkAttachment, error) {
			return []rovs.NetworkAttachment{{VNIID: "vni-orphan", WorkerID: "worker-1"}}, nil
		},
	}
	var deleted string
	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		GetVNIByNameFn: func(_ context.Context, _ string) (*vpc.VNI, error) {
			return &vpc.VNI{ID: "vni-orphan", SubnetID: "sub-1"}, nil
		},
		DeleteVNIFn: func(_ context.Context, id string) error { deleted = id; return nil },
	}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-noid", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mockROVS.CallCount("DetachVNI") != 1 {
		t.Errorf("expected DetachVNI once for the orphan, got %d", mockROVS.CallCount("DetachVNI"))
	}
	if deleted != "vni-orphan" {
		t.Errorf("expected DeleteVNI(vni-orphan), got %q", deleted)
	}
}

// TestReconcile_PassesRequestedIP verifies that the reconciler threads
// Spec.RequestedIP through to CreateVNIOptions so the VPC API can reserve a
// specific IP for the VNI's primary reserved IP.
func TestReconcile_PassesRequestedIP(t *testing.T) {
	scheme := newTestScheme()

	vniObj := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "static-ip-vni",
			Namespace: "default",
		},
		Spec: v1alpha1.VNISpec{
			SubnetID:    "subnet-xyz",
			RequestedIP: "10.240.64.5",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vniObj).
		WithStatusSubresource(vniObj).
		Build()

	var gotOpts vpc.CreateVNIOptions
	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		CreateVNIFn: func(_ context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
			gotOpts = opts
			return &vpc.VNI{
				ID:         "vni-1",
				MACAddress: "02:00:00:00:00:01",
				PrimaryIP:  vpc.ReservedIP{ID: "rip-1", Address: "10.240.64.5"},
			}, nil
		},
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "static-ip-vni", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if mockVPC.CallCount("CreateVNI") != 1 {
		t.Fatalf("expected CreateVNI called once, got %d", mockVPC.CallCount("CreateVNI"))
	}
	if gotOpts.RequestedIP != "10.240.64.5" {
		t.Fatalf("RequestedIP = %q, want 10.240.64.5", gotOpts.RequestedIP)
	}
}

// TestReconcileDeleteROVS_AlwaysDeletesVPCVNI_EvenWithAutoDelete verifies that
// the reconciler always calls DeleteVNI regardless of Spec.AutoDelete because
// VNIs are created with auto_delete=false and must be deleted explicitly.
func TestReconcileDeleteROVS_AlwaysDeletesVPCVNI_EvenWithAutoDelete(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name: "vni-autodel", Namespace: "default",
			Finalizers:        []string{"vpc.rovs.ibm.com/vni-protection"},
			DeletionTimestamp: &now,
		},
		Spec:   v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250, AutoDelete: true},
		Status: v1alpha1.VNIStatus{VNIID: "vni-autodel-id", Attached: false},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockROVS := &rovs.MockROVSClient{} // ListAttachments returns nil/empty => not attached
	mockVPC := &vpc.MockClient{Calls: make(map[string]int), DeleteVNIFn: func(_ context.Context, _ string) error { return nil }}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-autodel", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mockVPC.CallCount("DeleteVNI") != 1 {
		t.Errorf("expected DeleteVNI once even when AutoDelete=true, got %d", mockVPC.CallCount("DeleteVNI"))
	}
}

// syncGroupsMock is a VPC whose VNI vni-1 holds groups sg-a and sg-b, and that
// records the group changes in order.
func syncGroupsMock(calls *[]string) *vpc.MockClient {
	m := &vpc.MockClient{Calls: make(map[string]int)}
	m.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: id, MACAddress: "02:00:00:00:00:09", PrimaryIP: vpc.ReservedIP{Address: "10.0.0.9"}, SecurityGroupIDs: []string{"sg-a", "sg-b"}}, nil
	}
	m.AttachVNISecurityGroupFn = func(_ context.Context, vniID, sgID string) error {
		*calls = append(*calls, "attach "+sgID+" "+vniID)
		return nil
	}
	m.DetachVNISecurityGroupFn = func(_ context.Context, vniID, sgID string) error {
		*calls = append(*calls, "detach "+sgID+" "+vniID)
		return nil
	}
	m.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		return &vpc.SecurityGroup{ID: id, Name: "nrt-" + id}, nil
	}
	return m
}

func existingVNIWithGroups(groups ...string) *v1alpha1.VirtualNetworkInterface {
	return &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vm-vni", Namespace: "default", Finalizers: []string{"vpc.rovs.ibm.com/vni-protection"}},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250, SecurityGroupIDs: groups},
		Status:     v1alpha1.VNIStatus{VNIID: "vni-1", MACAddress: "02:00:00:00:00:09", PrimaryIPv4: "10.0.0.9", Attached: true},
	}
}

// A VNI gains and loses groups after it is created: the reconciler makes the
// VPC VNI's groups match the spec, adding before it removes so the VNI never
// has no group.
func TestReconcileROVS_SyncsSecurityGroupsToSpec(t *testing.T) {
	scheme := newTestScheme()
	vniCR := existingVNIWithGroups("sg-a", "sg-c")
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	var calls []string
	mockROVS := &rovs.MockROVSClient{}
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: syncGroupsMock(&calls), ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if fmt.Sprint(calls) != "[attach sg-c vni-1 detach sg-b vni-1]" {
		t.Errorf("group changes = %v, want attach sg-c then detach sg-b", calls)
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "vm-vni", Namespace: "default"}, got)
	if got.Status.SyncStatus != "Synced" {
		t.Errorf("SyncStatus = %q, want Synced", got.Status.SyncStatus)
	}
}

func TestReconcileNormal_SyncsSecurityGroupsToSpec(t *testing.T) {
	scheme := newTestScheme()
	vniCR := existingVNIWithGroups("sg-a", "sg-c")
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	var calls []string
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: syncGroupsMock(&calls), ClusterID: "c-1", Mode: rovs.ModeUnmanaged}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if fmt.Sprint(calls) != "[attach sg-c vni-1 detach sg-b vni-1]" {
		t.Errorf("group changes = %v, want attach sg-c then detach sg-b", calls)
	}
}

// An empty spec means "the VPC default group", which the VPC chose at create
// time; the reconciler leaves the VNI's groups alone and does not read them.
func TestReconcileROVS_EmptyGroupsLeavesVNIAlone(t *testing.T) {
	scheme := newTestScheme()
	vniCR := existingVNIWithGroups()
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	var calls []string
	m := syncGroupsMock(&calls)
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: m, ROVS: &rovs.MockROVSClient{}, ClusterID: "c-1", Mode: rovs.ModeROVS}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(calls) != 0 || m.CallCount("GetVNI") != 0 {
		t.Errorf("group changes = %v, GetVNI calls = %d; want none", calls, m.CallCount("GetVNI"))
	}
}

// A failed group change is retried and reported, not reported as Synced.
func TestReconcileROVS_GroupChangeFailureRequeues(t *testing.T) {
	scheme := newTestScheme()
	vniCR := existingVNIWithGroups("sg-a", "sg-c")
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	var calls []string
	m := syncGroupsMock(&calls)
	m.AttachVNISecurityGroupFn = func(context.Context, string, string) error { return fmt.Errorf("quota") }
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: m, ROVS: &rovs.MockROVSClient{}, ClusterID: "c-1", Mode: rovs.ModeROVS}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-vni", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.RequeueAfter == 0 {
		t.Error("expected a requeue after a failed group change")
	}
	if m.CallCount("DetachVNISecurityGroup") != 0 {
		t.Error("must not remove a group when adding one failed")
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "vm-vni", Namespace: "default"}, got)
	if got.Status.SyncStatus == "Synced" {
		t.Error("SyncStatus must not be Synced after a failed group change")
	}
}

// The firewall's own group stays on the VNI even when the spec leaves it out:
// an edit to a VNI must not take a VM out from under the firewall.
func TestReconcileROVS_KeepsFirewallGroup(t *testing.T) {
	scheme := newTestScheme()
	vniCR := existingVNIWithGroups("sg-a")
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	var calls []string
	m := syncGroupsMock(&calls)
	m.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		if id == "sg-b" {
			return &vpc.SecurityGroup{ID: id, Name: firewall.PerimeterGroupName("c-1", "vlan250")}, nil
		}
		return &vpc.SecurityGroup{ID: id, Name: "other"}, nil
	}
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: m, ROVS: &rovs.MockROVSClient{}, ClusterID: "c-1", Mode: rovs.ModeROVS}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(calls) != 0 {
		t.Errorf("group changes = %v; the firewall group must stay", calls)
	}
}

// A VPC VNI that is already gone cannot be detached, and nothing is left to
// clean up: the finalizer must come off instead of retrying forever (seen live,
// T9b, 2026-10-26).
func TestReconcileDeleteROVS_VNIAlreadyGoneRemovesFinalizer(t *testing.T) {
	scheme := newTestScheme()
	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vni-gone", Namespace: "default", Finalizers: []string{"vpc.rovs.ibm.com/vni-protection"}, DeletionTimestamp: &now},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
		Status:     v1alpha1.VNIStatus{VNIID: "vni-1", Attached: true},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	mockROVS := &rovs.MockROVSClient{DetachVNIFn: func(context.Context, rovs.DetachOptions) error {
		return fmt.Errorf("graphql error: Invalid request: VNI vni-1 is not attached to any worker in cluster c-1")
	}}
	mockVPC := &vpc.MockClient{Calls: make(map[string]int),
		GetVNIFn:    func(context.Context, string) (*vpc.VNI, error) { return nil, fmt.Errorf("virtual_network_interface not found") },
		DeleteVNIFn: func(context.Context, string) error { return fmt.Errorf("not_found") },
	}
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-gone", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "vni-gone", Namespace: "default"}, got); err == nil && len(got.Finalizers) > 0 {
		t.Errorf("finalizer still set: %v", got.Finalizers)
	}
}

// A failed detach of a VNI that still exists keeps the finalizer: the VNI must
// not be leaked attached to a worker.
func TestReconcileDeleteROVS_DetachFailureOnLiveVNIKeepsFinalizer(t *testing.T) {
	scheme := newTestScheme()
	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vni-live", Namespace: "default", Finalizers: []string{"vpc.rovs.ibm.com/vni-protection"}, DeletionTimestamp: &now},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
		Status:     v1alpha1.VNIStatus{VNIID: "vni-1", Attached: true},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	mockROVS := &rovs.MockROVSClient{DetachVNIFn: func(context.Context, rovs.DetachOptions) error { return fmt.Errorf("timeout") }}
	mockVPC := &vpc.MockClient{Calls: make(map[string]int),
		GetVNIFn: func(_ context.Context, id string) (*vpc.VNI, error) { return &vpc.VNI{ID: id}, nil },
	}
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-live", Namespace: "default"}})
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("want a requeue, got %v, %v", res, err)
	}
	if mockVPC.CallCount("DeleteVNI") != 0 {
		t.Error("an attached VNI must not be deleted")
	}
}

// Groups are synced when the spec changed since the last sync, not on every
// pass: each pass reads the VPC, and an unchanged VNI must cost no VPC calls.
func TestReconcileROVS_UnchangedSpecSkipsGroupSync(t *testing.T) {
	scheme := newTestScheme()
	vniCR := existingVNIWithGroups("sg-a", "sg-c")
	vniCR.Generation = 3
	vniCR.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Synced", ObservedGeneration: 3, LastTransitionTime: metav1.Now()}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	var calls []string
	m := syncGroupsMock(&calls)
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: m, ROVS: &rovs.MockROVSClient{}, ClusterID: "c-1", Mode: rovs.ModeROVS}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if m.CallCount("GetVNI") != 0 || len(calls) != 0 {
		t.Errorf("GetVNI calls %d, changes %v; want none", m.CallCount("GetVNI"), calls)
	}
}

// A synced VNI whose state has not changed gets no status write. A write with
// only a new time would start the next pass, and each ROVS pass queries the
// containers API: about one query a second per VNI (seen live, 2026-10-26).
func TestReconcileROVS_UnchangedSyncedVNIWritesNoStatus(t *testing.T) {
	scheme := newTestScheme()
	vniCR := existingVNIWithGroups("sg-a")
	vniCR.Generation = 1
	vniCR.Status.SyncStatus = "Synced"
	vniCR.Status.Message = "VNI vni-1 attached to cluster c-1 (VLAN 250)"
	vniCR.Status.Conditions = []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Synced", Message: "VPC VNI vni-1 is ready", ObservedGeneration: 1, LastTransitionTime: metav1.Now()}}
	writes := 0
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).
		WithInterceptorFuncs(interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			writes++
			return c.SubResource(sub).Update(ctx, obj, opts...)
		}}).Build()
	var calls []string
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: syncGroupsMock(&calls), ROVS: &rovs.MockROVSClient{}, ClusterID: "c-1", Mode: rovs.ModeROVS}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if writes != 0 {
		t.Errorf("status writes = %d, want 0 for an unchanged synced VNI", writes)
	}
}

// When the platform cannot say whether the VNI is attached, delete must not
// guess "not attached": it keeps the finalizer and asks again later.
func TestReconcileDeleteROVS_ListErrorKeepsFinalizerAndSkipsDelete(t *testing.T) {
	scheme := newTestScheme()
	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vni-list", Namespace: "default", Finalizers: []string{"vpc.rovs.ibm.com/vni-protection"}, DeletionTimestamp: &now},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
		Status:     v1alpha1.VNIStatus{VNIID: "vni-1", Attached: false},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	mockROVS := &rovs.MockROVSClient{ListAttachmentsFn: func(context.Context, string) ([]rovs.NetworkAttachment, error) {
		return nil, fmt.Errorf("containers API unavailable")
	}}
	mockVPC := &vpc.MockClient{Calls: make(map[string]int)}
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-list", Namespace: "default"}})
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("want a requeue, got %v, %v", res, err)
	}
	if mockVPC.CallCount("DeleteVNI") != 0 {
		t.Error("a VNI whose attachment state is unknown must not be deleted")
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "vni-list", Namespace: "default"}, got); err != nil || len(got.Finalizers) == 0 {
		t.Errorf("finalizer must stay; got %v, %v", got.Finalizers, err)
	}
}

// The platform answering "that attachment does not exist" means the VNI is
// detached. Even with the VPC VNI still present, the finalizer must not wait
// for a detach that can never succeed.
func TestReconcileDeleteROVS_AttachmentNotFoundOnLiveVNIDeletesAndRemovesFinalizer(t *testing.T) {
	scheme := newTestScheme()
	now := metav1.Now()
	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "vni-stale-att", Namespace: "default", Finalizers: []string{"vpc.rovs.ibm.com/vni-protection"}, DeletionTimestamp: &now},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1", VLANID: 250},
		Status:     v1alpha1.VNIStatus{VNIID: "vni-1", Attached: true},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vniCR).WithStatusSubresource(vniCR).Build()
	mockROVS := &rovs.MockROVSClient{DetachVNIFn: func(context.Context, rovs.DetachOptions) error {
		return fmt.Errorf("graphql error: network attachment for VNI vni-1 not found")
	}}
	mockVPC := &vpc.MockClient{Calls: make(map[string]int),
		GetVNIFn:    func(_ context.Context, id string) (*vpc.VNI, error) { return &vpc.VNI{ID: id}, nil },
		DeleteVNIFn: func(context.Context, string) error { return nil },
	}
	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ROVS: mockROVS, ClusterID: "c-1", Mode: rovs.ModeROVS}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vni-stale-att", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mockVPC.CallCount("DeleteVNI") != 1 {
		t.Errorf("expected DeleteVNI once, got %d", mockVPC.CallCount("DeleteVNI"))
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "vni-stale-att", Namespace: "default"}, got); err == nil && len(got.Finalizers) > 0 {
		t.Errorf("finalizer still set: %v", got.Finalizers)
	}
}
