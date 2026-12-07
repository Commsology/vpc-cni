package networkgateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

const gatewayFinalizer = "vpc.rovs.ibm.com/networkgateway-cleanup"

// attachHarness builds a ROVS-mode reconciler for a gateway whose router pod
// runs on podNode, against a platform that reports the given attachments.
func attachHarness(vng *v1alpha1.VPCNetworkGateway, podNode string, atts ...rovs.NetworkAttachment) (*Reconciler, *fakeROVS) {
	scheme := rovsTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, routerPod(vng, podNode)).WithStatusSubresource(vng).Build()
	fr := &fakeROVS{attachments: atts}
	return &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: fr,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}, fr
}

// Live failure on a managed cluster: the status write after a re-attach hit a
// conflict, so status kept the old worker. The next reconcile then detached
// from a worker the VNI had already left, and that detach failed forever.
// Status must never decide where the VNI is attached; the platform does.
func TestAttach_StatusWorkerStale_UsesRealAttachment(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "node-a" // stale
	r, fr := attachHarness(vng, "node-b", rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-b"})

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	if len(fr.detachCalls) != 0 {
		t.Errorf("DetachVNI called %+v, want none: the VNI is already on the pod's node", fr.detachCalls)
	}
	if len(fr.attachCalls) != 0 {
		t.Errorf("AttachVNI called %+v, want none", fr.attachCalls)
	}
	if !vng.Status.UplinkAttached || vng.Status.UplinkWorkerID != "node-b" {
		t.Errorf("status = attached %v worker %q, want true node-b", vng.Status.UplinkAttached, vng.Status.UplinkWorkerID)
	}
}

func TestAttach_ExistingAttachmentIsAdopted(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a") // status knows nothing
	r, fr := attachHarness(vng, "node-b", rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-b"})

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	if len(fr.attachCalls) != 0 {
		t.Errorf("AttachVNI called %+v, want none: the attachment already exists", fr.attachCalls)
	}
	if !vng.Status.UplinkAttached || vng.Status.UplinkWorkerID != "node-b" {
		t.Errorf("status = attached %v worker %q, want true node-b", vng.Status.UplinkAttached, vng.Status.UplinkWorkerID)
	}
}

func TestAttach_AttachedElsewhere_DetachesThatNodeThenAttaches(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	r, fr := attachHarness(vng, "node-b", rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-a"})

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	if len(fr.detachCalls) != 1 || fr.detachCalls[0].WorkerID != "node-a" {
		t.Errorf("detach calls = %+v, want one from node-a", fr.detachCalls)
	}
	if len(fr.attachCalls) != 1 || fr.attachCalls[0].WorkerID != "node-b" {
		t.Errorf("attach calls = %+v, want one to node-b", fr.attachCalls)
	}
	if vng.Status.UplinkWorkerID != "node-b" {
		t.Errorf("UplinkWorkerID = %q, want node-b", vng.Status.UplinkWorkerID)
	}
}

// Other VNIs on the platform must not be mistaken for ours.
func TestAttach_OtherVNIsAttachmentIsIgnored(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	r, fr := attachHarness(vng, "node-b", rovs.NetworkAttachment{VNIID: "vni-other", WorkerID: "node-b"})

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	if len(fr.attachCalls) != 1 || len(fr.detachCalls) != 0 {
		t.Errorf("attach %+v detach %+v, want one attach and no detach", fr.attachCalls, fr.detachCalls)
	}
}

// If the platform cannot be asked, guessing from status is what caused the
// outage. Fail and retry instead.
func TestAttach_ListErrorFailsWithoutGuessing(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "node-a"
	r, fr := attachHarness(vng, "node-b")
	fr.listErr = errors.New("containers API unavailable")

	if err := r.attachUplinkROVS(context.Background(), vng); err == nil {
		t.Fatal("expected an error when attachments cannot be listed")
	}
	if len(fr.attachCalls)+len(fr.detachCalls) != 0 {
		t.Errorf("no attach or detach may happen blind: attach %+v detach %+v", fr.attachCalls, fr.detachCalls)
	}
}

// A detach that finds nothing attached is the goal state, not a failure.
func TestAttach_DetachNotAttachedIsTolerated(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	r, fr := attachHarness(vng, "node-b", rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-a"})
	fr.detachErr = errors.New("virtual network interface is not attached to node node-a")

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	if len(fr.attachCalls) != 1 {
		t.Errorf("AttachVNI called %d times, want 1", len(fr.attachCalls))
	}
}

// deletingGateway returns a gateway being deleted, with the finalizer held.
func deletingGateway() *v1alpha1.VPCNetworkGateway {
	now := metav1.Now()
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Finalizers = []string{gatewayFinalizer}
	vng.DeletionTimestamp = &now
	return vng
}

func deleteHarness(t *testing.T, vng *v1alpha1.VPCNetworkGateway, atts ...rovs.NetworkAttachment) (*Reconciler, *fakeROVS, *vpc.MockClient, *[]string) {
	t.Helper()
	scheme := rovsTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng).WithStatusSubresource(vng).Build()
	fr := &fakeROVS{attachments: atts}
	var order []string
	mock := vpc.NewMockClient()
	mock.DeleteVNIFn = func(_ context.Context, id string) error {
		order = append(order, "DeleteVNI:"+id)
		if len(fr.detachCalls) > 0 {
			order = append(order, "(after detach)")
		}
		return nil
	}
	return &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc", VPCID: "vpc-123",
		Mode: rovs.ModeROVS, ROVS: fr, VPC: mock,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}, fr, mock, &order
}

func reconcileDeleteOnce(t *testing.T, r *Reconciler, vng *v1alpha1.VPCNetworkGateway) error {
	t.Helper()
	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: vng.Name, Namespace: vng.Namespace},
	})
	return err
}

func finalizerGone(t *testing.T, r *Reconciler, vng *v1alpha1.VPCNetworkGateway) bool {
	t.Helper()
	got := &v1alpha1.VPCNetworkGateway{}
	err := r.Get(context.Background(), types.NamespacedName{Name: vng.Name, Namespace: vng.Namespace}, got)
	if err != nil {
		return true // garbage-collected once the finalizer left
	}
	for _, f := range got.Finalizers {
		if f == gatewayFinalizer {
			return false
		}
	}
	return true
}

func TestDelete_StatusWorkerStale_DetachesRealWorker(t *testing.T) {
	vng := deletingGateway()
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "node-a" // stale
	r, fr, mock, order := deleteHarness(t, vng, rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-b"})

	if err := reconcileDeleteOnce(t, r, vng); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(fr.detachCalls) != 1 || fr.detachCalls[0].WorkerID != "node-b" {
		t.Errorf("detach calls = %+v, want one from node-b (where the VNI really is)", fr.detachCalls)
	}
	if mock.CallCount("DeleteVNI") != 1 || len(*order) != 2 || (*order)[1] != "(after detach)" {
		t.Errorf("DeleteVNI must run once, after the detach: %v", *order)
	}
	if !finalizerGone(t, r, vng) {
		t.Error("finalizer should be removed")
	}
}

func TestDelete_AttachedNowhere_SkipsDetach(t *testing.T) {
	vng := deletingGateway()
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "node-a"
	r, fr, mock, _ := deleteHarness(t, vng) // platform lists nothing

	if err := reconcileDeleteOnce(t, r, vng); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(fr.detachCalls) != 0 {
		t.Errorf("DetachVNI called %+v, want none: the VNI is attached nowhere", fr.detachCalls)
	}
	if mock.CallCount("DeleteVNI") != 1 {
		t.Errorf("DeleteVNI called %d times, want 1", mock.CallCount("DeleteVNI"))
	}
	if !finalizerGone(t, r, vng) {
		t.Error("finalizer should be removed")
	}
}

// The live outage: DetachVNI kept failing, so the finalizer never left and the
// namespace stayed Terminating. "Not attached" means the work is done.
func TestDetach_NotAttachedIsSuccess(t *testing.T) {
	vng := deletingGateway()
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "node-a"
	r, fr, mock, _ := deleteHarness(t, vng, rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-a"})
	fr.detachErr = errors.New("network interface is not attached to this node")

	if err := reconcileDeleteOnce(t, r, vng); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mock.CallCount("DeleteVNI") != 1 {
		t.Errorf("DeleteVNI called %d times, want 1", mock.CallCount("DeleteVNI"))
	}
	if !finalizerGone(t, r, vng) {
		t.Error("finalizer should be removed")
	}
}

// Any other detach failure must still block the VNI delete.
func TestDetach_OtherErrorBlocksDelete(t *testing.T) {
	vng := deletingGateway()
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "node-a"
	r, fr, mock, _ := deleteHarness(t, vng, rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-a"})
	fr.detachErr = errors.New("containers API 500")

	if err := reconcileDeleteOnce(t, r, vng); err == nil {
		t.Fatal("expected the detach error to be returned")
	}
	if mock.CallCount("DeleteVNI") != 0 {
		t.Error("DeleteVNI must not run while the VNI may still be attached")
	}
	if finalizerGone(t, r, vng) {
		t.Error("finalizer must stay")
	}
}

// ── Releasing what the spec no longer wants, and deleting only what is ours ──

// liveGateway is a RYO-mode gateway that already has its uplink VNI.
func liveGateway(uplink *v1alpha1.UplinkSpec) *v1alpha1.VPCNetworkGateway {
	vng := makeVNG("gw", "default", uplink)
	vng.Status.UplinkVNIID = "vni-1"
	vng.Status.UplinkIP = "10.240.1.5"
	vng.Status.UplinkMAC = "fa:16:3e:00:00:01"
	return vng
}

func lifecycleHarness(vng *v1alpha1.VPCNetworkGateway, mock *vpc.MockClient) *Reconciler {
	scheme := newTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng).WithStatusSubresource(vng).Build()
	return &Reconciler{
		NetworkResolver: stubResolver("subnet-1"),
		Client:          cl, Scheme: scheme, VPC: mock,
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
	}
}

func getGateway(t *testing.T, r *Reconciler, name string) *v1alpha1.VPCNetworkGateway {
	t.Helper()
	got := &v1alpha1.VPCNetworkGateway{}
	if err := r.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, got); err != nil {
		t.Fatalf("get gateway: %v", err)
	}
	return got
}

func getGatewayIn(t *testing.T, r *Reconciler, ns, name string) *v1alpha1.VPCNetworkGateway {
	t.Helper()
	got := &v1alpha1.VPCNetworkGateway{}
	if err := r.Get(context.Background(), types.NamespacedName{Name: name, Namespace: ns}, got); err != nil {
		t.Fatalf("get gateway: %v", err)
	}
	return got
}

func reconcileGW(t *testing.T, r *Reconciler, name string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: name, Namespace: "default"},
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

// ownedFIP answers GetFloatingIP with a floating IP carrying the name this
// operator generates for the gateway, bound to target.
func ownedFIP(id, ns, gw, target string) func(context.Context, string) (*vpc.FloatingIP, error) {
	return func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Name: network.VPCName("cluster-abc", "ng-fip", ns, gw), Target: target}, nil
	}
}

func TestReconcile_FloatingIPDisabled_ReleasesOnce(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net", FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: false}})
	vng.Status.FloatingIPID = "fip-1"
	vng.Status.FloatingIP = "52.116.1.1"
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = ownedFIP("fip-1", "default", "gw", "vni-1")
	mock.DeleteFloatingIPFn = func(context.Context, string) error { return nil }
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if n := mock.CallCount("DeleteFloatingIP"); n != 1 {
		t.Fatalf("DeleteFloatingIP called %d times, want 1", n)
	}
	got := getGateway(t, r, "gw")
	if got.Status.FloatingIPID != "" || got.Status.FloatingIP != "" {
		t.Errorf("status still holds the floating IP: %q %q", got.Status.FloatingIPID, got.Status.FloatingIP)
	}

	reconcileGW(t, r, "gw")
	if n := mock.CallCount("DeleteFloatingIP"); n != 1 {
		t.Errorf("second reconcile called DeleteFloatingIP again (%d total)", n)
	}
}

// If the status write is lost after the release, the retry finds the floating
// IP gone. That must clear status, not fail forever.
func TestReconcile_FloatingIPDisabled_AlreadyGoneClearsStatus(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.FloatingIPID = "fip-1"
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return nil, errors.New("floating IP fip-1 not found (404)")
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if n := mock.CallCount("DeleteFloatingIP"); n != 0 {
		t.Errorf("DeleteFloatingIP called %d times for a floating IP that is gone", n)
	}
	if got := getGateway(t, r, "gw"); got.Status.FloatingIPID != "" {
		t.Errorf("FloatingIPID = %q, want cleared", got.Status.FloatingIPID)
	}
}

func TestReconcile_PARDisabled_ReleasesPARAndIngressTable(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.PublicAddressRangeID = "par-1"
	vng.Status.PublicAddressRangeCIDR = "52.116.10.0/32"
	vng.Status.IngressRoutingTableID = "rt-ing"
	mock := vpc.NewMockClient()
	var deletedRT, deletedPAR []string
	mock.DeleteRoutingTableFn = func(_ context.Context, _, id string) error { deletedRT = append(deletedRT, id); return nil }
	mock.DeletePublicAddressRangeFn = func(_ context.Context, id string) error { deletedPAR = append(deletedPAR, id); return nil }
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if len(deletedRT) != 1 || deletedRT[0] != "rt-ing" {
		t.Errorf("deleted routing tables = %v, want [rt-ing]", deletedRT)
	}
	if len(deletedPAR) != 1 || deletedPAR[0] != "par-1" {
		t.Errorf("deleted PARs = %v, want [par-1]", deletedPAR)
	}
	got := getGateway(t, r, "gw")
	if got.Status.PublicAddressRangeID != "" || got.Status.PublicAddressRangeCIDR != "" || got.Status.IngressRoutingTableID != "" {
		t.Errorf("status still holds PAR state: %+v", got.Status)
	}
}

func TestReconcile_PARDisabled_AdoptedPARIsLeftAlone(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.PublicAddressRangeID = "par-ext"
	vng.Status.PublicAddressRangeCIDR = "52.116.10.0/32"
	vng.Status.PublicAddressRangeAdopted = true
	vng.Status.IngressRoutingTableID = "rt-ing"
	mock := vpc.NewMockClient()
	mock.DeleteRoutingTableFn = func(context.Context, string, string) error { return nil }
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if n := mock.CallCount("DeletePublicAddressRange"); n != 0 {
		t.Errorf("DeletePublicAddressRange called %d times for an adopted PAR, want 0", n)
	}
	if got := getGateway(t, r, "gw"); got.Status.PublicAddressRangeID != "" {
		t.Errorf("PublicAddressRangeID = %q, want released from status", got.Status.PublicAddressRangeID)
	}
}

func TestReconcile_UplinkNetworkChanged_RecreatesVNI(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net", FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true}})
	vng.Status.FloatingIPID = "fip-old"
	vng.Status.UplinkNetwork = "old-net/" // the VNI was created for another network
	mock := vpc.NewMockClient()
	var order []string
	mock.GetFloatingIPFn = ownedFIP("fip-old", "default", "gw", "vni-1")
	mock.DeleteFloatingIPFn = func(_ context.Context, id string) error { order = append(order, "DeleteFIP:"+id); return nil }
	mock.DeleteVNIFn = func(_ context.Context, id string) error { order = append(order, "DeleteVNI:"+id); return nil }
	mock.CreateVNIFn = func(_ context.Context, o vpc.CreateVNIOptions) (*vpc.VNI, error) {
		order = append(order, "CreateVNI:"+o.SubnetID)
		return &vpc.VNI{ID: "vni-2", MACAddress: "fa:16:3e:00:00:02", PrimaryIP: vpc.ReservedIP{Address: "10.240.9.9"}}, nil
	}
	mock.CreateFloatingIPFn = func(_ context.Context, o vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		order = append(order, "CreateFIP:"+o.VNIID)
		return &vpc.FloatingIP{ID: "fip-new", Address: "52.116.1.2"}, nil
	}
	r := lifecycleHarness(vng, mock) // resolver now says subnet-1

	reconcileGW(t, r, "gw")
	want := []string{"DeleteFIP:fip-old", "DeleteVNI:vni-1", "CreateVNI:subnet-1", "CreateFIP:vni-2"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Errorf("calls = %v, want %v", order, want)
	}
	got := getGateway(t, r, "gw")
	if got.Status.UplinkVNIID != "vni-2" || got.Status.FloatingIPID != "fip-new" {
		t.Errorf("status VNI %q FIP %q, want vni-2 / fip-new", got.Status.UplinkVNIID, got.Status.FloatingIPID)
	}
}

func TestReconcile_UplinkNetworkUnchanged_KeepsVNI(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.UplinkNetwork = "uplink-net/"
	mock := vpc.NewMockClient()
	mock.GetVNIFn = func(context.Context, string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-1", SubnetID: "subnet-1", PrimaryIP: vpc.ReservedIP{Address: "10.240.1.5"}}, nil
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if mock.CallCount("DeleteVNI") != 0 || mock.CallCount("CreateVNI") != 0 {
		t.Error("VNI in the right subnet must be left alone")
	}
}

// A resolver that returns a different subnet for an unchanged spec (a network
// annotation being rewritten, a transient read) must not tear anything down.
func TestReconcile_ResolverSubnetFlip_DoesNotRecreate(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.UplinkNetwork = "uplink-net/"
	mock := vpc.NewMockClient()
	mock.GetVNIFn = func(context.Context, string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-1", SubnetID: "subnet-other", PrimaryIP: vpc.ReservedIP{Address: "10.240.1.5"}}, nil
	}
	r := lifecycleHarness(vng, mock) // resolver says subnet-1

	reconcileGW(t, r, "gw")
	if mock.CallCount("DeleteVNI") != 0 || mock.CallCount("CreateVNI") != 0 {
		t.Error("an unchanged spec must never recreate the VNI")
	}
}

// Status written before the network was recorded takes the current spec as its
// baseline instead of being torn down.
func TestReconcile_UplinkNetworkUnrecorded_RecordsAndKeeps(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net", Namespace: "ns1"})
	mock := vpc.NewMockClient()
	mock.GetVNIFn = func(context.Context, string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-1", SubnetID: "subnet-old", PrimaryIP: vpc.ReservedIP{Address: "10.240.1.5"}}, nil
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if mock.CallCount("DeleteVNI") != 0 {
		t.Error("an unrecorded network must not trigger a recreate")
	}
	if got := getGateway(t, r, "gw"); got.Status.UplinkNetwork != "uplink-net/ns1" {
		t.Errorf("UplinkNetwork = %q, want uplink-net/ns1", got.Status.UplinkNetwork)
	}
}

func TestReconcile_UplinkVNIGone_Recreates(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.UplinkNetwork = "uplink-net/"
	mock := vpc.NewMockClient()
	mock.GetVNIFn = func(context.Context, string) (*vpc.VNI, error) { return nil, errors.New("vni not found (404)") }
	mock.DeleteVNIFn = func(context.Context, string) error { return errors.New("vni not found (404)") }
	mock.CreateVNIFn = func(context.Context, vpc.CreateVNIOptions) (*vpc.VNI, error) {
		return &vpc.VNI{ID: "vni-2", PrimaryIP: vpc.ReservedIP{Address: "10.240.9.9"}}, nil
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if got := getGateway(t, r, "gw"); got.Status.UplinkVNIID != "vni-2" {
		t.Errorf("UplinkVNIID = %q, want vni-2", got.Status.UplinkVNIID)
	}
}

func TestDelete_AdoptedFloatingIPIsUnboundNotDeleted(t *testing.T) {
	vng := deletingGateway()
	vng.Status.UplinkAttached = false
	vng.Status.FloatingIPID = "fip-ext"
	vng.Status.FloatingIPAdopted = true
	r, _, mock, _ := deleteHarness(t, vng)
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-ext", Name: "customers-own-ip", Target: "vni-1"}, nil
	}
	var unbind []vpc.UpdateFloatingIPOptions
	mock.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		unbind = append(unbind, o)
		return &vpc.FloatingIP{ID: id}, nil
	}

	if err := reconcileDeleteOnce(t, r, vng); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if mock.CallCount("DeleteFloatingIP") != 0 {
		t.Error("an adopted floating IP must not be deleted")
	}
	if len(unbind) != 1 || unbind[0].TargetID != "" {
		t.Errorf("UpdateFloatingIP calls = %+v, want one unbind (empty target)", unbind)
	}
	if !finalizerGone(t, r, vng) {
		t.Error("finalizer should be removed")
	}
}

func TestDelete_RouteNotOursIsKept(t *testing.T) {
	vng := deletingGateway()
	vng.Status.VPCRouteIDs = []string{"route-ours", "route-theirs"}
	r, _, mock, _ := deleteHarness(t, vng)
	ours := network.VPCName("cluster-abc", "ng-route", "team-a", "gw/10.0.0.0/8")
	mock.ListRoutingTablesFn = defaultRoutingTableMock(t)
	mock.ListRoutesFn = func(context.Context, string, string) ([]vpc.Route, error) {
		return []vpc.Route{
			{ID: "route-ours", Name: ours, Destination: "10.0.0.0/8"},
			{ID: "route-theirs", Name: "someone-elses-route", Destination: "10.0.0.0/8"},
		}, nil
	}
	var deleted []string
	mock.DeleteRouteFn = func(_ context.Context, _, _, id string) error { deleted = append(deleted, id); return nil }

	if err := reconcileDeleteOnce(t, r, vng); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != "route-ours" {
		t.Errorf("deleted routes = %v, want only [route-ours]", deleted)
	}
}

func TestPARLookupErrorDoesNotCreate(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net",
		PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, PrefixLength: 32}})
	mock := vpc.NewMockClient()
	mock.ListPublicAddressRangesFn = func(context.Context, string) ([]vpc.PublicAddressRange, error) {
		return nil, errors.New("VPC API unavailable")
	}
	r := lifecycleHarness(vng, mock)

	_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}})
	if n := mock.CallCount("CreatePublicAddressRange"); n != 0 {
		t.Errorf("CreatePublicAddressRange called %d times after a failed lookup, want 0", n)
	}
	if got := getGateway(t, r, "gw"); got.Status.Phase != "Error" {
		t.Errorf("phase = %q, want Error", got.Status.Phase)
	}
}

func TestAdoptFloatingIP_BoundElsewhereIsConflict(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true, ID: "fip-ext"}})
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-ext", Address: "52.116.1.9", Target: "vni-someone-else"}, nil
	}
	r := lifecycleHarness(vng, mock)

	_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}})
	if n := mock.CallCount("UpdateFloatingIP"); n != 0 {
		t.Errorf("UpdateFloatingIP called %d times on a floating IP bound elsewhere, want 0", n)
	}
	got := getGateway(t, r, "gw")
	if got.Status.Phase != "Error" || got.Status.FloatingIPID != "" {
		t.Errorf("phase %q FIP %q, want Error and nothing adopted", got.Status.Phase, got.Status.FloatingIPID)
	}
}

func TestAdoptFloatingIP_UnboundIsAdoptedAndFlagged(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true, ID: "fip-ext"}})
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-ext", Address: "52.116.1.9"}, nil
	}
	mock.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Address: "52.116.1.9", Target: o.TargetID}, nil
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	got := getGateway(t, r, "gw")
	if got.Status.FloatingIPID != "fip-ext" || !got.Status.FloatingIPAdopted {
		t.Errorf("FIP %q adopted %v, want fip-ext / true", got.Status.FloatingIPID, got.Status.FloatingIPAdopted)
	}
}

func TestAdoptPAR_IsFlagged(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net",
		PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, ID: "par-ext"}})
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = func(context.Context, string) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: "par-ext", CIDR: "52.116.10.0/32"}, nil
	}
	mock.ListRoutingTablesFn = func(context.Context, string) ([]vpc.RoutingTable, error) { return nil, nil }
	mock.CreateRoutingTableFn = func(context.Context, string, vpc.CreateRoutingTableOptions) (*vpc.RoutingTable, error) {
		return &vpc.RoutingTable{ID: "rt-ing", RouteInternetIngress: true}, nil
	}
	mock.ListRoutesFn = emptyRouteListMock()
	mock.CreateRouteFn = func(context.Context, string, string, vpc.CreateRouteOptions) (*vpc.Route, error) {
		return &vpc.Route{ID: "r-1"}, nil
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if got := getGateway(t, r, "gw"); !got.Status.PublicAddressRangeAdopted {
		t.Error("PublicAddressRangeAdopted should be true for a PAR taken from spec.id")
	}
}

// Status can name a floating IP that is not ours (a spec toggled, a stale id).
// Deleting it would destroy someone else's address.
func TestRelease_FIPNotNamedByUs_IsUnboundNotDeleted(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.FloatingIPID = "fip-1"
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-1", Name: "somebody-elses", Target: "vni-1"}, nil
	}
	mock.UpdateFloatingIPFn = func(_ context.Context, id string, _ vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id}, nil
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if mock.CallCount("DeleteFloatingIP") != 0 {
		t.Error("a floating IP we did not name must not be deleted")
	}
	if mock.CallCount("UpdateFloatingIP") != 1 {
		t.Errorf("UpdateFloatingIP called %d times, want 1 unbind", mock.CallCount("UpdateFloatingIP"))
	}
}

// If the floating IP now serves another target, unbinding would break it.
func TestRelease_AdoptedFIPBoundElsewhere_OnlyClearsStatus(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net"})
	vng.Status.FloatingIPID = "fip-ext"
	vng.Status.FloatingIPAdopted = true
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-ext", Target: "vni-someone-else"}, nil
	}
	r := lifecycleHarness(vng, mock)

	reconcileGW(t, r, "gw")
	if mock.CallCount("UpdateFloatingIP")+mock.CallCount("DeleteFloatingIP") != 0 {
		t.Error("a floating IP bound to another target must be left alone")
	}
	if got := getGateway(t, r, "gw"); got.Status.FloatingIPID != "" {
		t.Errorf("FloatingIPID = %q, want cleared", got.Status.FloatingIPID)
	}
}

// ── detach error classes ──

func TestIsAlreadyDetached(t *testing.T) {
	for msg, want := range map[string]bool{
		"virtual network interface is not attached to node n1": true,
		"network attachment not found":                         true,
		"Virtual Network Interface vni-1 not found":            true,
		"worker not found":                                     false,
		"cluster abc not found":                                false,
		"containers API 500":                                   false,
		"The network interface may have been left in a partially attached, inconsistent state. Retry the detach operation": false,
	} {
		if got := isAlreadyDetached(errors.New(msg)); got != want {
			t.Errorf("isAlreadyDetached(%q) = %v, want %v", msg, got, want)
		}
	}
}

const partialAttachMsg = "The network interface may have been left in a partially attached, inconsistent state. consumer_visible_target can't be set when it has a target already. Retry the detach operation"

func reconcileDeleteResult(t *testing.T, r *Reconciler, vng *v1alpha1.VPCNetworkGateway) (ctrl.Result, error) {
	t.Helper()
	return r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: vng.Name, Namespace: vng.Namespace},
	})
}

// The platform's half-attached answer is never success: the VNI really is
// still bound, and deleting it would fail "in use".
func TestDetach_HalfAttachedStaysAnErrorWithClearMessage(t *testing.T) {
	vng := deletingGateway()
	r, fr, mock, _ := deleteHarness(t, vng, rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-a"})
	fr.detachErr = errors.New(partialAttachMsg)

	res, err := reconcileDeleteResult(t, r, vng)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.RequeueAfter != 60*time.Second {
		t.Errorf("RequeueAfter = %v, want 60s", res.RequeueAfter)
	}
	if mock.CallCount("DeleteVNI") != 0 {
		t.Error("DeleteVNI must not run while the VNI is half-attached")
	}
	if finalizerGone(t, r, vng) {
		t.Error("finalizer must stay")
	}
	got := getGatewayIn(t, r, "team-a", "gw")
	if !strings.Contains(got.Status.Message, "half-attached") {
		t.Errorf("status message %q should say the VNI is half-attached", got.Status.Message)
	}
}

// ListAttachments may not show a half-attached VNI at all, so detach is
// skipped and the VPC refuses the delete.
func TestDelete_VNIInUseKeepsFinalizerWithClearMessage(t *testing.T) {
	vng := deletingGateway()
	r, _, mock, _ := deleteHarness(t, vng) // platform lists nothing
	mock.DeleteVNIFn = func(context.Context, string) error {
		return errors.New("virtual network interface vni-1 is in use by an attachment")
	}

	res, err := reconcileDeleteResult(t, r, vng)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.RequeueAfter != 60*time.Second {
		t.Errorf("RequeueAfter = %v, want 60s", res.RequeueAfter)
	}
	if finalizerGone(t, r, vng) {
		t.Error("finalizer must stay while the VNI is in use")
	}
	if got := getGatewayIn(t, r, "team-a", "gw"); !strings.Contains(got.Status.Message, "half-attached") {
		t.Errorf("status message %q should explain the VNI is still attached", got.Status.Message)
	}
}

func TestAttach_HalfAttachedDetachIsClassified(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	r, fr := attachHarness(vng, "node-b", rovs.NetworkAttachment{VNIID: "vni-1", WorkerID: "node-a"})
	fr.detachErr = errors.New(partialAttachMsg)

	err := r.attachUplinkROVS(context.Background(), vng)
	if err == nil || !isHalfAttached(err) {
		t.Fatalf("err = %v, want a half-attached error", err)
	}
	if !strings.Contains(err.Error(), "half-attached") {
		t.Errorf("error %q should be clear about the state", err)
	}
	if len(fr.attachCalls) != 0 {
		t.Error("must not attach while the old binding is half-detached")
	}
}

// ── status persistence ──

func TestAttach_StatusConflictIsRetriedOnce(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	scheme := rovsTestScheme()
	conflicts := 1
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, routerPod(vng, "node-b")).WithStatusSubresource(vng).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				if g, ok := obj.(*v1alpha1.VPCNetworkGateway); ok && g.Status.UplinkWorkerID == "node-b" && conflicts > 0 {
					conflicts--
					return apierrors.NewConflict(schema.GroupResource{Resource: "vpcnetworkgateways"}, obj.GetName(), errors.New("object has been modified"))
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
		}).Build()
	fr := &fakeROVS{}
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: fr,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	stored := &v1alpha1.VPCNetworkGateway{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "gw", Namespace: "team-a"}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status.UplinkWorkerID != "node-b" {
		t.Errorf("stored UplinkWorkerID = %q, want node-b (conflict not retried)", stored.Status.UplinkWorkerID)
	}
}

// ── reference checks on a live gateway ──

// A CUDN that does not yet serve the gateway's namespace refuses it; once its
// network attachment appears, the next requeue builds the gateway.
func TestReconcile_NADAppearsLaterGatewayRecovers(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	r := refHarness(vng, vpc.NewMockClient(), cudnObject("app-net", "team-a"), namespaceObject("team-a"))

	res := reconcileIn(t, r, "team-a", "gw")
	if got := getGatewayIn(t, r, "team-a", "gw"); got.Status.Phase != "Error" {
		t.Fatalf("first pass phase = %q, want Error", got.Status.Phase)
	}
	if res.RequeueAfter != 60*time.Second {
		t.Errorf("first pass RequeueAfter = %v, want 60s", res.RequeueAfter)
	}
	if podExists(t, r, vng) {
		t.Fatal("no router pod may exist before the network is available")
	}

	if err := r.Create(context.Background(), ownedNAD("team-a", "app-net", "ClusterUserDefinedNetwork", "uid-cudn-app-net")); err != nil {
		t.Fatalf("create NAD: %v", err)
	}
	reconcileIn(t, r, "team-a", "gw")
	if !podExists(t, r, vng) {
		t.Error("second pass should create the router pod once the network attachment exists")
	}
}

// A running gateway whose spec now breaks a rule is reported, not torn down:
// its pod, routes, VNI, floating IP and finalizer all stay.
func TestReconcile_RunningGatewayBreakingNewRuleKeepsPodAndRoutes(t *testing.T) {
	vng := liveGateway(&v1alpha1.UplinkSpec{
		Network:          "uplink-net",
		SecurityGroupIDs: []string{"sg-elsewhere"},
		FloatingIP:       &v1alpha1.GatewayFloatingIP{Enabled: true},
		VPCRoutes:        []v1alpha1.VPCRouteSpec{{Destination: "10.0.0.0/8"}},
	})
	vng.Finalizers = []string{gatewayFinalizer}
	vng.Status.FloatingIPID = "fip-1"
	vng.Status.FloatingIP = "52.116.1.9"
	vng.Status.VPCRouteIDs = []string{"route-1"}
	vng.Status.Phase = "Ready"
	mock := vpc.NewMockClient()
	mock.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		return &vpc.SecurityGroup{ID: id, VPCID: "vpc-other"}, nil
	}
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), routerPod(vng, "worker-1"))...)

	reconcileIn(t, r, "default", "gw")
	got := getGateway(t, r, "gw")
	if got.Status.Phase != "Error" || readyReason(got) != "RefusedReference" {
		t.Errorf("phase %q reason %q, want Error / RefusedReference", got.Status.Phase, readyReason(got))
	}
	if !podExists(t, r, vng) {
		t.Error("the running router pod must be kept")
	}
	for _, call := range []string{"DeleteRoute", "DeleteVNI", "DeleteFloatingIP", "DeleteRoutingTable", "UpdateFloatingIP"} {
		if mock.Calls[call] != 0 {
			t.Errorf("%s called %d times, want 0", call, mock.Calls[call])
		}
	}
	if len(got.Finalizers) != 1 || got.Finalizers[0] != gatewayFinalizer {
		t.Errorf("finalizers = %v, want [%s]", got.Finalizers, gatewayFinalizer)
	}
	if got.Status.UplinkVNIID != "vni-1" || got.Status.FloatingIPID != "fip-1" || len(got.Status.VPCRouteIDs) != 1 {
		t.Errorf("status lost its resources: VNI %q FIP %q routes %v", got.Status.UplinkVNIID, got.Status.FloatingIPID, got.Status.VPCRouteIDs)
	}
}

// The gateways the live e2e suite applies must still
// pass: own-namespace CUDNs with their NADs, and a CLI security group in the VPC.
func TestReconcile_E2EShapesPass(t *testing.T) {
	gw := func(ns, name string, uplink *v1alpha1.UplinkSpec, nets ...string) *v1alpha1.VPCNetworkGateway {
		vng := makeVNG(name, ns, uplink)
		vng.Spec.Networks = nil
		for _, n := range nets {
			vng.Spec.Networks = append(vng.Spec.Networks, v1alpha1.NetworkAttachment{Name: n, Kind: "ClusterUserDefinedNetwork", Address: "10.99.0.1/24"})
		}
		return vng
	}
	cases := []*v1alpha1.VPCNetworkGateway{
		gw("nrt-e2e-t2", "nrt-e2e-t2-gw", &v1alpha1.UplinkSpec{Network: "nrt-e2e-t2-vlan311", Namespace: "nrt-e2e-t2",
			FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true}}, "nrt-e2e-t2-l2"),
		gw("nrt-e2e-t7", "nrt-e2e-t7-gw", &v1alpha1.UplinkSpec{Network: "nrt-e2e-t7-vlan312", Namespace: "nrt-e2e-t7",
			SecurityGroupIDs:   []string{"r010-t7-sg"},
			PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, PrefixLength: 29}}, "nrt-e2e-t7-l2"),
		gw("nrt-e2e-t10", "nrt-e2e-t10-router", nil, "nrt-e2e-t10-red", "nrt-e2e-t10-blue"),
	}
	for _, vng := range cases {
		t.Run(vng.Name, func(t *testing.T) {
			mock := vpc.NewMockClient()
			mock.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
				return &vpc.SecurityGroup{ID: id, VPCID: "vpc-123"}, nil
			}
			nads := []client.Object{namespaceObject(vng.Namespace)}
			for _, n := range vng.Spec.Networks {
				nads = append(nads, cudnServing(vng.Namespace, n.Name)...)
			}
			if vng.Spec.Uplink != nil {
				nads = append(nads, cudnServing(vng.Namespace, vng.Spec.Uplink.Network)...)
			}
			r := refHarness(vng, mock, nads...)
			if err := r.checkReferences(context.Background(), vng); err != nil {
				t.Errorf("checkReferences = %v, want nil", err)
			}
		})
	}
}

// Live failure (issue #140, run 2): a member's worker was hard reset and its
// replacement pod landed elsewhere. The platform listed no attachment, so no
// detach ran, and AttachVNI was refused with "Retry the detach" on every pass,
// leaving the gateway in Error until a person ran the detach by hand.
func TestAttach_PartialRefusalDetachesTheOldWorkerAndRetries(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "node-dead"
	r, fr := attachHarness(vng, "node-b") // the platform lists nothing
	fr.attachErr = errors.New(partialAttachMsg)

	err := r.attachUplinkROVS(context.Background(), vng)
	if err == nil || !isHalfAttached(err) {
		t.Fatalf("err = %v, want a half-attached error so the pass is retried", err)
	}
	detached := map[string]bool{}
	for _, d := range fr.detachCalls {
		detached[d.WorkerID] = true
	}
	if !detached["node-dead"] {
		t.Errorf("detach calls %+v: the worker the VNI was last bound to must be detached", fr.detachCalls)
	}
}

// The refusal can also come from a half-made binding on the target node itself.
func TestAttach_PartialRefusalAlsoDetachesTheTargetNode(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Status.UplinkWorkerID = "node-dead"
	r, fr := attachHarness(vng, "node-b")
	fr.attachErr = errors.New(partialAttachMsg)
	_ = r.attachUplinkROVS(context.Background(), vng)
	found := false
	for _, d := range fr.detachCalls {
		found = found || d.WorkerID == "node-b"
	}
	if !found {
		t.Errorf("detach calls %+v: the target node must be detached too", fr.detachCalls)
	}
}

// After the stray binding is cleared the next pass attaches normally.
func TestAttach_AfterTheStrayBindingIsClearedItAttaches(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Status.UplinkWorkerID = "node-dead"
	r, fr := attachHarness(vng, "node-b")
	fr.attachErr = errors.New(partialAttachMsg)
	_ = r.attachUplinkROVS(context.Background(), vng)

	fr.attachErr = nil
	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if !vng.Status.UplinkAttached || vng.Status.UplinkWorkerID != "node-b" {
		t.Errorf("status = attached %v worker %q, want true node-b", vng.Status.UplinkAttached, vng.Status.UplinkWorkerID)
	}
}

// A refusal that is not about a partial binding stays a plain error.
func TestAttach_OtherRefusalIsNotHalfAttached(t *testing.T) {
	vng := gatewayWithUplinkVNI("gw", "team-a")
	r, fr := attachHarness(vng, "node-b")
	fr.attachErr = errors.New("containers API 500")
	err := r.attachUplinkROVS(context.Background(), vng)
	if err == nil || isHalfAttached(err) {
		t.Fatalf("err = %v, want a plain error", err)
	}
	if len(fr.detachCalls) != 0 {
		t.Errorf("detach calls %+v, want none", fr.detachCalls)
	}
}

// Live failure (issue #140, run 2): DeleteVNI answered "attached with a target",
// which was not recognised as "in use", so teardown hung on a plain error.
func TestIsVNIInUseError_AttachedWithATarget(t *testing.T) {
	if !isVNIInUseError(errors.New("virtual network interface vni-1 is attached with a target")) {
		t.Error("an 'attached with a target' refusal means the VNI is still bound")
	}
}

// Teardown clears a binding the platform no longer lists but status remembers,
// once DeleteVNI shows the VNI is still bound.
func TestDelete_ClearsTheRecordedWorkerWhenThePlatformListsNothing(t *testing.T) {
	vng := deletingGateway()
	vng.Status.UplinkWorkerID = "node-dead"
	r, fr, mock, _ := deleteHarness(t, vng) // platform lists nothing
	mock.DeleteVNIFn = func(context.Context, string) error {
		return errors.New("virtual network interface vni-1 is attached with a target")
	}
	res, _ := reconcileDeleteResult(t, r, vng)
	if res.RequeueAfter != 60*time.Second || finalizerGone(t, r, vng) {
		t.Errorf("requeue %v finalizer gone %v: teardown must hold and retry", res.RequeueAfter, finalizerGone(t, r, vng))
	}
	found := false
	for _, d := range fr.detachCalls {
		found = found || d.WorkerID == "node-dead"
	}
	if !found {
		t.Errorf("detach calls %+v: the recorded worker must be detached when DeleteVNI says the VNI is still bound", fr.detachCalls)
	}
}
