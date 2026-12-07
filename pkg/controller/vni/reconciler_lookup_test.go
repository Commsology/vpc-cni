package vni

import (
	"context"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestReconcileNormal_LookupErrorRequeuesWithoutCreate(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "flaky-vni", Namespace: "default"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1"},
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

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ClusterID: "c-1", Mode: rovs.ModeUnmanaged}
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

	got := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "flaky-vni", Namespace: "default"}, got)
	if got.Status.SyncStatus != "Pending" {
		t.Errorf("expected SyncStatus = 'Pending', got %q", got.Status.SyncStatus)
	}
}

func TestReconcileNormal_VPCNameIncludesClusterAndNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web-vni", Namespace: "tenant-a"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1"},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	var lookedUp, created string
	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		GetVNIByNameFn: func(_ context.Context, name string) (*vpc.VNI, error) {
			lookedUp = name
			return nil, nil
		},
		CreateVNIFn: func(_ context.Context, opts vpc.CreateVNIOptions) (*vpc.VNI, error) {
			created = opts.Name
			return &vpc.VNI{ID: "vni-1", MACAddress: "02:00:00:00:00:01", PrimaryIP: vpc.ReservedIP{Address: "10.0.0.5"}}, nil
		},
	}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ClusterID: "c-1", Mode: rovs.ModeUnmanaged}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web-vni", Namespace: "tenant-a"}}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	want := network.VPCName("c-1", "vni", "tenant-a", "web-vni")
	if lookedUp != want || created != want {
		t.Errorf("expected lookup and create under %q, got lookup %q create %q", want, lookedUp, created)
	}
}

func TestReconcileNormal_VNIInOtherSubnetIsNotAdopted(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vniCR := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web-vni", Namespace: "default"},
		Spec:       v1alpha1.VNISpec{SubnetID: "sub-1"},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vniCR).WithStatusSubresource(vniCR).Build()

	mockVPC := &vpc.MockClient{
		Calls: make(map[string]int),
		GetVNIByNameFn: func(_ context.Context, _ string) (*vpc.VNI, error) {
			return &vpc.VNI{ID: "vni-foreign", SubnetID: "sub-elsewhere", MACAddress: "02:00:00:00:00:09", PrimaryIP: vpc.ReservedIP{Address: "10.9.9.9"}}, nil
		},
	}

	r := &Reconciler{Client: cl, Scheme: scheme, VPC: mockVPC, ClusterID: "c-1", Mode: rovs.ModeUnmanaged}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web-vni", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	got := &v1alpha1.VirtualNetworkInterface{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "web-vni", Namespace: "default"}, got)
	if got.Status.VNIID != "" {
		t.Errorf("a VNI in another subnet must not be adopted, got %q", got.Status.VNIID)
	}
	if n := mockVPC.CallCount("CreateVNI"); n != 0 {
		t.Errorf("CreateVNI must not be called on a name conflict, got %d calls", n)
	}
	if !strings.Contains(got.Status.Message, "name conflict") {
		t.Errorf("expected a name conflict message, got %q", got.Status.Message)
	}
}
