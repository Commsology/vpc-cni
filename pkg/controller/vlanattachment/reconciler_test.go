package vlanattachment

import (
	"context"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return s
}

func TestReconcileNormal_CreateVLANAttachment(t *testing.T) {
	scheme := newTestScheme()

	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-vla",
			Namespace: "default",
		},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     100,
			SubnetRef:  "my-subnet",
			SubnetID:   "subnet-123",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		if opts.BMServerID != "bm-server-1" {
			t.Errorf("expected BMServerID 'bm-server-1', got %q", opts.BMServerID)
		}
		if opts.VLANID != 100 {
			t.Errorf("expected VLANID 100, got %d", opts.VLANID)
		}
		return &vpc.VLANAttachment{
			ID:         "att-vpc-id-1",
			Name:       opts.Name,
			VLANID:     opts.VLANID,
			BMServerID: opts.BMServerID,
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
			Name:      "test-vla",
			Namespace: "default",
		},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter != 0 {
		t.Errorf("expected no requeue, got %v", result.RequeueAfter)
	}

	if mockVPC.CallCount("CreateVLANAttachment") != 1 {
		t.Errorf("expected CreateVLANAttachment to be called once, got %d", mockVPC.CallCount("CreateVLANAttachment"))
	}

	updated := &v1alpha1.VLANAttachment{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "test-vla", Namespace: "default"}, updated); err != nil {
		t.Fatalf("Failed to get updated VLANAttachment: %v", err)
	}

	if updated.Status.AttachmentID != "att-vpc-id-1" {
		t.Errorf("expected AttachmentID = 'att-vpc-id-1', got %q", updated.Status.AttachmentID)
	}
	if updated.Status.SyncStatus != "Synced" {
		t.Errorf("expected SyncStatus = 'Synced', got %q", updated.Status.SyncStatus)
	}
	if updated.Status.AttachmentStatus != "attached" {
		t.Errorf("expected AttachmentStatus = 'attached', got %q", updated.Status.AttachmentStatus)
	}
}

func TestReconcileNormal_ExistingAttachment(t *testing.T) {
	scheme := newTestScheme()

	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "existing-vla",
			Namespace:  "default",
			Finalizers: []string{"vpc.rovs.ibm.com/vlan-protection"},
		},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     100,
			SubnetRef:  "my-subnet",
		},
		Status: v1alpha1.VLANAttachmentStatus{
			AttachmentID: "att-existing-id",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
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
		NamespacedName: types.NamespacedName{Name: "existing-vla", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateVLANAttachment") != 0 {
		t.Errorf("CreateVLANAttachment should not be called for existing attachment")
	}
}

func TestReconcileNormal_VPCError(t *testing.T) {
	scheme := newTestScheme()

	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "failing-vla",
			Namespace: "default",
		},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     100,
			SubnetRef:  "my-subnet",
			// SubnetID must be set for the reconcile to reach the VPC call at
			// all: an unresolvable subnetRef now short-circuits to Pending
			// before any VPC API request is made.
			SubnetID: "02d7-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		return nil, fmt.Errorf("VPC API error: BM server not found")
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "failing-vla", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() should not return error for VPC failures, got %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected requeue after VPC error")
	}

	updated := &v1alpha1.VLANAttachment{}
	_ = fakeClient.Get(context.Background(), types.NamespacedName{Name: "failing-vla", Namespace: "default"}, updated)
	if updated.Status.SyncStatus != "Failed" {
		t.Errorf("expected SyncStatus = 'Failed', got %q", updated.Status.SyncStatus)
	}
}

func TestReconcileDelete(t *testing.T) {
	scheme := newTestScheme()

	now := metav1.Now()
	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "deleting-vla",
			Namespace:         "default",
			DeletionTimestamp: &now,
			Finalizers:        []string{"vpc.rovs.ibm.com/vlan-protection"},
		},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     100,
			SubnetRef:  "my-subnet",
		},
		Status: v1alpha1.VLANAttachmentStatus{
			AttachmentID: "att-to-delete",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.DeleteVLANAttachmentFn = func(ctx context.Context, bmServerID, attachmentID string) error {
		if bmServerID != "bm-server-1" {
			t.Errorf("expected bmServerID 'bm-server-1', got %q", bmServerID)
		}
		if attachmentID != "att-to-delete" {
			t.Errorf("expected attachmentID 'att-to-delete', got %q", attachmentID)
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
		NamespacedName: types.NamespacedName{Name: "deleting-vla", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("DeleteVLANAttachment") != 1 {
		t.Errorf("expected DeleteVLANAttachment to be called once, got %d", mockVPC.CallCount("DeleteVLANAttachment"))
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

func TestReconcile_ModeROVS_NoOp(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: "vla-1", Namespace: "default"},
		Spec:       v1alpha1.VLANAttachmentSpec{BMServerID: "bms-1", VLANID: 250, SubnetRef: "sub-1"},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vla).WithStatusSubresource(vla).Build()
	mockVPC := &vpc.MockClient{}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vla-1", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if n := mockVPC.CallCount("CreateVLANAttachment"); n != 0 {
		t.Errorf("expected no VPC calls in ROVS mode, got CreateVLANAttachment=%d", n)
	}
	got := &v1alpha1.VLANAttachment{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "vla-1", Namespace: "default"}, got)
	if got.Status.SyncStatus != "Synced" {
		t.Errorf("want Synced no-op status, got %q", got.Status.SyncStatus)
	}
}

func TestReconcile_ModeUnmanaged_UsesVPCClient(t *testing.T) {
	scheme := newTestScheme()

	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "unmanaged-vla",
			Namespace: "default",
		},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     200,
			SubnetRef:  "my-subnet",
			SubnetID:   "subnet-456",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
		Build()

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentFn = func(ctx context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		return &vpc.VLANAttachment{
			ID:         "att-unmanaged-1",
			Name:       opts.Name,
			VLANID:     opts.VLANID,
			BMServerID: opts.BMServerID,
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
		NamespacedName: types.NamespacedName{Name: "unmanaged-vla", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateVLANAttachment") != 1 {
		t.Errorf("expected VPC CreateVLANAttachment to be called once, got %d", mockVPC.CallCount("CreateVLANAttachment"))
	}
}

func TestReconcileROVS_RemovesStaleFinalizerOnDelete(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.Now()
	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "rovs-deleting-vla",
			Namespace:         "default",
			DeletionTimestamp: &now,
			Finalizers:        []string{"vpc.rovs.ibm.com/vlan-protection"},
		},
		Spec: v1alpha1.VLANAttachmentSpec{BMServerID: "bms-1", VLANID: 250, SubnetRef: "sub-1"},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vla).WithStatusSubresource(vla).Build()
	mockVPC := &vpc.MockClient{}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ClusterID: "c-1", Mode: rovs.ModeROVS}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "rovs-deleting-vla", Namespace: "default"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// No VPC API calls should be made in ROVS mode.
	if n := mockVPC.CallCount("DeleteVLANAttachment"); n != 0 {
		t.Errorf("expected no VPC calls in ROVS mode, got DeleteVLANAttachment=%d", n)
	}

	// Finalizer must be gone — either the object is NotFound (GC'd) or its Finalizers slice is empty.
	got := &v1alpha1.VLANAttachment{}
	getErr := cl.Get(context.Background(), types.NamespacedName{Name: "rovs-deleting-vla", Namespace: "default"}, got)
	if getErr == nil {
		for _, f := range got.Finalizers {
			if f == "vpc.rovs.ibm.com/vlan-protection" {
				t.Errorf("stale finalizer 'vpc.rovs.ibm.com/vlan-protection' still present after ROVS delete reconcile")
			}
		}
	}
	// NotFound is also acceptable — the fake client GC'd the object once finalizers were cleared.
}

func TestReconcile_ModeROVS_DoesNotCallVPCClient(t *testing.T) {
	scheme := newTestScheme()

	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rovs-only-vla",
			Namespace: "default",
		},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     200,
			SubnetRef:  "my-subnet",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
		Build()

	mockVPC := vpc.NewMockClient()

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ROVS:      rovs.NewStubClient("cluster-abc"),
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeROVS,
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "rovs-only-vla", Namespace: "default"},
	})

	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if mockVPC.CallCount("CreateVLANAttachment") != 0 {
		t.Errorf("expected VPC CreateVLANAttachment NOT to be called in ROVS mode, got %d calls", mockVPC.CallCount("CreateVLANAttachment"))
	}
}


// TestReconcileNormal_UnresolvableSubnetRef verifies a subnetRef naming a CR
// that does not exist reports Pending with a message naming the ref, and
// requeues — instead of the old behaviour, which passed the CR *name* to the
// VPC API as if it were a subnet id.
func TestReconcileNormal_UnresolvableSubnetRef(t *testing.T) {
	scheme := newTestScheme()

	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: "dangling-vla", Namespace: "default"},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     100,
			SubnetRef:  "no-such-subnet",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vla).
		WithStatusSubresource(vla).
		Build()

	mockVPC := vpc.NewMockClient()
	vpcCalled := false
	mockVPC.CreateVLANAttachmentFn = func(_ context.Context, _ vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		vpcCalled = true
		return nil, fmt.Errorf("should not be reached")
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "dangling-vla", Namespace: "default"},
	})
	if err != nil {
		t.Fatalf("Reconcile() should not error on an unresolved ref, got %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Error("expected a requeue so the ref can resolve later")
	}
	if vpcCalled {
		t.Error("VPC API must not be called with an unresolved subnetRef")
	}

	var got v1alpha1.VLANAttachment
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "dangling-vla", Namespace: "default"}, &got); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status.SyncStatus != "Pending" {
		t.Errorf("expected SyncStatus 'Pending', got %q", got.Status.SyncStatus)
	}
	if !strings.Contains(got.Status.Message, "no-such-subnet") {
		t.Errorf("expected the message to name the unresolved ref, got %q", got.Status.Message)
	}
}

// TestReconcileNormal_SubnetRefResolvesToStatusID verifies a subnetRef naming a
// real VPCSubnet reaches the VPC API with the id from that CR's status, not the
// CR name.
func TestReconcileNormal_SubnetRefResolvesToStatusID(t *testing.T) {
	scheme := newTestScheme()

	subnet := &v1alpha1.VPCSubnet{
		ObjectMeta: metav1.ObjectMeta{Name: "real-subnet", Namespace: "default"},
		Status:     v1alpha1.VPCSubnetStatus{SubnetID: "02d7-resolved-id"},
	}
	vla := &v1alpha1.VLANAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: "ref-vla", Namespace: "default"},
		Spec: v1alpha1.VLANAttachmentSpec{
			BMServerID: "bm-server-1",
			VLANID:     100,
			SubnetRef:  "real-subnet",
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(subnet, vla).
		WithStatusSubresource(vla).
		Build()

	mockVPC := vpc.NewMockClient()
	var gotSubnetID string
	mockVPC.CreateVLANAttachmentFn = func(_ context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
		gotSubnetID = opts.SubnetID
		return &vpc.VLANAttachment{ID: "att-1"}, nil
	}

	r := &Reconciler{
		Client:    fakeClient,
		Scheme:    scheme,
		VPC:       mockVPC,
		ClusterID: "cluster-abc",
		Mode:      rovs.ModeUnmanaged,
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "ref-vla", Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	if gotSubnetID != "02d7-resolved-id" {
		t.Errorf("expected the resolved VPC subnet id, got %q", gotSubnetID)
	}
}

// TestReconcileNormal_HonoursAllowToFloat verifies spec.allowToFloat reaches the
// VPC API. It was never read: pkg/vpc/vlan_attachment.go hardcoded
// allowToFloat=true, so setting it false was silently discarded.
func TestReconcileNormal_HonoursAllowToFloat(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{{"pinned", false}, {"floating", true}} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := newTestScheme()
			vla := &v1alpha1.VLANAttachment{
				ObjectMeta: metav1.ObjectMeta{Name: "float-vla", Namespace: "default"},
				Spec: v1alpha1.VLANAttachmentSpec{
					BMServerID:   "bm-server-1",
					VLANID:       100,
					SubnetID:     "02d7-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
					AllowToFloat: tc.want,
				},
			}
			fakeClient := fake.NewClientBuilder().
				WithScheme(scheme).WithObjects(vla).WithStatusSubresource(vla).Build()

			mockVPC := vpc.NewMockClient()
			var got *bool
			mockVPC.CreateVLANAttachmentFn = func(_ context.Context, opts vpc.CreateVLANAttachmentOptions) (*vpc.VLANAttachment, error) {
				got = opts.AllowToFloat
				return &vpc.VLANAttachment{ID: "att-1"}, nil
			}

			r := &Reconciler{
				Client: fakeClient, Scheme: scheme, VPC: mockVPC,
				ClusterID: "cluster-abc", Mode: rovs.ModeUnmanaged,
			}
			if _, err := r.Reconcile(context.Background(), ctrl.Request{
				NamespacedName: types.NamespacedName{Name: "float-vla", Namespace: "default"},
			}); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}

			if got == nil {
				t.Fatal("expected AllowToFloat to be passed explicitly, got nil")
			}
			if *got != tc.want {
				t.Errorf("expected AllowToFloat=%v, got %v", tc.want, *got)
			}
		})
	}
}
