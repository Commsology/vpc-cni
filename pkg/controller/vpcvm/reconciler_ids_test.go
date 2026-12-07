package vpcvm

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// sgMock: sg-ok is in this cluster's VPC, sg-x is in another one, sg-500 fails.
func sgMock() *vpc.MockClient {
	m := vpc.NewMockClient()
	m.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		switch id {
		case "sg-ok":
			return &vpc.SecurityGroup{ID: id, VPCID: "vpc-1"}, nil
		case "sg-500":
			return nil, fmt.Errorf("VPC API GetSecurityGroup: 500 Internal Server Error")
		}
		return &vpc.SecurityGroup{ID: id, VPCID: "r010-other"}, nil
	}
	return m
}

func idsReconciler(m *vpc.MockClient, objs []client.Object, statusObjs ...client.Object) *Reconciler {
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithStatusSubresource(append(statusObjs, &v1alpha1.FloatingIP{})...).Build()
	return &Reconciler{
		Client: cl, Scheme: scheme, VPC: m, ClusterID: "c-1", Zone: "eu-de-3", Mode: rovs.ModeROVS,
		IDs: &idcheck.Checker{VPC: m, Nodes: cl, VPCID: "vpc-1", Zone: "eu-de-3", ResourceGroupID: "rg-1", ClusterID: "c-1"},
		NetworkResolver: func(_ context.Context, _, _ string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", VLANID: 250, VPCID: "vpc-1"}, nil
		},
	}
}

func wantRefusedVVM(t *testing.T, got *v1alpha1.VPCVirtualMachine, msg string) {
	t.Helper()
	if got.Status.Phase != "Failed" {
		t.Errorf("phase = %q, want Failed", got.Status.Phase)
	}
	c := apimeta.FindStatusCondition(got.Status.Conditions, "Ready")
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "RefusedReference" || c.Message != msg {
		t.Errorf("Ready condition = %+v, want False/RefusedReference/%q", c, msg)
	}
}

func TestReconcile_VVMForeignSecurityGroupFails(t *testing.T) {
	m := sgMock()
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", SecurityGroups: []string{"sg-x"}}},
		},
	}
	r := idsReconciler(m, []client.Object{vvm}, vvm)
	rec := record.NewFakeRecorder(10)
	r.Recorder = rec
	if _, err := r.Reconcile(ctx, reqFor(vvm)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "web01", "team-a", got)
	wantRefusedVVM(t, got, `spec.networks[0].securityGroups[0]: security group "sg-x" is not in this cluster's VPC`)
	select {
	case e := <-rec.Events:
		want := `Warning RefusedReference spec.networks[0].securityGroups[0]: security group "sg-x" is not in this cluster's VPC`
		if e != want {
			t.Errorf("event = %q, want %q", e, want)
		}
	default:
		t.Error("expected a Warning RefusedReference event")
	}

	vni := &v1alpha1.VirtualNetworkInterface{}
	if err := r.Get(ctx, client.ObjectKey{Name: "web01-blue", Namespace: "team-a"}, vni); !apierrors.IsNotFound(err) {
		t.Errorf("no child VNI may be created, got err=%v", err)
	}
}

func TestReconcile_VVMTransientCheckErrorIsPending(t *testing.T) {
	m := sgMock()
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1"},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", SecurityGroups: []string{"sg-ok", "sg-500"}}},
		},
	}
	r := idsReconciler(m, []client.Object{vvm}, vvm)
	res, err := r.Reconcile(ctx, reqFor(vvm))
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "web01", "team-a", got)
	if got.Status.Phase != "Pending" {
		t.Errorf("phase = %q, want Pending", got.Status.Phase)
	}
	if msg := condMsg(got); !strings.HasPrefix(msg, "could not check spec.networks[0].securityGroups:") {
		t.Errorf("message = %q", msg)
	}
	if res.RequeueAfter != 30*time.Second {
		t.Errorf("RequeueAfter = %v, want 30s", res.RequeueAfter)
	}
}

// A VM that already runs and now names a foreign security group keeps
// running: the vvm shows Failed, and the VM, its VNI and floating IP stay.
func TestReconcile_RunningVMWithForeignSecurityGroupKeepsVM(t *testing.T) {
	m := sgMock()
	vvm := &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "web01", Namespace: "team-a", UID: "uid-1", Finalizers: []string{vvmFinalizer}},
		Spec: v1alpha1.VPCVirtualMachineSpec{
			Networks: []v1alpha1.VPCVMNetwork{{Name: "blue", CUDNRef: "vlan250", FloatingIP: true, SecurityGroups: []string{"sg-x"}}},
		},
		Status: v1alpha1.VPCVirtualMachineStatus{Phase: "Ready", VirtualMachineName: "web01"},
	}
	owner := []metav1.OwnerReference{{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine", Name: "web01", UID: "uid-1"}}
	vni := &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue", Namespace: "team-a", OwnerReferences: owner},
		Spec:       v1alpha1.VNISpec{SubnetID: "subnet-1", SecurityGroupIDs: []string{"sg-x"}},
		Status:     v1alpha1.VNIStatus{SyncStatus: "Synced", VNIID: "vpc-vni-1", MACAddress: "02:00:01:aa:bb:cc", PrimaryIPv4: "172.22.192.10", Attached: true},
	}
	fip := &v1alpha1.FloatingIP{
		ObjectMeta: metav1.ObjectMeta{Name: "web01-blue-fip", Namespace: "team-a", OwnerReferences: owner},
		Spec:       v1alpha1.FloatingIPSpec{Zone: "eu-de-3", VNIID: "vpc-vni-1"},
		Status:     v1alpha1.FloatingIPStatus{FIPID: "fip-1", Address: "203.0.113.7"},
	}
	vm := &unstructured.Unstructured{}
	vm.SetGroupVersionKind(kubevirtVMGVK)
	vm.SetName("web01")
	vm.SetNamespace("team-a")
	vm.SetOwnerReferences(owner)

	r := idsReconciler(m, []client.Object{vvm, vni, fip, vm, nad("team-a", "vlan250")}, vvm, vni)
	if _, err := r.Reconcile(ctx, reqFor(vvm)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	got := &v1alpha1.VPCVirtualMachine{}
	mustGet(t, r.Client, "web01", "team-a", got)
	wantRefusedVVM(t, got, `spec.networks[0].securityGroups[0]: security group "sg-x" is not in this cluster's VPC`)

	stillVM := &unstructured.Unstructured{}
	stillVM.SetGroupVersionKind(kubevirtVMGVK)
	mustGet(t, r.Client, "web01", "team-a", stillVM)
	if stillVM.GetDeletionTimestamp() != nil {
		t.Error("the running VM must not be deleted")
	}
	mustGet(t, r.Client, "web01-blue", "team-a", &v1alpha1.VirtualNetworkInterface{})
	mustGet(t, r.Client, "web01-blue-fip", "team-a", &v1alpha1.FloatingIP{})
	for call, n := range m.Calls {
		if strings.HasPrefix(call, "Delete") && n > 0 {
			t.Errorf("%s called %d times, want 0", call, n)
		}
	}
}
