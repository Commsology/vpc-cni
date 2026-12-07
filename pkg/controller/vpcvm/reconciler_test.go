package vpcvm

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// ctx is a package-level convenience context for table-driven helpers.
var ctx = context.Background()

// --- test helpers ---

func newTestReconciler(t *testing.T) *Reconciler {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.VPCVirtualMachine{}, &v1alpha1.VirtualNetworkInterface{}).
		Build()
	return &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeROVS,
	}
}

func newTestVVM(name, namespace string) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			UID:       types.UID(name + "-uid"),
		},
	}
}

func mustCreate(t *testing.T, cl client.Client, obj client.Object) {
	t.Helper()
	if err := cl.Create(context.Background(), obj); err != nil {
		t.Fatalf("create %T %s/%s: %v", obj, obj.GetNamespace(), obj.GetName(), err)
	}
}

func mustGet(t *testing.T, cl client.Client, name, namespace string, obj client.Object) {
	t.Helper()
	if err := cl.Get(context.Background(), types.NamespacedName{Name: name, Namespace: namespace}, obj); err != nil {
		t.Fatalf("get %T %s/%s: %v", obj, namespace, name, err)
	}
}

func reqFor(vvm *v1alpha1.VPCVirtualMachine) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Name: vvm.Name, Namespace: vvm.Namespace}}
}

// condMsg returns the message of the first "Ready" condition on the VVM.
func condMsg(vvm *v1alpha1.VPCVirtualMachine) string {
	for _, c := range vvm.Status.Conditions {
		if c.Type == "Ready" {
			return c.Message
		}
	}
	return ""
}

// --- existing tests (migrated to NetworkResolver) ---

func TestReconcile_CreatesChildVNIs(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm).WithStatusSubresource(vvm).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	vni := &v1alpha1.VirtualNetworkInterface{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01-blue", Namespace: "team-a"}, vni); err != nil {
		t.Fatalf("expected child VNI web01-blue: %v", err)
	}
	if vni.Spec.SubnetID != "subnet-1" || vni.Spec.VLANID != 250 {
		t.Errorf("child VNI spec wrong: %+v", vni.Spec)
	}
	// SubnetRef is a required field (MinLength=1) enforced by the live API server;
	// the controller must set it (the fake client used in tests does not validate).
	if vni.Spec.SubnetRef == "" {
		t.Errorf("child VNI must set SubnetRef (required by CRD), got empty: %+v", vni.Spec)
	}
	if len(vni.OwnerReferences) != 1 || vni.OwnerReferences[0].Kind != "VPCVirtualMachine" {
		t.Errorf("child VNI must be owned by the vvm, got %+v", vni.OwnerReferences)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got)
	if got.Status.Phase != "Provisioning" {
		t.Errorf("phase = %q, want Provisioning (VNIs not yet Synced)", got.Status.Phase)
	}
}

// A Layer2 guest configured statically needs resolvers just as much as a
// LocalNet one — nothing hands it DNS otherwise, so name resolution fails while
// IP traffic works. This is the shape used when an L2 segment reaches the
// internet through a VPCNetworkGateway.
func TestReconcile_Layer2Static_InjectsNameservers(t *testing.T) {
	tmpl := []byte(`{"template":{"spec":{"domain":{"devices":{"interfaces":[]}},"networks":[],` +
		`"volumes":[{"name":"cloudinitdisk","cloudInitNoCloud":{"userData":"#cloud-config\n"}}]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks: []v1alpha1.VPCVMNetwork{{
				Name: "blue", CUDNRef: "l2net",
				IPConfig: &v1alpha1.VPCVMIPConfig{
					Mode: "static", Address: "10.10.0.5", PrefixLength: 24, Gateway: "10.10.0.1",
				},
			}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web01-blue", Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine",
				Name: "web01", UID: "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus: "Synced", MACAddress: "02:00:01:aa:bb:cc",
			PrimaryIPv4: "10.10.0.5", Attached: true,
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "l2net")).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		DNSServers: []string{"161.26.0.7", "161.26.0.8"},
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "Layer2", VPCID: "vpc-1"}, nil
		},
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"},
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	vmObj := &unstructured.Unstructured{}
	vmObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, vmObj); err != nil {
		t.Fatalf("expected KubeVirt VM: %v", err)
	}
	networkData := extractNetworkData(t, vmObj.Object)
	if !strings.Contains(networkData, "161.26.0.7") {
		t.Errorf("Layer2 networkData missing nameservers, got:\n%s", networkData)
	}
}

func TestReconcile_GeneratesVMWhenSynced(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	// Pre-create the child VNI with SyncStatus=Synced, MAC, IP, Attached=true
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web01-blue",
			Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1",
				Kind:       "VPCVirtualMachine",
				Name:       "web01",
				UID:        "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus:  "Synced",
			MACAddress:  "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10",
			Attached:    true,
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "vlan250")).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Assert VirtualMachine web01 exists via unstructured Get (kubevirt GVK not in scheme)
	vmObj := &unstructured.Unstructured{}
	vmObj.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine",
	})
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, vmObj); err != nil {
		t.Fatalf("expected KubeVirt VM web01: %v", err)
	}

	// Assert MAC was injected into the VM spec
	ifaces, _, _ := unstructured.NestedSlice(vmObj.Object, "spec", "template", "spec", "domain", "devices", "interfaces")
	if len(ifaces) == 0 {
		t.Fatalf("expected at least one interface in generated VM, got none")
	}
	gotMAC, _ := ifaces[0].(map[string]interface{})["macAddress"].(string)
	if gotMAC != "02:00:01:aa:bb:cc" {
		t.Errorf("expected injected MAC 02:00:01:aa:bb:cc, got %q", gotMAC)
	}

	// Assert vvm status is Ready with VirtualMachineName set
	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm: %v", err)
	}
	if got.Status.Phase != "Ready" {
		t.Errorf("phase = %q, want Ready", got.Status.Phase)
	}
	if got.Status.VirtualMachineName != "web01" {
		t.Errorf("virtualMachineName = %q, want web01", got.Status.VirtualMachineName)
	}
}

func TestReconcile_RYO_BindsVLANAttachment(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	// Pre-create child VNI web01-blue with SyncStatus=Synced, VNIID set, Attached=true
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web01-blue",
			Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1",
				Kind:       "VPCVirtualMachine",
				Name:       "web01",
				UID:        "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus:  "Synced",
			VNIID:       "vpc-vni-1",
			MACAddress:  "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10",
			Attached:    true,
		},
	}

	var capturedOpts vpc.CreateVLANAttachmentForExistingVNIOptions
	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, opts vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		capturedOpts = opts
		return &vpc.VMAttachmentResult{AttachmentID: "att-1", BMServerID: "bm-1"}, nil
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "vlan250")).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeUnmanaged,
		VPC:       mockVPC,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
		BMServerPicker: func(_ context.Context) (string, error) {
			return "bm-1", nil
		},
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	if mockVPC.CallCount("CreateVLANAttachmentForExistingVNI") != 1 {
		t.Errorf("CreateVLANAttachmentForExistingVNI called %d times, want 1", mockVPC.CallCount("CreateVLANAttachmentForExistingVNI"))
	}
	if capturedOpts.VNIID != "vpc-vni-1" {
		t.Errorf("VNIID = %q, want vpc-vni-1", capturedOpts.VNIID)
	}
	if capturedOpts.VLANID != 250 {
		t.Errorf("VLANID = %d, want 250", capturedOpts.VLANID)
	}
}

func TestReconcileDelete_CascadesAndRemovesFinalizer(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.NewTime(time.Now())
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "web01",
			Namespace:         "team-a",
			DeletionTimestamp: &now,
			Finalizers:        []string{vvmFinalizer},
		},
		Status: v1alpha1.VPCVirtualMachineStatus{
			VirtualMachineName: "web01",
		},
	}

	// Pre-create the kubevirt VM as an unstructured object
	vmObj := &unstructured.Unstructured{}
	vmObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
	vmObj.SetName("web01")
	vmObj.SetNamespace("team-a")

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vmObj).
		WithStatusSubresource(vvm).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Assert the KubeVirt VM was deleted
	checkVM := &unstructured.Unstructured{}
	checkVM.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
	err = cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, checkVM)
	if err == nil {
		t.Error("expected KubeVirt VM to be deleted, but it still exists")
	}

	// Assert the finalizer is removed (vvm gone or finalizer absent)
	gotVVM := &v1alpha1.VPCVirtualMachine{}
	err = cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, gotVVM)
	if err == nil {
		for _, f := range gotVVM.Finalizers {
			if f == vvmFinalizer {
				t.Error("vvmFinalizer still present after reconcileDelete")
			}
		}
	}
	// If vvm is NotFound, the finalizer was removed and GC cleaned it up — that's fine.
	_ = client.IgnoreNotFound(err)
}

func TestReconcile_Idempotent_NoDuplicateVNI(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm).WithStatusSubresource(vvm).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}}

	// First reconcile
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	// Second reconcile — must not create a duplicate VNI
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}

	vniList := &v1alpha1.VirtualNetworkInterfaceList{}
	if err := cl.List(context.Background(), vniList, client.InNamespace("team-a")); err != nil {
		t.Fatalf("list VNIs: %v", err)
	}
	if len(vniList.Items) != 1 {
		t.Errorf("expected exactly 1 child VNI after two reconciles, got %d", len(vniList.Items))
	}
}

func TestReconcile_CUDNResolveError_SetsFailed(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm).WithStatusSubresource(vvm).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{}, fmt.Errorf("CUDN vlan250 not found")
		},
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile returned unexpected error: %v", err)
	}
	if result.RequeueAfter != 30*time.Second {
		t.Errorf("expected RequeueAfter 30s, got %v", result.RequeueAfter)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm: %v", err)
	}
	if got.Status.Phase != "Failed" {
		t.Errorf("status.phase = %q, want Failed", got.Status.Phase)
	}
}

func TestReconcile_CreatesFloatingIPWhenRequested(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks: []v1alpha1.VPCVMNetwork{
				{Name: "blue", CUDNRef: "vlan250", FloatingIP: true},
				{Name: "green", CUDNRef: "vlan251", FloatingIP: false},
			},
		},
	}

	// Pre-create child VNIs — both Synced with VNIID set.
	vniBlue := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web01-blue",
			Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1",
				Kind:       "VPCVirtualMachine",
				Name:       "web01",
				UID:        "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus:  "Synced",
			VNIID:       "vpc-vni-1",
			MACAddress:  "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10",
			Attached:    true,
		},
	}
	vniGreen := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web01-green",
			Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1",
				Kind:       "VPCVirtualMachine",
				Name:       "web01",
				UID:        "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus:  "Synced",
			VNIID:       "vpc-vni-2",
			MACAddress:  "02:00:01:aa:bb:dd",
			PrimaryIPv4: "172.22.192.11",
			Attached:    true,
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vniBlue, vniGreen, nad("team-a", "vlan250"), nad("team-a", "vlan251")).
		WithStatusSubresource(vvm, vniBlue, vniGreen).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Zone:      "eu-de-3",
		Mode:      rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, ref, _ string) (network.ResolvedNetwork, error) {
			if ref == "vlan250" {
				return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
			}
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-2", VLANID: 251, VPCID: "vpc-1"}, nil
		},
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Assert FloatingIP CR was created for the "blue" network (FloatingIP: true).
	fip := &v1alpha1.FloatingIP{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01-blue-fip", Namespace: "team-a"}, fip); err != nil {
		t.Fatalf("expected FloatingIP CR web01-blue-fip: %v", err)
	}
	if fip.Spec.VNIID != "vpc-vni-1" {
		t.Errorf("FloatingIP Spec.VNIID = %q, want vpc-vni-1", fip.Spec.VNIID)
	}
	// The child must leave Spec.Name empty so the FloatingIP reconciler builds
	// the cluster- and namespace-qualified VPC name. A name made from the vvm
	// and network names alone collides across namespaces.
	if fip.Spec.Name != "" {
		t.Errorf("FloatingIP Spec.Name = %q, want empty", fip.Spec.Name)
	}
	if fip.Spec.Zone != "eu-de-3" {
		t.Errorf("FloatingIP Spec.Zone = %q, want eu-de-3", fip.Spec.Zone)
	}
	if len(fip.OwnerReferences) != 1 || fip.OwnerReferences[0].Kind != "VPCVirtualMachine" {
		t.Errorf("FloatingIP must be owned by the vvm, got %+v", fip.OwnerReferences)
	}

	// Negative check: no FloatingIP CR for the "green" network (FloatingIP: false).
	fipGreen := &v1alpha1.FloatingIP{}
	err = cl.Get(context.Background(), types.NamespacedName{Name: "web01-green-fip", Namespace: "team-a"}, fipGreen)
	if err == nil {
		t.Error("expected no FloatingIP CR for network with FloatingIP:false, but one was created")
	}
}

func TestReconcile_RYO_BindFailureSetsFailedPhase(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	// Pre-create child VNI web01-blue with SyncStatus=Synced, VNIID set.
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web01-blue",
			Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1",
				Kind:       "VPCVirtualMachine",
				Name:       "web01",
				UID:        "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus:  "Synced",
			VNIID:       "vpc-vni-1",
			MACAddress:  "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10",
			Attached:    true,
		},
	}

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, _ vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return nil, fmt.Errorf("internal server error: quota exceeded")
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeUnmanaged,
		VPC:       mockVPC,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
		BMServerPicker: func(_ context.Context) (string, error) {
			return "bm-1", nil
		},
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile returned unexpected error: %v", err)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm after reconcile: %v", err)
	}
	if got.Status.Phase != "Failed" {
		t.Errorf("status.phase = %q, want %q", got.Status.Phase, "Failed")
	}
}

// TestReconcile_RYO_BindToleratesAlreadyExists verifies that an "already exists"
// style error from the VPC API (a prior reconcile already created the attachment)
// is treated as success — the reconcile adopts the exact-name attachment and
// proceeds instead of flipping to Failed.
func TestReconcile_RYO_BindToleratesAlreadyExists(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]}},"networks":[]}}}`)},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Status:     v1alpha1.VNIStatus{SyncStatus: "Synced", VNIID: "vpc-vni-1", MACAddress: "02:00:01:aa:bb:cc", PrimaryIPv4: "172.22.192.10", Attached: true},
	}
	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, _ vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return nil, fmt.Errorf("Multiple network interfaces with name vvm-c-1-team-a-web01-blue-vlan250 requested")
	}
	// Tolerance requires the conflicting attachment to actually be ours: the
	// reconciler adopts it by exact name from the server's attachment list.
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "att-existing", Name: "vvm-c-1-team-a-web01-blue-vlan250", VLANID: 250, BMServerID: bmServerID},
		}, nil
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm, vni, nad("team-a", "vlan250")).WithStatusSubresource(vvm, vni).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeUnmanaged, VPC: mockVPC,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
		BMServerPicker: func(_ context.Context) (string, error) { return "bm-1", nil },
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got)
	if got.Status.Phase == "Failed" {
		t.Errorf("bind should tolerate already-exists error; phase=Failed, want progression to Ready")
	}
}

// TestReconcileDelete_RYO_DeletesVLANAttachment verifies that reconcileDelete calls
// DeleteVLANAttachment for each network entry with recorded attachment IDs before
// removing the finalizer, so the child VNI can also be cleaned up.
func TestReconcileDelete_RYO_DeletesVLANAttachment(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.NewTime(time.Now())
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "web01",
			Namespace:         "team-a",
			DeletionTimestamp: &now,
			Finalizers:        []string{vvmFinalizer},
		},
		Status: v1alpha1.VPCVirtualMachineStatus{
			VirtualMachineName: "web01",
			Networks: []v1alpha1.VPCVMNetworkStatus{
				{Name: "blue", AttachmentID: "att-1", BMServerID: "bm-1"},
			},
		},
	}

	// Pre-create the kubevirt VM so the delete step doesn't fail.
	vmObj := &unstructured.Unstructured{}
	vmObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
	vmObj.SetName("web01")
	vmObj.SetNamespace("team-a")

	var capturedBMServerID, capturedAttachmentID string
	mockVPC := vpc.NewMockClient()
	// Teardown lists the BM server's attachments and deletes this vvm's by name prefix.
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "att-1", Name: "vvm-web01-blue-vlan250", VLANID: 250, BMServerID: bmServerID},
			{ID: "other", Name: "rovs-unrelated-attachment", VLANID: 99, BMServerID: bmServerID},
		}, nil
	}
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, bmServerID, attachmentID string) error {
		capturedBMServerID = bmServerID
		capturedAttachmentID = attachmentID
		return nil
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vmObj).
		WithStatusSubresource(vvm).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeUnmanaged,
		VPC:       mockVPC,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
		BMServerPicker: func(_ context.Context) (string, error) { return "bm-1", nil },
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Assert DeleteVLANAttachment was called with the recorded IDs.
	if mockVPC.CallCount("DeleteVLANAttachment") != 1 {
		t.Errorf("DeleteVLANAttachment called %d times, want 1", mockVPC.CallCount("DeleteVLANAttachment"))
	}
	if capturedBMServerID != "bm-1" || capturedAttachmentID != "att-1" {
		t.Errorf("DeleteVLANAttachment args = (%q, %q), want (bm-1, att-1)", capturedBMServerID, capturedAttachmentID)
	}

	// Assert finalizer was removed.
	gotVVM := &v1alpha1.VPCVirtualMachine{}
	err = cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, gotVVM)
	if err == nil {
		for _, f := range gotVVM.Finalizers {
			if f == vvmFinalizer {
				t.Error("vvmFinalizer still present after reconcileDelete")
			}
		}
	}
}

// TestReconcile_MissingNAD_SetsFailed verifies that when the NetworkAttachmentDefinition
// for a network's CUDNRef is absent from the VM's namespace, the controller sets
// status.phase=Failed rather than generating a VM that silently stalls.
func TestReconcile_MissingNAD_SetsFailed(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	// Child VNI is Synced — would normally proceed to VM generation.
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web01-blue",
			Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1",
				Kind:       "VPCVirtualMachine",
				Name:       "web01",
				UID:        "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus:  "Synced",
			MACAddress:  "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10",
			Attached:    true,
		},
	}

	// No NAD object added — the lookup must return NotFound and set Failed.
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}})
	if err != nil {
		t.Fatalf("Reconcile returned unexpected error: %v", err)
	}
	if result.RequeueAfter != 30*time.Second {
		t.Errorf("expected RequeueAfter 30s, got %v", result.RequeueAfter)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm: %v", err)
	}
	if got.Status.Phase != "Failed" {
		t.Errorf("status.phase = %q, want Failed (missing NAD)", got.Status.Phase)
	}
}

// --- new Task 6 tests ---

func TestReconcile_LocalNetStatic_SetsVNIRequestedIP(t *testing.T) {
	r := newTestReconciler(t)
	r.NetworkResolver = func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "sub-1", VLANID: 100, CIDR: "10.240.64.0/24"}, nil
	}
	vvm := newTestVVM("v1", "vm-demo")
	vvm.Spec.Networks = []v1alpha1.VPCVMNetwork{{
		Name: "n0", CUDNRef: "ln", IPConfig: &v1alpha1.VPCVMIPConfig{Mode: "static", Address: "10.240.64.9"},
	}}
	mustCreate(t, r.Client, vvm)
	_, _ = r.Reconcile(ctx, reqFor(vvm))
	vni := &v1alpha1.VirtualNetworkInterface{}
	mustGet(t, r.Client, "v1-n0", "vm-demo", vni)
	if vni.Spec.RequestedIP != "10.240.64.9" {
		t.Fatalf("RequestedIP = %q, want 10.240.64.9", vni.Spec.RequestedIP)
	}
}

func TestReconcile_Layer2WithFloatingIP_Fails(t *testing.T) {
	r := newTestReconciler(t)
	r.NetworkResolver = func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "Layer2", IPAMMode: "Disabled"}, nil
	}
	vvm := newTestVVM("v2", "vm-demo")
	vvm.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "l2", FloatingIP: true}}
	mustCreate(t, r.Client, vvm)
	_, _ = r.Reconcile(ctx, reqFor(vvm))
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "v2", "vm-demo", got)
	if got.Status.Phase != "Failed" || !strings.Contains(condMsg(got), "floating IP requires a LocalNet") {
		t.Fatalf("want Failed floating-IP message, got phase=%q msg=%q", got.Status.Phase, condMsg(got))
	}
}

func TestReconcile_StaticWithoutAddress_Fails(t *testing.T) {
	r := newTestReconciler(t)
	r.NetworkResolver = func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "Layer2", IPAMMode: "Disabled"}, nil
	}
	vvm := newTestVVM("v3", "vm-demo")
	vvm.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "l2",
		IPConfig: &v1alpha1.VPCVMIPConfig{Mode: "static", PrefixLength: 24}}}
	mustCreate(t, r.Client, vvm)
	_, _ = r.Reconcile(ctx, reqFor(vvm))
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "v3", "vm-demo", got)
	if got.Status.Phase != "Failed" || !strings.Contains(condMsg(got), "requires an address") {
		t.Fatalf("want Failed address message, got phase=%q msg=%q", got.Status.Phase, condMsg(got))
	}
}

// nad builds a minimal NetworkAttachmentDefinition unstructured object for use in
// fake client test fixtures.
func nad(namespace, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "k8s.cni.cncf.io",
		Version: "v1",
		Kind:    "NetworkAttachmentDefinition",
	})
	u.SetName(name)
	u.SetNamespace(namespace)
	return u
}

// mustCreateNAD creates a NetworkAttachmentDefinition in the fake client for tests
// that need a NAD to exist so the controller's NAD-existence check passes.
func mustCreateNAD(t *testing.T, cl client.Client, name, namespace string) {
	t.Helper()
	mustCreate(t, cl, nad(namespace, name))
}

// TestReconcile_RYO_PureLayer2_BMPickerError_StillReady verifies that a VVM
// whose networks are all Layer2 (no LocalNet) does not call BMServerPicker in
// RYO/unmanaged mode, so a picker failure does not flip the VM to Failed.
// This is the regression test for the latent bug fixed by guarding the RYO
// VLAN-binding block with len(resolvedVLANIDs) > 0.
func TestReconcile_RYO_PureLayer2_BMPickerError_StillReady(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]}},"networks":[]}}}`)
	r := newTestReconciler(t)
	r.Mode = rovs.ModeUnmanaged
	r.NetworkResolver = func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "Layer2", IPAMMode: "Disabled"}, nil
	}
	r.BMServerPicker = func(_ context.Context) (string, error) {
		return "", fmt.Errorf("no bare metal servers available")
	}
	mustCreateNAD(t, r.Client, "l2", "vm-demo")
	vvm := newTestVVM("v5", "vm-demo")
	vvm.Spec.VirtualMachineTemplate = runtime.RawExtension{Raw: tmpl}
	vvm.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "l2",
		IPConfig: &v1alpha1.VPCVMIPConfig{Mode: "static", Address: "192.168.5.10", PrefixLength: 24, Gateway: "192.168.5.1"}}}
	mustCreate(t, r.Client, vvm)
	_, _ = r.Reconcile(ctx, reqFor(vvm))

	// No child VNI should have been created (Layer2 never creates VNIs).
	vni := &v1alpha1.VirtualNetworkInterface{}
	if err := r.Get(ctx, client.ObjectKey{Name: "v5-n0", Namespace: "vm-demo"}, vni); !apierrors.IsNotFound(err) {
		t.Fatalf("expected no VNI for Layer2, got err=%v", err)
	}
	// Phase must reach Ready — the picker error must not block a pure-Layer2 VM.
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "v5", "vm-demo", got)
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase = %q, want Ready (BMServerPicker error must not affect pure-Layer2 VMs)", got.Status.Phase)
	}
}

// TestReconcile_Layer2DHCP_NoNetworkDataInjected documents/locks the DHCP path:
// a Layer2 network with nil IPConfig (DHCP) must not have cloud-init networkData
// injected into the generated VM's cloudInitNoCloud volume.
func TestReconcile_Layer2DHCP_NoNetworkDataInjected(t *testing.T) {
	// Template includes a cloudInitNoCloud volume with userData so we can confirm
	// that networkData is NOT added by InjectCloudInitNetwork for the DHCP path.
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]}},"volumes":[{"name":"cloudinit","cloudInitNoCloud":{"userData":"#cloud-config\n"}}],"networks":[]}}}`)
	r := newTestReconciler(t)
	r.NetworkResolver = func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "Layer2", IPAMMode: "Disabled"}, nil
	}
	mustCreateNAD(t, r.Client, "l2", "vm-demo")
	vvm := newTestVVM("v6", "vm-demo")
	vvm.Spec.VirtualMachineTemplate = runtime.RawExtension{Raw: tmpl}
	// IPConfig is nil — pure DHCP. No static address to inject.
	vvm.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "l2"}}
	mustCreate(t, r.Client, vvm)
	_, _ = r.Reconcile(ctx, reqFor(vvm))

	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "v6", "vm-demo", got)
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase = %q, want Ready", got.Status.Phase)
	}

	// Fetch the generated KubeVirt VM and assert no networkData was injected.
	vmObj := &unstructured.Unstructured{}
	vmObj.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
	if err := r.Get(ctx, client.ObjectKey{Name: "v6", Namespace: "vm-demo"}, vmObj); err != nil {
		t.Fatalf("get generated VM: %v", err)
	}
	volumes, _, _ := unstructured.NestedSlice(vmObj.Object, "spec", "template", "spec", "volumes")
	for _, v := range volumes {
		volMap, ok := v.(map[string]interface{})
		if !ok {
			continue
		}
		ci, hasCi := volMap["cloudInitNoCloud"].(map[string]interface{})
		if !hasCi {
			continue
		}
		if nd, hasND := ci["networkData"]; hasND {
			t.Errorf("Layer2 DHCP path must not inject networkData; got %v", nd)
		}
	}
}

func TestReconcile_Layer2Static_NoVNI_BuildsVMWithCloudInit(t *testing.T) {
	r := newTestReconciler(t)
	r.NetworkResolver = func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{Topology: "Layer2", IPAMMode: "Disabled"}, nil
	}
	// NAD must exist in the namespace (the controller validates it).
	mustCreateNAD(t, r.Client, "l2", "vm-demo")
	vvm := newTestVVM("v4", "vm-demo")
	vvm.Spec.VirtualMachineTemplate = runtime.RawExtension{Raw: []byte(
		`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]}},"networks":[]}}}`,
	)}
	vvm.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "l2",
		IPConfig: &v1alpha1.VPCVMIPConfig{Mode: "static", Address: "192.168.5.10", PrefixLength: 24, Gateway: "192.168.5.1"}}}
	mustCreate(t, r.Client, vvm)
	_, _ = r.Reconcile(ctx, reqFor(vvm))

	// No child VNI created.
	vni := &v1alpha1.VirtualNetworkInterface{}
	if err := r.Get(ctx, client.ObjectKey{Name: "v4-n0", Namespace: "vm-demo"}, vni); !apierrors.IsNotFound(err) {
		t.Fatalf("expected no VNI for Layer2, got err=%v", err)
	}
	// VM built, phase Ready, status MAC populated.
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "v4", "vm-demo", got)
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase = %q, want Ready", got.Status.Phase)
	}
	if len(got.Status.Networks) != 1 || got.Status.Networks[0].MAC == "" {
		t.Fatalf("expected generated MAC in status, got %+v", got.Status.Networks)
	}
}

// TestReconcileDelete_RYO_ByRecordedIdentity_NoScan verifies teardown deletes
// the attachment by its recorded ID on its recorded server — no BM re-pick, no
// listing — even when the recorded server differs from what the picker would
// return today.
func TestReconcileDelete_RYO_ByRecordedIdentity_NoScan(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.NewTime(time.Now())
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "web01",
			Namespace:         "team-a",
			DeletionTimestamp: &now,
			Finalizers:        []string{vvmFinalizer},
		},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
		Status: v1alpha1.VPCVirtualMachineStatus{
			Networks: []v1alpha1.VPCVMNetworkStatus{
				{Name: "blue", AttachmentID: "att-9", BMServerID: "bm-A"},
			},
		},
	}

	var capturedBM, capturedAtt string
	mockVPC := vpc.NewMockClient()
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, bmServerID, attachmentID string) error {
		capturedBM, capturedAtt = bmServerID, attachmentID
		return nil
	}
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, _ string) ([]vpc.VLANAttachment, error) {
		t.Error("ListVLANAttachments must not be called when all attachments have recorded identity")
		return nil, nil
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm).
		WithStatusSubresource(vvm).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeUnmanaged,
		VPC:       mockVPC,
		BMServerPicker: func(_ context.Context) (string, error) {
			t.Error("BMServerPicker must not be called when all attachments have recorded identity")
			return "bm-B", nil
		},
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if capturedBM != "bm-A" || capturedAtt != "att-9" {
		t.Errorf("DeleteVLANAttachment args = (%q, %q), want (bm-A, att-9)", capturedBM, capturedAtt)
	}
}

// TestReconcileDelete_RYO_FallbackStrictNameMatch verifies the
// no-recorded-identity fallback deletes only attachments whose names match
// this vvm's deterministic forms exactly — never an open prefix that would
// also match another vvm ("vm" must not delete "vm-2"'s attachment).
func TestReconcileDelete_RYO_FallbackStrictNameMatch(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	now := metav1.NewTime(time.Now())
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "vm",
			Namespace:         "team-a",
			DeletionTimestamp: &now,
			Finalizers:        []string{vvmFinalizer},
		},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
		// No recorded attachment identity — legacy status or crash window.
	}

	var deleted []string
	mockVPC := vpc.NewMockClient()
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "att-mine-legacy", Name: "vvm-vm-blue-vlan250", VLANID: 250, BMServerID: bmServerID},
			{ID: "att-other-vvm", Name: "vvm-vm-2-blue-vlan250", VLANID: 250, BMServerID: bmServerID},
			{ID: "att-mine-new", Name: "vvm-c-1-team-a-vm-blue-vlan250", VLANID: 250, BMServerID: bmServerID},
			{ID: "att-not-digits", Name: "vvm-vm-blue-vlanX", VLANID: 250, BMServerID: bmServerID},
		}, nil
	}
	mockVPC.DeleteVLANAttachmentFn = func(_ context.Context, _, attachmentID string) error {
		deleted = append(deleted, attachmentID)
		return nil
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm).
		WithStatusSubresource(vvm).
		Build()

	r := &Reconciler{
		Client:         cl,
		Scheme:         scheme,
		ClusterID:      "c-1",
		Mode:           rovs.ModeUnmanaged,
		VPC:            mockVPC,
		BMServerPicker: func(_ context.Context) (string, error) { return "bm-1", nil },
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "vm", Namespace: "team-a"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	want := map[string]bool{"att-mine-legacy": false, "att-mine-new": false}
	for _, id := range deleted {
		if _, ok := want[id]; !ok {
			t.Errorf("unexpected attachment deleted: %q", id)
			continue
		}
		want[id] = true
	}
	for id, seen := range want {
		if !seen {
			t.Errorf("expected attachment %q to be deleted", id)
		}
	}
}

// TestReconcile_RYO_AttachConflict_AdoptsByExactName verifies an
// "already exists" bind error is tolerated only when an attachment with our
// exact deterministic name exists on the server — and that its ID is adopted
// into status so teardown can delete by identity.
func TestReconcile_RYO_AttachConflict_AdoptsByExactName(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Status: v1alpha1.VNIStatus{
			SyncStatus: "Synced", VNIID: "vpc-vni-1",
			MACAddress: "02:00:01:aa:bb:cc", PrimaryIPv4: "172.22.192.10", Attached: true,
		},
	}

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, _ vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return nil, fmt.Errorf("an attachment with that name already exists")
	}
	mockVPC.ListVLANAttachmentsFn = func(_ context.Context, bmServerID string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{
			{ID: "att-adopt", Name: "vvm-c-1-team-a-web01-blue-vlan250", VLANID: 250, BMServerID: bmServerID},
		}, nil
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "vlan250")).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeUnmanaged,
		VPC:       mockVPC,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
		BMServerPicker: func(_ context.Context) (string, error) { return "bm-1", nil },
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm: %v", err)
	}
	var blue *v1alpha1.VPCVMNetworkStatus
	for i := range got.Status.Networks {
		if got.Status.Networks[i].Name == "blue" {
			blue = &got.Status.Networks[i]
		}
	}
	if blue == nil || blue.AttachmentID != "att-adopt" || blue.BMServerID != "bm-1" {
		t.Errorf("expected adopted identity (att-adopt, bm-1) in status, got %+v", got.Status.Networks)
	}
}

// TestReconcile_RYO_AttachUsesNamespacedName verifies the attachment name
// includes cluster ID and namespace so same-named vvms in different
// namespaces cannot collide (a collision would make the adopt-by-exact-name
// tolerance claim another vvm's attachment).
func TestReconcile_RYO_AttachUsesNamespacedName(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Status: v1alpha1.VNIStatus{
			SyncStatus: "Synced", VNIID: "vpc-vni-1",
			MACAddress: "02:00:01:aa:bb:cc", PrimaryIPv4: "172.22.192.10", Attached: true,
		},
	}

	var capturedName string
	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, opts vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		capturedName = opts.Name
		return &vpc.VMAttachmentResult{AttachmentID: "att-1", BMServerID: opts.BMServerID}, nil
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "vlan250")).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeUnmanaged,
		VPC:       mockVPC,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
		BMServerPicker: func(_ context.Context) (string, error) { return "bm-1", nil },
	}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if capturedName != "vvm-c-1-team-a-web01-blue-vlan250" {
		t.Errorf("attachment name = %q, want vvm-c-1-team-a-web01-blue-vlan250", capturedName)
	}
}

// TestReconcile_RYO_AttachIdentitySurvivesReReconcile verifies the attachment
// identity recorded at bind time is preserved by later reconciles — the status
// networks list is rebuilt from child CRs every pass, and the bind (which
// records the identity) only runs before the VM is generated. Losing the IDs
// would silently downgrade teardown to the name-scan fallback.
func TestReconcile_RYO_AttachIdentitySurvivesReReconcile(t *testing.T) {
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Status: v1alpha1.VNIStatus{
			SyncStatus: "Synced", VNIID: "vpc-vni-1",
			MACAddress: "02:00:01:aa:bb:cc", PrimaryIPv4: "172.22.192.10", Attached: true,
		},
	}

	mockVPC := vpc.NewMockClient()
	mockVPC.CreateVLANAttachmentForExistingVNIFn = func(_ context.Context, opts vpc.CreateVLANAttachmentForExistingVNIOptions) (*vpc.VMAttachmentResult, error) {
		return &vpc.VMAttachmentResult{AttachmentID: "att-1", BMServerID: opts.BMServerID}, nil
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "vlan250")).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client:    cl,
		Scheme:    scheme,
		ClusterID: "c-1",
		Mode:      rovs.ModeUnmanaged,
		VPC:       mockVPC,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
		BMServerPicker: func(_ context.Context) (string, error) { return "bm-1", nil },
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"}}
	// First reconcile binds + records the identity + generates the VM.
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	// Second reconcile skips the bind (VM exists) and rebuilds status.
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm: %v", err)
	}
	if len(got.Status.Networks) != 1 || got.Status.Networks[0].AttachmentID != "att-1" || got.Status.Networks[0].BMServerID != "bm-1" {
		t.Errorf("attachment identity lost on re-reconcile, got %+v", got.Status.Networks)
	}
}

// Deleting a vvm and recreating it with the same name races with garbage
// collection: the old VM is still terminating when the new vvm reconciles, so
// Create returns AlreadyExists. Treating that as success reports Ready, then GC
// removes the old VM and the vvm is left permanently Ready with no VM at all.
func TestReconcile_StaleVMFromPreviousIncarnation_NotReportedReady(t *testing.T) {
	tmpl := []byte(`{"runStrategy":"Always","template":{"spec":{"domain":{"devices":{"interfaces":[]}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-NEW"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web01-blue", Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine",
				Name: "web01", UID: "uid-NEW",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus: "Synced", MACAddress: "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10", Attached: true,
		},
	}

	// The leftover VM from the previous vvm incarnation — same name, old owner.
	staleVM := &unstructured.Unstructured{}
	staleVM.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
	staleVM.SetName("web01")
	staleVM.SetNamespace("team-a")
	staleVM.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine",
		Name: "web01", UID: "uid-OLD",
	}})

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "vlan250"), staleVM).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}

	res, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"},
	})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm: %v", err)
	}
	if got.Status.Phase == "Ready" {
		t.Error("vvm must not report Ready while the VM belongs to a previous incarnation — GC is about to delete it")
	}
	if res.RequeueAfter == 0 {
		t.Error("expected a requeue so the VM is recreated once the stale one is collected")
	}
}

// A VM that matches on UID but is already terminating is equally unusable: it
// will disappear, and reporting Ready against it strands the vvm.
func TestReconcile_TerminatingVM_NotReportedReady(t *testing.T) {
	tmpl := []byte(`{"runStrategy":"Always","template":{"spec":{"domain":{"devices":{"interfaces":[]}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web01-blue", Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine",
				Name: "web01", UID: "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus: "Synced", MACAddress: "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10", Attached: true,
		},
	}

	now := metav1.Now()
	dyingVM := &unstructured.Unstructured{}
	dyingVM.SetGroupVersionKind(schema.GroupVersionKind{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine"})
	dyingVM.SetName("web01")
	dyingVM.SetNamespace("team-a")
	dyingVM.SetFinalizers([]string{"kubevirt.io/virtualMachineControllerFinalize"})
	dyingVM.SetDeletionTimestamp(&now)
	dyingVM.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine",
		Name: "web01", UID: "uid-1",
	}})

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(vvm, vni, nad("team-a", "vlan250"), dyingVM).
		WithStatusSubresource(vvm, vni).
		Build()

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}

	res, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "web01", Namespace: "team-a"},
	})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "web01", Namespace: "team-a"}, got); err != nil {
		t.Fatalf("get vvm: %v", err)
	}
	if got.Status.Phase == "Ready" {
		t.Error("vvm must not report Ready against a terminating VM")
	}
	if res.RequeueAfter == 0 {
		t.Error("expected a requeue to recreate the VM after it finishes terminating")
	}
}

// --- floating IP readiness ---

// fipFixture builds a reconciler and a vvm with one LocalNet network that
// requests a floating IP, plus a Synced child VNI. fipObjs are extra objects
// (for example a pre-existing FloatingIP CR); funcs injects client failures.
func fipFixture(t *testing.T, funcs interceptor.Funcs, fipObjs ...client.Object) (*Reconciler, *v1alpha1.VPCVirtualMachine) {
	t.Helper()
	tmpl := []byte(`{"running":false,"template":{"spec":{"domain":{"devices":{"interfaces":[]},"resources":{"requests":{"memory":"2Gi"}}},"networks":[]}}}`)
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)

	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			VirtualMachineTemplate: runtime.RawExtension{Raw: tmpl},
			Networks:               []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", FloatingIP: true}},
		},
	}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web01-blue",
			Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine", Name: "web01", UID: "uid-1",
			}},
		},
		Status: v1alpha1.VNIStatus{
			SyncStatus: "Synced", VNIID: "vpc-vni-1", MACAddress: "02:00:01:aa:bb:cc",
			PrimaryIPv4: "172.22.192.10", Attached: true,
		},
	}
	objs := append([]client.Object{vvm, vni, nad("team-a", "vlan250")}, fipObjs...)
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(vvm, vni, &v1alpha1.FloatingIP{}).
		WithInterceptorFuncs(funcs).
		Build()

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Zone: "eu-de-3", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	return r, vvm
}

func childFIP(address string) *v1alpha1.FloatingIP {
	return &v1alpha1.FloatingIP{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue-fip", Namespace: "team-a"},
		Status:     v1alpha1.FloatingIPStatus{Address: address},
	}
}

func TestReconcile_ReadyWaitsForFloatingIPAddress(t *testing.T) {
	r, vvm := fipFixture(t, interceptor.Funcs{}, childFIP(""))

	res, err := r.Reconcile(ctx, reqFor(vvm))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, vvm.Name, vvm.Namespace, got)
	if got.Status.Phase != "Provisioning" {
		t.Errorf("phase = %q, want Provisioning while the floating IP has no address", got.Status.Phase)
	}
	if res.RequeueAfter <= 0 {
		t.Errorf("RequeueAfter = %v, want > 0", res.RequeueAfter)
	}
}

func TestReconcile_ReadyOnceFloatingIPHasAddress(t *testing.T) {
	r, vvm := fipFixture(t, interceptor.Funcs{}, childFIP("203.0.113.7"))

	if _, err := r.Reconcile(ctx, reqFor(vvm)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, vvm.Name, vvm.Namespace, got)
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase = %q, want Ready (message %q)", got.Status.Phase, condMsg(got))
	}
	if len(got.Status.Networks) != 1 || got.Status.Networks[0].FIPAddress != "203.0.113.7" {
		t.Errorf("status.networks = %+v, want fipAddress 203.0.113.7 set when Ready", got.Status.Networks)
	}
}

func TestReconcile_FloatingIPCreateErrorSurfaces(t *testing.T) {
	funcs := interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*v1alpha1.FloatingIP); ok {
				return fmt.Errorf("admission webhook denied the floating IP")
			}
			return c.Create(ctx, obj, opts...)
		},
	}
	r, vvm := fipFixture(t, funcs)

	res, err := r.Reconcile(ctx, reqFor(vvm))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, vvm.Name, vvm.Namespace, got)
	if got.Status.Phase == "Ready" {
		t.Error("phase = Ready, want not Ready when the floating IP could not be created")
	}
	if !strings.Contains(condMsg(got), "admission webhook denied the floating IP") {
		t.Errorf("condition message %q does not carry the create error", condMsg(got))
	}
	if res.RequeueAfter <= 0 {
		t.Errorf("RequeueAfter = %v, want > 0", res.RequeueAfter)
	}
}

// A VM's security groups can change after it is created: when the spec
// changes, the child VNI's spec follows, and the VNI reconciler applies it.
func TestReconcile_SpecSecurityGroupChangeReachesChildVNI(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1", Generation: 2},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", SecurityGroups: []string{"sg-new"}}},
		},
		Status: v1alpha1.VPCVirtualMachineStatus{
			Phase:      "Ready",
			Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Ready", ObservedGeneration: 1, LastTransitionTime: metav1.Now()}},
		},
	}
	child := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Spec:       v1alpha1.VNISpec{SubnetRef: "subnet-1", SubnetID: "subnet-1", VLANID: 250, SecurityGroupIDs: []string{"sg-old"}},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm, child).WithStatusSubresource(vvm, child).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	if _, err := r.Reconcile(context.Background(), reqFor(vvm)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	mustGet(t, cl, "web01-blue", "team-a", got)
	if fmt.Sprint(got.Spec.SecurityGroupIDs) != "[sg-new]" {
		t.Errorf("child VNI groups = %v, want [sg-new]", got.Spec.SecurityGroupIDs)
	}
}

// With no spec change since the last pass, the child VNI's groups are not
// recomputed: that keeps a firewall group chosen at create time and costs no
// VPC calls.
func TestReconcile_UnchangedSpecLeavesChildVNIGroups(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1", Generation: 1},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", SecurityGroups: []string{"sg-a"}}},
		},
		Status: v1alpha1.VPCVirtualMachineStatus{
			Phase:      "Ready",
			Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Ready", ObservedGeneration: 1, LastTransitionTime: metav1.Now()}},
		},
	}
	child := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Spec:       v1alpha1.VNISpec{SubnetRef: "subnet-1", SubnetID: "subnet-1", VLANID: 250, SecurityGroupIDs: []string{"sg-a", "sg-fw"}},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm, child).WithStatusSubresource(vvm, child).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	if _, err := r.Reconcile(context.Background(), reqFor(vvm)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	mustGet(t, cl, "web01-blue", "team-a", got)
	if fmt.Sprint(got.Spec.SecurityGroupIDs) != "[sg-a sg-fw]" {
		t.Errorf("child VNI groups = %v, want [sg-a sg-fw] unchanged", got.Spec.SecurityGroupIDs)
	}
}

// Emptying the list means what it means at create time: the VPC default group.
func TestReconcile_EmptiedGroupListReturnsToVPCDefaultGroup(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1", Generation: 2},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250"}}},
		Status: v1alpha1.VPCVirtualMachineStatus{
			Phase:      "Ready",
			Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Ready", ObservedGeneration: 1, LastTransitionTime: metav1.Now()}},
		},
	}
	child := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Spec:       v1alpha1.VNISpec{SubnetRef: "subnet-1", SubnetID: "subnet-1", VLANID: 250, SecurityGroupIDs: []string{"sg-old"}},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm, child).WithStatusSubresource(vvm, child).Build()
	m := vpc.NewMockClient()
	m.ListSecurityGroupsFn = func(context.Context, string) ([]vpc.SecurityGroup, error) { return nil, nil }
	m.GetVPCFn = func(_ context.Context, id string) (*vpc.VPC, error) { return &vpc.VPC{ID: id, DefaultSGID: "sg-default"}, nil }
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS, VPC: m, VPCID: "vpc-1",
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	if _, err := r.Reconcile(context.Background(), reqFor(vvm)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	mustGet(t, cl, "web01-blue", "team-a", got)
	if fmt.Sprint(got.Spec.SecurityGroupIDs) != "[sg-default]" {
		t.Errorf("child VNI groups = %v, want [sg-default]", got.Spec.SecurityGroupIDs)
	}
}

// The VNI's status changes often, so a full update of the VNI can keep losing
// the race (seen live, T9b, 2026-10-26). The groups change by patch.
func TestReconcile_SpecGroupChangeReachesABusyVNI(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1", Generation: 2},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", SecurityGroups: []string{"sg-new"}}},
		},
		Status: v1alpha1.VPCVirtualMachineStatus{
			Phase:      "Ready",
			Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Ready", ObservedGeneration: 1, LastTransitionTime: metav1.Now()}},
		},
	}
	child := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a"},
		Spec:       v1alpha1.VNISpec{SubnetRef: "subnet-1", SubnetID: "subnet-1", VLANID: 250, SecurityGroupIDs: []string{"sg-old"}},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vvm, child).WithStatusSubresource(vvm, child).
		WithInterceptorFuncs(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if _, ok := obj.(*v1alpha1.VirtualNetworkInterface); ok {
				return apierrors.NewConflict(schema.GroupResource{Resource: "virtualnetworkinterfaces"}, obj.GetName(), fmt.Errorf("the object has been modified"))
			}
			return c.Update(ctx, obj, opts...)
		}}).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "c-1", Mode: rovs.ModeROVS,
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
	if _, err := r.Reconcile(context.Background(), reqFor(vvm)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VirtualNetworkInterface{}
	mustGet(t, cl, "web01-blue", "team-a", got)
	if fmt.Sprint(got.Spec.SecurityGroupIDs) != "[sg-new]" {
		t.Errorf("child VNI groups = %v, want [sg-new]", got.Spec.SecurityGroupIDs)
	}
}
