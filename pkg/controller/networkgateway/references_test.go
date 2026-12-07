package networkgateway

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/idcheck"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	untaggedPARMsg = "Public address range `par-ext` is not tagged for this cluster. To use it, tag it `rovs-cluster:cluster-abc`."
	untaggedFIPMsg = "Floating IP `fip-ext` is not tagged for this cluster. To use it, tag it `rovs-cluster:cluster-abc`."
)

// nadObject is a NetworkAttachmentDefinition: the object a CUDN creates in
// each namespace it serves.
func nadObject(namespace, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.cni.cncf.io", Version: "v1", Kind: "NetworkAttachmentDefinition"})
	u.SetNamespace(namespace)
	u.SetName(name)
	return u
}

// cudnObject is a CUDN whose namespace selector picks the named namespaces.
func cudnObject(name string, namespaces ...string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "ClusterUserDefinedNetwork"})
	u.SetName(name)
	u.SetUID(types.UID("uid-cudn-" + name))
	vals := make([]interface{}, len(namespaces))
	for i, n := range namespaces {
		vals[i] = n
	}
	_ = unstructured.SetNestedSlice(u.Object, []interface{}{map[string]interface{}{
		"key": "kubernetes.io/metadata.name", "operator": "In", "values": vals,
	}}, "spec", "namespaceSelector", "matchExpressions")
	return u
}

// udnObject is a UserDefinedNetwork in ns.
func udnObject(ns, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: "k8s.ovn.org", Version: "v1", Kind: "UserDefinedNetwork"})
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID("uid-udn-" + ns + "-" + name))
	return u
}

// ownedNAD is the attachment OVN-Kubernetes makes for a network: controlled
// by the network, with its UID.
func ownedNAD(ns, name, kind, uid string) *unstructured.Unstructured {
	u := nadObject(ns, name)
	yes := true
	u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "k8s.ovn.org/v1", Kind: kind, Name: name, UID: types.UID(uid), Controller: &yes}})
	return u
}

// namespaceObject is a namespace with the name label the API server sets.
func namespaceObject(name string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/metadata.name": name}}}
}

// cudnServing is a CUDN that serves ns and its attachment there, without the namespace.
func cudnServing(ns, name string) []client.Object {
	return []client.Object{cudnObject(name, ns), ownedNAD(ns, name, "ClusterUserDefinedNetwork", "uid-cudn-"+name)}
}

// servedNetwork is a CUDN that serves ns: the CUDN, its attachment in ns, and ns.
func servedNetwork(ns, name string) []client.Object {
	return append(cudnServing(ns, name), namespaceObject(ns))
}

// udnServing is a UDN in ns and its attachment.
func udnServing(ns, name string) []client.Object {
	return []client.Object{udnObject(ns, name), ownedNAD(ns, name, "UserDefinedNetwork", "uid-udn-"+ns+"-"+name)}
}

// refHarness is a reconciler with the reference checks switched on. objs are
// added to the fake cluster next to the gateway.
func refHarness(vng *v1alpha1.VPCNetworkGateway, mock *vpc.MockClient, objs ...client.Object) *Reconciler {
	scheme := newTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(append([]client.Object{vng}, objs...)...).WithStatusSubresource(vng).Build()
	return &Reconciler{
		NetworkResolver: stubResolver("subnet-1"),
		Client:          cl, Scheme: scheme, VPC: mock,
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		IDs: &idcheck.Checker{VPC: mock, VPCID: "vpc-123", Zone: "eu-de-1", ClusterID: "cluster-abc"},
	}
}

func reconcileIn(t *testing.T, r *Reconciler, ns, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: ns}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return res
}

func readyReason(vng *v1alpha1.VPCNetworkGateway) string {
	if c := meta.FindStatusCondition(vng.Status.Conditions, "Ready"); c != nil {
		return c.Reason
	}
	return ""
}

// assertRefused checks the gateway was refused with exactly msg.
func assertRefused(t *testing.T, r *Reconciler, ns, name string, res ctrl.Result, msg string) {
	t.Helper()
	got := getGatewayIn(t, r, ns, name)
	if got.Status.Phase != "Error" || readyReason(got) != "RefusedReference" {
		t.Errorf("phase %q reason %q, want Error / RefusedReference", got.Status.Phase, readyReason(got))
	}
	if got.Status.Message != msg {
		t.Errorf("message = %q\nwant      %q", got.Status.Message, msg)
	}
	if res.RequeueAfter != 60*time.Second {
		t.Errorf("RequeueAfter = %v, want 60s", res.RequeueAfter)
	}
}

func podExists(t *testing.T, r *Reconciler, vng *v1alpha1.VPCNetworkGateway) bool {
	t.Helper()
	err := r.Get(context.Background(), types.NamespacedName{Name: vngPodName(vng), Namespace: vng.Namespace}, &corev1.Pod{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("get pod: %v", err)
	}
	return err == nil
}

func parGateway(id string) *v1alpha1.VPCNetworkGateway {
	return liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net",
		PublicAddressRange: &v1alpha1.GatewayPublicAddressRange{Enabled: true, ID: id}})
}

func fipGateway(id string) *v1alpha1.VPCNetworkGateway {
	return liveGateway(&v1alpha1.UplinkSpec{Network: "uplink-net",
		FloatingIP: &v1alpha1.GatewayFloatingIP{Enabled: true, ID: id}})
}

func parIn(vpcID, zone string) func(context.Context, string) (*vpc.PublicAddressRange, error) {
	return func(_ context.Context, id string) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: id, CRN: "crn:par:" + id, VPCID: vpcID, Zone: zone, CIDR: "52.116.10.0/32"}, nil
	}
}

func clusterTagged(context.Context, string) ([]string, error) {
	return []string{"team:net", "ROVS-CLUSTER:CLUSTER-ABC"}, nil
}

func TestCheckReferences_UntaggedPARRefused(t *testing.T) {
	vng := parGateway("par-ext")
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = parIn("vpc-123", "eu-de-1")
	mock.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return []string{"team:other"}, nil }
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	res := reconcileIn(t, r, "default", "gw")
	assertRefused(t, r, "default", "gw", res, untaggedPARMsg)
	if mock.Calls["CreateRoute"] != 0 || mock.Calls["CreateRoutingTable"] != 0 {
		t.Errorf("CreateRoute %d CreateRoutingTable %d, want 0 for a refused range",
			mock.Calls["CreateRoute"], mock.Calls["CreateRoutingTable"])
	}
}

func TestCheckReferences_PAROtherVPCRefused(t *testing.T) {
	vng := parGateway("par-ext")
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = parIn("vpc-other", "eu-de-1")
	mock.ListAttachedTagsFn = clusterTagged
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	err := r.checkReferences(context.Background(), vng)
	var refused *idcheck.RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
	if want := "Public address range `par-ext` is not in this cluster's VPC and zone."; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestCheckReferences_PAROtherZoneRefused(t *testing.T) {
	vng := parGateway("par-ext")
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = parIn("vpc-123", "eu-de-2")
	mock.ListAttachedTagsFn = clusterTagged
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	if err := r.checkReferences(context.Background(), vng); !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
}

func TestCheckReferences_TaggedPARPasses(t *testing.T) {
	vng := parGateway("par-ext")
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = parIn("vpc-123", "eu-de-1")
	mock.ListAttachedTagsFn = clusterTagged
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	if err := r.checkReferences(context.Background(), vng); err != nil {
		t.Fatalf("checkReferences = %v, want nil", err)
	}
}

func TestCheckReferences_UntaggedFIPRefused(t *testing.T) {
	vng := fipGateway("fip-ext")
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-ext", CRN: "crn:fip", Zone: "eu-de-1", Address: "52.116.1.9"}, nil
	}
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	res := reconcileIn(t, r, "default", "gw")
	assertRefused(t, r, "default", "gw", res, untaggedFIPMsg)
	if mock.Calls["UpdateFloatingIP"] != 0 {
		t.Errorf("UpdateFloatingIP called %d times, want 0", mock.Calls["UpdateFloatingIP"])
	}
}

func TestCheckReferences_FIPOtherZoneRefused(t *testing.T) {
	vng := fipGateway("fip-ext")
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-ext", CRN: "crn:fip", Zone: "eu-de-3"}, nil
	}
	mock.ListAttachedTagsFn = clusterTagged
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	if err := r.checkReferences(context.Background(), vng); !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
}

func TestCheckReferences_TaggedFIPPasses(t *testing.T) {
	vng := fipGateway("fip-ext")
	mock := vpc.NewMockClient()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "fip-ext", CRN: "crn:fip", Zone: "eu-de-1"}, nil
	}
	mock.ListAttachedTagsFn = clusterTagged
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	if err := r.checkReferences(context.Background(), vng); err != nil {
		t.Fatalf("checkReferences = %v, want nil", err)
	}
}

func TestEnsurePAR_TagReadErrorIsNotARefusal(t *testing.T) {
	vng := parGateway("par-ext")
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = parIn("vpc-123", "eu-de-1")
	mock.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return nil, errors.New("tagging API unavailable") }
	r := refHarness(vng, mock, append(servedNetwork("default", "app-net"), cudnServing("default", "uplink-net")...)...)

	res := reconcileIn(t, r, "default", "gw")
	got := getGateway(t, r, "gw")
	if readyReason(got) != "ReferenceCheckFailed" {
		t.Errorf("reason = %q, want ReferenceCheckFailed", readyReason(got))
	}
	if !strings.HasPrefix(got.Status.Message, "could not check references:") {
		t.Errorf("message = %q, want prefix %q", got.Status.Message, "could not check references:")
	}
	if res.RequeueAfter != 30*time.Second {
		t.Errorf("RequeueAfter = %v, want 30s", res.RequeueAfter)
	}
	if mock.Calls["CreateRoutingTable"] != 0 {
		t.Error("nothing may be created while the check could not be read")
	}
}

func TestCheckReferences_UDNInOtherNamespaceRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	vng.Spec.Networks = []v1alpha1.NetworkAttachment{
		{Name: "blue", Kind: "UserDefinedNetwork", Namespace: "team-b", Address: "10.0.0.1/24"},
	}
	r := refHarness(vng, vpc.NewMockClient())

	res := reconcileIn(t, r, "team-a", "gw")
	assertRefused(t, r, "team-a", "gw", res, "network `blue`: this network is not available in namespace `team-a`")
	if podExists(t, r, vng) {
		t.Error("a refused gateway must not get a router pod")
	}
}

func TestCheckReferences_UDNInOwnNamespacePasses(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	vng.Spec.Networks = []v1alpha1.NetworkAttachment{
		{Name: "blue", Kind: "UserDefinedNetwork", Address: "10.0.0.1/24"},
		{Name: "red", Kind: "UserDefinedNetwork", Namespace: "team-a", Address: "10.0.1.1/24"},
	}
	r := refHarness(vng, vpc.NewMockClient(), append(udnServing("team-a", "blue"), udnServing("team-a", "red")...)...)

	if err := r.checkReferences(context.Background(), vng); err != nil {
		t.Fatalf("checkReferences = %v, want nil", err)
	}
}

func TestCheckReferences_CUDNWithoutNADInNamespaceRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	// The CUDN serves team-b only: its NAD exists there, not in team-a.
	r := refHarness(vng, vpc.NewMockClient(), nadObject("team-b", "app-net"))

	err := r.checkReferences(context.Background(), vng)
	if !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
	if want := "network `app-net`: this network is not available in namespace `team-a`"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestCheckReferences_CUDNWithNADPasses(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	r := refHarness(vng, vpc.NewMockClient(), servedNetwork("team-a", "app-net")...)

	if err := r.checkReferences(context.Background(), vng); err != nil {
		t.Fatalf("checkReferences = %v, want nil", err)
	}
}

// A team can make a network attachment with any name in its own namespace.
// That does not make another team's network available: the CUDN's namespace
// selector decides, and only a cluster admin can change namespace labels.
func TestCheckReferences_CUDNWithAForgedNADRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	r := refHarness(vng, vpc.NewMockClient(), cudnObject("app-net", "team-b"), nadObject("team-a", "app-net"),
		namespaceObject("team-a"), namespaceObject("team-b"))

	err := r.checkReferences(context.Background(), vng)
	if !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
	if want := "network `app-net`: this network is not available in namespace `team-a`"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

// The router pod attaches a network from the namespace the spec names, so a
// CUDN entry that names another namespace is refused even when the gateway's
// own namespace has a network attachment of the same name.
func TestCheckReferences_CUDNNamingOtherNamespaceRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	vng.Spec.Networks[0].Namespace = "team-b"
	r := refHarness(vng, vpc.NewMockClient(), servedNetwork("team-a", "app-net")...)

	err := r.checkReferences(context.Background(), vng)
	if !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
	want := "network `app-net`: this network is not available in namespace `team-a`"
	if err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestCheckReferences_UplinkNamespaceOtherRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", &v1alpha1.UplinkSpec{Network: "uplink-net", Namespace: "team-b"})
	r := refHarness(vng, vpc.NewMockClient(), servedNetwork("team-a", "app-net")...)

	err := r.checkReferences(context.Background(), vng)
	if !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
	if want := "network `uplink-net`: this network is not available in namespace `team-a`"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestCheckReferences_UplinkSGOtherVPCRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", &v1alpha1.UplinkSpec{Network: "uplink-net", SecurityGroupIDs: []string{"sg-ours", "sg-theirs"}})
	mock := vpc.NewMockClient()
	mock.GetSecurityGroupFn = func(_ context.Context, id string) (*vpc.SecurityGroup, error) {
		if id == "sg-ours" {
			return &vpc.SecurityGroup{ID: id, VPCID: "vpc-123"}, nil
		}
		return &vpc.SecurityGroup{ID: id, VPCID: "vpc-other"}, nil
	}
	r := refHarness(vng, mock, servedNetwork("team-a", "app-net")...)

	err := r.checkReferences(context.Background(), vng)
	if !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
	if want := `spec.uplink.securityGroupIDs[1]: security group "sg-theirs" is not in this cluster's VPC`; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

// Kind comes from the spec, so it must not skip the check: a UDN entry needs
// a real UDN in the namespace that controls the attachment.
func TestCheckReferences_UDNKindWithoutAUDNRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	vng.Spec.Networks = []v1alpha1.NetworkAttachment{{Name: "app-net", Kind: "UserDefinedNetwork", Address: "10.0.0.1/24"}}
	r := refHarness(vng, vpc.NewMockClient(), cudnObject("app-net", "team-b"), nadObject("team-a", "app-net"), namespaceObject("team-a"))

	if err := r.checkReferences(context.Background(), vng); !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
}

// An attachment that the network does not control is refused, even when the
// network selects the namespace.
func TestCheckReferences_AttachmentNotControlledByTheNetworkRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", nil)
	r := refHarness(vng, vpc.NewMockClient(), cudnObject("app-net", "team-a"),
		ownedNAD("team-a", "app-net", "ClusterUserDefinedNetwork", "uid-of-something-else"), namespaceObject("team-a"))

	if err := r.checkReferences(context.Background(), vng); !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
}

// The uplink network gets the same check as the others, before any VNI is made.
func TestCheckReferences_UplinkNetworkOfAnotherTeamRefused(t *testing.T) {
	vng := makeVNG("gw", "team-a", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	objs := append(servedNetwork("team-a", "app-net"), cudnObject("uplink-net", "team-b"), nadObject("team-a", "uplink-net"), namespaceObject("team-b"))
	r := refHarness(vng, vpc.NewMockClient(), objs...)

	err := r.checkReferences(context.Background(), vng)
	if !idcheck.IsRefused(err) {
		t.Fatalf("checkReferences = %v, want a refusal", err)
	}
	if want := "network `uplink-net`: this network is not available in namespace `team-a`"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

func TestCheckReferences_UplinkNetworkServingTheNamespacePasses(t *testing.T) {
	vng := makeVNG("gw", "team-a", &v1alpha1.UplinkSpec{Network: "uplink-net"})
	r := refHarness(vng, vpc.NewMockClient(), append(servedNetwork("team-a", "app-net"), cudnServing("team-a", "uplink-net")...)...)

	if err := r.checkReferences(context.Background(), vng); err != nil {
		t.Fatalf("checkReferences = %v, want nil", err)
	}
}
