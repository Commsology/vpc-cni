package networkgateway

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"
)

// fakeROVS records attach/detach calls so tests assert on real behaviour
// rather than on a mock's own bookkeeping.
type fakeROVS struct {
	attachCalls []rovs.AttachOptions
	detachCalls []rovs.DetachOptions
	attachErr   error
	// attachments is what the platform reports; tests set it to the real
	// attachment state, which may disagree with the gateway's status.
	attachments []rovs.NetworkAttachment
	listErr     error
	detachErr   error
}

func (f *fakeROVS) ListAttachments(context.Context, string) ([]rovs.NetworkAttachment, error) {
	return f.attachments, f.listErr
}

func (f *fakeROVS) ListAttachmentsByWorker(context.Context, string) ([]rovs.NetworkAttachment, error) {
	return nil, nil
}

func (f *fakeROVS) AttachVNI(_ context.Context, o rovs.AttachOptions) (*rovs.NetworkAttachment, error) {
	f.attachCalls = append(f.attachCalls, o)
	if f.attachErr != nil {
		return nil, f.attachErr
	}
	return &rovs.NetworkAttachment{WorkerID: o.WorkerID, VLANID: o.VLANID}, nil
}

func (f *fakeROVS) DetachVNI(_ context.Context, o rovs.DetachOptions) error {
	f.detachCalls = append(f.detachCalls, o)
	return f.detachErr
}

func (f *fakeROVS) IsAvailable(context.Context) bool { return true }

func rovsTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1alpha1.AddToScheme(s)
	return s
}

// stubResolverVLAN resolves any network to a fixed subnet and VLAN. The
// existing stubResolver sets no VLAN, which is the field the attach depends on.
func stubResolverVLAN(subnetID string, vlanID int64) func(context.Context, string, string) (network.ResolvedNetwork, error) {
	return func(context.Context, string, string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{
			Topology: "LocalNet", SubnetID: subnetID, VLANID: vlanID, VPCID: "vpc-1",
		}, nil
	}
}

// gatewayWithUplinkVNI returns a gateway whose uplink VNI already exists, which
// is the state reached just before the attach step.
func gatewayWithUplinkVNI(name, namespace string) *v1alpha1.VPCNetworkGateway {
	return &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: v1alpha1.VPCNetworkGatewaySpec{
			Uplink: &v1alpha1.UplinkSpec{Network: "vlan311", Namespace: namespace},
			Networks: []v1alpha1.NetworkAttachment{{
				Name: "l2", Kind: "ClusterUserDefinedNetwork", Address: "10.99.0.1/24",
			}},
		},
		Status: v1alpha1.VPCNetworkGatewayStatus{
			UplinkVNIID: "vni-1",
			UplinkIP:    "172.22.194.4",
		},
	}
}

// routerPod returns the gateway's router pod scheduled onto nodeName.
func routerPod(vng *v1alpha1.VPCNetworkGateway, nodeName string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: vngPodName(vng), Namespace: vng.Namespace},
		Spec:       corev1.PodSpec{NodeName: nodeName},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// In ROVS mode the VPC VLAN-attachment resource does not exist; the VLAN
// binding is carried by the containers API. Without this call the uplink VNI is
// attached to no worker and no traffic reaches the gateway at all.
func TestAttachUplinkROVS_AttachesToThePodsWorker(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a")
	pod := routerPod(vng, "worker-2")

	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, pod).WithStatusSubresource(vng).Build()
	fr := &fakeROVS{}

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: fr,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}

	if len(fr.attachCalls) != 1 {
		t.Fatalf("AttachVNI called %d times, want 1", len(fr.attachCalls))
	}
	got := fr.attachCalls[0]
	if got.WorkerID != "worker-2" {
		t.Errorf("WorkerID = %q, want worker-2 (the node running the router pod)", got.WorkerID)
	}
	if got.ClusterID != "" {
		t.Errorf("ClusterID = %q, want empty — a floating attach can bind a different worker than the pod", got.ClusterID)
	}
	if got.VNIID != "vni-1" {
		t.Errorf("VNIID = %q, want vni-1", got.VNIID)
	}
	if got.VLANID != 311 {
		t.Errorf("VLANID = %d, want 311", got.VLANID)
	}
	if !vng.Status.UplinkAttached || vng.Status.UplinkWorkerID != "worker-2" {
		t.Errorf("status not recorded: attached=%v worker=%q", vng.Status.UplinkAttached, vng.Status.UplinkWorkerID)
	}
}

// Attaching before the pod has a node would pin the VNI to the wrong worker.
func TestAttachUplinkROVS_WaitsForPodScheduling(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a")
	pod := routerPod(vng, "") // not yet scheduled

	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, pod).WithStatusSubresource(vng).Build()
	fr := &fakeROVS{}

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: fr,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	if len(fr.attachCalls) != 0 {
		t.Errorf("AttachVNI called %d times before scheduling, want 0", len(fr.attachCalls))
	}
	if vng.Status.UplinkAttached {
		t.Error("UplinkAttached must stay false until the VNI is really attached")
	}
}

// RYO owns its bare metal servers and uses a VPC VLAN attachment instead.
func TestAttachUplinkROVS_NoOpInUnmanagedMode(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a")
	pod := routerPod(vng, "worker-2")

	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, pod).WithStatusSubresource(vng).Build()
	fr := &fakeROVS{}

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeUnmanaged, ROVS: fr,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}
	if len(fr.attachCalls) != 0 {
		t.Errorf("AttachVNI called %d times in unmanaged mode, want 0", len(fr.attachCalls))
	}
}

// A pinned attach goes stale when the pod is rescheduled (drain, eviction,
// restart). Left alone the gateway keeps a Ready status while its traffic lands
// on a worker that no longer runs the router.
func TestAttachUplinkROVS_ReattachesWhenPodMoves(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "worker-1"
	pod := routerPod(vng, "worker-3") // rescheduled

	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, pod).WithStatusSubresource(vng).Build()
	fr := &fakeROVS{attachments: []rovs.NetworkAttachment{{VNIID: "vni-1", WorkerID: "worker-1"}}}

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: fr,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	if err := r.attachUplinkROVS(context.Background(), vng); err != nil {
		t.Fatalf("attachUplinkROVS: %v", err)
	}

	if len(fr.detachCalls) != 1 || fr.detachCalls[0].WorkerID != "worker-1" {
		t.Errorf("expected one detach from worker-1, got %+v", fr.detachCalls)
	}
	if len(fr.attachCalls) != 1 || fr.attachCalls[0].WorkerID != "worker-3" {
		t.Errorf("expected one attach to worker-3, got %+v", fr.attachCalls)
	}
	if vng.Status.UplinkWorkerID != "worker-3" {
		t.Errorf("UplinkWorkerID = %q, want worker-3", vng.Status.UplinkWorkerID)
	}
}

// Deleting the VNI while it is still attached leaves a dangling cluster
// attachment, so detach first — the same detach-before-delete contract the VNI
// reconciler follows.
func TestDetachUplink_ROVSDetachesBeforeDelete(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Status.UplinkAttached = true
	vng.Status.UplinkWorkerID = "worker-2"

	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng).WithStatusSubresource(vng).Build()
	fr := &fakeROVS{attachments: []rovs.NetworkAttachment{{VNIID: "vni-1", WorkerID: "worker-2"}}}

	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: fr,
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	if err := r.detachUplink(context.Background(), vng); err != nil {
		t.Fatalf("detachUplink: %v", err)
	}

	if len(fr.detachCalls) != 1 {
		t.Fatalf("DetachVNI called %d times, want 1", len(fr.detachCalls))
	}
	if fr.detachCalls[0].VNIID != "vni-1" || fr.detachCalls[0].WorkerID != "worker-2" {
		t.Errorf("unexpected detach args: %+v", fr.detachCalls[0])
	}
	if vng.Status.UplinkAttached {
		t.Error("UplinkAttached should be cleared after detach")
	}
}

// spec.pod.nodeSelector (and the rest of RouterPodSpec) must be honoured on an
// already-running gateway. podNeedsRecreation compared the multus annotation,
// image, service account and command but nothing about scheduling, so editing
// nodeSelector on a live gateway was a silent no-op — verified on
// a lab cluster: the pod stayed put for 5 minutes.
func TestPodNeedsRecreation_NodeSelectorChange(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a")

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vng).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: &fakeROVS{},
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	// The pod as it exists now: no nodeSelector.
	existing := r.buildDesiredPod(vng, "172.22.194.0/26")

	// The user then pins it to a node.
	vng.Spec.Pod = &v1alpha1.RouterPodSpec{
		NodeSelector: map[string]string{"kubernetes.io/hostname": "worker-2"},
	}

	if !r.podNeedsRecreation(existing, vng, "172.22.194.0/26") {
		t.Error("a changed spec.pod.nodeSelector must trigger pod recreation")
	}
}

func TestPodNeedsRecreation_UnchangedPodSpecIsStable(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a")
	vng.Spec.Pod = &v1alpha1.RouterPodSpec{
		NodeSelector: map[string]string{"kubernetes.io/hostname": "worker-2"},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vng).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: &fakeROVS{},
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	existing := r.buildDesiredPod(vng, "172.22.194.0/26")
	if r.podNeedsRecreation(existing, vng, "172.22.194.0/26") {
		t.Error("an unchanged pod spec must not churn the gateway pod")
	}
}

// The API server defaults tolerations (not-ready/unreachable, 300s) and
// resource fields onto every pod, so comparing a live pod against a freshly
// built one with DeepEqual never matches — the gateway pod is deleted and
// recreated on every reconcile. Observed live on a lab cluster:
// the router churned continuously and egress never came up.
func TestPodNeedsRecreation_IgnoresServerDefaultedFields(t *testing.T) {
	scheme := rovsTestScheme()
	vng := gatewayWithUplinkVNI("gw", "team-a") // no spec.pod at all

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vng).Build()
	r := &Reconciler{
		Client: cl, Scheme: scheme, ClusterID: "cluster-abc",
		Mode: rovs.ModeROVS, ROVS: &fakeROVS{},
		NetworkResolver: stubResolverVLAN("subnet-1", 311),
	}

	existing := r.buildDesiredPod(vng, "172.22.194.0/26")
	// What the API server hands back:
	secs := int64(300)
	existing.Spec.Tolerations = append(existing.Spec.Tolerations,
		corev1.Toleration{Key: "node.kubernetes.io/not-ready", Operator: "Exists",
			Effect: "NoExecute", TolerationSeconds: &secs},
		corev1.Toleration{Key: "node.kubernetes.io/unreachable", Operator: "Exists",
			Effect: "NoExecute", TolerationSeconds: &secs},
	)

	if r.podNeedsRecreation(existing, vng, "172.22.194.0/26") {
		t.Error("server-defaulted tolerations must not trigger recreation — this churns the router pod every reconcile")
	}
}
