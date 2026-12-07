package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const snapJSON = `{"segments":{"net1":{"running":true,"restarts":2,"leases":5,"rejected":""}}}`

func TestBuildPod_ServesTheStatusSnapshotOnThePodIPOnly(t *testing.T) {
	pod := buildPod(makeTestVNG("gw", "default"), testRouterImage, "cluster-abc", "")
	script := pod.Spec.Containers[0].Command[2]
	if !strings.Contains(script, `ncat -lk "$POD_IP" 9102`) || !strings.Contains(script, "gw-status") {
		t.Errorf("the router must serve gw-status on 9102 on the pod IP only, not on every interface, got:\n%s", script)
	}
	var found bool
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "POD_IP" && e.ValueFrom != nil && e.ValueFrom.FieldRef != nil && e.ValueFrom.FieldRef.FieldPath == "status.podIP" {
			found = true
		}
	}
	if !found {
		t.Errorf("POD_IP must come from the downward API (status.podIP)")
	}
}

func TestParseSnapshot(t *testing.T) {
	snap, err := parseSnapshot([]byte(snapJSON))
	if err != nil {
		t.Fatal(err)
	}
	if s := snap["net1"]; !s.Running || s.Restarts != 2 || s.Leases != 5 {
		t.Errorf("net1 = %+v", s)
	}
	if _, err := parseSnapshot([]byte("not json")); err == nil {
		t.Errorf("garbage must be an error")
	}
}

// The snapshot comes from a pod whose ConfigMap others can edit, and its
// rejection text can quote a line of that ConfigMap. It must be tamed before it
// reaches a status condition.
func TestParseSnapshot_RejectedTextIsTamed(t *testing.T) {
	long := strings.Repeat("x", 2000)
	snap, err := parseSnapshot([]byte(`{"segments":{"net1":{"running":false,"rejected":"line not allowed: a\u0000b\u001b[31m` + long + `"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	got := snap["net1"].Rejected
	if len(got) > 300 {
		t.Errorf("rejection text must be capped at 300 characters, got %d", len(got))
	}
	for _, r := range got {
		if r < 0x20 || r == 0x7f {
			t.Errorf("control character %q survived in %q", r, got)
		}
	}
}

func TestBuildNetworkStatuses_ShowsTheDnsmasqOfEachSegment(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true})
	gw.Spec.Uplink = nil // no uplink: the segment is net1
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	snap, _ := parseSnapshot([]byte(snapJSON))
	st := buildNetworkStatuses(gw, true, snap)
	if len(st) != 1 || st[0].Dnsmasq == nil {
		t.Fatalf("status = %+v", st)
	}
	d := st[0].Dnsmasq
	if !d.Running || d.Restarts != 2 || d.Leases != 5 || !d.DNS {
		t.Errorf("dnsmasq status = %+v", d)
	}
}

func TestBuildNetworkStatuses_NoDnsmasqWhenNothingRunsOnTheSegment(t *testing.T) {
	gw := makeTestVNG("gw", "default")
	snap, _ := parseSnapshot([]byte(snapJSON))
	if st := buildNetworkStatuses(gw, true, snap); st[0].Dnsmasq != nil {
		t.Errorf("a segment with no DHCP or DNS has no dnsmasq status, got %+v", st[0].Dnsmasq)
	}
}

func TestSetDNSConfigRejected_OnlyTheGatewaysOwnSegmentsAndCapped(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true})
	gw.Spec.Uplink = nil
	long := strings.Repeat("y", 290)
	var b strings.Builder
	b.WriteString(`{"segments":{"net99":{"rejected":"made up"}`)
	for i := 2; i < 40; i++ {
		fmt.Fprintf(&b, `,"net%d":{"rejected":"%s"}`, i, long)
	}
	b.WriteString(`}}`)
	snap, err := parseSnapshot([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	setDNSConfigRejected(gw, snap)
	if c := meta.FindStatusCondition(gw.Status.Conditions, "DNSConfigRejected"); c != nil {
		t.Errorf("segments the gateway does not have must be ignored, got %+v", c)
	}

	// With segments it does have, the message is capped.
	for i := 2; i < 40; i++ {
		gw.Spec.Networks = append(gw.Spec.Networks, v1alpha1.NetworkAttachment{Name: fmt.Sprintf("n%d", i), Kind: "ClusterUserDefinedNetwork", Address: fmt.Sprintf("10.%d.0.1/24", i)})
	}
	setDNSConfigRejected(gw, snap)
	c := meta.FindStatusCondition(gw.Status.Conditions, "DNSConfigRejected")
	if c == nil || len(c.Message) > 1000 {
		t.Fatalf("the message must exist and stay within 1000 bytes, got %v", c)
	}
	if strings.Contains(c.Message, "made up") {
		t.Errorf("net99 is not a segment of this gateway: %q", c.Message)
	}
}

func TestSetDNSConfigRejected(t *testing.T) {
	gw := dnsGateway(&v1alpha1.GatewayDNS{Enabled: true})
	gw.Spec.Uplink = nil // no uplink: the segment is net1
	snap, _ := parseSnapshot([]byte(`{"segments":{"net1":{"running":true,"rejected":"dnsmasq rejected net1.conf"}}}`))
	setDNSConfigRejected(gw, snap)
	c := meta.FindStatusCondition(gw.Status.Conditions, "DNSConfigRejected")
	if c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "net1") || !strings.Contains(c.Message, "dnsmasq rejected net1.conf") {
		t.Fatalf("condition = %+v", c)
	}
	clean, _ := parseSnapshot([]byte(snapJSON))
	setDNSConfigRejected(gw, clean)
	if meta.FindStatusCondition(gw.Status.Conditions, "DNSConfigRejected") != nil {
		t.Errorf("the condition must clear when nothing is rejected")
	}
}

func TestReconcile_ReadsTheSnapshotIntoStatus(t *testing.T) {
	scheme := newTestScheme()
	gw := dhcpGateway("12h")
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw).WithStatusSubresource(gw).Build()
	var asked string
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"), Client: cl, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", GatewayImage: testRouterImage, VPCID: "vpc-123", Zone: "eu-de-1",
		Snapshot: func(_ context.Context, podIP string) ([]byte, error) { asked = podIP; return []byte(snapJSON), nil },
	}
	// The first reconcile creates the pod; give it an IP and make it Ready.
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "default"}, pod); err != nil {
		t.Fatal(err)
	}
	pod.Status = corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.1.5", ContainerStatuses: []corev1.ContainerStatus{{Name: "gateway", Ready: true}}}
	if err := cl.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}

	got := &v1alpha1.VPCNetworkGateway{}
	if err := cl.Get(context.Background(), req.NamespacedName, got); err != nil {
		t.Fatal(err)
	}
	if asked != "10.244.1.5" {
		t.Errorf("the snapshot must be read from the pod IP, asked %q", asked)
	}
	if len(got.Status.Networks) != 1 || got.Status.Networks[0].Dnsmasq == nil || got.Status.Networks[0].Dnsmasq.Leases != 5 {
		t.Errorf("status networks = %+v", got.Status.Networks)
	}
}

func TestReconcile_ASnapshotFailureIsNotAnError(t *testing.T) {
	scheme := newTestScheme()
	gw := dhcpGateway("12h")
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw).WithStatusSubresource(gw).Build()
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"), Client: cl, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", GatewayImage: testRouterImage, VPCID: "vpc-123", Zone: "eu-de-1",
		Snapshot: func(context.Context, string) ([]byte, error) { return nil, context.DeadlineExceeded },
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("an unreadable snapshot must not fail the reconcile: %v", err)
	}
}

func readyGatewayPod(gw *v1alpha1.VPCNetworkGateway, ip string, ready bool, controlled bool) *corev1.Pod {
	pod := buildPod(gw, testRouterImage, "cluster-abc", "")
	if !controlled {
		pod.OwnerReferences = nil
	}
	pod.Status = corev1.PodStatus{
		Phase: corev1.PodRunning, PodIP: ip,
		ContainerStatuses: []corev1.ContainerStatus{{Name: "gateway", Ready: ready}},
	}
	return pod
}

func TestReadSnapshot_AsksTheLivePodNotTheStatusField(t *testing.T) {
	gw := dhcpGateway("12h")
	gw.Status.PodIP = "10.9.9.9" // stale: that address may belong to something else now
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(readyGatewayPod(gw, "10.244.1.5", true, true)).Build()
	var asked string
	r := &Reconciler{Client: cl, Snapshot: func(_ context.Context, ip string) ([]byte, error) { asked = ip; return []byte(snapJSON), nil }}
	if _, ok := r.readSnapshot(context.Background(), gw, false); !ok || asked != "10.244.1.5" {
		t.Errorf("must ask the live pod at 10.244.1.5, asked %q (ok=%v)", asked, ok)
	}
}

func TestReadSnapshot_OnlyAPodTheGatewayControls(t *testing.T) {
	for name, pod := range map[string]*corev1.Pod{
		"not controlled": readyGatewayPod(dhcpGateway("12h"), "10.244.1.5", true, false),
	} {
		gw := dhcpGateway("12h")
		cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(pod).Build()
		called := false
		r := &Reconciler{Client: cl, Snapshot: func(context.Context, string) ([]byte, error) { called = true; return []byte(snapJSON), nil }}
		if _, ok := r.readSnapshot(context.Background(), gw, false); ok || called {
			t.Errorf("%s: the router must not be asked (ok=%v called=%v)", name, ok, called)
		}
	}
	// No pod at all.
	r := &Reconciler{Client: fake.NewClientBuilder().WithScheme(newTestScheme()).Build()}
	if _, ok := r.readSnapshot(context.Background(), dhcpGateway("12h"), false); ok {
		t.Errorf("no pod, no snapshot")
	}
}

// A router that cannot be reached tells us nothing. The rejection it reported
// earlier must stay until a read succeeds and shows it is gone.
func TestReconcile_AFailedReadKeepsTheRejectionCondition(t *testing.T) {
	scheme := newTestScheme()
	gw := dhcpGateway("12h")
	gw.Status.Conditions = []metav1.Condition{{Type: "DNSConfigRejected", Status: metav1.ConditionTrue, Reason: "DNSConfigRejected", Message: "net1: refused", LastTransitionTime: metav1.Now()}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw, readyGatewayPod(gw, "10.244.1.5", true, true)).WithStatusSubresource(gw).Build()
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"), Client: cl, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", GatewayImage: testRouterImage, VPCID: "vpc-123", Zone: "eu-de-1",
		Snapshot: func(context.Context, string) ([]byte, error) { return nil, context.DeadlineExceeded },
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	got := &v1alpha1.VPCNetworkGateway{}
	_ = cl.Get(context.Background(), req.NamespacedName, got)
	if meta.FindStatusCondition(got.Status.Conditions, "DNSConfigRejected") == nil {
		t.Errorf("a failed read must not clear DNSConfigRejected")
	}
}

// gw-health takes the pod out of Ready exactly when dnsmasq is down, so the
// status that says so must still be read from a Running pod that is not Ready.
func TestReadSnapshot_ARunningPodThatIsNotReadyIsAsked(t *testing.T) {
	gw := dhcpGateway("12h")
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(readyGatewayPod(gw, "10.244.1.5", false, true)).Build()
	r := &Reconciler{Client: cl, Snapshot: func(context.Context, string) ([]byte, error) { return []byte(snapJSON), nil }}
	if _, ok := r.readSnapshot(context.Background(), gw, false); !ok {
		t.Errorf("a Running, gateway-controlled pod must be asked even when it is not Ready")
	}
}

func TestReadSnapshot_APodThatIsNotRunningIsNotAsked(t *testing.T) {
	gw := dhcpGateway("12h")
	pod := readyGatewayPod(gw, "10.244.1.5", false, true)
	pod.Status.Phase = corev1.PodPending
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(pod).Build()
	called := false
	r := &Reconciler{Client: cl, Snapshot: func(context.Context, string) ([]byte, error) { called = true; return []byte(snapJSON), nil }}
	if _, ok := r.readSnapshot(context.Background(), gw, false); ok || called {
		t.Errorf("a pod that is not Running must not be asked (ok=%v called=%v)", ok, called)
	}
}

// When no segment runs DHCP or DNS and nothing drains, no config can be
// rejected, so a rejection left from earlier must clear.
func TestReconcile_NoDnsmasqSegmentClearsTheRejection(t *testing.T) {
	scheme := newTestScheme()
	gw := makeVNG("gw", "default", nil)
	gw.UID = "gw-uid"
	gw.Status.Conditions = []metav1.Condition{{Type: "DNSConfigRejected", Status: metav1.ConditionTrue, Reason: "DNSConfigRejected", Message: "net1: refused", LastTransitionTime: metav1.Now()}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw).WithStatusSubresource(gw).Build()
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"), Client: cl, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", GatewayImage: testRouterImage, VPCID: "vpc-123", Zone: "eu-de-1",
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	got := &v1alpha1.VPCNetworkGateway{}
	_ = cl.Get(context.Background(), req.NamespacedName, got)
	if meta.FindStatusCondition(got.Status.Conditions, "DNSConfigRejected") != nil {
		t.Errorf("with nothing for dnsmasq to serve, DNSConfigRejected must clear")
	}
}
