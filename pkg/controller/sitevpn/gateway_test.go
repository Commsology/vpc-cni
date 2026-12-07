package sitevpn

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/finalizers"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// gwFixture is a provider gateway VPN, the gateway it names, that gateway's
// running router pod and a status snapshot for the pod.
type gwFixture struct {
	r        *Reconciler
	m        *vpc.MockClient
	events   *record.FakeRecorder
	vpn      *v1alpha1.VPCSiteVPN
	gw       *v1alpha1.VPCNetworkGateway
	pod      *corev1.Pod
	snapshot string
	fetchErr error
	extra    []client.Object // other objects in the namespace
}

func gatewayVPN() *v1alpha1.VPCSiteVPN {
	v := siteVPN()
	v.Spec.Provider = "gateway"
	v.Spec.SubnetRef = ""
	v.Spec.GatewayRef = "gw1"
	v.Spec.Connections = []v1alpha1.VPNConnectionSpec{conn("hq", "203.0.113.10", "192.168.0.0/24")}
	return v
}

func newGWFixture(t *testing.T, mutate func(*gwFixture)) *gwFixture {
	t.Helper()
	f := &gwFixture{
		m:      vpc.NewMockClient(),
		events: record.NewFakeRecorder(20),
		vpn:    gatewayVPN(),
		gw: &v1alpha1.VPCNetworkGateway{
			ObjectMeta: metav1.ObjectMeta{Name: "gw1", Namespace: "ns", UID: "gw-uid"},
			Spec: v1alpha1.VPCNetworkGatewaySpec{
				Uplink:   &v1alpha1.UplinkSpec{Network: "uplink"},
				Networks: []v1alpha1.NetworkAttachment{{Name: "n1", Kind: "ClusterUserDefinedNetwork", Address: "10.10.0.1/24"}},
			},
			Status: v1alpha1.VPCNetworkGatewayStatus{FloatingIP: "198.51.100.7"},
		},
		snapshot: `{"ipsec":{"connections":{"hq/hq":{"state":"Up","since":"2026-10-28T10:00:00Z","bytesIn":5,"bytesOut":7}}}}`,
	}
	f.pod = &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-gw1", Namespace: "ns", OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: "gw1", UID: "gw-uid", Controller: ptrTo(true),
		}}},
		Spec:   corev1.PodSpec{Volumes: []corev1.Volume{{Name: "gw-ipsec"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.9"},
	}
	f.vpn.Finalizers = []string{finalizers.SiteVPNCleanup}
	f.m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) { return nil, nil }
	f.m.ListVPCAddressPrefixesFn = func(context.Context, string) ([]vpc.AddressPrefix, error) { return nil, nil }
	if mutate != nil {
		mutate(f)
	}
	return f
}

func ptrTo[T any](v T) *T { return &v }

// build makes the reconciler from the fixture's current objects.
func (f *gwFixture) build() {
	b := fake.NewClientBuilder().WithScheme(newScheme()).
		WithStatusSubresource(&v1alpha1.VPCSiteVPN{}).
		WithObjects(f.vpn, f.gw, pskSecret()).WithObjects(f.extra...)
	if f.pod != nil {
		b = b.WithObjects(f.pod)
	}
	f.r = &Reconciler{
		Client: b.Build(), Scheme: newScheme(), VPC: f.m, ClusterID: testCluster, VPCID: "vpc-1", Recorder: f.events,
		NetworkResolver: func(context.Context, string, string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{CIDR: "10.20.0.0/24"}, nil
		},
		StatusFetch: func(context.Context, string) ([]byte, error) { return []byte(f.snapshot), f.fetchErr },
	}
}

func (f *gwFixture) reconcile(t *testing.T) *v1alpha1.VPCSiteVPN {
	t.Helper()
	if f.r == nil {
		f.build()
	}
	if _, err := f.r.Reconcile(context.Background(), reqOf(f.vpn)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &v1alpha1.VPCSiteVPN{}
	if err := f.r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "hq"}, got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestGatewayProvider_StatusFromSnapshot(t *testing.T) {
	f := newGWFixture(t, nil)
	got := f.reconcile(t)
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase = %q (%s), want Ready", got.Status.Phase, got.Status.Message)
	}
	if got.Status.Gateway != "gw1" {
		t.Errorf("status.gateway = %q", got.Status.Gateway)
	}
	if got.Status.ActiveMember == nil || *got.Status.ActiveMember != 0 {
		t.Errorf("activeMember = %v, want 0", got.Status.ActiveMember)
	}
	if len(got.Status.Connections) != 1 {
		t.Fatalf("connections = %+v", got.Status.Connections)
	}
	c := got.Status.Connections[0]
	if c.Name != "hq" || c.State != "Up" || c.Since == nil {
		t.Errorf("connection = %+v", c)
	}
	if got.Status.VPNGatewayID != "" || got.Status.Zone != "" || len(got.Status.PublicIPs) != 0 || len(got.Status.RouteIDs) != 0 {
		t.Errorf("VPC fields must stay empty: %+v", got.Status)
	}
}

func TestGatewayProvider_ActiveMemberFromHA(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.gw.Spec.HighAvailability = &v1alpha1.GatewayHA{}
		f.gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{ActiveMember: 1}
		f.pod.Name = "vngb-gw1"
	})
	got := f.reconcile(t)
	if got.Status.ActiveMember == nil || *got.Status.ActiveMember != 1 {
		t.Fatalf("activeMember = %v, want 1", got.Status.ActiveMember)
	}
}

func TestGatewayProvider_DownAndLastError(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.snapshot = `{"ipsec":{"connections":{"hq/hq":{"state":"Down","lastError":"no proposal chosen"}}}}`
		f.vpn.Status.Connections = []v1alpha1.VPNConnectionStatus{{Name: "hq", State: "Up"}}
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Degraded" {
		t.Fatalf("phase = %q", got.Status.Phase)
	}
	if c := got.Status.Connections[0]; c.State != "Down" || c.LastError != "no proposal chosen" {
		t.Errorf("connection = %+v", c)
	}
	select {
	case e := <-f.events.Events:
		if !strings.Contains(e, "ConnectionDown") {
			t.Errorf("event = %q", e)
		}
	default:
		t.Error("expected a ConnectionDown event")
	}
}

func TestGatewayProvider_ConfigErrorDegrades(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.snapshot = `{"ipsec":{"connections":{"hq/hq":{"state":"Up"}},"configError":"swanctl: bad file"}}`
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Degraded" || !strings.Contains(got.Status.Message, "swanctl: bad file") {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_MissingConnectionWaitsForKey(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.snapshot = `{"ipsec":{"connections":{}}}`
		f.vpn.Spec.Connections[0].PSKRef.Name = "absent"
	})
	got := f.reconcile(t)
	c := got.Status.Connections[0]
	if c.State != "Connecting" || !strings.Contains(c.Message, `waiting for Secret "absent"`) {
		t.Fatalf("connection = %+v", c)
	}
	if got.Status.Phase != "Provisioning" {
		t.Errorf("phase = %q", got.Status.Phase)
	}
}

func TestGatewayProvider_DisabledConnection(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.vpn.Spec.Connections[0].Enabled = ptrTo(false)
		f.snapshot = `{"ipsec":{"connections":{"hq/hq":{"state":"Disabled"}}}}`
	})
	got := f.reconcile(t)
	if c := got.Status.Connections[0]; c.State != "Disabled" {
		t.Fatalf("connection = %+v", c)
	}
	if got.Status.Phase != "Ready" {
		t.Errorf("phase = %q, want Ready: a disabled connection is a choice", got.Status.Phase)
	}
}

func TestGatewayProvider_SnapshotUnreadableIsConnecting(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) { f.fetchErr = errors.New("refused") })
	got := f.reconcile(t)
	if c := got.Status.Connections[0]; c.State != "Connecting" {
		t.Fatalf("connection = %+v", c)
	}
}

func TestGatewayProvider_MissingGatewayFails(t *testing.T) {
	f := newGWFixture(t, nil)
	f.vpn.Spec.GatewayRef = "nope"
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, `"nope"`) {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_InvalidSpecFails(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) { f.vpn.Spec.LocalNetworks = []string{"172.16.0.0/24"} })
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, "172.16.0.0/24") {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_StandbySitePending(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.gw.Status.SiteHold = "Warm"
		f.pod = nil
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Pending" || got.Status.Message != "the site is Standby; the VPN starts when it becomes Active" {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_KernelModulesMissing(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.pod.Status.Phase = corev1.PodPending
		f.pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name: "enable-forwarding",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
				ExitCode: 1, Message: "modprobe: FATAL: Module xfrm_user not found",
			}},
		}}
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" {
		t.Fatalf("phase = %q", got.Status.Phase)
	}
	cond := meta.FindStatusCondition(got.Status.Conditions, "KernelModulesMissing")
	if cond == nil || cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "xfrm_user") {
		t.Fatalf("condition = %+v", cond)
	}
}

func TestGatewayProvider_KernelModulesConditionClears(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.vpn.Status.Conditions = []metav1.Condition{{Type: "KernelModulesMissing", Status: metav1.ConditionTrue, Reason: "ModprobeFailed", LastTransitionTime: metav1.Now()}}
	})
	got := f.reconcile(t)
	if cond := meta.FindStatusCondition(got.Status.Conditions, "KernelModulesMissing"); cond != nil {
		t.Fatalf("condition should be gone: %+v", cond)
	}
}

func TestGatewayProvider_RebuildWithoutStandbyWarns(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) { f.pod.Spec.Volumes = nil })
	got := f.reconcile(t)
	want := "the gateway's pod is being rebuilt to load IPsec support; it has no standby, so its traffic stops until the pod is ready"
	if got.Status.Phase != "Provisioning" || got.Status.Message != want {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_RebuildWithStandbyIsQuiet(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.pod.Spec.Volumes = nil
		f.gw.Spec.HighAvailability = &v1alpha1.GatewayHA{}
		f.gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{}
	})
	got := f.reconcile(t)
	if strings.Contains(got.Status.Message, "no standby") {
		t.Fatalf("message = %q", got.Status.Message)
	}
}

func TestGatewayProvider_OnlyReadsVPC(t *testing.T) {
	f := newGWFixture(t, nil)
	f.reconcile(t)
	for call := range f.m.Calls {
		if !strings.HasPrefix(call, "List") && !strings.HasPrefix(call, "Get") {
			t.Fatalf("VPC calls: %v, want reads only", f.m.Calls)
		}
	}
}

func TestGatewayProvider_DeleteRemovesFinalizerOnly(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		now := metav1.Now()
		f.vpn.DeletionTimestamp = &now
	})
	f.reconcile2Delete(t)
	if len(f.m.Calls) != 0 {
		t.Fatalf("VPC calls: %v", f.m.Calls)
	}
	got := &v1alpha1.VPCSiteVPN{}
	err := f.r.Get(context.Background(), types.NamespacedName{Namespace: "ns", Name: "hq"}, got)
	if err == nil && finalizers.Has(got, finalizers.SiteVPNCleanup) {
		t.Fatal("finalizer still there")
	}
}

func (f *gwFixture) reconcile2Delete(t *testing.T) {
	t.Helper()
	f.build()
	if _, err := f.r.Reconcile(context.Background(), reqOf(f.vpn)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func TestGatewayProvider_NoKeyInStatusOrEvents(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.snapshot = `{"ipsec":{"connections":{"hq/hq":{"state":"Down"}}}}`
		f.vpn.Status.Connections = []v1alpha1.VPNConnectionStatus{{Name: "hq", State: "Up"}}
	})
	got := f.reconcile(t)
	if strings.Contains(statusText(got), testPSK) {
		t.Fatal("status holds the key")
	}
	close(f.events.Events)
	for e := range f.events.Events {
		if strings.Contains(e, testPSK) {
			t.Fatalf("event holds the key: %q", e)
		}
	}
}

func TestVPNsOfGateway(t *testing.T) {
	f := newGWFixture(t, nil)
	f.build()
	other := gatewayVPN()
	other.Name, other.Spec.GatewayRef = "other", "gw2"
	if err := f.r.Create(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if reqs := f.r.vpnsOfGateway(context.Background(), f.gw); len(reqs) != 1 || reqs[0].Name != "hq" {
		t.Fatalf("gateway -> %v", reqs)
	}
	if reqs := f.r.vpnsOfRouterPod(context.Background(), f.pod); len(reqs) != 1 || reqs[0].Name != "hq" {
		t.Fatalf("pod -> %v", reqs)
	}
	if reqs := f.r.vpnsOfRouterPod(context.Background(), &corev1.Pod{}); len(reqs) != 0 {
		t.Fatalf("stranger pod -> %v", reqs)
	}
}

func reqOf(v *v1alpha1.VPCSiteVPN) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Namespace: v.Namespace, Name: v.Name}}
}

// statusText is the whole status as text, to look for text that must not be there.
func statusText(v *v1alpha1.VPCSiteVPN) string {
	b, _ := json.Marshal(v.Status)
	return string(b)
}

func TestGatewayProvider_CompletedInitContainerIsNotAFailure(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:                 "enable-forwarding",
			State:                corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: "old failure"}},
		}}
		f.vpn.Status.Conditions = []metav1.Condition{{Type: "KernelModulesMissing", Status: metav1.ConditionTrue, Reason: "ModprobeFailed", LastTransitionTime: metav1.Now()}}
	})
	got := f.reconcile(t)
	if got.Status.Phase == "Failed" {
		t.Fatalf("phase = Failed: %s", got.Status.Message)
	}
	if cond := meta.FindStatusCondition(got.Status.Conditions, "KernelModulesMissing"); cond != nil {
		t.Fatalf("condition should be gone: %+v", cond)
	}
}

func TestGatewayProvider_ModprobeCheckNeedsIPsecPod(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.pod.Spec.Volumes = nil
		f.pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name:  "enable-forwarding",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: "sysctl failed"}},
		}}
	})
	got := f.reconcile(t)
	if cond := meta.FindStatusCondition(got.Status.Conditions, "KernelModulesMissing"); cond != nil {
		t.Fatalf("a pod built without IPsec cannot lack modules: %+v", cond)
	}
}

func TestGatewayProvider_NotReadyDropsStaleMetrics(t *testing.T) {
	for name, mutate := range map[string]func(*gwFixture){
		"standby": func(f *gwFixture) { f.gw.Status.SiteHold = "Warm" },
		"rebuild": func(f *gwFixture) { f.pod.Spec.Volumes = nil },
		"refused": func(f *gwFixture) { f.vpn.Spec.GatewayRef = "nope" },
		"modprobe": func(f *gwFixture) {
			f.pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "enable-forwarding",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGWFixture(t, mutate)
			metrics.SiteVPNConnectionUp.WithLabelValues("ns", "hq", "hq").Set(1)
			before := testutil.CollectAndCount(metrics.SiteVPNConnectionUp)
			f.reconcile(t)
			if after := testutil.CollectAndCount(metrics.SiteVPNConnectionUp); after != before-1 {
				t.Fatalf("series before %d, after %d: the stale series stayed", before, after)
			}
		})
	}
}

func TestGatewayProvider_GatewayInOtherNamespaceIsRefused(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) { f.gw.Namespace = "other" })
	f.pod.Namespace = "other"
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, `"gw1"`) {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
}

// otherVPN is a second provider gateway VPN on gw1, created age before the
// fixture's own VPN.
func peerVPN(name string, age time.Duration, c v1alpha1.VPNConnectionSpec) *v1alpha1.VPCSiteVPN {
	v := gatewayVPN()
	v.Name = name
	v.Spec.Connections = []v1alpha1.VPNConnectionSpec{c}
	v.CreationTimestamp = metav1.NewTime(time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC).Add(-age))
	return v
}

func ageOf(f *gwFixture, age time.Duration) {
	f.vpn.CreationTimestamp = metav1.NewTime(time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC).Add(-age))
}

func TestGatewayProvider_OverlapWithOlderVPNFails(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		ageOf(f, time.Minute)
		f.extra = []client.Object{peerVPN("first", time.Hour, conn("x", "203.0.113.50", "192.168.0.128/25"))}
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, `"first"`) {
		t.Fatalf("phase %q message %q, want Failed naming first", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_OlderVPNIsNotRefusedForNewerOverlap(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		ageOf(f, time.Hour)
		f.extra = []client.Object{peerVPN("second", time.Minute, conn("x", "203.0.113.50", "192.168.0.128/25"))}
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase %q message %q, want Ready", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_SamePeerDifferentKeyFails(t *testing.T) {
	other := conn("x", "203.0.113.10", "192.168.7.0/24")
	other.PSKRef.Name = "other-psk"
	f := newGWFixture(t, func(f *gwFixture) {
		ageOf(f, time.Minute)
		f.extra = []client.Object{peerVPN("first", time.Hour, other)}
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, `"first"`) || !strings.Contains(got.Status.Message, "different pre-shared key") {
		t.Fatalf("phase %q message %q", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_DeletingVPNDoesNotBlock(t *testing.T) {
	gone := peerVPN("first", time.Hour, conn("x", "203.0.113.50", "192.168.0.128/25"))
	now := metav1.Now()
	gone.DeletionTimestamp = &now
	gone.Finalizers = []string{finalizers.SiteVPNCleanup}
	f := newGWFixture(t, func(f *gwFixture) {
		ageOf(f, time.Minute)
		f.extra = []client.Object{gone}
	})
	if got := f.reconcile(t); got.Status.Phase != "Ready" {
		t.Fatalf("phase %q message %q, want Ready", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_OwnConnectionsMustRender(t *testing.T) {
	second := conn("two", "203.0.113.10", "192.168.9.0/24")
	second.PSKRef.Name = "other-psk"
	f := newGWFixture(t, func(f *gwFixture) {
		f.vpn.Spec.Connections = append(f.vpn.Spec.Connections, second)
		f.vpn.Spec.Connections[0].PeerAddress = "203.0.113.10"
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, "two different keys") {
		t.Fatalf("phase %q message %q, want Failed with the Render refusal", got.Status.Phase, got.Status.Message)
	}
}

// withUplinkVNI gives the fixture a known uplink VNI whose security groups
// hold the given rules.
func withUplinkVNI(f *gwFixture, rules ...vpc.SecurityGroupRule) {
	f.gw.Status.UplinkVNIID = "vni-1"
	f.gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "192.168.0.0/16"}}
	f.m.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		return &vpc.VNI{ID: id, SecurityGroupIDs: []string{"sg-1"}}, nil
	}
	f.m.ListSecurityGroupRulesFn = func(_ context.Context, id string) ([]vpc.SecurityGroupRule, error) {
		if id != "sg-1" {
			return nil, errors.New("unexpected group " + id)
		}
		return rules, nil
	}
}

func allIKE() vpc.SecurityGroupRule {
	return inbound("udp", i64(500), i64(4500), vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"})
}

func drain(f *gwFixture) []string {
	var out []string
	for {
		select {
		case e := <-f.events.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func hasEvent(events []string, reason string) bool {
	for _, e := range events {
		if strings.Contains(e, reason) {
			return true
		}
	}
	return false
}

func TestGatewayProvider_PeerPortsClosedCondition(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f, inbound("udp", i64(500), i64(500), vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}))
	})
	got := f.reconcile(t)
	cond := meta.FindStatusCondition(got.Status.Conditions, "PeerPortsClosed")
	want := `uplink security groups do not allow UDP 4500 from 203.0.113.10 (connection "hq")`
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Message != want {
		t.Fatalf("condition = %+v, want True %q", cond, want)
	}
	if !hasEvent(drain(f), "PeerPortsClosed") {
		t.Error("expected a PeerPortsClosed warning event")
	}
}

func TestGatewayProvider_PeerPortsOpenClearsCondition(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f, allIKE())
		f.vpn.Status.Conditions = []metav1.Condition{{Type: "PeerPortsClosed", Status: metav1.ConditionTrue, Reason: "PortsClosed", LastTransitionTime: metav1.Now()}}
	})
	got := f.reconcile(t)
	cond := meta.FindStatusCondition(got.Status.Conditions, "PeerPortsClosed")
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "PortsOpen" {
		t.Fatalf("condition = %+v, want False PortsOpen", cond)
	}
	if hasEvent(drain(f), "PeerPortsClosed") {
		t.Error("no event is expected when the ports are open")
	}
}

func TestGatewayProvider_PeerPortsClosedEventOnlyWhenItTurnsTrue(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f)
		f.vpn.Status.Conditions = []metav1.Condition{{Type: "PeerPortsClosed", Status: metav1.ConditionTrue, Reason: "PortsClosed", LastTransitionTime: metav1.Now()}}
	})
	f.reconcile(t)
	if hasEvent(drain(f), "PeerPortsClosed") {
		t.Error("the event must not repeat while the condition stays True")
	}
}

func TestGatewayProvider_PeerPortsUnknownOnReadError(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f, allIKE())
		f.m.ListSecurityGroupRulesFn = func(context.Context, string) ([]vpc.SecurityGroupRule, error) {
			return nil, errors.New("vpc is down")
		}
	})
	got := f.reconcile(t)
	cond := meta.FindStatusCondition(got.Status.Conditions, "PeerPortsClosed")
	if cond == nil || cond.Status != metav1.ConditionUnknown || cond.Reason != "ReadFailed" || !strings.Contains(cond.Message, "vpc is down") {
		t.Fatalf("condition = %+v, want Unknown ReadFailed with the error", cond)
	}
	if got.Status.Phase != "Ready" {
		t.Errorf("phase = %q, want Ready", got.Status.Phase)
	}
}

func TestGatewayProvider_PeerPortsUnknownWhenVNINotKnown(t *testing.T) {
	f := newGWFixture(t, nil)
	got := f.reconcile(t)
	cond := meta.FindStatusCondition(got.Status.Conditions, "PeerPortsClosed")
	if cond == nil || cond.Status != metav1.ConditionUnknown || cond.Reason != "ReadFailed" {
		t.Fatalf("condition = %+v, want Unknown ReadFailed", cond)
	}
}

func TestGatewayProvider_UsesActiveMemberUplink(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f, allIKE())
		f.gw.Spec.HighAvailability = &v1alpha1.GatewayHA{}
		f.gw.Status.UplinkVNIID = "vni-wrong"
		f.gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{ActiveMember: 1, Members: []v1alpha1.HAMember{
			{Index: 0, UplinkVNIID: "vni-a"}, {Index: 1, UplinkVNIID: "vni-b"},
		}}
		f.pod.Name = "vngb-gw1"
	})
	var asked []string
	f.m.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) {
		asked = append(asked, id)
		return &vpc.VNI{ID: id, SecurityGroupIDs: []string{"sg-1"}}, nil
	}
	f.reconcile(t)
	if len(asked) != 1 || asked[0] != "vni-b" {
		t.Fatalf("GetVNI asked for %v, want [vni-b]", asked)
	}
}

func TestGatewayProvider_ReadsSecurityGroupsOncePerReconcile(t *testing.T) {
	second := conn("two", "203.0.113.20", "192.168.9.0/24")
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f, allIKE())
		f.vpn.Spec.Connections = append(f.vpn.Spec.Connections, second)
	})
	f.reconcile(t)
	if n := f.m.CallCount("GetVNI"); n != 1 {
		t.Fatalf("GetVNI called %d times, want 1 (calls %v)", n, f.m.Calls)
	}
}

func TestGatewayProvider_NoVPCRoute(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f, allIKE())
		f.gw.Spec.Uplink.VPCRoutes = []v1alpha1.VPCRouteSpec{{Destination: "192.168.0.0/16"}}
		f.vpn.Spec.Connections[0].PeerNetworks = []string{"192.168.1.0/24", "172.31.0.0/24"}
	})
	got := f.reconcile(t)
	cond := meta.FindStatusCondition(got.Status.Conditions, "NoVPCRoute")
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Message != "NoVPCRoute: 172.31.0.0/24" {
		t.Fatalf("condition = %+v", cond)
	}
	if !hasEvent(drain(f), "NoVPCRoute") {
		t.Error("expected a NoVPCRoute warning event")
	}
}

func TestGatewayProvider_RoutesPresent(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) { withUplinkVNI(f, allIKE()) })
	got := f.reconcile(t)
	cond := meta.FindStatusCondition(got.Status.Conditions, "NoVPCRoute")
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "RoutesPresent" {
		t.Fatalf("condition = %+v, want False RoutesPresent", cond)
	}
}

func TestGatewayProvider_PeerOverlapsVPCRefused(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		f.m.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
			return []vpc.Subnet{{ID: "s1", Name: "tenant", CIDR: "192.168.0.0/24", Zone: "z1"}}, nil
		}
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Failed" || !strings.Contains(got.Status.Message, "tenant") {
		t.Fatalf("phase %q message %q, want Failed naming the subnet", got.Status.Phase, got.Status.Message)
	}
}

func TestGatewayProvider_CertSecretUnlabelledMessage(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		certConn(f)
		f.snapshot = `{"ipsec":{"connections":{}}}`
		f.extra = []client.Object{
			certSecret("cert", false, map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")}),
			certSecret("ca", true, map[string][]byte{"ca.crt": []byte("a")}),
		}
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Provisioning" {
		t.Fatalf("phase %q message %q, want Provisioning: an enabled certificate VPN must render", got.Status.Phase, got.Status.Message)
	}
	want := `waiting for Secret "cert": the label vpc.rovs.ibm.com/vpn-cert=true`
	if m := got.Status.Connections[0].Message; m != want {
		t.Fatalf("message = %q, want %q", m, want)
	}
}

func TestGatewayProvider_CertMissingPartMessages(t *testing.T) {
	good := map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")}
	for name, tc := range map[string]struct {
		cert, ca *corev1.Secret
		want     string
	}{
		"tls.crt":  {certSecret("cert", true, map[string][]byte{"tls.key": []byte("k")}), certSecret("ca", true, map[string][]byte{"ca.crt": []byte("a")}), `waiting for Secret "cert": tls.crt`},
		"tls.key":  {certSecret("cert", true, map[string][]byte{"tls.crt": []byte("c")}), certSecret("ca", true, map[string][]byte{"ca.crt": []byte("a")}), `waiting for Secret "cert": tls.key`},
		"ca.crt":   {certSecret("cert", true, good), certSecret("ca", true, map[string][]byte{}), `waiting for Secret "ca": ca.crt`},
		"ca label": {certSecret("cert", true, good), certSecret("ca", false, map[string][]byte{"ca.crt": []byte("a")}), `waiting for Secret "ca": the label vpc.rovs.ibm.com/vpn-cert=true`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGWFixture(t, func(f *gwFixture) {
				certConn(f)
				f.snapshot = `{"ipsec":{"connections":{}}}`
				f.extra = []client.Object{tc.cert, tc.ca}
			})
			got := f.reconcile(t)
			if m := got.Status.Connections[0].Message; m != tc.want {
				t.Fatalf("message = %q, want %q", m, tc.want)
			}
		})
	}
}

func TestGatewayProvider_CertSecretMissingWaits(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		certConn(f)
		f.snapshot = `{"ipsec":{"connections":{}}}`
	})
	got := f.reconcile(t)
	if m := got.Status.Connections[0].Message; m != `waiting for Secret "cert"` {
		t.Fatalf("message = %q", m)
	}
}

func TestGatewayProvider_WarningsKeepPhaseReady(t *testing.T) {
	f := newGWFixture(t, func(f *gwFixture) {
		withUplinkVNI(f)
		f.gw.Spec.Uplink.VPCRoutes = nil
	})
	got := f.reconcile(t)
	if got.Status.Phase != "Ready" {
		t.Fatalf("phase %q message %q, want Ready", got.Status.Phase, got.Status.Message)
	}
	for _, typ := range []string{"PeerPortsClosed", "NoVPCRoute"} {
		if c := meta.FindStatusCondition(got.Status.Conditions, typ); c == nil || c.Status != metav1.ConditionTrue {
			t.Errorf("%s = %+v, want True", typ, c)
		}
	}
}

func certConn(f *gwFixture) {
	c := &f.vpn.Spec.Connections[0]
	c.PSKRef = nil
	c.CertRef, c.PeerID, c.PeerCARef = "cert", "CN=peer.example.com", "ca"
}

func certSecret(name string, labelled bool, data map[string][]byte) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}, Data: data}
	if labelled {
		s.Labels = map[string]string{annotations.VPNCertSecretLabel: "true"}
	}
	return s
}
