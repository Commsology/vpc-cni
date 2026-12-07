package cudn

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

type teardownEnv struct {
	r        *Reconciler
	client   client.Client
	vpc      *vpc.MockClient
	recorder *record.FakeRecorder
}

// newTeardownEnv builds a terminating LocalNet CUDN "net1" with the given
// annotations, on cluster "cluster-abc", in RYO mode.
func newTeardownEnv(t *testing.T, annots map[string]string, objs ...client.Object) *teardownEnv {
	t.Helper()
	scheme := newTestScheme()
	cudn := makeTestCUDN("net1", "Localnet", annots)
	now := metav1.Now()
	cudn.SetDeletionTimestamp(&now)
	cudn.SetFinalizers([]string{finalizers.CUDNCleanup})
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs, cudn)...).Build()

	m := vpc.NewMockClient()
	m.ListSubnetReservedIPsFn = func(_ context.Context, _ string) ([]vpc.ReservedIP, error) { return nil, nil }
	m.DeleteSubnetFn = func(_ context.Context, _ string) error { return nil }
	m.DeleteVLANAttachmentFn = func(_ context.Context, _, _ string) error { return nil }
	rec := record.NewFakeRecorder(10)
	r := &Reconciler{Client: c, Scheme: scheme, VPC: m, ClusterID: "cluster-abc", VPCID: "vpc-test", Recorder: rec}
	return &teardownEnv{r: r, client: c, vpc: m, recorder: rec}
}

func (e *teardownEnv) reconcile(t *testing.T) ctrl.Result {
	t.Helper()
	res, err := e.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "net1"}})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	return res
}

func (e *teardownEnv) subnetNamed(name string) {
	e.vpc.GetSubnetFn = func(_ context.Context, id string) (*vpc.Subnet, error) {
		return &vpc.Subnet{ID: id, Name: name}, nil
	}
}

// finalizerPresent reports whether the CUDN still exists with our finalizer.
func (e *teardownEnv) finalizerPresent(t *testing.T) bool {
	t.Helper()
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(cudnGVK)
	if err := e.client.Get(context.Background(), types.NamespacedName{Name: "net1"}, u); err != nil {
		return false
	}
	return hasFinalizer(u, finalizers.CUDNCleanup)
}

func (e *teardownEnv) events() []string {
	var out []string
	for {
		select {
		case ev := <-e.recorder.Events:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func TestDeleteLocalNet_ForeignSubnetIDIsLeft(t *testing.T) {
	e := newTeardownEnv(t, map[string]string{annotations.SubnetID: "sub-1"})
	e.subnetNamed("team-b-subnet")

	e.reconcile(t)

	if n := e.vpc.Calls["DeleteSubnet"]; n != 0 {
		t.Errorf("DeleteSubnet called %d times, want 0", n)
	}
	want := "Normal SubnetLeft Left subnet `team-b-subnet`: this operator did not create it."
	if got := e.events(); len(got) != 1 || got[0] != want {
		t.Errorf("events = %q, want [%q]", got, want)
	}
	if e.finalizerPresent(t) {
		t.Error("finalizer still present, want removed")
	}
}

func TestDeleteLocalNet_AdoptedMarkRemovedStillLeft(t *testing.T) {
	// The subnet was adopted (made by someone else) but the adopted mark was
	// later deleted from the CUDN: its name still says it is not ours.
	e := newTeardownEnv(t, map[string]string{annotations.SubnetID: "sub-cli"})
	e.subnetNamed("my-cli-subnet")

	e.reconcile(t)

	if n := e.vpc.Calls["DeleteSubnet"]; n != 0 {
		t.Errorf("DeleteSubnet called %d times, want 0", n)
	}
	if e.finalizerPresent(t) {
		t.Error("finalizer still present, want removed")
	}
}

func TestDeleteLocalNet_OwnSubnetDeleted(t *testing.T) {
	e := newTeardownEnv(t, map[string]string{annotations.SubnetID: "sub-1"})
	e.subnetNamed(network.NetworkSubnetName("cluster-abc", "", "net1"))

	e.reconcile(t)

	if n := e.vpc.Calls["DeleteSubnet"]; n != 1 {
		t.Errorf("DeleteSubnet called %d times, want 1", n)
	}
	if e.finalizerPresent(t) {
		t.Error("finalizer still present, want removed")
	}
}

// A subnet created before #3 (a6b860f) still has the old name rovs-<cluster>-<name>.
func TestDeleteLocalNet_LegacyNameSubnetDeleted(t *testing.T) {
	e := newTeardownEnv(t, map[string]string{annotations.SubnetID: "sub-1"})
	e.subnetNamed("rovs-cluster-abc-net1")

	e.reconcile(t)

	if n := e.vpc.Calls["DeleteSubnet"]; n != 1 {
		t.Errorf("DeleteSubnet called %d times, want 1", n)
	}
	if e.finalizerPresent(t) {
		t.Error("finalizer still present, want removed")
	}
}

func TestDeleteLocalNet_OldClusterIDSubnetLeft(t *testing.T) {
	old := network.NetworkSubnetName("sno1", "", "net1")
	e := newTeardownEnv(t, map[string]string{annotations.SubnetID: "sub-1"})
	e.subnetNamed(old)

	e.reconcile(t)

	if n := e.vpc.Calls["DeleteSubnet"]; n != 0 {
		t.Errorf("DeleteSubnet called %d times, want 0", n)
	}
	want := "Normal SubnetLeft Left subnet `" + old + "`: this operator did not create it."
	if got := e.events(); len(got) != 1 || got[0] != want {
		t.Errorf("events = %q, want [%q]", got, want)
	}
}

func TestDeleteLocalNet_SubnetGoneRemovesFinalizer(t *testing.T) {
	e := newTeardownEnv(t, map[string]string{annotations.SubnetID: "sub-1"})
	e.vpc.GetSubnetFn = func(_ context.Context, _ string) (*vpc.Subnet, error) {
		return nil, errors.New("subnet not found")
	}

	e.reconcile(t)

	if n := e.vpc.Calls["DeleteSubnet"]; n != 0 {
		t.Errorf("DeleteSubnet called %d times, want 0", n)
	}
	if e.finalizerPresent(t) {
		t.Error("finalizer still present, want removed")
	}
}

func TestDeleteLocalNet_SubnetReadErrorRequeues(t *testing.T) {
	e := newTeardownEnv(t, map[string]string{annotations.SubnetID: "sub-1"})
	e.vpc.GetSubnetFn = func(_ context.Context, _ string) (*vpc.Subnet, error) {
		return nil, errors.New("500 internal server error")
	}

	res := e.reconcile(t)

	if res.RequeueAfter != 30*time.Second {
		t.Errorf("RequeueAfter = %v, want 30s", res.RequeueAfter)
	}
	if n := e.vpc.Calls["DeleteSubnet"]; n != 0 {
		t.Errorf("DeleteSubnet called %d times, want 0", n)
	}
	if !e.finalizerPresent(t) {
		t.Error("finalizer removed, want kept")
	}
}

func TestDeleteLocalNet_RYOEventNamesLeftAttachment(t *testing.T) {
	node := makeTestNode("bx2-metal-96x384")
	node.Name = "bm-node-1"
	node.Spec.ProviderID = "ibm://acct/eu-de/eu-de-1/server-1"
	e := newTeardownEnv(t, map[string]string{
		annotations.VLANAttachments: "bm-node-1:vla-1",
		annotations.VLANID:          "100",
	}, node)
	e.vpc.ListVLANAttachmentsFn = func(_ context.Context, _ string) ([]vpc.VLANAttachment, error) {
		return []vpc.VLANAttachment{{ID: "vla-1", Name: "team-b-vla", VLANID: 100}}, nil
	}

	e.reconcile(t)

	if n := e.vpc.Calls["DeleteVLANAttachment"]; n != 0 {
		t.Errorf("DeleteVLANAttachment called %d times, want 0", n)
	}
	want := "Normal VLANAttachmentLeft Left VLAN attachment `team-b-vla` on bare metal server `server-1`: this operator did not create it."
	if got := e.events(); len(got) != 1 || got[0] != want {
		t.Errorf("events = %q, want [%q]", got, want)
	}
	if e.finalizerPresent(t) {
		t.Error("finalizer still present, want removed")
	}
}
